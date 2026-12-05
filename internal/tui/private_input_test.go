package tui

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/kybernata/ky/application"
	"github.com/kybernata/ky/internal/harness"
)

type privateInputTransport func(*http.Request) (*http.Response, error)

func (f privateInputTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestPrivateInputPreservesDraftAndMasksPaste(t *testing.T) {
	for _, canceled := range []bool{false, true} {
		t.Run(map[bool]string{false: "deliver", true: "cancel"}[canceled], func(t *testing.T) {
			_, engine, m, update := newFixtureModel(t)
			engine.SetPrivateInputAvailable(true)
			engine.Provider.BaseURL = "https://provider.invalid"
			engine.Provider.Client = &http.Client{Transport: privateInputTransport(func(*http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"synthetic-call","type":"function","function":{"name":"synthetic","arguments":"{}"}}]},"finish_reason":"tool_calls"}]}` + "\n\ndata: [DONE]\n\n"))}, nil
			})}
			result := make(chan string, 1)
			if err := engine.ConfigureTools([]harness.ToolRegistration{{
				Definition: json.RawMessage(`{"type":"function","function":{"name":"synthetic","parameters":{"type":"object"}}}`),
				Run: func(ctx context.Context, c application.Call) (string, error) {
					value, err := c.RequestPrivateInput(ctx, "Synthetic input only")
					if err != nil {
						value = "canceled"
					}
					result <- value
					<-ctx.Done()
					return "Value withheld.", nil
				},
			}}); err != nil {
				t.Fatal(err)
			}
			m.draft.SetValue("UNSENT ordinary draft")
			if _, err := engine.Execute(harness.Command{Caller: "fixture", ID: "start", Target: engine.Target, Kind: "message", Text: "Synthetic test"}); err != nil {
				t.Fatal(err)
			}
			deadline := time.Now().Add(5 * time.Second)
			for engine.PrivateInput() == nil && time.Now().Before(deadline) {
				time.Sleep(time.Millisecond)
			}
			update(tick{})
			if !strings.Contains(m.View().Content, "Ctrl+S to review") {
				t.Fatal("request not announced")
			}
			update(tea.KeyPressMsg{Code: 's', Mod: tea.ModCtrl})
			if m.privateInput == nil {
				t.Fatal("private editor did not open")
			}
			const marker = " SYNTHETIC_private_λ\nsecond line "
			update(tea.PasteMsg{Content: marker})
			view := m.View().Content
			if strings.Contains(view, "SYNTHETIC_private") || strings.Contains(view, "UNSENT") || !strings.Contains(view, "••") {
				t.Fatal("private view exposed input or ordinary draft, or failed to mask")
			}
			update(tea.WindowSizeMsg{Width: 36, Height: 12})
			if strings.Contains(m.View().Content, "SYNTHETIC_private") {
				t.Fatal("resize exposed private value")
			}
			if canceled {
				update(tea.KeyPressMsg{Code: tea.KeyEsc})
			} else {
				update(tea.KeyPressMsg{Code: tea.KeyEnter})
			}
			select {
			case got := <-result:
				want := marker
				if canceled {
					want = "canceled"
				}
				if got != want {
					t.Fatal("incorrect private delivery")
				}
			case <-time.After(5 * time.Second):
				t.Fatal("private input did not settle")
			}
			update(tea.PasteMsg{Content: "LATE_PRIVATE_TAIL"})
			update(tea.KeyPressMsg{Code: tea.KeyEnter})
			update(tea.KeyPressMsg{Code: 's', Mod: tea.ModCtrl})
			if m.draft.Value() != "UNSENT ordinary draft" || m.privateInput != nil {
				t.Fatal("private entry or late paste changed ordinary draft")
			}
		})
	}
}

func TestPrivateInputRequestDetailsScrollable(t *testing.T) {
	_, _, m, update := newFixtureModel(t)
	consumer := "consumer_" + strings.Repeat("qualified_", 20) + "requester_end"
	prompt := strings.Repeat("Synthetic read-only request. ", 30) + "\nDestination: SYNTHETIC_DESTINATION_B"
	m.privateInput = &harness.PrivateInputRequest{Consumer: consumer, Prompt: prompt}
	m.privateClosed = "Private input canceled."
	m.draft.SetValue("UNSENT draft")
	compact := func(s string) string { return strings.Join(strings.Fields(s), "") }
	for _, size := range [][2]int{{80, 12}, {36, 8}, {36, 1}} {
		update(tea.WindowSizeMsg{Width: size[0], Height: size[1]})
		update(tea.KeyPressMsg{Code: tea.KeyHome})
		var inspected strings.Builder
		for range 300 {
			before := m.View().Content
			lines := strings.Split(before, "\n")
			inspected.WriteString(lines[0])
			offset := m.privateOffset
			update(tea.KeyPressMsg{Code: tea.KeyDown})
			if m.privateOffset == offset {
				break // Repeated text can make different scrolled rows look identical.
			}
		}
		lines := strings.Split(m.View().Content, "\n")
		if size[1] > 1 {
			lines = lines[:len(lines)-1] // The scroll hint is not request content.
		}
		inspected.WriteString(strings.Join(lines[1:], ""))
		if !strings.Contains(compact(inspected.String()), compact(consumer)) || !strings.Contains(compact(inspected.String()), compact(prompt)) {
			t.Fatalf("request details inaccessible at %dx%d", size[0], size[1])
		}
		update(tea.KeyPressMsg{Code: tea.KeyEnd})
		bottom := m.View().Content
		update(tea.KeyPressMsg{Code: tea.KeyPgUp})
		if m.View().Content == bottom {
			t.Fatal("page-up did not expose earlier details")
		}
		update(tea.KeyPressMsg{Code: tea.KeyPgDown})
		if m.View().Content != bottom {
			t.Fatal("page-down did not return to the end")
		}
		update(tea.MouseWheelMsg{Button: tea.MouseWheelUp})
		if m.View().Content == bottom {
			t.Fatal("wheel did not expose earlier details")
		}
	}
	if m.draft.Value() != "UNSENT draft" {
		t.Fatal("inspecting request details changed the conversation draft")
	}
}
