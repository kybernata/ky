package harness_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/kybernata/ky/internal/harness"
)

type contextRequest struct {
	Messages  []harness.Message `json:"messages"`
	Tools     []json.RawMessage `json:"tools"`
	Model     string            `json:"model"`
	MaxTokens int               `json:"max_tokens"`
}

func decodeContext(t *testing.T, r *http.Request) contextRequest {
	t.Helper()
	var input contextRequest
	if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
		t.Error(err)
	}
	return input
}

func appendEvidence(t *testing.T, s *harness.Store, session, run, kind string, data any) {
	t.Helper()
	if err := s.Append(session, run, kind, data); err != nil {
		t.Fatal(err)
	}
}

func seedContext(t *testing.T, s *harness.Store, e *harness.Engine, count int) {
	t.Helper()
	other, err := s.Create(e.Session.Directory, "other")
	if err != nil {
		t.Fatal(err)
	}
	for i := range count {
		appendEvidence(t, s, e.Session.ID, "seed", "message", harness.Message{Role: "user", Content: fmt.Sprintf("original-%d: %s", i, strings.Repeat("old details ", 400))})
		appendEvidence(t, s, other.ID, "other", "message", harness.Message{Role: "user", Content: "not this conversation"})
		appendEvidence(t, s, e.Session.ID, "seed", "message", harness.Message{Role: "assistant", Content: fmt.Sprintf("observed-%d", i)})
	}
	appendEvidence(t, s, e.Session.ID, "seed", "run", map[string]string{"state": "settled"})
}

func sendContext(t *testing.T, e *harness.Engine, text string) {
	t.Helper()
	if _, err := e.Execute(harness.Command{Caller: "test", ID: harness.ID(), Target: e.Target, Kind: "message", Text: text}); err != nil {
		t.Fatal(err)
	}
	until(t, "work settled", func() bool { return !e.State().Active && e.State().Pending == 0 })
	if state := e.State(); state.LastError != "" {
		t.Fatal(state.LastError)
	}
}

func compact(t *testing.T, e *harness.Engine) {
	t.Helper()
	if err := e.Compact(); err != nil {
		t.Fatal(err)
	}
	until(t, "compaction settled", func() bool {
		s := e.State().Compaction.Status
		return s == "succeeded" || s == "failed" || s == "canceled"
	})
	if state := e.State().Compaction; state.Status != "succeeded" {
		t.Fatalf("compaction: %+v", state)
	}
}

func TestCompactionTerminalReportClearsOnNextMessage(t *testing.T) {
	var summaries, work atomic.Int32
	server := completionServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		input := decodeContext(t, r)
		if len(input.Tools) == 0 {
			summaries.Add(1)
			stream(w, harness.Message{Role: "assistant", Content: "summary: preserve the goal"})
			return
		}
		work.Add(1)
		stream(w, harness.Message{Role: "assistant", Content: "continued after maintenance"})
	}))
	defer server.Close()
	s, e := open(t, t.TempDir(), harness.Provider{BaseURL: server.URL, Client: server.Client, Model: "fixture"})
	seedContext(t, s, e, 3)
	e.StartProgramStatus()
	compact(t, e)
	// With no configured window nothing else would ever retire the report, so
	// it must clear when the next deliberate message supersedes it.
	sendContext(t, e, "next message")
	if summaries.Load() == 0 || work.Load() == 0 {
		t.Fatalf("fixture never saw both request kinds: summaries=%d work=%d", summaries.Load(), work.Load())
	}
	if got := e.State().Compaction.Status; got != "idle" {
		t.Fatalf("terminal report survived the next message: %q", got)
	}
	if got, want := e.StopProgramStatus(), []string{"idle", "working", "idle", "working", "idle", "clear"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("maintenance/work statuses = %v, want %v", got, want)
	}
}

func TestCompactionFailedReportClearsOnNextMessage(t *testing.T) {
	var summaries, work atomic.Int32
	server := completionServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		input := decodeContext(t, r)
		if len(input.Tools) == 0 {
			summaries.Add(1)
			http.Error(w, "synthetic summary failure", http.StatusInternalServerError)
			return
		}
		work.Add(1)
		stream(w, harness.Message{Role: "assistant", Content: "continued after the failed attempt"})
	}))
	defer server.Close()
	s, e := open(t, t.TempDir(), harness.Provider{BaseURL: server.URL, Client: server.Client, Model: "fixture"})
	seedContext(t, s, e, 3)
	e.StartProgramStatus()
	if err := e.Compact(); err != nil {
		t.Fatal(err)
	}
	until(t, "compaction failed", func() bool { return e.State().Compaction.Status == "failed" })
	if msg := e.State().Compaction.Error; msg == "" {
		t.Fatal("failed report carries no error text")
	}
	// The next deliberate message retires the failure report; its evidence
	// stays durable in compaction_error and run records, not in the status.
	sendContext(t, e, "next message")
	if state := e.State().Compaction; state.Status != "idle" || state.Error != "" {
		t.Fatalf("failure report survived the next message: %+v", state)
	}
	if summaries.Load() == 0 || work.Load() == 0 {
		t.Fatalf("fixture never saw both request kinds: summaries=%d work=%d", summaries.Load(), work.Load())
	}
	history, err := s.History(e.Session.ID)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, r := range history {
		if r.Kind == "compaction_error" {
			found = true
		}
	}
	if !found {
		t.Fatal("failed maintenance left no compaction_error record")
	}
	if got, want := e.StopProgramStatus(), []string{"idle", "working", "error", "working", "idle", "clear"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("failed maintenance statuses = %v, want %v", got, want)
	}
}

