package harness_test

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"sync/atomic"
	"testing"

	"github.com/kybernata/ky/internal/harness"
)

func getRaw(t *testing.T, c *http.Client, path string) (int, []byte) {
	t.Helper()
	resp, err := c.Get("http://native" + path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, b
}

func stateHead(t *testing.T, c *http.Client, path string) *harness.HistoryHead {
	t.Helper()
	var state struct {
		HistoryHead *harness.HistoryHead `json:"history_head"`
	}
	if code, b := getRaw(t, c, path); code != 200 || json.Unmarshal(b, &state) != nil {
		t.Fatalf("%s: %d %s", path, code, b)
	}
	return state.HistoryHead
}

func historyAfterRequest(t *testing.T, c *http.Client, query string) []harness.Record {
	t.Helper()
	code, b := getRaw(t, c, "/v1/history"+query)
	if code != 200 {
		t.Fatalf("history%s: %d %s", query, code, b)
	}
	var records []harness.Record
	if err := json.Unmarshal(b, &records); err != nil {
		t.Fatal(err)
	}
	return records
}

// checkHead asserts the head matches History exactly and moved past previous.
func checkHead(t *testing.T, s *harness.Store, e *harness.Engine, previous *harness.HistoryHead, what string) []harness.Record {
	t.Helper()
	records, err := s.History(e.Session.ID)
	if err != nil {
		t.Fatal(err)
	}
	head, err := s.HistoryHead(e.Session.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(records) == 0 || head.Sequence != records[len(records)-1].Sequence {
		t.Fatalf("%s: head %+v does not match %d records", what, head, len(records))
	}
	if head.Sequence <= previous.Sequence {
		t.Fatalf("%s: head did not advance: %+v -> %+v", what, *previous, head)
	}
	*previous = head
	return records
}

func TestHistoryHeadMovesWithEveryRecordKind(t *testing.T) {
	var mode, requests atomic.Int32 // mode: 0 answer, 1 tool call first, 2 block first
	started, release := make(chan struct{}, 4), make(chan struct{})
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "value"), []byte("1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	server := completionServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		input := decodeContext(t, r)
		if len(input.Tools) == 0 {
			stream(w, harness.Message{Role: "assistant", Content: "summary: keep the goal"})
			return
		}
		n := requests.Add(1)
		switch {
		case mode.Load() == 1 && n == 1:
			stream(w, harness.Message{Role: "assistant", ToolCalls: []harness.ToolCall{call("read", `{"path":"value"}`)}})
		case mode.Load() == 2 && n == 1:
			started <- struct{}{}
			<-release
			stream(w, harness.Message{Role: "assistant", Content: "ok"})
		default:
			stream(w, harness.Message{Role: "assistant", Content: "ok"})
		}
	}))
	s, e := open(t, dir, harness.Provider{BaseURL: server.URL, Client: server.Client, Model: "start-model"})
	e.ModelSource = stubModels{entries: map[string]harness.ModelSelection{
		"acme/a": {Provider: harness.Provider{Name: "acme", BaseURL: server.URL, Model: "a", Client: server.Client}},
		"acme/b": {Provider: harness.Provider{Name: "acme", BaseURL: server.URL, Model: "b", Client: server.Client}},
	}}
	_, client := native(t, e, runtimeDirectory(t))

	head := harness.HistoryHead{}
	if h, err := s.HistoryHead(e.Session.ID); err != nil || h != head {
		t.Fatalf("empty conversation head: %+v %v", h, err)
	}
	kinds := func(records []harness.Record) map[string]bool {
		m := map[string]bool{}
		for _, r := range records {
			m[r.Kind] = true
		}
		return m
	}

	// Plain message and answer.
	sendContext(t, e, "hello")
	got := kinds(checkHead(t, s, e, &head, "message run"))
	for _, k := range []string{"message", "run_start", "run"} {
		if !got[k] {
			t.Fatalf("no %s record in %v", k, got)
		}
	}
	// Tool call.
	mode.Store(1)
	requests.Store(0)
	sendContext(t, e, "use a tool")
	if !kinds(checkHead(t, s, e, &head, "tool run"))["tool_start"] {
		t.Fatal("no tool_start record")
	}
	// Idle switch: applyModelSwitch.
	if outcome, err := e.SelectModel("acme", "a"); err != nil || outcome != harness.SelectApplied {
		t.Fatalf("idle switch: %q %v", outcome, err)
	}
	checkHead(t, s, e, &head, "applied switch")
	// Pending switch (journalModelSwitch) and an included queued message.
	mode.Store(2)
	requests.Store(0)
	submit(t, e, "long run")
	<-started
	checkHead(t, s, e, &head, "run started")
	before := head
	if outcome, err := e.SelectModel("acme", "b"); err != nil || outcome != harness.SelectPending {
		t.Fatalf("pending switch: %q %v", outcome, err)
	}
	moved := checkHead(t, s, e, &head, "pending switch")
	var tail []harness.Record
	for _, r := range moved {
		if r.Sequence > before.Sequence {
			tail = append(tail, r)
		}
	}
	if len(tail) != 1 || tail[0].Kind != "model_switch" || !bytes.Contains(tail[0].Data, []byte(`"pending"`)) {
		t.Fatalf("pending switch should add exactly one pending model_switch record: %+v", tail)
	}
	submit(t, e, "queued")
	close(release)
	until(t, "work settled", func() bool { return !e.State().Active && e.State().Pending == 0 })
	got = kinds(checkHead(t, s, e, &head, "included message"))
	if !got["incoming_message"] || !got["model_switch"] {
		t.Fatalf("missing included/switch records: %v", got)
	}
	if h := stateHead(t, client, "/v1/state"); h == nil || *h != head {
		t.Fatalf("v1 state head %+v want %+v", h, head)
	}
	if h := stateHead(t, client, "/v2/state"); h == nil || *h != head {
		t.Fatalf("v2 state head %+v want %+v", h, head)
	}
	// Compaction; the seed also fills another conversation in the same store.
	mode.Store(0)
	seedContext(t, s, e, 3)
	checkHead(t, s, e, &head, "seeded records")
	compact(t, e)
	if !kinds(checkHead(t, s, e, &head, "compaction"))["compaction"] {
		t.Fatal("no compaction record")
	}
	// Idle reads are stable, through the store and both native routes.
	for range 3 {
		if h, err := s.HistoryHead(e.Session.ID); err != nil || h != head {
			t.Fatalf("idle head moved: %+v want %+v %v", h, head, err)
		}
		for _, path := range []string{"/v1/state", "/v2/state"} {
			if h := stateHead(t, client, path); h == nil || *h != head {
				t.Fatalf("idle %s head %+v want %+v", path, h, head)
			}
		}
	}
}

