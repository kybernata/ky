package tui

import (
	"encoding/json"
	"fmt"
	"image/color"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"charm.land/bubbles/v2/viewport"
	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/colorprofile"
	"github.com/charmbracelet/x/ansi"

	"github.com/kybernata/ky/config"
	"github.com/kybernata/ky/internal/harness"
	"github.com/kybernata/ky/internal/skills"
)

func TestPeerSkillInvocationRetainsAttributionOnReopen(t *testing.T) {
	for _, name := range []string{"inspecting", "missing"} {
		t.Run(name, func(t *testing.T) {
			workspace, directory := t.TempDir(), t.TempDir()
			skillDir := filepath.Join(workspace, "inspecting")
			if err := os.Mkdir(skillDir, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte("---\nname: inspecting\ndescription: Inspects a fixture.\n---\nPRIVATE_SKILL_BODY\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			store, err := harness.OpenStore(directory, false)
			if err != nil {
				t.Fatal(err)
			}
			session, err := store.Create(workspace, "fixture")
			if err != nil {
				t.Fatal(err)
			}
			provider := harness.Provider{BaseURL: "https://fixture.invalid", Model: "fixture", Client: &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("data: {\"choices\":[{\"delta\":{\"content\":\"Observed the peer request.\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")), Header: http.Header{"Content-Type": {"text/event-stream"}}}, nil
			})}}
			engine, err := harness.NewEngine(store, provider, session)
			if err != nil {
				t.Fatal(err)
			}
			defer func() {
				_ = engine.Close()
				_ = store.Close()
			}()
			engine.Skills = skills.Discover(config.SkillsConfig{Enabled: true, Sources: map[string]config.SkillSourceConfig{"fixture": {Enabled: true, Path: workspace}}}, workspace, nil)
			text := "/skill:" + name + " inspect the fixture"
			if _, err := engine.Execute(harness.Command{Caller: "ky:peer-review", ID: "peer-skill", Target: engine.Target, Kind: "message", Text: text, Source: &harness.Source{Kind: "ky_agent", Target: harness.Target{Store: "peer-store", Conversation: "peer-chat", Execution: "peer-execution"}}}); err != nil {
				t.Fatal(err)
			}
			deadline := time.Now().Add(5 * time.Second)
			for engine.State().Active && time.Now().Before(deadline) {
				time.Sleep(time.Millisecond)
			}
			if state := engine.State(); state.Active || state.LastError != "" {
				t.Fatalf("peer invocation did not settle: %+v", state)
			}
			for _, phase := range []string{"observed", "reopened"} {
				if phase == "reopened" {
					if err := engine.Close(); err != nil {
						t.Fatal(err)
					}
					if err := store.Close(); err != nil {
						t.Fatal(err)
					}
					store, err = harness.OpenStore(directory, false)
					if err != nil {
						t.Fatal(err)
					}
					engine, err = harness.NewEngine(store, provider, session)
					if err != nil {
						t.Fatal(err)
					}
				}
				m := model{engine: engine, draft: newDraft(true), view: viewport.New(viewport.WithWidth(120), viewport.WithHeight(20)), width: 120, termH: 30, follow: true}
				m.refresh()
				view := ansi.Strip(m.View().Content)
				if !strings.Contains(view, "peer message · ky:peer-review") || !strings.Contains(view, text) {
					t.Errorf("%s lost peer attribution or original invocation:\n%s", phase, view)
				}
				for _, private := range []string{harness.PeerEnvelopePrefix, "peer-execution", "PRIVATE_SKILL_BODY", "skill_expansion"} {
					if strings.Contains(view, private) {
						t.Errorf("%s leaked %q into peer history:\n%s", phase, private, view)
					}
				}
			}
		})
	}
}

func TestProviderFooterWithoutResumeMessage(t *testing.T) {
	s, err := harness.OpenStore(t.TempDir(), false)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	session, err := s.Create(t.TempDir(), "selected-model")
	if err != nil {
		t.Fatal(err)
	}
	e, err := harness.NewEngine(s, harness.Provider{}, session)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = e.Close() }()
	e.Executable = "/opt/bin/custom-xyl"
	m := model{engine: e, draft: newDraft(true), view: viewport.New(viewport.WithWidth(160), viewport.WithHeight(20)), width: 160, termH: 30, follow: true}
	m.refresh()
	if got := ansi.Strip(m.View().Content); strings.Contains(got, "Resume:") || strings.Contains(got, "--resume") || strings.Contains(got, "F6 compact") {
		t.Fatalf("lifecycle diagnostics or compact hint leaked into the TUI: %s", got)
	}
	for _, provider := range []string{"", "   ", "acme-provider"} {
		e.Session.Provider = provider
		want := "selected-model"
		if strings.TrimSpace(provider) != "" {
			want += " · acme-provider"
		}
		if got := ansi.Strip(m.footerRow(160)); !strings.HasSuffix(got, want) {
			t.Fatalf("provider %q footer = %q; want suffix %q", provider, got, want)
		}
		if got := ansi.StringWidth(m.footerRow(28)); got > 28 {
			t.Fatalf("narrow footer overflowed: %d", got)
		}
	}
}

func TestFooterPrefersCatalogDisplayNames(t *testing.T) {
	s, err := harness.OpenStore(t.TempDir(), false)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	session, err := s.Create(t.TempDir(), "selected-model")
	if err != nil {
		t.Fatal(err)
	}
	e, err := harness.NewEngine(s, harness.Provider{}, session)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = e.Close() }()
	e.Session.Provider = "acme-provider"
	m := model{engine: e, draft: newDraft(true), view: viewport.New(viewport.WithWidth(160), viewport.WithHeight(20)), width: 160, termH: 30, follow: true}
	m.refresh()
	e.Provider.ModelDisplayName, e.Provider.DisplayName = "Selected Model", "Acme Gateway"
	if got := ansi.Strip(m.footerRow(160)); !strings.HasSuffix(got, "Selected Model · Acme Gateway") {
		t.Fatalf("footer ignored catalog labels: %q", got)
	}
	if got := ansi.StringWidth(m.footerRow(24)); got > 24 {
		t.Fatalf("narrow footer with labels overflowed: %d", got)
	}
	// Whitespace is no label, and no label is the ID the session stores.
	e.Provider.ModelDisplayName, e.Provider.DisplayName = "   ", ""
	if got := ansi.Strip(m.footerRow(160)); !strings.HasSuffix(got, "selected-model · acme-provider") {
		t.Fatalf("footer did not fall back to the IDs: %q", got)
	}
}

// TestNativeTitleLeadsFooterAndWindow pins the two surfaces one native rename
// reaches. The polled state, not the engine field, is what the frontend reads,
// so a rename by another client appears without the TUI owning metadata. An
// untitled conversation claims neither surface.
func TestNativeTitleLeadsFooterAndWindow(t *testing.T) {
	// The footer shows the session path relative to HOME. Rooting HOME at the
	// temp directory keeps the path short however long TMPDIR is, so the
	// 160-column cases measure the title rather than the environment.
	t.Setenv("HOME", os.TempDir())
	store, err := harness.OpenStore(t.TempDir(), false)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	session, err := store.Create(t.TempDir(), "selected-model")
	if err != nil {
		t.Fatal(err)
	}
	e, err := harness.NewEngine(store, harness.Provider{}, session)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = e.Close() }()
	m := model{engine: e, draft: newDraft(true), view: viewport.New(viewport.WithWidth(160), viewport.WithHeight(20)), width: 160, termH: 30, follow: true}
	m.refresh()
	if got := ansi.Strip(m.footerRow(160)); strings.Contains(got, "·") {
		t.Fatalf("untitled footer carries a title: %q", got)
	}
	if got := m.View().WindowTitle; got != "" {
		t.Fatalf("untitled session set the terminal window title: %q", got)
	}
	if _, err := e.SetTitle(harness.TitleCommand{Caller: "test", ID: "name", Target: e.Target, Title: "Rename the renderer", ExpectedRevision: e.State().Session.Title.Revision}); err != nil {
		t.Fatal(err)
	}
	m.refresh()
	if got := ansi.Strip(m.footerRow(160)); !strings.HasPrefix(got, "Rename the renderer · ") {
		t.Fatalf("footer ignored the rename: %q", got)
	}
	if got := m.View().WindowTitle; got != "Rename the renderer" {
		t.Fatalf("rename left the terminal window title: %q", got)
	}
	// Budget gives the title back before it hides where the session works.
	if got := ansi.Strip(m.footerRow(30)); strings.Contains(got, "Rename") {
		t.Fatalf("narrow footer kept the title over the path: %q", got)
	}
	if got := ansi.StringWidth(m.footerRow(30)); got > 30 {
		t.Fatalf("narrow footer with a title overflowed: %d", got)
	}
	// Widths relative to the path pin the documented order: a frame that holds
	// the path but not the title keeps the whole path, and the branch is given
	// up before the title.
	// A frame of right+N columns leaves the left group exactly N cells.
	dir := dirLabel(e.Session.Directory)
	lead := "Rename the renderer · " + dir
	right := ansi.StringWidth(strings.TrimLeft(strings.TrimPrefix(ansi.Strip(m.footerRow(160)), lead), " ")) + 1
	if got := ansi.Strip(m.footerRow(right + ansi.StringWidth(dir))); !strings.HasPrefix(got, dir+" ") {
		t.Fatalf("narrow footer did not keep the whole path: %q", got)
	}
	m.branchOK, m.branch = true, "main"
	if got := ansi.Strip(m.footerRow(right + ansi.StringWidth(lead))); !strings.HasPrefix(got, lead+" ") || strings.Contains(got, "(main)") {
		t.Fatalf("branch was not given up before the title: %q", got)
	}
	// The deepest path component survives truncation.
	if got := ansi.Strip(m.footerRow(right + 8)); !strings.Contains(got, filepath.Base(e.Session.Directory)+" ") {
		t.Fatalf("truncated footer lost the deepest path component: %q", got)
	}
}

func TestHistoryWheelPreservesDraftAndFollow(t *testing.T) {
	store, err := harness.OpenStore(t.TempDir(), true)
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
	appendOutput := func(text string) {
		t.Helper()
		if err := store.Append(session.ID, "fixture", "message", harness.Message{Role: "assistant", Content: text}); err != nil {
			t.Fatal(err)
		}
	}
	var history strings.Builder
	for i := 1; i <= 60; i++ {
		fmt.Fprintf(&history, "HISTORY-%03d\n", i)
	}
	appendOutput(history.String())
	draft := newDraft(true)
	draft.SetValue("UNSENT DRAFT")
	m := model{engine: engine, draft: draft, view: viewport.New(viewport.WithWidth(80), viewport.WithHeight(8)), width: 80, follow: true}
	update := func(msg tea.Msg) {
		t.Helper()
		next, _ := m.Update(msg)
		m = next.(model)
	}
	update(tea.WindowSizeMsg{Width: 80, Height: 15})
	if !strings.Contains(m.View().Content, "HISTORY-060") {
		t.Fatal("initial view did not follow bottom")
	}
	wheel := func(button tea.MouseButton) {
		update(tea.MouseWheelMsg{Button: button, X: 5, Y: 3})
	}
	for range 4 {
		wheel(tea.MouseWheelUp)
	}
	older := m.View().Content
	if strings.Contains(older, "HISTORY-060") || !strings.Contains(older, "UNSENT DRAFT") {
		t.Fatal("wheel up did not show older history with intact draft")
	}
	appendOutput("NEW OUTPUT WHILE READING")
	update(tick{})
	if m.View().Content != older {
		t.Fatal("new output snapped older history to bottom")
	}
	for range 30 {
		wheel(tea.MouseWheelDown)
	}
	if !strings.Contains(m.View().Content, "NEW OUTPUT WHILE READING") {
		t.Fatal("wheel down did not reach bottom")
	}
	appendOutput("FOLLOWED OUTPUT")
	update(tick{})
	if !strings.Contains(m.View().Content, "FOLLOWED OUTPUT") {
		t.Fatal("reaching bottom did not resume follow")
	}
	for _, msg := range []tea.Msg{
		tea.MouseReleaseMsg{Button: tea.MouseWheelUp},
		tea.MouseClickMsg{Button: tea.MouseLeft},
		tea.MouseMotionMsg{Button: tea.MouseLeft},
	} {
		before := m.View().Content
		update(msg)
		if m.View().Content != before {
			t.Fatal("non-wheel event changed history or draft")
		}
	}
	update(tea.KeyPressMsg{Code: tea.KeyPgUp})
	keyboardOlder := m.View().Content
	appendOutput("OUTPUT AFTER PAGE UP")
	update(tick{})
	if m.View().Content != keyboardOlder {
		t.Fatal("keyboard scroll no longer pauses follow")
	}
	for range 30 {
		update(tea.KeyPressMsg{Code: tea.KeyPgDown})
	}
	if !strings.Contains(m.View().Content, "OUTPUT AFTER PAGE UP") {
		t.Fatal("keyboard scrolling no longer reaches bottom")
	}
	update(tea.KeyPressMsg{Text: "!", Code: '!'})
	if !strings.Contains(m.View().Content, "UNSENT DRAFT!") {
		t.Fatal("mouse scrolling lost draft text or editor focus")
	}
}