// Maintenance records its own span as a fact, whichever way it ended: the
// summary carries the time it took, a failure the time it burned before giving
// up. A record stating no span means one written before the key existed, and no
// attempt here may read as instant.
func TestCompactionRecordsCarryTheirSpan(t *testing.T) {
	for _, outcome := range []string{"succeeded", "failed"} {
		t.Run(outcome, func(t *testing.T) {
			server := completionServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				input := decodeContext(t, r)
				if len(input.Tools) == 0 {
					if outcome == "failed" {
						http.Error(w, "synthetic summary failure", http.StatusInternalServerError)
						return
					}
					stream(w, harness.Message{Role: "assistant", Content: "summary: preserve the goal"})
					return
				}
				stream(w, harness.Message{Role: "assistant", Content: "continued after maintenance"})
			}))
			defer server.Close()
			s, e := open(t, t.TempDir(), harness.Provider{BaseURL: server.URL, Client: server.Client, Model: "fixture"})
			seedContext(t, s, e, 3)
			if err := e.Compact(); err != nil {
				t.Fatal(err)
			}
			until(t, "maintenance settled as "+outcome, func() bool { return e.State().Compaction.Status == outcome })
			kind := "compaction"
			if outcome == "failed" {
				kind = "compaction_error"
			}
			history, err := s.History(e.Session.ID)
			if err != nil {
				t.Fatal(err)
			}
			var spans []*int64
			for _, r := range history {
				if r.Kind != kind {
					continue
				}
				var payload struct {
					ElapsedMS *int64 `json:"elapsed_ms"`
				}
				if err := json.Unmarshal(r.Data, &payload); err != nil {
					t.Fatalf("%s record is unreadable: %v", kind, err)
				}
				spans = append(spans, payload.ElapsedMS)
			}
			if len(spans) == 0 {
				t.Fatalf("no %s record was written", kind)
			}
			for _, span := range spans {
				if span == nil {
					t.Fatalf("%s record states no span: %v", kind, spans)
				}
				if *span < 0 {
					t.Fatalf("%s record states a negative span: %d", kind, *span)
				}
			}
		})
	}
}

// Automatic maintenance has to price the context the way the endpoint does. The
// byte ceiling is a bound, not a measurement, and routinely runs several times the
// real cost of prose and code, so an endpoint that reports accounting gets to say
// what its own view cost: that number carries the base and only content admitted
// since is estimated. An endpoint that reports nothing keeps the ceiling exactly as
// it was, which is why all three cases below share one setup.
func TestReportedAccountingPricesTheAutomaticGate(t *testing.T) {
	for _, tc := range []struct {
		name string
		rate int  // bytes per token this endpoint charges; zero reports no accounting
		want bool // automatic maintenance expected
	}{
		{"an endpoint that reports nothing keeps the byte ceiling", 0, true},
		{"an endpoint charging eight bytes per token keeps the room it stated", 8, false},
		{"an endpoint charging one byte per token earns no relief", 1, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := completionServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				input := decodeContext(t, r)
				if len(input.Tools) == 0 { // the summarizer asks for none
					stream(w, harness.Message{Role: "assistant", Content: "Goal: continue. Observed: nothing yet."})
					return
				}
				priced := 0
				for _, m := range input.Messages {
					priced += len(m.Role) + len(m.Content) + len(m.ReasoningContent) + len(m.ToolCallID)
					for _, call := range m.ToolCalls {
						priced += len(call.ID) + len(call.Function.Name) + len(call.Function.Arguments)
					}
				}
				for _, tool := range input.Tools {
					priced += len(tool)
				}
				if tc.rate == 0 {
					stream(w, harness.Message{Role: "assistant", Content: "answered"})
					return
				}
				streamUsage(w, "answered", max(1, priced/tc.rate), 7)
			}))
			defer server.Close()
			s, e := open(t, t.TempDir(), harness.Provider{BaseURL: server.URL, Client: server.Client, Model: "fixture"})

			// The window is set from the ceiling this build actually recorded for a
			// first view, so the result turns on accounting rather than on a
			// constant that would drift with the prompt and tool definitions.
			seedContext(t, s, e, 1)
			sendContext(t, e, "price the first view")
			base := e.State().Compaction.Estimate
			if base <= 0 {
				t.Fatal("the first view recorded no ceiling to price against")
			}
			if err := e.ConfigureCompaction(harness.CompactionOptions{Window: base + 20_000, Reserve: 1}); err != nil {
				t.Fatal(err)
			}

			// Eight seeded pairs add far more than the 20,000 bytes between the
			// ceiling and the window, so the ceiling crosses on its own.
			seedContext(t, s, e, 8)
			sendContext(t, e, "grown past the ceiling")

			history, err := s.History(e.Session.ID)
			if err != nil {
				t.Fatal(err)
			}
			var attempts int
			for _, r := range history {
				if r.Kind == "compaction" || r.Kind == "compaction_error" {
					attempts++
				}
			}
			if got := attempts > 0; got != tc.want {
				t.Fatalf("automatic maintenance triggered = %v, want %v (ceiling for the first view %d bytes, window %d, endpoint %d bytes per token)", got, tc.want, base, base+20_000, tc.rate)
			}
			if reported := e.State().Compaction.LastUsage != nil; reported == (tc.rate == 0) {
				t.Fatalf("accounting presence and endpoint disagree: rate %d, reported %v", tc.rate, reported)
			}
		})
	}
}

// A reopened process is not a cold start. The ceiling of the view a run would send
// and the endpoint's accounting for the view it did send are both durable facts, so
// both are restored before the first request leaves: the readout has a figure
// immediately instead of waiting for a request to publish one.
func TestReopenRestoresTheContextFigureWithoutARequest(t *testing.T) {
	server := completionServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		input := decodeContext(t, r)
		if len(input.Tools) == 0 { // the summarizer asks for none
			stream(w, harness.Message{Role: "assistant", Content: "summary"})
			return
		}
		streamUsage(w, "answered", 1200, 40)
	}))
	defer server.Close()
	s, e := open(t, t.TempDir(), harness.Provider{BaseURL: server.URL, Client: server.Client, Model: "fixture"})
	seedContext(t, s, e, 1)
	sendContext(t, e, "report your accounting")

	// The durable report is paired with the ceiling it priced, which is what makes
	// the report reusable by a process that never built the view.
	var paired []struct {
		PromptTokens int `json:"prompt_tokens"`
		ViewBytes    int `json:"view_bytes"`
	}
	history, err := s.History(e.Session.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range history {
		if r.Kind != "usage" {
			continue
		}
		var u struct {
			PromptTokens int `json:"prompt_tokens"`
			ViewBytes    int `json:"view_bytes"`
		}
		if err := json.Unmarshal(r.Data, &u); err != nil {
			t.Fatal(err)
		}
		paired = append(paired, u)
	}
	if len(paired) != 1 || paired[0].PromptTokens != 1200 || paired[0].ViewBytes <= 0 {
		t.Fatalf("the report was not paired with a ceiling: %+v", paired)
	}

	if err := e.Close(); err != nil {
		t.Fatal(err)
	}
	resumed, err := harness.NewEngine(s, harness.Provider{BaseURL: server.URL, Client: server.Client, Model: "fixture"}, e.Session)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resumed.Close() }()
	state := resumed.State().Compaction
	if state.Estimate <= 0 {
		t.Fatal("a reopened engine published no ceiling before its first request")
	}
	if state.LastUsage == nil || state.LastUsage.PromptTokens != 1200 {
		t.Fatalf("a reopened footer had no measurement to show: %+v", state.LastUsage)
	}
}

