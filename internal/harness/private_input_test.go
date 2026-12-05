package harness_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/kybernata/ky/application"
	"github.com/kybernata/ky/internal/harness"
)

func privateTool(name string, run func(context.Context, application.Call) (string, error)) harness.ToolRegistration {
	return harness.ToolRegistration{
		Definition: json.RawMessage(`{"type":"function","function":{"name":"` + name + `","parameters":{"type":"object"}}}`),
		Run:        run,
	}
}

func TestPrivateInputDeliveryAndExclusion(t *testing.T) {
	const first = "SYNTHETIC_alpha_71f34b8d_NOT_A_CREDENTIAL"
	const second = "  SYNTHETIC_beta_92a17c6e_NOT_A_CREDENTIAL\nλ  "
	var captured [][]byte
	var mu sync.Mutex
	server := inMemoryServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		captured = append(captured, body)
		n := len(captured)
		mu.Unlock()
		if n == 1 {
			stream(w, harness.Message{Role: "assistant", ToolCalls: []harness.ToolCall{call("alpha", `{}`), call("beta", `{}`)}})
		} else {
			stream(w, harness.Message{Role: "assistant", Content: "Finished; values withheld."})
		}
	}))
	defer server.Close()
	store, engine := open(t, t.TempDir(), harness.Provider{BaseURL: server.URL, Model: "fixture", Client: server.Client})
	engine.SetPrivateInputAvailable(true)
	consumed := make(chan string, 2)
	var escaped func(context.Context, string) (string, error)
	run := func(ctx context.Context, c application.Call) (string, error) {
		escaped = c.RequestPrivateInput
		value, err := c.RequestPrivateInput(ctx, "Synthetic value only")
		if err == nil {
			consumed <- value
		}
		return "Input handled; value withheld.", err
	}
	if err := engine.ConfigureTools([]harness.ToolRegistration{privateTool("alpha", run), privateTool("beta", run)}); err != nil {
		t.Fatal(err)
	}
	if _, err := engine.Execute(harness.Command{Caller: "driver", ID: "first", Target: engine.Target, Kind: "message", Text: "Synthetic local input test"}); err != nil {
		t.Fatal(err)
	}
	for i, marker := range []string{first, second} {
		until(t, "private request", func() bool { return engine.PrivateInput() != nil })
		r := *engine.PrivateInput()
		if r.Target != engine.Target || r.RunID == "" || r.ToolID == "" || r.Consumer != []string{"alpha", "beta"}[i] {
			t.Fatalf("incorrect requester identity: %+v", r)
		}
		for _, field := range []string{"execution", "run", "tool", "consumer", "request"} {
			wrong := r
			switch field {
			case "execution":
				wrong.Execution = "other"
			case "run":
				wrong.RunID = "other"
			case "tool":
				wrong.ToolID = "other"
			case "consumer":
				wrong.Consumer = "other"
			case "request":
				wrong.ID = "other"
			}
			if engine.AnswerPrivateInput(wrong, "wrong answer") {
				t.Fatalf("accepted wrong %s", field)
			}
		}
		winners := make(chan bool, 2)
		for range 2 {
			go func() { winners <- engine.AnswerPrivateInput(r, marker) }()
		}
		a, b := <-winners, <-winners
		if a == b {
			t.Fatal("concurrent answers must have exactly one winner")
		}
		if got := <-consumed; got != marker {
			t.Fatal("answer changed or delivered to wrong consumer")
		}
	}
	until(t, "completed run", func() bool { return !engine.State().Active })
	if engine.State().LastError != "" {
		t.Fatal(engine.State().LastError)
	}
	if _, err := escaped(context.Background(), "late callback"); !errors.Is(err, context.Canceled) || engine.PrivateInput() != nil {
		t.Fatal("callback outlived handler")
	}
	// A later provider request includes ordinary history, not private answers.
	if _, err := engine.Execute(harness.Command{Caller: "driver", ID: "next", Target: engine.Target, Kind: "message", Text: "Continue"}); err != nil {
		t.Fatal(err)
	}
	until(t, "followup", func() bool { return !engine.State().Active })
	mu.Lock()
	provider := bytes.Join(captured, nil)
	mu.Unlock()
	if !bytes.Contains(provider, []byte("Input handled; value withheld.")) {
		t.Fatal("ordinary tool result did not reach model")
	}
	history, err := store.History(engine.Session.ID)
	if err != nil {
		t.Fatal(err)
	}
	retained, err := harness.ReadRetained(context.Background(), store.Directory, engine.Session.ID)
	if err != nil {
		t.Fatal(err)
	}
	native := &bytes.Buffer{}
	for _, path := range []string{"/v1/history", "/v2/messages", "/v2/state"} {
		w := httptest.NewRecorder()
		harness.NativeHandler(engine).ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		if w.Code != 200 {
			t.Fatalf("native read %s: %d", path, w.Code)
		}
		native.Write(w.Body.Bytes())
	}
	disk := &bytes.Buffer{}
	if err := filepath.WalkDir(store.Directory, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := os.ReadFile(path)
		disk.Write(b)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	for sink, value := range map[string]any{"history": history, "retained": retained, "state": engine.State()} {
		b, _ := json.Marshal(value)
		native.WriteString(sink)
		native.Write(b)
	}
	for _, data := range [][]byte{provider, native.Bytes(), disk.Bytes()} {
		for _, marker := range []string{first, strings.Fields(second)[0]} {
			if bytes.Contains(data, []byte(marker)) {
				t.Fatal("private value exposed in model/history/native/disk sink")
			}
		}
	}
}

func TestPrivateInputUnavailableAndCancellation(t *testing.T) {
	for _, mode := range []string{"unavailable", "cancel", "context", "detach", "close"} {
		t.Run(mode, func(t *testing.T) {
			server := inMemoryServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				stream(w, harness.Message{Role: "assistant", ToolCalls: []harness.ToolCall{call("synthetic", `{}`)}})
			}))
			defer server.Close()
			_, engine := open(t, t.TempDir(), harness.Provider{BaseURL: server.URL, Model: "fixture", Client: server.Client})
			engine.SetPrivateInputAvailable(mode != "unavailable")
			done := make(chan error, 1)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if err := engine.ConfigureTools([]harness.ToolRegistration{privateTool("synthetic", func(callCtx context.Context, c application.Call) (string, error) {
				_, err := c.RequestPrivateInput(ctx, "Synthetic value")
				done <- err
				// Hold after settling so the fixture cannot request another tool.
				<-callCtx.Done()
				return "Input ended.", nil
			})}); err != nil {
				t.Fatal(err)
			}
			if _, err := engine.Execute(harness.Command{Caller: "driver", ID: "first", Target: engine.Target, Kind: "message", Text: "Synthetic test"}); err != nil {
				t.Fatal(err)
			}
			if mode != "unavailable" {
				until(t, "request", func() bool { return engine.PrivateInput() != nil })
				r := *engine.PrivateInput()
				switch mode {
				case "cancel":
					if !engine.CancelPrivateInput(r) {
						t.Fatal("cancel refused")
					}
				case "context":
					cancel()
				case "detach":
					engine.SetPrivateInputAvailable(false)
				case "close":
					if err := engine.Close(); err != nil {
						t.Fatal(err)
					}
				}
				if engine.AnswerPrivateInput(r, "late synthetic answer") {
					t.Fatal("late answer accepted")
				}
			}
			if err := <-done; err == nil {
				t.Fatal("ended/unavailable input returned success")
			}
			if engine.PrivateInput() != nil {
				t.Fatal("settled request still visible")
			}
		})
	}
}