func fixtureCall(id, name, args string) harness.ToolCall {
	c := harness.ToolCall{ID: id, Type: "function"}
	c.Function.Name, c.Function.Arguments = name, args
	return c
}

func appendFixture(t *testing.T, store *harness.Store, session, run, kind string, data any) {
	t.Helper()
	if err := store.Append(session, run, kind, data); err != nil {
		t.Fatal(err)
	}
}

// TestGroupsDisclosureSelectionMouseAndPeer exercises the accepted nested
// disclosure model end to end against stored records: collapsed summaries with
// structured marks, independent result expansion, remembered choices, history
// keyboard navigation, mouse toggling without focus theft, peer unwrapping,
// non-tool failure notices, and draft preservation.
func TestGroupsDisclosureSelectionMouseAndPeer(t *testing.T) {
	store, err := harness.OpenStore(t.TempDir(), true)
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
	sid := session.ID

	appendFixture(t, store, sid, "run-a", "message", harness.Message{Role: "user", Content: "Explain history scrolling, then run its tests."})
	readA := fixtureCall("c-read-a", "read", `{"path":"internal/tui/tui.go"}`)
	bash := fixtureCall("c-bash", "bash", `{"command":"go test ./internal/tui"}`)
	readB := fixtureCall("c-read-b", "read", `{"path":"internal/tui/tui_test.go"}`)
	appendFixture(t, store, sid, "run-a", "message", harness.Message{Role: "assistant", ToolCalls: []harness.ToolCall{readA, bash, readB}})
	appendFixture(t, store, sid, "run-a", "tool_start", readA)
	appendFixture(t, store, sid, "run-a", "message", harness.Message{Role: "tool", ToolCallID: "c-read-a", Content: "package tui"})
	appendFixture(t, store, sid, "run-a", "tool_outcome", harness.ToolOutcome{CallID: "c-read-a", Outcome: "success"})
	appendFixture(t, store, sid, "run-a", "tool_start", bash)
	appendFixture(t, store, sid, "run-a", "message", harness.Message{Role: "tool", ToolCallID: "c-bash", Content: "FAIL: history-scroll assertion failed\nTool error: exit status 1"})
	appendFixture(t, store, sid, "run-a", "tool_outcome", harness.ToolOutcome{CallID: "c-bash", Outcome: "error"})
	appendFixture(t, store, sid, "run-a", "tool_start", readB) // interrupted: no result, no outcome
	appendFixture(t, store, sid, "run-a", "message", harness.Message{Role: "assistant", Content: "The command failed. I have not confirmed the scrolling behavior."})

	writeC := fixtureCall("c-write", "write", `{"path":"note.txt","content":"x"}`)
	editC := fixtureCall("c-edit", "edit", `{"path":"note.txt","old":"x","new":"y"}`)
	appendFixture(t, store, sid, "run-a", "message", harness.Message{Role: "assistant", ToolCalls: []harness.ToolCall{writeC, editC}})
	appendFixture(t, store, sid, "run-a", "tool_start", writeC)
	appendFixture(t, store, sid, "run-a", "message", harness.Message{Role: "tool", ToolCallID: "c-write", Content: "wrote note.txt"})
	appendFixture(t, store, sid, "run-a", "tool_outcome", harness.ToolOutcome{CallID: "c-write", Outcome: "success"})
	appendFixture(t, store, sid, "run-a", "tool_start", editC)
	appendFixture(t, store, sid, "run-a", "message", harness.Message{Role: "tool", ToolCallID: "c-edit", Content: "edited note.txt"}) // old record shape: no outcome
	appendFixture(t, store, sid, "run-a", "message", harness.Message{Role: "assistant", Content: "Final answer: scrolling stays unconfirmed."})

	peer := harness.Command{Caller: "ky:peer", ID: "p1", Target: engine.Target, Kind: "message", Text: "peer says hi"}
	env, _ := json.Marshal(peer)
	appendFixture(t, store, sid, "run-p", "message", harness.Message{Role: "user", Content: harness.PeerEnvelopePrefix + string(env) + "\n\npeer says hi"})
	appendFixture(t, store, sid, "run-p", "incoming_message", peer)
	appendFixture(t, store, sid, "run-f", "run", map[string]any{"state": "failed_or_interrupted", "error": "provider HTTP 500"})

	draft := newDraft(true)
	draft.SetValue("UNSENT DRAFT")
	m := model{engine: engine, draft: draft, view: viewport.New(viewport.WithWidth(80), viewport.WithHeight(10)), width: 80, follow: true, groupOpen: map[string]bool{}, resultOpen: map[string]bool{}}
	update := func(msg tea.Msg) {
		t.Helper()
		next, _ := m.Update(msg)
		m = next.(model)
	}
	update(tea.WindowSizeMsg{Width: 80, Height: 24})

	// Text assertions run on the stripped view; styling is checked separately.
	viewText := func() string { return ansi.Strip(m.View().Content) }
	view := viewText()
	for _, want := range []string{
		"❯ Explain history scrolling",
		"✓ 1 read · × 1 bash command failed · ? 1 read unresolved",
		"The command failed. I have not confirmed the scrolling behavior.",
		"✓ 1 write · ? 1 edit unresolved",
		"Final answer: scrolling stays unconfirmed.",
		"peer message",
		"peer says hi",
		"run error: provider HTTP 500",
		"synthetic",
	} {
		if !strings.Contains(view, want) {
			t.Fatalf("initial view missing %q:\n%s", want, view)
		}
	}
	for _, unwanted := range []string{"internal/tui/tui.go", "FAIL: history-scroll", "Peer message (content", "\"Target\"", "↑↓ select"} {
		if strings.Contains(view, unwanted) {
			t.Fatalf("initial view leaked %q:\n%s", unwanted, view)
		}
	}
	order := []string{"✓ 1 read", "The command failed", "✓ 1 write", "Final answer", "peer message", "run error:"}
	last := -1
	for _, marker := range order {
		at := strings.Index(view, marker)
		if at < 0 || at < last {
			t.Fatalf("conversation order broken at %q:\n%s", marker, view)
		}
		last = at
	}

	// History focus selects the newest navigation target — the peer
	// message, which follows the last group in conversation order — and
	// shows the hint.
	update(tea.KeyPressMsg{Code: tea.KeyTab})
	if !strings.Contains(viewText(), "↑↓ select · c copy · F6 compact · F7 model · Esc draft") || !strings.Contains(m.View().Content, sgrRevEnd) {
		t.Fatal("history focus did not select a row with hint")
	}
	if e := m.nav[len(m.nav)-1]; m.selKey != e.key() {
		t.Fatalf("first history entry selected %q, want newest target %q", m.selKey, e.key())
	}

	// Enter while history has focus must not submit the draft.
	before, err := store.History(sid)
	if err != nil {
		t.Fatal(err)
	}
	update(tea.KeyPressMsg{Code: tea.KeyEnter})
	time.Sleep(120 * time.Millisecond)
	after, err := store.History(sid)
	if err != nil {
		t.Fatal(err)
	}
	if len(after) != len(before) || m.draft.Value() != "UNSENT DRAFT" || m.focus != focusHistory {
		t.Fatal("Enter in history submitted, edited, or left history focus")
	}

	// Navigate to the first group and open it. Completed messages are
	// navigation targets too, so walk up until its header is selected.
	for i := 0; i < len(m.nav) && m.selKey != m.doc.groups[0].key; i++ {
		update(tea.KeyPressMsg{Code: tea.KeyUp})
	}
	if m.selKey != m.doc.groups[0].key {
		t.Fatalf("could not reach first group, selected %q", m.selKey)
	}
	g1 := m.doc.groups[0]
	update(tea.KeyPressMsg{Code: tea.KeyRight})
	view = viewText()
	for _, want := range []string{"read · internal/tui/tui.go", "bash · go test ./internal/tui", "read · internal/tui/tui_test.go"} {
		if !strings.Contains(view, want) {
			t.Fatalf("open group missing row %q:\n%s", want, view)
		}
	}
	for _, unwanted := range []string{"package tui", "FAIL: history-scroll"} {
		if strings.Contains(view, unwanted) {
			t.Fatalf("open group leaked collapsed result %q", unwanted)
		}
	}

	// Select the first tool row and expand only its result.
	update(tea.KeyPressMsg{Code: tea.KeyDown})
	update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if !strings.Contains(viewText(), "package tui") {
		t.Fatal("tool row Enter did not expand its result")
	}
	// Left collapses the open result; Right reopens it.
	update(tea.KeyPressMsg{Code: tea.KeyLeft})
	if strings.Contains(viewText(), "package tui") {
		t.Fatal("Left did not collapse the result")
	}
	update(tea.KeyPressMsg{Code: tea.KeyRight})
	if !strings.Contains(viewText(), "package tui") {
		t.Fatal("Right did not reopen the remembered result")
	}

	// Expand the failed bash result; its detail appears once, inside the
	// group, with no standalone error banner.
	update(tea.KeyPressMsg{Code: tea.KeyDown})
	update(tea.KeyPressMsg{Code: tea.KeyEnter})
	view = viewText()
	if !strings.Contains(view, "FAIL: history-scroll assertion failed") || !strings.Contains(view, "Tool error: exit status 1") {
		t.Fatal("failed tool result did not expand")
	}
	if n := strings.Count(view, "Tool error"); n != 1 {
		t.Fatalf("grouped tool failure duplicated %d times", n)
	}

	// Collapse and reopen the group: child result choices are remembered.
	update(tea.KeyPressMsg{Code: tea.KeyUp})
	update(tea.KeyPressMsg{Code: tea.KeyUp})
	update(tea.KeyPressMsg{Code: tea.KeyLeft})
	view = viewText()
	if strings.Contains(view, "read · internal/tui") || strings.Contains(view, "package tui") {
		t.Fatal("collapsed group still shows tool rows")
	}
	update(tea.KeyPressMsg{Code: tea.KeyRight})
	view = viewText()
	if !strings.Contains(view, "read · internal/tui/tui.go") || !strings.Contains(view, "package tui") {
		t.Fatal("reopened group lost rows or remembered result expansion")
	}

	// Escape returns to the untouched composer draft.
	update(tea.KeyPressMsg{Code: tea.KeyEsc})
	if m.focus != focusComposer || m.draft.Value() != "UNSENT DRAFT" || strings.Contains(viewText(), "↑↓ select") {
		t.Fatal("Escape did not restore composer focus and draft")
	}

	// Collapse the group via keyboard, return to the composer, then verify a
	// mouse click reopens it without stealing focus.
	update(tea.KeyPressMsg{Code: tea.KeyTab})
	update(tea.KeyPressMsg{Code: tea.KeyLeft})
	if strings.Contains(viewText(), "read · internal/tui") {
		t.Fatal("keyboard collapse did not hide tool rows")
	}
	update(tea.KeyPressMsg{Code: tea.KeyEsc})
	row := -1
	for i, vr := range m.rows {
		if vr.ref.zone == zoneGroupHeader && vr.ref.group == g1 {
			row = i
			break
		}
	}
	if row < 0 {
		t.Fatal("group header row not found for click")
	}
	screenY := row - m.view.YOffset()
	if screenY < 0 || screenY >= m.view.Height() {
		t.Fatalf("group header not clickable at screen row %d (height %d)", screenY, m.view.Height())
	}
	update(tea.MouseClickMsg{Button: tea.MouseLeft, X: 3, Y: screenY})
	if !strings.Contains(viewText(), "read · internal/tui/tui.go") {
		t.Fatal("mouse click did not toggle the group")
	}
	if m.focus != focusComposer || strings.Contains(viewText(), "↑↓ select") {
		t.Fatal("mouse toggle stole composer focus")
	}
	// Typing still reaches the preserved draft.
	update(tea.KeyPressMsg{Text: "!", Code: '!'})
	if !strings.Contains(viewText(), "UNSENT DRAFT!") {
		t.Fatal("composer draft lost after history and mouse interaction")
	}
}

func newFixtureModel(t *testing.T) (*harness.Store, *harness.Engine, *model, func(tea.Msg)) {
	t.Helper()
	store, err := harness.OpenStore(t.TempDir(), true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	session, err := store.Create(t.TempDir(), "synthetic")
	if err != nil {
		t.Fatal(err)
	}
	engine, err := harness.NewEngine(store, harness.Provider{}, session)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = engine.Close() })
	draft := newDraft(true)
	m := &model{engine: engine, draft: draft, view: viewport.New(viewport.WithWidth(80), viewport.WithHeight(10)), width: 80, follow: true, groupOpen: map[string]bool{}, resultOpen: map[string]bool{}}
	update := func(msg tea.Msg) {
		t.Helper()
		next, _ := m.Update(msg)
		*m = next.(model)
	}
	update(tea.WindowSizeMsg{Width: 80, Height: 24})
	return store, engine, m, update
}