// Measured accounting has to survive the process boundary, or the first request of
// every reopen is priced by the ceiling — several times the real cost of the same
// content — and can spend a maintenance cycle on a context that had room. Both cases
// below end the first process with the same view and cross the same ceiling after
// reopen; only the accounting they were able to store differs.
func TestReopenCarriesMeasuredAccountingAcrossTheGate(t *testing.T) {
	for _, tc := range []struct {
		name   string
		report bool
		want   bool // automatic maintenance expected after reopen
	}{
		{"an endpoint that reported keeps its measurement", true, false},
		{"an endpoint that reported nothing keeps the ceiling", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := completionServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				input := decodeContext(t, r)
				if len(input.Tools) == 0 {
					stream(w, harness.Message{Role: "assistant", Content: "Goal: continue. Observed: nothing yet."})
					return
				}
				if !tc.report {
					stream(w, harness.Message{Role: "assistant", Content: "answered"})
					return
				}
				priced := 0
				for _, m := range input.Messages {
					priced += len(m.Role) + len(m.Content) + len(m.ToolCallID)
					for _, call := range m.ToolCalls {
						priced += len(call.ID) + len(call.Function.Name) + len(call.Function.Arguments)
					}
				}
				for _, tool := range input.Tools {
					priced += len(tool)
				}
				streamUsage(w, "answered", max(1, priced/8), 7)
			}))
			defer server.Close()
			provider := harness.Provider{BaseURL: server.URL, Client: server.Client, Model: "fixture"}
			s, e := open(t, t.TempDir(), provider)
			seedContext(t, s, e, 1)
			sendContext(t, e, "price the first view")
			base := e.State().Compaction.Estimate
			if base <= 0 {
				t.Fatal("the first view recorded no ceiling to price against")
			}
			// Eight seeded pairs add far more than the 20,000 bytes standing between
			// the measured view and the window, so the ceiling crosses on its own.
			if err := e.ConfigureCompaction(harness.CompactionOptions{Window: base + 20_000, Reserve: 1}); err != nil {
				t.Fatal(err)
			}
			seedContext(t, s, e, 8)
			if err := e.Close(); err != nil {
				t.Fatal(err)
			}

			resumed, err := harness.NewEngine(s, provider, e.Session)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = resumed.Close() }()
			if err := resumed.ConfigureCompaction(harness.CompactionOptions{Window: base + 20_000, Reserve: 1}); err != nil {
				t.Fatal(err)
			}
			if tc.report && resumed.State().Compaction.LastUsage == nil {
				t.Fatal("setup: a reopen restored no measurement to carry")
			}
			sendContext(t, resumed, "first request after reopen")

			history, err := s.History(e.Session.ID)
			if err != nil {
				t.Fatal(err)
			}
			var attempts int
			for _, r := range history {
				if r.Kind == "compaction" || r.Kind == "compaction_error" {
					attempts++
				}
			}
			if got := attempts > 0; got != tc.want {
				t.Fatalf("automatic maintenance after reopen = %v, want %v (ceiling for the measured view %d bytes, window %d, endpoint reported: %t)", got, tc.want, base, base+20_000, tc.report)
			}
		})
	}
}

// Records written before the pairing key existed hold a report with no view stated
// against it. That is still a figure worth printing and still not one worth pricing
// from, so an older session recovers its readout on reopen and keeps the ceiling for
// its first request, until a paired report lands.
func TestLegacyReportRestoresTheReadoutButNotTheGate(t *testing.T) {
	server := completionServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		input := decodeContext(t, r)
		if len(input.Tools) == 0 { // the summarizer asks for none
			stream(w, harness.Message{Role: "assistant", Content: "Goal: continue. Observed: nothing yet."})
			return
		}
		stream(w, harness.Message{Role: "assistant", Content: "answered"})
	}))
	defer server.Close()
	provider := harness.Provider{BaseURL: server.URL, Client: server.Client, Model: "fixture"}
	s, e := open(t, t.TempDir(), provider)
	seedContext(t, s, e, 1)
	sendContext(t, e, "a request that reported nothing")
	base := e.State().Compaction.Estimate
	if base <= 0 {
		t.Fatal("the first view recorded no ceiling to cross")
	}
	const legacyTokens = 40_000 // far inside a window this ceiling cannot fit
	appendEvidence(t, s, e.Session.ID, "legacy-run", "usage", map[string]int{"prompt_tokens": legacyTokens, "completion_tokens": 7})
	if err := e.ConfigureCompaction(harness.CompactionOptions{Window: base + 20_000, Reserve: 1}); err != nil {
		t.Fatal(err)
	}
	seedContext(t, s, e, 8)
	if err := e.Close(); err != nil {
		t.Fatal(err)
	}

	resumed, err := harness.NewEngine(s, provider, e.Session)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resumed.Close() }()
	if err := resumed.ConfigureCompaction(harness.CompactionOptions{Window: base + 20_000, Reserve: 1}); err != nil {
		t.Fatal(err)
	}
	state := resumed.State().Compaction
	if state.LastUsage == nil || state.LastUsage.PromptTokens != legacyTokens {
		t.Fatalf("a session with a stored report reopened without a measurement to show: %+v", state.LastUsage)
	}
	if state.Estimate <= 0 {
		t.Fatal("the reopened ceiling is missing")
	}

	sendContext(t, resumed, "first request after reopen")
	history, err := s.History(e.Session.ID)
	if err != nil {
		t.Fatal(err)
	}
	var attempts int
	for _, r := range history {
		if r.Kind == "compaction" || r.Kind == "compaction_error" {
			attempts++
		}
	}
	if attempts == 0 {
		t.Fatalf("an unpaired report priced the first request after reopen: ceiling %d bytes against a window of %d should have gated on the bound", state.Estimate, base+20_000)
	}
}

