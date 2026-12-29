// Package tui is a view and draft editor, never a second execution owner.
package tui

import (
	"context"
	"errors"
	"fmt"
	"image/color"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"
	"unicode"

	"charm.land/bubbles/v2/key"
	"charm.land/bubbles/v2/textarea"
	"charm.land/bubbles/v2/viewport"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/colorprofile"
	"github.com/charmbracelet/x/ansi"
	rw "github.com/mattn/go-runewidth"
	"github.com/rivo/uniseg"

	"github.com/kybernata/ky/internal/harness"
	"github.com/kybernata/ky/internal/status"
	"github.com/kybernata/ky/internal/terminalstatus"
)

type tick struct{}

const (
	focusComposer = iota
	focusHistory
)

var spinnerFrames = []string{"⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"}

type model struct {
	engine *harness.Engine
	draft  textarea.Model
	view   viewport.Model
	state  harness.State
	width  int
	termH  int
	caller string

	programStatus *terminalstatus.Reporter

	focus  int
	follow bool
	error  string

	// picker is the open F7 model-selection sheet, or nil. It owns no draft
	// or history state: closing it leaves both exactly as they were, and no
	// composer or inline text is ever intercepted to reach it.
	picker       *modelPicker
	statusOpen   bool
	statusOffset int

	// pendingSwitch is the last queued switch a state snapshot showed, and
	// queuedPair is the target this frontend flashed as queued. Together they
	// turn the boundary application into one "switched to" notice; pairBefore
	// is the live pair at the last refresh, so a queued switch dropped without
	// applying (Close, a refused commit) never claims one.
	pendingSwitch *harness.ModelPair
	queuedPair    *harness.ModelPair
	pairBefore    harness.ModelPair

	doc          *document
	docKey       string
	contentDirty bool
	stable       string
	rendered     string
	rows         []visualRow
	nav          []navEntry

	groupOpen  map[string]bool
	resultOpen map[string]bool
	selKey     string
	composerH  int

	// showThinking opts the session into any thinking output: standalone
	// spans, group thinking rows, and the word in group summaries. Reasoning
	// is always stored; nothing here shows unless it is turned on.
	showThinking bool // reasoning display

	pendingAnchor *anchor
	branch        string
	branchOK      bool
	ticks         int

	termFG, termBG [3]int
	haveFG, haveBG bool
	profile        colorprofile.Profile
	hasDark        bool

	notice     string
	noticeTick int

	// sendStatus is the newest message send's status line, rebuilt from
	// history whenever its records change (harness.PortSendStatus).
	sendStatus string

	// Activity smoothing: a phase label becomes the displayed one only after
	// it has held for phaseHold, so a tool that finishes in a blink never
	// strobes the status row. phaseRun pins the candidate set to one run: a
	// new run adopts its first label immediately.
	phaseShown string
	phaseRun   string
	phaseTry   string
	phaseSince time.Time

	pointerX, pointerY int
	havePointer        bool
}

type anchor struct {
	key     string
	screenY int
}

// viewState is the presentation-only state the renderer consults; collapsing
// or expanding never touches stored history or execution.
type viewState struct {
	groupOpen    map[string]bool
	resultOpen   map[string]bool
	showThinking bool // reasoning display
}

func (m model) ui() *viewState {
	return &viewState{groupOpen: m.groupOpen, resultOpen: m.resultOpen, showThinking: m.showThinking} // reasoning display
}

// composerStyles builds the minimal composer appearance: the prompt and
// placeholder use the hint color matching the detected background polarity;
// everything else inherits the terminal defaults. Selection gets the
// upstream default background so keyboard selection stays visible.
func composerStyles(isDark bool) textarea.Styles {
	hint := lipgloss.LightDark(isDark)(lipgloss.Color("243"), lipgloss.Color("240"))
	state := textarea.StyleState{
		Base:             lipgloss.NewStyle(),
		CursorLine:       lipgloss.NewStyle(),
		CursorLineNumber: lipgloss.NewStyle(),
		EndOfBuffer:      lipgloss.NewStyle(),
		LineNumber:       lipgloss.NewStyle(),
		Placeholder:      lipgloss.NewStyle().Foreground(hint),
		Prompt:           lipgloss.NewStyle().Foreground(hint),
		Text:             lipgloss.NewStyle(),
		Selection:        lipgloss.NewStyle().Background(lipgloss.LightDark(isDark)(lipgloss.Color("253"), lipgloss.Color("8"))),
	}
	return textarea.Styles{
		Focused: state,
		Blurred: state,
		Cursor:  textarea.CursorStyle{Blink: true},
	}
}

// newDraft builds the multiline composer. CharLimit, MaxHeight and MaxWidth
// stay zero: none may silently cap draft length or width; display height is
// managed separately.
func newDraft(isDark bool) textarea.Model {
	d := textarea.New()
	d.ShowLineNumbers = false
	d.Prompt = ""
	d.SetPromptFunc(2, func(info textarea.PromptInfo) string {
		if info.LineNumber == 0 {
			return "❯ "
		}
		return "  "
	})
	d.Placeholder = "Message ky…"
	d.CharLimit = 0
	d.MaxHeight = 0
	d.MaxWidth = 0
	d.EndOfBufferCharacter = ' '
	d.SetStyles(composerStyles(isDark))
	// Enter submits; Ctrl+J is the newline fallback. Keep Alt+Enter and
	// distinguishable Shift+Enter as well. Paste never reaches this binding.
	d.KeyMap.InsertNewline = key.NewBinding(
		key.WithKeys("ctrl+j", "alt+enter", "shift+enter"),
		key.WithHelp("ctrl+j", "insert newline"),
	)
	d.SetHeight(1)
	d.Focus()
	return d
}

// Run renders in the existing terminal; it allocates no PTY or daemon.
// Bubble Tea owns the input stream and terminal queries; color replies
// arrive as ordinary messages.
func Run(e *harness.Engine) error {
	return RunApplication(context.Background(), e, "ky")
}

// RunApplication renders a named application's foreground composer until the
// user exits or ctx is canceled. The caller retains ownership of the engine.
func RunApplication(ctx context.Context, e *harness.Engine, name string) error {
	reports := terminalstatus.Start(e, name, os.Stdout)
	defer reports.Close(os.Stdout)
	m := model{
		engine:     e,
		draft:      newDraft(true),
		view:       viewport.New(viewport.WithWidth(80), viewport.WithHeight(15)),
		width:      80,
		termH:      24,
		composerH:  1,
		follow:     true,
		caller:     harness.ID(),
		focus:      focusComposer,
		hasDark:    true,
		groupOpen:  map[string]bool{},
		resultOpen: map[string]bool{},

		programStatus: reports,
	}
	m.draft.Placeholder = "Message " + name + "…"
	program := tea.NewProgram(m)
	// Save the terminal's own window title (XTWINOPS push) and restore it after
	// the program exits. Bubble Tea clears a title it set rather than
	// restoring the previous one; terminals without the title stack ignore
	// both sequences.
	_, _ = io.WriteString(os.Stdout, "\x1b[22;0t")
	defer func() { _, _ = io.WriteString(os.Stdout, "\x1b[23;0t") }()
	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-ctx.Done():
			// Graceful Quit joins the terminal reader. WithContext uses Kill,
			// which races reader shutdown in the pinned Bubble Tea version.
			program.Quit()
		case <-done:
		}
	}()
	_, err := program.Run()
	return errors.Join(err, ctx.Err())
}

func (m model) Init() tea.Cmd {
	return tea.Batch(m.reportProgramStatus(), poll(), gitBranch(m.engine.Session.Directory), tea.RequestForegroundColor, tea.RequestBackgroundColor)
}

func (m model) reportProgramStatus() tea.Cmd {
	if m.programStatus == nil {
		return nil
	}
	return tea.Raw(m.programStatus)
}

func poll() tea.Cmd {
	return tea.Tick(80*time.Millisecond, func(time.Time) tea.Msg { return tick{} })
}

func (m model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	m.noticeTick++
	switch msg := msg.(type) {
	case branchResult:
		m.branch, m.branchOK = msg.branch, msg.ok
		return m, nil
	case tea.WindowSizeMsg:
		m.width = msg.Width
		m.termH = msg.Height
		m.contentDirty = true
		m.refresh()
		return m, nil
	case tick:
		m.ticks++
		m.refresh()
		if m.ticks%100 == 0 {
			return m, tea.Batch(m.reportProgramStatus(), poll(), gitBranch(m.engine.Session.Directory))
		}
		return m, tea.Batch(m.reportProgramStatus(), poll())
	case tea.ColorProfileMsg:
		m.profile = msg.Profile
		m.applyTermColors()
		return m, nil
	case tea.ForegroundColorMsg:
		if rgb, ok := colorRGB(msg.Color); ok {
			m.termFG, m.haveFG = rgb, true
			m.applyTermColors()
		}
		return m, nil
	case tea.BackgroundColorMsg:
		if rgb, ok := colorRGB(msg.Color); ok {
			m.termBG, m.haveBG = rgb, true
			m.hasDark = luminance(rgb) < 0.5
			m.draft.SetStyles(composerStyles(m.hasDark))
			m.applyTermColors()
		}
		return m, nil
	case tea.MouseMsg:
		return m.mouse(msg)
	case tea.KeyPressMsg:
		sheetWasOpen := m.picker != nil || m.statusOpen
		next, cmd := m.key(msg)
		after, ok := next.(model)
		if !ok {
			return next, cmd
		}
		// The sheet takes its rows out of the history viewport, so opening it,
		// closing it or filtering it to a different height changes the frame
		// geometry. The sheet is modal, so refitting whenever one is or was
		// open covers every exit that moves it; the ordinary key path stays
		// free of the extra work.
		if sheetWasOpen || after.picker != nil || after.statusOpen {
			after.fitComposer()
		}
		return after, cmd
	}
	if m.focus == focusComposer {
		var cmd tea.Cmd
		m.draft, cmd = m.draft.Update(msg)
		m.fitComposer()
		return m, cmd
	}
	return m, nil
}