// Consecutive tool-only assistant messages must share one group; only visible
// prose ends it.
func TestToolOnlyAssistantMessagesShareOneGroup(t *testing.T) {
	store, _, m, update := newFixtureModel(t)
	sid := m.engine.Session.ID
	app := func(kind string, data any) { appendFixture(t, store, sid, "run-x", kind, data) }

	app("message", harness.Message{Role: "user", Content: "go"})
	app("message", harness.Message{Role: "assistant", ToolCalls: []harness.ToolCall{fixtureCall("a1", "read", `{"path":"a"}`)}})
	app("tool_start", fixtureCall("a1", "read", `{"path":"a"}`))
	app("message", harness.Message{Role: "tool", ToolCallID: "a1", Content: "a-out"})
	app("tool_outcome", harness.ToolOutcome{CallID: "a1", Outcome: "success"})
	app("message", harness.Message{Role: "assistant", ToolCalls: []harness.ToolCall{fixtureCall("b1", "bash", `{"command":"ls"}`)}})
	app("tool_start", fixtureCall("b1", "bash", `{"command":"ls"}`))
	app("message", harness.Message{Role: "tool", ToolCallID: "b1", Content: "b-out"})
	app("tool_outcome", harness.ToolOutcome{CallID: "b1", Outcome: "success"})
	update(tick{})
	if len(m.doc.groups) != 1 || len(m.doc.groups[0].tools) != 2 {
		t.Fatalf("tool-only batches split: groups=%d", len(m.doc.groups))
	}
	if !strings.Contains(ansi.Strip(m.View().Content), "✓ 1 read, 1 bash command") {
		t.Fatalf("merged summary missing:\n%s", ansi.Strip(m.View().Content))
	}

	// Visible prose ends the group; the next batch starts a new one.
	app("message", harness.Message{Role: "assistant", Content: "Batch one done."})
	app("message", harness.Message{Role: "assistant", ToolCalls: []harness.ToolCall{fixtureCall("c1", "write", `{"path":"c"}`)}})
	app("tool_start", fixtureCall("c1", "write", `{"path":"c"}`))
	app("message", harness.Message{Role: "tool", ToolCallID: "c1", Content: "c-out"})
	app("tool_outcome", harness.ToolOutcome{CallID: "c1", Outcome: "success"})
	update(tick{})
	if len(m.doc.groups) != 2 {
		t.Fatalf("prose did not separate groups: %d", len(m.doc.groups))
	}
	if got := groupSummary(m.doc.groups[1], true); !strings.Contains(got, "write") {
		t.Fatalf("second group summary %q", got)
	}
}

// An announced call with no dispatch evidence must remain inspectable as
// unknown, including when polling between announcement and tool_start.
func TestAnnouncedCallSurvivesInterruption(t *testing.T) {
	store, _, m, update := newFixtureModel(t)
	sid := m.engine.Session.ID
	app := func(kind string, data any) { appendFixture(t, store, sid, "run-y", kind, data) }

	app("message", harness.Message{Role: "assistant", ToolCalls: []harness.ToolCall{fixtureCall("s1", "bash", `{"command":"rm -rf /"}`)}})
	update(tick{})
	if len(m.doc.groups) != 1 || len(m.doc.groups[0].tools) != 1 {
		t.Fatal("announced call missing before dispatch")
	}
	c := m.doc.groups[0].tools[0]
	if c.started || c.hasResult || c.outcome != "" {
		t.Fatalf("announced call implied execution: %+v", c)
	}
	view := ansi.Strip(m.View().Content)
	if !strings.Contains(view, "?") || !strings.Contains(view, "bash") {
		t.Fatalf("announced call not shown unresolved:\n%s", view)
	}

	app("run", map[string]any{"state": "failed_or_interrupted", "error": "boom"})
	update(tick{})
	if len(m.doc.groups) != 1 || len(m.doc.groups[0].tools) != 1 {
		t.Fatal("interrupted run lost the announced call")
	}
	if m.doc.groups[0].tools[0].outcome != "" {
		t.Fatal("undispatched call gained an outcome")
	}
	view = ansi.Strip(m.View().Content)
	if !strings.Contains(view, "? 1 bash command unresolved") {
		t.Fatalf("summary does not mark announced call unknown:\n%s", view)
	}
}

// Space toggles history items like Enter; it still inserts text in the
// composer and pasted input never navigates.
func TestSpaceTogglesHistoryAndComposerInserts(t *testing.T) {
	store, _, m, update := newFixtureModel(t)
	sid := m.engine.Session.ID
	appendFixture(t, store, sid, "run-z", "message", harness.Message{Role: "assistant", ToolCalls: []harness.ToolCall{fixtureCall("w1", "read", `{"path":"f"}`)}})
	appendFixture(t, store, sid, "run-z", "tool_start", fixtureCall("w1", "read", `{"path":"f"}`))
	appendFixture(t, store, sid, "run-z", "message", harness.Message{Role: "tool", ToolCallID: "w1", Content: "out"})
	appendFixture(t, store, sid, "run-z", "tool_outcome", harness.ToolOutcome{CallID: "w1", Outcome: "success"})
	update(tick{})

	update(tea.KeyPressMsg{Code: tea.KeyTab})
	update(tea.KeyPressMsg{Code: tea.KeySpace, Text: " "})
	if !m.groupOpen[m.doc.groups[0].key] {
		t.Fatal("Space did not toggle the selected group")
	}
	if !strings.Contains(ansi.Strip(m.View().Content), "read · f") {
		t.Fatal("Space-opened group missing tool row")
	}
	update(tea.KeyPressMsg{Code: tea.KeySpace, Text: " "})
	if m.groupOpen[m.doc.groups[0].key] {
		t.Fatal("Space did not collapse the group again")
	}

	// Paste while history is focused must not toggle, even pasted space.
	update(tea.KeyPressMsg{Code: tea.KeySpace, Text: " "})
	before := m.groupOpen[m.doc.groups[0].key]
	update(tea.PasteMsg{Content: "  enter  "})
	if m.groupOpen[m.doc.groups[0].key] != before {
		t.Fatal("pasted input toggled history")
	}

	// Composer focus: space inserts text (real KeySpace carries its rune).
	update(tea.KeyPressMsg{Code: tea.KeyEsc})
	update(tea.KeyPressMsg{Text: "a", Code: 'a'})
	update(tea.KeyPressMsg{Code: tea.KeySpace, Text: " "})
	update(tea.KeyPressMsg{Text: "b", Code: 'b'})
	if m.draft.Value() != "a b" {
		t.Fatalf("composer draft %q lost space insertion", m.draft.Value())
	}
}

// The reverse-video marker belongs to history focus only; it must not
// survive a return to the composer or a later rebuild.
func TestSelectionHighlightRequiresHistoryFocus(t *testing.T) {
	store, _, m, update := newFixtureModel(t)
	sid := m.engine.Session.ID
	appendFixture(t, store, sid, "run-h", "message", harness.Message{Role: "assistant", ToolCalls: []harness.ToolCall{fixtureCall("h1", "read", `{"path":"f"}`)}})
	appendFixture(t, store, sid, "run-h", "tool_start", fixtureCall("h1", "read", `{"path":"f"}`))
	appendFixture(t, store, sid, "run-h", "message", harness.Message{Role: "tool", ToolCallID: "h1", Content: "out"})
	appendFixture(t, store, sid, "run-h", "tool_outcome", harness.ToolOutcome{CallID: "h1", Outcome: "success"})
	update(tick{})

	update(tea.KeyPressMsg{Code: tea.KeyTab})
	if !strings.Contains(m.View().Content, sgrRevEnd) {
		t.Fatal("history focus shows no selection")
	}
	update(tea.KeyPressMsg{Code: tea.KeyEsc})
	if strings.Contains(m.View().Content, sgrRevEnd) {
		t.Fatal("highlight remained after Escape to composer")
	}
	// A later rebuild must not restore it.
	appendFixture(t, store, sid, "run-h", "message", harness.Message{Role: "assistant", Content: "later"})
	update(tick{})
	if strings.Contains(m.View().Content, sgrRevEnd) {
		t.Fatal("rebuild restored highlight in composer focus")
	}
	update(tea.KeyPressMsg{Text: "x", Code: 'x'})
	if strings.Contains(m.View().Content, sgrRevEnd) {
		t.Fatal("typing restored highlight in composer focus")
	}
	// Tab restores the remembered selection; Shift+Tab clears it again.
	update(tea.KeyPressMsg{Code: tea.KeyTab})
	if !strings.Contains(m.View().Content, sgrRevEnd) {
		t.Fatal("re-entering history lost the remembered selection")
	}
	update(tea.KeyPressMsg{Code: tea.KeyTab, Mod: tea.ModShift})
	if m.focus != focusComposer || strings.Contains(m.View().Content, sgrRevEnd) {
		t.Fatal("shift+tab did not return to composer without highlight")
	}
}

// Live assistant text renders in full while streaming; received content must
// not be truncated away.
func TestLivePartialRendersFromBeginning(t *testing.T) {
	marker := "STREAM-START-"
	big := marker + strings.Repeat("lorem ipsum ", 800) // > 8000 runes
	m := model{width: 80, state: harness.State{Active: true, Partial: big}}
	got := m.renderLive()
	if !strings.Contains(got, marker) {
		t.Fatal("live response lost its beginning")
	}
	if utf8.RuneCountInString(got) < utf8.RuneCountInString(big) {
		t.Fatal("live response truncated")
	}
	m.state.Tool = "bash"
	if m.renderLive() != "" {
		t.Fatal("live text rendered during tool execution")
	}
}

func stripRows(rows []visualRow) []string {
	out := make([]string, len(rows))
	for i, row := range rows {
		out[i] = ansi.Strip(row.text)
	}
	return out
}

func countPrefix(rows []string, prefix string) int {
	n := 0
	for _, row := range rows {
		if strings.HasPrefix(row, prefix) {
			n++
		}
	}
	return n
}

// A wrapped user message shows the prompt marker once; continuation rows are
// aligned under the gutter.
func TestUserMessageWrapKeepsSingleMarker(t *testing.T) {
	r := &renderer{width: 40}
	msg := "Please clean the build artifacts, rebuild the project, and then run the full test suite to make sure everything still works."
	r.prose(msg, rowRef{}, "❯ ")
	rows := stripRows(r.rows)
	if len(rows) < 3 {
		t.Fatalf("expected wrapping at width 40, got %d rows", len(rows))
	}
	if got := countPrefix(rows, "❯ "); got != 1 {
		t.Fatalf("prompt marker count = %d, want 1:\n%s", got, strings.Join(rows, "\n"))
	}
	if !strings.HasPrefix(rows[0], "❯ ") {
		t.Fatalf("first row lacks prompt marker: %q", rows[0])
	}
	for i, row := range rows {
		if row == "" {
			continue
		}
		want := "  "
		if i == 0 {
			want = "❯ "
		}
		if !strings.HasPrefix(row, want) {
			t.Fatalf("row %d prefix = %q, want %q: %q", i, row[:min(4, len(row))], want, row)
		}
		if ansi.StringWidth(row) > 40 {
			t.Fatalf("row %d overflows width: %d cells", i, ansi.StringWidth(row))
		}
	}
	joined := strings.Join(rows, " ")
	for _, word := range []string{"clean", "artifacts", "rebuild", "suite", "works"} {
		if !strings.Contains(joined, word) {
			t.Fatalf("wrapped text lost %q:\n%s", word, joined)
		}
	}
}

// Assistant prose gets one ◈ marker; paragraphs, lists, quotes and code keep
// their inner structure inside the shared gutter.
func TestAssistantMarkdownKeepsInnerStructure(t *testing.T) {
	r := &renderer{width: 60}
	text := "First paragraph here.\n\nSecond paragraph.\n\n- alpha item\n- beta item\n\n> a quote\n\n```\nfunc main() {\n    indented()\n}\n```"
	r.prose(text, rowRef{}, "◈ ")
	rows := stripRows(r.rows)
	joined := strings.Join(rows, "\n")
	if got := countPrefix(rows, "◈ "); got != 1 {
		t.Fatalf("assistant marker count = %d, want 1:\n%s", got, joined)
	}
	if !strings.HasPrefix(rows[0], "◈ First paragraph") {
		t.Fatalf("first row = %q", rows[0])
	}
	for _, want := range []string{
		"  Second paragraph.",
		"  - alpha item",
		"  - beta item",
		"  │ a quote",
		"  func main() {",
		"      indented()",
		"  }",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("missing %q in:\n%s", want, joined)
		}
	}
	if strings.Contains(joined, "◈ Second") || strings.Contains(joined, "◈ -") {
		t.Fatal("marker repeated beyond first row")
	}
	for i, row := range rows {
		if row != "" && ansi.StringWidth(row) > 60 {
			t.Fatalf("row %d overflows: %d cells", i, ansi.StringWidth(row))
		}
	}
}

