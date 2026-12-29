package harness_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/kybernata/ky/internal/harness"
)

func native(t *testing.T, e *harness.Engine, directory string) (*harness.Native, *http.Client) {
	t.Helper()
	n, err := harness.Listen(e, directory)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = n.Close() })
	transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", n.Socket)
	}}
	t.Cleanup(transport.CloseIdleConnections)
	return n, &http.Client{Transport: transport}
}

func runtimeDirectory(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "kym-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

func messageRequest(t *testing.T, c *http.Client, method, path string, input any, output any) int {
	t.Helper()
	b, err := json.Marshal(input)
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequest(method, "http://native"+path, bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if output != nil {
		if err = json.NewDecoder(resp.Body).Decode(output); err != nil {
			t.Fatal(err)
		}
	}
	return resp.StatusCode
}

func TestMessageTimingAndSnapshotBoundaries(t *testing.T) {
	first, release := make(chan struct{}), make(chan struct{})
	second, releaseSecond := make(chan struct{}), make(chan struct{})
	var requests atomic.Int32
	var session string
	server := completionServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.UserAgent() != "ky/0.1-dev" || r.Header.Get("x-opencode-session") != session {
			t.Error("provider requests must identify Ky and retain the conversation session header")
		}
		var input struct {
			Messages []harness.Message `json:"messages"`
		}
		if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
			t.Errorf("provider body: %v", err)
			return
		}
		contents := ""
		for _, m := range input.Messages {
			contents += m.Content + "\n"
		}
		switch requests.Add(1) {
		case 1:
			close(first)
			<-release
			stream(w, harness.Message{Role: "assistant", ToolCalls: []harness.ToolCall{call("bash", `{"command":"printf batch-one"}`), call("bash", `{"command":"printf batch-two"}`)}})
		case 2:
			if strings.Contains(contents, "DEFERRED-X") || !strings.Contains(contents, "DEFAULT-Y") {
				t.Error("wrong timing input", contents)
			}
			if len(input.Messages) < 3 || input.Messages[len(input.Messages)-2].Role != "tool" || input.Messages[len(input.Messages)-3].Role != "tool" {
				t.Error("message split tool batch")
			}
			close(second)
			<-releaseSecond
			stream(w, harness.Message{Role: "assistant", ToolCalls: []harness.ToolCall{call("read", `{"path":"missing-file"}`)}})
		case 3:
			if strings.Contains(contents, "DEFERRED-X") || !strings.Contains(contents, "POST-SNAPSHOT-Z") || !strings.Contains(contents, "Tool error:") {
				t.Error("continuation/boundary/tool-error behavior", contents)
			}
			stream(w, harness.Message{Role: "assistant", Content: "current run settled"})
		case 4:
			if !strings.Contains(contents, "DEFERRED-X") {
				t.Error("deferred message missing")
			}
			stream(w, harness.Message{Role: "assistant", Content: "later run settled"})
		default:
			t.Error("unexpected provider call")
		}
	}))
	defer server.Close()
	s, e := open(t, t.TempDir(), harness.Provider{BaseURL: server.URL, Model: "synthetic", Client: server.Client})
	session = e.Session.ID
	_, client := native(t, e, runtimeDirectory(t))
	seed := harness.Command{Caller: "test", ID: "seed", Target: e.Target, Kind: "message", Text: "start"}
	if _, err := e.Execute(seed); err != nil {
		t.Fatal(err)
	}
	<-first
	run := e.State().RunID
	if run == "" {
		t.Fatal("active without run ID")
	}
	x := harness.Command{Caller: "test", ID: "x", Target: e.Target, Kind: "message", Text: "DEFERRED-X", When: "after_current_run"}
	y := harness.Command{Caller: "test", ID: "y", Target: e.Target, Kind: "message", Text: "DEFAULT-Y"}
	var receipt harness.MessageReceipt
	if status := messageRequest(t, client, "POST", "/v2/commands", x, &receipt); status != 200 || receipt.Delivery.Wait != run {
		t.Fatal(status, receipt)
	}
	if status := messageRequest(t, client, "POST", "/v2/commands", y, &receipt); status != 200 {
		t.Fatal(status)
	}
	sequence := receipt.Admission.Sequence
	y.When = "next_model_boundary"
	if status := messageRequest(t, client, "POST", "/v2/commands", y, &receipt); status != 200 || receipt.Admission.Sequence != sequence {
		t.Fatal("default did not deduplicate", status, receipt)
	}
	close(release)
	<-second
	z := harness.Command{Caller: "test", ID: "z", Target: e.Target, Kind: "message", Text: "POST-SNAPSHOT-Z"}
	if _, err := e.Execute(z); err != nil {
		t.Fatal(err)
	}
	close(releaseSecond)
	until(t, "all runs settled", func() bool { return !e.State().Active })
	if requests.Load() != 4 {
		t.Fatal(requests.Load())
	}
	rx, _ := s.Lookup("test", "x")
	ry, _ := s.Lookup("test", "y")
	rz, _ := s.Lookup("test", "z")
	if ry.RunID != run || rz.RunID != run || rx.RunID == run || rx.HistorySequence <= rz.HistorySequence || rx.Sequence >= ry.Sequence {
		t.Fatal("run/order evidence", rx, ry, rz)
	}
	for _, mutation := range []func(*harness.Command){func(c *harness.Command) { c.Text = "changed" }, func(c *harness.Command) { c.When = "after_current_run" }, func(c *harness.Command) { c.Target.Execution = "other" }, func(c *harness.Command) { c.Source = &harness.Source{Kind: "ky_agent", Target: e.Target} }, func(c *harness.Command) {
		c.InReplyTo = &harness.MessageReference{Target: e.Target, Caller: "test", ID: "x"}
	}} {
		changed := y
		mutation(&changed)
		if status := messageRequest(t, client, "POST", "/v2/commands", changed, nil); status != 409 {
			t.Fatal("key mutation admitted", status)
		}
	}
	if status := messageRequest(t, client, "GET", "/v2/receipt?caller_id=test&command_id=x", nil, &receipt); status != 200 || receipt.Run.State != "settled" || receipt.Delivery.State != "included" {
		t.Fatal(status, receipt)
	}
}