// modelPicker is the open F7 sheet: the offline catalog plus a selection
// index. It reads the live pair through the engine and owns nothing else.
// filter narrows the catalog across IDs and labels; direct offers the
// free-text model-ID row a direct route gets instead of catalog entries;
// editing opens that row's text entry.
type modelPicker struct {
	choices  []harness.ModelChoice
	direct   bool
	filter   string
	index    int
	offset   int
	editing  bool
	directID string
	// window is how many model rows the frame can show, of which offset is
	// the first. layout maintains both, and move pages on window rather than
	// on pickerRows, so a selection never slides out of a short sheet.
	window int
}

// pickerRows is the most model rows the sheet ever shows, so a long catalog
// stays a sheet rather than the whole screen; offset is the first of them. A
// frame with less to give shows fewer, never more.
const pickerRows = 8

// visible is the catalog slice the filter leaves, in catalog order.
func (p *modelPicker) visible() []harness.ModelChoice {
	if p.filter == "" {
		return p.choices
	}
	var out []harness.ModelChoice
	for _, c := range p.choices {
		if choiceMatch(c, p.filter) {
			out = append(out, c)
		}
	}
	return out
}

// rows counts selectable rows: the visible catalog entries plus the
// direct-ID row, which always sits last and is never filtered out.
func (p *modelPicker) rows() int {
	n := len(p.visible())
	if p.direct {
		n++
	}
	return n
}

// directRow reports whether index names the free-text row.
func (p *modelPicker) directRow() bool {
	return p.direct && p.index == len(p.visible())
}

// sheetLayout is the open sheet's shape within the room the frame leaves it:
// how many model rows it paints and which of its optional lines it can afford.
// The frame is a single string and the renderer paints only the terminal's
// first rows, so a sheet one line too tall loses its own lowest row and every
// row it follows — the tail line, the separator, the composer and the footer.
// pickerRow draws a layout and fitComposer reserves the same line count, so
// the sheet takes exactly the rows the history viewport gives up and the frame
// still ends inside the terminal.
type sheetLayout struct {
	rows    int  // model rows painted, starting at the picker's offset
	origin  bool // the "catalog: …" line fits
	noMatch bool // the "no matches" line fits and is owed
	tail    bool // the "… N more (↓)" line fits
}

// lines is the sheet's height: its title row, the windowed rows, and the
// optional lines the room could afford.
func (l sheetLayout) lines() int {
	n := 1
	if l.origin {
		n++
	}
	if l.noMatch {
		n++
	}
	n += l.rows
	if l.tail {
		n++
	}
	return n
}

// layout fits the sheet into room rows and records the window it can show.
// The window wants pickerRows rows and no more than the catalog has; when that
// overpays the room, rows give ground first, then the tail line, then the
// origin line, down to a bare title on a frame with nothing to spare. Room can
// also shrink under a window that already exists — a resize, a taller composer
// — so the window is re-centred on the selection instead of being left with it
// off screen.
func (p *modelPicker) layout(room int) sheetLayout {
	total := p.rows()
	l := sheetLayout{origin: catalogOrigin(p.choices) != ""}
	if total == 0 {
		l.noMatch = len(p.choices) > 0
	} else {
		l.rows = min(pickerRows, total)
	}
	l.tail = l.rows < total
	for l.lines() > room {
		switch {
		case l.rows > 1:
			l.rows--
			l.tail = l.rows < total
		case l.tail:
			l.tail = false
		case l.origin:
			l.origin = false
		case l.rows > 0:
			l.rows = 0
		case l.noMatch:
			l.noMatch = false
		default:
			return l // nothing left to give: the title row stands alone
		}
	}
	p.window = l.rows
	if l.rows > 0 {
		if p.index >= p.offset+l.rows {
			p.offset = p.index - l.rows + 1
		}
		if p.index < p.offset {
			p.offset = p.index
		}
		p.offset = max(0, min(p.offset, total-l.rows))
	}
	return l
}

// move steps the selection and keeps it inside the visible window. An empty
// window means the frame has no row to show, so there is nothing to keep in it.
func (p *modelPicker) move(dir int) {
	p.index = max(0, min(p.rows()-1, p.index+dir))
	if p.window <= 0 {
		return
	}
	if p.index < p.offset {
		p.offset = p.index
	}
	if p.index >= p.offset+p.window {
		p.offset = p.index - p.window + 1
	}
}

// choiceMatch reports whether the filter text appears in the choice's IDs or
// labels, case-insensitively. The provider/model pair form matches too, so
// "acme/al" finds acme/alpha.
func choiceMatch(c harness.ModelChoice, filter string) bool {
	q := strings.ToLower(filter)
	for _, s := range []string{c.Provider, c.ProviderDisplayName, c.Model, c.ModelDisplayName, c.Provider + "/" + c.Model} {
		if strings.Contains(strings.ToLower(s), q) {
			return true
		}
	}
	return false
}

// choicePairLabel names one choice for feedback: the model label with its
// connection, so a switch names both halves of the pair it selected.
func choicePairLabel(c harness.ModelChoice) string {
	label := displayLabel(c.ModelDisplayName, c.Model)
	if provider := strings.TrimSpace(c.Provider); provider != "" {
		return label + " · " + displayLabel(c.ProviderDisplayName, provider)
	}
	return label
}

// togglePicker opens the offline catalog sheet, or closes it if already open.
// An absent catalog is stated rather than replaced by an invented list; a
// direct route still gets its free-text model-ID row, the one route the
// engine supports that no catalog entry describes.
func (m model) togglePicker() (tea.Model, tea.Cmd) {
	if m.picker != nil {
		m.picker = nil
		return m, nil
	}
	if m.engine.ModelSource == nil {
		m.flash("model switching is not configured for this application")
		return m, nil
	}
	choices := m.engine.ModelChoices()
	direct := strings.TrimSpace(m.engine.DisplayPair().Provider) == ""
	if len(choices) == 0 {
		if !direct {
			m.flash("no model catalog configured; set models.yaml or launch with --model")
			return m, nil
		}
		m.picker = &modelPicker{direct: true}
		return m, nil
	}
	picker := &modelPicker{choices: choices, direct: direct}
	// Open on the live pair when the catalog contains it, so Enter alone
	// re-resolves in place; otherwise start at the top. The window that shows
	// it is layout's: it knows the room the frame leaves and pages offset to
	// bring the selection into view.
	for i, choice := range choices {
		if choice.Current {
			picker.index = i
			break
		}
	}
	m.picker = picker
	return m, nil
}

// applyPickerSelection submits the highlighted row through the engine's
// offline switch path and closes the sheet. The outcome is the only claim:
// applied names the live pair, pending names the boundary it waits for, and a
// refusal is shown verbatim with nothing changed.
func (m model) applyPickerSelection() (tea.Model, tea.Cmd) {
	p := m.picker
	if p.editing {
		return m.submitDirectID()
	}
	if p.directRow() {
		// The free-text row opens its own entry rather than submitting: the
		// owner types the ID, then Enter applies it.
		p.editing, p.directID = true, ""
		return m, nil
	}
	visible := p.visible()
	if p.index >= len(visible) {
		return m, nil // a filter can hide every catalog row
	}
	choice := visible[p.index]
	return m.applySwitch(choice.Provider, choice.Model, choicePairLabel(choice))
}

// submitDirectID applies the typed model ID on the launch-resolved direct
// connection through the same SelectModel path a catalog row uses, so it
// inherits the same offline validation and refusal behavior. An empty entry
// is a local hint, not a resolver call.
func (m model) submitDirectID() (tea.Model, tea.Cmd) {
	id := strings.TrimSpace(m.picker.directID)
	if id == "" {
		m.error = "enter a model ID for the direct route"
		return m, nil
	}
	return m.applySwitch("", id, id)
}

// applySwitch submits one pair and reports the admission outcome. The sheet
// is already closed; feedback names the applied pair, the queued boundary,
// or the resolver's refusal verbatim.
func (m model) applySwitch(provider, modelID, label string) (tea.Model, tea.Cmd) {
	m.picker = nil
	outcome, err := m.engine.SelectModel(provider, modelID)
	if err != nil {
		m.error = err.Error()
	} else {
		m.error = ""
		target := harness.ModelPair{Provider: provider, Model: modelID}
		switch outcome {
		case harness.SelectPending:
			m.flash("switch queued: " + label + " applies at the next model boundary")
			m.queuedPair = &target
		case harness.SelectApplied:
			m.flash("switched to " + label)
			m.queuedPair = nil
		}
	}
	m.refresh()
	return m, nil
}

