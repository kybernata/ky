package tui

import (
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"charm.land/bubbles/v2/viewport"
	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/kybernata/ky/application"
	"github.com/kybernata/ky/internal/harness"
)

// pickerSource is an offline catalog: every choice lists with its declared
// metadata, exactly the pairs Select resolves apply, and everything else
// refuses with the vocabulary a real catalog uses. No request ever leaves
// these tests; switching is offline.
type pickerSource struct{}

func intPtr(n int) *int { return &n }

func (pickerSource) Choices() []harness.ModelChoice {
	return []harness.ModelChoice{
		{
			Provider: "acme", ProviderDisplayName: "Acme Gateway",
			Model: "alpha", ModelDisplayName: "Alpha", Supported: true,
			Limits:   harness.ModelLimits{ContextWindow: 1_000_000, MaxOutput: 128_000},
			Defaults: harness.ModelDefaults{MaxOutput: intPtr(8_000), CompactOutput: 4_000},
			Origin:   harness.ModelOrigin{Source: "user", Path: "/home/op/.config/ky/models.yaml"},
		},
		{
			Provider: "acme", ProviderDisplayName: "Acme Gateway",
			Model: "beta", Supported: true,
			// No limits or defaults declared: both print as unknown/absent,
			// never as zero.
		},
		{
			Provider: "acme", Model: "gamma",
			Supported: false, // listed, but applying it refuses
		},
	}
}

func (pickerSource) Select(provider, model string) (harness.ModelSelection, error) {
	if provider == "" {
		if model != "direct-new" {
			return harness.ModelSelection{}, fmt.Errorf("models: direct model %q is not available", model)
		}
		return harness.ModelSelection{Provider: harness.Provider{Model: "direct-new"}}, nil
	}
	if provider != "acme" || model != "beta" {
		return harness.ModelSelection{}, fmt.Errorf("models: provider %q model %q is not defined", provider, model)
	}
	return harness.ModelSelection{Provider: harness.Provider{Name: "acme", Model: "beta"}}, nil
}

// pickerSourceEmpty lists nothing but resolves the direct route's free-text
// IDs: the cold-catalog case where models.yaml is absent or empty.
type pickerSourceEmpty struct{}

func (pickerSourceEmpty) Choices() []harness.ModelChoice { return nil }

func (pickerSourceEmpty) Select(provider, model string) (harness.ModelSelection, error) {
	if provider != "" || model != "solo" {
		return harness.ModelSelection{}, fmt.Errorf("models: provider %q model %q is not defined", provider, model)
	}
	return harness.ModelSelection{Provider: harness.Provider{Model: "solo"}}, nil
}

func pickerModel(t *testing.T, provider, modelID string, source harness.ModelSource) (*harness.Engine, *harness.Store, model) {
	t.Helper()
	store, err := harness.OpenStore(t.TempDir(), true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	session, err := store.Create(t.TempDir(), modelID)
	if err != nil {
		t.Fatal(err)
	}
	engine, err := harness.NewEngine(store, harness.Provider{Name: provider, Model: modelID}, session)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = engine.Close() })
	// The engine reads the session pair from the store; the launch path writes
	// the provider there, and this fixture mirrors that the direct way.
	engine.Session.Provider = provider
	engine.ModelSource = source
	m := model{engine: engine, draft: newDraft(true), view: viewport.New(viewport.WithWidth(80), viewport.WithHeight(8)), width: 80, follow: true}
	return engine, store, m
}

func updateModel(t *testing.T, m *model, msg tea.Msg) {
	t.Helper()
	next, _ := (*m).Update(msg)
	*m = next.(model)
}

func sheet(t *testing.T, m *model) string {
	t.Helper()
	return ansi.Strip(m.View().Content)
}