func TestMessageFailureHoldAndExecutionEnd(t *testing.T) {
	for _, interrupt := range []bool{false, true} {
		t.Run(fmt.Sprint("interrupt=", interrupt), func(t *testing.T) {
			entered, release := make(chan struct{}), make(chan struct{})
			var requests atomic.Int32
			server := completionServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if requests.Add(1) == 1 {
					close(entered)
					<-release
					if !interrupt {
						w.WriteHeader(503)
						return
					}
				}
				stream(w, harness.Message{Role: "assistant", Content: "settled"})
			}))
			defer server.Close()
			s, e := open(t, t.TempDir(), harness.Provider{BaseURL: server.URL, Model: "synthetic", Client: server.Client})
			n, client := native(t, e, runtimeDirectory(t))
			seed := harness.Command{Caller: "test", ID: "seed", Target: e.Target, Kind: "message", Text: "start"}
			if _, err := e.Execute(seed); err != nil {
				t.Fatal(err)
			}
			<-entered
			x := harness.Command{Caller: "test", ID: "x", Target: e.Target, Kind: "message", Text: "held deferred", When: "after_current_run"}
			y := harness.Command{Caller: "test", ID: "y", Target: e.Target, Kind: "message", Text: "held default"}
			for _, c := range []harness.Command{x, y} {
				if _, err := e.Execute(c); err != nil {
					t.Fatal(err)
				}
			}
			if interrupt {
				if _, err := e.Execute(harness.Command{Caller: "test", ID: "stop", Target: e.Target, Kind: "interrupt"}); err != nil {
					t.Fatal(err)
				}
			}
			close(release)
			until(t, "failure holds pending", func() bool { return !e.State().Active })
			var receipt harness.MessageReceipt
			for range 3 {
				messageRequest(t, client, "GET", "/v2/state", nil, nil)
				messageRequest(t, client, "GET", "/v2/messages", nil, nil)
				if status := messageRequest(t, client, "POST", "/v2/commands", x, &receipt); status != 200 || receipt.Delivery.Reason != "previous_run_failed_or_interrupted" {
					t.Fatal(status, receipt)
				}
			}
			if e.State().Active || requests.Load() != 1 {
				t.Fatal("observation or duplicate woke owner")
			}
			wake := harness.Command{Caller: "test", ID: "wake", Target: e.Target, Kind: "message", Text: "deliberate wake"}
			if _, err := e.Execute(wake); err != nil {
				t.Fatal(err)
			}
			until(t, "wake settled", func() bool { return !e.State().Active })
			rx, _ := s.Lookup("test", "x")
			ry, _ := s.Lookup("test", "y")
			if rx.Delivery != "included" || ry.RunID != rx.RunID || rx.HistorySequence >= ry.HistorySequence {
				t.Fatal(rx, ry)
			}
			// A pending command can survive evidence retention, but not execution.
			if err := e.Close(); err != nil {
				t.Fatal(err)
			}
			_ = n.Close()
			old := x
			old.ID = "ended"
			old.Text = "must not replay"
			if _, err := s.Admit(old); err != nil {
				t.Fatal(err)
			} // Simulate durable admission before owner crash.
			resumed, err := harness.NewEngine(s, e.Provider, e.Session)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = resumed.Close() }()
			_, newClient := native(t, resumed, runtimeDirectory(t))
			if status := messageRequest(t, newClient, "GET", "/v2/receipt?caller_id=test&command_id=ended", nil, &receipt); status != 200 || receipt.Delivery.State != "not_included_execution_ended" {
				t.Fatal(status, receipt)
			}
			if status := messageRequest(t, newClient, "POST", "/v2/commands", old, &receipt); status != 200 || receipt.Delivery.State != "not_included_execution_ended" {
				t.Fatal("old exact duplicate", status, receipt)
			}
			old.ID = "new-stale"
			if status := messageRequest(t, newClient, "POST", "/v2/commands", old, nil); status != 409 {
				t.Fatal("stale target accepted", status)
			}
			if resumed.State().Active || requests.Load() != 2 {
				t.Fatal("resume replayed pending")
			}
		})
	}
}

