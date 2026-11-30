package tui

import (
	"encoding/json"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/kybernata/ky/internal/harness"
)

// reasoningFixture builds the records a reasoning-bearing turn produces: an
// assistant message whose reasoning may be present with or without prose and
// with or without announced tool calls.
func reasoningFixture(t *testing.T, reasoning, content string, calls []harness.ToolCall) []harness.Record {
	t.Helper()
	m := harness.Message{Role: "assistant", Content: content, ReasoningContent: reasoning, ToolCalls: calls}
	b, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return []harness.Record{{Sequence: 11, RunID: "run-r", Kind: "message", Data: b}}
}

const sampleReasoning = "Check the width budget first.\nThen a second line long enough that a preview must fold it away rather than wrap it across the history view."

// toolOutcome completes a fixture call inside the document at seq so a group
// can be shown as settled.
func toolOutcome(t *testing.T, run string, call harness.ToolCall, seq int64, outcome string) harness.Record {
	t.Helper()
	return harness.Record{Sequence: seq, RunID: run, Kind: "tool_outcome", Data: mustJSONRecord(t, harness.ToolOutcome{CallID: call.ID, Outcome: outcome})}
}

// TestReasoningFoldsToOneRow pins the standalone presentation (a span that
// led to no tool batch): one dim folded row with its own marker, and the
// recorded text never reaching the answer's styling.
func TestReasoningFoldsToOneRow(t *testing.T) {
	if reasoningFull {
		t.Skip("preview assertions do not apply with the full-span policy")
	}
	d := buildDocument(reasoningFixture(t, sampleReasoning, "The answer.", nil))
	kinds := []blockKind{}
	for _, b := range d.blocks {
		kinds = append(kinds, b.kind)
	}
	if len(kinds) != 2 || kinds[0] != blockReasoning || kinds[1] != blockAssistant {
		t.Fatalf("blocks=%v, want reasoning then answer", kinds)
	}
	if d.blocks[0].text != sampleReasoning {
		t.Fatalf("fold mutated the stored text: %q", d.blocks[0].text)
	}

	m := model{width: 72, doc: d, showThinking: true}
	m.rebuildContent()
	if len(m.rows) == 0 {
		t.Fatal("no rows rendered")
	}
	head := ansi.Strip(m.rows[0].text)
	if !strings.HasPrefix(head, "◌ thinking Check the width budget first.") {
		t.Fatalf("reasoning row = %q", head)
	}
	if !strings.HasSuffix(head, "…") {
		t.Fatalf("folded remainder unmarked: %q", head)
	}
	if strings.Contains(head, "across the history view") {
		t.Fatalf("preview carried the whole span instead of folding it: %q", head)
	}
	if !strings.Contains(m.rows[0].text, sgrDim) {
		t.Fatalf("reasoning row is not styled as secondary: %q", m.rows[0].text)
	}
	// rebuildContent separates blocks with a blank row, and the answer keeps its
	// own marker and full styling.
	if len(m.rows) != 3 {
		t.Fatalf("rows=%d, want reasoning, blank, answer: %q", len(m.rows), strings.Join(stripRows(m.rows), "⏎"))
	}
	answer := m.rows[2]
	if !strings.Contains(ansi.Strip(answer.text), "The answer.") || !strings.Contains(ansi.Strip(answer.text), assistantMarker) {
		t.Fatalf("answer row disturbed: %q", ansi.Strip(answer.text))
	}
	if strings.Contains(answer.text, "◌") || strings.Contains(answer.text, sgrDim) {
		t.Fatalf("answer inherited reasoning styling: %q", ansi.Strip(answer.text))
	}
}

// TestReasoningRowNeverExceedsWidth guards the fold at awkward widths, where
// the marker and label alone nearly fill the row.
func TestReasoningRowNeverExceedsWidth(t *testing.T) {
	for _, width := range []int{4, 12, 24, 40, 200} {
		m := model{width: width, doc: buildDocument(reasoningFixture(t, sampleReasoning, "", nil)), showThinking: true}
		m.rebuildContent()
		if len(m.rows) != 1 {
			t.Fatalf("width %d rendered %d rows, want one folded row", width, len(m.rows))
		}
		if got := ansi.StringWidth(ansi.Strip(m.rows[0].text)); got > width {
			t.Fatalf("width %d produced a %d-column row: %q", width, got, m.rows[0].text)
		}
	}
}