func TestIntegrationStatusSheetPreservesDraftAndFits(t *testing.T) {
	for _, size := range [][2]int{{100, 20}, {40, 10}} {
		engine, store, m := pickerModel(t, "acme", "alpha", pickerSource{})
		m.draft.SetValue("unsent draft")
		updateModel(t, &m, tea.WindowSizeMsg{Width: size[0], Height: size[1]})
		updateModel(t, &m, tea.KeyPressMsg{Code: tea.KeyF9})
		if view := sheet(t, &m); !strings.Contains(view, "No integrations attached.") {
			t.Fatalf("missing detached state: %s", view)
		}
		engine.ReportIntegration("herdr", application.IntegrationStatus{Attached: true, Resume: "omitted", ReasonCode: "not_on_path", Reason: strings.Repeat("long local path ", 10)})
		updateModel(t, &m, tick{})
		view := sheet(t, &m)
		if !strings.Contains(view, "herdr") || !strings.Contains(view, "omitted") {
			t.Fatalf("status did not refresh: %s", view)
		}
		for _, line := range strings.Split(view, "\n") {
			if ansi.StringWidth(line) > size[0] {
				t.Fatalf("overflow: %q", line)
			}
		}
		if len(strings.Split(view, "\n")) > size[1] {
			t.Fatalf("sheet overflowed terminal: %s", view)
		}
		typeKeys(t, &m, "ignored")
		updateModel(t, &m, tea.KeyPressMsg{Code: tea.KeyEnter})
		updateModel(t, &m, tea.KeyPressMsg{Code: tea.KeyDown})
		updateModel(t, &m, tea.KeyPressMsg{Code: tea.KeyEsc})
		if m.draft.Value() != "unsent draft" {
			t.Fatal("status sheet edited the draft")
		}
		history, err := store.History(engine.Session.ID)
		if err != nil || len(history) != 0 {
			t.Fatalf("sheet submitted a message: %v, %v", history, err)
		}
	}
}

func typeKeys(t *testing.T, m *model, text string) {
	t.Helper()
	for _, r := range text {
		updateModel(t, m, tea.KeyPressMsg{Text: string(r), Code: rune(r)})
	}
}

func backspace(t *testing.T, m *model, n int) {
	t.Helper()
	for i := 0; i < n; i++ {
		updateModel(t, m, tea.KeyPressMsg{Code: tea.KeyBackspace})
	}
}

func TestModelPickerRendersCatalogMetadata(t *testing.T) {
	_, _, m := pickerModel(t, "acme", "alpha", pickerSource{})
	updateModel(t, &m, tea.WindowSizeMsg{Width: 120, Height: 15})
	updateModel(t, &m, tea.KeyPressMsg{Code: tea.KeyF7})
	if m.picker == nil {
		t.Fatal("F7 did not open the model sheet")
	}
	view := sheet(t, &m)
	// Labels pair with their exact IDs; the live pair is marked; declared
	// sizes print compactly and undeclared ones say unknown.
	for _, want := range []string{
		"Switch model",
		"Alpha (alpha) · Acme Gateway (acme)",
		"beta · Acme Gateway (acme)",
		"ctx 1M · out 128k",
		"defaults max-out 8k, summary 4k",
		"ctx unknown · out unknown",
		"gamma · acme",
		"unsupported",
		"current",
		"catalog: user /home/op/.config/ky/models.yaml",
	} {
		if !strings.Contains(view, want) {
			t.Fatalf("sheet missing %q:\n%s", want, view)
		}
	}
	// Unknown limits never print as zero.
	if strings.Contains(view, "ctx 0") || strings.Contains(view, "out 0") {
		t.Fatalf("zero limit rendered:\n%s", view)
	}
	// A catalog session gets no direct-ID row.
	if strings.Contains(view, "direct model ID") {
		t.Fatalf("catalog route offered the direct-ID row:\n%s", view)
	}
}

