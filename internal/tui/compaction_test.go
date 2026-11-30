package tui

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/kybernata/ky/internal/harness"
)

func TestPromptChangeNotices(t *testing.T) {
	store, engine, m, update := newFixtureModel(t)
	steps := []struct {
		name        string
		hash        any
		composition string
		wantNotices int
	}{
		{"initial historical capture", "hash-a", "", 0},
		{"unchanged historical capture", "hash-a", "", 0},
		{"malformed hash ignored", 42, "", 0},
		{"empty hash ignored", "", "ignored-composition", 0},
		{"same after ignored captures", "hash-a", "", 0},
		{"changed historical capture", "hash-b", "", 1},
		{"composition matches historical hash", "hash-b", "hash-b", 1},
		{"changed composition with same text hash", "hash-b", "composition-c", 2},
		{"same composition with changed text hash", "hash-d", "composition-c", 2},
		{"historical fallback after composition", "hash-e", "", 3},
	}
	for _, step := range steps {
		t.Run(step.name, func(t *testing.T) {
			appendFixture(t, store, engine.Session.ID, step.name, "prompt", map[string]any{
				"text": "PRIVATE INSTRUCTIONS", "source": "application",
				"hash": step.hash, "composition_hash": step.composition,
				"documents": []map[string]string{{"text": "PRIVATE DOCUMENT", "source": "PRIVATE PATH"}},
			})
			update(tick{})
			text := ansi.Strip(m.stable)
			if got := strings.Count(text, "Instructions changed for this run"); got != step.wantNotices {
				t.Fatalf("got %d notices, want %d:\n%s", got, step.wantNotices, text)
			}
			for _, private := range []string{"PRIVATE", "hash-", "composition-", "ignored-composition"} {
				if strings.Contains(text, private) {
					t.Fatalf("prompt details leaked to history view: %q", text)
				}
			}
			if len(m.nav) != 0 {
				t.Fatal("prompt metadata or notices became copyable history entries")
			}
		})
	}
	// A rebuild from retained history must not manufacture additional notices.
	m.contentDirty = true
	update(tick{})
	if got := strings.Count(ansi.Strip(m.stable), "Instructions changed for this run"); got != 3 {
		t.Fatalf("rebuild changed notice count: %d", got)
	}
}

func TestCompactionF6PreservesDraftFocusAndScroll(t *testing.T) {
	for _, focus := range []int{focusComposer, focusHistory} {
		t.Run(map[int]string{focusComposer: "composer", focusHistory: "history"}[focus], func(t *testing.T) {
			store, engine, m, update := newFixtureModel(t)
			appendFixture(t, store, engine.Session.ID, "old", "message", harness.Message{Role: "assistant", Content: strings.Repeat("original history\n", 80)})
			update(tick{})
			m.draft.SetValue("/compact\nUNSENT DRAFT")
			m.setFocus(focus)
			m.view.SetYOffset(4)
			m.follow = false
			m.caller = "compaction-test"
			beforeY, beforeSelection := m.view.YOffset(), m.selKey
			next, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyF6})
			*m = next.(model)
			if cmd != nil {
				t.Fatal("F6 returned an editor or quit command")
			}
			if m.draft.Value() != "/compact\nUNSENT DRAFT" || m.focus != focus || m.selKey != beforeSelection || m.follow || m.view.YOffset() != beforeY {
				t.Fatal("F6 changed the draft, focus, selection or scroll")
			}
			if engine.State().Active || engine.State().RunID != "" {
				t.Fatal("F6 started a work run")
			}
			records, err := store.History(engine.Session.ID)
			if err != nil {
				t.Fatal(err)
			}
			for _, r := range records {
				if r.Kind == "message" {
					var msg harness.Message
					if err := json.Unmarshal(r.Data, &msg); err != nil {
						t.Fatal(err)
					}
					if msg.Role == "user" {
						t.Fatal("F6 submitted the unsent draft")
					}
				}
			}
		})
	}
}

