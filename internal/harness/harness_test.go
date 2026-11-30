package harness_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kybernata/ky/internal/harness"
)

func stream(w http.ResponseWriter, message harness.Message) {
	w.Header().Set("Content-Type", "text/event-stream")
	reason := "stop"
	if len(message.ToolCalls) > 0 {
		reason = "tool_calls"
	}
	calls := []map[string]any{}
	for i, call := range message.ToolCalls {
		calls = append(calls, map[string]any{"index": i, "id": call.ID, "type": call.Type, "function": call.Function})
	}
	b, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"index": 0, "delta": map[string]any{"content": message.Content, "tool_calls": calls, "reasoning_content": message.ReasoningContent}, "finish_reason": reason}}})
	_, _ = fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", b)
}

func call(name, arguments string) harness.ToolCall {
	c := harness.ToolCall{ID: harness.ID(), Type: "function"}
	c.Function.Name, c.Function.Arguments = name, arguments
	return c
}

func until(t *testing.T, description string, condition func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if condition() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("timed out: " + description)
}

func open(t *testing.T, dir string, p harness.Provider) (*harness.Store, *harness.Engine) {
	t.Helper()
	s, err := harness.OpenStore(filepath.Join(dir, "state"), false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	session, err := s.Create(dir, p.Model)
	if err != nil {
		t.Fatal(err)
	}
	e, err := harness.NewEngine(s, p, session)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = e.Close() })
	return s, e
}