// A committed checkpoint replaces the view every measurement was taken from, so the
// number the readout shows cannot outlive it: a stale prompt_tokens would advertise
// content that has just been summarized away, at several times its new cost. The
// refreshed ceiling carries the readout instead, and the next report lands over it.
func TestCommittedCheckpointEndsTheStaleMeasurement(t *testing.T) {
	server := completionServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		input := decodeContext(t, r)
		if len(input.Tools) == 0 {
			stream(w, harness.Message{Role: "assistant", Content: "Goal: continue. Observed: nothing yet."})
			return
		}
		streamUsage(w, "answered", 900, 21)
	}))
	defer server.Close()
	s, e := open(t, t.TempDir(), harness.Provider{BaseURL: server.URL, Client: server.Client, Model: "fixture"})
	if err := e.ConfigureCompaction(harness.CompactionOptions{KeepRecent: 1000}); err != nil {
		t.Fatal(err)
	}
	seedContext(t, s, e, 2)
	sendContext(t, e, "report your accounting")
	if got := e.State().Compaction.LastUsage; got == nil || got.PromptTokens != 900 {
		t.Fatalf("setup: the work request reported no accounting: %+v", got)
	}

	compact(t, e)
	state := e.State().Compaction
	if state.LastUsage != nil {
		t.Fatalf("a checkpoint let the measurement it replaced stay on screen: %+v", state.LastUsage)
	}
	if state.Estimate <= 0 {
		t.Fatal("the readout lost every figure instead of falling back to the ceiling")
	}

	sendContext(t, e, "price the compacted view")
	if got := e.State().Compaction.LastUsage; got == nil || got.PromptTokens != 900 {
		t.Fatalf("the next report did not return the readout: %+v", got)
	}
}

func TestCompactionRetainsOriginalsAndResumesLatestView(t *testing.T) {
	for _, ephemeral := range []bool{false, true} {
		t.Run(fmt.Sprintf("ephemeral=%t", ephemeral), func(t *testing.T) {
			var summaries, work atomic.Int32
			server := completionServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				input := decodeContext(t, r)
				if len(input.Tools) == 0 {
					n := summaries.Add(1)
					if n == 2 && !strings.Contains(input.Messages[1].Content, "summary-1") {
						t.Error("repeated compaction lost the previous summary")
					}
					stream(w, harness.Message{Role: "assistant", Content: fmt.Sprintf("summary-%d: preserve the user's original goal", n)})
					return
				}
				work.Add(1)
				if input.Messages[0].Content != "current instructions" || input.Model != "saved-model" {
					t.Errorf("resume changed prompt/model: %+v", input)
				}
				if !strings.Contains(input.Messages[1].Content, "summary-2") || strings.Contains(input.Messages[1].Content, "summary-1") {
					t.Error("work did not select exactly the latest summary")
				}
				for _, m := range input.Messages[2:] {
					if strings.HasPrefix(m.Content, "original-0:") {
						t.Error("summarized prefix was reinserted on resume")
					}
				}
				stream(w, harness.Message{Role: "assistant", Content: "continued"})
			}))
			defer server.Close()
			s, err := harness.OpenStore(filepath.Join(t.TempDir(), "state"), ephemeral)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = s.Close() }()
			session, err := s.Create(t.TempDir(), "saved-model")
			if err != nil {
				t.Fatal(err)
			}
			provider := harness.Provider{BaseURL: server.URL, Client: server.Client, Model: session.Model}
			e, err := harness.NewEngine(s, provider, session)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = e.Close() }()
			if err := e.ConfigureCompaction(harness.CompactionOptions{KeepRecent: 1000}); err != nil {
				t.Fatal(err)
			}
			seedContext(t, s, e, 5)
			originals, err := s.History(session.ID)
			if err != nil {
				t.Fatal(err)
			}
			compact(t, e)
			seedContext(t, s, e, 2)
			compact(t, e)
			history, err := s.History(session.ID)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(history[:len(originals)], originals) {
				t.Fatal("compaction modified original records")
			}
			var checkpoints []harness.Compaction
			for _, record := range history {
				if record.Kind == "compaction" {
					var c harness.Compaction
					if err := json.Unmarshal(record.Data, &c); err != nil {
						t.Fatal(err)
					}
					checkpoints = append(checkpoints, c)
				}
			}
			if len(checkpoints) != 2 || checkpoints[1].Previous != checkpoints[0].ID || checkpoints[1].CoveredThrough <= checkpoints[0].CoveredThrough || checkpoints[1].Snapshot <= checkpoints[1].CoveredThrough {
				t.Fatalf("invalid checkpoints: %+v", checkpoints)
			}
			if err := e.Close(); err != nil {
				t.Fatal(err)
			}
			if !ephemeral {
				if err := s.Close(); err != nil {
					t.Fatal(err)
				}
				s, err = harness.OpenStore(s.Directory, false)
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = s.Close() }()
			}
			resumed, err := harness.NewEngine(s, provider, session)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = resumed.Close() }()
			resumed.Prompt = func(context.Context, string) (string, error) { return "current instructions", nil }
			if summaries.Load() != 2 || work.Load() != 0 || resumed.State().Active {
				t.Fatal("reopening started inference")
			}
			sendContext(t, resumed, "continue deliberately")
			if work.Load() != 1 || summaries.Load() != 2 {
				t.Fatal("resume did not reuse the saved summary")
			}
		})
	}
}