func (m model) key(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	s := msg.String()
	switch s {
	case "ctrl+q":
		return m, tea.Quit
	case "ctrl+c":
		state := m.engine.State()
		if !state.Active && !compactionBusy(state.Compaction) {
			return m, tea.Quit
		}
		_, err := m.engine.Execute(harness.Command{Caller: m.caller, ID: harness.ID(), Target: m.engine.Target, Kind: "interrupt"})
		if err != nil {
			m.error = err.Error()
		}
		return m, nil
	case "f6":
		if err := m.engine.Compact(); err != nil {
			m.error = err.Error()
		} else {
			m.error = ""
		}
		// Compact schedules maintenance, not a message. In particular, leave
		// the draft, focus, selection and reading position alone.
		return m, nil
	case "f7":
		m.statusOpen = false
		return m.togglePicker()
	case "f9":
		m.picker = nil
		m.statusOpen = !m.statusOpen
		m.statusOffset = 0
		return m, nil
	case "tab", "shift+tab":
		if m.focus == focusHistory {
			return m, m.setFocus(focusComposer)
		}
		return m, m.setFocus(focusHistory)
	case "pgup", "pgdown", "ctrl+u", "ctrl+d":
		if m.statusOpen {
			if s == "pgup" || s == "ctrl+u" {
				m.scrollStatus(-max(1, m.sheetRoom()-1))
			} else {
				m.scrollStatus(max(1, m.sheetRoom()-1))
			}
			return m, nil
		}
		var cmd tea.Cmd
		m.view, cmd = m.view.Update(msg)
		m.follow = m.view.AtBottom()
		return m, cmd
	case "ctrl+end":
		m.jumpToLatest()
		return m, nil
	}
	if m.statusOpen {
		switch s {
		case "esc":
			m.statusOpen = false
		case "up":
			m.scrollStatus(-1)
		case "down":
			m.scrollStatus(1)
		}
		return m, nil
	}
	if m.picker != nil {
		p := m.picker
		if p.editing {
			// The direct-ID entry is modal: every key edits the buffer, and
			// only Enter applies or Esc returns to the rows.
			switch s {
			case "enter":
				return m.applyPickerSelection()
			case "esc":
				p.editing, p.directID = false, ""
			case "backspace":
				p.directID = trimLastRune(p.directID)
			default:
				if text := pickerText(msg.Text); text != "" {
					p.directID += text
				}
			}
			return m, nil
		}
		switch s {
		case "up":
			p.move(-1)
		case "down":
			p.move(1)
		case "enter":
			return m.applyPickerSelection()
		case "esc":
			m.picker = nil
		case "backspace":
			p.filter = trimLastRune(p.filter)
			p.index, p.offset = 0, 0
		default:
			// Printable text filters the catalog across IDs and labels; a
			// filter can hide every row, which Enter then ignores.
			if text := pickerText(msg.Text); text != "" {
				if len(p.filter) < 128 {
					p.filter += text
				}
				p.index, p.offset = 0, 0
			}
		}
		// The sheet is modal for every other key: no draft edit, no history
		// navigation and no submit happen while it is open.
		return m, nil
	}
	if m.focus == focusHistory {
		switch s {
		case "up":
			m.moveSelection(-1)
		case "down":
			m.moveSelection(1)
		case "right":
			m.expandSelection()
		case "left":
			m.collapseSelection()
		case "enter", " ", "space":
			m.toggleSelection()
		case "c":
			return m, m.copySelected()
		case "t": // reasoning display
			m.showThinking = !m.showThinking // reasoning display
			m.contentDirty = true            // reasoning display
		case "esc":
			return m, m.setFocus(focusComposer)
		default:
			return m, nil
		}
		m.refresh()
		return m, nil
	}
	// "/title <text>" names this conversation locally instead of prompting
	// the model; the name is what other sessions see when they list
	// recipients. It is a revision-checked native title write.
	if title, ok := strings.CutPrefix(strings.TrimSpace(m.draft.Value()), "/title "); s == "enter" && ok {
		state := m.engine.State()
		_, err := m.engine.SetTitle(harness.TitleCommand{Caller: m.caller, ID: harness.ID(), Target: m.engine.Target, Title: title, ExpectedRevision: state.Session.Title.Revision})
		if err != nil {
			m.error = "title not set: " + err.Error()
		} else {
			m.draft.Reset()
			m.error = ""
			m.flash("title set")
		}
		m.refresh()
		return m, nil
	}
	if (s == "enter" || s == "ctrl+x") && strings.TrimSpace(m.draft.Value()) != "" {
		when := ""
		if s == "ctrl+x" {
			when = "after_current_run"
		}
		receipt, err := m.engine.Execute(harness.Command{Caller: m.caller, ID: harness.ID(), Target: m.engine.Target, Kind: "message", Text: m.draft.Value(), When: when})
		if err != nil {
			m.error = err.Error()
		} else {
			m.draft.Reset()
			m.error = ""
			m.follow = true
			if receipt.Wait != "" {
				m.flash("queued until the current run ends")
			}
		}
		m.refresh()
		return m, nil
	}
	var cmd tea.Cmd
	m.draft, cmd = m.draft.Update(msg)
	m.fitComposer()
	return m, cmd
}

func (m model) mouse(msg tea.MouseMsg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.MouseMotionMsg:
		m.pointerX, m.pointerY, m.havePointer = msg.X, msg.Y, true
		return m, nil
	case tea.MouseWheelMsg:
		m.pointerX, m.pointerY, m.havePointer = msg.X, msg.Y, true
		var cmd tea.Cmd
		m.view, cmd = m.view.Update(msg)
		m.follow = m.view.AtBottom()
		return m, cmd
	case tea.MouseClickMsg:
		if msg.Button == tea.MouseLeft {
			return m, m.click(msg.X, msg.Y)
		}
		return m, nil
	}
	return m, nil
}

// click toggles a group header or tool row under the pointer, or jumps to
// the latest row via the status-row action. It never moves keyboard focus,
// so typing in the composer is unaffected.
func (m *model) click(screenX, screenY int) tea.Cmd {
	if screenY == m.view.Height() {
		if m.latestHit(screenX) {
			m.jumpToLatest()
		}
		return nil
	}
	if screenY < 0 || screenY >= m.view.Height() {
		return nil
	}
	idx := m.view.YOffset() + screenY
	if idx < 0 || idx >= len(m.rows) {
		return nil
	}
	ref := m.rows[idx].ref
	// A Copy hit resolves before disclosure zones so it never toggles a
	// group or result, moves focus, or touches draft and scroll state.
	if ref.copy != nil && screenX >= ref.copy.x0 && screenX < ref.copy.x1 {
		if m.copyVisible(ref.copy) {
			return m.copyHitPayload(ref.copy)
		}
		return nil
	}
	switch ref.zone {
	case zoneGroupHeader:
		if ref.group != nil {
			m.toggleGroup(ref.group, idx)
		}
	case zoneToolRow:
		if ref.tool != nil {
			m.toggleResult(ref.tool, idx)
		}
	case zoneThinkingRow: // reasoning display
		if ref.think != nil { // reasoning display
			m.toggleThinking(ref.think, idx) // reasoning display
		} // reasoning display
	case zoneCompaction:
		if ref.compact != nil {
			m.toggleCompaction(ref.compact, idx)
		}
	}
	return nil
}

func (m *model) setFocus(f int) tea.Cmd {
	if m.focus == f {
		return nil
	}
	m.focus = f
	var cmd tea.Cmd
	if f == focusHistory {
		m.draft.Blur()
		if m.selKey == "" && len(m.nav) > 0 {
			m.selKey = m.nav[len(m.nav)-1].key()
		}
		if e := m.selected(); e != nil {
			m.reveal(e.row, e.rowEnd)
		}
	} else {
		cmd = m.draft.Focus()
	}
	// Rebuild either way: entering history adds the highlight, leaving it
	// must remove the cached reverse-video rows immediately.
	m.contentDirty = true
	m.refresh()
	return cmd
}

func (m *model) selected() *navEntry {
	for i := range m.nav {
		if m.nav[i].key() == m.selKey {
			return &m.nav[i]
		}
	}
	return nil
}

// reveal scrolls just enough to show the selected item's rows.
func (m *model) reveal(start, end int) {
	y := m.view.YOffset()
	h := m.view.Height()
	if start < y {
		y = start
	}
	if end >= y+h {
		y = end - h + 1
	}
	if end-start >= h {
		y = start
	}
	m.view.SetYOffset(y)
	m.follow = m.view.AtBottom()
}

func (m *model) moveSelection(dir int) {
	if len(m.nav) == 0 {
		return
	}
	cur := -1
	for i := range m.nav {
		if m.nav[i].key() == m.selKey {
			cur = i
			break
		}
	}
	next := cur + dir
	if cur < 0 {
		if dir > 0 {
			next = len(m.nav) - 1
		} else {
			next = 0
		}
	}
	next = max(0, min(len(m.nav)-1, next))
	e := m.nav[next]
	m.selKey = e.key()
	m.reveal(e.row, e.rowEnd)
	m.contentDirty = true
}

func (m *model) expandSelection() {
	e := m.selected()
	if e == nil {
		return
	}
	switch e.kind {
	case navGroup:
		if !m.groupOpen[e.group.key] {
			m.toggleGroup(e.group, e.row)
		}
	case navTool:
		if !m.resultOpen[e.tool.key()] {
			m.toggleResult(e.tool, e.row)
		}
	case navThinking: // reasoning display
		if !m.resultOpen[e.think.key] { // reasoning display
			m.toggleThinking(e.think, e.row) // reasoning display
		} // reasoning display
	case navMessage:
		if e.msg.disclosable() && !m.resultOpen[compactionKey(e.msg.seq)] {
			m.toggleCompaction(e.msg, e.row)
		}
	}
}

func (m *model) collapseSelection() {
	e := m.selected()
	if e == nil {
		return
	}
	switch e.kind {
	case navTool, navThinking:
		var isOpen bool            // reasoning display
		if e.kind == navThinking { // reasoning display
			isOpen = m.resultOpen[e.think.key] // reasoning display
		} else { // reasoning display
			isOpen = m.resultOpen[e.tool.key()] // reasoning display
		} // reasoning display
		if isOpen {
			if e.kind == navThinking { // reasoning display
				m.toggleThinking(e.think, e.row) // reasoning display
			} else {
				m.toggleResult(e.tool, e.row)
			}
			return
		}
		if e.group != nil {
			m.selKey = e.group.key
			for i := range m.nav {
				if m.nav[i].kind == navGroup && m.nav[i].group == e.group {
					m.reveal(m.nav[i].row, m.nav[i].rowEnd)
					break
				}
			}
			m.contentDirty = true
		}
	case navGroup:
		if m.groupOpen[e.group.key] {
			m.toggleGroup(e.group, e.row)
		}
	case navMessage:
		if e.msg.disclosable() && m.resultOpen[compactionKey(e.msg.seq)] {
			m.toggleCompaction(e.msg, e.row)
		}
	}
}

