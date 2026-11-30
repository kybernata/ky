package harness_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/kybernata/ky/internal/harness"
)

// stubModels is an offline ModelSource for switch tests: entries it resolves,
// pairs it refuses, and anything else is an unknown pair. It never invents a
// fallback, matching the seam contract the real catalog implements.
type stubModels struct {
	entries map[string]harness.ModelSelection
	refuse  map[string]error
}

func (s stubModels) Choices() []harness.ModelChoice { return nil }

func (s stubModels) Select(provider, model string) (harness.ModelSelection, error) {
	if err, ok := s.refuse[provider+"/"+model]; ok {
		return harness.ModelSelection{}, err
	}
	selection, ok := s.entries[provider+"/"+model]
	if !ok {
		return harness.ModelSelection{}, fmt.Errorf("models: provider %q model %q is not defined", provider, model)
	}
	return selection, nil
}

// observedSwitch pairs one journal record with the run it was written in.
type observedSwitch struct {
	run  string
	swap harness.ModelSwitch
}

func modelSwitches(t *testing.T, store *harness.Store, session string) []observedSwitch {
	t.Helper()
	records, err := store.History(session)
	if err != nil {
		t.Fatal(err)
	}
	var result []observedSwitch
	for _, r := range records {
		if r.Kind != "model_switch" {
			continue
		}
		var swap harness.ModelSwitch
		if err := json.Unmarshal(r.Data, &swap); err != nil {
			t.Fatal(err)
		}
		result = append(result, observedSwitch{run: r.RunID, swap: swap})
	}
	return result
}

func runStartModels(t *testing.T, store *harness.Store, session string) []string {
	t.Helper()
	records, err := store.History(session)
	if err != nil {
		t.Fatal(err)
	}
	var models []string
	for _, r := range records {
		if r.Kind != "run_start" {
			continue
		}
		var data struct {
			Model string `json:"model"`
		}
		if err := json.Unmarshal(r.Data, &data); err != nil {
			t.Fatal(err)
		}
		models = append(models, data.Model)
	}
	return models
}

// seenModel reads one fixture-observed request model, so a held handler and
// the test never share unsynchronized state.
func seenModel(t *testing.T, seen <-chan string) string {
	t.Helper()
	select {
	case model := <-seen:
		return model
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for a provider request")
		return ""
	}
}

func submit(t *testing.T, e *harness.Engine, text string) {
	t.Helper()
	if _, err := e.Execute(harness.Command{Caller: "test", ID: harness.ID(), Target: e.Target, Kind: "message", Text: text}); err != nil {
		t.Fatal(err)
	}
}