// TestReasoningOnlyTurnFoldsIntoTheGroup covers the common shape in practice:
// a tool-calling message with reasoning and no prose. The span is no longer a
// row of its own: it collapses into the group summary alongside the calls it
// led, and no empty answer block may be invented.
func TestReasoningOnlyTurnFoldsIntoTheGroup(t *testing.T) {
	call := fixtureCall("c-r", "bash", `{"command":"ls"}`)
	records := reasoningFixture(t, sampleReasoning, "", []harness.ToolCall{call})
	records = append(records, harness.Record{Sequence: 12, RunID: "run-r", Kind: "tool_start", Data: mustJSONRecord(t, call)})
	records = append(records, toolOutcome(t, "run-r", call, 13, "success"))
	d := buildDocument(records)
	for _, b := range d.blocks {
		if b.kind == blockAssistant {
			t.Fatal("an empty-content message produced an answer block")
		}
		if b.kind == blockReasoning {
			t.Fatal("reasoning with a tool batch must not stay a standalone block")
		}
	}
	if len(d.groups) != 1 || len(d.groups[0].tools) != 1 {
		t.Fatalf("reasoning changed tool aggregation: groups=%d", len(d.groups))
	}
	g := d.groups[0]
	if len(g.thinks) != 1 {
		t.Fatalf("span not folded into the group: %+v", g)
	}
	kinds := []blockKind{}
	for _, b := range d.blocks {
		kinds = append(kinds, b.kind)
	}
	if len(kinds) != 1 || kinds[0] != blockGroup {
		t.Fatalf("blocks=%v, want the tool group alone", kinds)
	}
	if got := ansi.Strip(groupSummary(g, true)); got != "✓ 1 bash command, thinking" {
		t.Fatalf("collapsed summary = %q", got)
	}
}

// TestGroupThinkingRowsExpandIndependently pins the click model: an open group
// lists the truncated thinking row and the tool row; expanding one reveals
// only that item's text.
func TestGroupThinkingRowsExpandIndependently(t *testing.T) {
	if reasoningFull {
		t.Skip("fold assertions do not apply with the full-span policy")
	}
	call := fixtureCall("c-i", "read", `{"path":"x"}`)
	records := reasoningFixture(t, sampleReasoning, "", []harness.ToolCall{call})
	records = append(records, harness.Record{Sequence: 12, RunID: "run-r", Kind: "tool_start", Data: mustJSONRecord(t, call)})
	records = append(records, harness.Record{Sequence: 13, RunID: "run-r", Kind: "message", Data: mustJSONRecord(t, harness.Message{Role: "tool", ToolCallID: "c-i", Content: "file contents here"})})
	d := buildDocument(records)
	g := d.groups[0]
	span := g.thinks[0]

	m := model{width: 72, doc: d, showThinking: true, groupOpen: map[string]bool{g.key: true}, resultOpen: map[string]bool{}}
	m.rebuildContent()
	texts := stripRows(m.rows)
	// Row order: the collapsed summary header first (the group is open but its
	// header stays), then thinking before the call it led — each truncated to
	// a single row.
	if len(texts) != 3 {
		t.Fatalf("rows=%d, want summary, folded thinking, read: %q", len(texts), strings.Join(texts, "⏎"))
	}
	if !strings.HasPrefix(texts[1], "  ◌ thinking · Check the width budget first.") || !strings.HasSuffix(texts[1], "…") {
		t.Fatalf("group thinking row = %q", texts[1])
	}
	if strings.Contains(texts[1], "across the history view") || strings.Contains(texts[1], "file contents") {
		t.Fatalf("thinking row leaked a full body: %q", texts[1])
	}
	if !strings.Contains(texts[2], "read") || !strings.Contains(texts[2], "x") {
		t.Fatalf("tool row disturbed: %q", texts[2])
	}
	// The thinking row is a navigation target like a tool row.
	if len(m.nav) < 2 || m.nav[1].kind != navThinking || m.nav[1].think != span {
		t.Fatalf("thinking row missing from nav: %+v", m.nav)
	}
	// The row is clickable into its own disclosure and nothing else's.
	if m.rows[1].ref.zone != zoneThinkingRow || m.rows[1].ref.think != span {
		t.Fatalf("thinking row is not an independent disclosure target: %+v", m.rows[1].ref)
	}

	// Expand only the thinking: the full recorded text appears; the tool
	// result stays folded.
	m.resultOpen[span.key] = true
	m.rebuildContent()
	texts = stripRows(m.rows)
	if !strings.Contains(strings.Join(texts, "⏎"), "across the history view") {
		t.Fatalf("expanded thinking text missing:\n%s", strings.Join(texts, "\n"))
	}
	if strings.Contains(strings.Join(texts, "⏎"), "file contents") {
		t.Fatalf("tool result expanded with the thinking:\n%s", strings.Join(texts, "\n"))
	}
	// Collapse it again and expand only the tool: symmetry of the click model.
	delete(m.resultOpen, span.key)
	m.resultOpen[g.tools[0].key()] = true
	m.rebuildContent()
	texts = stripRows(m.rows)
	if strings.Contains(strings.Join(texts, "⏎"), "across the history view") {
		t.Fatalf("thinking stayed open after collapse:\n%s", strings.Join(texts, "\n"))
	}
	if !strings.Contains(strings.Join(texts, "⏎"), "file contents here") {
		t.Fatalf("tool result missing after its own expand:\n%s", strings.Join(texts, "\n"))
	}
}