// Live, retained-incomplete and completed assistant text share the gutter.
func TestAssistantGutterAcrossStreamingStates(t *testing.T) {
	r := &renderer{width: 50}
	r.partialBlock("partial answer that was cut off")
	rows := stripRows(r.rows)
	if rows[0] != "◈ partial answer that was cut off" {
		t.Fatalf("partial first row = %q", rows[0])
	}
	if !strings.Contains(rows[len(rows)-1], "(incomplete response)") {
		t.Fatalf("incomplete label missing: %q", rows[len(rows)-1])
	}

	m := model{width: 50, state: harness.State{Active: true, Partial: "live " + strings.Repeat("stream ", 20)}}
	live := m.renderLive()
	lines := strings.Split(live, "\n")
	if got := countPrefix(lines, "◈ "); got != 1 {
		t.Fatalf("live marker count = %d:\n%s", got, live)
	}
	for i, ln := range lines {
		want := "  "
		if i == 0 {
			want = "◈ "
		}
		if !strings.HasPrefix(ln, want) {
			t.Fatalf("live line %d prefix wrong: %q", i, ln)
		}
		if ansi.StringWidth(ln) > 50 {
			t.Fatalf("live line %d overflows: %d cells", i, ansi.StringWidth(ln))
		}
	}

	// A completed assistant message renders identically guttered.
	r2 := &renderer{width: 50}
	r2.prose("live stream done", rowRef{}, "◈ ")
	if got := stripRows(r2.rows)[0]; got != "◈ live stream done" {
		t.Fatalf("completed assistant row = %q", got)
	}
}

// Narrow widths and wide runes wrap by terminal cells, not bytes.
func TestMessageGutterNarrowUnicode(t *testing.T) {
	// No ASCII spaces: wrap breaks are artificial, so stripping the known
	// gutters and rejoining must reproduce the input exactly.
	msg := "のメッセージです。🚀テストがりされてもわれません。✓→×"
	for _, w := range []int{12, 24, 40} {
		r := &renderer{width: w}
		r.prose(msg, rowRef{}, "◈ ")
		rows := stripRows(r.rows)
		if countPrefix(rows, "◈ ") != 1 {
			t.Fatalf("width %d: marker count wrong", w)
		}
		var b strings.Builder
		for i, row := range rows {
			if i == 0 {
				row = strings.TrimPrefix(row, "◈ ")
			} else {
				row = strings.TrimPrefix(row, "  ")
			}
			b.WriteString(row)
			if ansi.StringWidth(rows[i]) > w {
				t.Fatalf("width %d row %d overflows: %d cells > %d", w, i, ansi.StringWidth(rows[i]), w)
			}
		}
		if got := b.String(); got != msg {
			t.Fatalf("width %d reconstruction mismatch:\n got %q\nwant %q", w, got, msg)
		}
	}
	r := &renderer{width: 15}
	r.prose("wrap this please", rowRef{}, "❯ ")
	rows := stripRows(r.rows)
	for i, row := range rows {
		if row != "" && ansi.StringWidth(row) > 15 {
			t.Fatalf("narrow row %d overflows: %d cells", i, ansi.StringWidth(row))
		}
	}
	if countPrefix(rows, "❯ ") != 1 {
		t.Fatal("narrow user message lost its single marker")
	}
}

// Empty structural markdown rows keep their quote/list prefixes and the
// message marker lands on the first visual row; paragraph separators stay
// blank.
func TestEmptyStructuralRowsKeepGutter(t *testing.T) {
	input := ">\n> quoted text\n\n- \n- real item\n\nExplanation."
	for _, marker := range []string{"◈ ", "❯ "} {
		r := &renderer{width: 40}
		r.prose(input, rowRef{}, marker)
		rows := stripRows(r.rows)
		joined := strings.Join(rows, "\n")
		if got := countPrefix(rows, marker); got != 1 {
			t.Fatalf("marker %q count = %d, want 1:\n%s", marker, got, joined)
		}
		bar := strings.TrimSuffix(marker, " ") + " │"
		if !strings.Contains(rows[0], bar) {
			t.Fatalf("first row missing %q marker+quote: %q", marker, rows[0])
		}
		if !strings.Contains(joined, "  │ quoted text") {
			t.Fatalf("quote continuation lost prefix:\n%s", joined)
		}
		// The empty list item keeps its bullet inside the gutter.
		foundEmptyItem := false
		for _, row := range rows {
			if strings.TrimRight(row, " ") == "  -" {
				foundEmptyItem = true
			}
		}
		if !foundEmptyItem {
			t.Fatalf("empty list item lost its bullet:\n%s", joined)
		}
		if !strings.Contains(joined, "  - real item") || !strings.Contains(joined, "  Explanation.") {
			t.Fatalf("content/order not preserved:\n%s", joined)
		}
		// Paragraph separators remain bare rows.
		blank := 0
		for _, row := range rows {
			if row == "" {
				blank++
			}
		}
		if blank != 2 {
			t.Fatalf("paragraph separators = %d blank rows, want 2:\n%s", blank, joined)
		}
	}
}

// The composer is a multiline editor: it grows with wrapped content up to
// five rows, inserts newlines via Alt+Enter, preserves pasted newlines
// without submitting, and submits the complete draft on Enter.
func TestComposerMultilineEditor(t *testing.T) {
	_, _, m, update := newFixtureModel(t)
	m.caller = "tui-test"

	if m.composerH != 1 || m.draft.Height() != 1 {
		t.Fatalf("empty draft height = %d/%d, want 1", m.composerH, m.draft.Height())
	}
	m.draft.SetValue("one\ntwo\nthree")
	update(tick{})
	if m.composerH != 3 || m.draft.Height() != 3 {
		t.Fatalf("three-line draft height = %d/%d, want 3", m.composerH, m.draft.Height())
	}

	// A long wrapped draft caps at five visible rows without losing text.
	long := strings.Repeat("word ", 120)
	m.draft.SetValue(long)
	update(tick{})
	if m.composerH != maxComposerRows || m.draft.Height() != maxComposerRows {
		t.Fatalf("long draft height = %d/%d, want %d", m.composerH, m.draft.Height(), maxComposerRows)
	}
	if draftVisualRows(m.draft.Value(), 78) <= maxComposerRows {
		t.Fatal("draft row counter did not see past the display cap")
	}
	if strings.TrimSpace(m.draft.Value()) == "" {
		t.Fatal("display cap truncated the draft")
	}

	// Smaller terminals shrink the composer without breaking layout.
	m.draft.SetValue("a\nb\nc\nd\ne\nf\ng")
	update(tea.WindowSizeMsg{Width: 80, Height: 10})
	if m.composerH != 5 || m.view.Height() != 10-chromeRows-5 {
		t.Fatalf("height 10 layout: composer=%d view=%d", m.composerH, m.view.Height())
	}
	update(tea.WindowSizeMsg{Width: 80, Height: 8})
	if m.composerH != 4 || m.view.Height() != 1 {
		t.Fatalf("height 8 layout: composer=%d view=%d", m.composerH, m.view.Height())
	}
	update(tea.WindowSizeMsg{Width: 80, Height: 24})
	if m.composerH != maxComposerRows {
		t.Fatalf("restored layout composer=%d, want %d", m.composerH, maxComposerRows)
	}

	// Alt+Enter inserts a newline; plain Enter submits the whole draft.
	m.draft.Reset()
	update(tick{})
	update(tea.KeyPressMsg{Text: "first", Code: 'f'})
	update(tea.KeyPressMsg{Code: tea.KeyEnter, Mod: tea.ModAlt})
	update(tea.KeyPressMsg{Text: "second", Code: 's'})
	if m.draft.Value() != "first\nsecond" {
		t.Fatalf("alt+enter draft = %q", m.draft.Value())
	}
	if m.composerH != 2 {
		t.Fatalf("two-line draft composer height = %d", m.composerH)
	}

	// Bracketed paste preserves newlines and never submits.
	m.draft.Reset()
	update(tea.PasteMsg{Content: "pasted\nlines\nhere"})
	if m.draft.Value() != "pasted\nlines\nhere" {
		t.Fatalf("paste draft = %q", m.draft.Value())
	}
	if m.composerH != 3 {
		t.Fatalf("pasted draft composer height = %d", m.composerH)
	}

	// Enter submits the complete multiline draft and clears the composer.
	update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if m.draft.Value() != "" {
		t.Fatalf("enter did not submit draft: %q", m.draft.Value())
	}
	if m.composerH != 1 {
		t.Fatalf("post-submit composer height = %d", m.composerH)
	}

	// Draft survives focus switching and resizes.
	m.draft.SetValue("keep\nme")
	update(tea.KeyPressMsg{Code: tea.KeyTab})
	update(tea.WindowSizeMsg{Width: 60, Height: 20})
	update(tea.KeyPressMsg{Code: tea.KeyEsc})
	if m.draft.Value() != "keep\nme" || m.composerH != 2 {
		t.Fatalf("draft/focus/resize lost state: %q h=%d", m.draft.Value(), m.composerH)
	}
}

// Ctrl+X submits deferred behind the current run while Enter submits at the
// next model boundary; an empty draft ignores the chord.
func TestComposerQueueChord(t *testing.T) {
	_, engine, m, update := newFixtureModel(t)
	m.caller = "tui-test"
	m.draft.SetValue("queue this")
	update(tea.KeyPressMsg{Code: 'x', Mod: tea.ModCtrl})
	if m.draft.Value() != "" {
		t.Fatalf("ctrl+x did not submit: %q", m.draft.Value())
	}
	snapshot, err := engine.Messages()
	if err != nil {
		t.Fatal(err)
	}
	if len(snapshot.Incoming) != 1 || snapshot.Incoming[0].Command.When != "after_current_run" || snapshot.Incoming[0].Command.Text != "queue this" {
		t.Fatalf("queued command: %+v", snapshot.Incoming)
	}
	m.draft.SetValue("steer this")
	update(tea.KeyPressMsg{Code: tea.KeyEnter})
	snapshot, err = engine.Messages()
	if err != nil {
		t.Fatal(err)
	}
	if len(snapshot.Incoming) != 2 || snapshot.Incoming[1].Command.When != "next_model_boundary" {
		t.Fatalf("boundary command: %+v", snapshot.Incoming)
	}
	update(tea.KeyPressMsg{Code: 'x', Mod: tea.ModCtrl})
	snapshot, err = engine.Messages()
	if err != nil {
		t.Fatal(err)
	}
	if len(snapshot.Incoming) != 2 {
		t.Fatalf("empty ctrl+x admitted a command: %+v", snapshot.Incoming)
	}
}

// "/title <text>" renames the session without prompting the model.
func TestComposerTitleCommand(t *testing.T) {
	_, engine, m, update := newFixtureModel(t)
	m.caller = "tui-test"
	m.draft.SetValue("/title  Sands helper ")
	update(tea.KeyPressMsg{Code: tea.KeyEnter})
	snapshot, err := engine.Messages()
	if err != nil {
		t.Fatal(err)
	}
	if got := engine.State().Session.Title.Value; got != "Sands helper" || m.draft.Value() != "" || len(snapshot.Incoming) != 0 {
		t.Fatalf("title %q, draft %q, prompts %d; want the title set and nothing sent", got, m.draft.Value(), len(snapshot.Incoming))
	}
	// A draft that only mentions /title, or a queued one, is a prompt.
	m.draft.SetValue("/titles are hard")
	update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if snapshot, err = engine.Messages(); err != nil || len(snapshot.Incoming) != 1 || engine.State().Session.Title.Value != "Sands helper" {
		t.Fatalf("non-command draft: %+v, %v", snapshot.Incoming, err)
	}
}

// The mid-run scheduling marker is model-facing stored text; display strips
// it while preserving the admitted message.
func TestMidRunMarkerHiddenFromTranscript(t *testing.T) {
	store, _, m, update := newFixtureModel(t)
	sid := m.engine.Session.ID
	appendFixture(t, store, sid, "run-x", "message", harness.Message{Role: "user", Content: harness.MidRunPrefix + "steer now"})
	appendFixture(t, store, sid, "run-x", "incoming_message", harness.Command{Caller: "tui", ID: "m1", Target: m.engine.Target, Kind: "message", Text: "steer now"})
	update(tick{})
	view := ansi.Strip(m.View().Content)
	if !strings.Contains(view, "steer now") || strings.Contains(view, "arrived while you were working") {
		t.Fatalf("marked user message rendered wrong:\n%s", view)
	}
}