func TestModelToolsReplyAndLostAdmissionInspection(t *testing.T) {
	directory := runtimeDirectory(t)
	var a, b *harness.Engine
	var recipient harness.Recipient
	var aRequests, bRequests, posts atomic.Int32
	bServer := completionServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		switch bRequests.Add(1) {
		case 1:
			stream(w, harness.Message{Role: "assistant", ToolCalls: []harness.ToolCall{call("read", `{"path":"own-context"}`)}})
		case 2:
			snapshot, err := b.Messages()
			if err != nil {
				t.Error(err)
				return
			}
			incoming := snapshot.Incoming[0].Command
			args, _ := json.Marshal(map[string]any{"reference": harness.MessageReference{Target: incoming.Target, Caller: incoming.Caller, ID: incoming.ID}, "text": "negative answer from B own context: -17"})
			stream(w, harness.Message{Role: "assistant", ToolCalls: []harness.ToolCall{call("reply", string(args))}})
		default:
			stream(w, harness.Message{Role: "assistant", Content: "ordinary output is not another send"})
		}
	}))
	defer bServer.Close()
	bDir := t.TempDir()
	if err := os.WriteFile(bDir+"/own-context", []byte("negative input -17"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, b = open(t, bDir, harness.Provider{BaseURL: bServer.URL, Model: "synthetic", Client: bServer.Client})
	n, _ := native(t, b, directory)
	// A real Unix HTTP proxy forwards one admission, then destroys its reply.
	// The sender must inspect its saved key, not issue another POST.
	proxySocket := directory + "/loss.sock"
	listener, err := net.Listen("unix", proxySocket)
	if err != nil {
		t.Fatal(err)
	}
	transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", n.Socket)
	}}
	t.Cleanup(transport.CloseIdleConnections)
	u, _ := url.Parse("http://native")
	proxy := httputil.NewSingleHostReverseProxy(u)
	proxy.Transport = transport
	proxy.ModifyResponse = func(response *http.Response) error {
		if response.Request.Method == "POST" {
			posts.Add(1)
			_ = response.Body.Close()
			response.Body = io.NopCloser(strings.NewReader("malformed lost receipt"))
			response.ContentLength = -1
			response.Header.Del("Content-Length")
		}
		return nil
	}
	proxyServer := &http.Server{Handler: proxy}
	go func() { _ = proxyServer.Serve(listener) }()
	t.Cleanup(func() { _ = proxyServer.Close() })
	recipient = harness.Recipient{Target: b.Target, Socket: proxySocket}
	aServer := completionServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var input struct {
			Messages []harness.Message `json:"messages"`
		}
		if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
			t.Errorf("A provider body: %v", err)
			return
		}
		switch aRequests.Add(1) {
		case 1:
			stream(w, harness.Message{Role: "assistant", ToolCalls: []harness.ToolCall{call("list_recipients", `{}`)}})
		case 2:
			args, _ := json.Marshal(map[string]any{"to": recipient, "text": "Which negative input?"})
			stream(w, harness.Message{Role: "assistant", ToolCalls: []harness.ToolCall{call("send_message", string(args))}})
		case 3:
			snapshot, err := a.Messages()
			if err != nil {
				t.Error(err)
				return
			}
			if len(snapshot.Outgoing) != 1 || snapshot.Outgoing[0].Phase != "uncertain" {
				t.Error("lost receipt not uncertain", snapshot)
			}
			args, _ := json.Marshal(map[string]any{"reference": snapshot.Outgoing[0].Reference})
			stream(w, harness.Message{Role: "assistant", ToolCalls: []harness.ToolCall{call("inspect_message", string(args))}})
		default:
			stream(w, harness.Message{Role: "assistant", Content: "incorporated peer answer; no automatic outbound prose"})
		}
	}))
	defer aServer.Close()
	_, a = open(t, t.TempDir(), harness.Provider{BaseURL: aServer.URL, Model: "synthetic", Client: aServer.Client})
	native(t, a, directory)
	if _, err = a.Execute(harness.Command{Caller: "test", ID: "start", Target: a.Target, Kind: "message", Text: "ask B"}); err != nil {
		t.Fatal(err)
	}
	until(t, "reply included and settled", func() bool {
		snapshot, err := a.Messages()
		return err == nil && len(snapshot.Incoming) == 2 && !a.State().Active && !b.State().Active
	})
	as, err := a.Messages()
	if err != nil {
		t.Fatal(err)
	}
	bs, err := b.Messages()
	if err != nil {
		t.Fatal(err)
	}
	if posts.Load() != 1 || len(as.Outgoing) != 1 || len(bs.Outgoing) != 1 || as.Outgoing[0].Phase != "admitted" {
		t.Fatal("inspection resent or failed", posts.Load(), as, bs)
	}
	question, answer := as.Outgoing[0], bs.Outgoing[0]
	if answer.Command.InReplyTo == nil || *answer.Command.InReplyTo != question.Reference || answer.Command.Target != a.Target || answer.Command.Source.Target != b.Target {
		t.Fatal("reply relation/source", answer)
	}
	if bs.Incoming[0].Attribution.Basis != "declared_local_client" || question.Binding != "native_runtime_tool_context" {
		t.Fatal("provenance upgraded", bs, question)
	}
	if bs.Incoming[0].Delivery.State != "included" || as.Incoming[1].Delivery.State != "included" {
		t.Fatal("communication not included")
	}
}