// TestStandaloneThinkingExpandsOnItsOwn keeps the fold honest for spans that
// no group took: the row costs one line until it is expanded.
func TestStandaloneThinkingExpandsOnItsOwn(t *testing.T) {
	if reasoningFull {
		t.Skip("fold assertions do not apply with the full-span policy")
	}
	d := buildDocument(reasoningFixture(t, sampleReasoning, "The answer.", nil))
	span := d.blocks[0].think
	m := model{width: 72, doc: d, showThinking: true, groupOpen: map[string]bool{}, resultOpen: map[string]bool{}}
	m.rebuildContent()
	if strings.Contains(strings.Join(stripRows(m.rows), "⏎"), "across the history view") {
		t.Fatal("folded standalone reasoning already shows the full text")
	}
	m.resultOpen[span.key] = true
	m.rebuildContent()
	texts := stripRows(m.rows)
	if !strings.Contains(strings.Join(texts, "⏎"), "across the history view") {
		t.Fatalf("expanded standalone reasoning missing:\n%s", strings.Join(texts, "\n"))
	}
	if !strings.Contains(strings.Join(texts, "⏎"), "The answer.") {
		t.Fatalf("expanding thinking disturbed the answer:\n%s", strings.Join(texts, "\n"))
	}
}

// TestThinkingSpansKeepBatchesApart orders members when several thinking+call
// turns share one group: every span sits directly before the batch it led.
func TestThinkingSpansKeepBatchesApart(t *testing.T) {
	callA := fixtureCall("a", "read", `{"path":"a"}`)
	callB := fixtureCall("b", "bash", `{"command":"ls"}`)
	records := reasoningFixture(t, "first thought", "", []harness.ToolCall{callA})
	records = append(records,
		harness.Record{Sequence: 12, RunID: "run-r", Kind: "tool_start", Data: mustJSONRecord(t, callA)},
		harness.Record{Sequence: 13, RunID: "run-r", Kind: "message", Data: mustJSONRecord(t, harness.Message{Role: "tool", ToolCallID: "a", Content: "a-out"})},
	)
	msgB := harness.Message{Role: "assistant", ReasoningContent: "second thought", ToolCalls: []harness.ToolCall{callB}}
	records = append(records, harness.Record{Sequence: 14, RunID: "run-r", Kind: "message", Data: mustJSONRecord(t, msgB)})
	records = append(records, harness.Record{Sequence: 15, RunID: "run-r", Kind: "tool_start", Data: mustJSONRecord(t, callB)})
	d := buildDocument(records)
	if len(d.groups) != 1 {
		t.Fatalf("tool-only batches split: %d groups", len(d.groups))
	}
	g := d.groups[0]
	members := g.members()
	if len(members) != 4 {
		t.Fatalf("members=%d, want think,read,think,bash", len(members))
	}
	if members[0].span == nil || members[0].span.text != "first thought" ||
		members[1].tool == nil || members[1].tool.name != "read" ||
		members[2].span == nil || members[2].span.text != "second thought" ||
		members[3].tool == nil || members[3].tool.name != "bash" {
		t.Fatalf("member order wrong: %+v", members)
	}
	if got := ansi.Strip(groupSummary(g, true)); got != "? 1 read, 1 bash command unresolved · ◌ 2 thinking spans" {
		t.Fatalf("summary = %q", got)
	}
}