func TestCompactionFoldClickAndKeyboardDisclosure(t *testing.T) {
	store, engine, m, update := newFixtureModel(t)
	sid := engine.Session.ID
	appendFixture(t, store, sid, "old", "message", harness.Message{Role: "user", Content: "ORIGINAL REQUEST"})
	appendFixture(t, store, sid, "", "compaction", map[string]any{
		"id": "compact-1", "covered_through": 2, "first_retained": 3,
		"summary": "RETAINED SUMMARY DETAIL", "reason": "manual", "model": "synthetic",
	})
	update(tick{})
	update(tea.WindowSizeMsg{Width: 80, Height: 60})
	m.view.GotoTop()
	if len(m.nav) != 2 || m.nav[1].msg.kind != blockCompaction {
		t.Fatalf("fixture setup: want user message plus compaction fold, got %+v", m.nav)
	}
	fold := m.nav[1]
	revealed := func() bool {
		return strings.Contains(strings.Join(strings.Fields(ansi.Strip(m.stable)), " "), "RETAINED SUMMARY DETAIL")
	}
	if revealed() {
		t.Fatal("folded summary revealed detail without a toggle")
	}
	click := func(n navEntry) {
		t.Helper()
		update(tea.MouseClickMsg{Button: tea.MouseLeft, X: 2, Y: n.row - m.view.YOffset()})
	}
	// A click on the fold row expands it and reveals the summary body.
	click(fold)
	if !revealed() {
		t.Fatalf("click did not expand the summary:\n%s", ansi.Strip(m.stable))
	}
	// Clicking the fold row again collapses it.
	fold = m.nav[1]
	click(fold)
	if revealed() {
		t.Fatal("second click did not fold the summary back")
	}
	// Keyboard parity: selecting the fold and pressing Enter toggles it.
	m.setFocus(focusHistory)
	m.selKey = messageKey(fold.msg.seq)
	m.contentDirty = true
	m.refresh()
	update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if !revealed() {
		t.Fatal("Enter did not expand the selected summary")
	}
	// The Copy affordance on the fold row copies without touching disclosure.
	hit := m.rows[m.nav[1].row].ref.copy
	if hit == nil {
		t.Fatal("fold row lost its Copy affordance")
	}
	before := revealed()
	update(tea.MouseClickMsg{Button: tea.MouseLeft, X: hit.x0 + 1, Y: m.nav[1].row - m.view.YOffset()})
	if revealed() != before {
		t.Fatal("Copy click changed disclosure")
	}
}

func TestCompactionSlashTextIsOrdinaryInput(t *testing.T) {
	store, engine, m, update := newFixtureModel(t)
	m.caller = "compaction-test"
	m.draft.SetValue("/compact")
	update(tea.KeyPressMsg{Code: tea.KeyEnter})
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		records, err := store.History(engine.Session.ID)
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range records {
			if r.Kind == "message" {
				var msg harness.Message
				if err := json.Unmarshal(r.Data, &msg); err != nil {
					t.Fatal(err)
				}
				if msg.Role == "user" && msg.Content == "/compact" {
					return
				}
			}
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("/compact was intercepted rather than submitted as literal text")
}

type compactionTransport func(*http.Request) (*http.Response, error)

func (f compactionTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func TestCompactionCtrlCInterruptsIdleMaintenance(t *testing.T) {
	store, engine, m, _ := newFixtureModel(t)
	for range 24 {
		appendFixture(t, store, engine.Session.ID, "old", "message", harness.Message{Role: "user", Content: strings.Repeat("old user context ", 100)})
		appendFixture(t, store, engine.Session.ID, "old", "message", harness.Message{Role: "assistant", Content: strings.Repeat("old assistant context ", 100)})
	}
	// Legacy settled-run evidence makes these old messages eligible rather
	// than newly submitted input that has never reached a model boundary.
	appendFixture(t, store, engine.Session.ID, "old", "run", map[string]any{"state": "settled"})
	entered := make(chan struct{}, 1)
	engine.Provider.BaseURL = "https://provider.invalid"
	engine.Provider.Client = &http.Client{Transport: compactionTransport(func(r *http.Request) (*http.Response, error) {
		entered <- struct{}{}
		<-r.Context().Done()
		return nil, r.Context().Err()
	})}
	if err := engine.Compact(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatalf("compaction did not reach fixture provider: %+v", engine.State().Compaction)
	}
	if s := engine.State(); s.Active || !compactionBusy(s.Compaction) {
		t.Fatalf("expected idle maintenance, got %+v", s)
	}
	m.caller = "compaction-test"
	m.draft.SetValue("still unsent")
	next, cmd := m.Update(tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl})
	*m = next.(model)
	if cmd != nil {
		t.Fatal("Ctrl+C quit during maintenance")
	}
	deadline := time.Now().Add(5 * time.Second)
	for compactionBusy(engine.State().Compaction) && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if engine.State().Compaction.Status != "canceled" {
		t.Fatalf("interrupt did not cancel maintenance: %+v (TUI error %q)", engine.State().Compaction, m.error)
	}
	if m.draft.Value() != "still unsent" {
		t.Fatal("interrupt changed the unsent draft")
	}
	_, cmd = m.Update(tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl})
	if cmd == nil {
		t.Fatal("Ctrl+C no longer exits after maintenance ends")
	}
}

// compactTokens keeps at most four visible digits, rounds half-up in integer
// tenths, drops the trailing zero, and carries to the next scale before a
// value could render as "1000k".
func TestCompactTokens(t *testing.T) {
	for _, tc := range []struct {
		n    int
		want string
	}{
		{0, "0"},
		{39, "39"},
		{999, "999"},
		{1_000, "1k"},
		{1_049, "1k"},
		{2_000, "2k"},
		{6_132, "6.1k"},
		{6_150, "6.2k"},
		{8_192, "8.2k"},
		{12_345, "12.3k"},
		{99_944, "99.9k"},
		{99_995, "100k"},
		{999_949, "999.9k"},
		{999_950, "1M"},
		{1_049_999, "1M"},
		{1_500_000, "1.5M"},
		{2_000_000, "2M"},
		{999_949_999, "999.9M"},
		{999_950_000, "1G"},
	} {
		if got := compactTokens(tc.n); got != tc.want {
			t.Errorf("compactTokens(%d) = %q, want %q", tc.n, got, tc.want)
		}
	}
}

