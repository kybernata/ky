package harness_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/kybernata/ky/internal/harness"
)

// refusedURL, oversizeURL and mentionURL mint RFC 6761 reserved hosts used only as
// endpoint identity — the fixture transport answers without ever dialing. Each
// call takes a fresh address, because the stream_options refusal memo is
// process-wide by design: an endpoint that refuses the optional field is asked
// once and then left alone for the rest of the process, across attempts, requests
// and conversations, which TestUsageRetryStaysCheapAcrossAttempts pins. A fixed
// host would hand a repeated pass of these tests (`go test -count=2`) the previous
// pass's memo, so the very refusal under assertion would already be remembered.
func refusedURL() string  { return reservedEndpoint("refused") }
func oversizeURL() string { return reservedEndpoint("oversize") }
func mentionURL() string  { return reservedEndpoint("mention") }

var endpointSeq atomic.Uint64

func reservedEndpoint(kind string) string {
	return fmt.Sprintf("https://provider-%s-%d.invalid", kind, endpointSeq.Add(1))
}

// streamUsage answers with content plus the accounting frame that only an
// endpoint asked for it sends.
func streamUsage(w http.ResponseWriter, content string, prompt, completion int) {
	w.Header().Set("Content-Type", "text/event-stream")
	delta, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"index": 0, "delta": map[string]any{"content": content}, "finish_reason": "stop"}}})
	usage, _ := json.Marshal(map[string]any{"choices": []any{}, "usage": map[string]any{"prompt_tokens": prompt, "completion_tokens": completion, "total_tokens": prompt + completion}})
	_, _ = fmt.Fprintf(w, "data: %s\n\ndata: %s\n\ndata: [DONE]\n\n", delta, usage)
}

// altServer serves handler on the alternate host through the same in-process
// transport, so no fixture opens a socket.
func altServer(t *testing.T, endpoint string, handler http.Handler) *fixtureServer {
	t.Helper()
	mux := http.NewServeMux()
	mux.Handle("POST /chat/completions", handler)
	transport := &fixtureTransport{handler: mux, closed: new(atomic.Bool)}
	return &fixtureServer{URL: endpoint, Client: &http.Client{Transport: transport}, transport: transport}
}

// The engine persists the Message slice it re-sends, so accounting must reach
// history without ever re-entering a request body.
func TestAccountingIsRequestedAndNeverReSent(t *testing.T) {
	var bodies []map[string]any
	server := completionServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		bodies = append(bodies, body)
		streamUsage(w, "noted", 4321, 21)
	}))
	defer server.Close()
	s, e := open(t, t.TempDir(), harness.Provider{BaseURL: server.URL, Client: server.Client, Model: "accounting-model"})
	sendContext(t, e, "report your accounting")

	if len(bodies) != 1 {
		t.Fatalf("requests = %d, want exactly one", len(bodies))
	}
	options, ok := bodies[0]["stream_options"].(map[string]any)
	if !ok || options["include_usage"] != true {
		t.Fatalf("streamed accounting was not requested: %v", bodies[0]["stream_options"])
	}
	records, err := s.History(e.Session.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range records {
		if r.Kind == "message" && strings.Contains(string(r.Data), `"usage"`) {
			t.Fatalf("a persisted message carries accounting, which would be re-sent: %s", r.Data)
		}
	}
	for _, message := range bodies[0]["messages"].([]any) {
		if _, found := message.(map[string]any)["usage"]; found {
			t.Fatalf("accounting reached the request body: %v", message)
		}
	}
}