func (m *model) toggleSelection() {
	e := m.selected()
	if e == nil {
		return
	}
	switch e.kind {
	case navGroup:
		m.toggleGroup(e.group, e.row)
	case navTool:
		m.toggleResult(e.tool, e.row)
	case navThinking: // reasoning display
		m.toggleThinking(e.think, e.row) // reasoning display
	case navMessage:
		if e.msg.disclosable() {
			m.toggleCompaction(e.msg, e.row)
		}
	}
}

// copySelected copies the payload of the selected history entry: a
// completed message, a recorded tool result, or feedback explaining why
// the selection has nothing to copy.
func (m *model) copySelected() tea.Cmd {
	e := m.selected()
	if e == nil {
		m.flash("Nothing selected")
		return nil
	}
	switch e.kind {
	case navMessage:
		return m.copyHitPayload(&copyHit{msg: e.msg})
	case navTool:
		return m.copyHitPayload(&copyHit{tool: e.tool})
	default:
		m.flash("Select an individual result to copy")
		return nil
	}
}

// copyHitPayload resolves a Copy target to its sanitized source payload and
// issues tea.SetClipboard (OSC 52). It never reads the clipboard, falls back
// to another transport, or claims the clipboard changed — only that the
// request was sent. Empty or missing results report instead of copying.
func (m *model) copyHitPayload(hit *copyHit) tea.Cmd {
	payload, notice, ok := copyPayload(hit)
	if !ok {
		if notice != "" {
			m.flash(notice)
		}
		return nil
	}
	m.flash("Copy request sent")
	return tea.SetClipboard(payload)
}

// copyPayload returns the exact source text for a Copy target after the
// shared sanitization rules: ANSI/control sequences are stripped while
// newlines, tabs and indentation survive untouched. Nothing is wrapped,
// truncated or padded with layout whitespace. ok is false when the target
// has nothing copyable; notice then explains why (pending result, recorded
// empty result) without touching the clipboard.
func copyPayload(hit *copyHit) (payload, notice string, ok bool) {
	switch {
	case hit.msg != nil:
		// Zero-length after sanitization is empty; whitespace-only
		// content is real payload and copies byte for byte.
		if payload = plain(hit.msg.text); payload == "" {
			return "", "Message is empty", false
		}
		return payload, "", true
	case hit.tool != nil:
		if !hit.tool.hasResult {
			return "", "No result recorded yet", false
		}
		if payload = plain(hit.tool.result); payload == "" {
			return "", "Result is empty", false
		}
		return payload, "", true
	}
	return "", "", false
}

// flash shows a brief status notice that ages out of statusRow.
func (m *model) flash(msg string) {
	m.notice, m.noticeTick = msg, 0
}

func (m *model) toggleGroup(g *toolGroup, anchorRow int) {
	if m.groupOpen == nil {
		m.groupOpen = map[string]bool{}
	}
	now := !m.groupOpen[g.key]
	m.groupOpen[g.key] = now
	if !now {
		for _, c := range g.tools {
			if c.key() == m.selKey {
				m.selKey = g.key
				break
			}
		}
		for _, s := range g.thinks { // reasoning display
			if s.key == m.selKey { // reasoning display
				m.selKey = g.key // reasoning display
				break            // reasoning display
			} // reasoning display
		} // reasoning display
	}
	m.pendingAnchor = &anchor{key: g.key, screenY: max(0, anchorRow-m.view.YOffset())}
	m.contentDirty = true
	m.refresh()
}

func (m *model) toggleResult(c *toolCall, anchorRow int) {
	if m.resultOpen == nil {
		m.resultOpen = map[string]bool{}
	}
	m.resultOpen[c.key()] = !m.resultOpen[c.key()]
	m.pendingAnchor = &anchor{key: c.key(), screenY: max(0, anchorRow-m.view.YOffset())}
	m.contentDirty = true
	m.refresh()
}

// toggleThinking expands or folds one reasoning span's full text. Disclosure
// state shares the tool-result map; span keys are namespaced so they cannot
// collide with a call key.
func (m *model) toggleThinking(s *thinkingSpan, anchorRow int) { // reasoning display
	if m.resultOpen == nil { // reasoning display
		m.resultOpen = map[string]bool{} // reasoning display
	} // reasoning display
	m.resultOpen[s.key] = !m.resultOpen[s.key]                                         // reasoning display
	m.pendingAnchor = &anchor{key: s.key, screenY: max(0, anchorRow-m.view.YOffset())} // reasoning display
	m.contentDirty = true                                                              // reasoning display
	m.refresh()                                                                        // reasoning display
}

// toggleCompaction expands or folds one compaction summary. Disclosure state
// shares the tool-result map under a "compact" namespace, and the anchor key
// is the block's message key so the fold holds its screen position.
func (m *model) toggleCompaction(b *block, anchorRow int) {
	if m.resultOpen == nil {
		m.resultOpen = map[string]bool{}
	}
	key := compactionKey(b.seq)
	m.resultOpen[key] = !m.resultOpen[key]
	m.pendingAnchor = &anchor{key: messageKey(b.seq), screenY: max(0, anchorRow-m.view.YOffset())}
	m.contentDirty = true
	m.refresh()
}

// refresh polls owner state and history, rebuilds the document only when
// records change, and keeps the viewport anchored or following as required.
func (m *model) refresh() {
	m.state = m.engine.State()
	m.trackSwitch()
	m.advancePhase(time.Now())
	m.fitComposer()
	records, err := m.engine.Store.History(m.engine.Session.ID)
	if err != nil {
		m.error = err.Error()
	} else if k := docKey(records); k != m.docKey {
		m.doc = buildDocument(records)
		m.sendStatus = oneLine(harness.PortSendStatus(records))
		m.docKey = k
		m.contentDirty = true
	}
	if m.contentDirty {
		m.rebuildContent()
	}
	full := m.stable
	if live := m.renderLive(); live != "" {
		if full != "" {
			full += "\n\n"
		}
		full += live
	}
	changed := full != m.rendered
	if changed {
		m.rendered = full
		m.view.SetContent(full)
	}
	if m.pendingAnchor != nil {
		m.applyAnchor()
	} else if changed && m.follow {
		m.view.GotoBottom()
	}
	m.follow = m.view.AtBottom()
}

// trackSwitch turns the engine's pending-switch edge into owner feedback.
// Admission already flashed "switch queued"; this flashes the applied pair
// exactly once, when the queued target clears and the live pair has moved.
// A queued switch dropped without applying — Close, or a commit the engine
// refused — leaves the pair where it was, so it claims no notice.
func (m *model) trackSwitch() {
	now := harness.ModelPair{Provider: m.state.Session.Provider, Model: m.state.Session.Model}
	if m.state.PendingSwitch == nil && now != m.pairBefore && (m.pendingSwitch != nil || m.queuedPair != nil) {
		m.flash("switched to " + livePairLabel(m.engine.DisplayPair()))
	}
	if m.state.PendingSwitch == nil {
		m.pendingSwitch, m.queuedPair = nil, nil
	} else {
		p := *m.state.PendingSwitch
		m.pendingSwitch = &p
	}
	m.pairBefore = now
}

// livePairLabel names the applied pair for the application notice, with the
// same label-over-ID preference the footer prints.
func livePairLabel(d harness.DisplayPair) string {
	label := displayLabel(d.ModelDisplayName, d.Model)
	if provider := strings.TrimSpace(d.Provider); provider != "" {
		return label + " · " + displayLabel(d.ProviderDisplayName, provider)
	}
	return label
}

func docKey(records []harness.Record) string {
	if len(records) == 0 {
		return "0:0"
	}
	last := records[len(records)-1]
	return strconv.Itoa(len(records)) + ":" + strconv.FormatInt(last.Sequence, 10)
}