// Maintenance takes the activity label only while it runs. A nonzero estimate, a
// configured window and automatic compaction being available are state rather
// than activity, and a finished attempt is history — so nothing keeps the label
// open once the attempt settles.
func TestCompactionStatusAndContext(t *testing.T) {
	for _, options := range []harness.CompactionOptions{{}, {Window: 8192}, {Window: 8192, Disabled: true}} {
		_, engine, m, update := newFixtureModel(t)
		if err := engine.ConfigureCompaction(options); err != nil {
			t.Fatal(err)
		}
		update(tick{})
		m.state.Compaction.Estimate = 1234
		for _, status := range []string{"", "idle", "pending", "active", "succeeded", "failed", "canceled"} {
			m.state.Compaction.Status = status
			want := status == "pending" || status == "active"
			if got := strings.Contains(ansi.Strip(m.statusRow(200)), "Compacting"); got != want {
				t.Fatalf("options=%+v status=%s: labeled=%v, want %v", options, status, got, want)
			}
		}
		// Leftover report text does not keep the label either: the attempt is
		// over, and history carries its outcome.
		m.state.Compaction.Status, m.state.Compaction.Error = "failed", "summary failed: original history is unchanged"
		if got := ansi.Strip(m.statusRow(200)); strings.Contains(got, "Compacting") {
			t.Fatalf("options=%+v: a finished attempt kept the label: %q", options, got)
		}
	}
	// What a working attempt says, and only that: one row, and no size in it.
	for _, status := range []string{"pending", "active"} {
		t.Run(status, func(t *testing.T) {
			m := model{state: harness.State{Compaction: harness.CompactionState{Status: status, Estimate: 1234, Window: 8192}}}
			row := ansi.Strip(m.statusRow(200))
			if !strings.HasPrefix(row, spinnerFrame(0)+" Compacting") {
				t.Fatalf("label lost the activity: %q", row)
			}
			if strings.ContainsAny(row, "0123456789") || strings.Contains(row, "window") || strings.Contains(row, " / ") {
				t.Fatalf("status row should state no size: %q", row)
			}
			if strings.Contains(row, "\n") {
				t.Fatalf("maintenance should spend no extra row: %q", row)
			}
			if !compactionBusy(m.state.Compaction) {
				t.Fatal("maintenance interrupt guard disagrees with status")
			}
		})
	}
	// The word the row used to print when idle never appears at any width or in
	// any state.
	_, _, noisy, _ := newFixtureModel(t)
	for _, status := range []string{"", "idle", "pending", "active", "succeeded", "failed", "canceled"} {
		noisy.state.Compaction.Status = status
		for _, width := range []int{6, 20, 200} {
			row := ansi.Strip(noisy.statusRow(width))
			if strings.Contains(row, "idle") {
				t.Fatalf("status=%s leaked the idle word: %q", status, row)
			}
			if ansi.StringWidth(row) > width {
				t.Fatalf("status=%s overflowed %d: %q", status, width, row)
			}
		}
	}
}

// An automatic attempt runs inside a work run, whose loop has just set its own
// "preparing" phase. Maintenance replaces that label rather than competing with
// it, and the run's label returns the moment the attempt settles. The queue and
// hold segments describe different things, so they ride alongside.
func TestCompactingTakesTheRunLabel(t *testing.T) {
	// The phase is matched without its display casing: which words get
	// capitalized is the phase tests' business, and this row's own contract is
	// that one label replaces another.
	row := func(m *model) string { return strings.ToLower(ansi.Strip(m.statusRow(200))) }
	m := &model{state: harness.State{Active: true, RunID: "run-1", Phase: harness.PhaseWriting, Compaction: harness.CompactionState{Status: "active"}}}
	if got := row(m); !strings.Contains(got, "compacting") || strings.Contains(got, harness.PhaseWriting) {
		t.Fatalf("maintenance should own the label while a run waits on it: %q", got)
	}
	m.state.Compaction.Status = "idle"
	if got := row(m); !strings.Contains(got, harness.PhaseWriting) || strings.Contains(got, "compacting") {
		t.Fatalf("the run's own phase should return once maintenance ends: %q", got)
	}
	m.state.Pending, m.state.HoldReason = 2, "compaction_canceled"
	for _, want := range []string{harness.PhaseWriting, "2 queued", "input held"} {
		if got := row(m); !strings.Contains(got, want) {
			t.Fatalf("status lost %q: %q", want, got)
		}
	}
}

