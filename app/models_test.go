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
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/kybernata/ky/asset"
	"github.com/kybernata/ky/assets"
	"github.com/kybernata/ky/config"
	"github.com/kybernata/ky/internal/harness"
)

const modelDefinitions = `version: 1
providers:
  first:
    api: openai-chat-completions
    base_url: https://first.invalid/v1
    auth: {type: api_key, env: XY_FIRST_KEY}
    display_name: First Gateway
    models:
      org/M: {display_name: Org Model, limits: {context_window: 48000, max_output: 20000}, defaults: {max_output: 73, compact_output: 9000, compact_recent: 1}}
      other: {defaults: {max_output: 0}}
  second:
    api: openai-chat-completions
    base_url: https://second.invalid/v2
    auth: {type: none}
    models:
      org/M: {limits: {context_window: 64000}, defaults: {max_output: 97}}
`

func TestProviderModelResolution(t *testing.T) {
	for _, tc := range []struct {
		name, env, modelEnv, provider, model, base, key string
		args                                            []string
		output, window                                  int
	}{
		{name: "file pair", provider: "first", model: "org/M", base: "https://first.invalid/v1", key: "first-test-key", output: 73, window: 48000},
		{name: "model only keeps provider", args: []string{"--model", "other"}, provider: "first", model: "other", base: "https://first.invalid/v1", key: "first-test-key"},
		{name: "environment pair", env: "second", modelEnv: "org/M", provider: "second", model: "org/M", base: "https://second.invalid/v2", output: 97, window: 64000},
		{name: "CLI provider wins", env: "first", args: []string{"--provider", "second"}, provider: "second", model: "org/M", base: "https://second.invalid/v2", output: 97, window: 64000},
		{name: "CLI connection and zero win", args: []string{"--base-url", "https://override.invalid", "--key-env", "", "--max-output", "0", "--context-window", "0"}, provider: "first", model: "org/M", base: "https://override.invalid"},
		{name: "explicit legacy", args: []string{"--provider", "", "--model", "legacy"}, model: "legacy", base: "https://ambient.invalid", key: "legacy-test-key", output: 37},
	} {
		t.Run(tc.name, func(t *testing.T) {
			spec := applicationSpec(t)
			t.Setenv("XY_PROVIDER", tc.env)
			t.Setenv("XY_MODEL", tc.modelEnv)
			t.Setenv("XY_BASE_URL", "https://ambient.invalid")
			t.Setenv("XY_FIRST_KEY", "first-test-key")
			t.Setenv("XY_TEST_KEY", "legacy-test-key")
			t.Setenv("KY_PROVIDER", "not-xy")
			writeFile(t, filepath.Join(spec.Assets.ConfigHome, "xy/models.yaml"), modelDefinitions)
			writeFile(t, filepath.Join(spec.Assets.ConfigHome, "xy/config.yaml"), "provider: first\nmodel: org/M\nmax_output: 37\nmodel_budgets: {org/M: {context_window: 9999, max_output: 1234}}\n")
			err := run(context.Background(), tc.args, spec, func(_ context.Context, e *harness.Engine, _ string) error {
				if e.Provider.Name != tc.provider || e.Provider.Model != tc.model || e.Provider.BaseURL != tc.base || e.Provider.APIKey != tc.key || e.Provider.MaxTokens != tc.output || e.State().Compaction.Window != tc.window {
					t.Error("wrong resolved pair, connection, capacity or request allowance")
				}
				// Labels ride along with the resolved definition: declared ones replace
				// the ID, undeclared ones are the ID, and a direct route has no provider
				// label to inherit from a lookalike entry.
				if tc.provider == "first" && e.Provider.DisplayName != "First Gateway" {
					t.Errorf("provider label not carried: %+v", e.Provider)
				}
				if tc.provider == "first" && tc.model == "org/M" && e.Provider.ModelDisplayName != "Org Model" {
					t.Errorf("model label not carried: %+v", e.Provider)
				}
				if tc.provider == "second" && (e.Provider.DisplayName != "second" || e.Provider.ModelDisplayName != "org/M") {
					t.Errorf("undeclared labels did not default to IDs: %+v", e.Provider)
				}
				if tc.provider == "" && e.Provider.DisplayName != "" {
					t.Errorf("direct route inherited a provider label: %+v", e.Provider)
				}
				saved, err := e.Store.Session(e.Session.ID)
				if err != nil || saved.Provider != tc.provider || saved.Model != tc.model {
					t.Fatalf("pair not saved: %+v, %v", saved, err)
				}
				return nil
			}, nil)
			if err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestListModelsIsOfflineAndHistoryIgnoresBrokenCatalog(t *testing.T) {
	spec := applicationSpec(t)
	writeFile(t, filepath.Join(spec.Assets.ConfigHome, "xy/models.yaml"), modelDefinitions)
	writeFile(t, filepath.Join(spec.Assets.ConfigHome, "xy/config.yaml"), "invalid: [yaml")
	spec.Extend = func(Services) (Extensions, error) {
		t.Fatal("listing initialized extensions")
		return Extensions{}, nil
	}
	var output bytes.Buffer
	spec.Stdout = &output
	if err := Run(context.Background(), []string{"--list-models"}, spec); err != nil {
		t.Fatal(err)
	}
	var items []config.ModelInfo
	if err := json.Unmarshal(output.Bytes(), &items); err != nil || len(items) != 3 || items[0].Provider != "first" || items[0].Model != "org/M" || items[2].Provider != "second" || !items[0].Supported || items[0].ProviderDisplayName != "First Gateway" || items[0].ModelDisplayName != "Org Model" || items[2].ProviderDisplayName != "second" || items[2].ModelDisplayName != "org/M" {
		t.Fatalf("wrong offline definitions: %s, %v", output.String(), err)
	}
	if _, err := os.Stat(filepath.Join(os.Getenv("XDG_STATE_HOME"), "xy")); !os.IsNotExist(err) {
		t.Fatal("listing created history state")
	}
	writeFile(t, filepath.Join(spec.Assets.ConfigHome, "xy/models.yaml"), "broken: [yaml")
	if err := Run(context.Background(), []string{"--list"}, spec); err != nil {
		t.Fatalf("history recovery loaded broken catalog/config: %v", err)
	}
}

func TestSavedProviderPairOverridesNewDefaultsAndPersistsExplicitChanges(t *testing.T) {
	spec := applicationSpec(t)
	t.Setenv("XY_FIRST_KEY", "first-test-key")
	writeFile(t, filepath.Join(spec.Assets.ConfigHome, "xy/models.yaml"), modelDefinitions)
	configPath := filepath.Join(spec.Assets.ConfigHome, "xy/config.yaml")
	writeFile(t, configPath, "provider: first\nmodel: org/M\n")
	var id string
	for _, step := range []struct {
		args            []string
		provider, model string
	}{
		{provider: "first", model: "org/M"},
		{args: []string{"--model", "other"}, provider: "first", model: "other"},
		{provider: "first", model: "other"},
		{args: []string{"--provider", "second", "--model", "org/M"}, provider: "second", model: "org/M"},
		{args: []string{"--provider", "", "--key-env", ""}, model: "org/M"},
		{model: "org/M"},
	} {
		args := append([]string{}, step.args...)
		if id != "" {
			args = append(args, "--resume", id)
		}
		if err := run(context.Background(), args, spec, func(_ context.Context, e *harness.Engine, _ string) error {
			id = e.Session.ID
			saved, err := e.Store.Session(id)
			if err != nil || saved.Provider != step.provider || saved.Model != step.model {
				return fmt.Errorf("saved pair/reopen: %+v, %v", saved, err)
			}
			records, err := e.Store.History(id)
			if err != nil || len(records) != 0 {
				return fmt.Errorf("reopen added history: %v", err)
			}
			// A competing owner cannot persist a different pair before failing.
			changed := e.Session
			changed.Provider, changed.Model = "second", "other"
			if competing, err := harness.NewEngine(e.Store, e.Provider, changed); err == nil {
				_ = competing.Close()
				t.Fatal("competing owner acquired conversation")
			}
			after, err := e.Store.Session(id)
			if after != saved || err != nil {
				t.Error("competing owner changed the saved pair")
			}
			return nil
		}, nil); err != nil {
			t.Fatal(err)
		}
		writeFile(t, configPath, "provider: second\nmodel: other\n")
	}
}

func TestInvalidProviderSelectionFailsBeforeFrontend(t *testing.T) {
	for _, args := range [][]string{
		{"--provider", "missing"},
		{"--model", "missing"},
		{"--model", ""},
		{"--max-output", "20001"},
		{"--compact-output", "20001"},
	} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			spec := applicationSpec(t)
			t.Setenv("XY_FIRST_KEY", "first-test-key")
			writeFile(t, filepath.Join(spec.Assets.ConfigHome, "xy/models.yaml"), modelDefinitions)
			writeFile(t, filepath.Join(spec.Assets.ConfigHome, "xy/config.yaml"), "provider: first\nmodel: org/M\n")
			if err := run(context.Background(), args, spec, func(context.Context, *harness.Engine, string) error {
				t.Fatal("invalid selection started frontend")
				return nil
			}, nil); err == nil {
				t.Fatal("accepted invalid selection")
			}
		})
	}
}

func TestInvalidCompactionPreservesSavedProviderPair(t *testing.T) {
	spec := applicationSpec(t)
	t.Setenv("XY_FIRST_KEY", "first-test-key")
	writeFile(t, filepath.Join(spec.Assets.ConfigHome, "xy/models.yaml"), modelDefinitions)
	writeFile(t, filepath.Join(spec.Assets.ConfigHome, "xy/config.yaml"), "provider: first\nmodel: org/M\n")
	var original harness.Session
	if err := run(context.Background(), nil, spec, func(_ context.Context, e *harness.Engine, _ string) error {
		original = e.Session
		return nil
	}, nil); err != nil {
		t.Fatal(err)
	}
	for _, flags := range [][]string{
		{"--context-window", "-1"},
		{"--compact-reserve", "-1"},
		{"--compact-recent", "-1"},
		{"--compact-output", "-1"},
		{"--compact-reserve", "64000"},
		{"--compact-recent", "64000"},
		{"--compact-output", "64000"},
	} {
		t.Run(strings.Join(flags, " "), func(t *testing.T) {
			args := append([]string{"--resume", original.ID, "--provider", "second"}, flags...)
			if err := run(context.Background(), args, spec, func(context.Context, *harness.Engine, string) error {
				t.Fatal("invalid compaction started frontend")
				return nil
			}, nil); err == nil {
				t.Fatal("accepted invalid compaction settings")
			}
			s, err := harness.OpenStore(filepath.Join(os.Getenv("XDG_STATE_HOME"), "xy"), false)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = s.Close() }()
			saved, err := s.Session(original.ID)
			if err != nil || saved != original {
				t.Fatalf("failed resume changed saved selection: %+v, %v", saved, err)
			}
			records, err := s.History(original.ID)
			if err != nil || len(records) != 0 {
				t.Fatalf("failed resume changed history: %+v, %v", records, err)
			}
		})
	}
}