// rebuildContent renders stored blocks into viewport rows plus the selectable
// navigation index, then applies the selection highlight.
func (m *model) rebuildContent() {
	r := &renderer{width: max(1, m.width), resultIndent: strings.Repeat(" ", ansi.StringWidth("  ✓ "))}
	// The Copy affordance needs a few rightmost columns; below a usable
	// width it is hidden and prose wraps at full width again.
	if m.width >= 24 {
		r.copyW = copyHintW()
	}
	ui := m.ui()
	if m.doc != nil {
		first := true
		for bi := range m.doc.blocks {
			b := &m.doc.blocks[bi]
			if b.kind == blockReasoning && !m.showThinking { // reasoning display
				continue // reasoning display
			} // reasoning display
			if !first {
				r.blank()
			}
			first = false
			blockStart := len(r.rows)
			switch b.kind {
			case blockGroup:
				r.groupBlock(b.group, ui)
			case blockUser:
				r.prose(b.text, rowRef{}, "❯ ")
				r.dimRows(blockStart)
			case blockAssistant:
				r.prose(b.text, rowRef{}, assistantMarker)
			case blockPeer:
				r.peerBlock(*b)
				r.dimRows(blockStart)
			case blockPartial:
				r.partialBlock(b.text)
			case blockNotice:
				r.noticeBlock(b.text)
			case blockCompaction:
				r.compactionBlock(b, ui)
				r.dimRows(blockStart)
			case blockReasoning: // reasoning display
				r.standaloneReasoning(b.think, ui) // reasoning display
			case blockRunTiming:
				r.prose(b.text, rowRef{}, runTimingMarker)
				r.dimRows(blockStart)
			case blockCompactionReport:
				mark, phrase := phraseCompactionReport(b.facts, b.text)
				r.reportFold(b, mark, phrase, ui)
			default:
				continue
			}
			switch b.kind {
			case blockUser, blockAssistant, blockPeer, blockCompaction, blockCompactionReport:
				// Message rows and maintenance-event rows are navigation
				// targets, and each offers a Copy action on its first row: a
				// disclosure the mouse can open has to be reachable from the
				// keyboard as well, so the same entry carries the selection, the
				// arrow and Enter bindings, the hint and the anchor. The payload
				// comes from the stored record, never the rendered rows.
				r.nav = append(r.nav, navEntry{kind: navMessage, msg: b, row: blockStart, rowEnd: len(r.rows) - 1})
				if r.copyW > 0 && blockStart < len(r.rows) {
					row := &r.rows[blockStart]
					if lw := ansi.StringWidth(row.text); lw <= r.contentW() {
						row.text += strings.Repeat(" ", m.width-lw)
						row.ref.copy = &copyHit{x0: m.width - r.copyW, x1: m.width, msg: b}
					}
				}
			}
		}
	}
	m.rows = r.rows
	m.nav = r.nav
	selStart, selEnd := -1, -1
	// The highlight marks the active history selection only while history has
	// focus; the remembered selKey is restored when focus returns.
	if m.focus == focusHistory {
		for _, n := range r.nav {
			if n.key() == m.selKey {
				selStart, selEnd = n.row, n.rowEnd
				break
			}
		}
	}
	texts := make([]string, len(r.rows))
	for i, row := range r.rows {
		text := row.text
		if selStart >= 0 && i >= selStart && i <= selEnd {
			text = sgrReverse + text + sgrRevEnd
		}
		texts[i] = text
	}
	m.stable = strings.Join(texts, "\n")
	m.contentDirty = false
}

// renderLive returns the in-progress assistant text in full; received content
// must stay reachable while streaming, so there is no length cutoff. Tool
// output is not rendered inline; the activity row reports it instead.
func (m *model) renderLive() string {
	if !m.state.Active || m.state.Tool != "" {
		return ""
	}
	partial := stripLeadingBlanks(plain(m.state.Partial))
	if strings.TrimSpace(partial) == "" {
		return ""
	}
	return gutterWrap(partial, m.width, assistantMarker)
}

func (m *model) applyAnchor() {
	a := m.pendingAnchor
	m.pendingAnchor = nil
	if a == nil {
		return
	}
	for _, n := range m.nav {
		if n.key() == a.key {
			m.view.SetYOffset(n.row - a.screenY)
			return
		}
	}
}

// runningCall finds the dispatched call currently executing, if recorded.
func (m *model) runningCall() *toolCall {
	if m.doc == nil {
		return nil
	}
	for i := len(m.doc.groups) - 1; i >= 0; i-- {
		tools := m.doc.groups[i].tools
		for j := len(tools) - 1; j >= 0; j-- {
			c := tools[j]
			if c.started && !c.hasResult && c.run == m.state.RunID {
				return c
			}
		}
	}
	return nil
}

// phaseHold is the minimum time an activity label must hold before it is
// displayed. Phases that come and go faster than this (a quick tool, a brief
// wait) never reach the row at all: the row shows the last label that stayed
// long enough to be worth reading, which is the anti-strobe rule the
// jarring quick-tool flashes asked for.
const phaseHold = 500 * time.Millisecond

// advancePhase smooths the raw loop phase into a displayed label. It is pure
// about the clock: callers pass now, so tests drive the hold directly.
func (m *model) advancePhase(now time.Time) {
	if !m.state.Active {
		m.phaseShown, m.phaseRun, m.phaseTry = "", "", ""
		return
	}
	want := phaseWord(m.state.Phase)
	if m.state.Tool != "" {
		// A dispatched tool is the most specific activity there is: the phase
		// says "running", the name says which.
		want = oneLine(m.state.Tool)
	}
	if want == "" {
		want = "Assistant"
	}
	switch {
	case m.state.RunID != m.phaseRun || m.phaseShown == "":
		// A new run adopts its first label immediately: at run start there is
		// nothing displayed yet that a hold could protect.
		m.phaseRun, m.phaseShown, m.phaseTry = m.state.RunID, want, ""
	case want == m.phaseShown:
		m.phaseTry = ""
	case want != m.phaseTry:
		m.phaseTry, m.phaseSince = want, now
	case now.Sub(m.phaseSince) >= phaseHold:
		m.phaseShown, m.phaseTry = want, ""
	}
}

func (m *model) activity() string {
	label := m.phaseShown
	if label == "" {
		// Before the first tick settles the smoothed label, fall back to the
		// same preference advancePhase uses, never to the bare "running".
		label = m.state.Tool
		if label == "" {
			label = phaseWord(m.state.Phase)
		}
	}
	if label == "" {
		label = "Assistant"
	}
	label = oneLine(label)
	// The argument tail belongs to the tool only while the tool name itself
	// is what is displayed: a held-over "writing" must not borrow the
	// just-started tool's command.
	if m.state.Tool != "" && label == oneLine(m.state.Tool) {
		if c := m.runningCall(); c != nil {
			if arg := primaryArg(c.args); arg != "" {
				label += " · " + ansi.Truncate(oneLine(arg), max(12, m.width/2), "…")
			}
		}
	}
	return label
}

func (m model) displayError() string {
	err := m.error
	if err == "" {
		err = m.state.LastError
	}
	return oneLine(err)
}

func spinnerFrame(ticks int) string {
	return spinnerFrames[ticks%len(spinnerFrames)]
}

// phaseWord capitalizes one of the loop's own status words for display. The wire
// values stay lowercase — engineering/specs/native-local-interface.md
// publishes them as the state field's vocabulary — and a tool name is an
// identifier the provider registered, so it
// passes through exactly as named. Applying it twice changes nothing, so callers
// that produce a label from either side of the smoothing need no coordination.
func phaseWord(label string) string {
	switch label {
	case harness.PhasePreparing, harness.PhaseWaiting, harness.PhaseThinking,
		harness.PhaseWriting, harness.PhaseCalling, harness.PhaseRunning:
		return strings.ToUpper(label[:1]) + label[1:]
	}
	return label
}

// composeRow places left content and an optional right hint without overlap.
func composeRow(left, right string, width int) string {
	rw := ansi.StringWidth(right)
	if rw == 0 {
		return ansi.Truncate(left, width, "…")
	}
	if rw >= width {
		return ansi.Truncate(right, width, "…")
	}
	maxLeft := width - rw - 1
	left = ansi.Truncate(left, maxLeft, "…")
	pad := width - ansi.StringWidth(left) - rw
	if pad < 1 {
		pad = 1
	}
	return left + strings.Repeat(" ", pad) + right
}

func (m model) statusRow(width int) string {
	var parts []string
	// Maintenance is activity in its own right: while it runs, it is what the
	// spinner is waiting on, so it takes the label. An automatic attempt inside a
	// work run replaces that run's "preparing", which is the phase it was in when
	// maintenance began; queued and working read the same. The size it is working
	// on belongs to the footer, in every state.
	if busy := compactionBusy(m.state.Compaction); busy || m.state.Active {
		label := m.activity()
		if busy {
			label = "Compacting"
		}
		parts = append(parts, spinnerFrame(m.ticks)+" "+label)
	}
	if err := m.displayError(); err != "" {
		parts = append(parts, err)
	}
	if m.notice != "" && m.noticeTick < 75 {
		parts = append(parts, m.notice)
	}
	if m.state.PendingSwitch != nil {
		parts = append(parts, "switch queued: "+m.state.PendingSwitch.Label())
	}
	if m.state.Pending > 0 {
		parts = append(parts, fmt.Sprintf("%d queued", m.state.Pending))
	}
	if m.state.HoldReason != "" {
		parts = append(parts, "input held")
	}
	if m.sendStatus != "" {
		parts = append(parts, m.sendStatus)
	}
	left := strings.Join(parts, " · ")
	return composeRow(left, m.statusRight(width), width)
}

func compactionBusy(c harness.CompactionState) bool {
	return c.Status == "pending" || c.Status == "active"
}

// compactTokens shrinks a token count to at most four visible digits with a
// decimal scale suffix: 6132 renders as "6.1k", 2000 as "2k", 8192 as "8.2k".
// Rounding is half-up in integer tenths, so no float formatting reaches the
// string; values below one thousand stay exact. The scale thresholds sit at
// the carry point (999.95 of the unit) so no input renders as "1000k".
// Token counts stay far below the 10*n overflow bound on 64-bit int.
func compactTokens(n int) string {
	unit, suffix := 1_000, "k"
	switch {
	case n >= 999_950_000:
		unit, suffix = 1_000_000_000, "G"
	case n >= 999_950:
		unit, suffix = 1_000_000, "M"
	}
	if n < 1_000 {
		return strconv.Itoa(n)
	}
	tenths := (10*n + unit/2) / unit
	if f := tenths % 10; f != 0 {
		return fmt.Sprintf("%d.%d%s", tenths/10, f, suffix)
	}
	return strconv.Itoa(tenths/10) + suffix
}