// The context figure lives in the footer for every idle session: a configured
// window, or automatic compaction being available, is state rather than
// activity and no longer opens the maintenance row. A known window rides on as
// the figure's denominator, without prose.
func TestContextReadoutKeepsEstimateVisible(t *testing.T) {
	_, _, m, _ := newFixtureModel(t)
	m.state.Compaction = harness.CompactionState{Status: "idle", Estimate: 1234}
	footer := ansi.Strip(m.footerRow(120))
	if !strings.Contains(footer, "\u22641.2k · synthetic") {
		t.Fatalf("footer lost the context estimate: %q", footer)
	}
	// A configured window scales the figure: "≤1.2k/1M", nothing else.
	m.state.Compaction.Window = 1_048_576
	if got := ansi.Strip(m.footerRow(120)); !strings.Contains(got, "\u22641.2k/1M · synthetic") || strings.Contains(got, "window") {
		t.Fatalf("footer should scale the estimate to the window: %q", got)
	}
	// Automatic compaction available: the footer keeps the same figure, because
	// idle maintenance no longer owns the status area.
	m.state.Compaction.AutoDisabled = false
	if strings.Contains(ansi.Strip(m.statusRow(200)), "Compacting") {
		t.Fatal("idle maintenance must not claim the label")
	}
	if got := ansi.Strip(m.footerRow(120)); !strings.Contains(got, "\u22641.2k/1M · synthetic") {
		t.Fatalf("automatic compaction lost the footer estimate: %q", got)
	}
	// Automatic compaction disabled: same footer, since hiding no longer turns
	// on sizing state at all.
	m.state.Compaction.AutoDisabled = true
	if strings.Contains(ansi.Strip(m.statusRow(200)), "Compacting") || !strings.Contains(ansi.Strip(m.footerRow(120)), "\u22641.2k/1M · synthetic") {
		t.Fatalf("auto-disabled compaction lost the estimate: %q", ansi.Strip(m.footerRow(120)))
	}
	// Running maintenance takes the figure away from nobody: the row says only
	// that it is working, and the footer keeps printing the size.
	m.state.Compaction = harness.CompactionState{Status: "active", Estimate: 1234, Window: 1_048_576}
	if !strings.Contains(ansi.Strip(m.statusRow(200)), "Compacting") {
		t.Fatal("setup: running maintenance should own the label")
	}
	if got := ansi.Strip(m.footerRow(120)); !strings.Contains(got, "\u22641.2k/1M · synthetic") {
		t.Fatalf("footer lost the figure while maintenance ran: %q", got)
	}
	// A finished attempt closes the row, and the footer never noticed.
	m.state.Compaction.Status, m.state.Compaction.Error = "failed", "summary failed: original history is unchanged"
	if strings.Contains(ansi.Strip(m.statusRow(200)), "Compacting") {
		t.Fatal("a finished attempt should release the label")
	}
	if got := ansi.Strip(m.footerRow(120)); !strings.Contains(got, "\u22641.2k/1M · synthetic") {
		t.Fatalf("footer should still report once maintenance ends: %q", got)
	}
	// Before the first estimate, neither surface invents a size: a known
	// window alone is a denominator for nothing.
	m.state.Compaction = harness.CompactionState{Status: "idle", Window: 1_048_576}
	if got := ansi.Strip(m.footerRow(120)); strings.Contains(got, "\u2248") || strings.Contains(got, "/1M") {
		t.Fatalf("unestimated session shows a size: %q", got)
	}
}

// Endpoint-reported accounting owns the one surface that prints a size, and the
// byte bound steps aside rather than two units competing for the same space. A
// failed attempt does not fall back to the estimate: the number that described
// the request that failed is still the truest one.
func TestReportedUsageOwnsTheContextReadout(t *testing.T) {
	_, _, m, _ := newFixtureModel(t)
	m.state.Compaction = harness.CompactionState{Status: "active", Estimate: 209_000, Window: 1_048_576, LastUsage: &harness.Usage{PromptTokens: 12_345, CompletionTokens: 600}}
	if got := ansi.Strip(m.footerRow(120)); !strings.Contains(got, "\u224812.3k/1M") || strings.Contains(got, "\u2264") {
		t.Fatalf("reported usage should own the footer figure: %q", got)
	}
	if got := ansi.Strip(m.statusRow(200)); !strings.Contains(got, "Compacting") {
		t.Fatalf("setup: the status row should say that maintenance runs: %q", got)
	}
	m.state.Compaction.Status, m.state.Compaction.Error, m.state.Compaction.LastUsage = "failed", "stream closed", nil
	if got := ansi.Strip(m.footerRow(120)); !strings.Contains(got, "\u2264209k/1M · synthetic") {
		t.Fatalf("failed attempt lost its context figure: %q", got)
	}
	if got := ansi.Strip(m.statusRow(200)); strings.Contains(got, "Compacting") {
		t.Fatalf("failed attempt should release the label: %q", got)
	}
}