func TestReportedAccountingReachesStateAndHistory(t *testing.T) {
	server := completionServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		streamUsage(w, "done", 4321, 21)
	}))
	defer server.Close()
	s, e := open(t, t.TempDir(), harness.Provider{BaseURL: server.URL, Client: server.Client, Model: "accounting-model"})
	sendContext(t, e, "report your accounting")

	usage := e.State().Compaction.LastUsage
	if usage == nil || usage.PromptTokens != 4321 || usage.CompletionTokens != 21 {
		t.Fatalf("state lost reported accounting: %+v", usage)
	}
	var durable []harness.Usage
	records, err := s.History(e.Session.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range records {
		if r.Kind != "usage" {
			continue
		}
		var u harness.Usage
		if err := json.Unmarshal(r.Data, &u); err != nil {
			t.Fatal(err)
		}
		durable = append(durable, u)
	}
	if len(durable) != 1 || durable[0].PromptTokens != 4321 {
		t.Fatalf("history records = %+v, want one accounting record", durable)
	}
	// Each request refreshes the figure rather than adding to it.
	sendContext(t, e, "again")
	if got := e.State().Compaction.LastUsage; got == nil || got.PromptTokens != 4321 {
		t.Fatalf("second run lost accounting: %+v", got)
	}
	if records, err = s.History(e.Session.ID); err != nil {
		t.Fatal(err)
	}
	count := 0
	for _, r := range records {
		if r.Kind == "usage" {
			count++
		}
	}
	if count != 2 {
		t.Fatalf("accounting records = %d, want one per request", count)
	}
}

// An endpoint that refuses stream_options is asked once more without it and the
// refusal is remembered, so the cost is one failed request rather than two per
// turn.
func TestStreamUsageRejectionFallsBackOnce(t *testing.T) {
	var attempts, withoutField atomic.Int32
	server := altServer(t, refusedURL(), http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		attempts.Add(1)
		if _, found := body["stream_options"]; found {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = fmt.Fprint(w, `{"error":{"message":"this provider does not support stream_options","type":"invalid_request_error"}}`)
			return
		}
		withoutField.Add(1)
		stream(w, harness.Message{Role: "assistant", Content: "answered without accounting"})
	}))
	defer server.Close()
	s, e := open(t, t.TempDir(), harness.Provider{BaseURL: server.URL, Client: server.Client, Model: "stubborn-model"})
	sendContext(t, e, "ask the stubborn endpoint")
	if got := attempts.Load(); got != 2 {
		t.Fatalf("attempts = %d, want the refused request resent once", got)
	}
	if got := withoutField.Load(); got != 1 {
		t.Fatalf("resent requests = %d, want one", got)
	}
	if usage := e.State().Compaction.LastUsage; usage != nil {
		t.Fatalf("an endpoint reporting nothing produced accounting: %+v", usage)
	}
	// The memo holds: a later run pays one request, not a repeated refusal.
	sendContext(t, e, "second run")
	if got := attempts.Load(); got != 3 {
		t.Fatalf("attempts after the memo = %d, want 3", got)
	}
	if got := withoutField.Load(); got != 2 {
		t.Fatalf("requests without the field = %d, want 2 (both runs)", got)
	}
	records, err := s.History(e.Session.ID)
	if err != nil {
		t.Fatal(err)
	}
	var evidence []harness.ProviderDiagnostic
	for _, record := range records {
		if record.Kind == "provider_response" {
			var d harness.ProviderDiagnostic
			if err := json.Unmarshal(record.Data, &d); err != nil {
				t.Fatal(err)
			}
			evidence = append(evidence, d)
		}
	}
	if len(evidence) != 2 || evidence[0].HTTPAttempts != 2 || !evidence[0].UsageFallback || evidence[1].HTTPAttempts != 1 || evidence[1].UsageFallback {
		t.Fatalf("compatibility resend evidence lost: %+v", evidence)
	}
}

// A rejection unrelated to the optional field must not be resent: the redacted
// diagnostic still surfaces and no second inference is purchased.
func TestUnrelatedRejectionIsNotRetried(t *testing.T) {
	var attempts atomic.Int32
	server := altServer(t, oversizeURL(), http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		attempts.Add(1)
		w.WriteHeader(http.StatusBadRequest)
		_, _ = fmt.Fprint(w, `{"error":{"message":"context length exceeded","type":"invalid_request_error"}}`)
	}))
	defer server.Close()
	_, e := open(t, t.TempDir(), harness.Provider{BaseURL: server.URL, Client: server.Client, Model: "stubborn-model"})
	if _, err := e.Execute(harness.Command{Caller: "test", ID: harness.ID(), Target: e.Target, Kind: "message", Text: "over budget"}); err != nil {
		t.Fatal(err)
	}
	until(t, "run settled with an error", func() bool { return !e.State().Active && e.State().LastError != "" })
	if got := attempts.Load(); got != 1 {
		t.Fatalf("attempts = %d, want the rejection answered without a resend", got)
	}
	if !strings.Contains(e.State().LastError, "provider HTTP 400") {
		t.Fatalf("error lost the redacted rejection: %q", e.State().LastError)
	}
}