func TestNativeInboxToolsLostReplyAndNewExecution(t *testing.T) {
	dir := t.TempDir()
	// Unix socket paths are short kernel addresses; Go's descriptive test directory is too long.
	runtimeDir, err := os.MkdirTemp("", "ky-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(runtimeDir) })
	if err := os.WriteFile(filepath.Join(dir, "value"), []byte("19\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var requests atomic.Int32
	server := inMemoryServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			Messages []harness.Message `json:"messages"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Error(err)
			return
		}
		if r.URL.Path != "/v1/chat/completions" || r.Header.Get("Authorization") != "Bearer fixture-key" {
			t.Error("wrong request route/auth")
		}
		switch requests.Add(1) {
		case 1:
			stream(w, harness.Message{Role: "assistant", ToolCalls: []harness.ToolCall{call("read", `{"path":"value"}`)}})
		case 2:
			last := request.Messages[len(request.Messages)-1]
			if last.Role != "tool" || last.Content != "19\n" {
				t.Errorf("read result: %+v", last)
			}
			stream(w, harness.Message{Role: "assistant", ToolCalls: []harness.ToolCall{
				call("edit", `{"path":"value","old":"19","new":"23"}`),
				call("write", `{"path":"note","content":"edited\n"}`),
				call("bash", `{"command":"test \"$(cat value)\" = 23 && test -f note && touch started && while ! test -f gate; do sleep 0.01; done; printf verified-23"}`),
			}})
		case 3:
			last := request.Messages[len(request.Messages)-1]
			if last.Role != "user" || last.Content != harness.MidRunPrefix+"Also report the verification." {
				t.Errorf("inbox was not included after all tool results: %+v", last)
			}
			previous := request.Messages[len(request.Messages)-2]
			if previous.Role != "tool" || previous.Content != "verified-23" {
				t.Errorf("tool result before inbox: %+v", previous)
			}
			stream(w, harness.Message{Role: "assistant", Content: "Changed 19 to 23 and verified the files."})
		default:
			t.Error("unexpected inference request (possible replay)")
		}
	}))
	defer server.Close()
	s, e := open(t, dir, harness.Provider{BaseURL: server.URL + "/v1", Model: "fixture", APIKey: "fixture-key", Client: server.Client})
	n, err := harness.Listen(e, runtimeDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = n.Close() })
	transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", n.Socket)
	}}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport}
	first := harness.Command{Caller: "tui", ID: "first", Target: e.Target, Kind: "message", Text: "Change the file and test it."}
	if _, err := e.Execute(first); err != nil {
		t.Fatal(err)
	}
	until(t, "bash running", func() bool { _, err := os.Stat(filepath.Join(dir, "started")); return err == nil })
	remote := harness.Command{Caller: "edge", ID: "original-key", Target: e.Target, Kind: "message", Text: "Also report the verification."}
	b, _ := json.Marshal(remote)
	resp, err := client.Post("http://ky/v1/commands", "application/json", strings.NewReader(string(b)))
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatal(resp.Status)
	}
	// Intentionally discard the admission reply, then reconnect using lookup only.
	_ = resp.Body.Close()
	transport.CloseIdleConnections()
	resp, err = client.Get("http://ky/v1/receipt?caller_id=edge&command_id=original-key")
	if err != nil {
		t.Fatal(err)
	}
	var receipt harness.Receipt
	err = json.NewDecoder(resp.Body).Decode(&receipt)
	_ = resp.Body.Close()
	if err != nil || receipt.Admission != "accepted" || receipt.Delivery != "pending" {
		t.Fatalf("recovered receipt: %+v, %v", receipt, err)
	}
	if _, err := e.Execute(remote); err != nil {
		t.Fatal(err)
	} // Same command cannot enqueue twice.
	conflict := remote
	conflict.Text = "different payload"
	if _, err := e.Execute(conflict); !errors.Is(err, harness.ErrConflict) {
		t.Fatalf("conflicting key: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "gate"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	until(t, "completed turn", func() bool { return !e.State().Active })
	if e.State().LastError != "" {
		t.Fatal(e.State().LastError)
	}
	if requests.Load() != 3 {
		t.Fatalf("requests=%d", requests.Load())
	}
	text, err := os.ReadFile(filepath.Join(dir, "value"))
	if err != nil || string(text) != "23\n" {
		t.Fatalf("file outcome %q: %v", text, err)
	}
	receipt, err = s.Lookup("edge", "original-key")
	if err != nil || receipt.Delivery != "included" || receipt.RunID == "" {
		t.Fatalf("inclusion: %+v, %v", receipt, err)
	}
	if _, err := harness.NewEngine(s, e.Provider, e.Session); err == nil {
		t.Fatal("second owner was admitted")
	}
	if err := n.Close(); err != nil {
		t.Fatal(err)
	}
	if err := e.Close(); err != nil {
		t.Fatal(err)
	}
	// Reopen the actual database; stored receipts are not only in-memory deduplication.
	reopened, err := harness.OpenStore(s.Directory, false)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = reopened.Close() }()
	resumed, err := harness.NewEngine(reopened, e.Provider, e.Session)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resumed.Close() }()
	if resumed.Target.Conversation != e.Target.Conversation || resumed.Target.Execution == e.Target.Execution || resumed.Target.Store != e.Target.Store {
		t.Fatal("incorrect continuation identity")
	}
	old := first
	old.ID = "late-new-command"
	if _, err := resumed.Execute(old); !errors.Is(err, harness.ErrTarget) {
		t.Fatalf("old execution accepted: %v", err)
	}
	if r, err := resumed.Execute(remote); err != nil || r.Delivery != "included" {
		t.Fatalf("old receipt must remain readable, not retarget: %+v %v", r, err)
	}
}

// TestMidRunInputMarker pins the scheduling note stored with input committed
// after a run already prepared model input: the model sees the interruption in
// place, peer envelopes stay nested inside it, run-initial and deferred input
// stay unmarked, and display evidence keeps the admitted text clean.
func TestMidRunInputMarker(t *testing.T) {
	dir := t.TempDir()
	var requests atomic.Int32
	var seen [][]string
	server := inMemoryServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			Messages []harness.Message `json:"messages"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Error(err)
			return
		}
		var users []string
		for _, m := range request.Messages {
			if m.Role == "user" {
				users = append(users, m.Content)
			}
		}
		seen = append(seen, users)
		switch requests.Add(1) {
		case 1:
			stream(w, harness.Message{Role: "assistant", ToolCalls: []harness.ToolCall{call("bash", `{"command":"touch started; while ! test -f gate; do sleep 0.01; done"}`)}})
		case 2:
			stream(w, harness.Message{Role: "assistant", Content: "first done"})
		case 3:
			stream(w, harness.Message{Role: "assistant", Content: "second done"})
		default:
			t.Error("unexpected inference request")
		}
	}))
	defer server.Close()
	s, e := open(t, dir, harness.Provider{BaseURL: server.URL, Model: "fixture", Client: server.Client})
	if _, err := e.Execute(harness.Command{Caller: "tui", ID: "start", Target: e.Target, Kind: "message", Text: "start task"}); err != nil {
		t.Fatal(err)
	}
	until(t, "bash running", func() bool { _, err := os.Stat(filepath.Join(dir, "started")); return err == nil })
	if _, err := e.Execute(harness.Command{Caller: "tui", ID: "steer", Target: e.Target, Kind: "message", Text: "steer now"}); err != nil {
		t.Fatal(err)
	}
	peer := harness.Command{
		Caller: "edge", ID: "peer-steer", Target: e.Target, Kind: "message", Text: "peer steer",
		Source: &harness.Source{Kind: "ky_agent", Target: harness.Target{Store: "other", Conversation: "c", Execution: "x"}},
	}
	if _, err := e.Execute(peer); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Execute(harness.Command{Caller: "tui", ID: "later", Target: e.Target, Kind: "message", Text: "later task", When: "after_current_run"}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "gate"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	until(t, "both runs settled", func() bool { return !e.State().Active && e.State().Pending == 0 })
	if requests.Load() != 3 {
		t.Fatalf("requests=%d", requests.Load())
	}
	if len(seen) != 3 || len(seen[0]) != 1 || seen[0][0] != "start task" {
		t.Fatalf("run-initial input: %q", seen)
	}
	if len(seen[1]) != 3 || seen[1][0] != "start task" || seen[1][1] != harness.MidRunPrefix+"steer now" {
		t.Fatalf("mid-run arrivals: %q", seen[1])
	}
	if !strings.HasPrefix(seen[1][2], harness.MidRunPrefix+harness.PeerEnvelopePrefix) || !strings.HasSuffix(seen[1][2], "\n\npeer steer") {
		t.Fatalf("peer arrival marker/envelope: %q", seen[1][2])
	}
	if last := seen[2][len(seen[2])-1]; last != "later task" {
		t.Fatalf("deferred run-initial input marked: %q", last)
	}
	records, err := s.History(e.Session.ID)
	if err != nil {
		t.Fatal(err)
	}
	var stored, admitted string
	for _, r := range records {
		if r.Kind == "message" {
			var m harness.Message
			if err := json.Unmarshal(r.Data, &m); err == nil && m.Role == "user" && strings.HasSuffix(m.Content, "steer now") {
				stored = m.Content
			}
		}
		if r.Kind == "incoming_message" {
			var c harness.Command
			if err := json.Unmarshal(r.Data, &c); err == nil && c.Caller == "tui" && c.ID == "steer" {
				admitted = c.Text
			}
		}
	}
	if stored != harness.MidRunPrefix+"steer now" || admitted != "steer now" {
		t.Fatalf("stored=%q admitted=%q", stored, admitted)
	}
}