// A maintenance failure outlives the status row that reported it. Idle
// maintenance records its own compaction_error row in history; a failure inside
// a work run belongs to that run's own record and must not appear twice. The
// span the record states rides along as a fact; one it never stated stays
// unknown rather than reading as instant.
func TestCompactionFailureEntersHistory(t *testing.T) {
	report := func(run string, seq int64, payload string) harness.Record {
		return harness.Record{Sequence: seq, RunID: run, Kind: "compaction_error", Data: json.RawMessage(payload)}
	}
	d := buildDocument([]harness.Record{
		{Sequence: 1, RunID: "run-1", Kind: "message", Data: json.RawMessage(`{"role":"user","content":"hi"}`)},
		report("", 2, `{"error":"summary request failed: no route","elapsed_ms":18500}`),
		report("run-3", 3, `{"error":"summary request failed inside a work run"}`),
		report("", 4, `{"error":"context canceled","elapsed_ms":null}`),
		report("", 5, `{"error":""}`),
		report("", 6, `not json at all`),
	})
	var rows []block
	for _, b := range d.blocks {
		if b.kind == blockCompactionReport {
			rows = append(rows, b)
		}
	}
	if len(rows) != 2 || rows[0].text != "summary request failed: no route" || rows[1].text != "context canceled" {
		t.Fatalf("want the two idle maintenance reports, got %#v", rows)
	}
	if rows[0].facts == nil || rows[0].facts.elapsed != 18500*time.Millisecond {
		t.Fatalf("stated span lost: %+v", rows[0].facts)
	}
	if rows[1].facts != nil {
		t.Fatalf("a null span must stay unknown, not zero: %+v", rows[1].facts)
	}
}

// The history row words what it holds, marks only what went wrong, and claims a
// duration only when the record stated one. A cancellation is the user stopping
// work, so it goes unmarked. The provider's error text is never part of the
// phrase — the row discloses it.
func TestCompactionReportPhrasing(t *testing.T) {
	slow := &runFacts{elapsed: 3 * time.Minute}
	mark, phrase := phraseCompactionReport(nil, "summary request failed: no route")
	if mark != markText("error") || phrase != "Compaction failed" {
		t.Fatalf("unspanned failure: mark=%q phrase=%q", mark, phrase)
	}
	if _, phrase := phraseCompactionReport(slow, "summary request failed: no route"); phrase != "Compaction failed after 3m" {
		t.Fatalf("spanned failure: %q", phrase)
	}
	for _, tc := range []struct {
		err    string
		phrase string
	}{{"context canceled", "Compaction canceled"}, {"compaction request canceled", "Compaction canceled after 3m"}} {
		facts := (*runFacts)(nil)
		if strings.Contains(tc.phrase, "after") {
			facts = slow
		}
		if mark, phrase := phraseCompactionReport(facts, tc.err); mark != "" || phrase != tc.phrase {
			t.Fatalf("cancellation %q: mark=%q phrase=%q", tc.err, mark, phrase)
		}
	}
}

// The fold names whoever answered, as far as the record knows it. A provider and
// the transport that reached it are recorded per attempt; a record predating
// either key names what it knew instead of printing an empty field.
func TestCompactionSummaryNamesItsProvider(t *testing.T) {
	const base = `{"id":"c","covered_through":1,"first_retained":1,"summary":"S","reason":"manual","model":"Aboleth"`
	attribution := func(payload string) string {
		t.Helper()
		for _, b := range buildDocument([]harness.Record{{Sequence: 2, Kind: "compaction", Data: json.RawMessage(payload)}}).blocks {
			if b.kind != blockCompaction {
				continue
			}
			for _, line := range strings.Split(b.text, "\n") {
				if strings.HasPrefix(line, "Reason: ") {
					return line
				}
			}
			t.Fatalf("fold lost its reason line: %q", b.text)
		}
		t.Fatalf("record %s produced no summary fold", payload)
		return ""
	}
	for _, tc := range []struct{ payload, want string }{
		{base + `,"provider":"acme-openai","api":"openai-chat-completions"}`, "Reason: manual · Provider: acme-openai · Model: Aboleth · API: openai-chat-completions"},
		{base + `,"api":"openai-chat-completions"}`, "Reason: manual · Model: Aboleth · API: openai-chat-completions"},
		{base + `,"provider":"acme-openai"}`, "Reason: manual · Provider: acme-openai · Model: Aboleth"},
		{base + `}`, "Reason: manual · Model: Aboleth"},
	} {
		if got := attribution(tc.payload); got != tc.want {
			t.Errorf("record %s\n got %q\nwant %q", tc.payload, got, tc.want)
		}
	}
}

