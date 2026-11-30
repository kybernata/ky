package tui

import (
	"encoding/json"
	"strconv"
	"strings"
	"testing"
	"time"

	"charm.land/bubbles/v2/viewport"
	tea "charm.land/bubbletea/v2"
	"github.com/kybernata/ky/internal/harness"
)

// TestCompactDuration pins the phrasing of a recorded span. Rounding is
// integer half-up at the second boundary, and the units change only at their
// natural carries.
func TestCompactDuration(t *testing.T) {
	for _, tc := range []struct {
		in   time.Duration
		want string
	}{
		{-time.Second, "0s"},
		{0, "0s"},
		{437 * time.Millisecond, "0s"},
		{18437 * time.Millisecond, "18s"},
		{18537 * time.Millisecond, "19s"},
		{59_400 * time.Millisecond, "59s"},
		{59_700 * time.Millisecond, "1m"},
		{252 * time.Second, "4m12s"},
		{300 * time.Second, "5m"},
		{3599 * time.Second, "59m59s"},
		{3600 * time.Second, "1h"},
		{3661 * time.Second, "1h01m"},
		{3757 * time.Second, "1h02m"},
		{7325 * time.Second, "2h02m"},
	} {
		if got := compactDuration(tc.in); got != tc.want {
			t.Errorf("compactDuration(%v)=%q, want %q", tc.in, got, tc.want)
		}
	}
}

func runRecord(t *testing.T, sequence int64, payload string) harness.Record {
	t.Helper()
	if !json.Valid([]byte(payload)) {
		t.Fatalf("fixture payload is not JSON: %s", payload)
	}
	return harness.Record{Sequence: sequence, RunID: "run-" + strconv.FormatInt(sequence, 10), Kind: "run", Data: json.RawMessage(payload)}
}

// timingBlocks collects the run-timing history rows of a document.
func timingBlocks(d *document) []block {
	var out []block
	for _, b := range d.blocks {
		if b.kind == blockRunTiming {
			out = append(out, b)
		}
	}
	return out
}

// TestDocumentReadsRunTiming checks that a run record's timing becomes its own
// dim row in history, placed where the run ended, and that the failure notice
// an interrupted run carries is not disturbed by it.
func TestDocumentReadsRunTiming(t *testing.T) {
	ended := time.Date(2026, 11, 19, 22, 47, 0, 0, time.UTC)
	d := buildDocument([]harness.Record{runRecord(t, 1, `{"state":"settled","ended":"2026-11-19T22:47:00Z","elapsed_ms":18437}`)})
	blocks := timingBlocks(d)
	if len(blocks) != 1 {
		t.Fatalf("timing row count=%d, want 1: %+v", len(blocks), d.blocks)
	}
	// The stamp is asserted against the same instant in the operator's zone,
	// since rendering is defined as Local.
	want := "Crunched for 18s · done " + ended.Local().Format("3:04 PM")
	if blocks[0].text != want {
		t.Fatalf("timing row = %q, want %q", blocks[0].text, want)
	}

	d = buildDocument([]harness.Record{runRecord(t, 2, `{"state":"failed_or_interrupted","error":"boom","ended":"2026-11-19T22:47:00Z","elapsed_ms":2500}`)})
	blocks = timingBlocks(d)
	if len(blocks) != 1 || blocks[0].text != "Crunched for 3s · done "+ended.Local().Format("3:04 PM") {
		t.Fatalf("an interrupted run must still show its span: %+v", blocks)
	}
	if len(d.blocks) != 2 || d.blocks[1].kind != blockNotice || d.blocks[1].text != "run error: boom" {
		t.Fatalf("failure notice lost or reordered: %+v", d.blocks)
	}
}