// compactDuration phrases an elapsed span in whole units: seconds below a
// minute, minutes and seconds to an hour, hours and minutes beyond it.
// Rounding is integer half-up at the one-second boundary, so no float
// formatting reaches the string. A sub-second span reads as "0s" rather than
// vanishing, because it did happen.
func compactDuration(d time.Duration) string {
	seconds := int64(0)
	if d > 0 {
		seconds = int64((d + 500*time.Millisecond) / time.Second)
	}
	switch {
	case seconds < 60:
		return strconv.FormatInt(seconds, 10) + "s"
	case seconds < 3600:
		minutes, rest := seconds/60, seconds%60
		if rest == 0 {
			return strconv.FormatInt(minutes, 10) + "m"
		}
		return fmt.Sprintf("%dm%ds", minutes, rest)
	}
	hours, minutes := seconds/3600, (seconds%3600)/60
	if minutes == 0 {
		return strconv.FormatInt(hours, 10) + "h"
	}
	return fmt.Sprintf("%dh%02dm", hours, minutes)
}

// phraseRunTiming words one run's recorded span for its history row. Each
// settled or interrupted run that stored a span gets a row of its own, so a
// conversation shows how long every part took. The wall-clock figure is never
// presented as model time, and a run record without a usable span produces no
// row rather than a zero.
func phraseRunTiming(f runFacts) string {
	text := "Crunched for " + compactDuration(f.elapsed)
	if !f.ended.IsZero() {
		text += " · done " + f.ended.Local().Format("3:04 PM")
	}
	return text
}

// phraseCompactionTiming words one recorded maintenance span, and becomes the
// summary fold's own head line. The verb names what the span covers — the
// summarizer's work, not a run's — and an unknown end time leaves the clock
// segment off entirely.
func phraseCompactionTiming(f runFacts) string {
	text := "Compacted for " + compactDuration(f.elapsed)
	if !f.ended.IsZero() {
		text += " · done " + f.ended.Local().Format("3:04 PM")
	}
	return text
}

// phraseCompactionReport words one recorded maintenance outcome for its history
// row, and picks the mark it carries. The durable record stores only the error
// text and its own span, so a cancellation has to be read back out of that
// text: it is the user stopping work rather than a fault, so it goes unmarked.
// A record that never stated a span claims no duration. The error itself is not
// part of the phrase: the row discloses it, the way the summary fold discloses
// its stored detail, because a provider's failure text is long by nature.
func phraseCompactionReport(f *runFacts, err string) (mark, phrase string) {
	after := ""
	if f != nil {
		after = " after " + compactDuration(f.elapsed)
	}
	if strings.Contains(strings.ToLower(err), "cancel") {
		return "", "Compaction canceled" + after
	}
	return markText("error"), "Compaction failed" + after
}

// contextFigure chooses the number to show and how literally it may be read.
// The endpoint's own accounting describes the request that produced it, so it
// stays approximate; the byte estimate is a bound rather than a measurement,
// because a token is never shorter than a byte.
func contextFigure(c harness.CompactionState) (value int, reported, known bool) {
	if c.LastUsage != nil && c.LastUsage.PromptTokens > 0 {
		return c.LastUsage.PromptTokens, true, true
	}
	if c.Estimate > 0 {
		return c.Estimate, false, true
	}
	return 0, false, false
}

// contextReadout is the ambient context size for the footer, and the only place
// a size is ever printed: it shows whenever the figure is known, running or not,
// with a configured context window as the denominator: "≈1.9k/1M". Keeping it
// here rather than in the maintenance row means the number does not blink out
// and back as an attempt starts and settles.
func (m model) contextReadout() string {
	c := m.state.Compaction
	value, reported, known := contextFigure(c)
	if !known {
		return ""
	}
	size := "≤" + compactTokens(value)
	if reported {
		size = "≈" + compactTokens(value)
	}
	if c.Window > 0 {
		size += "/" + compactTokens(c.Window)
	}
	return size
}

// statusRight builds the right side of the status row: the history-focus
// hints, plus the ↓ Latest jump action whenever the view is scrolled
// away from the bottom. The action is always the rightmost element so its
// click target stays the label itself.
func (m model) statusRight(width int) string {
	latest := ""
	if !m.view.AtBottom() {
		latest = "↓ Latest"
	}
	if m.focus != focusHistory {
		return latest
	}
	for _, hint := range m.historyHints() {
		if ansi.StringWidth(hint) > width {
			continue
		}
		if latest == "" {
			return hint
		}
		if ansi.StringWidth(hint)+ansi.StringWidth(latest)+2 <= width {
			return hint + "  " + latest
		}
	}
	return latest
}

// historyHints offers contextual controls, longest first, so narrow widths
// can fall back without overlapping the Latest action.
func (m model) historyHints() []string {
	disclosure := true
	action := ""
	copyable := false
	if e := m.selected(); e != nil {
		switch e.kind {
		case navGroup:
			if m.groupOpen[e.group.key] {
				action = "Enter collapse"
			} else {
				action = "Enter expand"
			}
		case navTool:
			copyable = e.tool.hasResult
			if m.resultOpen[e.tool.key()] {
				action = "Enter collapse"
			} else {
				action = "Enter expand"
			}
		case navThinking: // reasoning display
			if m.resultOpen[e.think.key] { // reasoning display
				action = "Enter collapse" // reasoning display
			} else { // reasoning display
				action = "Enter expand" // reasoning display
			} // reasoning display
			disclosure = e.group != nil // reasoning display
		case navMessage:
			disclosure = e.msg.disclosable()
			copyable = true
			if disclosure {
				if m.resultOpen[compactionKey(e.msg.seq)] {
					action = "Enter collapse"
				} else {
					action = "Enter expand"
				}
			}
		}
	}
	parts := []string{"↑↓ select"}
	if disclosure {
		parts = append(parts, "←→ fold")
	}
	if action != "" {
		parts = append(parts, action)
	}
	if copyable {
		parts = append(parts, "c copy")
	}
	thinking := ""          // reasoning display
	if m.docHasThinking() { // reasoning display
		if m.showThinking { // reasoning display
			thinking = "t hide thinking" // reasoning display
		} else { // reasoning display
			thinking = "t show thinking" // reasoning display
		} // reasoning display
		parts = append(parts, thinking) // reasoning display
	} // reasoning display
	parts = append(parts, "F6 compact", "F7 model", "Esc draft")
	full := strings.Join(parts, " · ")
	shortParts := []string{"↑↓"}
	if disclosure {
		shortParts = append(shortParts, "←→", "Enter")
	}
	if copyable {
		shortParts = append(shortParts, "c")
	}
	if thinking != "" { // reasoning display
		shortParts = append(shortParts, "t") // reasoning display
	} // reasoning display
	shortParts = append(shortParts, "Esc")
	return []string{full, strings.Join(shortParts, " ")}
}

// docHasThinking reports whether the stored history holds any reasoning this
// toggle could reveal: a standalone span or one folded into a group.
func (m model) docHasThinking() bool { // reasoning display
	if m.doc == nil { // reasoning display
		return false // reasoning display
	} // reasoning display
	for _, b := range m.doc.blocks { // reasoning display
		if b.kind == blockReasoning { // reasoning display
			return true // reasoning display
		} // reasoning display
	} // reasoning display
	for _, g := range m.doc.groups { // reasoning display
		if len(g.thinks) > 0 { // reasoning display
			return true // reasoning display
		} // reasoning display
	} // reasoning display
	return false // reasoning display
} // reasoning display

// sheetRoom is the number of screen rows an open sheet may take: everything
// the fixed chrome and the composer leave, less the one row the history
// viewport always keeps. fitComposer pays the sheet's lines out of this room
// and takes its own room from the sheet's floor, so the two never claim the
// same row. Only a terminal too short to hold the chrome, a one-row composer,
// a one-row viewport and a title cannot fit the sheet at all, and there the
// frame's last row is what the renderer drops.
func (m model) sheetRoom() int {
	termH, composerH := m.termH, m.composerH
	if termH <= 0 {
		termH = defaultTermRows
	}
	if composerH <= 0 {
		composerH = minComposerRows
	}
	return max(1, termH-chromeRows-composerH-1)
}

// sheetFloor is the least room an open sheet needs: its title and one row, the
// lines layout cannot give up without leaving nothing to select. None at all
// once the sheet is closed, so the composer takes the rows back.
func (m model) sheetFloor() int {
	if m.picker == nil && !m.statusOpen {
		return 0
	}
	return sheetFloor
}

// sheetLines is the height the open sheet takes, or none at all when it is
// closed: exactly the rows the history viewport has to give up for the frame to
// still end with the composer and the footer inside the terminal.
func (m model) sheetLines() int {
	if m.statusOpen {
		return len(m.statusRows())
	}
	if m.picker == nil {
		return 0
	}
	return m.picker.layout(m.sheetRoom()).lines()
}

func (m model) statusContent() []string {
	var content []string
	for _, line := range status.Lines(m.state.Integrations)[1:] {
		content = append(content, strings.Split(ansi.Wrap(plain(line), max(1, m.width), ""), "\n")...)
	}
	return content
}

func (m *model) scrollStatus(delta int) {
	m.statusOffset = max(0, min(m.statusOffset+delta, len(m.statusContent())-max(1, m.sheetRoom()-1)))
}

func (m model) statusRows() []string {
	rows := []string{"Integration status · F9/Esc close · ↑↓ scroll"}
	content := m.statusContent()
	room := max(1, m.sheetRoom()-1)
	offset := max(0, min(m.statusOffset, len(content)-room))
	return append(rows, content[offset:min(len(content), offset+room)]...)
}