// TestBlankReasoningProducesNothing keeps an absent or whitespace span from
// becoming a visible nothing.
func TestBlankReasoningProducesNothing(t *testing.T) {
	for _, reasoning := range []string{"", "   ", "\n\t ", "\x1b[0m"} {
		d := buildDocument(reasoningFixture(t, reasoning, "The answer.", nil))
		for _, b := range d.blocks {
			if b.kind == blockReasoning {
				t.Fatalf("blank reasoning %q produced a block", reasoning)
			}
		}
		for _, g := range d.groups {
			if len(g.thinks) != 0 {
				t.Fatalf("blank reasoning %q folded into a group", reasoning)
			}
		}
	}
}

// TestThinkingRowClickTogglesOnlyItself drives the real click path on a model
// with a store: clicking the thinking row reveals its text and leaves every
// tool result folded; clicking the tool row does the reverse.
func TestThinkingRowClickTogglesOnlyItself(t *testing.T) {
	store, _, m, update := newFixtureModel(t)
	sid := m.engine.Session.ID
	call := fixtureCall("t1", "bash", `{"command":"ls"}`)
	appendFixture(t, store, sid, "run-c", "message", harness.Message{Role: "assistant", ReasoningContent: sampleReasoning, ToolCalls: []harness.ToolCall{call}})
	appendFixture(t, store, sid, "run-c", "tool_start", call)
	appendFixture(t, store, sid, "run-c", "message", harness.Message{Role: "tool", ToolCallID: "t1", Content: "listing output"})
	appendFixture(t, store, sid, "run-c", "tool_outcome", harness.ToolOutcome{CallID: "t1", Outcome: "success"})
	update(tick{})
	// Opt in to thinking output through the real key path: history focus, then t.
	update(tea.KeyPressMsg{Code: tea.KeyTab})
	update(tea.KeyPressMsg{Text: "t", Code: 't'})
	g := m.doc.groups[0]
	span := g.thinks[0]
	clickRow := func(want func(rowRef) bool) {
		t.Helper()
		for i := range m.rows {
			if want(m.rows[i].ref) {
				y := i - m.view.YOffset()
				if y >= 0 && y < m.view.Height() {
					update(tea.MouseClickMsg{Button: tea.MouseLeft, X: 2, Y: y})
					return
				}
			}
		}
		t.Fatal("click target row not found")
	}
	body := func() string { return strings.Join(stripRows(m.rows), "\n") }

	// Open the group: the folded thinking row appears; no full body leaks.
	clickRow(func(r rowRef) bool { return r.zone == zoneGroupHeader && r.group == g })
	if !strings.Contains(body(), "thinking · Check the width budget first") {
		t.Fatalf("open group missing the folded thinking row:\n%s", body())
	}
	if strings.Contains(body(), "across the history view") || strings.Contains(body(), "listing output") {
		t.Fatalf("open group leaked a full body:\n%s", body())
	}
	// Click the thinking row: only its text appears.
	clickRow(func(r rowRef) bool { return r.zone == zoneThinkingRow && r.think == span })
	if !strings.Contains(body(), "across the history view") {
		t.Fatalf("thinking click did not expand its text:\n%s", body())
	}
	if strings.Contains(body(), "listing output") {
		t.Fatalf("thinking click expanded the tool result:\n%s", body())
	}
	// Collapse it, then click the tool row: only the result appears.
	clickRow(func(r rowRef) bool { return r.zone == zoneThinkingRow && r.think == span })
	if strings.Contains(body(), "across the history view") {
		t.Fatalf("thinking click did not collapse:\n%s", body())
	}
	clickRow(func(r rowRef) bool { return r.zone == zoneToolRow && r.tool != nil && r.tool.id == "t1" })
	if strings.Contains(body(), "across the history view") {
		t.Fatalf("tool click reopened the thinking:\n%s", body())
	}
	if !strings.Contains(body(), "listing output") {
		t.Fatalf("tool click did not expand its result:\n%s", body())
	}
}