func TestSelectModelAppliesImmediatelyWhileIdle(t *testing.T) {
	dir := t.TempDir()
	seen := make(chan string, 8)
	server := completionServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var req struct {
			Model string `json:"model"`
		}
		if err := json.Unmarshal(body, &req); err != nil {
			t.Errorf("unreadable fixture request: %v", err)
		}
		seen <- req.Model
		stream(w, harness.Message{Role: "assistant", Content: "ok"})
	}))
	store, engine := open(t, dir, harness.Provider{BaseURL: server.URL, Model: "start-model", Client: server.Client})
	if err := engine.ConfigureCompaction(harness.CompactionOptions{Window: 111111}); err != nil {
		t.Fatal(err)
	}
	engine.ModelSource = stubModels{entries: map[string]harness.ModelSelection{
		"acme/next-model": {
			Provider:   harness.Provider{Name: "acme", BaseURL: server.URL, Model: "next-model", Client: server.Client},
			Compaction: harness.CompactionOptions{Window: 99999},
		},
	}}
	outcome, err := engine.SelectModel("acme", "next-model")
	if err != nil {
		t.Fatalf("idle switch failed: %v", err)
	}
	if outcome != harness.SelectApplied {
		t.Fatalf("idle switch outcome = %q; want applied", outcome)
	}
	if engine.Provider.Model != "next-model" || engine.Provider.Name != "acme" {
		t.Fatalf("live provider unchanged: %+v", engine.Provider)
	}
	if engine.Session.Model != "next-model" || engine.Session.Provider != "acme" {
		t.Fatalf("session pair unchanged: %+v", engine.Session)
	}
	if state := engine.State(); state.Compaction.Window != 99999 {
		t.Fatalf("compaction window not re-derived: %d", state.Compaction.Window)
	}
	saved, err := store.Session(engine.Session.ID)
	if err != nil {
		t.Fatal(err)
	}
	if saved.Model != "next-model" || saved.Provider != "acme" {
		t.Fatalf("saved pair unchanged: %+v", saved)
	}
	swaps := modelSwitches(t, store, engine.Session.ID)
	if len(swaps) != 1 || swaps[0].swap.Phase != "applied" || swaps[0].swap.Reason != "owner_local" {
		t.Fatalf("unexpected switch evidence: %+v", swaps)
	}
	if swaps[0].swap.From != (harness.ModelPair{Model: "start-model"}) || swaps[0].swap.To != (harness.ModelPair{Provider: "acme", Model: "next-model"}) {
		t.Fatalf("switch evidence pairs: %+v", swaps[0].swap)
	}
	// The next run serves the switched pair end to end.
	submit(t, engine, "hello")
	until(t, "switched model serves the run", func() bool { return !engine.State().Active })
	if got := seenModel(t, seen); got != "next-model" {
		t.Fatalf("run served %q; want next-model", got)
	}
	if starts := runStartModels(t, store, engine.Session.ID); len(starts) != 1 || starts[0] != "next-model" {
		t.Fatalf("run_start evidence = %v; want [next-model]", starts)
	}
}

func TestSelectModelAppliesAtNextModelBoundary(t *testing.T) {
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
		"acme/next-model": {
			Provider:   harness.Provider{Name: "acme", BaseURL: server.URL, Model: "next-model", Client: server.Client},
			Compaction: harness.CompactionOptions{Window: 99999},
		},
	}}
	submit(t, engine, "first")
	if got := seenModel(t, seen); got != "start-model" {
		t.Fatalf("first request served %q; want start-model", got)
	}
	active := engine.State().RunID
	if active == "" {
		t.Fatal("no active run id while the provider holds the request")
	}
	outcome, err := engine.SelectModel("acme", "next-model")
	if err != nil {
		t.Fatalf("mid-run switch failed: %v", err)
	}
	if outcome != harness.SelectPending {
		t.Fatalf("mid-run switch outcome = %q; want pending", outcome)
	}
	if pending := engine.State().PendingSwitch; pending == nil || pending.Provider != "acme" || pending.Model != "next-model" {
		t.Fatalf("state pending switch = %+v", pending)
	}
	close(release)
	until(t, "run settles and applies the switch", func() bool { return !engine.State().Active })
	if engine.Session.Model != "next-model" || engine.Provider.Model != "next-model" {
		t.Fatalf("boundary did not apply the switch: %+v", engine.Session)
	}
	// Both records carry the run whose boundary they belong to.
	swaps := modelSwitches(t, store, engine.Session.ID)
	if len(swaps) != 2 {
		t.Fatalf("switch evidence = %+v", swaps)
	}
	for i, want := range []string{"pending", "applied"} {
		if swaps[i].run != active || swaps[i].swap.Phase != want {
			t.Fatalf("record %d = %+v; want %s in run %s", i, swaps[i], want, active)
		}
	}
	if swaps[1].swap.From.Model != "start-model" || swaps[1].swap.To.Model != "next-model" {
		t.Fatalf("applied record pairs: %+v", swaps[1].swap)
	}
	// The queued switch never touched the run it interrupted...
	if got := runStartModels(t, store, engine.Session.ID); len(got) != 1 || got[0] != "start-model" {
		t.Fatalf("run_start evidence = %v; want [start-model]", got)
	}
	// ...and the next run claims the new pair.
	submit(t, engine, "second")
	if got := seenModel(t, seen); got != "next-model" {
		t.Fatalf("second run served %q; want next-model", got)
	}
	if got := runStartModels(t, store, engine.Session.ID); len(got) != 2 || got[1] != "next-model" {
		t.Fatalf("run_start evidence = %v", got)
	}
}

