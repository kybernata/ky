package harness_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/kybernata/ky/internal/harness"
)

func TestProviderFailureEvidence(t *testing.T) {
	for _, tc := range []struct {
		name, finish, tail string
		tools              bool
		wantError          string
	}{
		{"stop-with-tools", "stop", "data: [DONE]\n\n", true, "disagree"},
		{"tools-without-tools", "tool_calls", "data: [DONE]\n\n", false, "disagree"},
		{"malformed", "", "data: broken-json\n\n", true, "invalid provider stream"},
		{"truncated", "", "", true, "incomplete"},
		{"success", "stop", "data: [DONE]\n\n", false, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var requests atomic.Int32
			server := completionServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				requests.Add(1)
				w.Header().Set("Content-Type", "text/event-stream")
				for range 20 {
					_, _ = fmt.Fprintf(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":%q}}]}\n\n", strings.Repeat("x", 3000))
				}
				delta := map[string]any{"content": "known-api-key https://secret.invalid/path token=private-token"}
				if tc.tools {
					delta["tool_calls"] = []any{map[string]any{"index": 0, "id": "t", "type": "function", "function": map[string]string{"name": "write", "arguments": `{"path":"must-not-exist","content":"bad"}`}}}
				}
				b, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"index": 0, "delta": delta, "finish_reason": tc.finish}}})
				_, _ = fmt.Fprintf(w, "data: %s\n\n%s", b, tc.tail)
			}))
			defer server.Close()
			answer, err := (harness.Provider{BaseURL: server.URL, Client: server.Client, APIKey: "known-api-key", Model: "fixture"}).Complete(context.Background(), nil, nil)
			if tc.wantError == "" && err != nil || tc.wantError != "" && (err == nil || !strings.Contains(err.Error(), tc.wantError)) {
				t.Fatalf("unexpected result: %v", err)
			}
			d := answer.Diagnostic
			if d == nil || d.HTTPStatus != 200 || d.FinishReason != tc.finish || d.RequestHash == "" || requests.Load() != 1 {
				t.Fatalf("bad attempt evidence: %+v", d)
			}
			if tc.tools && (d.ToolCount != 1 || d.ToolDeltas != 1) {
				t.Fatalf("lost tool-only evidence: %+v", d)
			}
			if tc.wantError == "" {
				if len(d.Frames) != 0 || d.Error != "" {
					t.Fatal("successful request retained duplicate frame text")
				}
				return
			}
			if d.Error == "" || len(d.Frames) != 16 || !d.Truncated || d.Dropped == 0 {
				t.Fatalf("missing capture bounds: %+v", d)
			}
			if d.Done != (tc.finish != "") || d.EOF != (tc.name == "truncated") {
				t.Fatalf("wrong stream termination: %+v", d)
			}
			text := strings.Join(d.Frames, "")
			if len(text) > 32768 || strings.Contains(text, "known-api-key") || strings.Contains(text, "secret.invalid") || strings.Contains(text, "private-token") {
				t.Fatal("unbounded or unscrubbed diagnostic frames")
			}
			if tc.name == "malformed" && !strings.Contains(text, "broken-json") {
				t.Fatal("malformed event was lost")
			}
		})
	}
}

func TestFailedToolOnlyAttemptExportsWithoutDispatch(t *testing.T) {
	var requests atomic.Int32
	server := completionServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, `data: {"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"t","type":"function","function":{"name":"write","arguments":"{\"path\":\"must-not-exist\",\"content\":\"bad\"}"}}]},"finish_reason":"stop"}]}`+"\n\ndata: [DONE]\n\n")
	}))
	defer server.Close()
	dir := t.TempDir()
	s, e := open(t, dir, harness.Provider{BaseURL: server.URL, Client: server.Client, Model: "fixture"})
	if _, err := e.Execute(harness.Command{Caller: "test", ID: "start", Target: e.Target, Kind: "message", Text: "fixture"}); err != nil {
		t.Fatal(err)
	}
	until(t, "failed request settled", func() bool { return !e.State().Active })
	if !strings.Contains(e.State().LastError, "disagree") {
		t.Fatal(e.State().LastError)
	}
	before, err := s.History(e.Session.ID)
	if err != nil {
		t.Fatal(err)
	}
	export, err := harness.ExportRecentErrors(context.Background(), s.Directory, e.Session.ID, 1, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(export.Errors) != 1 || export.Errors[0].Failure.Kind != "run" {
		t.Fatalf("bad failures: %+v", export)
	}
	byKind := map[string]harness.Record{}
	for _, record := range export.Errors[0].Records {
		byKind[record.Kind] = record
	}
	for _, kind := range []string{"run_start", "prompt", "model_input", "provider_request", "provider_response"} {
		if byKind[kind].Sequence == 0 {
			t.Errorf("missing linked %s with context=0", kind)
		}
	}
	var request, response struct {
		AttemptID string `json:"attempt_id"`
	}
	_ = json.Unmarshal(byKind["provider_request"].Data, &request)
	_ = json.Unmarshal(byKind["provider_response"].Data, &response)
	if request.AttemptID == "" || request.AttemptID != response.AttemptID {
		t.Fatal("attempt correlation lost")
	}
	partial := false
	for _, record := range before {
		if record.Kind == "tool_start" {
			t.Fatal("failed response authorized dispatch")
		}
		partial = partial || record.Kind == "partial" && strings.Contains(string(record.Data), "must-not-exist")
	}
	if !partial {
		t.Fatal("tool-only failed answer not retained as partial evidence")
	}
	after, err := s.History(e.Session.ID)
	if err != nil || len(after) != len(before) || requests.Load() != 1 {
		t.Fatal("export mutated history or replayed inference")
	}
	if _, err := os.Stat(filepath.Join(dir, "must-not-exist")); !os.IsNotExist(err) {
		t.Fatal("failed tool was dispatched")
	}
}