// pickerRow renders the open model sheet: a header naming the catalog's
// origin and its keys, then a windowed slice of matching rows. Labels are for
// people; the IDs stay the lookup names and always print, the live pair is
// marked current, declared sizes show with unknown named unknown, and an
// unsupported entry says so before it is ever refused. The highlighted row
// uses the same reverse-video selection as history navigation. The window and
// the optional lines come from layout, so what is painted is what fitComposer
// reserved — no row of the sheet, the composer or the footer falls below the
// terminal's last line.
func (m model) pickerRow(width int) string {
	p := m.picker
	if p == nil {
		return ""
	}
	visible := p.visible()
	total := p.rows()
	l := p.layout(m.sheetRoom())
	var b strings.Builder
	title := "Switch model"
	if len(p.choices) == 0 {
		title += " — no catalog configured"
	} else if p.filter != "" {
		title += ` — "` + oneLine(p.filter) + `"`
	}
	keys := "↑/↓ select · type to filter · Enter switch · Esc cancel"
	if p.editing {
		keys = "Enter apply · Esc back"
	} else if p.direct && len(p.choices) == 0 {
		keys = "type a model ID · Enter apply · Esc cancel"
	}
	b.WriteString(composeRow(title, keys, width))
	if l.origin {
		if origin := catalogOrigin(p.choices); origin != "" {
			b.WriteString("\n" + secondary.wrap(ansi.Truncate("catalog: "+origin, width, "…")))
		}
	}
	end := min(total, p.offset+l.rows)
	for i := p.offset; i < end; i++ {
		row := p.rowText(i, visible)
		if i == p.index {
			row = sgrReverse + ansi.Truncate(row, width, "…") + sgrRevEnd
		} else {
			row = ansi.Truncate(row, width, "…")
		}
		b.WriteString("\n" + row)
	}
	if l.noMatch {
		b.WriteString("\n" + secondary.wrap(ansi.Truncate("no matches", width, "…")))
	}
	if more := total - end; l.tail && more > 0 {
		b.WriteString("\n" + secondary.wrap(ansi.Truncate(fmt.Sprintf("… %d more (↓)", more), width, "…")))
	}
	return b.String()
}

// rowText renders one selectable row: a catalog entry's names, IDs, markers
// and declared metadata, or the direct-ID row's own label and entry buffer.
func (p *modelPicker) rowText(i int, visible []harness.ModelChoice) string {
	if p.direct && i == len(visible) {
		if p.editing {
			text := "  direct ID: "
			if p.directID == "" {
				return text + secondary.wrap("type a model ID…")
			}
			return text + p.directID + "▏"
		}
		return "  direct model ID — same connection, not a catalog entry"
	}
	c := visible[i]
	row := "  " + choiceRowLabel(c)
	if c.Current {
		row += "  · current"
	}
	if !c.Supported {
		row += "  · unsupported"
	}
	if detail := choiceDetail(c); detail != "" {
		row += "  " + secondary.wrap(detail)
	}
	return row
}

// choiceRowLabel pairs each display name with its exact ID, so a label never
// replaces the lookup name: "Alpha (alpha) · Acme Gateway (acme)". An
// undeclared label is the ID already, so no parens repeat it.
func choiceRowLabel(c harness.ModelChoice) string {
	model := displayLabel(c.ModelDisplayName, c.Model)
	if c.ModelDisplayName != "" && c.ModelDisplayName != c.Model {
		model += " (" + c.Model + ")"
	}
	if provider := strings.TrimSpace(c.Provider); provider != "" {
		name := displayLabel(c.ProviderDisplayName, provider)
		if c.ProviderDisplayName != "" && c.ProviderDisplayName != provider {
			name += " (" + provider + ")"
		}
		return model + " · " + name
	}
	return model
}

// choiceDetail is the dim metadata tail: the declared context window and
// output capacity with unknown named unknown rather than zero, then any
// declared request defaults.
func choiceDetail(c harness.ModelChoice) string {
	parts := []string{"ctx " + limitText(c.Limits.ContextWindow), "out " + limitText(c.Limits.MaxOutput)}
	if d := defaultsText(c.Defaults); d != "" {
		parts = append(parts, "defaults "+d)
	}
	return strings.Join(parts, " · ")
}

func limitText(n int) string {
	if n <= 0 {
		return "unknown"
	}
	return compactTokens(n)
}

func defaultsText(d harness.ModelDefaults) string {
	var parts []string
	if d.MaxOutput != nil {
		parts = append(parts, "max-out "+compactTokens(*d.MaxOutput))
	}
	if d.CompactReserve > 0 {
		parts = append(parts, "reserve "+compactTokens(d.CompactReserve))
	}
	if d.CompactRecent > 0 {
		parts = append(parts, "recent "+compactTokens(d.CompactRecent))
	}
	if d.CompactOutput > 0 {
		parts = append(parts, "summary "+compactTokens(d.CompactOutput))
	}
	return strings.Join(parts, ", ")
}

// catalogOrigin names the file the catalog was read from. Every entry shares
// one origin, so the sheet shows it once in the header rather than on every
// row; a source that declares none shows nothing rather than a guess.
func catalogOrigin(choices []harness.ModelChoice) string {
	for _, c := range choices {
		o := c.Origin
		if o.Source == "" {
			continue
		}
		path := o.Path
		if path == "" {
			return o.Source
		}
		return o.Source + " " + dirLabel(path)
	}
	return ""
}

// pickerText keeps only printable runes from a key's text, so a control
// combination can never write into the filter or the direct-ID buffer.
func pickerText(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, s)
}

// trimLastRune drops the final rune of s, the sheet's only editing motion.
func trimLastRune(s string) string {
	r := []rune(s)
	if len(r) == 0 {
		return s
	}
	return string(r[:len(r)-1])
}

// sessionTitle is the conversation's native title as one printable line, or
// empty while the conversation is untitled. It comes from the polled state
// snapshot rather than the engine field, so a rename by another client shows up
// on the next refresh and control characters never reach the frame.
func (m model) sessionTitle() string {
	return oneLine(m.state.Session.Title.Value)
}

func (m model) footerRow(width int) string {
	dir := dirLabel(m.engine.Session.Directory)
	branch := ""
	if m.branchOK && m.branch != "" {
		branch = " (" + oneLine(m.branch) + ")"
	}
	pair := m.engine.DisplayPair()
	right := oneLine(displayLabel(pair.ModelDisplayName, pair.Model))
	if provider := strings.TrimSpace(pair.Provider); provider != "" {
		right += " · " + oneLine(displayLabel(pair.ProviderDisplayName, provider))
	}
	if readout := m.contextReadout(); readout != "" {
		right = readout + " · " + right
	}
	if ansi.StringWidth(right) >= width {
		right = ansi.Truncate(right, max(1, width-1), "…")
	}
	leftBudget := width - ansi.StringWidth(right) - 1
	left := ""
	if leftBudget >= 4 {
		// The native conversation title leads the left group when this session
		// has one: it names the conversation, where the path names its
		// location. What the budget cannot hold goes in this order — the branch
		// is given up before the title is, and once the title cannot fit beside
		// even the bare path, the group reverts to exactly what an untitled
		// session shows, down to the truncated path that keeps its deepest
		// component.
		candidates := []string{dir + branch, dir}
		if title := m.sessionTitle(); title != "" {
			candidates = append([]string{title + " · " + dir + branch, title + " · " + dir}, candidates...)
		}
		// TruncateLeft removes the given number of cells from the left; the
		// prefix takes one cell of what remains.
		left = ansi.TruncateLeft(dir, ansi.StringWidth(dir)-leftBudget+1, "…")
		for _, candidate := range candidates {
			if ansi.StringWidth(candidate) <= leftBudget {
				left = candidate
				break
			}
		}
	}
	if left == "" {
		return ansi.Truncate(right, width, "…")
	}
	pad := width - ansi.StringWidth(left) - ansi.StringWidth(right)
	if pad < 1 {
		pad = 1
	}
	return ansi.Truncate(left, leftBudget, "…") + strings.Repeat(" ", pad) + right
}

// displayLabel prefers a catalog label and falls back to the ID the session
// stores, so a definition that declares no display name prints as it always did.
// A whitespace-only label is no label: nothing readable can come of it.
func displayLabel(display, id string) string {
	if display = strings.TrimSpace(display); display != "" {
		return display
	}
	return id
}

func dirLabel(dir string) string {
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		if dir == home {
			return "~"
		}
		if strings.HasPrefix(dir, home+string(os.PathSeparator)) {
			return "~" + dir[len(home):]
		}
	}
	return dir
}

type branchResult struct {
	branch string
	ok     bool
}

func gitBranch(dir string) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		out, err := exec.CommandContext(ctx, "git", "-C", dir, "rev-parse", "--abbrev-ref", "HEAD").Output()
		if err != nil {
			return branchResult{}
		}
		branch := strings.TrimSpace(string(out))
		if branch == "HEAD" {
			branch = "detached"
		}
		return branchResult{branch: branch, ok: branch != ""}
	}
}

// copyVisible resolves against current rows and viewport geometry rather than
// caching a hovered identity across scrolling, resizing or document rebuilds.
func (m model) copyVisible(hit *copyHit) bool {
	if m.focus == focusHistory {
		if n := m.selected(); n != nil && ((hit.msg != nil && n.msg == hit.msg) || (hit.tool != nil && n.tool == hit.tool)) {
			return true
		}
	}
	if !m.havePointer || m.pointerX < 0 || m.pointerX >= m.width || m.pointerY < 0 || m.pointerY >= m.view.Height() {
		return false
	}
	row := m.view.YOffset() + m.pointerY
	if row < 0 || row >= len(m.rows) {
		return false
	}
	if hit.tool != nil {
		return m.rows[row].ref.tool == hit.tool
	}
	for _, n := range m.nav {
		if n.msg == hit.msg && row >= n.row && row <= n.rowEnd {
			return true
		}
	}
	return false
}