func TestSelectModelAppliesAfterFailedRun(t *testing.T) {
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
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = fmt.Fprintf(w, `{"error":{"message":"fixture refusal"}}`)
			return
		}
		stream(w, harness.Message{Role: "assistant", Content: "ok"})
	}))
	_, engine := open(t, dir, harness.Provider{BaseURL: server.URL, Model: "start-model", Client: server.Client})
	engine.ModelSource = stubModels{entries: map[string]harness.ModelSelection{
		"acme/next-model": {
			Provider: harness.Provider{Name: "acme", BaseURL: server.URL, Model: "next-model", Client: server.Client},
		},
	}}
	submit(t, engine, "first")
	if got := seenModel(t, seen); got != "start-model" {
		t.Fatalf("first request served %q", got)
	}
	if outcome, err := engine.SelectModel("acme", "next-model"); err != nil || outcome != harness.SelectPending {
		t.Fatalf("mid-run switch: outcome=%q err=%v", outcome, err)
	}
	close(release)
	until(t, "failed run settles", func() bool { return !engine.State().Active })
	state := engine.State()
	if state.HoldReason == "" {
		t.Fatal("expected held input after a failed run")
	}
	if engine.Session.Model != "next-model" {
		t.Fatal("a failed run's boundary did not apply the queued switch")
	}
	// Held input wakes on the new pair, not the one that failed.
	submit(t, engine, "second")
	if got := seenModel(t, seen); got != "next-model" {
		t.Fatalf("held input woke on %q; want next-model", got)
	}
}

func TestSelectModelSupersedesPendingSwitch(t *testing.T) {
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
	submit(t, engine, "first")
	if got := seenModel(t, seen); got != "start-model" {
		t.Fatalf("first request served %q", got)
	}
	if outcome, err := engine.SelectModel("acme", "model-a"); err != nil || outcome != harness.SelectPending {
		t.Fatalf("first pending: outcome=%q err=%v", outcome, err)
	}
	if outcome, err := engine.SelectModel("acme", "model-b"); err != nil || outcome != harness.SelectPending {
		t.Fatalf("second pending: outcome=%q err=%v", outcome, err)
	}
	close(release)
	until(t, "run settles", func() bool { return !engine.State().Active })
	if engine.Session.Model != "model-b" {
		t.Fatalf("superseded switch lost: %+v", engine.Session)
	}
	// Both admissions remain as intent; exactly one applied.
	swaps := modelSwitches(t, store, engine.Session.ID)
	if len(swaps) != 3 {
		t.Fatalf("switch evidence = %+v", swaps)
	}
	if swaps[0].swap.To.Model != "model-a" || swaps[0].swap.Phase != "pending" {
		t.Fatalf("first admission = %+v", swaps[0].swap)
	}
	if swaps[1].swap.To.Model != "model-b" || swaps[1].swap.Phase != "pending" {
		t.Fatalf("second admission = %+v", swaps[1].swap)
	}
	if swaps[2].swap.Phase != "applied" || swaps[2].swap.To.Model != "model-b" || swaps[2].swap.From.Model != "start-model" {
		t.Fatalf("application = %+v", swaps[2].swap)
	}
	submit(t, engine, "second")
	if got := seenModel(t, seen); got != "model-b" {
		t.Fatalf("second run served %q; want model-b", got)
	}
}

