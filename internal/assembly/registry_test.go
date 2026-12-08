package assembly

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"testing/fstest"

	"github.com/kybernata/ky/application"
	"github.com/kybernata/ky/asset"
	"github.com/kybernata/ky/assets"
	"github.com/kybernata/ky/internal/harness"
)

// registryEnv gives one test disposable XDG roots and returns the state base.
func registryEnv(t *testing.T) string {
	t.Helper()
	state := t.TempDir()
	t.Setenv("XDG_STATE_HOME", state)
	t.Setenv("XDG_RUNTIME_DIR", t.TempDir())
	for _, prefix := range []string{"KY_", "XY_"} {
		for _, key := range []string{"PROVIDER", "BASE_URL", "MODEL", "MESSAGING_PORT"} {
			t.Setenv(prefix+key, "")
		}
	}
	return state
}

func registrySpec(t *testing.T, name string, stderr io.Writer) application.Spec {
	t.Helper()
	options := asset.Options{Name: name, ConfigHome: t.TempDir()}
	if name == "xy" {
		options.Embedded = []asset.Layer{
			{Name: "xy", FS: fstest.MapFS{"config.default.yaml": {Data: []byte("base_url: https://provider.invalid\nmodel: file-model\n")}}},
			{Name: "ky", FS: assets.FS},
		}
	}
	return application.Spec{Assets: options, Stdout: io.Discard, Stderr: stderr}
}

// withExecutable makes the next normal runs record path as the invoked binary.
func withExecutable(t *testing.T, path string) {
	t.Helper()
	previous := invokedExecutable
	invokedExecutable = func() string { return path }
	t.Cleanup(func() { invokedExecutable = previous })
}

func touch(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, nil, 0o700); err != nil {
		t.Fatal(err)
	}
}

var normalRun = []string{"--ephemeral", "--base-url", "https://provider.invalid", "--model", "fixture", "--key-env", ""}

func runNormally(t *testing.T, spec application.Spec, kind string) {
	t.Helper()
	ran := false
	frontend := Frontend{Kind: kind, Run: func(context.Context, *harness.Engine, string) error {
		ran = true
		return nil
	}}
	if err := Run(context.Background(), normalRun, spec, frontend); err != nil {
		t.Fatal(err)
	}
	if !ran {
		t.Fatal("frontend did not run")
	}
}

func readEntry(t *testing.T, state, name string) (registryEntry, []byte) {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(state, asset.ReservedName, name+".json"))
	if err != nil {
		t.Fatal(err)
	}
	var entry registryEntry
	if err := json.Unmarshal(b, &entry); err != nil {
		t.Fatal(err)
	}
	return entry, b
}

