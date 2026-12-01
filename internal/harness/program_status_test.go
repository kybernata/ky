package harness_test

import (
	"context"
	"net/http"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/kybernata/ky/internal/harness"
)

func TestProgramStatusRetainsUnsampledTurnsAndFailures(t *testing.T) {
	var requests atomic.Int32
	entered := make(chan struct{})
	server := completionServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch requests.Add(1) {
		case 3:
			http.Error(w, "fixture failure", http.StatusBadRequest)
		case 5:
			w.Header().Set("Content-Type", "text/event-stream")
			close(entered)
			<-r.Context().Done()
		default:
			stream(w, harness.Message{Role: "assistant", Content: "fixture answer"})
		}
	}))
	defer server.Close()
	s, e := open(t, t.TempDir(), harness.Provider{BaseURL: server.URL, Client: server.Client, Model: "fixture"})
	e.StartProgramStatus()
	// Deliberately never consume the feed until all five turns have ended.
	// A sampler/coalescing queue would lose their working/settled edges.
	for i := range 5 {
		id := harness.ID()
		if _, err := e.Execute(harness.Command{Caller: "status-test", ID: id, Target: e.Target, Kind: "message", Text: "fixture prompt"}); err != nil {
			t.Fatal(err)
		}
		if i == 4 {
			<-entered
			if _, err := e.Execute(harness.Command{Caller: "status-test", ID: "interrupt", Target: e.Target, Kind: "interrupt"}); err != nil {
				t.Fatal(err)
			}
		}
		until(t, "turn settled", func() bool { return !e.State().Active })
		r, err := s.Lookup("status-test", id)
		if err != nil || r.Admission != "accepted" || r.Delivery != "included" {
			t.Fatalf("reporting changed native receipt: %+v, %v", r, err)
		}
	}
	want := []string{"idle", "working", "idle", "working", "idle", "working", "error", "working", "idle", "working", "idle", "clear"}
	if got := e.StopProgramStatus(); !reflect.DeepEqual(got, want) {
		t.Fatalf("transitions = %v, want %v", got, want)
	}
	if err := e.State().LastError; !strings.Contains(err, context.Canceled.Error()) {
		t.Fatalf("interrupt lost native evidence: %q", err)
	}
	history, err := s.History(e.Session.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, record := range history {
		if strings.Contains(string(record.Data), "\x1b]7501") || strings.Contains(string(record.Data), "7501;") {
			t.Fatal("terminal status leaked into history")
		}
	}
	if got := e.ProgramStatuses(); len(got) != 0 {
		t.Fatalf("detached feed retained transitions: %v", got)
	}
}

func TestProgramStatusCleanupDoesNotStopWork(t *testing.T) {
	_, e := open(t, t.TempDir(), harness.Provider{})
	entered := make(chan struct{})
	e.Prompt = func(ctx context.Context, _ string) (string, error) {
		close(entered)
		<-ctx.Done()
		return "", ctx.Err()
	}
	e.StartProgramStatus()
	if _, err := e.Execute(harness.Command{Caller: "fixture", ID: "work", Target: e.Target, Kind: "message", Text: "fixture prompt"}); err != nil {
		t.Fatal(err)
	}
	<-entered
	if got, want := e.StopProgramStatus(), []string{"idle", "working", "clear"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("active cleanup = %v, want %v", got, want)
	}
	if !e.State().Active {
		t.Fatal("presentation cleanup stopped native work")
	}
	if err := e.Close(); err != nil {
		t.Fatal(err)
	}
	if got := e.ProgramStatuses(); len(got) != 0 {
		t.Fatalf("work shutdown reported after detach: %v", got)
	}
}