func TestSelectModelRefusalsLeaveEverythingUnchanged(t *testing.T) {
	dir := t.TempDir()
	server := completionServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		stream(w, harness.Message{Role: "assistant", Content: "ok"})
	}))
	store, engine := open(t, dir, harness.Provider{BaseURL: server.URL, Model: "start-model", Client: server.Client})
	if err := engine.ConfigureCompaction(harness.CompactionOptions{Window: 111111}); err != nil {
		t.Fatal(err)
	}
	engine.ModelSource = stubModels{refuse: map[string]error{
		"acme/broken": errors.New("fixture refusal: broken pair"),
	}}
	before, providerBefore := engine.State(), engine.Provider
	// An unresolved pair is the source's refusal, surfaced verbatim.
	outcome, err := engine.SelectModel("acme", "unknown")
	if err == nil || outcome != "" {
		t.Fatalf("unknown pair switch: outcome=%q err=%v", outcome, err)
	}
	if outcome, err := engine.SelectModel("acme", "broken"); err == nil || outcome != "" {
		t.Fatalf("refused pair switch: outcome=%q err=%v", outcome, err)
	}
	// Shape errors and an unconfigured seam refuse outright.
	if _, err := engine.SelectModel("acme", ""); !errors.Is(err, harness.ErrInvalid) {
		t.Fatalf("empty model switch: %v", err)
	}
	engine.ModelSource = nil
	if _, err := engine.SelectModel("acme", "next-model"); err == nil {
		t.Fatal("unconfigured switching was accepted")
	}
	// Nothing changed: identical state, identical provider, no evidence, and
	// the saved pair is still the launch pair.
	after := engine.State()
	if !reflect.DeepEqual(before, after) {
		t.Fatalf("refusal changed state:\nbefore %+v\nafter  %+v", before, after)
	}
	if !providerEqual(providerBefore, engine.Provider) {
		t.Fatalf("refusal changed provider:\nbefore %+v\nafter  %+v", providerBefore, engine.Provider)
	}
	if swaps := modelSwitches(t, store, engine.Session.ID); len(swaps) != 0 {
		t.Fatalf("refusal journaled evidence: %+v", swaps)
	}
	saved, err := store.Session(engine.Session.ID)
	if err != nil {
		t.Fatal(err)
	}
	if saved.Model != "start-model" || saved.Provider != "" {
		t.Fatalf("refusal changed the saved pair: %+v", saved)
	}
}

func TestSelectModelPersistenceAndCloseDropsPending(t *testing.T) {
	// An applied switch is the pair a reopened store reports, which is what
	// resume restores when no override names another.
	dir := t.TempDir()
	server := completionServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		stream(w, harness.Message{Role: "assistant", Content: "ok"})
	}))
	store, engine := open(t, dir, harness.Provider{BaseURL: server.URL, Model: "start-model", Client: server.Client})
	engine.ModelSource = stubModels{entries: map[string]harness.ModelSelection{
		"acme/next-model": {Provider: harness.Provider{Name: "acme", BaseURL: server.URL, Model: "next-model", Client: server.Client}},
	}}
	if outcome, err := engine.SelectModel("acme", "next-model"); err != nil || outcome != harness.SelectApplied {
		t.Fatalf("idle switch: outcome=%q err=%v", outcome, err)
	}
	if err := engine.Close(); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := harness.OpenStore(filepath.Join(dir, "state"), false)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = reopened.Close() }()
	saved, err := reopened.Session(engine.Session.ID)
	if err != nil {
		t.Fatal(err)
	}
	if saved.Model != "next-model" || saved.Provider != "acme" {
		t.Fatalf("reopened pair = %+v; want acme/next-model", saved)
	}

	// A queued switch is dropped by Close and never applied: the run Close
	// interrupts settles as a failure, and the saved pair is unchanged. The
	// fixture unblocks through the request context, exactly as a real
	// endpoint's connection teardown would.
	seen := make(chan string, 4)
	held := completionServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var req struct {
			Model string `json:"model"`
		}
		_ = json.Unmarshal(body, &req)
		seen <- req.Model
		// Close cancels the in-flight request; the fixture answers the way a
		// real endpoint's torn-down connection would, so the run settles.
		<-r.Context().Done()
		w.WriteHeader(http.StatusInternalServerError)
	}))
	store2, engine2 := open(t, t.TempDir(), harness.Provider{BaseURL: held.URL, Model: "start-model", Client: held.Client})
	engine2.ModelSource = stubModels{entries: map[string]harness.ModelSelection{
		"acme/next-model": {Provider: harness.Provider{Name: "acme", BaseURL: held.URL, Model: "next-model", Client: held.Client}},
	}}
	submit(t, engine2, "first")
	if got := seenModel(t, seen); got != "start-model" {
		t.Fatalf("first request served %q", got)
	}
	if outcome, err := engine2.SelectModel("acme", "next-model"); err != nil || outcome != harness.SelectPending {
		t.Fatalf("pending switch: outcome=%q err=%v", outcome, err)
	}
	if err := engine2.Close(); err != nil {
		t.Fatalf("close with a queued switch: %v", err)
	}
	saved2, err := store2.Session(engine2.Session.ID)
	if err != nil {
		t.Fatal(err)
	}
	if saved2.Model != "start-model" || saved2.Provider != "" {
		t.Fatalf("Close applied a queued switch: %+v", saved2)
	}
	// The admission record remains, honestly never applied.
	swaps := modelSwitches(t, store2, engine2.Session.ID)
	if len(swaps) != 1 || swaps[0].swap.Phase != "pending" || swaps[0].swap.To.Model != "next-model" {
		t.Fatalf("dropped switch evidence = %+v", swaps)
	}
}