func TestReplyRefusesReplacementSourceExecution(t *testing.T) {
	directory := runtimeDirectory(t)
	var calls atomic.Int32
	serverA := completionServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		stream(w, harness.Message{Role: "assistant", Content: "unexpected"})
	}))
	defer serverA.Close()
	storeA, a := open(t, t.TempDir(), harness.Provider{BaseURL: serverA.URL, Model: "synthetic", Client: serverA.Client})
	aNative, _ := native(t, a, directory)
	entered, release := make(chan struct{}), make(chan struct{})
	var incoming harness.Command
	var requests atomic.Int32
	serverB := completionServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if requests.Add(1) == 1 {
			close(entered)
			<-release
			args, _ := json.Marshal(map[string]any{"reference": harness.MessageReference{Target: incoming.Target, Caller: incoming.Caller, ID: incoming.ID}, "text": "must not reach replacement"})
			stream(w, harness.Message{Role: "assistant", ToolCalls: []harness.ToolCall{call("reply", string(args))}})
		} else {
			stream(w, harness.Message{Role: "assistant", Content: "stale reply refused"})
		}
	}))
	defer serverB.Close()
	_, b := open(t, t.TempDir(), harness.Provider{BaseURL: serverB.URL, Model: "synthetic", Client: serverB.Client})
	native(t, b, directory)
	incoming = harness.Command{Caller: "peer", ID: "question", Target: b.Target, Kind: "message", Text: "question", Source: &harness.Source{Kind: "ky_agent", Target: a.Target}}
	if _, err := b.Execute(incoming); err != nil {
		t.Fatal(err)
	}
	<-entered
	if err := a.Close(); err != nil {
		t.Fatal(err)
	}
	if err := aNative.Close(); err != nil {
		t.Fatal(err)
	}
	resumed, err := harness.NewEngine(storeA, a.Provider, a.Session)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resumed.Close() }()
	native(t, resumed, directory)
	close(release)
	until(t, "stale reply settled", func() bool { return !b.State().Active })
	snapshot, err := b.Messages()
	if err != nil {
		t.Fatal(err)
	}
	if len(snapshot.Outgoing) != 0 || calls.Load() != 0 || resumed.State().Pending != 0 {
		t.Fatal("reply followed replacement execution")
	}
	history, err := b.Store.History(b.Session.ID)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, record := range history {
		if record.Kind == "message" && strings.Contains(string(record.Data), "Tool error: stale_or_wrong_target") {
			found = true
		}
	}
	if !found {
		t.Fatal("no explicit stale refusal")
	}
}

func TestUnknownSendingToolRetainsOriginalReferenceOnResume(t *testing.T) {
	var expected []harness.MessageReference
	server := completionServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var input struct {
			Messages []harness.Message `json:"messages"`
		}
		if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
			t.Error(err)
			return
		}
		var unknown []string
		for _, m := range input.Messages {
			if m.Role == "tool" && strings.Contains(m.Content, "UNKNOWN") {
				unknown = append(unknown, m.Content)
			}
		}
		if len(unknown) != len(expected) {
			t.Errorf("got %d unknown results, want %d", len(unknown), len(expected))
		} else {
			for i, ref := range expected {
				encoded, err := json.Marshal(ref)
				if err != nil {
					t.Error(err)
					continue
				}
				if !strings.Contains(unknown[i], string(encoded)) {
					t.Errorf("unknown result %d lost its owning run's original send reference: got %s; want %s", i, unknown[i], encoded)
				}
			}
		}
		stream(w, harness.Message{Role: "assistant", Content: "inspect original send; no replay"})
	}))
	defer server.Close()
	s, e := open(t, t.TempDir(), harness.Provider{BaseURL: server.URL, Model: "synthetic", Client: server.Client})
	originalCall := call("send_message", `{"to":{},"text":"original"}`)
	for _, run := range []string{"first-interrupted-run", "later-interrupted-run"} {
		// Providers may reuse this call ID in a different run. Each unresolved
		// call must retain its own qualified send, even after intentional resume.
		c := harness.Command{Caller: "original-caller", ID: run + "-send", Target: harness.Target{Store: "peer-store", Conversation: "peer-conversation", Execution: run + "-peer-execution"}, Kind: "message", Text: "original", When: "next_model_boundary", Source: &harness.Source{Kind: "ky_agent", Target: e.Target, RunID: run, ToolCallID: originalCall.ID}}
		ref := harness.MessageReference{Target: c.Target, Caller: c.Caller, ID: c.ID}
		expected = append(expected, ref)
		if err := s.Append(e.Session.ID, run, "message", harness.Message{Role: "assistant", ToolCalls: []harness.ToolCall{originalCall}}); err != nil {
			t.Fatal(err)
		}
		if err := s.Append(e.Session.ID, run, "outgoing_send", harness.OutgoingSend{Reference: ref, Command: c, Phase: "dispatch_entered", Binding: "native_runtime_tool_context"}); err != nil {
			t.Fatal(err)
		}
	}
	if err := e.Close(); err != nil {
		t.Fatal(err)
	}
	resumed, err := harness.NewEngine(s, e.Provider, e.Session)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resumed.Close() }()
	if _, err = resumed.Execute(harness.Command{Caller: "test", ID: "continue", Target: resumed.Target, Kind: "message", Text: "inspect the previous unknown result"}); err != nil {
		t.Fatal(err)
	}
	until(t, "resume settled", func() bool { return !resumed.State().Active })
	snapshot, err := resumed.Messages()
	if err != nil {
		t.Fatal(err)
	}
	if len(snapshot.Outgoing) != len(expected) {
		t.Fatal("resume replayed or rewrote original send", snapshot)
	}
	for i, send := range snapshot.Outgoing {
		if send.Reference != expected[i] || send.Phase != "dispatch_entered" {
			t.Fatal("resume replayed or rewrote original send", send)
		}
	}
}