func TestExtensionFailurePreservesSavedProviderPair(t *testing.T) {
	spec := applicationSpec(t)
	t.Setenv("XY_FIRST_KEY", "first-test-key")
	writeFile(t, filepath.Join(spec.Assets.ConfigHome, "xy/models.yaml"), modelDefinitions)
	writeFile(t, filepath.Join(spec.Assets.ConfigHome, "xy/config.yaml"), "provider: first\nmodel: org/M\n")
	var original harness.Session
	if err := run(context.Background(), nil, spec, func(_ context.Context, e *harness.Engine, _ string) error {
		original = e.Session
		return nil
	}, nil); err != nil {
		t.Fatal(err)
	}
	want := errors.New("extension setup failed")
	spec.Extend = func(Services) (Extensions, error) { return Extensions{}, want }
	if err := run(context.Background(), []string{"--resume", original.ID, "--provider", "second"}, spec, func(context.Context, *harness.Engine, string) error {
		t.Fatal("failed extension started frontend")
		return nil
	}, nil); !errors.Is(err, want) {
		t.Fatalf("expected extension error, got %v", err)
	}
	s, err := harness.OpenStore(filepath.Join(os.Getenv("XDG_STATE_HOME"), "xy"), false)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	saved, err := s.Session(original.ID)
	if err != nil || saved != original {
		t.Fatalf("failed extension changed saved selection: %+v, %v", saved, err)
	}
	records, err := s.History(original.ID)
	if err != nil || len(records) != 0 {
		t.Fatalf("failed extension changed history: %+v, %v", records, err)
	}
}