func TestInterruptedToolHistoryDoesNotReplayOnResume(t *testing.T) {
	dir := t.TempDir()
	var requests atomic.Int32
	server := inMemoryServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		var request struct {
			Messages []harness.Message `json:"messages"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Error(err)
			return
		}
		found := false
		for _, m := range request.Messages {
			found = found || (m.Role == "tool" && strings.Contains(m.Content, "UNKNOWN"))
		}
		if !found {
			t.Error("missing unknown-effect evidence in resumed context")
		}
		stream(w, harness.Message{Role: "assistant", Content: "I will inspect before considering another effect."})
	}))
	defer server.Close()
	s, e := open(t, dir, harness.Provider{BaseURL: server.URL, Model: "fixture", Client: server.Client})
	c := call("bash", `{"command":"touch must-not-replay"}`)
	if err := s.Append(e.Session.ID, "interrupted", "message", harness.Message{Role: "assistant", ToolCalls: []harness.ToolCall{c}}); err != nil {
		t.Fatal(err)
	}
	if err := s.Append(e.Session.ID, "interrupted", "tool_start", c); err != nil {
		t.Fatal(err)
	}
	if err := e.Close(); err != nil {
		t.Fatal(err)
	}
	resumed, err := harness.NewEngine(s, e.Provider, e.Session)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resumed.Close() }()
	if requests.Load() != 0 || resumed.State().Active {
		t.Fatal("reopening started inference")
	}
	if _, err := resumed.Execute(harness.Command{Caller: "tui", ID: "continue", Target: resumed.Target, Kind: "message", Text: "Inspect current state before continuing."}); err != nil {
		t.Fatal(err)
	}
	until(t, "continuation", func() bool { return !resumed.State().Active })
	if _, err := os.Stat(filepath.Join(dir, "must-not-replay")); !os.IsNotExist(err) {
		t.Fatalf("replayed old call: %v", err)
	}
	if requests.Load() != 1 || resumed.State().LastError != "" {
		t.Fatalf("continuation: %+v", resumed.State())
	}
}

func TestProviderToolDefinitions(t *testing.T) {
	for _, tc := range []struct {
		name  string
		tools []json.RawMessage
		want  string
	}{
		{"default", nil, "read"},
		{"disabled", []json.RawMessage{}, ""},
		{"custom", []json.RawMessage{json.RawMessage(`{"type":"function","function":{"name":"custom","parameters":{"type":"object"}}}`)}, "custom"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := completionServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var input map[string]json.RawMessage
				if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
					t.Fatal(err)
				}
				tools, present := input["tools"]
				if tc.want == "" {
					if present {
						t.Error("tool-free request must omit tools, not send an empty array or null")
						w.WriteHeader(http.StatusBadRequest)
						return
					}
				} else if !present || !strings.Contains(string(tools), `"name":"`+tc.want+`"`) {
					t.Errorf("expected %s tool in request: %s", tc.want, tools)
				}
				stream(w, harness.Message{Role: "assistant", Content: "accepted"})
			}))
			defer server.Close()
			p := harness.Provider{BaseURL: server.URL, Client: server.Client, Model: "Aboleth", Tools: tc.tools}
			if _, err := p.Complete(context.Background(), []harness.Message{{Role: "user", Content: "summarize"}}, nil); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestProviderErrorDiagnostics(t *testing.T) {
	for _, tc := range []struct {
		name string
		body string
		want []string
	}{
		{"litellm", `{"error":{"message":"litellm.BadRequestError: tools must be a non-empty array","type":"invalid_request_error","code":"invalid_value","param":"tools"}}`, []string{`message="litellm.BadRequestError: tools must be a non-empty array"`, `type="invalid_request_error"`, `code="invalid_value"`, `param="tools"`}},
		{"redaction", `{"error":{"message":"rejected max_tokens=2048; client-key session-private Bearer upstream-credential Authorization: Bearer second-credential password='two word password' https://gateway.invalid/?key=url-credential; echoed private user text","type":"bad_request","metadata":{"secret":"nested-private"}},"headers":{"token":"header-private"}}`, []string{"max_tokens=2048", "[redacted]", "[credential withheld]", "[URL withheld]", "[request content withheld]"}},
		{"request dump", `{"error":{"message":"unsupported max_tokens; request body: {private-request-dump}","param":"max_tokens"}}`, []string{"unsupported max_tokens", "[request details withheld]", `param="max_tokens"`}},
		{"all fields", `{"error":{"message":"bad value","type":"client-key","code":"session-private","param":"Bearer upstream-credential"}}`, []string{`type="[redacted]"`, `code="[redacted]"`, `param="[credential withheld]"`}},
		{"terminal control", `{"error":{"message":"bad value\u001b[31m\nsecond line"}}`, []string{`\x1b[31m\nsecond line`}},
		{"html", `<html>private-proxy-dump</html>`, []string{"body withheld"}},
		{"malformed", `{"error":{"message":"private-proxy-dump`, []string{"body withheld"}},
		{"unfamiliar", `{"error":{"diagnostics":"private-proxy-dump","message":{"secret":"nested-private"}}}`, []string{"body withheld"}},
		{"body limit", strings.Repeat(" ", 16384-len(`{"error":{"message":"at read limit"}}`)) + `{"error":{"message":"at read limit"}}`, []string{`message="at read limit"`}},
		{"body limit plus one", strings.Repeat(" ", 16385-len(`{"error":{"message":"beyond read limit"}}`)) + `{"error":{"message":"beyond read limit"}}`, []string{"too large", "body withheld"}},
		{"oversized", `{"error":{"message":"` + strings.Repeat("private-proxy-dump", 1100) + `"}}`, []string{"too large", "body withheld"}},
		{"long message", `{"error":{"message":"` + strings.Repeat("x", 1500) + ` client-key"}}`, []string{"[truncated]"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls int
			server := completionServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				calls++
				w.WriteHeader(http.StatusBadRequest)
				_, _ = io.WriteString(w, tc.body)
			}))
			defer server.Close()
			p := harness.Provider{BaseURL: server.URL, Model: "Aboleth", APIKey: "client-key", SessionID: "session-private", Client: server.Client}
			answer, err := p.Complete(context.Background(), []harness.Message{{Role: "user", Content: "private user text"}}, nil)
			if err == nil {
				t.Fatal("HTTP 400 reported success")
			}
			text := err.Error()
			if answer.Diagnostic == nil || answer.Diagnostic.HTTPStatus != 400 || answer.Diagnostic.Error == "" || len(answer.Diagnostic.Frames) != 0 {
				t.Fatal("HTTP rejection evidence missing or raw body captured")
			}
			for _, want := range append(tc.want, "provider HTTP 400 (no automatic retry)") {
				if !strings.Contains(text, want) {
					t.Errorf("error missing %q: %q", want, text)
				}
			}
			for _, secret := range []string{"client-key", "session-private", "upstream-credential", "second-credential", "two word password", "url-credential", "private user text", "nested-private", "header-private", "private-request-dump", "private-proxy-dump", "\x1b", "\n"} {
				if strings.Contains(text, secret) {
					t.Errorf("error exposed secret/control %q", secret)
				}
			}
			if calls != 1 || len(text) > 2200 {
				t.Fatalf("unexpected retries or unbounded diagnostic: calls=%d bytes=%d", calls, len(text))
			}
		})
	}
}