// TestTimingRowsFollowHistoryOrder pins the point of the feature: with
// several runs, each span appears at its own place in the conversation, so
// the pacing of every part is readable.
func TestTimingRowsFollowHistoryOrder(t *testing.T) {
	user := func(seq int64, text string) harness.Record {
		b, _ := json.Marshal(harness.Message{Role: "user", Content: text})
		return harness.Record{Sequence: seq, RunID: "run-a", Kind: "message", Data: b}
	}
	d := buildDocument([]harness.Record{
		user(1, "first"),
		runRecord(t, 2, `{"state":"settled","elapsed_ms":1000}`),
		user(3, "second"),
		runRecord(t, 4, `{"state":"settled","elapsed_ms":2000}`),
	})
	if len(d.blocks) != 4 {
		t.Fatalf("blocks=%d, want user/timing/user/timing: %+v", len(d.blocks), d.blocks)
	}
	if d.blocks[0].kind != blockUser || d.blocks[1].kind != blockRunTiming || d.blocks[2].kind != blockUser || d.blocks[3].kind != blockRunTiming {
		t.Fatalf("history order broken: %+v", d.blocks)
	}
	if d.blocks[1].text != "Crunched for 1s" || d.blocks[3].text != "Crunched for 2s" {
		t.Fatalf("spans misphrased: %q / %q", d.blocks[1].text, d.blocks[3].text)
	}
}

// TestDocumentTreatsMissingTimingAsUnknown covers history written before timing
// existed, and the rule that an unusable span yields no row rather than a zero.
// A run record without timing adds nothing: it never borrows an earlier run's
// figure, and it never claims zero.
func TestDocumentTreatsMissingTimingAsUnknown(t *testing.T) {
	for _, payload := range []string{
		`{"state":"settled"}`,
		`{"state":"settled","elapsed_ms":null}`,
		`{"state":"settled","elapsed_ms":-5}`,
		`{"state":"settled","ended":"2026-11-19T22:47:00Z"}`,
		`{"state":"failed_or_interrupted","error":"boom"}`,
	} {
		d := buildDocument([]harness.Record{runRecord(t, 3, payload)})
		if got := timingBlocks(d); len(got) != 0 {
			t.Errorf("payload %s must yield no timing row, got %+v", payload, got)
		}
	}

	// Corrupt data is unknown, not zero. It is built directly because the
	// fixture helper asserts its own payloads are valid JSON.
	d := buildDocument([]harness.Record{{Sequence: 7, RunID: "run-7", Kind: "run", Data: json.RawMessage(`not json`)}})
	if got := timingBlocks(d); len(got) != 0 {
		t.Fatalf("unreadable run record produced a timing row: %+v", got)
	}

	// A timed run followed by an older-format run: the timed row stays where it
	// belongs, and the untimed run simply contributes nothing.
	d = buildDocument([]harness.Record{
		runRecord(t, 4, `{"state":"settled","ended":"2026-11-19T22:47:00Z","elapsed_ms":18437}`),
		runRecord(t, 5, `{"state":"settled"}`),
	})
	if got := timingBlocks(d); len(got) != 1 || got[0].seq != 4 {
		t.Fatalf("untimed run borrowed or displaced a row: %+v", got)
	}
}

// TestTimingRowFromStoredHistory closes the seam the design depends on: timing
// written through the real store reaches rendered history rather than the
// status row. The payload is built with the keys the owner's work loop writes,
// and the assertion drives the model's normal refresh rather than decoding by
// hand.
func TestTimingRowFromStoredHistory(t *testing.T) {
	store, err := harness.OpenStore(t.TempDir(), false)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	session, err := store.Create(t.TempDir(), "synthetic")
	if err != nil {
		t.Fatal(err)
	}
	engine, err := harness.NewEngine(store, harness.Provider{}, session)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = engine.Close() }()

	appendFixture(t, store, session.ID, "run-e", "run_start", map[string]any{"target": engine.Target, "model": "synthetic"})
	ended := time.Date(2026, 11, 19, 22, 47, 0, 0, time.UTC)
	appendFixture(t, store, session.ID, "run-e", "run", map[string]any{"state": "settled", "ended": ended.Format(time.RFC3339), "elapsed_ms": int64(18437)})

	m := model{engine: engine, draft: newDraft(true), view: viewport.New(viewport.WithWidth(80), viewport.WithHeight(10)), width: 80, follow: true, groupOpen: map[string]bool{}, resultOpen: map[string]bool{}}
	next, _ := m.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
	m = next.(model)
	// The span is asserted exactly; the stamp is compared against the same
	// instant in the operator's zone, since rendering is defined as Local.
	want := "Crunched for 18s · done " + ended.Local().Format("3:04 PM")
	if !strings.Contains(m.stable, want) {
		t.Fatalf("history missing the timing row %q:\n%s", want, m.stable)
	}
	// The status row no longer carries the settled figure: it lives in
	// history now.
	if strings.Contains(m.statusRow(80), "Crunched") {
		t.Fatalf("settled timing still in the status row: %q", m.statusRow(80))
	}
}