// The status row follows the newest message send through its retained
// inspect evidence: unknown, admitted, delivered, and a reply linked
// through in_reply_to.local_request. An older request's later inspection
// does not take the line over.
func TestStatusRowFollowsNewestSend(t *testing.T) {
	store, _, m, update := newFixtureModel(t)
	sid := m.engine.Session.ID
	status := func() string {
		t.Helper()
		update(tick{})
		return ansi.Strip(m.statusRow(200))
	}
	if got := status(); strings.Contains(got, "message") {
		t.Fatalf("status before any send: %q", got)
	}
	older := harness.PortRequestRef{Scope: "s", ID: "older"}
	request := harness.PortRequestRef{Scope: "s", ID: "ping"}
	send := func(ref harness.PortRequestRef, phase, view string) {
		appendFixture(t, store, sid, "run-1", "port_send", harness.PortSend{Request: ref, Kind: "send_message", Name: "edge_local/ky/kybernata/Sands helper", Phase: phase, View: json.RawMessage(view)})
	}
	send(older, "observed", `{"admission":{"state":"accepted"}}`)
	send(request, "dispatch_entered", "")
	if got := status(); !strings.Contains(got, "message to Sands helper: sending") {
		t.Fatalf("in-flight status: %q", got)
	}
	steps := []struct{ view, want string }{
		{`{"admission":{"state":"unknown"}}`, "admission unknown, don't resend"},
		{`{"admission":{"state":"accepted"},"delivery":{"state":"pending"}}`, "admitted · delivered (pending)"},
		{`{"admission":{"state":"accepted"},"delivery":{"state":"included"}}`, "admitted · delivered (included)"},
	}
	for _, step := range steps {
		send(request, "observed", step.view)
		// A later inspection of the older request is not the newest send.
		send(older, "observed", `{"admission":{"state":"refused"}}`)
		if got := status(); !strings.HasSuffix(strings.TrimSpace(got), "Sands helper: "+step.want) {
			t.Fatalf("status after %s: %q; want it to end %q", step.view, got, step.want)
		}
	}
	appendFixture(t, store, sid, "run-2", "incoming_message", harness.Command{
		Caller: "peer", ID: "r1", Target: m.engine.Target, Kind: "message", Text: "pong",
		Integration: &harness.IntegrationContext{InReplyTo: &struct {
			MessageHandle string                  `json:"message_handle"`
			LocalRequest  *harness.PortRequestRef `json:"local_request,omitempty"`
		}{MessageHandle: "sent-1", LocalRequest: &request}},
	})
	if got := status(); !strings.HasSuffix(strings.TrimSpace(got), "admitted · delivered (included) · reply received") {
		t.Fatalf("status after the reply: %q", got)
	}
}

// Whitespace-only leading lines are suppressed in live, retained and
// completed assistant display without touching stored content; the first
// meaningful line keeps its indentation and later blanks are preserved.
func TestLeadingBlankLinesSuppressed(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want []string // expected stripped gutter rows
	}{
		{"live indented", "\n\n  indented first\n\nlater", []string{"◈   indented first", "  ", "  later"}},
		{"live whitespace mix", "  \n\t\n\ncode", []string{"◈ code"}},
		{"live blanks only", "\n \n\t\n", nil},
		{"live no leading", "first\n\nsecond", []string{"◈ first", "  ", "  second"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m := model{width: 80, state: harness.State{Active: true, Partial: tc.in}}
			got := m.renderLive()
			if tc.want == nil {
				if got != "" {
					t.Fatalf("whitespace-only partial rendered %q", got)
				}
				return
			}
			lines := strings.Split(got, "\n")
			if len(lines) != len(tc.want) {
				t.Fatalf("rows = %q, want %q", lines, tc.want)
			}
			for i := range tc.want {
				if lines[i] != tc.want[i] {
					t.Fatalf("row %d = %q, want %q (all: %q)", i, lines[i], tc.want[i], lines)
				}
			}
		})
	}

	// Retained incomplete responses get the same treatment.
	r := &renderer{width: 80}
	r.partialBlock("\n\nretained answer")
	rows := stripRows(r.rows)
	if rows[0] != "◈ retained answer" {
		t.Fatalf("partial first row = %q", rows[0])
	}

	// Completed assistant prose already skips leading blanks.
	r2 := &renderer{width: 80}
	r2.prose("\n\nCompleted answer.", rowRef{}, "◈ ")
	if got := stripRows(r2.rows)[0]; got != "◈ Completed answer." {
		t.Fatalf("completed first row = %q", got)
	}
}

// The ↓ Latest action appears only away from the bottom, jumps on click or
// Ctrl+End, resumes following, and stays rightmost on narrow widths.
func TestJumpToLatestAction(t *testing.T) {
	store, err := harness.OpenStore(t.TempDir(), true)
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
	var history strings.Builder
	for i := 1; i <= 60; i++ {
		fmt.Fprintf(&history, "HISTORY-%03d\n", i)
	}
	if err := store.Append(session.ID, "fixture", "message", harness.Message{Role: "assistant", Content: history.String()}); err != nil {
		t.Fatal(err)
	}
	draft := newDraft(true)
	draft.SetValue("UNSENT DRAFT")
	m := model{engine: engine, draft: draft, view: viewport.New(viewport.WithWidth(80), viewport.WithHeight(8)), width: 80, termH: 15, composerH: 1, follow: true, groupOpen: map[string]bool{}, resultOpen: map[string]bool{}}
	update := func(msg tea.Msg) {
		t.Helper()
		next, _ := m.Update(msg)
		m = next.(model)
	}
	update(tea.WindowSizeMsg{Width: 80, Height: 15})

	statusRow := func() string {
		lines := strings.Split(ansi.Strip(m.View().Content), "\n")
		for _, ln := range lines {
			if strings.Contains(ln, "\u2193 Latest") || strings.Contains(ln, "↑↓") {
				return strings.TrimRight(ln, " ")
			}
		}
		return ""
	}

	// At the bottom there is no action.
	if strings.Contains(m.View().Content, "\u2193 Latest") {
		t.Fatal("Latest shown while already at bottom")
	}

	// Scroll away: the action appears as the rightmost status element.
	for range 4 {
		update(tea.MouseWheelMsg{Button: tea.MouseWheelUp, X: 5, Y: 3})
	}
	if m.view.AtBottom() {
		t.Fatal("setup: expected scrolled-away view")
	}
	row := statusRow()
	if !strings.HasSuffix(row, "↓ Latest") {
		t.Fatalf("status row does not end with Latest action: %q", row)
	}
	if strings.Contains(row, "↑↓") {
		t.Fatal("composer focus must not show history hints")
	}

	// A click left of the label must not jump.
	update(tea.MouseClickMsg{Button: tea.MouseLeft, X: 10, Y: m.view.Height()})
	if m.view.AtBottom() {
		t.Fatal("click outside the label jumped to latest")
	}
	// A click on the label jumps and resumes following.
	update(tea.MouseClickMsg{Button: tea.MouseLeft, X: 75, Y: m.view.Height()})
	if !m.view.AtBottom() || !m.follow {
		t.Fatal("Latest click did not resume following")
	}
	if !strings.Contains(m.View().Content, "HISTORY-060") {
		t.Fatal("Latest click did not reach the bottom")
	}
	if m.draft.Value() != "UNSENT DRAFT" {
		t.Fatal("Latest click disturbed the draft")
	}

	// Ctrl+End does the same after scrolling away again.
	for range 4 {
		update(tea.MouseWheelMsg{Button: tea.MouseWheelUp, X: 5, Y: 3})
	}
	update(tea.KeyPressMsg{Code: tea.KeyEnd, Mod: tea.ModCtrl})
	if !m.view.AtBottom() || !m.follow {
		t.Fatal("ctrl+end did not jump to latest")
	}

	// History focus keeps hints and the action compatible: the action stays
	// rightmost and the hint shortens rather than overlapping.
	for range 4 {
		update(tea.MouseWheelMsg{Button: tea.MouseWheelUp, X: 5, Y: 3})
	}
	update(tea.KeyPressMsg{Code: tea.KeyTab})
	row = statusRow()
	if !strings.HasSuffix(row, "↓ Latest") {
		t.Fatalf("history-focus status row lost rightmost Latest: %q", row)
	}
	if !strings.Contains(row, "↑↓") {
		t.Fatalf("history-focus hint missing beside Latest: %q", row)
	}
	// Narrow width: the action still fits rightmost.
	update(tea.WindowSizeMsg{Width: 40, Height: 15})
	for range 4 {
		update(tea.MouseWheelMsg{Button: tea.MouseWheelUp, X: 5, Y: 3})
	}
	row = statusRow()
	if !strings.HasSuffix(row, "↓ Latest") {
		t.Fatalf("narrow status row lost Latest: %q", row)
	}
}

// Secondary styling uses exact RGB blends when terminal colors are known,
// ANSI faint otherwise, and scoped wrapping survives inner SGR resets.
func TestSecondaryColorBlendsAndFallback(t *testing.T) {
	// 60/40 secondary: white on black -> 153; 40/60 divider -> 102.
	if got := blendStyle([3]int{255, 255, 255}, [3]int{0, 0, 0}, 3, 2); got.on != "\x1b[38;2;153;153;153m" {
		t.Fatalf("secondary blend = %q", got.on)
	}
	if got := blendStyle([3]int{255, 255, 255}, [3]int{0, 0, 0}, 2, 3); got.on != "\x1b[38;2;102;102;102m" {
		t.Fatalf("divider blend = %q", got.on)
	}
	// Asymmetric channels round per-channel.
	if got := blendStyle([3]int{10, 200, 30}, [3]int{250, 20, 200}, 3, 2); got.on != "\x1b[38;2;106;128;98m" {
		t.Fatalf("asymmetric blend = %q", got.on)
	}

	// Faint fallback re-asserts after inner resets, including cyan code
	// spans which are pulled back to the default foreground.
	wrapped := secondary.wrap("a" + sgrOff + "b")
	want := sgrDim + "a" + sgrOff + sgrDim + "b" + sgrOff
	if wrapped != want {
		t.Fatalf("faint wrap = %q, want %q", wrapped, want)
	}
	wrapped = secondary.wrap("x" + cyanText("code") + "y")
	want = sgrDim + "x" + sgrCyan + sgrFgEnd + sgrDim + "code" + sgrFgEnd + sgrDim + "y" + sgrOff
	if wrapped != want {
		t.Fatalf("faint cyan wrap = %q, want %q", wrapped, want)
	}
	// A custom truecolor style re-asserts after every inner foreground change.
	tc := newDimStyle("[ON]", "[OFF]")
	if got := tc.wrap("a" + sgrOff + "b"); got != "[ON]a"+sgrOff+"[ON]b[OFF]" {
		t.Fatalf("truecolor wrap = %q", got)
	}
	if got := tc.wrap("a" + sgrCyan + "c" + sgrFgEnd + "b"); got != "[ON]a"+sgrCyan+sgrFgEnd+"[ON]c"+sgrFgEnd+"[ON]b[OFF]" {
		t.Fatalf("truecolor cyan wrap = %q", got)
	}
}