func TestProviderInterleavedDeltasAndIncompleteOutput(t *testing.T) {
	for _, finish := range []string{"tool_calls", "length", ""} {
		t.Run("finish="+finish, func(t *testing.T) {
			server := inMemoryServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = io.WriteString(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"reasoning_content\":\"plan\",\"tool_calls\":[{\"index\":1,\"id\":\"b\",\"function\":{\"name\":\"read\",\"arguments\":\"{\\\"path\\\":\"}},{\"index\":0,\"id\":\"a\",\"function\":{\"name\":\"read\",\"arguments\":\"{\\\"path\\\":\"}}]}}]}\n\n")
				_, _ = io.WriteString(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"tool_calls\":[{\"index\":0,\"function\":{\"arguments\":\"\\\"first\\\"}\"}},{\"index\":1,\"function\":{\"arguments\":\"\\\"second\\\"}\"}}]},\"finish_reason\":\""+finish+"\"}]}\n\ndata: [DONE]\n\n")
			}))
			defer server.Close()
			message, err := (harness.Provider{BaseURL: server.URL, Model: "fixture", Client: server.Client}).Complete(context.Background(), nil, nil)
			if finish != "tool_calls" {
				if err == nil {
					t.Fatal("accepted incomplete output")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if message.ReasoningContent != "plan" || len(message.ToolCalls) != 2 || message.ToolCalls[0].ID != "a" || message.ToolCalls[0].Function.Arguments != `{"path":"first"}` || message.ToolCalls[1].Function.Arguments != `{"path":"second"}` {
				t.Fatalf("assembled: %+v", message)
			}
		})
	}
}