// The attempt's span is the summary fold's own head line, so one dim, clickable
// row says what happened, how long it took and which compaction it was. The full
// identity stays inside the fold; a record that never stated a span keeps the
// identity-led head it has always had.
func TestCompactionSummaryHeadCarriesItsSpan(t *testing.T) {
	compacted := func(payload string) harness.Record {
		return harness.Record{Sequence: 2, Kind: "compaction", Data: json.RawMessage(payload)}
	}
	body := `"summary":"RETAINED","reason":"manual","model":"synthetic"`
	record := func(id string) string {
		return `{"id":"` + id + `","covered_through":1,"first_retained":1,` + body
	}
	fold := func(payload string) block {
		t.Helper()
		for _, b := range buildDocument([]harness.Record{compacted(payload)}).blocks {
			if b.kind == blockCompaction {
				return b
			}
		}
		t.Fatalf("record %s produced no summary fold", payload)
		return block{}
	}
	head := func(payload string) string { return strings.SplitN(fold(payload).text, "\n", 2)[0] }

	spanned := fold(record("86cabdecafb30ada0d689445") + `,"created":"2026-11-19T22:47:00Z","elapsed_ms":8400}`)
	first := strings.SplitN(spanned.text, "\n", 2)[0]
	if !strings.HasPrefix(first, "Compacted for 8s · done ") || !strings.HasSuffix(first, " · 86cabdec") {
		t.Fatalf("fold head should lead with the span and a short identity: %q", first)
	}
	if got := strings.SplitN(spanned.text, "\n", 3)[1]; got != "ID: 86cabdecafb30ada0d689445" {
		t.Fatalf("the full identity belongs inside the fold, got %q", got)
	}
	// An unusable or unstated span falls back to the identity-led head, which
	// already carries the full ID and so repeats nothing.
	for _, tail := range []string{`,"elapsed_ms":-5}`, `,"elapsed_ms":null}`, `}`} {
		if got := head(record("compact-7") + tail); got != "Compaction summary · compact-7" {
			t.Fatalf("tail %s head = %q", tail, got)
		}
		if strings.Contains(fold(record("compact-7")+tail).text, "ID: ") {
			t.Fatalf("tail %s repeated the identity inside the fold", tail)
		}
	}
	// A zero span is a real measurement, not an absence, and an unparseable end
	// time drops only the clock segment.
	for _, tail := range []string{`,"elapsed_ms":0}`, `,"elapsed_ms":2500,"created":"not a time"}`} {
		if got := head(record("c") + tail); !strings.HasPrefix(got, "Compacted for ") {
			t.Fatalf("tail %s head = %q", tail, got)
		}
	}
	if got := head(record("c") + `,"elapsed_ms":2500,"created":"not a time"}`); strings.Contains(got, "done") {
		t.Fatalf("unparseable end time should drop the clock segment: %q", got)
	}
}

