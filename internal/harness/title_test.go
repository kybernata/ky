package harness_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/kybernata/ky/internal/harness"
)

func TestNativeTitleConditionalWriteAndResume(t *testing.T) {
	s, e := open(t, t.TempDir(), harness.Provider{})
	_, client := native(t, e, runtimeDirectory(t))
	var state harness.MessageState
	if code := messageRequest(t, client, "GET", "/v2/state", nil, &state); code != 200 || state.Capabilities.TitleProtocol != "ky-title-v1" {
		t.Fatalf("capability: %d %+v", code, state)
	}
	initial := state.Session.Title
	command := harness.TitleCommand{Caller: "title-test", ID: "original", Target: e.Target, Title: "  Asymmetric native title  ", ExpectedRevision: initial.Revision}
	var first harness.TitleReceipt
	if code := messageRequest(t, client, "POST", "/v2/title", command, &first); code != 200 || !first.Changed || first.Title.Value != "Asymmetric native title" || first.Title.Revision == initial.Revision {
		t.Fatalf("first set: %d %+v", code, first)
	}
	// A lost response is recovered from the original key, not a second write.
	var recovered harness.TitleReceipt
	if code := messageRequest(t, client, "GET", "/v2/title/receipt?caller_id=title-test&command_id=original", nil, &recovered); code != 200 || recovered != first {
		t.Fatalf("receipt: %d %+v", code, recovered)
	}
	noop := command
	noop.ID, noop.ExpectedRevision = "noop", first.Title.Revision
	var unchanged harness.TitleReceipt
	if code := messageRequest(t, client, "POST", "/v2/title", noop, &unchanged); code != 200 || unchanged.Changed || unchanged.Title != first.Title {
		t.Fatalf("no-op: %d %+v", code, unchanged)
	}
	command.ID = "stale"
	if code := messageRequest(t, client, "POST", "/v2/title", command, nil); code != http.StatusConflict {
		t.Fatalf("stale no-op accepted: %d", code)
	}
	command.ID, command.Title = "original", "different payload"
	if code := messageRequest(t, client, "POST", "/v2/title", command, nil); code != http.StatusConflict {
		t.Fatalf("changed key accepted: %d", code)
	}
	for _, value := range []string{"", " \t", "line\nbreak", "line\u2028break"} {
		bad := noop
		bad.ID, bad.Title = "invalid", value
		if code := messageRequest(t, client, "POST", "/v2/title", bad, nil); code != http.StatusBadRequest {
			t.Fatalf("invalid title %q accepted: %d", value, code)
		}
	}
	// Two clients share a revision; exactly one native conditional write wins.
	var wg sync.WaitGroup
	codes := make(chan int, 2)
	for _, title := range []string{"winner A", "winner B"} {
		wg.Go(func() {
			c := noop
			c.ID, c.Title = title, title
			codes <- messageRequest(t, client, "POST", "/v2/title", c, nil)
		})
	}
	wg.Wait()
	close(codes)
	counts := map[int]int{}
	for code := range codes {
		counts[code]++
	}
	if counts[200] != 1 || counts[409] != 1 {
		t.Fatalf("competing writes: %v", counts)
	}
	var current harness.Title
	messageRequest(t, client, "GET", "/v2/title", nil, &current)
	// Return to A with a fresh revision: the original A revision stays stale.
	back := noop
	back.ID, back.ExpectedRevision = "back-to-A", current.Revision
	if code := messageRequest(t, client, "POST", "/v2/title", back, &recovered); code != 200 || recovered.Title.Revision == first.Title.Revision {
		t.Fatalf("ABA: %d %+v", code, recovered)
	}
	before := e.Target
	if e.State().Active || e.State().Pending != 0 || e.Target != before {
		t.Fatal("rename activated or retargeted work")
	}
	history, err := s.History(e.Session.ID)
	if err != nil || len(history) != 0 {
		t.Fatalf("rename became model history: %v %v", history, err)
	}
	listing, err := s.Sessions()
	if err != nil || listing[0].Title != recovered.Title {
		t.Fatalf("offline title: %v %v", listing, err)
	}
	if err := e.Close(); err != nil {
		t.Fatal(err)
	}
	resumed, err := harness.NewEngine(s, harness.Provider{}, state.Session)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resumed.Close() }()
	if resumed.Target.Conversation != before.Conversation || resumed.Target.Execution == before.Execution || resumed.State().Session.Title != recovered.Title {
		t.Fatal("resume lost title or identity separation")
	}
	command = first.Command
	duplicate, err := resumed.SetTitle(command)
	if err != nil || duplicate != first || resumed.State().Session.Title != recovered.Title {
		t.Fatalf("duplicate replayed or changed current title: %+v %v", duplicate, err)
	}
	command.ID, command.ExpectedRevision = "old-owner-new-key", recovered.Title.Revision
	if _, err := resumed.SetTitle(command); err != harness.ErrTarget {
		t.Fatalf("old execution admitted a fresh write: %v", err)
	}
}