func TestToolArgumentValidationPreservesFiles(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "file"), []byte("repeat repeat"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, args := range []string{`{"path":"file","old":"repeat","new":"x"}`, `{"path":"file","old":"absent","new":"x"}`, `{"path":"file","old":"repeat repeat","new":null}`, `{"path":"file","old":"repeat repeat","new":"x","unexpected":true}`} {
		if _, err := harness.RunTool(context.Background(), dir, call("edit", args), nil); err == nil {
			t.Fatalf("invalid edit accepted: %s", args)
		}
	}
	b, err := os.ReadFile(filepath.Join(dir, "file"))
	if err != nil || string(b) != "repeat repeat" {
		t.Fatalf("file changed: %q %v", b, err)
	}
}

func TestInterruptStopsOwnedShellAndFurtherDispatch(t *testing.T) {
	dir := t.TempDir()
	server := inMemoryServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		stream(w, harness.Message{Role: "assistant", ToolCalls: []harness.ToolCall{
			call("bash", `{"command":"touch started; while ! test -f gate; do sleep 0.01; done; touch bash-finished"}`),
			call("write", `{"path":"must-not-dispatch","content":"wrong"}`),
		}})
	}))
	defer server.Close()
	_, e := open(t, dir, harness.Provider{BaseURL: server.URL, Model: "fixture", Client: server.Client})
	if _, err := e.Execute(harness.Command{Caller: "tui", ID: "start", Target: e.Target, Kind: "message", Text: "Start fixture tools."}); err != nil {
		t.Fatal(err)
	}
	until(t, "owned bash running", func() bool { _, err := os.Stat(filepath.Join(dir, "started")); return err == nil })
	interrupt := harness.Command{Caller: "tui", ID: "interrupt", Target: e.Target, Kind: "interrupt"}
	if _, err := e.Execute(interrupt); err != nil {
		t.Fatal(err)
	}
	until(t, "interrupted turn settled", func() bool { return !e.State().Active })
	if e.State().LastError == "" {
		t.Fatal("interruption was reported as success")
	}
	if err := os.WriteFile(filepath.Join(dir, "gate"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"bash-finished", "must-not-dispatch"} {
		if _, err := os.Stat(filepath.Join(dir, name)); !os.IsNotExist(err) {
			t.Fatalf("effect after interruption: %s, %v", name, err)
		}
	}
}