// The maintenance rows render as recorded: a red-marked failure stating the span
// it burned, an unmarked cancellation that states none, and a successful
// attempt's span riding ahead of its own summary fold.
func TestCompactionReportRendersInHistory(t *testing.T) {
	store, engine, m, update := newFixtureModel(t)
	sid := engine.Session.ID
	appendFixture(t, store, sid, "old", "message", harness.Message{Role: "user", Content: "ORIGINAL REQUEST"})
	appendFixture(t, store, sid, "", "compaction_error", map[string]any{"error": "summary request failed: the provider closed the stream", "elapsed_ms": int64(18437)})
	appendFixture(t, store, sid, "", "compaction_error", map[string]string{"error": "compaction request canceled"})
	appendFixture(t, store, sid, "", "compaction", map[string]any{
		"id": "86cabdecafb30ada0d689445", "covered_through": 1, "first_retained": 2,
		"summary": "RETAINED SUMMARY DETAIL", "reason": "manual", "model": "synthetic",
		"created": "2026-11-19T22:47:00Z", "elapsed_ms": int64(8400),
	})
	update(tick{})
	update(tea.WindowSizeMsg{Width: 44, Height: 60})
	m.view.GotoTop()
	lines := strings.Split(ansi.Strip(m.stable), "\n")
	want := []string{
		"  × Compaction failed after 18s",
		"  Compaction canceled",
		"◇ Compacted for 8s · done ",
	}
	for _, w := range want {
		found := false
		for _, line := range lines {
			if strings.HasPrefix(line, w) {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("history lacks %q:\n%s", w, strings.Join(lines, "\n"))
		}
	}
	// Folded, the report says only what happened: the provider's text is long by
	// nature and stays out of the way until asked for.
	if got := ansi.Strip(m.stable); strings.Contains(got, "provider closed the stream") {
		t.Fatalf("a folded report revealed its error:\n%s", got)
	}
	// Clicking the phrase discloses the recorded error beneath it, indented to the
	// phrase's own gutter.
	phraseRow := -1
	for i, row := range m.rows {
		if strings.HasPrefix(ansi.Strip(row.text), "  × Compaction failed after 18s") {
			phraseRow = i
			break
		}
	}
	if phraseRow < 0 {
		t.Fatal("the failure phrase rendered no clickable row")
	}
	update(tea.MouseClickMsg{Button: tea.MouseLeft, X: 2, Y: phraseRow - m.view.YOffset()})
	if got := ansi.Strip(m.stable); !strings.Contains(got, "summary request failed: the provider") {
		t.Fatalf("clicking the failure phrase did not disclose the recorded error:\n%s", got)
	}
	// Clicking it again folds the detail away.
	update(tea.MouseClickMsg{Button: tea.MouseLeft, X: 2, Y: phraseRow - m.view.YOffset()})
	if got := ansi.Strip(m.stable); strings.Contains(got, "summary request failed: the provider") {
		t.Fatalf("second click left the error disclosed:\n%s", got)
	}
	update(tea.MouseClickMsg{Button: tea.MouseLeft, X: 2, Y: phraseRow - m.view.YOffset()})
	lines = strings.Split(ansi.Strip(m.stable), "\n")
	// The fold head is one row only while the rendered local clock is narrow enough
	// to fit this width: an hour of two digits pushes the short identity onto its
	// own row, which the head still carries. Read the rows it spans, not the zone
	// the test happens to run in.
	headRow := indexOfPrefix(lines, "◇ Compacted for 8s · done ")
	head := strings.TrimRight(lines[headRow], " ")
	if headRow+1 < len(lines) && strings.HasSuffix(head, "·") {
		head += " " + strings.TrimSpace(lines[headRow+1])
	}
	if !strings.HasSuffix(head, " · 86cabdec") {
		t.Fatalf("fold head should carry the short identity: %q", lines[headRow])
	}
	// The head line is the disclosure: expanding it reveals the full ID.
	m.view.GotoTop()
	update(tea.MouseClickMsg{Button: tea.MouseLeft, X: 2, Y: m.nav[len(m.nav)-1].row - m.view.YOffset()})
	if got := ansi.Strip(m.stable); !strings.Contains(got, "ID: 86cabdecafb30ada0d689445") {
		t.Fatalf("clicking the span head did not reveal the summary's identity:\n%s", got)
	}
	// The mark keeps full color and sits outside the dim span: the gutter
	// comes first, then the red ×, and only then the dimmed phrase.
	raw := strings.Split(m.stable, "\n")
	marked := false
	for _, line := range raw {
		if strings.HasPrefix(line, "  "+sgrRed+"\u00d7"+sgrFgEnd+" "+sgrDim+"Compaction failed") {
			marked = true
		}
	}
	if !marked {
		t.Fatalf("failed report carries no red mark: %#v", raw[:min(6, len(raw))])
	}
}

// A maintenance report is reachable without a mouse. History selection stops on
// it, Enter and the arrow keys disclose and refold the recorded error, the hint
// row offers those keys, and Copy yields exactly the text the provider returned —
// none of the phrase or the mark around it.
func TestCompactionReportIsKeyboardReachable(t *testing.T) {
	const recorded = "summary generation failed: fragment 2, max_tokens=8192"
	store, engine, m, update := newFixtureModel(t)
	appendFixture(t, store, engine.Session.ID, "old", "message", harness.Message{Role: "user", Content: "ORIGINAL REQUEST"})
	appendFixture(t, store, engine.Session.ID, "", "compaction_error", map[string]any{"error": recorded, "elapsed_ms": int64(18437)})
	update(tick{})
	update(tea.WindowSizeMsg{Width: 72, Height: 60})
	m.view.GotoTop()
	if len(m.nav) != 2 || m.nav[1].msg.kind != blockCompactionReport {
		t.Fatalf("the report row is not a navigation target: %+v", m.nav)
	}
	revealed := func() bool {
		return strings.Contains(ansi.Strip(m.stable), "max_tokens=8192")
	}
	if revealed() {
		t.Fatalf("a folded report revealed its error:\n%s", ansi.Strip(m.stable))
	}
	m.setFocus(focusHistory)
	m.selKey = m.nav[1].key()
	m.contentDirty = true
	m.refresh()
	if hint := strings.Join(m.historyHints(), " "); !strings.Contains(hint, "Enter expand") {
		t.Fatalf("the report row offers no disclosure hint: %q", hint)
	}
	update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if !revealed() {
		t.Fatalf("Enter did not disclose the recorded error:\n%s", ansi.Strip(m.stable))
	}
	update(tea.KeyPressMsg{Code: tea.KeyLeft})
	if revealed() {
		t.Fatal("\u2190 did not fold the disclosure back")
	}
	update(tea.KeyPressMsg{Code: tea.KeyRight})
	if !revealed() {
		t.Fatal("\u2192 did not disclose the recorded error")
	}
	// The toggle anchors: expanding and folding cannot move the row under the
	// keyboard selection, the same guarantee the summary fold holds.
	if m.nav[1].key() != m.selKey {
		t.Fatalf("selection left the report row: %q != %q", m.selKey, m.nav[1].key())
	}
	hit := m.rows[m.nav[1].row].ref.copy
	if hit == nil {
		t.Fatal("the report row lost its Copy affordance")
	}
	payload, _, ok := copyPayload(hit)
	if !ok || payload != recorded {
		t.Fatalf("copy payload = %q, ok=%v, want the recorded error alone", payload, ok)
	}
}

// The label appears only for work in flight, and closes the instant it ends, at
// every width. Outcomes belong to history: blockCompactionReport rows already
// carry the mark a finished failure used to hold on the status row.
func TestCompactionLabelSpeaksOnlyWhileWorking(t *testing.T) {
	_, _, m, _ := newFixtureModel(t)
	for _, width := range []int{6, 24, 80, 200} {
		m.state.Compaction = harness.CompactionState{Window: 1_048_576, Estimate: 900_000}
		for _, status := range []string{"pending", "active"} {
			m.state.Compaction.Status = status
			if got := ansi.Strip(m.statusRow(200)); !strings.Contains(got, "Compacting") {
				t.Fatalf("width %d: %s maintenance lost the label: %q", width, status, got)
			}
			if line := strings.Split(ansi.Strip(m.statusRow(width)), "\n")[0]; ansi.StringWidth(line) > width {
				t.Fatalf("width %d: label overflowed: %q", width, line)
			}
		}
		for _, status := range []string{"", "idle", "succeeded", "failed", "canceled"} {
			m.state.Compaction.Status, m.state.Compaction.Error = status, "summary request failed"
			if got := ansi.Strip(m.statusRow(200)); strings.Contains(got, "Compacting") {
				t.Fatalf("width %d: %s maintenance kept the label: %q", width, status, got)
			}
		}
	}
}

func TestCompactionSummaryKeepsOriginalsAndCopies(t *testing.T) {
	store, engine, m, update := newFixtureModel(t)
	sid := engine.Session.ID
	appendFixture(t, store, sid, "old", "message", harness.Message{Role: "user", Content: "ORIGINAL REQUEST"})
	appendFixture(t, store, sid, "old", "message", harness.Message{Role: "assistant", Content: "ORIGINAL ANSWER"})
	appendFixture(t, store, sid, "", "compaction", map[string]any{
		"id": "compact-1", "covered_through": 2, "first_retained": 3,
		"summary": "Retained facts\n\tIndented detail", "reason": "manual", "model": "synthetic",
	})
	update(tick{})
	update(tea.WindowSizeMsg{Width: 80, Height: 60})
	m.view.GotoTop()
	m.draft.SetValue("UNSENT DRAFT")
	text := ansi.Strip(m.stable)
	readable := strings.Join(strings.Fields(text), " ")
	for _, want := range []string{"ORIGINAL REQUEST", "ORIGINAL ANSWER", "Compaction summary", "compact-1"} {
		if !strings.Contains(readable, want) {
			t.Fatalf("folded render missing %q:\n%s", want, text)
		}
	}
	for _, hidden := range []string{"summarized originals through record 2", "Retained facts"} {
		if strings.Contains(readable, hidden) {
			t.Fatalf("folded render leaked detail that belongs in the expansion: %q", hidden)
		}
	}
	// Expansion reveals the recorded range, reason, model and summary text.
	if len(m.nav) != 3 || m.nav[2].kind != navMessage {
		t.Fatalf("folded summary missing from navigation: %+v", m.nav)
	}
	m.toggleCompaction(m.nav[2].msg, m.nav[2].row)
	update(tick{})
	text = ansi.Strip(m.stable)
	readable = strings.Join(strings.Fields(text), " ")
	for _, want := range []string{"summarized originals through record 2", "first retained original record 3", "Original history remains readable", "Retained facts", "manual", "synthetic"} {
		if !strings.Contains(readable, want) {
			t.Fatalf("expanded render missing %q:\n%s", want, text)
		}
	}
	if len(m.nav) != 3 || m.nav[2].kind != navMessage {
		t.Fatal("summary or originals missing from copyable navigation")
	}
	summary := m.nav[2]
	payload, _, ok := copyPayload(&copyHit{msg: summary.msg})
	if !ok || !strings.HasSuffix(payload, "Retained facts\n\tIndented detail") || !strings.Contains(payload, "summarized originals through record 2") {
		t.Fatalf("summary copy lost source detail or range: %q", payload)
	}
	copyShown := func() bool {
		return strings.Contains(ansi.Strip(strings.Split(m.View().Content, "\n")[summary.row]), " copy")
	}
	if copyShown() {
		t.Fatal("summary Copy is visible without hover or selection")
	}
	stable := m.stable
	update(tea.MouseMotionMsg{X: 1, Y: summary.rowEnd})
	if !copyShown() || m.stable != stable || m.focus != focusComposer || m.draft.Value() != "UNSENT DRAFT" {
		t.Fatal("summary hover did not reveal Copy without changing layout or draft")
	}
	update(tea.MouseMotionMsg{X: 1, Y: m.view.Height() + 1})
	if copyShown() {
		t.Fatal("summary Copy remained visible after pointer left history")
	}
	m.focus, m.selKey = focusHistory, summary.key()
	if !copyShown() {
		t.Fatal("keyboard-selected summary did not reveal Copy")
	}
	if cmd := m.copySelected(); cmd == nil {
		t.Fatal("selected compaction notice did not offer a clipboard request")
	}
	if strings.Contains(m.footerRow(120), "F6 compact") {
		t.Fatal("footer retained the removed manual compaction hint")
	}
	update(tea.WindowSizeMsg{Width: 23, Height: 60})
	if cmd := m.copySelected(); cmd == nil {
		t.Fatal("narrow selected summary lost keyboard copying")
	}
}

// indexOfPrefix finds the first line with the given prefix.
func indexOfPrefix(lines []string, prefix string) int {
	for i, line := range lines {
		if strings.HasPrefix(line, prefix) {
			return i
		}
	}
	return -1
}
