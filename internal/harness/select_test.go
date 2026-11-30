package harness_test

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/kybernata/ky/internal/harness"
)

// selectCommand builds one native switch admission against the engine's live
// target, expecting the pair the caller just read from /v2/state.
func selectCommand(e *harness.Engine, caller, id, provider, model string, expected harness.ModelPair) harness.SelectCommand {
	return harness.SelectCommand{
		Caller: caller, ID: id, Target: e.Target,
		Provider: provider, Model: model, Expected: expected,
	}
}

func postModel(t *testing.T, client *http.Client, body string) int {
	t.Helper()
	req, err := http.NewRequest("POST", "http://native/v2/model", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	return resp.StatusCode
}

func TestNativeSelectAppliesWhileIdleAndReplays(t *testing.T) {
	dir := t.TempDir()
	server := completionServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		stream(w, harness.Message{Role: "assistant", Content: "ok"})
	}))
	store, engine := open(t, dir, harness.Provider{BaseURL: server.URL, Model: "start-model", Client: server.Client})
	engine.ModelSource = stubModels{entries: map[string]harness.ModelSelection{
		"acme/next-model": {
			Provider:   harness.Provider{Name: "acme", BaseURL: server.URL, Model: "next-model", Client: server.Client},
			Compaction: harness.CompactionOptions{Window: 9999},
		},
	}}
	_, client := native(t, engine, runtimeDirectory(t))
	var state harness.MessageState
	if code := messageRequest(t, client, "GET", "/v2/state", nil, &state); code != 200 {
		t.Fatalf("state: %d", code)
	}
	if state.Capabilities.ModelProtocol != "ky-model-v1" {
		t.Fatalf("model_protocol capability: %+v", state.Capabilities)
	}
	expected := harness.ModelPair{Provider: state.Session.Provider, Model: state.Session.Model}
	command := selectCommand(engine, "select-test", "original", "acme", "next-model", expected)
	var receipt harness.SelectReceipt
	if code := messageRequest(t, client, "POST", "/v2/model", command, &receipt); code != 200 {
		t.Fatalf("select: %d", code)
	}
	if receipt.Decision != harness.SelectApplied || receipt.Error != "" || receipt.Retention != "saved" || receipt.Command != command {
		t.Fatalf("receipt: %+v", receipt)
	}
	if engine.Provider.Model != "next-model" || engine.Session.Model != "next-model" || engine.Session.Provider != "acme" {
		t.Fatalf("live pair unchanged: %+v %+v", engine.Provider, engine.Session)
	}
	saved, err := store.Session(engine.Session.ID)
	if err != nil || saved.Model != "next-model" || saved.Provider != "acme" {
		t.Fatalf("saved pair: %+v %v", saved, err)
	}
	swaps := modelSwitches(t, store, engine.Session.ID)
	if len(swaps) != 1 || swaps[0].swap.Phase != "applied" || swaps[0].swap.Reason != "native_command" {
		t.Fatalf("switch evidence: %+v", swaps)
	}
	// A lost response is recovered from the original key, not a second switch.
	var replayed harness.SelectReceipt
	if code := messageRequest(t, client, "POST", "/v2/model", command, &replayed); code != 200 || replayed != receipt {
		t.Fatalf("replay: %d %+v want %+v", code, replayed, receipt)
	}
	var looked harness.SelectReceipt
	if code := messageRequest(t, client, "GET", "/v2/model/receipt?caller_id=select-test&command_id=original", nil, &looked); code != 200 || looked != receipt {
		t.Fatalf("receipt lookup: %d %+v", code, looked)
	}
	conflict := command
	conflict.Model = "other-model"
	if code := messageRequest(t, client, "POST", "/v2/model", conflict, nil); code != http.StatusConflict {
		t.Fatalf("changed body under one key: %d", code)
	}
	// Strict decoding: unknown fields and trailing JSON are refused pre-admission.
	b, _ := json.Marshal(command)
	for _, body := range []string{`{"caller_id":"x","command_id":"y","target":{"store_id":"s","conversation_id":"c","execution_id":"e"},"provider":"","model":"m","expected":{"model":"m"},"extra":1}`, string(b) + ` {}`} {
		if code := postModel(t, client, body); code != http.StatusBadRequest {
			t.Fatalf("malformed body accepted: %d %s", code, body)
		}
	}
}