func (m model) View() tea.View {
	w := max(1, m.width)
	sep := divider.wrap(strings.Repeat("─", w))
	composer := strings.TrimSuffix(m.draft.View(), "\n")
	// Paint only the reserved gutter, leaving cached content, wrapping and
	// scroll geometry identical whether an affordance is visible or not.
	lines := strings.Split(m.view.View(), "\n")
	for y := range lines {
		row := m.view.YOffset() + y
		if row >= len(m.rows) {
			break
		}
		if hit := m.rows[row].ref.copy; hit != nil && m.copyVisible(hit) {
			hint := copyHint()
			if m.havePointer && m.pointerY == y && m.pointerX > hit.x0 && m.pointerX < hit.x1 {
				hint = " " + secondary.wrap("\x1b[4mcopy\x1b[24m")
			}
			if m.focus == focusHistory {
				if n := m.selected(); n != nil && row >= n.row && row <= n.rowEnd {
					hint = sgrReverse + hint + sgrRevEnd
				}
			}
			lines[y] = ansi.Cut(lines[y], 0, hit.x0) + hint
		}
	}
	status := m.statusRow(w)
	body := strings.Join(lines, "\n") + "\n" + status + "\n"
	if sheet := m.pickerRow(w); sheet != "" {
		body += sheet + "\n"
	}
	if m.statusOpen {
		for _, row := range m.statusRows() {
			body += ansi.Truncate(row, w, "") + "\n"
		}
	}
	v := tea.NewView(body + sep + "\n" + composer + "\n" + secondary.wrap(m.footerRow(w)))
	v.AltScreen = true
	v.MouseMode = tea.MouseModeAllMotion
	// A named conversation labels the window that shows it: tabs, panes and
	// window menus read the title the owner was given. An untitled session
	// writes nothing here, so the terminal keeps the title it chose. Bubble Tea
	// clears a title it set when the program exits, and RunApplication then
	// restores the title the terminal had before.
	if title := m.sessionTitle(); title != "" {
		v.WindowTitle = title
	}
	return v
}

// External content must not be allowed to issue terminal control sequences.
func plain(s string) string {
	return strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' || !unicode.IsControl(r) {
			return r
		}
		return -1
	}, ansi.Strip(s))
}

const (
	// chromeRows are the status row, composer separator and footer; the
	// conversation viewport gets everything above them.
	chromeRows      = 3
	maxComposerRows = 5
	composerGutter  = 2 // "❯ " / continuation prompt width

	// defaultTermRows is the frame assumed before the first window size
	// arrives, with the one-row composer it assumes in place of a settled
	// height. sheetRoom and fitComposer both fall back to them so an early
	// render reserves the rows a real terminal would.
	defaultTermRows = 24
	minComposerRows = 1

	// sheetFloor is the shortest sheet that is still a sheet: a title row and
	// one selectable row. See model.sheetFloor.
	sheetFloor = 2

	// assistantMarker labels assistant prose and partial answers in the
	// history gutter.
	assistantMarker = "◈ "

	// runTimingMarker labels a run's recorded timing row in the history
	// gutter. No glyph is wanted, so the label is the two-space gutter
	// itself: the row aligns with the marked sections while reading as
	// plain indented text, and a future glyph can take its place without
	// touching the render path.
	runTimingMarker = "  "
)

// fitComposer sizes the draft display between one and five rows based on its
// wrapped content and the space left by the chrome rows, then resizes the
// history viewport to match. It never limits draft length.
func (m *model) fitComposer() {
	wasY := m.view.YOffset()
	if m.termH <= 0 {
		m.termH = defaultTermRows
	}
	if m.composerH <= 0 {
		m.composerH = minComposerRows
	}
	rows := draftVisualRows(m.draft.Value(), max(1, m.width-composerGutter))
	// Leave at least one row for the history viewport, and the rows an open
	// sheet cannot give up: while the sheet is up the draft takes no
	// keystrokes, so an inert multi-line draft must not starve it.
	room := max(1, m.termH-chromeRows-1-m.sheetFloor())
	h := min(maxComposerRows, min(rows, room))
	h = max(1, h)
	if h != m.composerH {
		m.composerH = h
	}
	m.draft.SetHeight(h)
	m.draft.SetWidth(m.width)
	m.view.SetWidth(m.width)
	// An open sheet is painted between the status row and the composer, so it
	// takes its rows out of the viewport. A frame one line taller than the
	// terminal is clipped at the terminal's last row, which would drop the
	// sheet's own lowest rows and the composer and footer that follow them.
	m.view.SetHeight(max(1, m.termH-chromeRows-h-m.sheetLines()))
	// Resizing the history viewport must not be mistaken for a scroll: a
	// following view stays at the bottom, a reading view keeps its offset.
	if m.follow {
		m.view.GotoBottom()
	} else {
		m.view.SetYOffset(wasY)
	}
	// When the whole draft fits, the editor's internal viewport must sit at
	// the top: growth can leave it scrolled to the cursor's old line, hiding
	// earlier rows. Wheel-ups clamp at the top and are no-ops while blurred.
	if rows <= h {
		for i := 0; i <= rows; i++ {
			var cmd tea.Cmd
			m.draft, cmd = m.draft.Update(tea.MouseWheelMsg{Button: tea.MouseWheelUp})
			_ = cmd
		}
	}
}

// jumpToLatest scrolls history to the bottom and resumes following. The
// draft and keyboard focus are untouched.
func (m *model) jumpToLatest() {
	m.view.GotoBottom()
	m.follow = true
}

// latestHit reports whether a status-row click landed on the ↓ Latest label.
// The label is the rightmost element of the status row.
func (m *model) latestHit(x int) bool {
	if m.view.AtBottom() {
		return false
	}
	const label = "\u2193 Latest"
	lw := ansi.StringWidth(label)
	if x < m.width-lw || x >= m.width {
		return false
	}
	// If the status row overflowed, the label may have been truncated away.
	return ansi.StringWidth(m.statusRight(m.width)) <= m.width
}

// draftVisualRows counts the wrapped display rows the draft occupies, using
// the same word-wrap algorithm as the editor so growth matches rendering.
func draftVisualRows(text string, width int) int {
	total := 0
	for _, ln := range strings.Split(text, "\n") {
		total += len(wrapRunes([]rune(ln), max(1, width)))
	}
	return max(1, total)
}

// wrapRunes mirrors the word wrap inside bubbles' textarea (pinned v2.2.1)
// closely enough to count display rows; keep it in sync with that version.
func wrapRunes(runes []rune, width int) [][]rune {
	var (
		lines  = [][]rune{{}}
		word   = []rune{}
		row    int
		spaces int
	)
	for _, r := range runes {
		if unicode.IsSpace(r) {
			spaces++
		} else {
			word = append(word, r)
		}
		if spaces > 0 {
			if uniseg.StringWidth(string(lines[row]))+uniseg.StringWidth(string(word))+spaces > width {
				row++
				lines = append(lines, []rune{})
				lines[row] = append(lines[row], word...)
				lines[row] = append(lines[row], repeatSpaces(spaces)...)
				spaces = 0
				word = nil
			} else {
				lines[row] = append(lines[row], word...)
				lines[row] = append(lines[row], repeatSpaces(spaces)...)
				spaces = 0
				word = nil
			}
		} else {
			lastCharLen := rw.RuneWidth(word[len(word)-1])
			if uniseg.StringWidth(string(word))+lastCharLen > width {
				if len(lines[row]) > 0 {
					row++
					lines = append(lines, []rune{})
				}
				lines[row] = append(lines[row], word...)
				word = nil
			}
		}
	}
	if uniseg.StringWidth(string(lines[row]))+uniseg.StringWidth(string(word))+spaces >= width {
		lines = append(lines, []rune{})
		lines[row+1] = append(lines[row+1], word...)
		spaces++
		lines[row+1] = append(lines[row+1], repeatSpaces(spaces)...)
	} else {
		lines[row] = append(lines[row], word...)
		spaces++
		lines[row] = append(lines[row], repeatSpaces(spaces)...)
	}
	return lines
}

func repeatSpaces(n int) []rune {
	return []rune(strings.Repeat(string(' '), n))
}

// blendStyle mixes fgShare:1-fgShare of the terminal foreground and
// background into a 24-bit color, expressed as an SGR truecolor span.
func blendStyle(fg, bg [3]int, fgNum, bgNum int) dimStyle {
	ch := func(i int) int {
		return (fg[i]*fgNum + bg[i]*bgNum + (fgNum+bgNum)/2) / (fgNum + bgNum)
	}
	return newDimStyle(fmt.Sprintf("\x1b[38;2;%d;%d;%dm", ch(0), ch(1), ch(2)), sgrFgEnd)
}

// luminance approximates perceived brightness for a dark/light classification.
func luminance(c [3]int) float64 {
	return (0.2126*float64(c[0]) + 0.7152*float64(c[1]) + 0.0722*float64(c[2])) / 255
}

// colorRGB converts a framework color reply to 8-bit RGB channels. Nil or
// otherwise unusable replies report false so styling keeps its fallback.
func colorRGB(c color.Color) ([3]int, bool) {
	var rgb [3]int
	if c == nil {
		return rgb, false
	}
	r, g, b, _ := c.RGBA()
	rgb[0], rgb[1], rgb[2] = int(r>>8), int(g>>8), int(b>>8)
	return rgb, true
}

// applyTermColors upgrades the secondary and divider styles to truecolor
// blends once the terminal reports a truecolor profile and both default
// colors are known. Missing, invalid or late replies leave the ANSI faint
// fallback in place; they never block input or become draft text.
func (m *model) applyTermColors() {
	if m.profile != colorprofile.TrueColor || !m.haveFG || !m.haveBG {
		return
	}
	// Secondary text: 60% foreground + 40% background.
	// Divider: 40% foreground + 60% background.
	secondary = blendStyle(m.termFG, m.termBG, 3, 2)
	divider = blendStyle(m.termFG, m.termBG, 2, 3)
	m.contentDirty = true
	m.refresh()
}