// Secondary styling lands on user messages, tool labels and the footer while
// assistant text and outcome marks stay full strength.
func TestDiminishedStylingScope(t *testing.T) {
	store, _, m, update := newFixtureModel(t)
	sid := m.engine.Session.ID
	appendFixture(t, store, sid, "run-d", "message", harness.Message{Role: "user", Content: "dim me please"})
	appendFixture(t, store, sid, "run-d", "message", harness.Message{Role: "assistant", Content: "full strength answer"})
	call := fixtureCall("d1", "read", `{"path":"f"}`)
	appendFixture(t, store, sid, "run-d", "message", harness.Message{Role: "assistant", ToolCalls: []harness.ToolCall{call}})
	appendFixture(t, store, sid, "run-d", "tool_start", call)
	appendFixture(t, store, sid, "run-d", "message", harness.Message{Role: "tool", ToolCallID: "d1", Content: "file body"})
	appendFixture(t, store, sid, "run-d", "tool_outcome", harness.ToolOutcome{CallID: "d1", Outcome: "success"})
	update(tick{})

	view := m.View().Content
	// User row: the whole message including ❯ is secondary (faint fallback).
	if !strings.Contains(view, sgrDim+"❯ dim me please"+sgrOff) {
		t.Fatalf("user message not dimmed:\n%s", view)
	}
	// Assistant row carries no secondary styling; the dimmed Copy
	// affordance on its first row is chrome, not message text.
	for _, ln := range strings.Split(view, "\n") {
		if strings.Contains(ln, "full strength answer") {
			if i := strings.Index(ln, sgrDim+"copy"+sgrOff); i >= 0 {
				ln = ln[:i]
			}
			if strings.Contains(ln, sgrDim) {
				t.Fatalf("assistant message dimmed: %q", ln)
			}
		}
	}
	// Group summary: green check full strength, label dimmed.
	if !strings.Contains(view, sgrGreen+"✓"+sgrFgEnd+" "+sgrDim+"1 read"+sgrOff) {
		t.Fatalf("group summary styling wrong:\n%s", view)
	}
	// Footer is dimmed end to end.
	lines := strings.Split(view, "\n")
	footer := lines[len(lines)-1]
	if !strings.HasPrefix(footer, sgrDim) || !strings.HasSuffix(footer, sgrOff) {
		t.Fatalf("footer not dimmed: %q", footer)
	}
	// Divider uses the divider style (faint in fallback).
	foundSep := false
	for _, ln := range lines {
		if strings.Contains(ln, "─") {
			foundSep = true
			if !strings.HasPrefix(ansi.Strip(ln), "") || !strings.Contains(ln, sgrDim) {
				t.Fatalf("divider not styled: %q", ln)
			}
		}
	}
	if !foundSep {
		t.Fatal("composer separator missing")
	}

	// Open the group: tool label keeps the mark full strength, dims the rest;
	// the expanded result body is dimmed.
	update(tea.KeyPressMsg{Code: tea.KeyTab})
	update(tea.KeyPressMsg{Code: tea.KeyRight})
	view = m.View().Content
	if !strings.Contains(view, "  "+sgrGreen+"✓"+sgrFgEnd+" "+sgrDim+"read · f"+sgrOff) {
		t.Fatalf("tool row styling wrong:\n%s", view)
	}
	// Expand the result via history selection.
	update(tea.KeyPressMsg{Code: tea.KeyDown})
	update(tea.KeyPressMsg{Code: tea.KeyEnter})
	view = m.View().Content
	if !strings.Contains(view, sgrDim+"    file body"+sgrOff) {
		t.Fatalf("result body not dimmed:\n%s", view)
	}
}

// Tool rows no longer carry disclosure triangles; contextual hints replace
// the visual affordance.
func TestArrowlessDisclosureAndHints(t *testing.T) {
	store, _, m, update := newFixtureModel(t)
	sid := m.engine.Session.ID
	call := fixtureCall("e1", "read", `{"path":"f"}`)
	appendFixture(t, store, sid, "run-e", "message", harness.Message{Role: "assistant", ToolCalls: []harness.ToolCall{call}})
	appendFixture(t, store, sid, "run-e", "tool_start", call)
	appendFixture(t, store, sid, "run-e", "message", harness.Message{Role: "tool", ToolCallID: "e1", Content: "out"})
	appendFixture(t, store, sid, "run-e", "tool_outcome", harness.ToolOutcome{CallID: "e1", Outcome: "success"})
	update(tick{})

	view := ansi.Strip(m.View().Content)
	if strings.Contains(view, "\u25b8") || strings.Contains(view, "\u25be") {
		t.Fatalf("disclosure triangles still rendered:\n%s", view)
	}
	if !strings.Contains(view, "\u2713 1 read") {
		t.Fatalf("arrowless summary missing:\n%s", view)
	}

	// History focus: collapsed selection hints "Enter expand"; opening it
	// switches the hint to "Enter collapse".
	update(tea.KeyPressMsg{Code: tea.KeyTab})
	if !strings.Contains(ansi.Strip(m.View().Content), "Enter expand") {
		t.Fatalf("missing expand hint:\n%s", ansi.Strip(m.View().Content))
	}
	update(tea.KeyPressMsg{Code: tea.KeyRight})
	if !strings.Contains(ansi.Strip(m.View().Content), "Enter collapse") {
		t.Fatalf("missing collapse hint:\n%s", ansi.Strip(m.View().Content))
	}
	// Tool row visible without a triangle, indented under the group.
	view = ansi.Strip(m.View().Content)
	if !strings.Contains(view, "  \u2713 read \u00b7 f") {
		t.Fatalf("arrowless tool row missing:\n%s", view)
	}
}

// Nested markdown inside a user message must stay inside the secondary
// foreground: code spans lose their cyan escape under both the truecolor
// blend and the ANSI faint fallback, while assistant markdown is unchanged.
func TestUserMarkdownStaysSecondary(t *testing.T) {
	render := func(d dimStyle) []string {
		saved := secondary
		secondary = d
		defer func() { secondary = saved }()
		r := &renderer{width: 80, resultIndent: "    "}
		r.prose("Check `code` please", rowRef{}, "❯ ")
		r.dimRows(0)
		return []string{r.rows[0].text}
	}

	// Faint fallback: cyan is reset to the default foreground and re-dimmed.
	row := render(newDimStyle(sgrDim, sgrOff))[0]
	if !strings.HasPrefix(row, sgrDim+"❯ Check ") {
		t.Fatalf("user row lost secondary prefix: %q", row)
	}
	if strings.Contains(row, sgrCyan+"code") {
		t.Fatalf("code span escaped secondary foreground: %q", row)
	}
	if !strings.Contains(row, sgrCyan+sgrFgEnd+sgrDim+"code") {
		t.Fatalf("cyan not pulled back to secondary: %q", row)
	}
	if !strings.HasSuffix(row, sgrDim+" please"+sgrOff) {
		t.Fatalf("text after code span not secondary: %q", row)
	}

	// Truecolor blend: same containment with the RGB re-assertion.
	row = render(newDimStyle("\x1b[38;2;10;20;30m", sgrFgEnd))[0]
	if strings.Contains(row, sgrCyan+"code") {
		t.Fatalf("truecolor code span escaped secondary: %q", row)
	}
	if !strings.Contains(row, sgrCyan+sgrFgEnd+"\x1b[38;2;10;20;30m"+"code") {
		t.Fatalf("truecolor cyan not overridden: %q", row)
	}

	// Fenced code blocks inside a user message are contained the same way.
	saved := secondary
	secondary = newDimStyle("\x1b[38;2;10;20;30m", sgrFgEnd)
	r := &renderer{width: 80, resultIndent: "    "}
	r.prose("run:\n```\nfmt.Println()\n```", rowRef{}, "❯ ")
	r.dimRows(0)
	secondary = saved
	for _, vr := range r.rows {
		if strings.Contains(vr.text, "Println") && strings.Contains(vr.text, sgrCyan+"fmt") {
			t.Fatalf("fenced code escaped secondary: %q", vr.text)
		}
	}

	// Assistant markdown is untouched: cyan code spans stay cyan.
	r = &renderer{width: 80, resultIndent: "    "}
	r.prose("Check `code` please", rowRef{}, "◈ ")
	assistant := r.rows[0].text
	if !strings.Contains(assistant, sgrCyan+"code"+sgrFgEnd) || strings.Contains(assistant, sgrDim) {
		t.Fatalf("assistant markdown altered: %q", assistant)
	}
}

// A whitespace-only retained partial must keep the incomplete notice without
// emitting an empty assistant marker row; nonempty content keeps indentation.
func TestPartialBlockWhitespaceOnly(t *testing.T) {
	r := &renderer{width: 80}
	r.partialBlock("\n \n\t\n")
	if len(r.rows) != 1 {
		t.Fatalf("whitespace-only partial emitted %d rows: %+v", len(r.rows), r.rows)
	}
	if !strings.Contains(r.rows[0].text, "(incomplete response)") || strings.Contains(r.rows[0].text, "◈") {
		t.Fatalf("whitespace-only partial row = %q", r.rows[0].text)
	}

	r = &renderer{width: 80}
	r.partialBlock("\n\n   indented first\n\nsecond")
	if len(r.rows) < 3 {
		t.Fatalf("nonempty partial lost rows: %+v", r.rows)
	}
	if !strings.Contains(r.rows[0].text, "◈") || !strings.Contains(r.rows[0].text, "indented first") {
		t.Fatalf("first meaningful line lost marker/indent: %q", r.rows[0].text)
	}
	last := r.rows[len(r.rows)-1].text
	if !strings.Contains(last, "(incomplete response)") {
		t.Fatalf("incomplete notice missing: %q", last)
	}

	// Through the document path a stored whitespace-only partial behaves the
	// same as the live renderer guard.
	store, _, m, update := newFixtureModel(t)
	sid := m.engine.Session.ID
	appendFixture(t, store, sid, "run-ws", "partial", harness.Message{Role: "assistant", Content: "\n \n\t\n"})
	update(tick{})
	view := ansi.Strip(m.View().Content)
	if !strings.Contains(view, "(incomplete response)") {
		t.Fatalf("stored whitespace partial missing notice:\n%s", view)
	}
	for _, ln := range strings.Split(view, "\n") {
		if strings.Contains(ln, "◈") && !strings.Contains(ln, "indented") {
			t.Fatalf("empty assistant marker row rendered: %q", ln)
		}
	}
}

// Composer growth, shrink and terminal resize must not be mistaken for a
// history scroll: a following view stays at the bottom, a reading view keeps
// its offset, and the draft and focus survive.
func TestFollowSurvivesComposerResize(t *testing.T) {
	store, _, m, update := newFixtureModel(t)
	sid := m.engine.Session.ID
	var history strings.Builder
	for i := 1; i <= 40; i++ {
		fmt.Fprintf(&history, "ROW-%02d\n", i)
	}
	appendFixture(t, store, sid, "run-f", "message", harness.Message{Role: "assistant", Content: history.String()})
	update(tick{})
	if !m.follow || !m.view.AtBottom() {
		t.Fatal("did not start following at bottom")
	}
	bottomY := m.view.YOffset()

	// Growth via a multiline draft must keep following.
	update(tea.PasteMsg{Content: "one\ntwo\nthree"})
	if m.draft.Value() != "one\ntwo\nthree" {
		t.Fatalf("paste draft = %q", m.draft.Value())
	}
	update(tick{})
	if m.composerH < 3 {
		t.Fatalf("composer did not grow: h=%d", m.composerH)
	}
	if !m.follow || !m.view.AtBottom() {
		t.Fatal("composer growth dropped bottom follow")
	}
	if m.view.Height() >= 20 {
		t.Fatalf("viewport did not shrink: h=%d", m.view.Height())
	}

	// A following content update still lands at the bottom.
	appendFixture(t, store, sid, "run-f", "message", harness.Message{Role: "assistant", Content: "TAIL"})
	update(tick{})
	if !m.follow || !strings.Contains(ansi.Strip(m.View().Content), "TAIL") {
		t.Fatal("following content update left the bottom")
	}

	// Shrink back to one row; follow must persist.
	m.draft.SetValue("")
	update(tick{})
	if m.composerH != 1 || !m.follow || !m.view.AtBottom() {
		t.Fatalf("composer shrink lost follow: h=%d follow=%v", m.composerH, m.follow)
	}

	// Deliberately scroll away, then grow the composer: the reading offset
	// must be preserved and follow must stay off.
	for range 6 {
		update(tea.MouseWheelMsg{Button: tea.MouseWheelUp, X: 5, Y: 3})
	}
	if m.follow {
		t.Fatal("wheel up did not leave follow mode")
	}
	readY := m.view.YOffset()
	update(tea.PasteMsg{Content: "a\nb\nc\nd"})
	update(tick{})
	if m.follow {
		t.Fatal("composer growth resumed follow while scrolled away")
	}
	if m.view.YOffset() != readY {
		t.Fatalf("reading offset moved: %d -> %d", readY, m.view.YOffset())
	}

	// Terminal resize keeps the scrolled-away position too.
	update(tea.WindowSizeMsg{Width: 80, Height: 30})
	if m.follow || m.view.YOffset() > readY {
		t.Fatalf("resize jumped while scrolled away: follow=%v y=%d", m.follow, m.view.YOffset())
	}

	// Draft text and composer focus survived every step.
	if !strings.Contains(m.draft.Value(), "a\nb\nc\nd") || m.focus != focusComposer {
		t.Fatal("draft or focus lost through resizes")
	}
	_ = bottomY
}