func TestNativeSelectPendingAtBoundary(t *testing.T) {
	dir := t.TempDir()
	seen := make(chan string, 8)
	release := make(chan struct{})
	server := completionServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var req struct {
			Model string `json:"model"`
		}
		_ = json.Unmarshal(body, &req)
		seen <- req.Model
		if req.Model == "start-model" {
			<-release
		}
		stream(w, harness.Message{Role: "assistant", Content: "ok"})
	}))
	store, engine := open(t, dir, harness.Provider{BaseURL: server.URL, Model: "start-model", Client: server.Client})
	engine.ModelSource = stubModels{entries: map[string]harness.ModelSelection{
		"acme/model-a": {Provider: harness.Provider{Name: "acme", BaseURL: server.URL, Model: "model-a", Client: server.Client}},
		"acme/model-b": {Provider: harness.Provider{Name: "acme", BaseURL: server.URL, Model: "model-b", Client: server.Client}},
	}}
	_, client := native(t, engine, runtimeDirectory(t))
	expected := harness.ModelPair{Model: "start-model"}
	submit(t, engine, "first")
	if got := seenModel(t, seen); got != "start-model" {
		t.Fatalf("first request served %q", got)
	}
	first := selectCommand(engine, "select-a", "switch-a", "acme", "model-a", expected)
	var receipt harness.SelectReceipt
	if code := messageRequest(t, client, "POST", "/v2/model", first, &receipt); code != 200 || receipt.Decision != harness.SelectPending {
		t.Fatalf("first select: %d %+v", code, receipt)
	}
	// Replaying the pending admission returns its original receipt and
	// journals nothing new.
	var replayedPending harness.SelectReceipt
	if code := messageRequest(t, client, "POST", "/v2/model", first, &replayedPending); code != 200 || replayedPending != receipt {
		t.Fatalf("pending replay: %d %+v want %+v", code, replayedPending, receipt)
	}
	// A second admitted switch supersedes the pending one; both receipts stay
	// truthful about their own admission decision.
	second := selectCommand(engine, "select-b", "switch-b", "acme", "model-b", expected)
	var receiptB harness.SelectReceipt
	if code := messageRequest(t, client, "POST", "/v2/model", second, &receiptB); code != 200 || receiptB.Decision != harness.SelectPending {
		t.Fatalf("second select: %d %+v", code, receiptB)
	}
	var state harness.MessageState
	messageRequest(t, client, "GET", "/v2/state", nil, &state)
	if state.PendingSwitch == nil || state.PendingSwitch.Provider != "acme" || state.PendingSwitch.Model != "model-b" {
		t.Fatalf("state pending switch: %+v", state.PendingSwitch)
	}
	close(release)
	until(t, "run settles and applies the switch", func() bool { return !engine.State().Active })
	if engine.Session.Model != "model-b" || engine.Provider.Model != "model-b" {
		t.Fatalf("boundary did not apply the switch: %+v", engine.Session)
	}
	if pending := engine.State().PendingSwitch; pending != nil {
		t.Fatalf("applied switch still pending: %+v", pending)
	}
	// The receipt keeps the admission decision; application truth is in records.
	var replayed harness.SelectReceipt
	messageRequest(t, client, "GET", "/v2/model/receipt?caller_id=select-a&command_id=switch-a", nil, &replayed)
	if replayed.Decision != harness.SelectPending {
		t.Fatalf("admission receipt changed after application: %+v", replayed)
	}
	swaps := modelSwitches(t, store, engine.Session.ID)
	if len(swaps) != 3 {
		t.Fatalf("switch evidence: %+v", swaps)
	}
	for i, want := range []string{"pending", "pending", "applied"} {
		if swaps[i].swap.Phase != want || swaps[i].swap.Reason != "native_command" {
			t.Fatalf("record %d = %+v; want %s native_command", i, swaps[i].swap, want)
		}
	}
	if swaps[0].swap.To.Model != "model-a" || swaps[2].swap.To.Model != "model-b" || swaps[2].swap.From.Model != "start-model" {
		t.Fatalf("supersede evidence: %+v", swaps)
	}
}