func TestModelPickerSwitchesCancelsAndRefuses(t *testing.T) {
	engine, store, m := pickerModel(t, "acme", "alpha", pickerSource{})
	m.draft.SetValue("UNSENT DRAFT")
	updateModel(t, &m, tea.WindowSizeMsg{Width: 80, Height: 15})
	// F7 opens the sheet: the live pair is marked current.
	updateModel(t, &m, tea.KeyPressMsg{Code: tea.KeyF7})
	if m.picker == nil {
		t.Fatal("F7 did not open the model sheet")
	}
	view := sheet(t, &m)
	if !strings.Contains(view, "Alpha (alpha) · Acme Gateway (acme)") || !strings.Contains(view, "current") {
		t.Fatalf("sheet render:\n%s", view)
	}
	// The sheet is modal: typing filters the catalog and edits no draft, and
	// no key submits while it is open.
	typeKeys(t, &m, "x")
	updateModel(t, &m, tea.KeyPressMsg{Code: tea.KeyTab})
	if m.draft.Value() != "UNSENT DRAFT" {
		t.Fatal("the model sheet leaked a keystroke into the draft")
	}
	if m.picker.filter != "x" {
		t.Fatalf("keystroke did not filter: %q", m.picker.filter)
	}
	backspace(t, &m, 1)
	if m.picker.filter != "" {
		t.Fatal("backspace did not clear the filter")
	}
	// Move to beta and switch; feedback names the applied pair.
	updateModel(t, &m, tea.KeyPressMsg{Code: tea.KeyDown})
	updateModel(t, &m, tea.KeyPressMsg{Code: tea.KeyEnter})
	if m.picker != nil {
		t.Fatal("selection did not close the model sheet")
	}
	if engine.Session.Model != "beta" || engine.Provider.Model != "beta" {
		t.Fatalf("switch did not apply: %+v", engine.Session)
	}
	view = sheet(t, &m)
	// The notice names the applied pair with its catalog labels; at this
	// width the status row truncates the tail, so assert the surviving head.
	if !strings.Contains(view, "switched to beta") {
		t.Fatalf("missing switch feedback:\n%s", view)
	}
	// The footer reads the live pair under the engine lock and shows the IDs
	// when the catalog declares no labels for them.
	if !strings.Contains(view, "beta · acme") {
		t.Fatalf("footer did not follow the switch:\n%s", view)
	}
	if m.draft.Value() != "UNSENT DRAFT" {
		t.Fatal("switching disturbed the draft")
	}
	// Esc cancels without switching.
	updateModel(t, &m, tea.KeyPressMsg{Code: tea.KeyF7})
	if m.picker == nil || m.picker.index != 1 {
		t.Fatalf("reopen did not land on the live pair: %+v", m.picker)
	}
	updateModel(t, &m, tea.KeyPressMsg{Code: tea.KeyEsc})
	if m.picker != nil || engine.Session.Model != "beta" {
		t.Fatal("Esc did not cancel cleanly")
	}
	// A refused pair surfaces the resolver's error verbatim and changes nothing.
	updateModel(t, &m, tea.KeyPressMsg{Code: tea.KeyF7})
	updateModel(t, &m, tea.KeyPressMsg{Code: tea.KeyUp})
	updateModel(t, &m, tea.KeyPressMsg{Code: tea.KeyEnter})
	if m.picker != nil {
		t.Fatal("a refused selection left the sheet open")
	}
	if m.error == "" || !strings.Contains(m.error, `provider "acme" model "alpha" is not defined`) {
		t.Fatalf("refusal feedback = %q", m.error)
	}
	if engine.Session.Model != "beta" {
		t.Fatal("a refused switch changed the pair")
	}
	// No draft text was ever submitted: the sheet never routes Enter to the
	// composer, and switching itself journals no message.
	records, err := store.History(engine.Session.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range records {
		if r.Kind == "message" {
			t.Fatalf("draft text reached model input: %s", r.Data)
		}
	}
	if m.draft.Value() != "UNSENT DRAFT" {
		t.Fatal("refusal disturbed the draft")
	}
}

func TestModelPickerFiltersAcrossIDsAndLabels(t *testing.T) {
	engine, _, m := pickerModel(t, "acme", "alpha", pickerSource{})
	updateModel(t, &m, tea.WindowSizeMsg{Width: 120, Height: 15})
	updateModel(t, &m, tea.KeyPressMsg{Code: tea.KeyF7})
	// A label fragment matches the entries that declare it: alpha and beta
	// carry the "Acme Gateway" provider label, gamma declares none.
	typeKeys(t, &m, "gateway")
	if got := m.picker.visible(); len(got) != 2 {
		t.Fatalf("provider label filter = %d rows", len(got))
	}
	if view := sheet(t, &m); strings.Contains(view, "gamma") {
		t.Fatalf("unlabeled entry survived a label filter:\n%s", view)
	}
	// The pair form matches the exact wire names.
	backspace(t, &m, len("gateway"))
	typeKeys(t, &m, "acme/al")
	if got := m.picker.visible(); len(got) != 1 || got[0].Model != "alpha" {
		t.Fatalf("pair filter = %+v", got)
	}
	// A bare model ID narrows to that entry, and Enter applies it.
	backspace(t, &m, len("acme/al"))
	typeKeys(t, &m, "beta")
	if got := m.picker.visible(); len(got) != 1 || got[0].Model != "beta" {
		t.Fatalf("id filter = %+v", got)
	}
	view := sheet(t, &m)
	if !strings.Contains(view, `"beta"`) || !strings.Contains(view, "beta · Acme Gateway (acme)") {
		t.Fatalf("filtered sheet:\n%s", view)
	}
	if strings.Contains(view, "Alpha (alpha)") || strings.Contains(view, "gamma") {
		t.Fatalf("filter left unmatched rows:\n%s", view)
	}
	updateModel(t, &m, tea.KeyPressMsg{Code: tea.KeyEnter})
	if engine.Session.Model != "beta" {
		t.Fatalf("filtered selection did not apply: %+v", engine.Session)
	}
}

func TestModelPickerFilterHidesEverything(t *testing.T) {
	engine, _, m := pickerModel(t, "acme", "alpha", pickerSource{})
	updateModel(t, &m, tea.WindowSizeMsg{Width: 120, Height: 15})
	updateModel(t, &m, tea.KeyPressMsg{Code: tea.KeyF7})
	typeKeys(t, &m, "zzz")
	view := sheet(t, &m)
	if !strings.Contains(view, "no matches") {
		t.Fatalf("empty filter result:\n%s", view)
	}
	// Enter with no visible row changes nothing and keeps the sheet honest.
	updateModel(t, &m, tea.KeyPressMsg{Code: tea.KeyEnter})
	if m.picker == nil {
		t.Fatal("Enter on an empty filter closed the sheet")
	}
	if engine.Session.Model != "alpha" {
		t.Fatal("empty filter selection changed the pair")
	}
	// Esc cancels the sheet outright; the filter was sheet state and dies
	// with it.
	updateModel(t, &m, tea.KeyPressMsg{Code: tea.KeyEsc})
	if m.picker != nil {
		t.Fatal("Esc did not close the sheet")
	}
	if engine.Session.Model != "alpha" {
		t.Fatal("cancel changed the pair")
	}
}

func TestModelPickerUnsupportedEntryRefusesVerbatim(t *testing.T) {
	engine, _, m := pickerModel(t, "acme", "alpha", pickerSource{})
	updateModel(t, &m, tea.WindowSizeMsg{Width: 120, Height: 15})
	updateModel(t, &m, tea.KeyPressMsg{Code: tea.KeyF7})
	// The unsupported entry renders its status and stays selectable.
	if !strings.Contains(sheet(t, &m), "unsupported") {
		t.Fatalf("unsupported entry missing:\n%s", sheet(t, &m))
	}
	for i := 0; i < 2; i++ {
		updateModel(t, &m, tea.KeyPressMsg{Code: tea.KeyDown})
	}
	updateModel(t, &m, tea.KeyPressMsg{Code: tea.KeyEnter})
	if m.picker != nil {
		t.Fatal("refused selection left the sheet open")
	}
	if !strings.Contains(m.error, `provider "acme" model "gamma" is not defined`) {
		t.Fatalf("unsupported refusal = %q", m.error)
	}
	if engine.Session.Model != "alpha" {
		t.Fatal("unsupported entry changed the pair")
	}
}

func TestModelPickerDirectRouteOffersIDRow(t *testing.T) {
	engine, _, m := pickerModel(t, "", "start-model", pickerSource{})
	m.draft.SetValue("UNSENT DRAFT")
	updateModel(t, &m, tea.WindowSizeMsg{Width: 120, Height: 15})
	updateModel(t, &m, tea.KeyPressMsg{Code: tea.KeyF7})
	if m.picker == nil {
		t.Fatal("F7 did not open the sheet on the direct route")
	}
	view := sheet(t, &m)
	if !strings.Contains(view, "direct model ID — same connection, not a catalog entry") {
		t.Fatalf("direct-ID row missing:\n%s", view)
	}
	// The row sits last: three catalog entries, then the direct row.
	if m.picker.rows() != 4 {
		t.Fatalf("rows = %d; want 4", m.picker.rows())
	}
	for i := 0; i < 3; i++ {
		updateModel(t, &m, tea.KeyPressMsg{Code: tea.KeyDown})
	}
	updateModel(t, &m, tea.KeyPressMsg{Code: tea.KeyEnter})
	if !m.picker.editing {
		t.Fatal("Enter on the direct row did not open the ID entry")
	}
	// Typing edits the buffer, never the draft; Enter applies it.
	typeKeys(t, &m, "direct-new")
	if m.picker.directID != "direct-new" {
		t.Fatalf("direct buffer = %q", m.picker.directID)
	}
	if m.draft.Value() != "UNSENT DRAFT" {
		t.Fatal("direct entry leaked into the draft")
	}
	updateModel(t, &m, tea.KeyPressMsg{Code: tea.KeyEnter})
	if m.picker != nil {
		t.Fatal("direct submission left the sheet open")
	}
	if engine.Session.Model != "direct-new" || engine.Session.Provider != "" {
		t.Fatalf("direct switch did not apply: %+v", engine.Session)
	}
	if !strings.Contains(sheet(t, &m), "switched to direct-new") {
		t.Fatalf("missing direct feedback:\n%s", sheet(t, &m))
	}
	// An unknown ID refuses with no state change.
	updateModel(t, &m, tea.KeyPressMsg{Code: tea.KeyF7})
	for i := 0; i < m.picker.rows()-1; i++ {
		updateModel(t, &m, tea.KeyPressMsg{Code: tea.KeyDown})
	}
	updateModel(t, &m, tea.KeyPressMsg{Code: tea.KeyEnter})
	typeKeys(t, &m, "bogus")
	updateModel(t, &m, tea.KeyPressMsg{Code: tea.KeyEnter})
	if !strings.Contains(m.error, `direct model "bogus" is not available`) {
		t.Fatalf("direct refusal = %q", m.error)
	}
	if engine.Session.Model != "direct-new" {
		t.Fatal("refused direct ID changed the pair")
	}
}

func TestModelPickerEmptyCatalogOffersOnlyDirectRow(t *testing.T) {
	engine, _, m := pickerModel(t, "", "start-model", pickerSourceEmpty{})
	updateModel(t, &m, tea.WindowSizeMsg{Width: 120, Height: 15})
	updateModel(t, &m, tea.KeyPressMsg{Code: tea.KeyF7})
	if m.picker == nil {
		t.Fatal("F7 did not open the sheet for a direct route with no catalog")
	}
	view := sheet(t, &m)
	if !strings.Contains(view, "no catalog configured") || !strings.Contains(view, "direct model ID") {
		t.Fatalf("empty-catalog sheet:\n%s", view)
	}
	if m.picker.rows() != 1 {
		t.Fatalf("rows = %d; want only the direct row", m.picker.rows())
	}
	// The direct row still applies through SelectModel.
	updateModel(t, &m, tea.KeyPressMsg{Code: tea.KeyEnter})
	typeKeys(t, &m, "solo")
	updateModel(t, &m, tea.KeyPressMsg{Code: tea.KeyEnter})
	if engine.Session.Model != "solo" {
		t.Fatalf("direct-only switch did not apply: %+v", engine.Session)
	}
}

func TestModelPickerStatesEmptyCatalog(t *testing.T) {
	// A catalog route with no catalog entries states the absence rather than
	// inventing a list or offering the direct row.
	_, _, m := pickerModel(t, "acme", "alpha", pickerSourceEmpty{})
	updateModel(t, &m, tea.KeyPressMsg{Code: tea.KeyF7})
	if m.picker != nil {
		t.Fatal("an empty catalog opened a sheet on a catalog route")
	}
	if !strings.Contains(sheet(t, &m), "no model catalog configured") {
		t.Fatalf("missing empty-catalog notice:\n%s", sheet(t, &m))
	}
	// No source at all says switching is unconfigured.
	_, _, m = pickerModel(t, "acme", "alpha", nil)
	updateModel(t, &m, tea.KeyPressMsg{Code: tea.KeyF7})
	if m.picker != nil {
		t.Fatal("an unconfigured source opened a sheet")
	}
	if !strings.Contains(sheet(t, &m), "model switching is not configured") {
		t.Fatalf("missing unconfigured notice:\n%s", sheet(t, &m))
	}
}

// roundTripFunc serves provider requests in process, so a pending-switch
// test can hold a run engaged without any listening socket.
type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestPendingSwitchIndicatorAppliesAndNotices(t *testing.T) {
	// The fixture holds the provider request until released, so the run
	// stays engaged while the owner queues a switch through the sheet.
	entered := make(chan struct{})
	release := make(chan struct{})
	transport := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		close(entered)
		select {
		case <-release:
		case <-r.Context().Done():
			return nil, r.Context().Err()
		}
		body := "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"ok\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n"
		return &http.Response{
			StatusCode:    http.StatusOK,
			Header:        http.Header{"Content-Type": []string{"text/event-stream"}},
			Body:          io.NopCloser(strings.NewReader(body)),
			ContentLength: int64(len(body)),
			Request:       r,
		}, nil
	})
	engine, _, m := pickerModel(t, "acme", "alpha", pickerSource{})
	engine.Provider = harness.Provider{Name: "acme", BaseURL: "https://fixture.invalid", Model: "alpha", Client: &http.Client{Transport: transport}}
	updateModel(t, &m, tea.WindowSizeMsg{Width: 120, Height: 15})
	if _, err := engine.Execute(harness.Command{Caller: "test", ID: harness.ID(), Target: engine.Target, Kind: "message", Text: "hold"}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-entered:
	case <-time.After(10 * time.Second):
		t.Fatal("provider request never arrived")
	}
	// F7, select beta, Enter: admission while engaged queues the switch.
	updateModel(t, &m, tea.KeyPressMsg{Code: tea.KeyF7})
	updateModel(t, &m, tea.KeyPressMsg{Code: tea.KeyDown})
	updateModel(t, &m, tea.KeyPressMsg{Code: tea.KeyEnter})
	if view := sheet(t, &m); !strings.Contains(view, "switch queued") {
		t.Fatalf("pending admission not reported:\n%s", view)
	}
	// The status row names the queued pair while the run is engaged.
	updateModel(t, &m, tick{})
	if view := sheet(t, &m); !strings.Contains(view, "switch queued: acme/beta") {
		t.Fatalf("status row missing pending switch:\n%s", view)
	}
	// Release the run; the boundary applies the switch and the notice names
	// the applied pair exactly once.
	close(release)
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) && (engine.State().Active || engine.State().PendingSwitch != nil) {
		time.Sleep(5 * time.Millisecond)
	}
	if engine.Session.Model != "beta" {
		t.Fatalf("boundary did not apply the queued switch: %+v", engine.Session)
	}
	updateModel(t, &m, tick{})
	view := sheet(t, &m)
	if !strings.Contains(view, "switched to beta") {
		t.Fatalf("missing applied notice:\n%s", view)
	}
	if strings.Contains(view, "switch queued") {
		t.Fatalf("pending indicator survived application:\n%s", view)
	}
}

