package assembly

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/kybernata/ky/application"
	"github.com/kybernata/ky/internal/harness"
)

func describe(t *testing.T, spec application.Spec, kind string) []byte {
	t.Helper()
	var out bytes.Buffer
	spec.Stdout = &out
	frontend := Frontend{Kind: kind, Run: func(context.Context, *harness.Engine, string) error {
		t.Fatal("paths started the frontend")
		return nil
	}}
	if err := Run(context.Background(), []string{"paths", "--json"}, spec, frontend); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

// treeOf lists every path under root, so a test can prove nothing was written.
func treeOf(t *testing.T, root string) []string {
	t.Helper()
	var paths []string
	if err := filepath.WalkDir(root, func(path string, _ os.DirEntry, err error) error {
		paths = append(paths, path)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return paths
}

func TestPathsMatchesRegistryEntryAndIgnoresBrokenConfig(t *testing.T) {
	for _, name := range []string{"ky", "xy"} {
		for _, kind := range []string{"full", "lean"} {
			t.Run(name+"-"+kind, func(t *testing.T) {
				state := registryEnv(t)
				runtime := os.Getenv("XDG_RUNTIME_DIR")
				specName := name
				if name == "ky" {
					specName = ""
				}
				spec := registrySpec(t, specName, io.Discard)
				binary := filepath.Join(t.TempDir(), name)
				touch(t, binary)
				withExecutable(t, binary)
				configFile := filepath.Join(spec.Assets.ConfigHome, name, "config.yaml")
				touch(t, configFile)
				if err := os.WriteFile(configFile, []byte("not: [valid"), 0o600); err != nil {
					t.Fatal(err)
				}
				configTree := treeOf(t, spec.Assets.ConfigHome)

				broken := describe(t, spec, kind)
				if got := treeOf(t, state); len(got) != 1 {
					t.Fatalf("paths wrote state: %v", got)
				}
				if got := treeOf(t, runtime); len(got) != 1 {
					t.Fatalf("paths wrote runtime files: %v", got)
				}
				if got := treeOf(t, spec.Assets.ConfigHome); len(got) != len(configTree) {
					t.Fatalf("paths wrote config files: %v", got)
				}

				if err := os.Remove(configFile); err != nil {
					t.Fatal(err)
				}
				if healthy := describe(t, spec, kind); !bytes.Equal(broken, healthy) {
					t.Fatalf("a broken config changed the output:\n%s\n%s", broken, healthy)
				}
				runNormally(t, spec, kind)
				entry, _ := readEntry(t, state, name)
				var description selfDescription
				if err := json.Unmarshal(broken, &description); err != nil {
					t.Fatal(err)
				}
				if !bytes.Equal(mustJSON(t, description.applicationFacts), mustJSON(t, entry.applicationFacts)) {
					t.Fatalf("paths and registry disagree:\n%s\n%s", mustJSON(t, description.applicationFacts), mustJSON(t, entry.applicationFacts))
				}
				if len(entry.Binaries) != 1 || entry.Binaries[0] != description.Executable || description.Executable != (registryBinary{Path: binary, Frontend: kind}) {
					t.Fatalf("executable %+v, registry binaries %+v", description.Executable, entry.Binaries)
				}
				var fields map[string]json.RawMessage
				if err := json.Unmarshal(broken, &fields); err != nil {
					t.Fatal(err)
				}
				if _, ok := fields["binaries"]; ok || len(fields) != 8 {
					t.Fatalf("unexpected fields: %s", broken)
				}
			})
		}
	}
}

func TestPathsRequiresJSON(t *testing.T) {
	registryEnv(t)
	for _, args := range [][]string{{"paths"}, {"paths", "--json", "extra"}} {
		if err := Run(context.Background(), args, registrySpec(t, "", io.Discard), Frontend{Kind: "lean"}); err == nil {
			t.Fatalf("%v succeeded", args)
		}
	}
}
