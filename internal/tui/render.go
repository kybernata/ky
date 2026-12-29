package tui

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/charmbracelet/x/ansi"
)

// copyHint is the dimmed Copy affordance label; copyW reserves its columns.
const copyHintText = " copy"

func copyHint() string { return " " + secondary.wrap("copy") }

func copyHintW() int { return ansi.StringWidth(copyHintText) }

// SGR sequences are scoped per emitted row and never reset the whole line, so
// the selection highlight can wrap any row without breaking inner styles.
const (
	sgrBold    = "\x1b[1m"
	sgrDim     = "\x1b[2m"
	sgrReverse = "\x1b[7m"
	sgrRevEnd  = "\x1b[27m"
	sgrOff     = "\x1b[22m"
	sgrGreen   = "\x1b[32m"
	sgrRed     = "\x1b[31m"
	sgrCyan    = "\x1b[36m"
	sgrFgEnd   = "\x1b[39m"
)

func boldText(s string) string { return sgrBold + s + sgrOff }
func dimText(s string) string  { return sgrDim + s + sgrOff }
func cyanText(s string) string { return sgrCyan + s + sgrFgEnd }

// dimStyle wraps secondary spans and re-asserts the style after inner SGR
// resets or foreground changes, so nested markdown styles cannot leak the
// default appearance back into the span or past its end. res pairs an inner
// sequence with the suffix re-asserted after it; cyan is reset to the
// default foreground first so code spans stay inside the secondary color.
type dimStyle struct {
	on  string
	off string
	res [][2]string
}

func (d dimStyle) wrap(s string) string {
	if s == "" {
		return s
	}
	for _, p := range d.res {
		s = strings.ReplaceAll(s, p[0], p[0]+p[1])
	}
	return d.on + s + d.off
}

// newDimStyle builds a secondary style whose inner-reset re-assertions all
// restore on. The cyan rule runs last so the foreground reset it emits is
// not itself re-expanded.
func newDimStyle(on, off string) dimStyle {
	return dimStyle{
		on:  on,
		off: off,
		res: [][2]string{
			{sgrFgEnd, on},
			{sgrOff, on},
			{sgrCyan, sgrFgEnd + on},
		},
	}
}

var (
	// secondary dims user messages, tool labels, expanded results and the
	// footer. It starts as ANSI faint and upgrades to a truecolor blend of
	// the terminal's reported default colors when they are known.
	secondary = newDimStyle(sgrDim, sgrOff)
	// divider is slightly stronger than secondary text.
	divider = newDimStyle(sgrDim, sgrOff)
)

func markText(outcome string) string {
	switch outcome {
	case "success":
		return sgrGreen + "✓" + sgrFgEnd
	case "error":
		return sgrRed + "×" + sgrFgEnd
	default:
		return "?"
	}
}

// oneLine collapses external text to a single terminal row.
func oneLine(s string) string {
	return strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' {
			return ' '
		}
		return r
	}, plain(s))
}

type zone uint8

const (
	zoneNone zone = iota
	zoneGroupHeader
	zoneToolRow
	zoneResultBody
	zoneThinkingRow // reasoning display
	zoneCompaction
)

type rowRef struct {
	group   *toolGroup
	tool    *toolCall
	think   *thinkingSpan // reasoning display
	compact *block
	zone    zone
	copy    *copyHit
}

// copyHit marks the screen columns of a Copy affordance on a row. Exactly one
// of msg or tool is set and names the payload source; the hit test uses the
// column range so the target stays correct when the row is shorter than the
// terminal width.
type copyHit struct {
	x0, x1 int
	msg    *block
	tool   *toolCall
}

type visualRow struct {
	text string
	ref  rowRef
}

type navKind uint8

const (
	navGroup navKind = iota
	navTool
	navMessage
	navThinking // reasoning display
)

// navEntry is one selectable history item: a group header, a visible tool
// row inside an open group, a thinking row inside an open group, or a
// completed message. Result bodies, partial answers and notices are not
// selectable. Message identity is the record sequence, so selection survives
// rebuilds, resizes and appended output.
type navEntry struct {
	kind   navKind
	group  *toolGroup
	tool   *toolCall
	msg    *block
	think  *thinkingSpan // reasoning display
	row    int
	rowEnd int
}