// set_title is the model's way to name its own session when the person asks.
// It writes the same revision-checked native title that /v2/state publishes
// to the Edge, whose next recipient listing labels the session with it. A
// replayed call returns its first receipt, and a stale expected_revision is
// refused and changes nothing.
func TestSetTitleTool(t *testing.T) {
	var stale string
	var results []string
	var steps atomic.Int32
	first := call("set_title", `{"title":"  Sands helper "}`)
	provider := completionServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var input struct {
			Messages []harness.Message `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&input)
		if steps.Load() > 0 {
			results = append(results, input.Messages[len(input.Messages)-1].Content)
		}
		switch steps.Add(1) {
		case 1, 2:
			// The second step replays the first call with its ID.
			stream(w, harness.Message{Role: "assistant", ToolCalls: []harness.ToolCall{first}})
		case 3:
			args, _ := json.Marshal(map[string]string{"title": "Renamed anyway", "expected_revision": stale})
			stream(w, harness.Message{Role: "assistant", ToolCalls: []harness.ToolCall{call("set_title", string(args))}})
		default:
			stream(w, harness.Message{Role: "assistant", Content: "named"})
		}
	}))
	defer provider.Close()
	_, e := open(t, t.TempDir(), harness.Provider{BaseURL: provider.URL, Model: "synthetic", Client: provider.Client})
	_, client := native(t, e, runtimeDirectory(t))
	stale = e.State().Session.Title.Revision
	if _, err := e.Execute(harness.Command{Caller: "test", ID: "ask", Target: e.Target, Kind: "message", Text: "please name this session Sands helper"}); err != nil {
		t.Fatal(err)
	}
	until(t, "set_title calls settled", func() bool { return !e.State().Active })
	if len(results) != 3 {
		t.Fatalf("tool results %q", results)
	}
	if results[1] != results[0] {
		t.Fatalf("replayed set_title %q; want its first receipt %q", results[1], results[0])
	}
	results = slices.Delete(results, 1, 2)
	var set struct {
		Title, Revision string
		Changed         bool
	}
	if err := json.Unmarshal([]byte(results[0]), &set); err != nil || set.Title != "Sands helper" || set.Revision == "" || set.Revision == stale || !set.Changed {
		t.Fatalf("set_title result %q: %v", results[0], err)
	}
	if !strings.Contains(results[1], "title not changed") || !strings.Contains(results[1], stale) || !strings.Contains(results[1], set.Revision) {
		t.Fatalf("stale set_title result %q; want a refusal naming both revisions", results[1])
	}
	var state harness.MessageState
	if code := messageRequest(t, client, "GET", "/v2/state", nil, &state); code != 200 || state.Session.Title.Value != "Sands helper" || state.Session.Title.Revision != set.Revision {
		t.Fatalf("published title after set_title: %d %+v", code, state.Session.Title)
	}
}