// TestRunPhasesReportLoopActivity pins what the status meter consumes: while
// a dispatched tool is blocked the state says running with the tool's name,
// and a settled run leaves no phase behind. The blocked tool makes both
// observations deterministic.
// TestCompleteClassifiesDeltaKinds pins the stream contract the activity meter
// reads: reasoning fragments are reported as reasoning before any answer text,
// answer text as content, and tool-call fragments as composition. The engine
// maps these to thinking/writing/calling, so the classification is the only
// place model activity is directly observable.
func TestCompleteClassifiesDeltaKinds(t *testing.T) {
	server := inMemoryServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		frames := []string{
			`{"choices":[{"index":0,"delta":{"reasoning_content":"plan"}}]}`,
			`{"choices":[{"index":0,"delta":{"content":"Hel"}}]}`,
			`{"choices":[{"index":0,"delta":{"content":"lo"}}]}`,
			`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"a","type":"function","function":{"name":"read","arguments":"{}"}}]},"finish_reason":"tool_calls"}]}`,
		}
		for _, f := range frames {
			_, _ = io.WriteString(w, "data: "+f+"\n\n")
		}
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
	}))
	defer server.Close()
	var kinds []string
	message, err := (harness.Provider{BaseURL: server.URL, Model: "fixture", Client: server.Client}).Complete(context.Background(), nil, func(kind harness.DeltaKind, text string) {
		name := map[harness.DeltaKind]string{harness.DeltaContent: "content", harness.DeltaReasoning: "reasoning", harness.DeltaToolCall: "call"}[kind]
		if name == "" {
			t.Errorf("unknown delta kind %d", kind)
		}
		kinds = append(kinds, name+" "+text)
	})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"reasoning plan", "content Hel", "content lo", "call "}
	if len(kinds) != len(want) {
		t.Fatalf("kinds = %v, want %v", kinds, want)
	}
	for i := range want {
		if kinds[i] != want[i] {
			t.Fatalf("kinds = %v, want %v", kinds, want)
		}
	}
	if message.ReasoningContent != "plan" || message.Content != "Hello" || len(message.ToolCalls) != 1 {
		t.Fatalf("assembly disturbed by kind reporting: %+v", message)
	}
}