func (n navEntry) key() string {
	switch n.kind {
	case navGroup:
		return n.group.key
	case navTool:
		return n.tool.key()
	case navThinking: // reasoning display
		return n.think.key // reasoning display
	default:
		return messageKey(n.msg.seq)
	}
}

type renderer struct {
	width        int
	resultIndent string
	copyW        int
	rows         []visualRow
	nav          []navEntry
}

// contentW is the wrap width for copyable prose: the rightmost copyW columns
// are reserved for the Copy affordance on a block's first row.
func (r *renderer) contentW() int {
	return max(1, r.width-r.copyW)
}

func (r *renderer) blank() {
	r.rows = append(r.rows, visualRow{})
}

// line wraps one styled logical line at the full width.
func (r *renderer) line(text string, ref rowRef) int {
	start := len(r.rows)
	for _, ln := range strings.Split(ansi.Wrap(text, max(1, r.width), ""), "\n") {
		r.rows = append(r.rows, visualRow{text: ln, ref: ref})
	}
	return start
}

// pre hard-wraps preformatted text, preserving leading space.
func (r *renderer) pre(text, prefix string, ref rowRef) {
	w := max(1, r.width-ansi.StringWidth(prefix))
	for _, src := range strings.Split(text, "\n") {
		for _, ln := range strings.Split(ansi.Hardwrap(src, w, true), "\n") {
			r.rows = append(r.rows, visualRow{text: prefix + ln, ref: ref})
		}
	}
}

// gutterWrap wraps plain text inside the two-column message gutter: marker
// prefixes the first visual row and the continuation gutter prefixes every
// other row, including soft wraps. Widths are terminal cells, not bytes.
func gutterWrap(text string, width int, marker string) string {
	cont := "  "
	if width < 3 {
		marker, cont = "", ""
	}
	w := max(1, width-ansi.StringWidth(marker))
	var b strings.Builder
	for i, ln := range strings.Split(ansi.Wrap(text, w, ""), "\n") {
		if i > 0 {
			b.WriteByte('\n')
		}
		if i == 0 {
			b.WriteString(marker)
		} else {
			b.WriteString(cont)
		}
		b.WriteString(ln)
	}
	return b.String()
}

// prose renders markdown-lite text inside the message gutter: marker appears
// on the first visual row of the message only; every continuation row,
// including soft wraps and later paragraphs, uses the two-space gutter.
func (r *renderer) prose(text string, ref rowRef, marker string) {
	cont := "  "
	if r.width < 3 {
		marker, cont = "", ""
	}
	first := true
	for _, ml := range markdownLines(plain(text)) {
		outer := cont
		if first {
			outer = marker
			first = false
		}
		r.mdLine(ml, outer, cont, ref)
	}
}

func (r *renderer) mdLine(ml mdLine, first, cont string, ref rowRef) {
	var innerFirst, innerCont string
	switch ml.kind {
	case mdQuote:
		innerFirst, innerCont = dimText("│ "), dimText("│ ")
	case mdItem:
		innerFirst = ml.marker
		innerCont = strings.Repeat(" ", ansi.StringWidth(ml.marker))
	}
	outer := func(firstRow bool) string {
		if firstRow {
			return first
		}
		return cont
	}
	cw := r.contentW()
	switch ml.kind {
	case mdRule:
		w := max(1, cw-ansi.StringWidth(first))
		r.rows = append(r.rows, visualRow{text: first + dimText(strings.Repeat("─", w)), ref: ref})
	case mdCode:
		w := max(1, cw-ansi.StringWidth(first))
		for i, ln := range strings.Split(ansi.Hardwrap(ml.text, w, true), "\n") {
			r.rows = append(r.rows, visualRow{text: outer(i == 0) + cyanText(ln), ref: ref})
		}
	default:
		// Only paragraph separators collapse to a bare row; empty quote or
		// list rows still carry their structural prefix and any message marker.
		if ml.kind == mdText && ml.text == "" {
			r.rows = append(r.rows, visualRow{ref: ref})
			return
		}
		pf, pc := first+innerFirst, cont+innerCont
		w := max(1, cw-ansi.StringWidth(pf))
		for i, ln := range strings.Split(ansi.Wrap(ml.text, w, ""), "\n") {
			p := pc
			if i == 0 {
				p = pf
			}
			r.rows = append(r.rows, visualRow{text: p + ln, ref: ref})
		}
	}
}