func TestRegistryRecordsBothFrontendsPerNamespace(t *testing.T) {
	for _, name := range []string{"ky", "xy"} {
		t.Run(name, func(t *testing.T) {
			state := registryEnv(t)
			bin := t.TempDir()
			specName := name
			if name == "ky" {
				specName = "" // the zero spec selects ky
			}
			spec := registrySpec(t, specName, io.Discard)
			full, lean := filepath.Join(bin, name), filepath.Join(bin, name+"l")
			touch(t, full)
			touch(t, lean)
			withExecutable(t, full)
			runNormally(t, spec, "full")
			withExecutable(t, lean)
			runNormally(t, spec, "lean")

			entry, raw := readEntry(t, state, name)
			configDir := filepath.Join(spec.Assets.ConfigHome, name)
			want := registryEntry{
				applicationFacts: applicationFacts{
					Schema: 1, Application: name, ConfigDir: configDir, ConfigD: filepath.Join(configDir, "config.d"),
					StateDir: filepath.Join(state, name), KyVersion: kyVersion(),
					Capabilities: []string{"config.d", "mcp.servers", "skills.sources"},
				},
				Binaries: []registryBinary{{Path: full, Frontend: "full"}, {Path: lean, Frontend: "lean"}},
			}
			if got, _ := json.Marshal(entry); !bytes.Equal(got, mustJSON(t, want)) {
				t.Fatalf("entry = %s\nwant    %s", got, mustJSON(t, want))
			}
			// The documented field order is the wire order.
			if !strings.HasPrefix(string(raw), "{\n  \"schema\": 1,\n  \"application\": ") || !strings.Contains(string(raw), "\"capabilities\": [") {
				t.Fatalf("unexpected layout:\n%s", raw)
			}
			for path, mode := range map[string]os.FileMode{
				filepath.Join(state, asset.ReservedName):               0o700,
				filepath.Join(state, asset.ReservedName, name+".json"): 0o600,
				filepath.Join(state, asset.ReservedName, name+".lock"): 0o600,
			} {
				info, err := os.Stat(path)
				if err != nil {
					t.Fatal(err)
				}
				if info.Mode().Perm() != mode {
					t.Fatalf("%s mode %v, want %v", path, info.Mode().Perm(), mode)
				}
			}
			matches, _ := filepath.Glob(filepath.Join(state, asset.ReservedName, "*"))
			if len(matches) != 2 {
				t.Fatalf("registry folder holds %v, want only the entry and its lock", matches)
			}
		})
	}
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestRegistryRewritesOnlyOnChangeAndPrunesMissingBinaries(t *testing.T) {
	folder := filepath.Join(t.TempDir(), asset.ReservedName)
	bin := t.TempDir()
	kept, gone, self := filepath.Join(bin, "kept"), filepath.Join(bin, "gone"), filepath.Join(bin, "self")
	touch(t, kept)
	touch(t, self)
	facts := applicationFacts{Schema: registrySchema, Application: "ky", Capabilities: []string{}}
	if err := os.MkdirAll(folder, 0o700); err != nil {
		t.Fatal(err)
	}
	old := registryEntry{applicationFacts: facts, Binaries: []registryBinary{{Path: gone, Frontend: "full"}, {Path: kept, Frontend: "lean"}, {Path: self, Frontend: "full"}}}
	entryPath := filepath.Join(folder, "ky.json")
	if err := os.WriteFile(entryPath, mustJSON(t, old), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := recordApplication(folder, facts, registryBinary{Path: self, Frontend: "lean"}); err != nil {
		t.Fatal(err)
	}
	var entry registryEntry
	if err := json.Unmarshal(mustRead(t, entryPath), &entry); err != nil {
		t.Fatal(err)
	}
	want := []registryBinary{{Path: kept, Frontend: "lean"}, {Path: self, Frontend: "lean"}}
	if !bytes.Equal(mustJSON(t, entry.Binaries), mustJSON(t, want)) {
		t.Fatalf("binaries = %+v, want %+v", entry.Binaries, want)
	}

	before := inode(t, entryPath)
	if err := recordApplication(folder, facts, registryBinary{Path: self, Frontend: "lean"}); err != nil {
		t.Fatal(err)
	}
	if inode(t, entryPath) != before {
		t.Fatal("unchanged entry was rewritten")
	}

	newer := []byte(`{"schema": 2, "application": "ky", "future": true}`)
	if err := os.WriteFile(entryPath, newer, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := recordApplication(folder, facts, registryBinary{Path: self, Frontend: "lean"}); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(mustRead(t, entryPath), newer) {
		t.Fatal("a newer schema entry was downgraded")
	}

	if err := os.WriteFile(entryPath, []byte("not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := recordApplication(folder, facts, registryBinary{Path: self, Frontend: "lean"}); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(mustRead(t, entryPath), &entry); err != nil || len(entry.Binaries) != 1 {
		t.Fatalf("an unreadable entry was not replaced: %+v, %v", entry, err)
	}
}

func inode(t *testing.T, path string) uint64 {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return info.Sys().(*syscall.Stat_t).Ino
}

func TestRegistryConcurrentWritersMergeEveryBinary(t *testing.T) {
	folder := filepath.Join(t.TempDir(), asset.ReservedName)
	bin := t.TempDir()
	facts := applicationFacts{Schema: registrySchema, Application: "xy", Capabilities: []string{}}
	const writers = 16
	var wg sync.WaitGroup
	errs := make(chan error, writers)
	for i := range writers {
		path := filepath.Join(bin, fmt.Sprintf("xy-%02d", i))
		touch(t, path)
		frontend := "full"
		if i%2 == 1 {
			frontend = "lean"
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs <- recordApplication(folder, facts, registryBinary{Path: path, Frontend: frontend})
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	var entry registryEntry
	if err := json.Unmarshal(mustRead(t, filepath.Join(folder, "xy.json")), &entry); err != nil {
		t.Fatal(err)
	}
	if len(entry.Binaries) != writers {
		t.Fatalf("lost a concurrent writer: %d of %d binaries", len(entry.Binaries), writers)
	}
	if matches, _ := filepath.Glob(filepath.Join(folder, ".xy.json.tmp-*")); len(matches) != 0 {
		t.Fatalf("temporary files left behind: %v", matches)
	}
}

func TestOfflinePathsWriteNoRegistryEntry(t *testing.T) {
	state := registryEnv(t)
	store := t.TempDir()
	for _, args := range [][]string{
		{"--help"},
		{"--list", "--store", store},
		{"--history", "missing", "--store", store},
		{"--list-models"},
		{"--print-models-example"},
		{"--explain-config"},
		{"debug-recent-errors", "--store", store},
		{"cleanup-runtime", "--directory", t.TempDir()},
		{"retained-history", "--store", store},
		{"mcp", "status"},
		{"paths", "--json"},
	} {
		for _, kind := range []string{"full", "lean"} {
			frontend := Frontend{Kind: kind, Run: func(context.Context, *harness.Engine, string) error {
				t.Fatalf("%v started the frontend", args)
				return nil
			}}
			// Errors are allowed: only the absence of side effects is checked.
			_ = Run(context.Background(), args, registrySpec(t, "", io.Discard), frontend)
			if _, err := os.Lstat(filepath.Join(state, asset.ReservedName)); !os.IsNotExist(err) {
				t.Fatalf("%s %v touched the registry: %v", kind, args, err)
			}
		}
	}
	// Control: the same environment and spec do write on a normal run.
	runNormally(t, registrySpec(t, "", io.Discard), "lean")
	readEntry(t, state, "ky")
}

func TestRegistryFailureDoesNotStopTheRun(t *testing.T) {
	state := registryEnv(t)
	// A file where the folder belongs makes every registry write fail.
	if err := os.WriteFile(filepath.Join(state, asset.ReservedName), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	runNormally(t, registrySpec(t, "xy", &stderr), "lean")
	if got := strings.Count(stderr.String(), "xy: application registry: "); got != 1 {
		t.Fatalf("want one registry diagnostic, got %d in %q", got, stderr.String())
	}
}

func TestRegistryNameIsReserved(t *testing.T) {
	if _, err := asset.New(asset.Options{Name: asset.ReservedName, ConfigHome: t.TempDir()}); err == nil {
		t.Fatal("the registry folder name was accepted as a namespace")
	}
	registryEnv(t)
	err := Run(context.Background(), normalRun, registrySpec(t, asset.ReservedName, io.Discard), Frontend{Kind: "lean"})
	if err == nil || !strings.Contains(err.Error(), "reserved") {
		t.Fatalf("reserved namespace ran: %v", err)
	}
}
