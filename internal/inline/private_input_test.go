package inline_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/creack/pty"
	"github.com/kybernata/ky/application"
	"github.com/kybernata/ky/internal/harness"
	"github.com/kybernata/ky/internal/inline"
)

func TestTerminalPrivateInputPreservesDraft(t *testing.T) {
	for _, canceled := range []bool{false, true} {
		t.Run(map[bool]string{false: "deliver", true: "cancel"}[canceled], func(t *testing.T) {
			store, err := harness.OpenStore(t.TempDir(), false)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = store.Close() }()
			session, err := store.Create(t.TempDir(), "fixture")
			if err != nil {
				t.Fatal(err)
			}
			var count atomic.Int32
			var sawDraft atomic.Bool
			bodies := make(chan string, 4)
			client := &http.Client{Transport: transport(func(r *http.Request) (*http.Response, error) {
				body, _ := io.ReadAll(r.Body)
				if strings.Contains(string(body), "KEEP ordinary draft") {
					sawDraft.Store(true)
				}
				bodies <- string(body)
				response := frame("Finished; value withheld.") + "data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n"
				if count.Add(1) == 1 {
					response = `data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"synthetic-call","type":"function","function":{"name":"synthetic","arguments":"{}"}}]},"finish_reason":"tool_calls"}]}` + "\n\n"
				}
				return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(response + "data: [DONE]\n\n"))}, nil
			})}
			e, err := harness.NewEngine(store, harness.Provider{BaseURL: "https://provider.invalid", Model: "fixture", Client: client}, session)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = e.Close() }()
			consumed := make(chan string, 1)
			if err := e.ConfigureTools([]harness.ToolRegistration{{
				Definition: json.RawMessage(`{"type":"function","function":{"name":"synthetic","parameters":{"type":"object"}}}`),
				Run: func(ctx context.Context, c application.Call) (string, error) {
					value, err := c.RequestPrivateInput(ctx, "Synthetic value only")
					if err != nil {
						value = "canceled"
					}
					consumed <- value
					return "Private input handled; value withheld.", nil
				},
			}}); err != nil {
				t.Fatal(err)
			}
			master, slave, err := pty.Open()
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = master.Close(); _ = slave.Close() }()
			var out capture
			copied := make(chan struct{})
			go func() { _, _ = io.Copy(&out, master); close(copied) }()
			defer func() { _ = master.Close(); _ = slave.Close(); <-copied }()
			ctx, cancel := context.WithCancel(context.Background())
			done := make(chan struct{})
			var runErr error
			go func() { runErr = inline.Run(ctx, e, "ky", slave, slave, true); close(done) }()
			defer func() { cancel(); <-done }()
			defer func() {
				if t.Failed() {
					t.Logf("provider calls=%d, draft seen=%v, state=%+v, terminal=%q", count.Load(), sawDraft.Load(), e.State(), out.text())
				}
			}()
			await(t, func() bool { return strings.Contains(out.text(), "> ") })
			_, _ = io.WriteString(master, "KEEP ordinary draft")
			await(t, func() bool { return strings.Contains(out.text(), "KEEP ordinary draft") })
			if _, err := e.Execute(harness.Command{Caller: "external", ID: "start", Target: e.Target, Kind: "message", Text: "Synthetic input test"}); err != nil {
				t.Fatal(err)
			}
			await(t, func() bool { return strings.Contains(out.text(), "Ctrl+S to review") })
			_, _ = master.Write([]byte{19})
			await(t, func() bool { return strings.Contains(out.text(), "PRIVATE INPUT · local, ephemeral") })
			const marker = " SYNTHETIC_private_λ\r\nline two\x03\x04 "
			// Fragment a UTF-8, multiline bracketed paste across reader boundaries.
			for _, b := range []byte("\x1b[200~" + marker + "\x1b[201~") {
				_, _ = master.Write([]byte{b})
			}
			await(t, func() bool { return strings.Contains(out.text(), "********") })
			if canceled {
				_, _ = master.Write([]byte{3})
			} else {
				_, _ = io.WriteString(master, "\rLATE_PRIVATE_TAIL\r")
			}
			select {
			case got := <-consumed:
				want := marker
				if canceled {
					want = "canceled"
				}
				if got != want {
					t.Fatal("wrong private input delivered")
				}
			case <-time.After(5 * time.Second):
				t.Fatal("private input did not settle")
			}
			await(t, func() bool { return strings.Contains(out.text(), "Ctrl+S returns to your unchanged") })
			before := strings.Count(out.text(), "KEEP ordinary draft")
			// Coalesce ignored text and the dismissal key in one terminal write.
			_, _ = io.WriteString(master, "MORE_PRIVATE_TAIL\x13")
			await(t, func() bool { return strings.Count(out.text(), "KEEP ordinary draft") > before })
			_, _ = master.Write([]byte{'\r'})
			await(t, func() bool { return sawDraft.Load() && !e.State().Active })
			if e.State().LastError != "" {
				t.Fatal(e.State().LastError)
			}
			cancel()
			<-done
			if runErr != nil {
				t.Fatal(runErr)
			}
			close(bodies)
			var all strings.Builder
			for body := range bodies {
				all.WriteString(body)
			}
			if !strings.Contains(all.String(), "KEEP ordinary draft") {
				t.Fatal("normal draft lost")
			}
			for _, value := range []string{"SYNTHETIC_private", "PRIVATE_TAIL"} {
				if strings.Contains(out.text(), value) || strings.Contains(all.String(), value) {
					t.Fatal("private input exposed in terminal output or model request")
				}
			}
		})
	}
}