// peerBlock shows a v2 peer message with a dim attribution label instead of
// the raw provider envelope stored in the paired message record.
func (r *renderer) peerBlock(b block) {
	label := "peer message"
	if b.caller != "" {
		label += " · " + ansi.Truncate(oneLine(b.caller), 32, "…")
	}
	r.rows = append(r.rows, visualRow{text: label})
	r.prose(b.text, rowRef{}, "❯ ")
}

// partialBlock renders a saved incomplete assistant answer with the same
// gutter as live and completed assistant text. A whitespace-only body keeps
// just the notice; it must not emit an empty marker row.
func (r *renderer) partialBlock(text string) {
	body := stripLeadingBlanks(plain(text))
	if strings.TrimSpace(body) != "" {
		for _, ln := range strings.Split(gutterWrap(body, r.width, assistantMarker), "\n") {
			r.rows = append(r.rows, visualRow{text: ln})
		}
	}
	r.rows = append(r.rows, visualRow{text: dimText("(incomplete response)")})
}

// noticeBlock renders non-tool run failures that have no group.
func (r *renderer) noticeBlock(text string) {
	r.line(plain(text), rowRef{})
}

// compactionKey namespaces a compaction block's disclosure state. Call keys
// always carry "|" and message keys start with "m", so neither form can
// collide with this one inside the shared result map.
func compactionKey(seq int64) string {
	return "compact|" + strconv.FormatInt(seq, 10)
}

// messageKey is a message block's identity in the navigation index: the
// stored record sequence, stable across rebuilds, resizes and disclosure
// toggles.
func messageKey(seq int64) string {
	return "m" + strconv.FormatInt(seq, 10)
}

// compactionBlock renders one compaction summary as a disclosure: the
// identity line stays visible as the fold, and the recorded range, reason,
// model and summary text appear only when expanded. Clicking the fold row
// toggles it; expanded body rows are inert, matching tool results.
func (r *renderer) compactionBlock(b *block, ui *viewState) {
	head, rest, _ := strings.Cut(b.text, "\n")
	r.line("◇ "+oneLine(head), rowRef{compact: b, zone: zoneCompaction})
	if ui.resultOpen[compactionKey(b.seq)] && rest != "" {
		r.prose(rest, rowRef{compact: b}, "  ")
	}
}

// dimRows applies secondary styling to rows appended since start.
func (r *renderer) dimRows(start int) {
	for i := start; i < len(r.rows); i++ {
		if r.rows[i].text != "" {
			r.rows[i].text = secondary.wrap(r.rows[i].text)
		}
	}
}

// reportFold renders one maintenance report the way a run's timing row reads: a
// dim phrase in the history gutter, with its outcome mark outside the dim span so
// the mark keeps the full-intensity color a failed tool call's mark has. The
// phrase doubles as a disclosure — the recorded error text appears only while the
// row is open, on the same click path the summary fold uses — because a provider's
// failure names fragments, token counts and a wrapped cause that no single row can
// hold. A record with no error text has nothing to disclose and carries no click
// target; revealed rows are inert, like any fold's body.
func (r *renderer) reportFold(b *block, mark, phrase string, ui *viewState) {
	head, cont := runTimingMarker, runTimingMarker
	if mark != "" {
		head = runTimingMarker + mark + " "
		cont = strings.Repeat(" ", ansi.StringWidth(head))
	}
	if r.width < ansi.StringWidth(head)+2 {
		head, cont = "", ""
	}
	w := max(1, r.width-ansi.StringWidth(head))
	ref := rowRef{}
	if b.text != "" {
		ref = rowRef{compact: b, zone: zoneCompaction}
	}
	for i, ln := range strings.Split(ansi.Wrap(oneLine(phrase), w, ""), "\n") {
		gutter := cont
		if i == 0 {
			gutter = head
		}
		r.line(gutter+secondary.wrap(ln), ref)
	}
	if b.text == "" || !ui.resultOpen[compactionKey(b.seq)] {
		return
	}
	for _, src := range strings.Split(strings.TrimSpace(b.text), "\n") {
		if strings.TrimSpace(src) == "" {
			r.line("", rowRef{})
			continue
		}
		for _, ln := range strings.Split(ansi.Wrap(plain(src), w, ""), "\n") {
			r.line(cont+secondary.wrap(ln), rowRef{})
		}
	}
}