func TestAutomaticCompactionAcrossToolBatchesFreezesRunPrompt(t *testing.T) {
	var summaries, steps atomic.Int32
	var changed atomic.Bool
	server := completionServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		input := decodeContext(t, r)
		if len(input.Tools) == 0 {
			summaries.Add(1)
			stream(w, harness.Message{Role: "assistant", Content: "Goal: inspect the file. Observed: previous reads succeeded. Continue remaining reads."})
			return
		}
		n := steps.Add(1)
		want := "prompt-A"
		if n == 8 {
			want = "prompt-B"
		}
		if input.Messages[0].Content != want {
			t.Errorf("request %d prompt=%q, want %q", n, input.Messages[0].Content, want)
		}
		// Every retained batch must preserve all of its result correlations.
		outstanding := map[string]bool{}
		for _, m := range input.Messages {
			if m.Role != "tool" && len(outstanding) > 0 {
				t.Error("message splits an assistant tool batch")
			}
			for _, c := range m.ToolCalls {
				outstanding[c.ID] = true
			}
			if m.Role == "tool" {
				if !outstanding[m.ToolCallID] {
					t.Error("orphan tool result")
				}
				delete(outstanding, m.ToolCallID)
			}
		}
		if len(outstanding) != 0 {
			t.Error("missing tool result")
		}
		if n <= 6 {
			changed.Store(true)
			stream(w, harness.Message{Role: "assistant", ReasoningContent: "retained reasoning", ToolCalls: []harness.ToolCall{call("read", `{"path":"large"}`), call("read", `{"path":"small"}`)}})
		} else {
			stream(w, harness.Message{Role: "assistant", Content: "reads complete"})
		}
	}))
	defer server.Close()
	s, e := open(t, t.TempDir(), harness.Provider{BaseURL: server.URL, Client: server.Client, Model: "synthetic"})
	if err := os.WriteFile(filepath.Join(e.Session.Directory, "large"), []byte(strings.Repeat("file-detail ", 480)), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(e.Session.Directory, "small"), []byte("asymmetric second result"), 0o600); err != nil {
		t.Fatal(err)
	}
	e.Prompt = func(context.Context, string) (string, error) {
		if changed.Load() {
			return "prompt-B", nil
		}
		return "prompt-A", nil
	}
	// The window was tuned when the tool definitions cost 6211 estimated
	// bytes; keep the same room above whatever they cost now.
	if err := e.ConfigureCompaction(harness.CompactionOptions{Window: toolBudget() + 21000 - 6211, KeepRecent: 1000, SummaryOutput: 500}); err != nil {
		t.Fatal(err)
	}
	e.StartProgramStatus()
	sendContext(t, e, "Inspect the file through six complete paired batches; preserve this initial goal.")
	if summaries.Load() < 2 {
		t.Fatalf("automatic summaries=%d, want repeated compaction", summaries.Load())
	}
	sendContext(t, e, "new run uses edited instructions")
	history, err := s.History(e.Session.ID)
	if err != nil {
		t.Fatal(err)
	}
	var promptCount int
	for _, record := range history {
		if record.Kind == "prompt" {
			promptCount++
		}
	}
	if promptCount != 2 {
		t.Fatalf("prompt snapshots=%d, want one per run", promptCount)
	}
	if got, want := e.StopProgramStatus(), []string{"idle", "working", "idle", "working", "idle", "clear"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("automatic compaction split work intervals: %v, want %v", got, want)
	}
}

func TestCompactedUnknownEffectsRetainRunQualifiedReferences(t *testing.T) {
	var summaries atomic.Int32
	var refs []harness.MessageReference
	server := completionServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		input := decodeContext(t, r)
		if len(input.Tools) == 0 {
			summaries.Add(1)
			stream(w, harness.Message{Role: "assistant", Content: "Some prior work exists; exact recovery data is separate."})
			return
		}
		text := input.Messages[1].Content
		for _, ref := range refs {
			encoded, err := json.Marshal(ref)
			if err != nil {
				t.Error(err)
			}
			if !strings.Contains(text, string(encoded)) {
				t.Errorf("lost original reference %s", encoded)
			}
		}
		for _, want := range []string{"UNKNOWN", "opaque-scope", "opaque-request", "old-binding", "output_recorded\":true"} {
			if !strings.Contains(text, want) {
				t.Errorf("recovery notes lost %q", want)
			}
		}
		stream(w, harness.Message{Role: "assistant", Content: "inspect the originals, no replay"})
	}))
	defer server.Close()
	s, e := open(t, t.TempDir(), harness.Provider{BaseURL: server.URL, Client: server.Client, Model: "synthetic"})
	for _, run := range []string{"first-run", "later-run"} {
		c := call("send_message", `{"text":"effect uncertain","to":{}}`)
		c.ID = "provider-reused-call"
		appendEvidence(t, s, e.Session.ID, run, "message", harness.Message{Role: "assistant", ToolCalls: []harness.ToolCall{c}})
		command := harness.Command{Caller: "original", ID: run, Target: harness.Target{Store: "peer-store", Conversation: "peer", Execution: run}, Source: &harness.Source{Target: e.Target, RunID: run, ToolCallID: c.ID}}
		ref := harness.MessageReference{Target: command.Target, Caller: command.Caller, ID: command.ID}
		refs = append(refs, ref)
		appendEvidence(t, s, e.Session.ID, run, "outgoing_send", harness.OutgoingSend{Command: command, Reference: ref, Phase: "dispatch_entered"})
		if run == "later-run" {
			// A tool can complete successfully while its send admission remains
			// uncertain. Its structured completion must not erase that uncertainty.
			appendEvidence(t, s, e.Session.ID, run, "message", harness.Message{Role: "tool", ToolCallID: c.ID, Content: "admission response lost"})
			appendEvidence(t, s, e.Session.ID, run, "tool_outcome", harness.ToolOutcome{CallID: c.ID, Outcome: "success"})
		}
	}
	c := call("reply", `{"text":"unknown port effect"}`)
	appendEvidence(t, s, e.Session.ID, "port-run", "message", harness.Message{Role: "assistant", ToolCalls: []harness.ToolCall{c}})
	appendEvidence(t, s, e.Session.ID, "port-run", "port_send", harness.PortSend{Run: "port-run", ToolCall: c.ID, Request: harness.PortRequestRef{Scope: "opaque-scope", ID: "opaque-request"}, Binding: "old-binding", Phase: "dispatch_entered"})
	appendEvidence(t, s, e.Session.ID, "port-run", "message", harness.Message{Role: "tool", ToolCallID: c.ID, Content: "captured result without structured outcome"})
	seedContext(t, s, e, 3)
	if err := e.ConfigureCompaction(harness.CompactionOptions{KeepRecent: 500}); err != nil {
		t.Fatal(err)
	}
	compact(t, e)
	if err := e.Close(); err != nil {
		t.Fatal(err)
	}
	resumed, err := harness.NewEngine(s, e.Provider, e.Session)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resumed.Close() }()
	sendContext(t, resumed, "inspect unknown effects")
	if summaries.Load() != 1 {
		t.Fatal("resume generated a fresh summary")
	}
}