func TestHistoryHeadIsScopedToItsConversation(t *testing.T) {
	s, e := open(t, t.TempDir(), harness.Provider{Model: "fixture"})
	other, err := s.Create(t.TempDir(), "other")
	if err != nil {
		t.Fatal(err)
	}
	appendEvidence(t, s, other.ID, "r", "message", harness.Message{Role: "user", Content: "x"})
	appendEvidence(t, s, other.ID, "r", "message", harness.Message{Role: "user", Content: "y"})
	if h, _ := s.HistoryHead(e.Session.ID); h != (harness.HistoryHead{}) {
		t.Fatalf("empty conversation saw other records: %+v", h)
	}
	appendEvidence(t, s, e.Session.ID, "r", "message", harness.Message{Role: "user", Content: "z"})
	appendEvidence(t, s, other.ID, "r", "message", harness.Message{Role: "user", Content: "w"})
	h, err := s.HistoryHead(e.Session.ID)
	if err != nil || h.Sequence != 3 {
		t.Fatalf("head %+v %v; want store sequence 3", h, err)
	}
}

func TestHistoryAfterAndLimit(t *testing.T) {
	s, e := open(t, t.TempDir(), harness.Provider{Model: "fixture"})
	_, client := native(t, e, runtimeDirectory(t))
	if got := historyAfterRequest(t, client, "?after=0"); len(got) != 0 {
		t.Fatalf("empty conversation: %v", got)
	}
	for _, text := range []string{"a", "b", "c", "d", "e"} {
		appendEvidence(t, s, e.Session.ID, "r", "message", harness.Message{Role: "user", Content: text})
	}
	all, err := s.History(e.Session.ID)
	if err != nil || len(all) != 5 {
		t.Fatalf("history %v %v", all, err)
	}
	head := stateHead(t, client, "/v1/state")
	if head == nil || head.Sequence != all[4].Sequence {
		t.Fatalf("head %+v", head)
	}
	same := func(name string, got, want []harness.Record) {
		t.Helper()
		if len(got) != len(want) || (len(want) > 0 && !reflect.DeepEqual(got, want)) {
			t.Fatalf("%s: got %v want %v", name, got, want)
		}
	}
	same("after=0", historyAfterRequest(t, client, "?after=0"), all)
	same("after=head", historyAfterRequest(t, client, "?after="+itoa(head.Sequence)), nil)
	same("after beyond", historyAfterRequest(t, client, "?after="+itoa(head.Sequence+1000)), nil)
	same("after=middle", historyAfterRequest(t, client, "?after="+itoa(all[1].Sequence)), all[2:])
	same("limit=1", historyAfterRequest(t, client, "?limit=1"), all[:1])
	same("after+limit", historyAfterRequest(t, client, "?after="+itoa(all[1].Sequence)+"&limit=2"), all[2:4])
	same("limit over count", historyAfterRequest(t, client, "?limit=99"), all)
	if _, b := getRaw(t, client, "/v1/history?after="+itoa(head.Sequence)); string(b) != "[]\n" {
		t.Fatalf("empty tail body %q", b)
	}
	for _, query := range []string{
		"?after=abc", "?after=-1", "?after=", "?limit=0", "?limit=-3", "?limit=x", "?limit=", "?after=1&limit=0",
		"?after=%zz", "?after=1;limit=1", "?after=1&after=2", "?limit=1&limit=2", "?after=1&after=", "?after=%2B3", "?after=+3", "?limit=%2B3", "?limit=+3", "?after=1.5", "?after=%20", "?other=%zz", "?limit=99999999999999999999",
	} {
		code, b := getRaw(t, client, "/v1/history"+query)
		var body map[string]string
		if code != 400 || json.Unmarshal(b, &body) != nil || body["error"] == "" {
			t.Fatalf("%s: %d %s", query, code, b)
		}
	}
	same("leading zeros", historyAfterRequest(t, client, "?after=0"+itoa(all[1].Sequence)+"&limit=003"), all[2:5])
	// Unknown parameters are ignored and the body is today's full snapshot.
	want, _ := json.Marshal(all)
	for _, query := range []string{"", "?other=1"} {
		if _, b := getRaw(t, client, "/v1/history"+query); !bytes.Equal(bytes.TrimSpace(b), want) {
			t.Fatalf("parameterless body changed for %q: %s", query, b)
		}
	}
}

