package harness_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/kybernata/ky/internal/harness"
)

// runRecord decodes the timing facts a run record is expected to carry. The
// pointer distinguishes an absent key from a zero, which is the distinction the
// display layer depends on.
type runRecord struct {
	State     string `json:"state"`
	Error     string `json:"error"`
	Ended     string `json:"ended"`
	ElapsedMS *int64 `json:"elapsed_ms"`
}

// lastRunRecord returns the newest run record, failing when history holds none.
func lastRunRecord(t *testing.T, s *harness.Store, session string) runRecord {
	t.Helper()
	history, err := s.History(session)
	if err != nil {
		t.Fatal(err)
	}
	var out runRecord
	found := false
	for _, r := range history {
		if r.Kind != "run" {
			continue
		}
		var v runRecord
		if err := json.Unmarshal(r.Data, &v); err != nil {
			t.Fatalf("run record is not valid JSON: %s", r.Data)
		}
		out, found = v, true
	}
	if !found {
		t.Fatal("no run record was stored")
	}
	return out
}

// TestRunRecordCarriesTimingFacts checks that a run record states when the loop
// stopped being engaged and for how long, on both outcomes: the span describes
// engagement, so an interrupted run has one too. History holds facts only — no
// wording lives here for a client to inherit.
func TestRunRecordCarriesTimingFacts(t *testing.T) {
	for _, tc := range []struct {
		name    string
		handler http.HandlerFunc
		state   string
	}{
		{"settled", func(w http.ResponseWriter, _ *http.Request) {
			time.Sleep(40 * time.Millisecond)
			stream(w, harness.Message{Role: "assistant", Content: "done"})
		}, "settled"},
		{"failed", func(w http.ResponseWriter, _ *http.Request) {
			time.Sleep(40 * time.Millisecond)
			w.WriteHeader(http.StatusInternalServerError)
		}, "failed_or_interrupted"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := completionServer(tc.handler)
			defer server.Close()
			s, e := open(t, t.TempDir(), harness.Provider{BaseURL: server.URL, Model: "fixture", Client: server.Client})
			if _, err := e.Execute(harness.Command{Caller: "tui", ID: "run-" + tc.name, Target: e.Target, Kind: "message", Text: "work"}); err != nil {
				t.Fatal(err)
			}
			until(t, tc.name+" run settles", func() bool { return !e.State().Active })
			got := lastRunRecord(t, s, e.Session.ID)
			if got.State != tc.state {
				t.Fatalf("state=%q, want %q", got.State, tc.state)
			}
			if got.ElapsedMS == nil {
				t.Fatal("elapsed_ms absent; a stored run must record its span")
			}
			// The bounds are loose on purpose. The lower one proves the figure
			// spans the engaged loop instead of defaulting to zero; it does not
			// depend on scheduler speed.
			if *got.ElapsedMS < 20 {
				t.Fatalf("elapsed_ms=%d, want the handler's 40ms sleep inside the span", *got.ElapsedMS)
			}
			if *got.ElapsedMS > 60_000 {
				t.Fatalf("elapsed_ms=%d is implausibly large for this fixture", *got.ElapsedMS)
			}
			ended, err := time.Parse(time.RFC3339, got.Ended)
			if err != nil {
				t.Fatalf("ended=%q is not RFC3339: %v", got.Ended, err)
			}
			if !strings.HasSuffix(got.Ended, "Z") {
				t.Fatalf("ended=%q must be stored in UTC, not an operator offset", got.Ended)
			}
			if age := time.Since(ended); age < -time.Minute || age > time.Minute {
				t.Fatalf("ended=%q is not near the run that produced it", got.Ended)
			}
		})
	}
}

// TestRunEvidenceKeepsReceiptShape guards the reason recording this timing is
// free: run payloads decode tolerantly, so new keys must not reach the v2
// receipt, whose documented shape carries state and run id only.
func TestRunEvidenceKeepsReceiptShape(t *testing.T) {
	b, err := json.Marshal(harness.RunEvidence{State: "settled", RunID: "r1"})
	if err != nil {
		t.Fatal(err)
	}
	if string(b) != `{"state":"settled","run_id":"r1"}` {
		t.Fatalf("receipt shape changed: %s", b)
	}
	var outcome harness.RunEvidence
	if err := json.Unmarshal([]byte(`{"state":"settled","ended":"2026-11-19T22:00:00Z","elapsed_ms":18437}`), &outcome); err != nil {
		t.Fatalf("a run record with timing must still decode as evidence: %v", err)
	}
	if outcome.State != "settled" {
		t.Fatalf("state=%q", outcome.State)
	}
}