func TestHistoryHintsMentionF6AndF7(t *testing.T) {
	_, _, m := pickerModel(t, "acme", "alpha", pickerSource{})
	updateModel(t, &m, tea.WindowSizeMsg{Width: 120, Height: 15})
	hints := m.historyHints()
	if len(hints) == 0 || !strings.Contains(hints[0], "F6 compact") || !strings.Contains(hints[0], "F7 model") {
		t.Fatalf("history hints missing F6/F7: %v", hints)
	}
}

// pickerSourceMany is a catalog longer than the sheet's window: enough entries
// to page through, one declared origin so the header is the usual two lines,
// and every pair resolvable so a paged selection can be applied.
type pickerSourceMany struct{ n int }

func (s pickerSourceMany) Choices() []harness.ModelChoice {
	out := make([]harness.ModelChoice, 0, s.n)
	for i := range s.n {
		id := fmt.Sprintf("model-%02d", i)
		out = append(out, harness.ModelChoice{
			Provider: "acme", ProviderDisplayName: "Acme Gateway",
			Model: id, ModelDisplayName: strings.ToUpper(id), Supported: true,
			Origin: harness.ModelOrigin{Source: "user", Path: "/home/op/.config/ky/models.yaml"},
		})
	}
	return out
}

func (s pickerSourceMany) Select(provider, model string) (harness.ModelSelection, error) {
	return harness.ModelSelection{Provider: harness.Provider{Name: provider, Model: model}}, nil
}