// A rejection that merely repeats the field name back is not evidence the
// endpoint refuses it, so no second inference is purchased.
func TestStreamOptionsMentionWithoutRefusalIsNotRetried(t *testing.T) {
	var attempts atomic.Int32
	server := altServer(t, mentionURL(), http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		if _, found := body["stream_options"]; !found {
			t.Error("the accounting field should still have been offered")
		}
		attempts.Add(1)
		w.WriteHeader(http.StatusBadRequest)
		_, _ = fmt.Fprint(w, `{"error":{"message":"your prompt mentions stream_options and is too long","type":"invalid_request_error"}}`)
	}))
	defer server.Close()
	_, e := open(t, t.TempDir(), harness.Provider{BaseURL: server.URL, Client: server.Client, Model: "stubborn-model"})
	if _, err := e.Execute(harness.Command{Caller: "test", ID: harness.ID(), Target: e.Target, Kind: "message", Text: "mentions the field"}); err != nil {
		t.Fatal(err)
	}
	until(t, "run settled with an error", func() bool { return !e.State().Active && e.State().LastError != "" })
	if got := attempts.Load(); got != 1 {
		t.Fatalf("attempts = %d, want one: the field was mentioned, not refused", got)
	}
}

// Summary requests share the endpoint, but their accounting belongs to the
// compaction checkpoint; the readout keeps showing the work request's figure.
func TestCompactionAccountingStaysSeparate(t *testing.T) {
	var work, summaries atomic.Int32
	server := completionServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		input := decodeContext(t, r)
		if len(input.Tools) == 0 {
			summaries.Add(1)
			streamUsage(w, "summary-1: the goal is preserved", 500, 40)
			return
		}
		work.Add(1)
		streamUsage(w, "continued", 900, 60)
	}))
	defer server.Close()
	s, e := open(t, t.TempDir(), harness.Provider{BaseURL: server.URL, Client: server.Client, Model: "accounting-model"})
	if err := e.ConfigureCompaction(harness.CompactionOptions{Window: 40000, KeepRecent: 1000}); err != nil {
		t.Fatal(err)
	}
	seedContext(t, s, e, 5)
	compact(t, e)
	if summaries.Load() == 0 {
		t.Fatal("no summary request was made")
	}
	records, err := s.History(e.Session.ID)
	if err != nil {
		t.Fatal(err)
	}
	var checkpoints []harness.Compaction
	for _, r := range records {
		if r.Kind != "compaction" {
			continue
		}
		var c harness.Compaction
		if err := json.Unmarshal(r.Data, &c); err != nil {
			t.Fatal(err)
		}
		checkpoints = append(checkpoints, c)
	}
	if len(checkpoints) != 1 || checkpoints[0].Usage == nil {
		t.Fatalf("expected one checkpoint carrying summary accounting: %d checkpoints", len(checkpoints))
	}
	// Fragmented summaries accumulate every fragment's accounting into the
	// checkpoint, and none of it reaches the readout: a large maintenance
	// request must not be mistaken for the size of the working context.
	if got, want := checkpoints[0].Usage.PromptTokens, 500*int(summaries.Load()); got != want || want == 0 {
		t.Fatalf("checkpoint accounting = %d over %d summary requests, want %d", got, summaries.Load(), want)
	}
	if usage := e.State().Compaction.LastUsage; usage != nil {
		t.Fatalf("maintenance wrote the work readout: %+v", usage)
	}
	sendContext(t, e, "work after maintenance")
	if work.Load() == 0 {
		t.Fatal("no work request was made")
	}
	if usage := e.State().Compaction.LastUsage; usage == nil || usage.PromptTokens != 900 {
		t.Fatalf("readout should carry the work request's accounting, not the summary's: %+v", usage)
	}
}