func TestModelIdentitySelfDiscoveryAndResume(t *testing.T) {
	type recipient struct {
		harness.Recipient
		IsSelf bool `json:"is_self"`
	}
	var sent atomic.Bool
	provider := completionServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var input struct {
			Messages []harness.Message `json:"messages"`
			Tools    []struct {
				Function struct {
					Name string `json:"name"`
				} `json:"function"`
			} `json:"tools"`
		}
		if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
			t.Error(err)
			return
		}
		names := map[string]bool{}
		for _, tool := range input.Tools {
			names[tool.Function.Name] = true
		}
		for _, name := range []string{"read", "edit", "write", "bash", "whoami", "list_recipients", "send_message", "inspect_message", "reply"} {
			if !names[name] {
				t.Errorf("missing advertised tool %s", name)
			}
		}
		last := input.Messages[len(input.Messages)-1]
		if last.Role == "user" && last.Content == "identify" {
			who, list := call("whoami", `{}`), call("list_recipients", `{}`)
			who.ID, list.ID = "identity-tool", "recipients-tool"
			stream(w, harness.Message{Role: "assistant", ToolCalls: []harness.ToolCall{who, list}})
			return
		}
		if last.Role == "tool" && last.ToolCallID == "recipients-tool" && !sent.Swap(true) {
			var recipients []recipient
			if err := json.Unmarshal([]byte(last.Content), &recipients); err != nil {
				t.Error(err)
				return
			}
			for _, recipient := range recipients {
				if recipient.IsSelf {
					args, _ := json.Marshal(map[string]any{"to": map[string]any{"target": recipient.Target, "socket": recipient.Socket}, "text": "intentional self message", "when": "after_current_run"})
					stream(w, harness.Message{Role: "assistant", ToolCalls: []harness.ToolCall{call("send_message", string(args))}})
					return
				}
			}
			t.Error("no sendable self recipient")
		}
		stream(w, harness.Message{Role: "assistant", Content: "identity observed"})
	}))
	defer provider.Close()
	s, a := open(t, t.TempDir(), harness.Provider{BaseURL: provider.URL, Model: "synthetic", Client: provider.Client})
	session, err := s.Create(a.Session.Directory, a.Session.Model)
	if err != nil {
		t.Fatal(err)
	}
	b, err := harness.NewEngine(s, a.Provider, session)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = b.Close() }()
	directory := runtimeDirectory(t)
	n, _ := native(t, a, directory)
	native(t, b, directory)
	probe := func(e *harness.Engine, backend string, discover bool) {
		t.Helper()
		if _, err := e.Execute(harness.Command{Caller: "test", ID: harness.ID(), Target: e.Target, Kind: "message", Text: "identify"}); err != nil {
			t.Fatal(err)
		}
		until(t, "identity probe settled", func() bool { return !e.State().Active })
		history, err := s.History(e.Session.ID)
		if err != nil {
			t.Fatal(err)
		}
		var identity struct {
			Target        harness.Target `json:"target"`
			Backend       string         `json:"backend"`
			RunID         string         `json:"run_id"`
			ToolID        string         `json:"tool_call_id"`
			Provider      string         `json:"provider"`
			Model         string         `json:"model"`
			Title         string         `json:"title"`
			Ephemeral     bool           `json:"ephemeral"`
			Executable    string         `json:"executable"`
			ResumeCommand string         `json:"resume_command"`
			MessagingPort string         `json:"messaging_port"`
			Directory     string         `json:"directory"`
			Listing       string         `json:"messaging_listing"`
		}
		var recipients []recipient
		for _, record := range history {
			var m harness.Message
			if record.Kind != "message" || json.Unmarshal(record.Data, &m) != nil || m.Role != "tool" {
				continue
			}
			if m.ToolCallID == "identity-tool" {
				var raw map[string]json.RawMessage
				if json.Unmarshal([]byte(m.Content), &raw) != nil || raw["binding"] != nil || raw["handle"] != nil {
					t.Fatalf("whoami invented remote identity or failed: %s", m.Content)
				}
				if err := json.Unmarshal([]byte(m.Content), &identity); err != nil {
					t.Fatal(err)
				}
				if identity.RunID != record.RunID || identity.RunID == "" || identity.ToolID != m.ToolCallID {
					t.Fatalf("wrong current run/tool identity: %+v", identity)
				}
			}
			if discover && m.ToolCallID == "recipients-tool" {
				if err := json.Unmarshal([]byte(m.Content), &recipients); err != nil {
					t.Fatal(err)
				}
			}
		}
		if identity.MessagingPort != e.MessagingPort {
			t.Fatalf("whoami messaging port %q; want %q", identity.MessagingPort, e.MessagingPort)
		}
		// With a port, whoami says when peers can list this session: from a
		// directory inside the Edge's scopes, after a first prompt.
		port := e.MessagingPort != ""
		if (identity.Directory == e.Session.Directory) != port || strings.Contains(identity.Listing, "first prompt") != port || strings.Contains(identity.Listing, "enabled scope") != port {
			t.Fatalf("whoami directory %q and listing note %q with port %q", identity.Directory, identity.Listing, e.MessagingPort)
		}
		if identity.Target != e.Target || identity.Backend != backend {
			t.Fatalf("wrong local identity: %+v", identity)
		}
		if identity.Provider != e.Session.Provider || identity.Model != e.Session.Model || identity.Title != e.Session.Title.Value || identity.Ephemeral != s.Ephemeral || identity.Executable != e.Executable || identity.ResumeCommand != e.ResumeCommand() {
			t.Fatalf("wrong session metadata: %+v", identity)
		}
		if discover {
			if len(recipients) != 2 {
				t.Fatalf("shared-store peers missing: %+v", recipients)
			}
			self := 0
			for _, recipient := range recipients {
				if recipient.IsSelf != (recipient.Target == e.Target) {
					t.Fatalf("wrong self marker: %+v", recipient)
				}
				if recipient.IsSelf {
					self++
				}
			}
			if self != 1 {
				t.Fatalf("self count %d", self)
			}
		}
	}
	// A named conversation reaches its own model through whoami; the untitled
	// peer reports an empty title rather than a placeholder. The title is
	// mutable native metadata, so a later resume must report the saved name.
	if _, err := a.SetTitle(harness.TitleCommand{Caller: "test", ID: harness.ID(), Target: a.Target, Title: "Identity probe", ExpectedRevision: a.State().Session.Title.Revision}); err != nil {
		t.Fatal(err)
	}
	probe(a, "standalone", true)
	probe(b, "standalone", true)
	snapshot, err := a.Messages()
	if err != nil || len(snapshot.Outgoing) != 1 || len(snapshot.Incoming) != 2 || snapshot.Incoming[1].Command.Target != a.Target || snapshot.Incoming[1].Command.Text != "intentional self message" || snapshot.Incoming[1].Delivery.State != "included" {
		t.Fatalf("self send unavailable: %+v, %v", snapshot, err)
	}
	old := a.Target
	if err := n.Close(); err != nil {
		t.Fatal(err)
	}
	if err := a.Close(); err != nil {
		t.Fatal(err)
	}
	resumed, err := harness.NewEngine(s, a.Provider, a.Session)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resumed.Close() }()
	native(t, resumed, directory)
	if resumed.Target.Store != old.Store || resumed.Target.Conversation != old.Conversation || resumed.Target.Execution == old.Execution {
		t.Fatal("invalid resume identity")
	}
	probe(resumed, "standalone", true)
	resumed.ConfigureMessagingPort(directory + "/unavailable.sock")
	probe(resumed, "port", false)
}