func itoa(n int64) string {
	b, _ := json.Marshal(n)
	return string(b)
}

func TestStateKeepsEveryPreviousFieldAndDecodes(t *testing.T) {
	s, e := open(t, t.TempDir(), harness.Provider{Model: "fixture"})
	_, client := native(t, e, runtimeDirectory(t))
	appendEvidence(t, s, e.Session.ID, "r", "message", harness.Message{Role: "user", Content: "x"})
	state := e.State()
	want, _ := json.Marshal(state)
	var wantFields map[string]json.RawMessage
	_ = json.Unmarshal(want, &wantFields)
	for _, path := range []string{"/v1/state", "/v2/state"} {
		_, b := getRaw(t, client, path)
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(b, &fields); err != nil {
			t.Fatal(err)
		}
		for k, v := range wantFields {
			if !bytes.Equal(fields[k], v) {
				t.Fatalf("%s field %s = %s want %s", path, k, fields[k], v)
			}
		}
		if _, ok := fields["history_head"]; !ok {
			t.Fatalf("%s lacks history_head", path)
		}
	}
	var live harness.MessageState
	if code := messageRequest(t, client, "GET", "/v2/state", nil, &live); code != 200 ||
		live.Target != e.Target || live.Capabilities.MessageProtocol != "ky-message-v1" ||
		live.HistoryHead == nil || live.HistoryHead.Sequence != 1 {
		t.Fatalf("v2 decode: %d %+v", code, live)
	}
}

func TestHistoryHeadOnEphemeralStore(t *testing.T) {
	store, err := harness.OpenStore(t.TempDir(), true)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	session, err := store.Create(t.TempDir(), "fixture")
	if err != nil {
		t.Fatal(err)
	}
	engine, err := harness.NewEngine(store, harness.Provider{Model: "fixture"}, session)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = engine.Close() }()
	_, client := native(t, engine, runtimeDirectory(t))
	if h := stateHead(t, client, "/v1/state"); h == nil || *h != (harness.HistoryHead{}) {
		t.Fatalf("empty ephemeral head: %+v", h)
	}
	appendEvidence(t, store, session.ID, "r", "message", harness.Message{Role: "user", Content: "x"})
	if h := stateHead(t, client, "/v2/state"); h == nil || h.Sequence != 1 {
		t.Fatalf("ephemeral head: %+v", h)
	}
}

func BenchmarkHistoryHead10k(b *testing.B) {
	store, err := harness.OpenStore(b.TempDir(), false)
	if err != nil {
		b.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	session, err := store.Create(b.TempDir(), "fixture")
	if err != nil {
		b.Fatal(err)
	}
	for range 10000 {
		if err := store.Append(session.ID, "r", "message", harness.Message{Role: "user", Content: "x"}); err != nil {
			b.Fatal(err)
		}
	}
	b.ResetTimer()
	for range b.N {
		if _, err := store.HistoryHead(session.ID); err != nil {
			b.Fatal(err)
		}
	}
}

func TestStateOmitsHistoryHeadWhenQueryFails(t *testing.T) {
	s, e := open(t, t.TempDir(), harness.Provider{Model: "fixture"})
	_, client := native(t, e, runtimeDirectory(t))
	appendEvidence(t, s, e.Session.ID, "r", "message", harness.Message{Role: "user", Content: "x"})
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/v1/state", "/v2/state"} {
		code, b := getRaw(t, client, path)
		var fields map[string]json.RawMessage
		if code != 200 || json.Unmarshal(b, &fields) != nil {
			t.Fatalf("%s: %d %s", path, code, b)
		}
		if _, ok := fields["history_head"]; ok {
			t.Fatalf("%s kept history_head after failure: %s", path, b)
		}
		for _, k := range []string{"store_id", "conversation", "active", "retention"} {
			if _, ok := fields[k]; !ok {
				t.Fatalf("%s lost %s: %s", path, k, b)
			}
		}
	}
}