func TestNativeSelectExpectedPairConflict(t *testing.T) {
	dir := t.TempDir()
	server := completionServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		stream(w, harness.Message{Role: "assistant", Content: "ok"})
	}))
	_, engine := open(t, dir, harness.Provider{BaseURL: server.URL, Model: "start-model", Client: server.Client})
	engine.ModelSource = stubModels{entries: map[string]harness.ModelSelection{
		"acme/model-a": {Provider: harness.Provider{Name: "acme", BaseURL: server.URL, Model: "model-a", Client: server.Client}},
		"acme/model-b": {Provider: harness.Provider{Name: "acme", BaseURL: server.URL, Model: "model-b", Client: server.Client}},
	}}
	_, client := native(t, engine, runtimeDirectory(t))
	// Client A reads the pair, client B switches it, and client A's write
	// carrying the pair it read is refused: expected is a lost-update check,
	// not a hint the server may ignore.
	stale := selectCommand(engine, "client-b", "b-switch", "acme", "model-a", harness.ModelPair{Model: "start-model"})
	var applied harness.SelectReceipt
	if code := messageRequest(t, client, "POST", "/v2/model", stale, &applied); code != 200 || applied.Decision != harness.SelectApplied {
		t.Fatalf("first select: %d %+v", code, applied)
	}
	outdated := selectCommand(engine, "client-a", "a-switch", "acme", "model-b", harness.ModelPair{Model: "start-model"})
	if code := messageRequest(t, client, "POST", "/v2/model", outdated, nil); code != http.StatusConflict {
		t.Fatalf("stale expected pair: %d", code)
	}
	if engine.Session.Model != "model-a" {
		t.Fatalf("refused switch changed the pair: %+v", engine.Session)
	}
	var missing harness.SelectReceipt
	if code := messageRequest(t, client, "GET", "/v2/model/receipt?caller_id=client-a&command_id=a-switch", nil, &missing); code != http.StatusNotFound {
		t.Fatalf("conflict consumed a key: %d", code)
	}
	// The refused attempt consumed nothing: the same key admits once the
	// caller reads the live pair again.
	fresh := outdated
	fresh.Expected = harness.ModelPair{Provider: "acme", Model: "model-a"}
	var receipt harness.SelectReceipt
	if code := messageRequest(t, client, "POST", "/v2/model", fresh, &receipt); code != 200 || receipt.Decision != harness.SelectApplied {
		t.Fatalf("fresh expected pair: %d %+v", code, receipt)
	}
}