func TestOpaquePortReplyAndOriginalRequestRecovery(t *testing.T) {
	for _, when := range []string{"next_model_boundary", "native_default"} {
		t.Run(when, func(t *testing.T) {
			// A recipient unlike any Ky target: no peer store, conversation, execution,
			// socket, Hub ID or callback URL is available to decode.
			const opaque = "external-mailbox:invoice-42#return-token"
			dir := runtimeDirectory(t)
			l, err := net.Listen("unix", dir+"/port.sock")
			if err != nil {
				t.Fatal(err)
			}
			var sends, inspects atomic.Int32
			var ref atomic.Value
			port := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body map[string]json.RawMessage
				if json.NewDecoder(r.Body).Decode(&body) != nil {
					t.Error("bad port body")
					return
				}
				switch r.URL.Path {
				case "/bind":
					_ = json.NewEncoder(w).Encode(map[string]string{"binding": "test-source-binding", "scope": "issuer:test-scope"})
				case "/recipients":
					_ = json.NewEncoder(w).Encode(map[string]any{"items": []any{map[string]any{"handle": opaque, "is_self": true}, map[string]any{"handle": "not-a-ky-target", "is_self": false}}})
				case "/describe":
					var handle string
					_ = json.Unmarshal(body["handle"], &handle)
					if handle != opaque {
						t.Errorf("changed opaque handle: %q", handle)
					}
					_ = json.NewEncoder(w).Encode(map[string]any{"handle": opaque, "offers": []any{map[string]any{"handle": "delivery-only-offer", "timings": []string{when}}}})
				case "/reply":
					sends.Add(1)
					var input map[string]string
					_ = json.Unmarshal(body["input"], &input)
					if input["reply_handle"] != opaque || input["recipient"] != "" || input["when"] != when {
						t.Errorf("wrong reply input: %v", input)
					}
					var request harness.PortRequestRef
					if err := json.Unmarshal(body["request"], &request); err != nil {
						t.Error(err)
					}
					ref.Store(request)
					// Simulate a lost result after the receiver already accepted.
					conn, _, err := w.(http.Hijacker).Hijack()
					if err != nil {
						t.Error(err)
					} else {
						_ = conn.Close()
					}
				case "/inspect":
					inspects.Add(1)
					var original harness.PortRequestRef
					_ = json.Unmarshal(body["request"], &original)
					if original != ref.Load().(harness.PortRequestRef) {
						t.Errorf("recovery changed request: %v != %v", original, ref.Load())
					}
					_ = json.NewEncoder(w).Encode(map[string]any{"request": original, "admission": map[string]string{"authority": "not-ky-backend", "state": "accepted"}})
				default:
					t.Errorf("unexpected port operation %s", r.URL.Path)
					w.WriteHeader(404)
				}
			})}
			go func() { _ = port.Serve(l) }()
			t.Cleanup(func() { _ = port.Close() })
			var incoming harness.Command
			var steps atomic.Int32
			provider := completionServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var input struct {
					Messages []harness.Message `json:"messages"`
				}
				_ = json.NewDecoder(r.Body).Decode(&input)
				switch steps.Add(1) {
				case 1:
					stream(w, harness.Message{Role: "assistant", ToolCalls: []harness.ToolCall{call("whoami", `{}`), call("list_recipients", `{}`)}})
				case 2:
					messages := input.Messages
					var identity struct {
						Target  harness.Target `json:"target"`
						Backend string         `json:"backend"`
					}
					if json.Unmarshal([]byte(messages[len(messages)-2].Content), &identity) != nil || identity.Target != incoming.Target || identity.Backend != "port" {
						t.Error("port mode lost local identity")
					}
					var recipients struct {
						Items []struct {
							Handle string `json:"handle"`
							IsSelf bool   `json:"is_self"`
						} `json:"items"`
					}
					if json.Unmarshal([]byte(messages[len(messages)-1].Content), &recipients) != nil || len(recipients.Items) != 2 || !recipients.Items[0].IsSelf || recipients.Items[1].IsSelf || recipients.Items[0].Handle != opaque {
						t.Error("port markers were filtered or interpreted as Ky targets")
					}
					local := harness.MessageReference{Target: incoming.Target, Caller: incoming.Caller, ID: incoming.ID}
					args := map[string]any{"reference": local, "text": "Explicit answer from my own context"}
					if when != "next_model_boundary" {
						args["when"] = when
					}
					b, _ := json.Marshal(args)
					stream(w, harness.Message{Role: "assistant", ToolCalls: []harness.ToolCall{call("reply", string(b))}})
				case 3:
					b, _ := json.Marshal(map[string]any{"request": ref.Load()})
					stream(w, harness.Message{Role: "assistant", ToolCalls: []harness.ToolCall{call("inspect_message", string(b))}})
				default:
					joined := fmt.Sprint(input.Messages)
					if !strings.Contains(joined, "not-ky-backend") || !strings.Contains(joined, "accepted") {
						t.Error("original request evidence unavailable to model")
					}
					stream(w, harness.Message{Role: "assistant", Content: "Observed acceptance, no resend"})
				}
			}))
			defer provider.Close()
			_, e := open(t, t.TempDir(), harness.Provider{BaseURL: provider.URL, Model: "synthetic", Client: provider.Client})
			e.ConfigureMessagingPort(dir + "/port.sock")
			incoming = harness.Command{Caller: "external-adapter", ID: "incoming-question", Target: e.Target, Kind: "message", Text: "A question with an external return path", Integration: &harness.IntegrationContext{Binding: "test-source-binding", MessageHandle: "incoming:42", ReplyHandle: opaque}}
			if _, err = e.Execute(incoming); err != nil {
				t.Fatal(err)
			}
			until(t, "opaque exchange settled", func() bool { return !e.State().Active })
			// Ky inspects the original request once after the lost result, and
			// the model's inspect_message reads it again; neither sends.
			if sends.Load() != 1 || inspects.Load() != 2 {
				t.Fatalf("send=%d inspect=%d", sends.Load(), inspects.Load())
			}
			snapshot, err := e.Messages()
			if err != nil {
				t.Fatal(err)
			}
			if len(snapshot.PortOutgoing) != 1 || snapshot.PortOutgoing[0].Request != ref.Load().(harness.PortRequestRef) || len(snapshot.Outgoing) != 0 {
				t.Fatalf("wrong retained request: %+v", snapshot)
			}
		})
	}
}