func mustJSONRecord(t *testing.T, v any) json.RawMessage {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// TestThinkingIsHiddenByDefault pins the opt-in rule: with showThinking false
// (the zero value), history renders no thinking anywhere — no standalone row,
// no group row, and no "thinking" in a collapsed summary — while the document
// still stores every span unchanged.
func TestThinkingIsHiddenByDefault(t *testing.T) {
	call := fixtureCall("c-h", "bash", `{"command":"ls"}`)
	records := reasoningFixture(t, sampleReasoning, "", []harness.ToolCall{call})
	records = append(records, harness.Record{Sequence: 12, RunID: "run-r", Kind: "tool_start", Data: mustJSONRecord(t, call)})
	records = append(records, toolOutcome(t, "run-r", call, 13, "success"))
	d := buildDocument(records)
	g := d.groups[0]

	m := model{width: 72, doc: d, groupOpen: map[string]bool{g.key: true}, resultOpen: map[string]bool{g.thinks[0].key: true}}
	m.rebuildContent()
	body := strings.Join(stripRows(m.rows), "⏎")
	if strings.Contains(body, "◌") || strings.Contains(body, "thinking") || strings.Contains(body, "Check the width budget") {
		t.Fatalf("hidden thinking still rendered:\n%s", body)
	}
	for _, n := range m.nav {
		if n.kind == navThinking {
			t.Fatalf("hidden thinking stayed a navigation target: %+v", n)
		}
	}
	// A prose turn's standalone span is equally absent, and hiding it leaves
	// no stray blank: reasoning then answer renders as answer alone.
	d2 := buildDocument(reasoningFixture(t, sampleReasoning, "The answer.", nil))
	m2 := model{width: 72, doc: d2}
	m2.rebuildContent()
	if len(m2.rows) != 1 || !strings.Contains(stripRows(m2.rows)[0], "The answer.") {
		t.Fatalf("hidden standalone left rows: %q", strings.Join(stripRows(m2.rows), "⏎"))
	}
}

// TestThinkingToggleKeyRevealsAndHides drives the real key path: t in history
// focus turns thinking output on, shows the group row and summary word, and
// turns everything off again on the next press.
func TestThinkingToggleKeyRevealsAndHides(t *testing.T) {
	store, _, m, update := newFixtureModel(t)
	sid := m.engine.Session.ID
	call := fixtureCall("c-t", "bash", `{"command":"ls"}`)
	appendFixture(t, store, sid, "run-t", "message", harness.Message{Role: "assistant", ReasoningContent: sampleReasoning, ToolCalls: []harness.ToolCall{call}})
	appendFixture(t, store, sid, "run-t", "tool_start", call)
	appendFixture(t, store, sid, "run-t", "message", harness.Message{Role: "tool", ToolCallID: "c-t", Content: "listing"})
	appendFixture(t, store, sid, "run-t", "tool_outcome", harness.ToolOutcome{CallID: "c-t", Outcome: "success"})
	update(tick{})
	update(tea.KeyPressMsg{Code: tea.KeyTab})
	update(tea.KeyPressMsg{Code: tea.KeyRight}) // open the group
	body := func() string { return strings.Join(stripRows(m.rows), "\n") }
	if strings.Contains(body(), "thinking") {
		t.Fatalf("thinking shown before opt-in:\n%s", body())
	}
	update(tea.KeyPressMsg{Text: "t", Code: 't'})
	if !m.showThinking {
		t.Fatal("t did not enable thinking output")
	}
	if !strings.Contains(body(), "thinking · Check the width budget first") {
		t.Fatalf("thinking row missing after opt-in:\n%s", body())
	}
	if !strings.Contains(strings.Join(stripRows(m.rows), "\n"), "1 bash command, thinking") {
		t.Fatalf("summary lacks thinking after opt-in:\n%s", body())
	}
	update(tea.KeyPressMsg{Text: "t", Code: 't'})
	if m.showThinking {
		t.Fatal("second t did not disable thinking output")
	}
	if strings.Contains(body(), "◌") {
		t.Fatalf("thinking survived opt-out:\n%s", body())
	}
}

// TestThinkingHintOfferedOnlyWhenStored pins the affordance: the history hint
// row offers the toggle only when history actually holds reasoning.
func TestThinkingHintOfferedOnlyWhenStored(t *testing.T) {
	store, _, m, update := newFixtureModel(t)
	sid := m.engine.Session.ID
	update(tea.KeyPressMsg{Code: tea.KeyTab})
	if strings.Contains(strings.Join(m.historyHints(), "⏎"), "thinking") {
		t.Fatal("toggle offered with no reasoning stored")
	}
	appendFixture(t, store, sid, "run-h", "message", harness.Message{Role: "assistant", ReasoningContent: "a thought", Content: "answer"})
	update(tick{})
	hints := strings.Join(m.historyHints(), "⏎")
	if !strings.Contains(hints, "t show thinking") {
		t.Fatalf("toggle not offered once reasoning exists: %q", hints)
	}
	m.showThinking = true
	if hints := strings.Join(m.historyHints(), "⏎"); !strings.Contains(hints, "t hide thinking") {
		t.Fatalf("toggle not reworded while on: %q", hints)
	}
}

// TestCollapseThinkingRowDoesNotPanic covers the selection path that once
// dereferenced the nil tool of a thinking entry: left collapses an expanded
// thinking row, and the next left hands selection back to the group.
func TestCollapseThinkingRowDoesNotPanic(t *testing.T) {
	store, _, m, update := newFixtureModel(t)
	sid := m.engine.Session.ID
	call := fixtureCall("c-p", "bash", `{"command":"ls"}`)
	appendFixture(t, store, sid, "run-p", "message", harness.Message{Role: "assistant", ReasoningContent: "a thought worth collapsing", ToolCalls: []harness.ToolCall{call}})
	appendFixture(t, store, sid, "run-p", "tool_start", call)
	update(tick{})
	update(tea.KeyPressMsg{Code: tea.KeyTab})
	update(tea.KeyPressMsg{Text: "t", Code: 't'}) // opt in
	g := m.doc.groups[0]
	update(tea.KeyPressMsg{Code: tea.KeyRight}) // open the group
	update(tea.KeyPressMsg{Code: tea.KeyDown})  // select the thinking row
	if e := m.selected(); e == nil || e.kind != navThinking {
		t.Fatalf("thinking row not selected: %+v", e)
	}
	update(tea.KeyPressMsg{Code: tea.KeyRight}) // expand it
	if !m.resultOpen[g.thinks[0].key] {
		t.Fatal("right did not expand the thinking row")
	}
	update(tea.KeyPressMsg{Code: tea.KeyLeft}) // collapse it — panicked before
	if m.resultOpen[g.thinks[0].key] {
		t.Fatal("left did not collapse the thinking row")
	}
	update(tea.KeyPressMsg{Code: tea.KeyLeft}) // already folded: select the group
	if m.selKey != g.key {
		t.Fatalf("left on a folded thinking row did not select the group: selKey=%q", m.selKey)
	}
}