func TestRunPhasesReportLoopActivity(t *testing.T) {
	dir := t.TempDir()
	server := inMemoryServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if _, err := os.Stat(filepath.Join(dir, "gate")); err != nil {
			stream(w, harness.Message{Role: "assistant", ToolCalls: []harness.ToolCall{
				call("bash", `{"command":"touch started; while ! test -f gate; do sleep 0.01; done; echo gated"}`),
			}})
			return
		}
		stream(w, harness.Message{Role: "assistant", Content: "done"})
	}))
	defer server.Close()
	_, e := open(t, dir, harness.Provider{BaseURL: server.URL, Model: "fixture", Client: server.Client})
	if _, err := e.Execute(harness.Command{Caller: "tui", ID: "phases", Target: e.Target, Kind: "message", Text: "run the gated tool"}); err != nil {
		t.Fatal(err)
	}
	until(t, "running phase reported with its tool", func() bool {
		s := e.State()
		return s.Active && s.Phase == harness.PhaseRunning && s.Tool == "bash"
	})
	if err := os.WriteFile(filepath.Join(dir, "gate"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	until(t, "completed turn", func() bool { return !e.State().Active })
	if got := e.State().Phase; got != "" {
		t.Fatalf("settled run kept a phase: %q", got)
	}
}

func TestToolOutcomeRecordsStructuredResults(t *testing.T) {
	dir := t.TempDir()
	// Successful output containing the word "error" must stay a success; only
	// the structured outcome record decides the mark, never result text.
	if err := os.WriteFile(filepath.Join(dir, "value"), []byte("error-looking but fine\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var requests atomic.Int32
	var calls []harness.ToolCall
	server := inMemoryServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if requests.Add(1) == 1 {
			calls = []harness.ToolCall{
				call("read", `{"path":"value"}`),
				call("bash", `{"command":"exit 3"}`),
			}
			stream(w, harness.Message{Role: "assistant", ToolCalls: calls})
			return
		}
		stream(w, harness.Message{Role: "assistant", Content: "done"})
	}))
	defer server.Close()
	s, e := open(t, dir, harness.Provider{BaseURL: server.URL + "/v1", Model: "fixture", Client: server.Client})
	if _, err := e.Execute(harness.Command{Caller: "tui", ID: "outcomes", Target: e.Target, Kind: "message", Text: "run tools"}); err != nil {
		t.Fatal(err)
	}
	until(t, "completed turn", func() bool { return !e.State().Active })
	if e.State().LastError != "" {
		t.Fatal(e.State().LastError)
	}
	records, err := s.History(e.Session.ID)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	previous := ""
	for _, r := range records {
		if r.Kind != "tool_outcome" {
			previous = r.Kind
			continue
		}
		var o harness.ToolOutcome
		if err := json.Unmarshal(r.Data, &o); err != nil {
			t.Fatal(err)
		}
		if previous != "message" {
			t.Fatalf("outcome %s not stored after its result message (previous %q)", o.CallID, previous)
		}
		got[o.CallID] = o.Outcome
		previous = r.Kind
	}
	if len(calls) != 2 || got[calls[0].ID] != "success" || got[calls[1].ID] != "error" {
		t.Fatalf("outcomes: calls=%d got=%v", len(calls), got)
	}
}

func TestEphemeralStoreDoesNotSaveHistory(t *testing.T) {
	directory := filepath.Join(t.TempDir(), "must-not-create")
	s, err := harness.OpenStore(directory, true)
	if err != nil {
		t.Fatal(err)
	}
	session, err := s.Create(directory, "fixture")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Append(session.ID, "run", "message", harness.Message{Role: "user", Content: "ephemeral"}); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(directory); !os.IsNotExist(err) {
		t.Fatalf("ephemeral history created on disk: %v", err)
	}
}
