package assembly

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kybernata/ky/application"
	"github.com/kybernata/ky/asset"
	"github.com/kybernata/ky/extensions/herdr"
	"github.com/kybernata/ky/internal/harness"
)

// A tiny external Herdr registry fixture: tests observe the agent that a CLI
// consumer would discover, not reporter call counts or private helpers.
func TestHerdrCLI(_ *testing.T) {
	if os.Getenv("KY_TEST_HERDR_CLI") != "1" {
		return
	}
	args := os.Args
	for len(args) > 0 && args[0] != "--" {
		args = args[1:]
	}
	args = args[1:]
	path := os.Getenv("KY_TEST_HERDR_REGISTRY")
	if len(args) < 3 || args[0] != "pane" {
		os.Exit(2)
	}
	if args[1] == "release-agent" {
		_ = os.Remove(path)
		os.Exit(0)
	}
	entry := map[string]string{"pane": args[2]}
	if b, err := os.ReadFile(path); err == nil {
		_ = json.Unmarshal(b, &entry)
	}
	for i := 3; i < len(args); i++ {
		if args[i] == "--" {
			b, _ := json.Marshal(args[i+1:])
			entry["resume"] = string(b)
			break
		}
		key, value, ok := strings.Cut(strings.TrimPrefix(args[i], "--"), "=")
		if !ok && i+1 < len(args) {
			i++
			value = args[i]
		}
		if key == "token" {
			key, value, _ = strings.Cut(value, "=")
		}
		entry[key] = value
	}
	b, _ := json.Marshal(entry)
	if err := os.WriteFile(path+".next", b, 0o600); err != nil {
		os.Exit(1)
	}
	if err := os.Rename(path+".next", path); err != nil {
		os.Exit(1)
	}
	os.Exit(0)
}

type herdrProvider func(*http.Request) (*http.Response, error)