func TestSelectModelAppliesWhenMaintenanceSettles(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	server := completionServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		input := decodeContext(t, r)
		if len(input.Tools) == 0 {
			close(entered)
			select {
			case <-release:
				stream(w, harness.Message{Role: "assistant", Content: "summary"})
			case <-r.Context().Done():
			}
			return
		}
		stream(w, harness.Message{Role: "assistant", Content: "ok"})
	}))
	store, engine := open(t, t.TempDir(), harness.Provider{BaseURL: server.URL, Client: server.Client, Model: "start-model"})
	seedContext(t, store, engine, 3)
	engine.ModelSource = stubModels{entries: map[string]harness.ModelSelection{
		"acme/next-model": {Provider: harness.Provider{Name: "acme", BaseURL: server.URL, Model: "next-model", Client: server.Client}},
	}}
	if err := engine.Compact(); err != nil {
		t.Fatal(err)
	}
	<-entered
	if engine.State().Active {
		t.Fatal("maintenance invented a work run")
	}
	// Admitted during maintenance, the switch queues rather than interrupting
	// the summary the engine is already paying for.
	if outcome, err := engine.SelectModel("acme", "next-model"); err != nil || outcome != harness.SelectPending {
		t.Fatalf("maintenance switch: outcome=%q err=%v", outcome, err)
	}
	close(release)
	until(t, "maintenance settles", func() bool {
		status := engine.State().Compaction.Status
		return status == "succeeded" || status == "failed" || status == "canceled"
	})
	// The summary itself ran under the pair maintenance started with...
	if engine.Session.Model != "next-model" {
		t.Fatalf("maintenance settle did not apply the switch: %+v", engine.Session)
	}
	if engine.State().PendingSwitch != nil {
		t.Fatal("an applied switch is still shown pending")
	}
	records, err := store.History(engine.Session.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range records {
		if r.Kind != "compaction" {
			continue
		}
		var data struct {
			Model string `json:"model"`
		}
		if err := json.Unmarshal(r.Data, &data); err != nil {
			t.Fatal(err)
		}
		if data.Model != "start-model" {
			t.Fatalf("summary ran under %q; want start-model", data.Model)
		}
	}
	// ...and the next work run claims the new pair.
	sendContext(t, engine, "deliberate-wake")
	if starts := runStartModels(t, store, engine.Session.ID); len(starts) != 1 || starts[0] != "next-model" {
		t.Fatalf("run_start evidence = %v; want [next-model]", starts)
	}
}