// frameLines is the frame as the terminal shows it. The renderer paints a view
// into the terminal's own grid and stops at its last row, so the rows of a view
// taller than the terminal are never drawn: a test that only reads the view
// string cannot see a sheet that pushed the composer off screen.
func frameLines(t *testing.T, m *model) []string {
	t.Helper()
	lines := strings.Split(strings.TrimSuffix(m.View().Content, "\n"), "\n")
	if len(lines) > m.termH {
		t.Fatalf("frame is %d rows tall on a %d-row terminal; its last %d rows, composer and footer included, are never painted:\n%s",
			len(lines), m.termH, len(lines)-m.termH, strings.Join(lines, "\n"))
	}
	for i, line := range lines {
		lines[i] = ansi.Strip(line)
	}
	return lines
}

// sheetIDsOnFrame lists the catalog IDs the frame paints, top to bottom.
func sheetIDsOnFrame(t *testing.T, m *model) []string {
	t.Helper()
	var ids []string
	for _, line := range frameLines(t, m) {
		if _, id, ok := strings.Cut(line, " ("); ok {
			id, _, _ = strings.Cut(id, ")")
			if strings.HasPrefix(id, "model-") {
				ids = append(ids, id)
			}
		}
	}
	return ids
}

// highlightedID is the ID the sheet paints as selected, or "" when it paints
// none.
func highlightedID(t *testing.T, m *model) string {
	t.Helper()
	for _, line := range strings.Split(m.pickerRow(m.width), "\n") {
		if !strings.Contains(line, sgrReverse) {
			continue
		}
		_, id, ok := strings.Cut(ansi.Strip(line), " (")
		if !ok {
			return ""
		}
		id, _, _ = strings.Cut(id, ")")
		return id
	}
	return ""
}