func TestCompactionMaintenanceQueuesWithoutRunBarrierAndCancels(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	var summaries, work atomic.Int32
	server := completionServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		input := decodeContext(t, r)
		if len(input.Tools) == 0 {
			if summaries.Add(1) == 1 {
				close(entered)
			}
			select {
			case <-release:
				stream(w, harness.Message{Role: "assistant", Content: "summary"})
			case <-r.Context().Done():
			}
			return
		}
		work.Add(1)
		for _, text := range []string{"arrived-next", "arrived-after", "deliberate-wake"} {
			count := 0
			for _, m := range input.Messages {
				if m.Content == text {
					count++
				}
			}
			if count != 1 {
				t.Errorf("%q count=%d, want once", text, count)
			}
		}
		stream(w, harness.Message{Role: "assistant", Content: "continued without replay"})
	}))
	defer server.Close()
	s, e := open(t, t.TempDir(), harness.Provider{BaseURL: server.URL, Client: server.Client, Model: "synthetic"})
	seedContext(t, s, e, 3)
	e.StartProgramStatus()
	if err := e.Compact(); err != nil {
		t.Fatal(err)
	}
	<-entered
	if state := e.State(); state.Active || state.RunID != "" {
		t.Fatal("maintenance invented a work run")
	}
	for _, when := range []string{"next_model_boundary", "after_current_run"} {
		text := "arrived-next"
		if when == "after_current_run" {
			text = "arrived-after"
		}
		r, err := e.Execute(harness.Command{Caller: "test", ID: text, Target: e.Target, Kind: "message", Text: text, When: when})
		if err != nil {
			t.Fatal(err)
		}
		if r.Wait != "" {
			t.Fatal("maintenance became a work-run barrier")
		}
	}
	if _, err := e.Execute(harness.Command{Caller: "test", ID: "interrupt", Target: e.Target, Kind: "interrupt"}); err != nil {
		t.Fatal(err)
	}
	until(t, "canceled maintenance", func() bool { return e.State().Compaction.Status == "canceled" })
	close(release)
	if work.Load() != 0 {
		t.Fatal("canceled compaction started queued work")
	}
	until(t, "maintenance hold", func() bool { return e.State().HoldReason == "compaction_canceled" })
	if got, want := e.ProgramStatuses(), []string{"idle", "working", "idle"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("canceled maintenance statuses = %v, want %v", got, want)
	}
	sendContext(t, e, "deliberate-wake")
	if summaries.Load() != 1 || work.Load() != 1 {
		t.Fatal("unexpected inference or replay")
	}
	history, err := s.History(e.Session.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, record := range history {
		if record.Kind == "compaction" {
			t.Fatal("canceled summary was committed")
		}
	}
}

func TestCompactionLengthFailureRetainsUsageAndOriginals(t *testing.T) {
	for _, usage := range []bool{false, true} {
		t.Run(fmt.Sprintf("usage=%t", usage), func(t *testing.T) {
			var requests atomic.Int32
			server := completionServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				input := decodeContext(t, r)
				if input.MaxTokens != 8192 || len(input.Tools) != 0 {
					t.Error("wrong summary allowance or tools")
				}
				if requests.Add(1) == 1 {
					stream(w, harness.Message{Role: "assistant", Content: "intermediate summary"})
					return
				}
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"incomplete\"},\"finish_reason\":\"length\"}]}\n\n")
				if usage {
					_, _ = fmt.Fprint(w, "data: {\"choices\":[],\"usage\":{\"prompt_tokens\":7011,\"completion_tokens\":8192,\"completion_tokens_details\":{\"reasoning_tokens\":7100}}}\n\n")
				}
				_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
			}))
			defer server.Close()
			s, e := open(t, t.TempDir(), harness.Provider{BaseURL: server.URL, Client: server.Client, Model: "fixture"})
			seedContext(t, s, e, 20)
			before, err := s.History(e.Session.ID)
			if err != nil {
				t.Fatal(err)
			}
			if err := e.Compact(); err != nil {
				t.Fatal(err)
			}
			until(t, "length failure", func() bool { return e.State().Compaction.Status == "failed" })
			message := e.State().Compaction.Error
			for _, want := range []string{"fragment 2", "max_tokens=8192", "previous view retained", `finish_reason="length"`} {
				if !strings.Contains(message, want) {
					t.Errorf("missing %q: %s", want, message)
				}
			}
			if usage {
				for _, want := range []string{"prompt_tokens=7011", "completion_tokens=8192", "reasoning_tokens=7100"} {
					if !strings.Contains(message, want) {
						t.Errorf("missing %q: %s", want, message)
					}
				}
			} else if !strings.Contains(message, "usage unavailable") {
				t.Error("invented usage")
			}
			after, err := s.History(e.Session.ID)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(before, after[:len(before)]) || requests.Load() != 2 {
				t.Fatal("changed originals or retried failure")
			}
			var responses int
			for _, r := range after {
				if r.Kind == "compaction" {
					t.Fatal("partial checkpoint committed")
				}
				if r.Kind != "provider_response" {
					continue
				}
				var diagnostic harness.ProviderDiagnostic
				if err := json.Unmarshal(r.Data, &diagnostic); err != nil {
					t.Fatal(err)
				}
				responses++
				if diagnostic.FinishReason == "length" && usage {
					if diagnostic.Usage == nil || diagnostic.Usage.CompletionTokensDetails == nil || diagnostic.Usage.CompletionTokensDetails.ReasoningTokens == nil || *diagnostic.Usage.CompletionTokensDetails.ReasoningTokens != 7100 {
						t.Fatal("failed response lost reasoning usage")
					}
				}
			}
			if responses != 2 {
				t.Fatal("missing fragment diagnostics")
			}
		})
	}
}

func TestCompactionRejectsToolsAndKeepsPreviousView(t *testing.T) {
	var summaryCalls atomic.Int32
	server := completionServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		input := decodeContext(t, r)
		if len(input.Tools) == 0 {
			summaryCalls.Add(1)
			stream(w, harness.Message{Role: "assistant", ToolCalls: []harness.ToolCall{call("write", `{"path":"should-not-exist","content":"bad"}`)}})
			return
		}
		if !strings.Contains(input.Messages[1].Content, "original-0:") {
			t.Error("failed compaction discarded old messages")
		}
		stream(w, harness.Message{Role: "assistant", Content: "ordinary work remains available"})
	}))
	defer server.Close()
	s, e := open(t, t.TempDir(), harness.Provider{BaseURL: server.URL, Client: server.Client, Model: "synthetic"})
	seedContext(t, s, e, 2)
	if err := e.Compact(); err != nil {
		t.Fatal(err)
	}
	until(t, "rejected summary", func() bool { return e.State().Compaction.Status == "failed" })
	sendContext(t, e, "continue without compaction")
	if _, err := os.Stat(filepath.Join(e.Session.Directory, "should-not-exist")); !os.IsNotExist(err) {
		t.Fatal("summarizer executed a tool")
	}
	if summaryCalls.Load() != 1 {
		t.Fatal("unexpected summary retry")
	}
	export, err := harness.ExportRecentErrors(context.Background(), s.Directory, e.Session.ID, 1, 0)
	if err != nil || len(export.Errors) != 1 || export.Errors[0].Failure.Kind != "compaction_error" {
		t.Fatalf("idle compaction failure not durable/exportable: %+v %v", export, err)
	}
	found := false
	for _, record := range export.Errors[0].Records {
		if record.Kind == "provider_response" {
			var evidence struct {
				Purpose   string `json:"purpose"`
				ToolCount int    `json:"tool_count"`
			}
			if err := json.Unmarshal(record.Data, &evidence); err != nil {
				t.Fatal(err)
			}
			found = evidence.Purpose == "compaction" && evidence.ToolCount == 1
		}
	}
	if !found {
		t.Fatal("summary attempt evidence missing")
	}
}