// stripLeadingBlanks drops blank lines before the first line with content,
// preserving that line's own indentation and all later whitespace.
func stripLeadingBlanks(s string) string {
	for {
		i := strings.IndexByte(s, '\n')
		if i < 0 {
			return s
		}
		if strings.TrimSpace(s[:i]) != "" {
			return s
		}
		s = s[i+1:]
	}
}

// groupBlock emits a collapsed or open tool group. An open group lists its
// tool calls and thinking spans merged in recorded order.
func (r *renderer) groupBlock(g *toolGroup, ui *viewState) {
	open := ui.groupOpen[g.key]
	ref := rowRef{group: g, zone: zoneGroupHeader}
	start := r.line(groupSummary(g, ui.showThinking), ref) // reasoning display
	r.nav = append(r.nav, navEntry{kind: navGroup, group: g, row: start, rowEnd: len(r.rows) - 1})
	if !open {
		return
	}
	if ui.showThinking { // reasoning display
		for _, m := range g.members() { // reasoning display
			if m.span != nil { // reasoning display
				r.thinkingRow(m.span, ui) // reasoning display
				continue                  // reasoning display
			} // reasoning display
			r.toolRow(m.tool, ui) // reasoning display
		} // reasoning display
		return // reasoning display
	} // reasoning display
	for _, c := range g.tools {
		r.toolRow(c, ui)
	}
}

func (r *renderer) toolRow(c *toolCall, ui *viewState) {
	ref := rowRef{group: c.group, tool: c, zone: zoneToolRow}
	text := toolRowLabel(c, r.width)
	if c.hasResult && r.copyW > 0 {
		// Reserve the rightmost columns for the Copy affordance and keep the
		// label inside the remaining width even for very long tool names.
		text = toolRowLabel(c, r.contentW())
		if lw := ansi.StringWidth(text); lw > r.contentW() {
			text = ansi.Truncate(text, r.contentW(), "…")
		}
		pad := max(0, r.contentW()-ansi.StringWidth(text))
		text += strings.Repeat(" ", pad+r.copyW)
		ref.copy = &copyHit{x0: r.width - r.copyW, x1: r.width, tool: c}
	}
	start := r.line(text, ref)
	if ref.copy != nil {
		r.rows[start].ref.copy = ref.copy
	}
	r.nav = append(r.nav, navEntry{kind: navTool, group: c.group, tool: c, row: start, rowEnd: len(r.rows) - 1})
	if ui.resultOpen[c.key()] {
		r.resultBody(c)
	}
}

func (r *renderer) resultBody(c *toolCall) {
	ref := rowRef{group: c.group, tool: c, zone: zoneResultBody}
	body := plain(c.result)
	if strings.TrimSpace(body) == "" {
		r.rows = append(r.rows, visualRow{text: r.resultIndent + secondary.wrap("(no output)"), ref: ref})
		return
	}
	start := len(r.rows)
	r.pre(body, r.resultIndent, ref)
	for i := start; i < len(r.rows); i++ {
		r.rows[i].text = secondary.wrap(r.rows[i].text)
	}
}

// toolRowLabel renders "name · primary-argument", truncated to the width.
// The outcome mark stays full strength; the label text is secondary.
func toolRowLabel(c *toolCall, width int) string {
	name := c.name
	if name == "" {
		name = "tool"
	}
	name = oneLine(name)
	prefix := "  " + markText(c.outcome) + " "
	arg := primaryArg(c.args)
	label := name
	if arg != "" {
		budget := max(8, width-ansi.StringWidth(prefix+" · "))
		label += " · " + ansi.Truncate(oneLine(arg), budget, "…")
	}
	return prefix + secondary.wrap(label)
}

// primaryArg extracts the most descriptive single argument for a row label.
func primaryArg(args string) string {
	if args == "" {
		return ""
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(args), &m); err != nil {
		return ""
	}
	// A grep's pattern and a search's glob say more than the root they walk.
	for _, k := range []string{"pattern", "glob", "path", "command", "text"} {
		if s, ok := m[k].(string); ok && s != "" {
			if i := strings.IndexByte(s, '\n'); i >= 0 {
				s = s[:i]
			}
			return s
		}
	}
	return ""
}

