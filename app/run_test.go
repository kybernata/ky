package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/kybernata/ky/asset"
	"github.com/kybernata/ky/assets"
	"github.com/kybernata/ky/internal/assembly"
	"github.com/kybernata/ky/internal/harness"
	"github.com/kybernata/ky/lean"
)

func run(ctx context.Context, args []string, spec Spec, terminal func(context.Context, *harness.Engine, string) error, client *http.Client) error {
	return assembly.Run(ctx, args, spec, assembly.Frontend{Run: terminal, Client: client})
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func applicationSpec(t *testing.T) Spec {
	t.Helper()
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("XDG_RUNTIME_DIR", t.TempDir())
	for _, key := range []string{"XY_PROVIDER", "XY_BASE_URL", "XY_MODEL", "XY_MESSAGING_PORT"} {
		t.Setenv(key, "")
	}
	t.Setenv("XY_TEST_KEY", "test-only-secret") // the embedded default names this key source
	return Spec{Assets: asset.Options{Name: "xy", ConfigHome: t.TempDir(), Embedded: []asset.Layer{
		{Name: "xy", FS: fstest.MapFS{"config.default.yaml": {Data: []byte("base_url: https://provider.invalid\nmodel: file-model\nkey_env: XY_TEST_KEY\nmax_output: 37\nsystem_prompt: prompts/system.md\n")}}},
		{Name: "ky", FS: assets.FS},
	}}, Stdout: io.Discard, Stderr: io.Discard}
}

func TestResumeDiagnosticsSurroundFrontend(t *testing.T) {
	spec := applicationSpec(t)
	var stderr bytes.Buffer
	spec.Stderr = &stderr
	var id string
	frontendError := errors.New("frontend stopped")
	for _, mode := range []string{"new", "resume", "ephemeral"} {
		stderr.Reset()
		var args []string
		switch mode {
		case "resume":
			args = []string{"--resume", id}
		case "ephemeral":
			args = []string{"--ephemeral"}
		}
		var start, exit string
		err := run(context.Background(), args, spec, func(_ context.Context, e *harness.Engine, _ string) error {
			id = e.Session.ID
			start = "Session: " + id
			switch mode {
			case "resume":
				start += " · resumed"
			case "ephemeral":
				start += " · ephemeral; cannot resume after exit"
			}
			if mode != "ephemeral" {
				exit = "Resume: " + e.Executable + " --resume " + id + "\n"
			}
			if stderr.String() != start+"\n" {
				t.Fatalf("%s: startup notice wrong or joined by other output: %q", mode, stderr.String())
			}
			if records, err := e.Store.History(id); err != nil || len(records) != 0 || e.State().Active {
				t.Fatalf("%s: diagnostics started work or entered history: %v", mode, err)
			}
			_, _ = stderr.WriteString("FRONTEND\n")
			return frontendError
		}, nil)
		if !errors.Is(err, frontendError) || stderr.String() != start+"\nFRONTEND\n"+exit {
			t.Fatalf("%s: missing shutdown notice or frontend error: %s, %v", mode, stderr.String(), err)
		}
	}
}

func TestConfigurationInspectionOfflineInBothFrontends(t *testing.T) {
	for _, frontend := range []string{"full", "lean"} {
		t.Run(frontend, func(t *testing.T) {
			spec := applicationSpec(t)
			state := filepath.Join(t.TempDir(), "unused-state")
			t.Setenv("XDG_STATE_HOME", state)
			var out, stderr bytes.Buffer
			spec.Stdout, spec.Stderr = &out, &stderr
			spec.Extend = func(Services) (Extensions, error) {
				t.Fatal("offline command initialized compiled extensions")
				return Extensions{}, nil
			}
			// Keep the sentinel launchable: an unset credential reference must
			// not accidentally make this no-process assertion pass.
			t.Setenv("ABSENT_KEY", "inspection-only-sentinel")
			previousTransport := http.DefaultTransport
			http.DefaultTransport = roundTrip(func(*http.Request) (*http.Response, error) {
				t.Error("offline command contacted an HTTP integration")
				return nil, errors.New("unexpected network")
			})
			t.Cleanup(func() { http.DefaultTransport = previousTransport })
			marker := filepath.Join(t.TempDir(), "unwanted-process")
			fragment := fmt.Sprintf(`mcp:
  servers:
    sentinel:
      connection: {transport: stdio, command: /bin/sh, args: ['-c', 'touch %s'], env: {KEY: {from_env: ABSENT_KEY}}}
    remote:
      connection: {transport: streamable_http, url: 'https://offline.invalid/mcp?private=inspection-secret', auth: {type: bearer, token: {from_env: ABSENT_KEY}}}
extensions:
  sentinel:
    connection: {transport: stdio, command: /bin/sh, args: ['-c', 'touch %s']}
skills: {sources: {missing: {path: /does-not-exist}}}
`, marker, marker)
			configDir := filepath.Join(spec.Assets.ConfigHome, "xy")
			writeFile(t, filepath.Join(configDir, "config.d", "sentinel.yaml"), fragment)
			invoke := func(args ...string) error {
				out.Reset()
				if frontend == "lean" {
					return lean.Run(context.Background(), args, spec, strings.NewReader(""))
				}
				return Run(context.Background(), args, spec)
			}
			if err := invoke("--explain-config"); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(out.String(), "sentinel.yaml") || !strings.Contains(out.String(), "ABSENT_KEY") || strings.Contains(out.String(), "touch ") || strings.Contains(out.String(), "inspection-secret") {
				t.Fatalf("missing provenance/reference or unredacted args: %s", out.String())
			}
			if _, err := os.Stat(state); !os.IsNotExist(err) {
				t.Fatalf("inspection created a store: %v", err)
			}
			for _, flag := range []string{"--help", "--list-models", "--print-models-example"} {
				if err := invoke(flag); err != nil {
					t.Fatalf("offline %s: %v", flag, err)
				}
			}
			for _, tc := range []struct{ text, path, secret string }{
				{`extensions: {x: {enabled: false, connection: {transport: stdio, command: x, env: {TOKEN: {value: !!bool literal-secret}}}}}`, "extensions.x.connection.env.TOKEN.value", "literal-secret"},
				{`extensions: {x: {enabled: false, options: {token: !!int options-secret}}}`, "extensions.x.options.[REDACTED]", "options-secret"},
				{`extensions: {x: {enabled: false, options: {tokens: {option-key-secret: !!int invalid}}}}`, "extensions.x.options.[REDACTED]", "option-key-secret"},
				{`private: {credentials: {private-key-secret: !!int invalid}}`, "private.[REDACTED]", "private-key-secret"},
				{`company: {profiles: [{company-key-secret: !!int invalid}]}`, "company.[REDACTED]", "company-key-secret"},
				{`extensions: {x: {enabled: false, connection: {transport: stdio, command: x, env: {TOKEN: {value: {env-key-secret: !!int invalid}}}}}}`, "extensions.x.connection.env.TOKEN.value.[REDACTED]", "env-key-secret"},
				{`extensions: {x: {enabled: false, connection: {transport: stdio, command: x, args: [{arg-key-secret: !!int invalid}]}}}`, "extensions.x.connection.args.[REDACTED]", "arg-key-secret"},
				{`extensions: {x: {enabled: false, options: {token: *anchor-secret}}}`, "", "anchor-secret"},
				{`extensions: {x: {enabled: false, options: {token: first-secret, token: second-secret}}}`, "extensions.x.options", "secret"},
			} {
				writeFile(t, filepath.Join(configDir, "config.d", "sentinel.yaml"), tc.text)
				err := invoke("--explain-config")
				diagnostic := fmt.Sprint(err) + out.String() + stderr.String()
				if err == nil || !strings.Contains(diagnostic, "sentinel.yaml") || !strings.Contains(diagnostic, tc.path) || strings.Contains(diagnostic, tc.secret) {
					t.Errorf("inspection failure must identify source/key without values: %s", diagnostic)
				}
				if tc.path != "" && (!strings.Contains(diagnostic, "line ") || !strings.Contains(diagnostic, "column ")) {
					t.Errorf("malformed value must retain its node location: %s", diagnostic)
				}
			}
			// Help and history must still work with broken integration configuration.
			writeFile(t, filepath.Join(configDir, "config.d", "sentinel.yaml"), "mcp: [broken")
			if err := invoke("--help"); err != nil {
				t.Fatal(err)
			}
			store := t.TempDir()
			s, err := harness.OpenStore(store, false)
			if err != nil {
				t.Fatal(err)
			}
			conversation, err := s.Create("/saved/workspace", "saved-model")
			if err != nil {
				t.Fatal(err)
			}
			if err := s.Close(); err != nil {
				t.Fatal(err)
			}
			for _, args := range [][]string{{"--list", "--store", store}, {"--history", conversation.ID, "--store", store}, {"retained-history", "--store", store}} {
				if err := invoke(args...); err != nil {
					t.Fatalf("offline history path %v read broken config: %v", args, err)
				}
			}
			if _, err := os.Stat(marker); !os.IsNotExist(err) {
				t.Fatalf("offline path launched an integration: %v", err)
			}
		})
	}
}

func TestRecentErrorExportIsOfflineAndPreservesLegacyHistory(t *testing.T) {
	spec := applicationSpec(t)
	var out, stderr bytes.Buffer
	spec.Stdout, spec.Stderr = &out, &stderr
	spec.Extend = func(Services) (Extensions, error) { t.Fatal("export loaded extensions"); return Extensions{}, nil }
	writeFile(t, filepath.Join(spec.Assets.ConfigHome, "xy", "config.yaml"), "invalid: [yaml")
	directory := filepath.Join(os.Getenv("XDG_STATE_HOME"), "xy")
	s, err := harness.OpenStore(directory, false)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	older, err := s.Create("/older", "old-model")
	if err != nil {
		t.Fatal(err)
	}
	newer, err := s.Create("/newer", "new-model")
	if err != nil {
		t.Fatal(err)
	}
	appendRecord := func(session, run, kind string, value any) {
		t.Helper()
		if err := s.Append(session, run, kind, value); err != nil {
			t.Fatal(err)
		}
	}
	appendRecord(newer.ID, "other", "run", map[string]string{"error": "older-error"})
	appendRecord(older.ID, "legacy", "prompt", map[string]string{"text": "retained prompt"})
	appendRecord(older.ID, "legacy", "model_input", map[string]int{"snapshot": 2})
	for range 5 {
		appendRecord(older.ID, "legacy", "message", harness.Message{Role: "tool", Content: "fine"})
	}
	appendRecord(older.ID, "legacy", "message", harness.Message{Role: "assistant", Content: "before"})
	appendRecord(newer.ID, "other", "message", harness.Message{Role: "assistant", Content: "not this conversation"})
	appendRecord(older.ID, "legacy", "run", map[string]string{"error": "latest-error"})
	appendRecord(older.ID, "legacy", "message", harness.Message{Role: "user", Content: "after"})
	appendRecord(older.ID, "success", "message", harness.Message{Role: "assistant", Content: "error is just prose"})
	appendRecord(older.ID, "success", "tool_outcome", map[string]string{"outcome": "success"})
	before, err := s.History(older.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := Run(context.Background(), []string{"debug-recent-errors", "--limit", "1", "--context", "1"}, spec); err != nil {
		t.Fatal(err)
	}
	var export harness.ErrorExport
	if err := json.Unmarshal(out.Bytes(), &export); err != nil {
		t.Fatal(err)
	}
	if export.Version != 1 || export.StoreID != s.ID || len(export.Errors) != 1 || export.Errors[0].Session.ID != older.ID {
		t.Fatalf("wrong recent ordering/default branded store: %+v", export)
	}
	item := export.Errors[0]
	if len(item.Gaps) < 2 || !strings.Contains(stderr.String(), "Sensitive") {
		t.Fatal("legacy capture gap or privacy warning missing")
	}
	for _, expected := range []string{"retained prompt", "snapshot", "before", "after", "latest-error"} {
		if !strings.Contains(out.String(), expected) {
			t.Errorf("lost %q", expected)
		}
	}
	if strings.Contains(out.String(), "not this conversation") || len(item.Records) != 5 {
		t.Fatal("neighbors crossed sessions or missed input evidence")
	}
	after, err := s.History(older.ID)
	if err != nil || len(before) != len(after) {
		t.Fatal("export changed history")
	}
	out.Reset()
	if err := Run(context.Background(), []string{"debug-recent-errors", "--store", directory, "--session", newer.ID}, spec); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(out.Bytes(), &export); err != nil || len(export.Errors) != 1 || export.Errors[0].Session.ID != newer.ID {
		t.Fatal("explicit store/session filter failed", err)
	}
	missing := filepath.Join(t.TempDir(), "missing")
	if err := Run(context.Background(), []string{"debug-recent-errors", "--store", missing}, spec); err == nil {
		t.Fatal("missing store silently accepted")
	}
	if _, err := os.Stat(missing); !os.IsNotExist(err) {
		t.Fatal("export created a store")
	}
}

func writeFile(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

func send(t *testing.T, e *harness.Engine, text string) {
	t.Helper()
	_, err := e.Execute(harness.Command{Caller: "test", ID: harness.ID(), Target: e.Target, Kind: "message", Text: text, When: "after_current_run"})
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		state := e.State()
		if !state.Active && state.Pending == 0 {
			break
		}
		time.Sleep(time.Millisecond)
	}
	state := e.State()
	if state.Active || state.Pending != 0 || state.LastError != "" {
		t.Fatalf("work did not settle successfully: %+v", state)
	}
}

func TestPrivateApplicationRunAndResume(t *testing.T) {
	spec := applicationSpec(t)
	t.Setenv("XY_TEST_KEY", "test-only-secret")
	t.Setenv("KY_MODEL", "not-xy-model")
	promptPath := filepath.Join(spec.Assets.ConfigHome, "xy", "prompts", "system.md")
	contextPath := filepath.Join(spec.Assets.ConfigHome, "xy", "company.md")
	writeFile(t, promptPath, "CURRENT-A {{.AppName}} {{.Directory}}")
	writeFile(t, contextPath, "PRIVATE-A")
	var compositions, calls atomic.Int32
	var directory, id string
	spec.Extend = func(s Services) (Extensions, error) {
		if s.Settings.Model != "file-model" || s.Settings.KeyEnv != "XY_TEST_KEY" || s.Settings.MaxOutput != 37 {
			t.Errorf("wrong effective settings: %+v", s.Settings)
		}
		return Extensions{
			Compose: func(_ context.Context, input RunContext) (Context, error) {
				compositions.Add(1)
				if input.Directory != directory {
					t.Errorf("lost saved working directory: %q, want %q", input.Directory, directory)
				}
				a, err := s.Assets.Read("company.md")
				input.Base.Documents = []Document{{Name: "company", Text: string(a.Bytes), Source: a.Source, Path: a.Path}}
				return input.Base, err
			},
			Tools: []Tool{{Name: "company_lookup", Description: "Look up a company part by ID.", Parameters: json.RawMessage(`{"type":"object","properties":{"id":{"type":"string"}},"required":["id"]}`), Run: func(_ context.Context, call Call) (string, error) {
				calls.Add(1)
				if call.Directory != directory || call.RunID == "" || call.ToolID != "part-17" || string(call.Arguments) != `{"id":"P17"}` {
					t.Errorf("wrong private call: %+v", call)
				}
				writeFile(t, promptPath, "CURRENT-B {{.AppName}} {{.Directory}}")
				writeFile(t, contextPath, "PRIVATE-B")
				writeFile(t, filepath.Join(spec.Assets.ConfigHome, "xy", "config.yaml"), "model: changed-during-run\nmax_output: 911\n")
				return "P17 is in stock", nil
			}}},
		}, nil
	}
	var requests atomic.Int32
	client := &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
		n := requests.Add(1)
		var body struct {
			Model     string            `json:"model"`
			Messages  []harness.Message `json:"messages"`
			Tools     []json.RawMessage `json:"tools"`
			MaxTokens int               `json:"max_tokens"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			return nil, err
		}
		if body.Model != "file-model" || body.MaxTokens != 37 || r.Header.Get("Authorization") != "Bearer test-only-secret" || r.Header.Get("User-Agent") != "xy/0.1-dev" {
			t.Errorf("provider configuration not applied (request %d)", n)
		}
		marker := "A"
		switch n {
		case 3:
			marker = "B"
		case 4:
			marker = "C"
		}
		want := "CURRENT-" + marker + " xy " + directory + "\n\nReference document: company\nPRIVATE-" + marker
		if len(body.Messages) == 0 || body.Messages[0].Role != "system" || body.Messages[0].Content != want {
			t.Errorf("request %d has wrong current/frozen instructions: %+v", n, body.Messages)
		}
		var private, builtin bool
		for _, raw := range body.Tools {
			var tool struct{ Function struct{ Name string } }
			if err := json.Unmarshal(raw, &tool); err != nil {
				return nil, err
			}
			private = private || tool.Function.Name == "company_lookup"
			builtin = builtin || tool.Function.Name == "read"
		}
		if !private || !builtin {
			t.Error("private registration replaced or omitted built-in tools")
		}
		if n == 2 {
			last := body.Messages[len(body.Messages)-1]
			if last.Role != "tool" || last.ToolCallID != "part-17" || last.Content != "P17 is in stock" {
				t.Errorf("tool result lost correlation: %+v", last)
			}
		}
		delta := `{"content":"done"}`
		finish := "stop"
		if n == 1 {
			delta = `{"tool_calls":[{"index":0,"id":"part-17","type":"function","function":{"name":"company_lookup","arguments":"{\"id\":\"P17\"}"}}]}`
			finish = "tool_calls"
		}
		stream := fmt.Sprintf("data: {\"choices\":[{\"delta\":%s,\"finish_reason\":%q}]}\n\ndata: [DONE]\n\n", delta, finish)
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(stream))}, nil
	})}
	terminal := func(_ context.Context, e *harness.Engine, name string) error {
		if name != "xy" || e.DiscoveryDirectory != harness.RuntimeDirectory() || filepath.Base(e.Store.Directory) != "xy" {
			t.Error("application did not preserve separate state and shared native discovery")
		}
		directory, id = e.Session.Directory, e.Session.ID
		send(t, e, "check P17")
		send(t, e, "next run")
		return nil
	}
	if err := run(context.Background(), nil, spec, terminal, client); err != nil {
		t.Fatal(err)
	}
	writeFile(t, promptPath, "CURRENT-C {{.AppName}} {{.Directory}}")
	writeFile(t, contextPath, "PRIVATE-C")
	writeFile(t, filepath.Join(spec.Assets.ConfigHome, "xy", "config.yaml"), "model: new-default-only\n")
	t.Chdir(t.TempDir()) // Resume must render the saved directory, not this one.
	if err := run(context.Background(), []string{"--resume", id}, spec, func(_ context.Context, e *harness.Engine, _ string) error {
		if requests.Load() != 3 || compositions.Load() != 2 {
			t.Error("reopening performed inference or composition")
		}
		send(t, e, "resumed run")
		records, err := e.Store.History(id)
		if err != nil {
			return err
		}
		var prompts int
		for _, record := range records {
			if record.Kind != "prompt" {
				continue
			}
			prompts++
			var capture struct {
				Text            string              `json:"text"`
				Hash            string              `json:"hash"`
				Composition     harness.Composition `json:"composition"`
				CompositionHash string              `json:"composition_hash"`
			}
			if err := json.Unmarshal(record.Data, &capture); err != nil {
				return err
			}
			if capture.Hash == "" || capture.CompositionHash == "" || capture.Composition.Instructions.Source != "user" || capture.Composition.Instructions.Path != promptPath || len(capture.Composition.Documents) != 1 || capture.Composition.Documents[0].Path != contextPath {
				t.Errorf("prompt provenance incomplete: %+v", capture)
			}
		}
		if prompts != 3 {
			t.Errorf("got %d captures, want one per work run", prompts)
		}
		return nil
	}, client); err != nil {
		t.Fatal(err)
	}
	if requests.Load() != 4 || compositions.Load() != 3 || calls.Load() != 1 {
		t.Fatalf("unexpected lifecycle totals: requests=%d compositions=%d tools=%d", requests.Load(), compositions.Load(), calls.Load())
	}
	spec.Extend = nil
	t.Setenv("XY_MODEL", "explicit-env-model")
	for _, args := range [][]string{{"--resume", id}, {"--resume", id, "--model", "explicit-cli-model"}} {
		if err := run(context.Background(), args, spec, func(_ context.Context, e *harness.Engine, _ string) error {
			want := "explicit-env-model"
			if len(args) > 2 {
				want = "explicit-cli-model"
			}
			if e.Provider.Model != want || e.Session.Directory != directory {
				t.Errorf("explicit resume selection: %+v", e.Session)
			}
			return nil
		}, client); err != nil {
			t.Fatal(err)
		}
	}
}

func TestApplicationReadOnlyBypassesExtensionsAndConfig(t *testing.T) {
	spec := applicationSpec(t)
	writeFile(t, filepath.Join(spec.Assets.ConfigHome, "xy", "config.yaml"), "not: [valid")
	spec.Extend = func(Services) (Extensions, error) {
		t.Fatal("read-only command initialized extensions")
		return Extensions{}, nil
	}
	store, err := harness.OpenStore(filepath.Join(os.Getenv("XDG_STATE_HOME"), "xy"), false)
	if err != nil {
		t.Fatal(err)
	}
	session, err := store.Create("/retained/workspace", "saved")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"--help"}, {"--list"}, {"--history", session.ID}} {
		if err := Run(context.Background(), args, spec); err != nil {
			t.Fatalf("%v: %v", args, err)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := Run(ctx, nil, spec); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled startup: %v", err)
	}
}

func TestApplicationModelBudgetsFollowEffectiveModel(t *testing.T) {
	for _, tc := range []struct {
		name, env, model        string
		resume                  bool
		flags                   []string
		window, output, summary int
	}{
		{name: "file selection", model: "file-model", window: 96000, output: 71, summary: 1024},
		{name: "resume ignores file model", resume: true, model: "saved-model", output: 0, summary: 3000},
		{name: "environment overrides resume", resume: true, env: "env-model", model: "env-model", window: 64000, output: 83, summary: 2049},
		{name: "explicit zero overrides budgets", resume: true, env: "env-model", flags: []string{"--model", "file-model", "--context-window", "0", "--compact-output", "0", "--compact-reserve", "0", "--compact-recent", "0", "--max-output", "0"}, model: "file-model", summary: 8192},
		{name: "unmatched model keeps common defaults", env: "other-model", model: "other-model", output: 37, summary: 8192},
	} {
		t.Run(tc.name, func(t *testing.T) {
			spec := applicationSpec(t)
			t.Setenv("XY_MODEL", tc.env)
			writeFile(t, filepath.Join(spec.Assets.ConfigHome, "xy", "config.yaml"), `model_budgets:
  file-model: {context_window: 96000, max_output: 71, compact_output: 1024, compact_reserve: 5000, compact_recent: 2000}
  saved-model: {max_output: 0, compact_output: 3000}
  env-model: {context_window: 64000, max_output: 83, compact_output: 2049}
`)
			args := append([]string{}, tc.flags...)
			if tc.resume {
				s, err := harness.OpenStore(filepath.Join(os.Getenv("XDG_STATE_HOME"), "xy"), false)
				if err != nil {
					t.Fatal(err)
				}
				saved, err := s.Create(t.TempDir(), "saved-model")
				if err != nil {
					t.Fatal(err)
				}
				if err := s.Close(); err != nil {
					t.Fatal(err)
				}
				args = append(args, "--resume", saved.ID)
			}
			var requests atomic.Int32
			client := &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
				requests.Add(1)
				var body struct {
					Model     string `json:"model"`
					MaxTokens int    `json:"max_tokens"`
				}
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Error(err)
				}
				if body.Model != tc.model || body.MaxTokens != tc.summary {
					t.Errorf("summary request: %+v", body)
				}
				return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader("data: {\"choices\":[{\"delta\":{\"content\":\"short summary\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n"))}, nil
			})}
			if err := run(context.Background(), args, spec, func(_ context.Context, e *harness.Engine, _ string) error {
				if e.Provider.Model != tc.model || e.Provider.MaxTokens != tc.output || e.State().Compaction.Window != tc.window {
					t.Fatalf("wrong effective budget: provider=%+v state=%+v", e.Provider, e.State())
				}
				for range 2 {
					for _, m := range []harness.Message{{Role: "user", Content: strings.Repeat("old detail ", 400)}, {Role: "assistant", Content: "recent reply"}} {
						if err := e.Store.Append(e.Session.ID, "seed", "message", m); err != nil {
							return err
						}
					}
				}
				if err := e.Store.Append(e.Session.ID, "seed", "run", map[string]string{"state": "settled"}); err != nil {
					return err
				}
				if err := e.Compact(); err != nil {
					return err
				}
				deadline := time.Now().Add(5 * time.Second)
				for time.Now().Before(deadline) {
					state := e.State().Compaction
					if state.Status == "succeeded" {
						return nil
					}
					if state.Status == "failed" {
						return errors.New(state.Error)
					}
					time.Sleep(time.Millisecond)
				}
				return errors.New("compaction did not settle")
			}, client); err != nil {
				t.Fatal(err)
			}
			if requests.Load() != 1 {
				t.Fatalf("unexpected inference or retry: %d requests", requests.Load())
			}
		})
	}
}

func TestApplicationConfigurationPrecedence(t *testing.T) {
	spec := applicationSpec(t)
	t.Setenv("XY_MODEL", "env-model")
	t.Setenv("XY_BASE_URL", "https://env.invalid")
	t.Setenv("XY_MESSAGING_PORT", "/env/socket")
	for _, args := range [][]string{{"--ephemeral"}, {"--ephemeral", "--model", "cli-model", "--base-url", "https://cli.invalid", "--max-output", "0", "--key-env", "", "--messaging-port", ""}} {
		spec.Extend = func(s Services) (Extensions, error) {
			wantModel, wantURL, wantPort, wantKey, wantOutput := "env-model", "https://env.invalid", "/env/socket", "XY_TEST_KEY", 37
			if len(args) > 1 {
				wantModel, wantURL, wantPort, wantKey, wantOutput = "cli-model", "https://cli.invalid", "", "", 0
			}
			if s.Settings.Model != wantModel || s.Settings.BaseURL != wantURL || s.Settings.MessagingPort != wantPort || s.Settings.KeyEnv != wantKey || s.Settings.MaxOutput != wantOutput {
				t.Errorf("%v: wrong settings: %+v", args, s.Settings)
			}
			return Extensions{}, nil
		}
		if err := run(context.Background(), args, spec, func(context.Context, *harness.Engine, string) error { return nil }, nil); err != nil {
			t.Fatal(err)
		}
	}
}

func TestInvalidPrivateRegistrationsFailBeforeWork(t *testing.T) {
	valid := Tool{Name: "company_lookup", Parameters: json.RawMessage(`{"type":"object"}`), Run: func(context.Context, Call) (string, error) { return "", nil }}
	for _, name := range []string{"read", "send_message", "duplicate", "schema", "missing handler", "empty name"} {
		t.Run(name, func(t *testing.T) {
			spec := applicationSpec(t)
			tool := valid
			tools := []Tool{tool}
			switch name {
			case "read", "send_message":
				tools[0].Name = name
			case "duplicate":
				tools = append(tools, tool)
			case "schema":
				tools[0].Parameters = json.RawMessage(`{"type":"string"}`)
			case "missing handler":
				tools[0].Run = nil
			case "empty name":
				tools[0].Name = ""
			}
			spec.Extend = func(Services) (Extensions, error) { return Extensions{Tools: tools}, nil }
			err := run(context.Background(), []string{"--ephemeral"}, spec, func(context.Context, *harness.Engine, string) error {
				t.Error("invalid registration reached foreground work")
				return nil
			}, nil)
			if err == nil {
				t.Fatal("invalid registration accepted")
			}
		})
	}
}

func TestPrivateToolCancellationAndNoReplay(t *testing.T) {
	spec := applicationSpec(t)
	started := make(chan struct{})
	var calls, requests atomic.Int32
	spec.Extend = func(Services) (Extensions, error) {
		return Extensions{Tools: []Tool{{Name: "company_wait", Parameters: json.RawMessage(`{"type":"object"}`), Run: func(ctx context.Context, _ Call) (string, error) {
			calls.Add(1)
			close(started)
			<-ctx.Done()
			return "effect needs inspection", ctx.Err()
		}}}}, nil
	}
	client := &http.Client{Transport: roundTrip(func(*http.Request) (*http.Response, error) {
		requests.Add(1)
		stream := "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"wait-1\",\"function\":{\"name\":\"company_wait\",\"arguments\":\"{}\"}}]},\"finish_reason\":\"tool_calls\"}]}\n\ndata: [DONE]\n\n"
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(stream))}, nil
	})}
	var id string
	if err := run(context.Background(), []string{"--messaging-port", "/unused/socket"}, spec, func(_ context.Context, e *harness.Engine, _ string) error {
		id = e.Session.ID
		_, err := e.Execute(harness.Command{Caller: "test", ID: "cancel-work", Target: e.Target, Kind: "message", Text: "wait", When: "after_current_run"})
		if err != nil {
			return err
		}
		select {
		case <-started:
			return nil // Foreground exit must cancel and join the private tool.
		case <-time.After(5 * time.Second):
			return errors.New("private tool never started with port backend selected")
		}
	}, client); err != nil {
		t.Fatal(err)
	}
	if err := run(context.Background(), []string{"--resume", id}, spec, func(_ context.Context, e *harness.Engine, _ string) error {
		records, err := e.Store.History(id)
		if err != nil {
			return err
		}
		var found bool
		for _, record := range records {
			if record.Kind == "message" && strings.Contains(string(record.Data), "effect needs inspection") {
				found = true
			}
		}
		if !found {
			t.Error("interrupted private tool result was not retained")
		}
		return nil
	}, client); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 1 || requests.Load() != 1 {
		t.Fatalf("resuming retried interrupted work: calls=%d requests=%d", calls.Load(), requests.Load())
	}
}

func TestPathsReportsEachPublicFrontend(t *testing.T) {
	spec := applicationSpec(t)
	writeFile(t, filepath.Join(spec.Assets.ConfigHome, "xy", "config.yaml"), "not: [valid")
	for frontend, start := range map[string]func(Spec) error{
		"full": func(spec Spec) error { return Run(context.Background(), []string{"paths", "--json"}, spec) },
		"lean": func(spec Spec) error {
			return lean.Run(context.Background(), []string{"paths", "--json"}, spec, strings.NewReader(""))
		},
	} {
		var out bytes.Buffer
		spec.Stdout = &out
		if err := start(spec); err != nil {
			t.Fatalf("%s: %v", frontend, err)
		}
		var description struct {
			Application string
			ConfigDir   string `json:"config_dir"`
			Executable  struct{ Frontend string }
		}
		if err := json.Unmarshal(out.Bytes(), &description); err != nil {
			t.Fatal(err)
		}
		if description.Application != "xy" || description.ConfigDir != filepath.Join(spec.Assets.ConfigHome, "xy") || description.Executable.Frontend != frontend {
			t.Fatalf("%s: %s", frontend, out.String())
		}
	}
	if entries, err := os.ReadDir(os.Getenv("XDG_STATE_HOME")); err != nil || len(entries) != 0 {
		t.Fatalf("paths wrote state: %v, %v", entries, err)
	}
}