func TestHistoryPagesAndModelToolWorkInBothMessagingModes(t *testing.T) {
	for _, port := range []string{"", "/unavailable-port.sock"} {
		t.Run("port="+port, func(t *testing.T) {
			var steps atomic.Int32
			var sequence int64
			server := completionServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				input := decodeContext(t, r)
				if steps.Add(1) == 1 {
					found := false
					for _, tool := range input.Tools {
						found = found || strings.Contains(string(tool), `"name":"read_history"`)
					}
					if !found {
						t.Error("history tool missing in selected messaging mode")
					}
					stream(w, harness.Message{Role: "assistant", ToolCalls: []harness.ToolCall{call("read_history", fmt.Sprintf(`{"sequence":%d,"limit":17}`, sequence))}})
					return
				}
				var page harness.HistoryPage
				if err := json.Unmarshal([]byte(input.Messages[len(input.Messages)-1].Content), &page); err != nil {
					t.Error(err)
				}
				if page.Sequence != sequence || page.NextOffset == 0 || page.Kind != "message" {
					t.Errorf("history tool result %+v", page)
				}
				stream(w, harness.Message{Role: "assistant", Content: "read original history"})
			}))
			defer server.Close()
			s, e := open(t, t.TempDir(), harness.Provider{BaseURL: server.URL, Client: server.Client, Model: "synthetic"})
			appendEvidence(t, s, e.Session.ID, "seed", "message", harness.Message{Role: "user", Content: strings.Repeat("日本語🙂 details ", 100)})
			history, err := s.History(e.Session.ID)
			if err != nil {
				t.Fatal(err)
			}
			sequence = history[0].Sequence
			var reconstructed strings.Builder
			cursor, offset := sequence, 0
			for cursor == sequence {
				page, err := s.HistoryPage(e.Session.ID, cursor, offset, 1)
				if err != nil {
					t.Fatal(err)
				}
				reconstructed.WriteString(page.DataFragment)
				cursor, offset = page.NextSequence, page.NextOffset
			}
			if reconstructed.String() != string(history[0].Data) {
				t.Fatal("paging lost original UTF-8 JSON")
			}
			e.ConfigureMessagingPort(port)
			sendContext(t, e, "read a saved record without using the messaging port")
		})
	}
}

func TestOversizedNewInputIsNotSummarizedOrRetried(t *testing.T) {
	var calls atomic.Int32
	server := completionServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		stream(w, harness.Message{Role: "assistant", Content: "should not be called"})
	}))
	defer server.Close()
	_, e := open(t, t.TempDir(), harness.Provider{BaseURL: server.URL, Client: server.Client, Model: "synthetic"})
	if err := e.ConfigureCompaction(harness.CompactionOptions{Window: 10000}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Execute(harness.Command{Caller: "test", ID: "oversized", Target: e.Target, Kind: "message", Text: strings.Repeat("new protected input ", 2000)}); err != nil {
		t.Fatal(err)
	}
	until(t, "oversized input held", func() bool { return !e.State().Active })
	if calls.Load() != 0 || e.State().HoldReason == "" || e.State().Compaction.Status != "failed" {
		t.Fatalf("oversized input state: %+v, calls=%d", e.State(), calls.Load())
	}
	if err := e.Compact(); err != nil {
		t.Fatal(err)
	}
	until(t, "first-use protection after failed work", func() bool { return e.State().Compaction.Status == "failed" })
	if calls.Load() != 0 {
		t.Fatal("failed run record made first-use input eligible for summarization")
	}
}

func TestCompactionCatchesUpEligibleArrivalsBeforeWorkSnapshot(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	var summaries, work atomic.Int32
	server := completionServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		input := decodeContext(t, r)
		if len(input.Tools) == 0 {
			if summaries.Add(1) == 1 {
				close(entered)
				select {
				case <-release:
				case <-r.Context().Done():
					return
				}
			}
			stream(w, harness.Message{Role: "assistant", Content: "older coding work summarized"})
			return
		}
		n := work.Add(1)
		foundNext, foundAfter := false, false
		for _, m := range input.Messages {
			foundNext = foundNext || m.Content == "arrived-next"
			foundAfter = foundAfter || m.Content == "arrived-after"
		}
		if !foundNext || (n == 1 && foundAfter) || (n == 2 && !foundAfter) {
			t.Errorf("work %d violated catch-up/barrier: next=%t after=%t", n, foundNext, foundAfter)
		}
		stream(w, harness.Message{Role: "assistant", Content: "settled"})
	}))
	defer server.Close()
	s, e := open(t, t.TempDir(), harness.Provider{BaseURL: server.URL, Client: server.Client, Model: "synthetic"})
	seedContext(t, s, e, 4)
	if err := e.ConfigureCompaction(harness.CompactionOptions{Window: 17000, KeepRecent: 1000, SummaryOutput: 300}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Execute(harness.Command{Caller: "test", ID: "begin", Target: e.Target, Kind: "message", Text: "begin work and keep this verbatim"}); err != nil {
		t.Fatal(err)
	}
	<-entered
	for _, when := range []string{"next_model_boundary", "after_current_run"} {
		text := "arrived-next"
		if when == "after_current_run" {
			text = "arrived-after"
		}
		if _, err := e.Execute(harness.Command{Caller: "test", ID: text, Target: e.Target, Kind: "message", Text: text, When: when}); err != nil {
			t.Fatal(err)
		}
	}
	close(release)
	until(t, "both work boundaries settled", func() bool { return !e.State().Active && e.State().Pending == 0 })
	if e.State().LastError != "" || work.Load() != 2 {
		t.Fatalf("work=%d state=%+v", work.Load(), e.State())
	}
}