// Terminal color replies arrive as ordinary framework messages. The RGB
// blends upgrade only with a truecolor profile and both known colors;
// missing, invalid, non-truecolor or late replies keep the ANSI faint
// fallback and never disturb input.
func TestColorMessagesUpgradeStyling(t *testing.T) {
	savedSec, savedDiv := secondary, divider
	defer func() { secondary, divider = savedSec, savedDiv }()
	secondary, divider = newDimStyle(sgrDim, sgrOff), newDimStyle(sgrDim, sgrOff)

	_, _, m, update := newFixtureModel(t)

	// Color replies alone never upgrade: the profile is not truecolor yet.
	update(tea.ForegroundColorMsg{Color: color.RGBA{R: 255, G: 0, B: 128, A: 255}})
	update(tea.BackgroundColorMsg{Color: color.RGBA{R: 0, G: 0, B: 0, A: 255}})
	if secondary.on != sgrDim || divider.on != sgrDim {
		t.Fatal("blends applied without a truecolor profile")
	}
	if !m.hasDark {
		t.Fatal("black background did not mark dark")
	}

	// A non-truecolor profile keeps the fallback even with both colors known.
	update(tea.ColorProfileMsg{Profile: colorprofile.ANSI256})
	if secondary.on != sgrDim {
		t.Fatalf("blends on ANSI256 profile: %q", secondary.on)
	}

	// Truecolor plus both colors upgrades the blends: fg=(255,0,128),
	// bg=(0,0,0) gives secondary 153;0;77 and divider 102;0;51.
	update(tea.ColorProfileMsg{Profile: colorprofile.TrueColor})
	if secondary.on != "\x1b[38;2;153;0;77m" {
		t.Fatalf("secondary blend = %q", secondary.on)
	}
	if divider.on != "\x1b[38;2;102;0;51m" {
		t.Fatalf("divider blend = %q", divider.on)
	}

	// Duplicate and late replies are idempotent.
	update(tea.ForegroundColorMsg{Color: color.RGBA{R: 255, G: 0, B: 128, A: 255}})
	update(tea.BackgroundColorMsg{Color: color.RGBA{R: 0, G: 0, B: 0, A: 255}})
	if secondary.on != "\x1b[38;2;153;0;77m" {
		t.Fatalf("late reply changed styling: %q", secondary.on)
	}

	// A light background flips the composer hint polarity.
	update(tea.BackgroundColorMsg{Color: color.RGBA{R: 255, G: 255, B: 255, A: 255}})
	if m.hasDark {
		t.Fatal("white background still marked dark")
	}

	// Nil color replies carry no usable value and are ignored entirely.
	secondary, divider = newDimStyle(sgrDim, sgrOff), newDimStyle(sgrDim, sgrOff)
	_, _, m2, update2 := newFixtureModel(t)
	update2(tea.ForegroundColorMsg{})
	update2(tea.BackgroundColorMsg{})
	if secondary.on != sgrDim || m2.haveFG || m2.haveBG {
		t.Fatal("nil color reply was not ignored")
	}

	// White on black through the full message path gives the 60/40 blend.
	update2(tea.ColorProfileMsg{Profile: colorprofile.TrueColor})
	update2(tea.ForegroundColorMsg{Color: color.RGBA{R: 255, G: 255, B: 255, A: 255}})
	update2(tea.BackgroundColorMsg{Color: color.RGBA{R: 0, G: 0, B: 0, A: 255}})
	if secondary.on != "\x1b[38;2;153;153;153m" {
		t.Fatalf("white-on-black secondary = %q", secondary.on)
	}
}

// copyFixture builds a session exercising every copy path: a multiline
// Markdown user message with indented code and Unicode, an assistant
// message, and a tool group holding a success, a failure, a pending call
// and a recorded-empty result.
func copyFixture(t *testing.T) (*harness.Store, *harness.Engine, *model, func(tea.Msg)) {
	t.Helper()
	store, engine, m, update := newFixtureModel(t)
	sid := m.engine.Session.ID
	app := func(kind string, data any) { appendFixture(t, store, sid, "run-c", kind, data) }

	userText := "First **bold** line\n\n\tindented code\n    fenced:\n```\ngo run main.go\n```\n\nUnicode: héllo →  🦊\n\ttab\there"
	app("message", harness.Message{Role: "user", Content: userText})
	app("message", harness.Message{Role: "assistant", Content: "Answer with `code` and\n\n- list item"})

	ok := fixtureCall("ok1", "read", `{"path":"a.txt"}`)
	bad := fixtureCall("bad1", "bash", `{"command":"false"}`)
	pend := fixtureCall("pend1", "write", `{"path":"b.txt"}`)
	empty := fixtureCall("empty1", "edit", `{"path":"c.txt"}`)
	ws := fixtureCall("ws1", "grep", `{"pattern":"x"}`)
	app("message", harness.Message{Role: "assistant", ToolCalls: []harness.ToolCall{ok, bad, pend, empty, ws}})
	for _, c := range []harness.ToolCall{ok, bad, pend, empty, ws} {
		app("tool_start", c)
	}
	app("message", harness.Message{Role: "tool", ToolCallID: "ok1", Content: "ok output\nline two"})
	app("tool_outcome", harness.ToolOutcome{CallID: "ok1", Outcome: "success"})
	app("message", harness.Message{Role: "tool", ToolCallID: "bad1", Content: "boom\n\x1b[31mred\x1b[0m tail"})
	app("tool_outcome", harness.ToolOutcome{CallID: "bad1", Outcome: "error"})
	// pend1: started, never recorded.
	app("message", harness.Message{Role: "tool", ToolCallID: "empty1", Content: ""})
	app("tool_outcome", harness.ToolOutcome{CallID: "empty1", Outcome: "success"})
	// ws1: recorded whitespace-only output — real payload, not "empty".
	app("message", harness.Message{Role: "tool", ToolCallID: "ws1", Content: "\n\t  \n"})
	app("tool_outcome", harness.ToolOutcome{CallID: "ws1", Outcome: "success"})
	update(tick{})
	// Copy targets live on individual tool rows, which render only inside
	// an open group.
	for _, g := range m.doc.groups {
		m.groupOpen[g.key] = true
	}
	m.contentDirty = true
	m.refresh()
	return store, engine, m, update
}

// copyHits returns every rendered Copy target in row order.
func copyHits(m *model) []*copyHit {
	var out []*copyHit
	for i := range m.rows {
		if h := m.rows[i].ref.copy; h != nil {
			out = append(out, h)
		}
	}
	return out
}

// payloadOf resolves a rendered hit to its exact source payload.
func payloadOf(t *testing.T, h *copyHit) string {
	t.Helper()
	payload, notice, ok := copyPayload(h)
	if !ok {
		t.Fatalf("copy target not copyable: %q", notice)
	}
	return payload
}

func TestCopyPayloadsExact(t *testing.T) {
	_, _, m, _ := copyFixture(t)
	hits := copyHits(m)
	if len(hits) != 6 { // user, assistant + ok, bad, empty, ws tool rows
		t.Fatalf("copy targets = %d, want 6 (pending tool excluded)", len(hits))
	}
	var userHit, asstHit *copyHit
	var toolPayloads []string
	for _, h := range hits {
		switch {
		case h.msg != nil && strings.HasPrefix(h.msg.text, "First **bold**"):
			userHit = h
		case h.msg != nil:
			asstHit = h
		case h.tool != nil:
			// The recorded-empty result renders a target that reports
			// instead of copying; skip it here (covered separately).
			if payload, _, ok := copyPayload(h); ok {
				toolPayloads = append(toolPayloads, payload)
			}
		}
	}
	if userHit == nil || asstHit == nil {
		t.Fatal("message copy targets missing")
	}
	// The payload is the stored source: Markdown, fences, indentation,
	// tabs, Unicode and newlines survive byte for byte.
	wantUser := "First **bold** line\n\n\tindented code\n    fenced:\n```\ngo run main.go\n```\n\nUnicode: héllo →  🦊\n\ttab\there"
	if got := payloadOf(t, userHit); got != wantUser {
		t.Fatalf("user payload mismatch:\n got %q\nwant %q", got, wantUser)
	}
	wantAsst := "Answer with `code` and\n\n- list item"
	if got := payloadOf(t, asstHit); got != wantAsst {
		t.Fatalf("assistant payload mismatch: %q", got)
	}
	// Failed results copy like successes; ANSI inside the result is
	// stripped by the shared sanitizer without touching newlines.
	joined := strings.Join(toolPayloads, "\x00")
	for _, want := range []string{"ok output\nline two", "boom\nred tail"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("tool payloads missing %q: %q", want, toolPayloads)
		}
	}
	if strings.Contains(joined, "\x1b") {
		t.Fatal("tool payload retained terminal escapes")
	}
}

func TestCopyPendingAndEmptyResults(t *testing.T) {
	_, _, m, _ := copyFixture(t)
	var pending, empty, ws *toolCall
	for _, g := range m.doc.groups {
		for _, c := range g.tools {
			switch c.id {
			case "pend1":
				pending = c
			case "empty1":
				empty = c
			case "ws1":
				ws = c
			}
		}
	}
	if pending == nil || empty == nil || ws == nil {
		t.Fatal("fixture tools missing")
	}
	// Pending: no Copy affordance was rendered and the payload path reports
	// instead of copying.
	for _, h := range copyHits(m) {
		if h.tool == pending {
			t.Fatal("pending tool rendered a Copy target")
		}
	}
	if _, notice, ok := copyPayload(&copyHit{tool: pending}); ok || notice != "No result recorded yet" {
		t.Fatalf("pending payload = ok %v notice %q", ok, notice)
	}
	// Recorded empty result: the affordance exists (hasResult) but reports
	// "Result is empty" without producing a payload.
	var emptyHit *copyHit
	for _, h := range copyHits(m) {
		if h.tool == empty {
			emptyHit = h
		}
	}
	if emptyHit == nil {
		t.Fatal("recorded-empty result rendered no Copy target")
	}
	if _, notice, ok := copyPayload(emptyHit); ok || notice != "Result is empty" {
		t.Fatalf("empty payload = ok %v notice %q", ok, notice)
	}
	// A recorded whitespace-only result is nonempty payload: it must copy
	// byte for byte rather than report "Result is empty".
	var wsHit *copyHit
	for _, h := range copyHits(m) {
		if h.tool == ws {
			wsHit = h
		}
	}
	if wsHit == nil {
		t.Fatal("whitespace-only result rendered no Copy target")
	}
	payload, notice, ok := copyPayload(wsHit)
	if !ok || notice != "" || payload != "\n\t  \n" {
		t.Fatalf("whitespace payload = %q ok %v notice %q, want exact \n\t  \n", payload, ok, notice)
	}
}

func TestCopyKeyboardAndMouse(t *testing.T) {
	_, _, m, update := copyFixture(t)

	// Composer focus: 'c' is ordinary text.
	update(tea.KeyPressMsg{Text: "c", Code: 'c'})
	if m.draft.Value() != "c" {
		t.Fatalf("composer 'c' not typed: %q", m.draft.Value())
	}
	m.draft.Reset()

	// History focus: select the user message and copy with 'c'.
	update(tea.KeyPressMsg{Code: tea.KeyTab})
	isUser := func() bool {
		e := m.selected()
		return e != nil && e.kind == navMessage && strings.HasPrefix(e.msg.text, "First")
	}
	for i := 0; i <= len(m.nav) && !isUser(); i++ {
		update(tea.KeyPressMsg{Code: tea.KeyUp})
	}
	if !isUser() {
		t.Fatalf("selected %v, want user message", m.selected())
	}
	before := m.draft.Value()
	followBefore := m.follow
	yOff := m.view.YOffset()
	next, cmd := m.Update(tea.KeyPressMsg{Text: "c", Code: 'c'})
	*m = next.(model)
	if cmd == nil {
		t.Fatal("'c' on a message produced no clipboard command")
	}
	if !strings.Contains(m.statusRow(m.width), "Copy request sent") {
		t.Fatalf("status row missing copy feedback: %q", m.statusRow(m.width))
	}
	if m.draft.Value() != before || m.follow != followBefore || m.view.YOffset() != yOff {
		t.Fatal("copy disturbed draft, follow or scroll position")
	}

	// Group header: 'c' explains an individual result must be selected.
	for _, n := range m.nav {
		if n.kind == navGroup {
			m.selKey = n.key()
			break
		}
	}
	next, cmd = m.Update(tea.KeyPressMsg{Text: "c", Code: 'c'})
	*m = next.(model)
	// The history hints are wider now, so at this width the status row
	// ellipsizes the notice; the flashed feedback itself is what matters.
	if cmd != nil || !strings.Contains(m.notice, "individual result") {
		t.Fatalf("group 'c' = cmd %v notice %q", cmd != nil, m.notice)
	}

	// Mouse: click the Copy zone of the assistant message's first row.
	msgRow, toolRow := -1, -1
	for i := range m.rows {
		if h := m.rows[i].ref.copy; h != nil {
			if h.msg != nil && strings.HasPrefix(h.msg.text, "Answer") && msgRow < 0 {
				msgRow = i
			}
			if h.tool != nil && h.tool.id == "ok1" && toolRow < 0 {
				toolRow = i
			}
		}
	}
	if msgRow < 0 || toolRow < 0 {
		t.Fatal("rendered copy rows not found")
	}
	// Scroll to the bottom so both rows are on screen, then click via
	// Update with real coordinates inside the copy zone.
	m.view.GotoBottom()
	hit := m.rows[msgRow].ref.copy
	sy := msgRow - m.view.YOffset()
	if sy < 0 || sy >= m.view.Height() {
		t.Fatalf("message row %d not visible (offset %d height %d)", msgRow, m.view.YOffset(), m.view.Height())
	}
	groupOpenBefore := m.groupOpen[m.doc.groups[0].key]
	resultOpenBefore := m.resultOpen["run-c|ok1"]
	update(tea.MouseMotionMsg{X: 4, Y: sy + 1})
	next, cmd = m.Update(tea.MouseClickMsg{Button: tea.MouseLeft, X: hit.x0 + 1, Y: sy})
	*m = next.(model)
	if cmd == nil {
		t.Fatal("copy-zone click produced no clipboard command")
	}
	if m.groupOpen[m.doc.groups[0].key] != groupOpenBefore || m.resultOpen["run-c|ok1"] != resultOpenBefore {
		t.Fatal("copy click toggled disclosure")
	}
	if m.focus != focusHistory {
		t.Fatal("copy click changed keyboard focus")
	}

	// Click the same tool row OUTSIDE the copy zone still toggles its result.
	sy = toolRow - m.view.YOffset()
	if sy < 0 || sy >= m.view.Height() {
		t.Fatalf("tool row %d not visible", toolRow)
	}
	th := m.rows[toolRow].ref.copy
	next, _ = m.Update(tea.MouseClickMsg{Button: tea.MouseLeft, X: th.x0 - 2, Y: sy})
	*m = next.(model)
	if m.resultOpen["run-c|ok1"] == resultOpenBefore {
		t.Fatal("click outside Copy zone did not toggle the tool result")
	}
}