func TestNativeSelectRefusalsAreRecorded(t *testing.T) {
	dir := t.TempDir()
	server := completionServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		stream(w, harness.Message{Role: "assistant", Content: "ok"})
	}))
	_, engine := open(t, dir, harness.Provider{BaseURL: server.URL, Model: "start-model", Client: server.Client})
	engine.ModelSource = stubModels{
		entries: map[string]harness.ModelSelection{
			"acme/next-model": {Provider: harness.Provider{Name: "acme", BaseURL: server.URL, Model: "next-model", Client: server.Client}},
		},
		refuse: map[string]error{"acme/broken": errors.New("fixture resolver refusal")},
	}
	_, client := native(t, engine, runtimeDirectory(t))
	expected := harness.ModelPair{Model: "start-model"}
	for _, model := range []string{"broken", "unknown"} {
		command := selectCommand(engine, "select-test", "refuse-"+model, "acme", model, expected)
		var receipt harness.SelectReceipt
		if code := messageRequest(t, client, "POST", "/v2/model", command, &receipt); code != 200 {
			t.Fatalf("refused select %s: %d", model, code)
		}
		if receipt.Decision != harness.SelectRefused || receipt.Error == "" || receipt.Retention != "saved" {
			t.Fatalf("refusal receipt %s: %+v", model, receipt)
		}
		// Replay returns the original refusal without re-resolving.
		var replayed harness.SelectReceipt
		if code := messageRequest(t, client, "POST", "/v2/model", command, &replayed); code != 200 || replayed != receipt {
			t.Fatalf("refusal replay %s: %d %+v", model, code, replayed)
		}
	}
	if engine.Session.Model != "start-model" || engine.Provider.Model != "start-model" {
		t.Fatalf("refusals changed the pair: %+v", engine.Session)
	}
	if swaps := modelSwitches(t, engine.Store, engine.Session.ID); len(swaps) != 0 {
		t.Fatalf("refusals journaled switch evidence: %+v", swaps)
	}
	// An owner without a catalog refuses the same way, as a decision, and does
	// not advertise a protocol it cannot serve.
	_, bare := open(t, t.TempDir(), harness.Provider{BaseURL: server.URL, Model: "start-model", Client: server.Client})
	_, bareClient := native(t, bare, runtimeDirectory(t))
	var bareState harness.MessageState
	if code := messageRequest(t, bareClient, "GET", "/v2/state", nil, &bareState); code != 200 {
		t.Fatalf("bare state: %d", code)
	}
	if bareState.Capabilities.ModelProtocol != "" {
		t.Fatalf("unsupported owner advertised model_protocol: %+v", bareState.Capabilities)
	}
	command := selectCommand(bare, "select-test", "no-source", "acme", "next-model", harness.ModelPair{Model: "start-model"})
	var receipt harness.SelectReceipt
	if code := messageRequest(t, bareClient, "POST", "/v2/model", command, &receipt); code != 200 || receipt.Decision != harness.SelectRefused || !strings.Contains(receipt.Error, "not configured") {
		t.Fatalf("missing ModelSource: %d %+v", code, receipt)
	}
}

func TestNativeSelectFamilyKeyIsStoreWide(t *testing.T) {
	dir := t.TempDir()
	server := completionServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		stream(w, harness.Message{Role: "assistant", Content: "ok"})
	}))
	store, engine := open(t, dir, harness.Provider{BaseURL: server.URL, Model: "start-model", Client: server.Client})
	engine.ModelSource = stubModels{entries: map[string]harness.ModelSelection{
		"acme/next-model": {Provider: harness.Provider{Name: "acme", BaseURL: server.URL, Model: "next-model", Client: server.Client}},
	}}
	_, client := native(t, engine, runtimeDirectory(t))
	command := selectCommand(engine, "select-test", "shared-key", "acme", "next-model", harness.ModelPair{Model: "start-model"})
	var receipt harness.SelectReceipt
	if code := messageRequest(t, client, "POST", "/v2/model", command, &receipt); code != 200 {
		t.Fatalf("first select: %d", code)
	}
	// A second conversation in the same store cannot reuse the key.
	session2, err := store.Create(t.TempDir(), "other-model")
	if err != nil {
		t.Fatal(err)
	}
	engine2, err := harness.NewEngine(store, harness.Provider{BaseURL: server.URL, Model: "other-model", Client: server.Client}, session2)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = engine2.Close() }()
	_, client2 := native(t, engine2, runtimeDirectory(t))
	other := selectCommand(engine2, "select-test", "shared-key", "acme", "next-model", harness.ModelPair{Model: "other-model"})
	if code := messageRequest(t, client2, "POST", "/v2/model", other, nil); code != http.StatusConflict {
		t.Fatalf("store-wide key reuse: %d", code)
	}
}