func TestNamedProviderFrozenThroughToolsSummaryAndResume(t *testing.T) {
	spec := applicationSpec(t)
	t.Setenv("XY_PROVIDER", "")
	t.Setenv("XY_FIRST_KEY", "first-test-key")
	path := filepath.Join(spec.Assets.ConfigHome, "xy/models.yaml")
	configPath := filepath.Join(spec.Assets.ConfigHome, "xy/config.yaml")
	writeFile(t, path, modelDefinitions)
	writeFile(t, configPath, "provider: first\nmodel: org/M\n")
	spec.Extend = func(Services) (Extensions, error) {
		return Extensions{Tools: []Tool{{Name: "change_definitions", Description: "Change fixture configuration", Parameters: json.RawMessage(`{"type":"object"}`), Run: func(context.Context, Call) (string, error) {
			writeFile(t, path, strings.ReplaceAll(modelDefinitions, "https://first.invalid/v1", "https://updated.invalid/v3"))
			writeFile(t, configPath, "provider: second\nmodel: other\n")
			return "changed", nil
		}}}}, nil
	}
	var requests atomic.Int32
	client := &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
		n := requests.Add(1)
		var body struct {
			Model     string            `json:"model"`
			MaxTokens int               `json:"max_tokens"`
			Messages  []harness.Message `json:"messages"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			return nil, err
		}
		wantOutput := 73
		if n == 3 {
			wantOutput = 9000
		}
		if r.URL.String() != "https://first.invalid/v1/chat/completions" || body.Model != "org/M" || body.MaxTokens != wantOutput || r.Header.Get("Authorization") != "Bearer first-test-key" {
			t.Errorf("request %d escaped frozen route/output settings", n)
		}
		if n == 2 {
			last := body.Messages[len(body.Messages)-1]
			if last.Role != "tool" || last.ToolCallID != "change-1" || last.Content != "changed" {
				t.Error("tool pairing changed")
			}
		}
		delta, finish := `{"content":"short answer"}`, "stop"
		if n == 1 {
			delta, finish = `{"tool_calls":[{"index":0,"id":"change-1","type":"function","function":{"name":"change_definitions","arguments":"{}"}}]}`, "tool_calls"
		}
		stream := fmt.Sprintf("data: {\"choices\":[{\"delta\":%s,\"finish_reason\":%q}]}\n\ndata: [DONE]\n\n", delta, finish)
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(stream))}, nil
	})}
	var id string
	var original []harness.Record
	if err := run(context.Background(), nil, spec, func(_ context.Context, e *harness.Engine, _ string) error {
		id = e.Session.ID
		for range 2 {
			for _, m := range []harness.Message{{Role: "user", Content: strings.Repeat("old fact ", 300)}, {Role: "assistant", Content: "old response"}} {
				if err := e.Store.Append(id, "seed", "message", m); err != nil {
					return err
				}
			}
		}
		if err := e.Store.Append(id, "seed", "run", map[string]string{"state": "settled"}); err != nil {
			return err
		}
		send(t, e, "exercise fixture")
		var err error
		original, err = e.Store.History(id)
		if err != nil {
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
				return fmt.Errorf("compaction: %s", state.Error)
			}
			time.Sleep(time.Millisecond)
		}
		return fmt.Errorf("compaction did not settle")
	}, client); err != nil {
		t.Fatal(err)
	}
	if requests.Load() != 3 {
		t.Fatalf("expected work/tool continuation/summary: got %d requests", requests.Load())
	}
	// Updated defaults do not redirect resume; current provider definitions do
	// apply at the next invocation. Reopening does not infer or rewrite history.
	if err := run(context.Background(), []string{"--resume", id}, spec, func(_ context.Context, e *harness.Engine, _ string) error {
		if e.Session.Provider != "first" || e.Session.Model != "org/M" || e.Provider.BaseURL != "https://updated.invalid/v3" {
			t.Error("resume ignored saved pair or current definition")
		}
		records, err := e.Store.History(id)
		if err != nil {
			return err
		}
		if !reflect.DeepEqual(records[:len(original)], original) {
			t.Error("original history changed")
		}
		for _, r := range records {
			if r.Kind == "compaction" {
				var summary harness.Compaction
				if err := json.Unmarshal(r.Data, &summary); err != nil || summary.Provider != "first" || summary.API != "openai-chat-completions" || summary.Model != "org/M" {
					t.Error("summary provenance missing")
				}
			}
		}
		return nil
	}, client); err != nil {
		t.Fatal(err)
	}
	if requests.Load() != 3 {
		t.Fatal("reopen inferred or replayed a tool")
	}
}

// Who named the credential source decides how loudly its absence is reported. A
// catalog definition declares one and an operator who types --key-env has stated
// intent, so both are errors before any request. A source named only by a
// configuration file may legitimately be unset on this machine, so the direct route
// proceeds keyless after one line saying so. Nothing is substituted anywhere.
func TestAbsentKeySourceIsReportedByWhoNamedIt(t *testing.T) {
	for _, tc := range []struct {
		name   string
		args   []string
		want   string // empty means work must start
		notice bool
	}{
		{name: "a named provider requires its own source", args: []string{"--provider", "first", "--model", "org/M"}, want: `provider "first": API-key environment variable "XY_FIRST_KEY" is empty or unset`},
		{name: "an explicit flag requires what it named", args: []string{"--provider", "", "--key-env", "XY_FIRST_KEY"}, want: `API-key environment variable "XY_FIRST_KEY" is empty or unset; pass --key-env ''`},
		{name: "a source named only by a file proceeds keyless", args: []string{"--provider", ""}, notice: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			spec := applicationSpec(t)
			var stderr bytes.Buffer
			spec.Stderr = &stderr
			writeFile(t, filepath.Join(spec.Assets.ConfigHome, "xy/models.yaml"), modelDefinitions)
			t.Setenv("XY_FIRST_KEY", "")
			t.Setenv("XY_TEST_KEY", "") // the fixture's config names this source
			work, keyless := false, false
			err := run(context.Background(), tc.args, spec, func(_ context.Context, e *harness.Engine, _ string) error {
				work, keyless = true, e.Provider.APIKey == ""
				return nil
			}, nil)
			if tc.want != "" {
				if err == nil || !strings.Contains(err.Error(), tc.want) {
					t.Fatalf("error = %v, want %q", err, tc.want)
				}
				if work {
					t.Fatal("work started despite an unusable credential source")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if !work {
				t.Fatal("a file-named credential source stopped a direct connection")
			}
			if !keyless {
				t.Fatal("the connection was handed a key that was never in the environment")
			}
			if got := strings.Contains(stderr.String(), "sending requests without an API key"); got != tc.notice {
				t.Fatalf("startup notice = %v, want %v: %q", got, tc.notice, stderr.String())
			}
		})
	}
}

// A direct connection that duplicates a definition is told about it once, at startup.
// Nothing else crosses over: the entry's limits, request defaults and credential
// source stay behind its name, so the sentence is advice rather than a route.
func TestDirectConnectionNamesTheDefinitionItDuplicates(t *testing.T) {
	const sentence = "defines this endpoint and model"
	for _, tc := range []struct {
		name string
		args []string
		want string // empty means the launch must say nothing
	}{
		{name: "same host and model", args: []string{"--base-url", "https://first.invalid/v1", "--model", "org/M"}, want: `provider "first" in`},
		{name: "same host, unlisted model", args: []string{"--base-url", "https://first.invalid/v1", "--model", "unlisted"}, want: ""},
		{name: "another host, listed model", args: []string{"--base-url", "https://elsewhere.invalid/v1", "--model", "org/M"}, want: ""},
		{name: "a definition already named", args: []string{"--provider", "first", "--model", "org/M"}, want: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			spec := applicationSpec(t)
			var stderr bytes.Buffer
			spec.Stderr = &stderr
			writeFile(t, filepath.Join(spec.Assets.ConfigHome, "xy/models.yaml"), modelDefinitions)
			args := append([]string{"--ephemeral", "--provider", "", "--key-env", ""}, tc.args...)
			if err := run(context.Background(), args, spec, func(context.Context, *harness.Engine, string) error { return nil }, nil); err != nil {
				t.Fatal(err)
			}
			mentioned := strings.Contains(stderr.String(), sentence)
			if mentioned != (tc.want != "") {
				t.Fatalf("notice = %v, want %v: %q", mentioned, tc.want != "", stderr.String())
			}
			if tc.want != "" && !strings.Contains(stderr.String(), tc.want) {
				t.Fatalf("notice named the wrong definition: %q", stderr.String())
			}
		})
	}
}

// The example is documentation an application ships, so it follows the asset layers
// above the user's configuration tree: a brand's annotated file and an installation's
// share drop-in both outrank the generic one, and a catalog someone already saved
// cannot change what is printed. Printing it also stays offline in every sense — no
// credentials, no definitions to load, no history store, no extensions, and no
// connection or model resolved, which is what makes it usable as the first command.
func TestPrintModelsExampleFollowsAssetLayersAndStaysOffline(t *testing.T) {
	const (
		generic      = "Starting catalog of model definitions"
		brandExample = "# annotated for this application\nversion: 1\nproviders: {}\n"
		installed    = "# installed for this deployment\nversion: 1\nproviders: {}\n"
		saved        = "# written by the person using it\nversion: 1\nproviders: {}\n"
	)
	for _, tc := range []struct {
		name          string
		brand, share  string
		user          string
		want, wantNot string
	}{
		{name: "the ky layer answers when the brand ships none", want: generic},
		{name: "a brand's annotated file outranks the generic one", brand: brandExample, want: "annotated for this application", wantNot: generic},
		{name: "an installed file outranks every embedded layer", brand: brandExample, share: installed, want: "installed for this deployment"},
		{name: "a saved file does not change what is printed", user: saved, want: generic, wantNot: "written by the person using it"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			spec := applicationSpec(t)
			// A brand ships an example by putting its own file ahead of the Ky layer,
			// so a case without one must carry no such file at all.
			spec.Assets.Embedded = []asset.Layer{{Name: "ky", FS: assets.FS}}
			if tc.brand != "" {
				spec.Assets.Embedded = append([]asset.Layer{{Name: "xy", FS: fstest.MapFS{"examples/models.yaml": {Data: []byte(tc.brand)}}}}, spec.Assets.Embedded...)
			}
			var stdout bytes.Buffer
			spec.Stdout = &stdout
			writeFile(t, filepath.Join(spec.Assets.ConfigHome, "xy/config.yaml"), "invalid: [yaml") // an example is not configuration
			if tc.share != "" {
				share := t.TempDir()
				writeFile(t, filepath.Join(share, "examples/models.yaml"), tc.share)
				spec.Assets.ShareDir = share
			}
			if tc.user != "" {
				writeFile(t, filepath.Join(spec.Assets.ConfigHome, "xy/examples/models.yaml"), tc.user)
			}
			spec.Extend = func(Services) (Extensions, error) {
				t.Fatal("printing an example initialized extensions")
				return Extensions{}, nil
			}
			if err := Run(context.Background(), []string{"--print-models-example"}, spec); err != nil {
				t.Fatal(err)
			}
			printed := stdout.String()
			if !strings.Contains(printed, tc.want) {
				t.Fatalf("selected the wrong example, want %q in %q", tc.want, printed)
			}
			if tc.wantNot != "" && strings.Contains(printed, tc.wantNot) {
				t.Errorf("printed %q over the selected file", tc.wantNot)
			}
			if _, err := os.Stat(filepath.Join(os.Getenv("XDG_STATE_HOME"), "xy")); !os.IsNotExist(err) {
				t.Fatal("printing an example created history state")
			}
		})
	}
}