func TestSelectModelEphemeralRetention(t *testing.T) {
	server := completionServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		stream(w, harness.Message{Role: "assistant", Content: "ok"})
	}))
	store, err := harness.OpenStore(t.TempDir(), true)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	session, err := store.Create(t.TempDir(), "start-model")
	if err != nil {
		t.Fatal(err)
	}
	engine, err := harness.NewEngine(store, harness.Provider{BaseURL: server.URL, Model: "start-model", Client: server.Client}, session)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = engine.Close() }()
	engine.ModelSource = stubModels{entries: map[string]harness.ModelSelection{
		"acme/next-model": {Provider: harness.Provider{Name: "acme", BaseURL: server.URL, Model: "next-model", Client: server.Client}},
	}}
	if outcome, err := engine.SelectModel("acme", "next-model"); err != nil || outcome != harness.SelectApplied {
		t.Fatalf("ephemeral switch: outcome=%q err=%v", outcome, err)
	}
	state := engine.State()
	if state.Retention != "owner_lifetime" {
		t.Fatalf("ephemeral retention = %q", state.Retention)
	}
	if state.Session.Model != "next-model" || state.Session.Provider != "acme" {
		t.Fatalf("ephemeral session pair = %+v", state.Session)
	}
	if swaps := modelSwitches(t, store, session.ID); len(swaps) != 1 || swaps[0].swap.Phase != "applied" {
		t.Fatalf("ephemeral switch evidence = %+v", swaps)
	}
}

// providerEqual compares the fields a refusal must leave untouched. Provider
// carries slices and is not ==-comparable.
func providerEqual(a, b harness.Provider) bool {
	return a.Name == b.Name && a.BaseURL == b.BaseURL && a.Model == b.Model &&
		a.DisplayName == b.DisplayName && a.ModelDisplayName == b.ModelDisplayName &&
		a.APIKey == b.APIKey && a.MaxTokens == b.MaxTokens && a.Client == b.Client &&
		len(a.Tools) == len(b.Tools)
}

// A switch ends the old endpoint's accounting evidence the same way a
// checkpoint ends a view's: the reported figure priced a pair that no longer
// serves, and the learned ratio was measured on its tokenizer. Both drop at
// application, and a reopen must not resurrect either from pre-switch
// records — only reports the new pair itself produces may price it.
func TestSelectModelDropsStaleContextAccounting(t *testing.T) {
	server := completionServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		streamUsage(w, "answered", 4321, 100)
	}))
	store, engine := open(t, t.TempDir(), harness.Provider{BaseURL: server.URL, Model: "start-model", Client: server.Client})
	engine.ModelSource = stubModels{entries: map[string]harness.ModelSelection{
		"acme/next-model": {Provider: harness.Provider{Name: "acme", BaseURL: server.URL, Model: "next-model", Client: server.Client}},
	}}
	submit(t, engine, "report your accounting")
	until(t, "first run settles", func() bool { return !engine.State().Active })
	if engine.State().Compaction.LastUsage == nil {
		t.Fatal("the first endpoint reported nothing to drop")
	}
	outcome, err := engine.SelectModel("acme", "next-model")
	if err != nil || outcome != harness.SelectApplied {
		t.Fatalf("switch: outcome=%q err=%v", outcome, err)
	}
	if usage := engine.State().Compaction.LastUsage; usage != nil {
		t.Fatalf("the old endpoint's measurement survived the switch: %+v", usage)
	}
	session := engine.Session
	if err := engine.Close(); err != nil {
		t.Fatal(err)
	}
	resumed, err := harness.NewEngine(store, harness.Provider{BaseURL: server.URL, Model: "next-model", Client: server.Client}, session)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resumed.Close() }()
	state := resumed.State().Compaction
	if state.LastUsage != nil {
		t.Fatalf("a reopen restored the pre-switch measurement: %+v", state.LastUsage)
	}
	// The ceiling estimate is pair-agnostic byte accounting and still
	// restores; only the measured halves belong to the old endpoint.
	if state.Estimate <= 0 {
		t.Fatal("a reopened engine lost its ceiling estimate")
	}
}