// TestModelPickerSheetFitsTheTerminal holds the whole frame to the terminal at
// each height: the sheet takes its rows out of the history viewport, so as many
// catalog rows as the room allows must be painted while the composer and footer
// stay inside the terminal. A sheet that overran painted one model row and
// clipped the rows below it, the separator, the composer and the footer.
func TestModelPickerSheetFitsTheTerminal(t *testing.T) {
	for _, want := range []struct {
		termH, rows int
	}{
		{termH: 24, rows: pickerRows}, // the window the sheet is built for
		{termH: 15, rows: 7},          // one row short of the cap: rows give ground
		{termH: 10, rows: 2},          // a short terminal keeps a usable sheet
	} {
		_, _, m := pickerModel(t, "acme", "model-00", pickerSourceMany{n: 12})
		updateModel(t, &m, tea.WindowSizeMsg{Width: 100, Height: want.termH})
		updateModel(t, &m, tea.KeyPressMsg{Code: tea.KeyF7})
		frame := frameLines(t, &m)
		if got := len(sheetIDsOnFrame(t, &m)); got != want.rows {
			t.Errorf("termH %d: frame paints %d model rows, want %d:\n%s", want.termH, got, want.rows, strings.Join(frame, "\n"))
		}
		joined := strings.Join(frame, "\n")
		if !strings.Contains(joined, "───") {
			t.Errorf("termH %d: the sheet pushed the composer below the terminal:\n%s", want.termH, joined)
		}
		if strings.TrimRight(frame[len(frame)-1], " ") == "" {
			t.Errorf("termH %d: the footer is not the frame's last row:\n%s", want.termH, joined)
		}
		if id := highlightedID(t, &m); !slices.Contains(sheetIDsOnFrame(t, &m), id) {
			t.Errorf("termH %d: the selected row %q is off screen:\n%s", want.termH, id, joined)
		}
	}
}

