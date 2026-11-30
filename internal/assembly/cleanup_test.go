package assembly

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/kybernata/ky/application"
	"github.com/kybernata/ky/internal/harness"
)

func TestCleanupRuntimeIsOfflineAndExplicit(t *testing.T) {
	state := filepath.Join(t.TempDir(), "must-not-be-created")
	t.Setenv("XDG_STATE_HOME", state)
	dir := t.TempDir()
	id := "000000000000000000000123"
	descriptor := filepath.Join(dir, id+".json")
	raw, _ := json.Marshal(map[string]string{"socket": filepath.Join(dir, id+".sock")})
	if err := os.WriteFile(descriptor, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	var out, diagnostics bytes.Buffer
	spec := application.Spec{Stdout: &out, Stderr: &diagnostics, Extend: func(application.Services) (application.Extensions, error) {
		t.Fatal("maintenance initialized application extensions")
		return application.Extensions{}, nil
	}}
	frontend := Frontend{Run: func(context.Context, *harness.Engine, string) error {
		t.Fatal("maintenance started a native owner")
		return nil
	}}
	if err := Run(context.Background(), []string{"cleanup-runtime", "--directory", dir}, spec, frontend); err != nil {
		t.Fatal(err)
	}
	var result harness.CleanupResult
	if err := json.Unmarshal(out.Bytes(), &result); err != nil || result.Protocol != "ky-cleanup-v1" || result.Removed != 1 {
		t.Fatalf("maintenance result %s: %v", out.Bytes(), err)
	}
	if _, err := os.Stat(descriptor); !os.IsNotExist(err) {
		t.Fatalf("dead descriptor survived: %v", err)
	}
	if _, err := os.Stat(state); !os.IsNotExist(err) {
		t.Fatalf("maintenance created history state: %v", err)
	}
	for _, args := range [][]string{{"cleanup-runtime"}, {"cleanup-runtime", "--directory", "relative"}} {
		if err := Run(context.Background(), args, spec, frontend); err == nil {
			t.Fatalf("accepted unspecified/relative directory: %v", args)
		}
	}
	missing := filepath.Join(dir, "absent")
	if err := Run(context.Background(), []string{"cleanup-runtime", "--directory", missing}, spec, frontend); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(missing); !os.IsNotExist(err) {
		t.Fatalf("maintenance created missing directory: %v", err)
	}
	linked := filepath.Join(dir, "linked")
	if err := os.Symlink(dir, linked); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(descriptor, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, suffix := range []string{"", "/", "/."} {
		out.Reset()
		if err := Run(context.Background(), []string{"cleanup-runtime", "--directory", linked + suffix}, spec, frontend); err == nil {
			t.Fatalf("maintenance accepted symlink root %q", linked+suffix)
		}
		if err := json.Unmarshal(out.Bytes(), &result); err != nil || result.Removed != 0 || result.ReadBytes != 0 {
			t.Fatalf("symlink root performed cleanup: %s, %v", out.Bytes(), err)
		}
		if current, err := os.ReadFile(descriptor); err != nil || !bytes.Equal(current, raw) {
			t.Fatalf("symlink root changed target descriptor: %q, %v", current, err)
		}
	}
	// Ordinary directories with trailing separators remain valid cleanup roots.
	for _, suffix := range []string{"/", "/."} {
		if err := os.WriteFile(descriptor, raw, 0o600); err != nil {
			t.Fatal(err)
		}
		out.Reset()
		if err := Run(context.Background(), []string{"cleanup-runtime", "--directory", dir + suffix}, spec, frontend); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(out.Bytes(), &result); err != nil || result.Removed != 1 {
			t.Fatalf("directory alias did not clean dead descriptor: %s, %v", out.Bytes(), err)
		}
		if _, err := os.Stat(descriptor); !os.IsNotExist(err) {
			t.Fatalf("directory alias retained dead descriptor: %v", err)
		}
	}
}