// groupSummary counts represented calls by outcome and tool name, plus the
// thinking spans folded into the group when thinking output is switched on.
// Marks and wording carry status without color; unknown is neither success
// nor failure. Thinking rides in the success list when one exists ("✓ 1 bash
// command, thinking"), and otherwise forms a separate unmarked segment so it
// never inherits another class's suffix.
func groupSummary(g *toolGroup, showThinking bool) string { // reasoning display
	type nameCount struct {
		sing, plur string
		n          int
	}
	var succ, fail, unk []*nameCount
	indexes := [3]map[string]int{{}, {}, {}}
	lists := [3]*[]*nameCount{&succ, &fail, &unk}
	for _, c := range g.tools {
		class := 2
		switch c.outcome {
		case "success":
			class = 0
		case "error":
			class = 1
		}
		sing, plur := toolNoun(c.name)
		if i, ok := indexes[class][sing]; ok {
			(*lists[class])[i].n++
		} else {
			indexes[class][sing] = len(*lists[class])
			*lists[class] = append(*lists[class], &nameCount{sing: sing, plur: plur, n: 1})
		}
	}
	marks := [3]string{sgrGreen + "✓" + sgrFgEnd, sgrRed + "×" + sgrFgEnd, "?"}
	suffix := [3]string{"", " failed", " unresolved"}
	segments := []string{}
	thinking := ""    // reasoning display
	if showThinking { // reasoning display
		thinking = thinkingPhrase(len(g.thinks)) // reasoning display
	} // reasoning display
	for class := 0; class < 3; class++ {
		if len(*lists[class]) == 0 {
			continue
		}
		parts := []string{}
		for _, nc := range *lists[class] {
			label := nc.sing
			if nc.n > 1 {
				label = nc.plur
			}
			parts = append(parts, fmt.Sprintf("%d %s", nc.n, label))
		}
		if class == 0 && thinking != "" { // reasoning display
			parts = append(parts, thinking) // reasoning display
			thinking = ""                   // reasoning display
		} // reasoning display
		segments = append(segments, marks[class]+" "+secondary.wrap(strings.Join(parts, ", ")+suffix[class]))
	}
	if thinking != "" { // reasoning display
		segments = append(segments, secondary.wrap(reasoningMarker+thinking)) // reasoning display
	} // reasoning display
	return strings.Join(segments, " · ")
}

func toolNoun(name string) (string, string) {
	switch name {
	case "read":
		return "read", "reads"
	case "edit":
		return "edit", "edits"
	case "write":
		return "write", "writes"
	case "bash":
		return "bash command", "bash commands"
	case "search":
		return "file search", "file searches"
	case "grep":
		return "content search", "content searches"
	case "whoami":
		return "whoami call", "whoami calls"
	case "set_title":
		return "title change", "title changes"
	case "list_recipients":
		return "recipient list", "recipient lists"
	case "describe_recipient":
		return "recipient check", "recipient checks"
	case "send_message":
		return "message send", "message sends"
	case "inspect_message":
		return "message check", "message checks"
	case "reply":
		return "reply", "replies"
	}
	s := oneLine(strings.ReplaceAll(name, "_", " "))
	if s == "" {
		s = "tool"
	}
	return s, s + "s"
}

// ---- markdown-lite ----

type mdKind uint8

const (
	mdText mdKind = iota
	mdCode
	mdQuote
	mdItem
	mdRule
)

type mdLine struct {
	kind   mdKind
	text   string
	marker string
}

var (
	headingRe = regexp.MustCompile(`^ {0,3}#{1,6}[ \t]+(.*?)(?:[ \t]+#+)?[ \t]*$`)
	quoteRe   = regexp.MustCompile(`^ {0,3}>[ \t]?(.*)$`)
	itemRe    = regexp.MustCompile(`^([ \t]*)([-*+]|[0-9]{1,9}[.)])[ \t]+(.*)$`)
)

func fenceOf(s string) string {
	t := strings.TrimLeft(s, " \t")
	if strings.HasPrefix(t, "```") {
		return "```"
	}
	if strings.HasPrefix(t, "~~~") {
		return "~~~"
	}
	return ""
}