func TestCompactionDefaultRecentTargetAllowsShorterSafeSuffix(t *testing.T) {
	for _, toolBatch := range []bool{false, true} {
		for _, automatic := range []bool{false, true} {
			t.Run(fmt.Sprintf("tool_batch=%t/automatic=%t", toolBatch, automatic), func(t *testing.T) {
				const recent = "Small recent answer."
				const fresh = "Continue from the recent answer, keeping this new input verbatim."
				var summaries, work atomic.Int32
				server := completionServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					input := decodeContext(t, r)
					if len(input.Tools) == 0 {
						wantOutput := 8192
						if automatic {
							// The default summary output is a tenth of the window.
							wantOutput = 1700
						}
						if input.MaxTokens != wantOutput {
							t.Errorf("default summary output = %d, want %d", input.MaxTokens, wantOutput)
						}
						summaries.Add(1)
						stream(w, harness.Message{Role: "assistant", Content: "Earlier large history summarized."})
						return
					}
					work.Add(1)
					foundRecent, foundFresh := false, false
					for _, m := range input.Messages {
						foundRecent = foundRecent || m.Content == recent
						foundFresh = foundFresh || m.Content == fresh
						if strings.Contains(m.Content, "large original history") || len(m.ToolCalls) != 0 || m.Role == "tool" {
							t.Error("oversized original exchange leaked into retained work input")
						}
					}
					if !foundRecent || !foundFresh {
						t.Error("compaction lost recent or first-use input")
					}
					stream(w, harness.Message{Role: "assistant", Content: "Continued work."})
				}))
				defer server.Close()
				s, e := open(t, t.TempDir(), harness.Provider{BaseURL: server.URL, Client: server.Client, Model: "fixture"})
				large := strings.Repeat("large original history ", 5000)
				if toolBatch {
					appendEvidence(t, s, e.Session.ID, "old", "message", harness.Message{Role: "user", Content: "Read the historical file."})
					c := call("read", `{"path":"old-file"}`)
					appendEvidence(t, s, e.Session.ID, "old", "message", harness.Message{Role: "assistant", ToolCalls: []harness.ToolCall{c}})
					appendEvidence(t, s, e.Session.ID, "old", "message", harness.Message{Role: "tool", ToolCallID: c.ID, Content: large})
					appendEvidence(t, s, e.Session.ID, "old", "tool_outcome", harness.ToolOutcome{CallID: c.ID, Outcome: "success"})
				} else {
					appendEvidence(t, s, e.Session.ID, "old", "message", harness.Message{Role: "user", Content: large})
				}
				appendEvidence(t, s, e.Session.ID, "old", "message", harness.Message{Role: "assistant", Content: recent})
				appendEvidence(t, s, e.Session.ID, "old", "run", map[string]string{"state": "settled"})
				originals, err := s.History(e.Session.ID)
				if err != nil {
					t.Fatal(err)
				}
				if automatic {
					if err := e.ConfigureCompaction(harness.CompactionOptions{Window: 17000}); err != nil {
						t.Fatal(err)
					}
					sendContext(t, e, fresh)
				} else {
					compact(t, e) // All manual settings, including the recent target, are defaults.
				}
				wantWork := int32(0)
				if automatic {
					wantWork = 1
				}
				if summaries.Load() == 0 || work.Load() != wantWork || e.State().Compaction.Status != "succeeded" {
					t.Fatalf("summaries=%d work=%d state=%+v", summaries.Load(), work.Load(), e.State())
				}
				history, err := s.History(e.Session.ID)
				if err != nil {
					t.Fatal(err)
				}
				if !reflect.DeepEqual(history[:len(originals)], originals) {
					t.Fatal("compaction changed original records")
				}
				for _, r := range history {
					if r.Kind == "compaction" {
						var c harness.Compaction
						if err := json.Unmarshal(r.Data, &c); err != nil {
							t.Fatal(err)
						}
						if c.FirstRetained != originals[len(originals)-2].Sequence {
							t.Fatal("cutoff did not retain the short recent answer")
						}
					}
				}
			})
		}
	}
}

func TestLargeHistoricalRecordIsSummarizedInOrderedFragments(t *testing.T) {
	var fragments strings.Builder
	var calls atomic.Int32
	server := completionServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		input := decodeContext(t, r)
		if len(input.Tools) != 0 {
			t.Error("summarizer must not offer tools")
		}
		parts := strings.SplitN(input.Messages[1].Content, "Next ordered transcript fragment (may split a large record; more fragments can follow):\n", 2)
		if len(parts) != 2 {
			t.Error("missing source fragment")
			return
		}
		fragments.WriteString(parts[1])
		calls.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, "data: {\"usage\":{\"prompt_tokens\":23,\"completion_tokens\":7},\"choices\":[]}\n\n")
		stream(w, harness.Message{Role: "assistant", Content: "Preserved start, middle and end of historical work."})
	}))
	defer server.Close()
	s, e := open(t, t.TempDir(), harness.Provider{BaseURL: server.URL, Client: server.Client, Model: "synthetic"})
	original := "START " + strings.Repeat("日本語🙂 old material ", 3000) + " MIDDLE " + strings.Repeat("more history ", 3000) + " END"
	appendEvidence(t, s, e.Session.ID, "old", "message", harness.Message{Role: "user", Content: original})
	appendEvidence(t, s, e.Session.ID, "old", "message", harness.Message{Role: "assistant", Content: "recent verbatim answer"})
	appendEvidence(t, s, e.Session.ID, "old", "run", map[string]string{"state": "settled"})
	if err := e.ConfigureCompaction(harness.CompactionOptions{Window: 8000, SummaryOutput: 300}); err != nil {
		t.Fatal(err)
	}
	compact(t, e)
	if calls.Load() < 3 {
		t.Fatalf("large source was not chunked: %d calls", calls.Load())
	}
	start := strings.Index(fragments.String(), `{"role"`)
	if start < 0 {
		t.Fatal("original JSON missing from fragments")
	}
	var reconstructed harness.Message
	if err := json.Unmarshal([]byte(strings.TrimSpace(fragments.String()[start:])), &reconstructed); err != nil {
		t.Fatal(err)
	}
	if reconstructed.Content != original {
		t.Fatal("fragmentation lost or reordered original content")
	}
	history, err := s.History(e.Session.ID)
	if err != nil {
		t.Fatal(err)
	}
	var c harness.Compaction
	if err := json.Unmarshal(history[len(history)-1].Data, &c); err != nil {
		t.Fatal(err)
	}
	if c.Usage == nil || c.Usage.PromptTokens != int(calls.Load())*23 || c.Usage.CompletionTokens != int(calls.Load())*7 {
		t.Fatalf("summary usage=%+v", c.Usage)
	}
}

// toolBudget is what the advertised built-in tool definitions add to the
// input estimate, so a window tuned for room above them survives new tools.
func toolBudget() int {
	total := 0
	for _, definition := range harness.ToolDefinitions() {
		total += len(definition) + 16
	}
	return total
}