// A name resolves to the pinned handle the Edge returns, and the send names
// that handle. After a lost result, or an answer whose admission is still
// unknown (Hybrid's reply at 15:11Z on 2026-12-29), Ky inspects the same
// request once and the result forbids a resend; an identical send is
// inspected, never sent again, until the first is known to be refused.
func TestPortSendByNameDoesNotDuplicateUncertainSends(t *testing.T) {
	for _, mode := range []string{"lost", "answered_unknown", "refused"} {
		t.Run(mode, func(t *testing.T) {
			const name, pinned = "edge_local/ky/kybernata/Sands helper", "recipient-pinned"
			dir := runtimeDirectory(t)
			l, err := net.Listen("unix", dir+"/port.sock")
			if err != nil {
				t.Fatal(err)
			}
			var sends, inspects atomic.Int32
			var recorded atomic.Bool
			port := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body map[string]json.RawMessage
				_ = json.NewDecoder(r.Body).Decode(&body)
				switch r.URL.Path {
				case "/bind":
					_ = json.NewEncoder(w).Encode(map[string]string{"binding": "b", "scope": "s"})
				case "/describe":
					var handle string
					_ = json.Unmarshal(body["handle"], &handle)
					if handle != name && handle != pinned {
						w.WriteHeader(409)
						_ = json.NewEncoder(w).Encode(map[string]string{"error": "2 recipients match"})
						return
					}
					_ = json.NewEncoder(w).Encode(map[string]any{"handle": pinned, "name": name, "offers": []any{map[string]any{"handle": "offer-1", "timings": []string{"next_model_boundary"}}}})
				case "/send_message":
					sends.Add(1)
					var input map[string]string
					_ = json.Unmarshal(body["input"], &input)
					if input["recipient"] != pinned {
						t.Errorf("send named %q; want the pinned handle", input["recipient"])
					}
					if mode == "refused" {
						w.WriteHeader(409)
						_ = json.NewEncoder(w).Encode(map[string]string{"error": "source binding unavailable"})
						return
					}
					recorded.Store(true)
					if mode == "answered_unknown" {
						_ = json.NewEncoder(w).Encode(map[string]any{"admission": map[string]string{"state": "unknown"}, "submit_error": map[string]string{"call": "SubmitOperation", "code": "unavailable", "message": "current local client authority is unavailable"}})
						return
					}
					conn, _, _ := w.(http.Hijacker).Hijack()
					_ = conn.Close()
				case "/inspect":
					inspects.Add(1)
					if !recorded.Load() {
						w.WriteHeader(409)
						_ = json.NewEncoder(w).Encode(map[string]string{"error": "sql: no rows in result set"})
						return
					}
					_ = json.NewEncoder(w).Encode(map[string]any{"admission": map[string]string{"state": "unknown"}})
				default:
					t.Errorf("unexpected port operation %s", r.URL.Path)
				}
			})}
			go func() { _ = port.Serve(l) }()
			t.Cleanup(func() { _ = port.Close() })
			send := call("send_message", `{"to":"`+name+`","text":"ping"}`)
			var results []string
			var steps atomic.Int32
			provider := completionServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var input struct {
					Messages []harness.Message `json:"messages"`
				}
				_ = json.NewDecoder(r.Body).Decode(&input)
				if n := len(input.Messages); steps.Load() > 0 {
					results = append(results, input.Messages[n-1].Content)
				}
				switch steps.Add(1) {
				case 1:
					stream(w, harness.Message{Role: "assistant", ToolCalls: []harness.ToolCall{send}})
				case 2:
					again := call("send_message", send.Function.Arguments)
					stream(w, harness.Message{Role: "assistant", ToolCalls: []harness.ToolCall{again}})
				case 3:
					stream(w, harness.Message{Role: "assistant", ToolCalls: []harness.ToolCall{call("send_message", `{"to":"helper","text":"ping"}`)}})
				default:
					stream(w, harness.Message{Role: "assistant", Content: "done"})
				}
			}))
			defer provider.Close()
			_, e := open(t, t.TempDir(), harness.Provider{BaseURL: provider.URL, Model: "synthetic", Client: provider.Client})
			e.ConfigureMessagingPort(dir + "/port.sock")
			if _, err = e.Execute(harness.Command{Caller: "test", ID: "start", Target: e.Target, Kind: "message", Text: "send a ping"}); err != nil {
				t.Fatal(err)
			}
			until(t, "sends settled", func() bool { return !e.State().Active })
			if len(results) != 3 {
				t.Fatalf("tool results %q", results)
			}
			// The first send is inspected once, and the identical second
			// send is answered by inspecting the first instead of sending.
			want, wantInspects, wantFirst, wantSecond := int32(1), int32(2), "do not offer or suggest a resend", "Do not resend it or offer a resend"
			if mode == "refused" {
				want, wantFirst, wantSecond = 2, "nothing was sent", "nothing was sent"
			}
			if sends.Load() != want || inspects.Load() != wantInspects || !strings.Contains(results[0], wantFirst) || !strings.Contains(results[1], wantSecond) {
				t.Fatalf("sends=%d, want %d; inspects=%d, want %d; results %q", sends.Load(), want, inspects.Load(), wantInspects, results[:2])
			}
			if mode != "refused" && !strings.Contains(results[0], "inspect_message") {
				t.Fatalf("uncertain result does not name the safe next step: %q", results[0])
			}
			if !strings.Contains(results[2], "2 recipients match") || !strings.Contains(results[2], "retrying it is safe") {
				t.Fatalf("ambiguous name result %q", results[2])
			}
		})
	}
}