// TestUntimedFailureStillRendersNotice guards the trap in sharing one case with
// timing: a run record written before elapsed_ms existed carries an outcome the
// view must keep showing. Missing timing is unknown, never a reason to drop the
// error it accompanies.
func TestUntimedFailureStillRendersNotice(t *testing.T) {
	for _, payload := range []string{
		`{"state":"failed_or_interrupted","error":"boom"}`,
		`{"state":"failed_or_interrupted","error":"boom","elapsed_ms":null}`,
		`{"state":"failed_or_interrupted","error":"boom","elapsed_ms":-1}`,
	} {
		d := buildDocument([]harness.Record{runRecord(t, 9, payload)})
		if len(d.blocks) != 1 || d.blocks[0].kind != blockNotice || d.blocks[0].text != "run error: boom" {
			t.Errorf("payload %s lost its failure notice: %+v", payload, d.blocks)
		}
	}
}

// TestDocumentKeepsSpanWithoutEndStamp pins the partial case: a known span with
// an unreadable end stamp still reports the span, and simply loses the "done"
// decoration rather than guessing a time.
func TestDocumentKeepsSpanWithoutEndStamp(t *testing.T) {
	d := buildDocument([]harness.Record{runRecord(t, 8, `{"state":"settled","ended":"yesterday","elapsed_ms":18437}`)})
	blocks := timingBlocks(d)
	if len(blocks) != 1 {
		t.Fatalf("a known span must survive an unreadable end stamp: %+v", d.blocks)
	}
	if blocks[0].text != "Crunched for 18s" {
		t.Fatalf("span-only row = %q", blocks[0].text)
	}
}

// TestPhraseRunTimingDecoratesFacts checks the phrasing the TUI owns: the end
// stamp is local-zone, and an absent or unreadable stamp simply drops the
// decoration.
func TestPhraseRunTimingDecoratesFacts(t *testing.T) {
	facts := runFacts{
		ended:   time.Date(2026, 11, 19, 16, 47, 0, 0, time.Local),
		elapsed: 18437 * time.Millisecond,
	}
	if got := phraseRunTiming(facts); got != "Crunched for 18s · done 4:47 PM" {
		t.Fatalf("phrased timing = %q", got)
	}
	if got := phraseRunTiming(runFacts{elapsed: 252 * time.Second}); got != "Crunched for 4m12s" {
		t.Fatalf("span-only phrasing = %q", got)
	}
}

// TestTimingRowCarriesGutterMarker pins the timing row's gutter literally (the
// convention that makes marker tests pin the row, not the constant): the
// gutter is the two-space blank every marked section reserves, so the text
// starts in the same column as its neighbors' content, dimmed, with no
// selection affordance.
func TestTimingRowCarriesGutterMarker(t *testing.T) {
	d := buildDocument([]harness.Record{runRecord(t, 1, `{"state":"settled","elapsed_ms":18437}`)})
	m := model{width: 80, doc: d}
	m.rebuildContent()
	rows := stripRows(m.rows)
	if len(rows) != 1 {
		t.Fatalf("rows=%d, want one timing row: %q", len(rows), rows)
	}
	if rows[0] != "  Crunched for 18s" {
		t.Fatalf("timing row = %q", rows[0])
	}
	if !strings.Contains(m.rows[0].text, sgrDim) {
		t.Fatalf("timing row is not styled as secondary: %q", m.rows[0].text)
	}
	if len(m.nav) != 0 {
		t.Fatalf("timing row became a navigation target: %+v", m.nav)
	}
}