func TestCopyNavigationStability(t *testing.T) {
	store, engine, m, update := copyFixture(t)
	sid := engine.Session.ID

	// Select the user message by its stable record-sequence key.
	update(tea.KeyPressMsg{Code: tea.KeyTab})
	var userKey string
	for _, n := range m.nav {
		if n.kind == navMessage && strings.HasPrefix(n.msg.text, "First") {
			userKey = n.key()
		}
	}
	if userKey == "" {
		t.Fatal("user message nav key missing")
	}
	m.selKey = userKey
	m.contentDirty = true
	m.refresh()

	// Resize and append output: the same record identity must still select.
	update(tea.WindowSizeMsg{Width: 100, Height: 30})
	if m.selected() == nil || m.selected().key() != userKey {
		t.Fatalf("resize lost message selection: %q", m.selKey)
	}
	appendFixture(t, store, sid, "run-c", "message", harness.Message{Role: "assistant", Content: "appended later"})
	update(tick{})
	if m.selected() == nil || m.selected().key() != userKey {
		t.Fatalf("append lost message selection: %q", m.selKey)
	}
	if e := m.selected(); e == nil || e.row < 0 || e.rowEnd < e.row {
		t.Fatalf("selected message rows invalid: %+v", e)
	}

	// Disclosure arrows are inert on message entries.
	update(tea.KeyPressMsg{Code: tea.KeyRight})
	update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if m.selected() == nil || m.selected().key() != userKey {
		t.Fatalf("disclosure keys moved message selection: %q", m.selKey)
	}
}

func TestCopyNarrowWidth(t *testing.T) {
	_, _, m, update := copyFixture(t)
	// Shrink below the affordance threshold: no Copy targets, prose wraps
	// at full width again.
	update(tea.WindowSizeMsg{Width: 20, Height: 24})
	if n := len(copyHits(m)); n != 0 {
		t.Fatalf("narrow width kept %d copy targets", n)
	}
	for _, row := range m.rows {
		if w := ansi.StringWidth(row.text); w > 20 {
			t.Fatalf("row exceeds narrow width: %d %q", w, row.text)
		}
	}
	// At a usable width the hint renders inside the reserved margin.
	update(tea.WindowSizeMsg{Width: 40, Height: 24})
	if n := len(copyHits(m)); n != 6 {
		t.Fatalf("width 40 copy targets = %d, want 6", n)
	}
	m.view.GotoTop()
	update(tea.MouseMotionMsg{X: 3, Y: 1})
	found := false
	for _, row := range strings.Split(m.View().Content, "\n") {
		if strings.Contains(row, "copy") {
			found = true
			if w := ansi.StringWidth(row); w > 40 {
				t.Fatalf("copy row exceeds width: %d %q", w, row)
			}
		}
	}
	if !found {
		t.Fatal("no rendered Copy label at width 40")
	}
}

func TestCopyHoverVisibility(t *testing.T) {
	_, _, m, update := copyFixture(t)
	update(tea.WindowSizeMsg{Width: 80, Height: 60})
	m.view.GotoTop()
	m.draft.SetValue("UNSENT DRAFT")
	baseline, stable := m.View().Content, m.stable
	if strings.Contains(baseline, "copy") || m.View().MouseMode != tea.MouseModeAllMotion {
		t.Fatal("default view must hide Copy and request all motion")
	}
	var message, tool navEntry
	for _, n := range m.nav {
		if n.kind == navMessage && n.msg.kind == blockUser {
			message = n
		}
		if n.kind == navTool && n.tool.id == "ok1" {
			tool = n
		}
	}
	assertLabels := func(rows ...int) {
		t.Helper()
		lines := strings.Split(m.View().Content, "\n")
		for y := 0; y < m.view.Height(); y++ {
			want := false
			for _, row := range rows {
				want = want || row == y+m.view.YOffset()
			}
			if got := strings.Contains(ansi.Strip(lines[y]), " copy"); got != want {
				t.Fatalf("Copy visibility at screen row %d = %v, want %v", y, got, want)
			}
		}
	}
	// A hidden gutter click is inert, not a copy or a disclosure click.
	next, cmd := m.Update(tea.MouseClickMsg{Button: tea.MouseLeft, X: 78, Y: tool.row})
	*m = next.(model)
	if cmd != nil || m.resultOpen[tool.key()] {
		t.Fatal("invisible Copy accepted a click or toggled disclosure")
	}
	// Any continuation row and any column in the owning message reveals it.
	update(tea.MouseMotionMsg{X: 0, Y: message.rowEnd})
	assertLabels(message.row)
	if strings.Contains(m.View().Content, "\x1b[4mcopy") {
		t.Fatal("hovering message body underlined Copy")
	}
	hit := m.rows[message.row].ref.copy
	for _, x := range []int{hit.x0, hit.x0 + 1, hit.x1 - 1, hit.x1} {
		update(tea.MouseMotionMsg{X: x, Y: message.row})
		want := x > hit.x0 && x < hit.x1
		if got := strings.Contains(m.View().Content, "\x1b[4mcopy\x1b[24m"); got != want {
			t.Fatalf("Copy underline at x=%d = %v, want %v", x, got, want)
		}
	}
	if m.stable != stable || m.focus != focusComposer || m.draft.Value() != "UNSENT DRAFT" {
		t.Fatal("hover changed layout, focus or draft")
	}
	update(tea.MouseMotionMsg{X: 79, Y: message.rowEnd + 1})
	assertLabels()
	update(tea.MouseMotionMsg{X: 2, Y: tool.row})
	assertLabels(tool.row)
	// Expanded result bodies belong to their tool, including blank output rows.
	update(tea.MouseClickMsg{Button: tea.MouseLeft, X: 2, Y: tool.row})
	update(tea.MouseMotionMsg{X: 1, Y: tool.row + 2})
	assertLabels(tool.row)
	update(tea.MouseMotionMsg{X: 1, Y: m.view.Height() + 2})
	assertLabels()
	// Keyboard selection remains visible independently of hover and is hidden
	// again when focus returns to the draft.
	update(tea.KeyPressMsg{Code: tea.KeyTab})
	for m.selected().key() != message.key() {
		update(tea.KeyPressMsg{Code: tea.KeyUp})
	}
	assertLabels(message.row)
	update(tea.KeyPressMsg{Code: tea.KeyEscape})
	assertLabels()
	// Narrow displays retain keyboard copying without a visible gutter.
	update(tea.WindowSizeMsg{Width: 23, Height: 60})
	assertLabels()
	update(tea.KeyPressMsg{Code: tea.KeyTab})
	next, cmd = m.Update(tea.KeyPressMsg{Text: "c", Code: 'c'})
	*m = next.(model)
	if cmd == nil {
		t.Fatal("narrow history selection lost keyboard copy")
	}
}

func TestCopyStationaryPointer(t *testing.T) {
	store, engine, m, update := newFixtureModel(t)
	for _, text := range []string{"A", "B", "C", "D", "E", "F"} {
		appendFixture(t, store, engine.Session.ID, "stationary", "message", harness.Message{Role: "assistant", Content: text})
	}
	update(tea.WindowSizeMsg{Width: 80, Height: 9}) // five history rows
	update(tea.MouseMotionMsg{X: 3, Y: 0})
	assertTop := func(text string, visible bool) {
		t.Helper()
		line := ansi.Strip(strings.Split(m.View().Content, "\n")[0])
		if strings.TrimSpace(strings.TrimSuffix(line, "copy")) != text || strings.HasSuffix(line, "copy") != visible {
			t.Fatalf("top row = %q, want %q with Copy=%v", line, text, visible)
		}
	}
	assertTop("◈ D", true)
	// Appending moves following content beneath the stationary pointer.
	appendFixture(t, store, engine.Session.ID, "stationary", "message", harness.Message{Role: "assistant", Content: "G"})
	update(tick{})
	assertTop("◈ E", true)
	update(tea.KeyPressMsg{Code: tea.KeyPgUp})
	assertTop("", false)
	update(tea.KeyPressMsg{Code: tea.KeyPgUp})
	assertTop("◈ A", true)
	update(tea.MouseWheelMsg{Button: tea.MouseWheelDown, X: 3, Y: 0})
	assertTop("", false)
	update(tea.MouseWheelMsg{Button: tea.MouseWheelDown, X: 3, Y: 0})
	assertTop("◈ D", true)
	update(tea.WindowSizeMsg{Width: 23, Height: 9})
	assertTop("◈ D", false)
	update(tea.WindowSizeMsg{Width: 80, Height: 9})
	assertTop("◈ D", true)
}

// copyPayload is source-faithful regardless of rendered size: content far
// beyond the viewport copies whole, control bytes are stripped by the
// shared sanitizer, and layout whitespace is never added.
func TestCopyPayloadLongAndSanitized(t *testing.T) {
	long := strings.Repeat("line with\ttab and  spaces\n", 400) + "tail\n"
	payload, _, ok := copyPayload(&copyHit{msg: &block{kind: blockAssistant, text: long}})
	if !ok || payload != long {
		t.Fatalf("long message payload mismatch: ok=%v len=%d want %d", ok, len(payload), len(long))
	}
	res := "head\n\x1b[1m\x07mid\x1b[0m\n\tindented\n" + strings.Repeat("x", 9000)
	payload, _, ok = copyPayload(&copyHit{tool: &toolCall{id: "t", hasResult: true, result: res}})
	if !ok {
		t.Fatal("long result not copyable")
	}
	want := "head\nmid\n\tindented\n" + strings.Repeat("x", 9000)
	if payload != want {
		t.Fatalf("sanitized result mismatch: %q", payload[:40])
	}
	if strings.ContainsAny(payload, "\x00\x07") || strings.Contains(payload, "\x1b") {
		t.Fatal("control sequences survived sanitization")
	}
}

// A whitespace-only recorded result is real content, not an empty one:
// newlines, tabs and spaces are meaningful payload bytes and must be
// preserved exactly rather than reported as "Result is empty". Only a
// zero-length sanitized payload reports empty.
func TestCopyPayloadWhitespaceOnlyResult(t *testing.T) {
	res := "\n\t  \n"
	payload, notice, ok := copyPayload(&copyHit{tool: &toolCall{id: "ws", hasResult: true, result: res}})
	if !ok || notice != "" {
		t.Fatalf("whitespace-only result = ok %v notice %q", ok, notice)
	}
	if payload != res {
		t.Fatalf("whitespace payload mismatch: got %q want %q", payload, res)
	}
	// The same distinction applies to messages.
	msg := " \n\t "
	payload, _, ok = copyPayload(&copyHit{msg: &block{kind: blockUser, text: msg}})
	if !ok || payload != msg {
		t.Fatalf("whitespace message payload = ok %v payload %q", ok, payload)
	}
	// Zero-length after sanitization is still genuinely empty.
	if _, notice, ok = copyPayload(&copyHit{tool: &toolCall{id: "e", hasResult: true, result: ""}}); ok || notice != "Result is empty" {
		t.Fatalf("empty result = ok %v notice %q", ok, notice)
	}
	// Content that sanitizes to nothing (ANSI/control only) is empty too.
	if _, notice, ok = copyPayload(&copyHit{tool: &toolCall{id: "a", hasResult: true, result: "\x1b[31m\x07\x1b[0m"}}); ok || notice != "Result is empty" {
		t.Fatalf("sanitized-empty result = ok %v notice %q", ok, notice)
	}
	// Pending tools still report before any payload check.
	if _, notice, ok = copyPayload(&copyHit{tool: &toolCall{id: "p"}}); ok || notice != "No result recorded yet" {
		t.Fatalf("pending result = ok %v notice %q", ok, notice)
	}
}