func (f herdrProvider) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestHerdrActivityAndRelease(t *testing.T) {
	for _, tc := range []struct{ name, mode string }{{"ky", "ephemeral"}, {"xy", "ephemeral"}, {"ky", "saved"}, {"xy", "saved"}, {"ky", "apostrophe's"}} {
		t.Run(tc.name+"/"+tc.mode, func(t *testing.T) {
			name := tc.name
			dir := t.TempDir()
			registry := filepath.Join(dir, "agents.json")
			binary, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			executable := filepath.Join(dir, name+"l")
			if err := os.Symlink(binary, executable); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
			original := os.Args[0]
			os.Args[0] = executable
			t.Cleanup(func() { os.Args[0] = original })
			cli := filepath.Join(dir, "herdr")
			if err := os.WriteFile(cli, []byte("#!/bin/sh\nexec \"$KY_TEST_HERDR_BINARY\" -test.run='^TestHerdrCLI$' -- \"$@\"\n"), 0o700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("KY_TEST_HERDR_CLI", "1")
			t.Setenv("KY_TEST_HERDR_BINARY", binary)
			t.Setenv("KY_TEST_HERDR_REGISTRY", registry)
			t.Setenv("GORACE", "atexit_sleep_ms=0")
			t.Setenv("HERDR_ENV", "1")
			t.Setenv("HERDR_PANE_ID", "w3:p7")
			t.Setenv("HERDR_SOCKET_PATH", filepath.Join(dir, "enclosing.sock"))
			t.Setenv("HERDR_BIN_PATH", cli)
			t.Setenv("XDG_RUNTIME_DIR", dir)
			waitEntry := func(expected map[string]string) {
				t.Helper()
				deadline := time.Now().Add(5 * time.Second)
				for time.Now().Before(deadline) {
					b, _ := os.ReadFile(registry)
					var entry map[string]string
					if json.Unmarshal(b, &entry) == nil && entry["agent"] == name && entry["pane"] == "w3:p7" {
						matches := true
						for k, v := range expected {
							matches = matches && entry[k] == v
						}
						if matches {
							return
						}
					}
					time.Sleep(10 * time.Millisecond)
				}
				b, _ := os.ReadFile(registry)
				t.Fatalf("%s agent did not acquire %v: %s", name, expected, b)
			}
			release := make(chan struct{})
			client := &http.Client{Transport: herdrProvider(func(r *http.Request) (*http.Response, error) {
				select {
				case <-r.Context().Done():
					return nil, r.Context().Err()
				case <-release:
				}
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("data: {\"choices\":[{\"delta\":{\"content\":\"ready\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")), Header: http.Header{"Content-Type": {"text/event-stream"}}}, nil
			})}
			t.Setenv("KY_TEST_HERDR_KEY", "fixture-credential-not-for-layout")
			args := []string{"--store", filepath.Join(dir, tc.mode), "--base-url", "https://fixture.invalid/v1", "--model", "fixture", "--key-env", "KY_TEST_HERDR_KEY", "--headless", "--auto-compact=false", "--context-window=65432", "--max-output=1234"}
			if tc.mode == "ephemeral" {
				args = append(args, "--ephemeral")
			}
			if tc.name == "ky" && tc.mode == "ephemeral" {
				args = append(args, "--herdr") // Old launch recipes still parse.
			}
			if tc.name == "xy" {
				args = append(args, "--terminal-status=false")
			}
			var stderr bytes.Buffer
			// An empty config home keeps the developer's own config.yaml and
			// models.yaml (a default provider, say) out of the fixture launch.
			err = Run(context.Background(), args, application.Spec{Assets: asset.Options{Name: name, ConfigHome: t.TempDir()}, Stdout: io.Discard, Stderr: &stderr}, Frontend{Plugins: []application.Plugin{herdr.Plugin()}, Client: client, Flags: func(f *flag.FlagSet) { f.Bool("headless", false, "fixture frontend") }, Run: func(_ context.Context, e *harness.Engine, _ string) error {
				waitEntry(map[string]string{"state": "idle", "title": name + " · " + e.Target.Conversation[:8], "ky_model": "fixture", "ky_activity": "idle"})
				b, _ := os.ReadFile(registry)
				var entry map[string]string
				_ = json.Unmarshal(b, &entry)
				if bytes.Contains(b, []byte(os.Getenv("KY_TEST_HERDR_KEY"))) {
					t.Fatal("credential value entered Herdr metadata")
				}
				if tc.mode == "saved" {
					var argv []string
					if err := json.Unmarshal([]byte(entry["resume"]), &argv); err != nil || len(argv) == 0 || argv[0] != name+"l" {
						t.Fatalf("resume executable: %s", entry["resume"])
					}
					for _, want := range []string{"--store=" + filepath.Join(dir, tc.mode), "--resume=" + e.Target.Conversation, "--model=fixture", "--base-url=https://fixture.invalid/v1", "--key-env=KY_TEST_HERDR_KEY", "--headless=true", "--auto-compact=false", "--context-window=65432", "--max-output=1234"} {
						if !strings.Contains("\x00"+strings.Join(argv, "\x00")+"\x00", "\x00"+want+"\x00") {
							t.Fatalf("resume lost %q: %v", want, argv)
						}
					}
					if got := strings.Contains(strings.Join(argv, "\x00"), "--terminal-status=false"); got != (tc.name == "xy") || e.TerminalStatus != (tc.name != "xy") {
						t.Fatalf("terminal-status opt-out lost or default disabled: %v", argv)
					}
				} else if entry["resume"] != "" {
					t.Fatalf("nonrestorable session advertised resume: %s", entry["resume"])
				}
				if _, err := e.SetTitle(harness.TitleCommand{Caller: "native-fixture", ID: "title", Target: e.Target, Title: "Two words = a title", ExpectedRevision: e.State().Session.Title.Revision}); err != nil {
					return err
				}
				waitEntry(map[string]string{"title": "Two words = a title", "ky_title": "Two words = a title"})
				if _, err := e.Execute(harness.Command{Caller: "native-fixture", ID: "one", Target: e.Target, Kind: "message", Text: "hello"}); err != nil {
					return err
				}
				waitEntry(map[string]string{"state": "working", "ky_activity": "waiting"})
				close(release)
				waitEntry(map[string]string{"state": "idle", "ky_activity": "idle"})
				return nil
			}})
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(stderr.String(), ": Herdr") {
				t.Fatalf("Herdr integration wrote to the terminal: %s", stderr.String())
			}
			if _, err := os.Stat(registry); !os.IsNotExist(err) {
				t.Fatalf("agent not released: %v", err)
			}
		})
	}
}