// TestModelPickerPagesToEveryModel walks a catalog longer than the window to
// its end: every entry has to be painted at some point and the selection has to
// stay on screen at every step. The bug showed as the highlight sliding off a
// row that never moved, so scrolling looked like deselection rather than
// browsing.
func TestModelPickerPagesToEveryModel(t *testing.T) {
	_, _, m := pickerModel(t, "acme", "model-00", pickerSourceMany{n: 12})
	updateModel(t, &m, tea.WindowSizeMsg{Width: 100, Height: 24})
	updateModel(t, &m, tea.KeyPressMsg{Code: tea.KeyF7})
	seen := map[string]bool{}
	for step := range m.picker.rows() {
		painted := sheetIDsOnFrame(t, &m)
		id := highlightedID(t, &m)
		if !slices.Contains(painted, id) {
			t.Fatalf("step %d: selection %q is off screen: %v", step, id, painted)
		}
		seen[id] = true
		updateModel(t, &m, tea.KeyPressMsg{Code: tea.KeyDown})
	}
	if len(seen) != 12 {
		t.Fatalf("the sheet reached %d of 12 catalog entries: %v", len(seen), seen)
	}
}

// TestModelPickerSheetFitsBesideATallDraft holds the frame while an inert
// multi-line draft is up: the draft takes no keystrokes behind the sheet, so it
// gives the rows the sheet cannot give up rather than squeezing it out, and
// takes them back when the sheet closes.
func TestModelPickerSheetFitsBesideATallDraft(t *testing.T) {
	_, _, m := pickerModel(t, "acme", "model-00", pickerSourceMany{n: 12})
	updateModel(t, &m, tea.WindowSizeMsg{Width: 100, Height: 8})
	m.draft.SetValue("a\nmulti\nline\ndraft")
	updateModel(t, &m, tea.WindowSizeMsg{Width: 100, Height: 8})
	closed := m.composerH
	if closed <= 2 {
		t.Fatalf("the four-line draft did not grow the composer: %d rows", closed)
	}
	frameLines(t, &m) // the closed frame fits before the sheet is even in play
	updateModel(t, &m, tea.KeyPressMsg{Code: tea.KeyF7})
	frame := frameLines(t, &m)
	if m.composerH >= closed {
		t.Errorf("the draft kept %d composer rows with the sheet open, was %d:\n%s", m.composerH, closed, strings.Join(frame, "\n"))
	}
	if got := len(sheetIDsOnFrame(t, &m)); got == 0 {
		t.Errorf("the draft starved the sheet: no row left to select:\n%s", strings.Join(frame, "\n"))
	}
	updateModel(t, &m, tea.KeyPressMsg{Code: tea.KeyEsc})
	if m.composerH != closed {
		t.Errorf("the composer did not take its rows back: %d rows, want %d", m.composerH, closed)
	}
	frameLines(t, &m)
}