// isRule reports a horizontal rule: three or more of -, * or _ with optional
// spaces, without requiring a backreference the RE2 engine lacks.
func isRule(s string) bool {
	t := strings.TrimSpace(s)
	if len(t) < 3 {
		return false
	}
	marker := byte(0)
	count := 0
	for i := 0; i < len(t); i++ {
		c := t[i]
		if c == ' ' || c == '\t' {
			continue
		}
		if c != '-' && c != '*' && c != '_' {
			return false
		}
		if marker == 0 {
			marker = c
		} else if c != marker {
			return false
		}
		count++
	}
	return count >= 3
}

func isBlockStart(s string) bool {
	return fenceOf(s) != "" || headingRe.MatchString(s) || isRule(s) || quoteRe.MatchString(s) || itemRe.MatchString(s)
}

// markdownLines is a small block parser: headings, lists, quotes, inline
// code, bold, fenced code and rules. It is not a full CommonMark parser.
func markdownLines(src string) []mdLine {
	lines := strings.Split(src, "\n")
	var out []mdLine
	spaced := false
	flushSpace := func() {
		if spaced && len(out) > 0 {
			out = append(out, mdLine{kind: mdText})
		}
		spaced = false
	}
	i := 0
	for i < len(lines) {
		s := lines[i]
		if strings.TrimSpace(s) == "" {
			spaced = true
			i++
			continue
		}
		if f := fenceOf(s); f != "" {
			flushSpace()
			i++
			for i < len(lines) && !strings.HasPrefix(strings.TrimLeft(lines[i], " \t"), f) {
				out = append(out, mdLine{kind: mdCode, text: lines[i]})
				i++
			}
			if i < len(lines) {
				i++
			}
			continue
		}
		if m := headingRe.FindStringSubmatch(s); m != nil {
			flushSpace()
			out = append(out, mdLine{kind: mdText, text: boldText(inline(m[1]))})
			i++
			continue
		}
		if isRule(s) {
			flushSpace()
			out = append(out, mdLine{kind: mdRule})
			i++
			continue
		}
		if quoteRe.MatchString(s) {
			flushSpace()
			for i < len(lines) {
				qm := quoteRe.FindStringSubmatch(lines[i])
				if qm == nil {
					break
				}
				out = append(out, mdLine{kind: mdQuote, text: inline(qm[1])})
				i++
			}
			continue
		}
		if itemRe.MatchString(s) {
			flushSpace()
			for i < len(lines) {
				im := itemRe.FindStringSubmatch(lines[i])
				if im == nil {
					break
				}
				marker := im[1] + im[2] + " "
				out = append(out, mdLine{kind: mdItem, marker: marker, text: inline(im[3])})
				i++
			}
			continue
		}
		flushSpace()
		// Single line breaks are preserved: model output is already structured,
		// and reflowing it would hide the author's own line structure.
		for i < len(lines) && strings.TrimSpace(lines[i]) != "" && !isBlockStart(lines[i]) {
			out = append(out, mdLine{kind: mdText, text: inline(strings.TrimSpace(lines[i]))})
			i++
		}
	}
	return out
}

// inline styles code spans and bold runs; code wins over bold inside spans.
func inline(s string) string {
	var b strings.Builder
	for {
		i := strings.IndexByte(s, '`')
		if i < 0 {
			b.WriteString(boldify(s))
			break
		}
		j := strings.IndexByte(s[i+1:], '`')
		if j < 0 {
			b.WriteString(boldify(s))
			break
		}
		b.WriteString(boldify(s[:i]))
		b.WriteString(cyanText(plain(s[i+1 : i+1+j])))
		s = s[i+1+j+1:]
	}
	return b.String()
}

func boldify(s string) string {
	var b strings.Builder
	for {
		i := strings.Index(s, "**")
		if i < 0 {
			b.WriteString(s)
			break
		}
		j := strings.Index(s[i+2:], "**")
		if j < 0 {
			b.WriteString(s)
			break
		}
		b.WriteString(s[:i])
		b.WriteString(sgrBold + s[i+2:i+2+j] + sgrOff)
		s = s[i+2+j+2:]
	}
	return b.String()
}
