package tui

// This file is the whole of ky's reasoning display, and the display is
// opt-in: model.showThinking starts false and nothing here renders until the
// user presses t in history focus. Reasoning is always stored unchanged;
// switching the display off hides standalone spans, group thinking rows and
// the word in group summaries alike.
//
// The feature is deliberately self-contained so it can be withdrawn without
// archaeology: delete this file and its test file, then remove the lines
// tagged "reasoning display" (`grep -rn 'reasoning display' --include='*.go'
// internal/` lists the seams). The tagged lines are not all deletable as-is —
// some close blocks — so treat the grep as a checklist, not a script:
// restore the plain tool loop in groupBlock, the one-argument groupSummary,
// the untagged blockKind/field/nav declarations, and drop the showThinking
// plumbing in tui.go. Reasoning keeps being stored exactly as it was before,
// so withdrawal loses no history.
//
// What it shows is already stored. Reasoning arrives as stream deltas, is
// accumulated onto the assistant Message, and is persisted in history with it,
// so this is a display decision only — no schema change, no provider change, no
// change to what ky sends back as model input.
//
// A span that led to a tool batch is a member of that batch's group: it folds
// into the group summary ("✓ 1 bash command, thinking"), shows as its own
// truncated row when the group is open, and reveals its full text only when
// that row is expanded. A span that led to prose or to nothing stays a
// standalone folded row in the block list.

import (
	"strconv"
	"strings"

	"github.com/charmbracelet/x/ansi"
)

// blockReasoning is declared here rather than added to document.go's blockKind
// list so removing the feature gives nothing back. The value sits outside the
// iota range and every consumer either matches kinds explicitly or falls
// through to the render switch's default arm, which ignores unknown kinds.
const blockReasoning blockKind = 1 << 5

// reasoningFull shows every recorded span as wrapped prose instead of one
// folded line. Spans here are routinely tens of kilobytes, so the default keeps
// reading a conversation possible: history stays scannable and a thinking block
// costs one row until it is expanded. Flip this to true to see all of it
// always, in which case rows stop being clickable because there is nothing
// left to reveal.
const reasoningFull = false

// reasoningMarker is the gutter for both presentations. It is distinct from the
// assistant marker and the compaction diamond so reasoning never reads as an
// answer.
const reasoningMarker = "◌ "

// reasoningWord names what a folded row is showing, because a bare gutter
// would leave the reader guessing. The spaced form labels standalone rows;
// group rows use the bare word so the " · argument" separator matches tool
// rows.
const reasoningWord = "thinking"

// newThinkingSpan builds one message's display span, or nil when the recorded
// reasoning is blank. The key carries a "thinking" namespace so disclosure
// state can share the one map tools use without colliding with a call id.
func (d *document) newThinkingSpan(run, text string, seq int64) *thinkingSpan {
	if strings.TrimSpace(plain(text)) == "" {
		return nil
	}
	return &thinkingSpan{key: run + "|thinking|" + strconv.FormatInt(seq, 10), text: text, seq: seq}
}

// attachThinking makes a span a member of the group its message led.
func (d *document) attachThinking(g *toolGroup, s *thinkingSpan) {
	s.group = g
	g.thinks = append(g.thinks, s)
}

// thinkingPhrase words a span count for the group summary. An empty group
// yields the empty string, one span needs no count, and several count
// themselves.
func thinkingPhrase(n int) string {
	switch n {
	case 0:
		return ""
	case 1:
		return reasoningWord
	}
	return strconv.Itoa(n) + " thinking spans"
}

// standaloneReasoning renders a span that no tool group took: one dim folded
// row, or the full text when expanded (or when reasoningFull is set).
func (r *renderer) standaloneReasoning(s *thinkingSpan, ui *viewState) {
	label := reasoningMarker + reasoningWord + " "
	// Narrow rows give up decoration before content, matching how prose drops its
	// marker below three columns: the word first, then the gutter entirely.
	switch {
	case r.width < 3:
		label = ""
	case r.width < ansi.StringWidth(label)+8:
		label = reasoningMarker
	}
	if reasoningFull {
		r.thinkingBody(s, rowRef{think: s})
		return
	}
	// Truncating the composed row rather than the body is what keeps the promise
	// that folded reasoning costs exactly one row: r.line soft-wraps anything
	// wider than the viewport, and a preview that wrapped would be the flooding
	// this fold exists to prevent.
	start := r.line(ansi.Truncate(label+oneLine(s.text), max(1, r.width), "…"), rowRef{think: s, zone: zoneThinkingRow})
	r.dimRows(start)
	r.reasoningNav(s, start)
	if ui.resultOpen[s.key] {
		r.thinkingBody(s, rowRef{think: s})
	}
}

// thinkingRow renders one span as a member of an open group, in the shape a
// tool row uses: two-space indent, the reasoning gutter, a truncated preview,
// and the full text below when expanded.
func (r *renderer) thinkingRow(s *thinkingSpan, ui *viewState) {
	if reasoningFull {
		r.thinkingBody(s, rowRef{group: s.group, think: s})
		return
	}
	prefix := "  " + reasoningMarker
	label := secondary.wrap(reasoningWord)
	if preview := oneLine(s.text); preview != "" {
		budget := max(4, r.width-ansi.StringWidth(prefix+reasoningWord+" · "))
		label = secondary.wrap(reasoningWord + " · " + ansi.Truncate(preview, budget, "…"))
	}
	start := r.line(prefix+label, rowRef{group: s.group, think: s, zone: zoneThinkingRow})
	r.reasoningNav(s, start)
	if ui.resultOpen[s.key] {
		r.thinkingBody(s, rowRef{group: s.group, think: s})
	}
}

// reasoningNav makes a folded span a navigation target, so keyboard expand,
// collapse and the anchor logic treat it like a tool row.
func (r *renderer) reasoningNav(s *thinkingSpan, start int) {
	r.nav = append(r.nav, navEntry{kind: navThinking, group: s.group, think: s, row: start, rowEnd: len(r.rows) - 1})
}

// thinkingBody renders a span's full recorded text the way an expanded tool
// result reads: indented, dimmed and hard-wrapped so the author's own line
// structure survives.
func (r *renderer) thinkingBody(s *thinkingSpan, ref rowRef) {
	body := plain(s.text)
	if strings.TrimSpace(body) == "" {
		return
	}
	start := len(r.rows)
	r.pre(body, r.resultIndent, ref)
	r.dimRows(start)
}
