package asset_test

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/kybernata/ky/asset"
)

func put(t *testing.T, root, name, text string) {
	t.Helper()
	path := filepath.Join(root, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestLayeredReadsAndNamespaces(t *testing.T) {
	home, share := t.TempDir(), t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", home)
	put(t, home, "ky/prompts/system.md", "not xy")
	put(t, home, "xy/prompts/system.md", "user")
	put(t, share, "prompts/system.md", "share")
	private := fstest.MapFS{"prompts/system.md": {Data: []byte("private")}, "company/policy.md": {Data: []byte("policy")}}
	base := fstest.MapFS{"prompts/system.md": {Data: []byte("base")}, "inherited.md": {Data: []byte("inherited")}}
	r, err := asset.New(asset.Options{Name: "xy", ShareDir: share, Embedded: []asset.Layer{{Name: "xy", FS: private}, {Name: "ky", FS: base}}})
	if err != nil {
		t.Fatal(err)
	}
	check := func(name, text, source string) {
		t.Helper()
		a, err := r.Read(name)
		if err != nil || string(a.Bytes) != text || a.Source != source {
			t.Fatalf("Read(%q) = %+v, %v; want %q from %s", name, a, err, text, source)
		}
	}
	check("prompts/system.md", "user", "user")
	check("company/policy.md", "policy", "embedded:xy")
	check("inherited.md", "inherited", "embedded:ky")
	a, err := r.ReadDefault("prompts/system.md")
	if err != nil || string(a.Bytes) != "share" || a.Path != filepath.Join(share, "prompts/system.md") {
		t.Fatalf("default read = %+v, %v", a, err)
	}
	if err := os.Remove(filepath.Join(home, "xy/prompts/system.md")); err != nil {
		t.Fatal(err)
	}
	check("prompts/system.md", "share", "share")
	if err := os.Remove(filepath.Join(share, "prompts/system.md")); err != nil {
		t.Fatal(err)
	}
	check("prompts/system.md", "private", "embedded:xy")
	delete(private, "prompts/system.md")
	check("prompts/system.md", "base", "embedded:ky")
	if _, found, err := r.ReadOverride("inherited.md"); found || err != nil {
		t.Fatalf("missing override = %v, %v", found, err)
	}
	if _, err := r.Read("missing.md"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("missing read = %v", err)
	}
}

func TestBrokenSelectionDoesNotFallThrough(t *testing.T) {
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, "xy/prompt.md"), 0o700); err != nil {
		t.Fatal(err)
	}
	r, err := asset.New(asset.Options{Name: "xy", ConfigHome: home, Embedded: []asset.Layer{{Name: "base", FS: fstest.MapFS{"prompt.md": {Data: []byte("fallback")}}}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.Read("prompt.md"); err == nil || !strings.Contains(err.Error(), "user") {
		t.Fatalf("directory override did not report its origin: %v", err)
	}
	if err := os.Remove(filepath.Join(home, "xy/prompt.md")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("missing-target", filepath.Join(home, "xy/prompt.md")); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Read("prompt.md"); err == nil || !strings.Contains(err.Error(), "user") {
		t.Fatalf("dangling override silently fell through: %v", err)
	}
	r, err = asset.New(asset.Options{Name: "xy", ConfigHome: t.TempDir(), Embedded: []asset.Layer{{Name: "broken", FS: deniedFS{}}, {Name: "base", FS: fstest.MapFS{"prompt.md": {Data: []byte("fallback")}}}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.Read("prompt.md"); !errors.Is(err, fs.ErrPermission) || !strings.Contains(err.Error(), "embedded:broken") {
		t.Fatalf("unreadable layer silently fell through: %v", err)
	}
}

type deniedFS struct{}

func (deniedFS) Open(name string) (fs.File, error) {
	return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrPermission}
}

func TestInvalidNamesAndNoInstallation(t *testing.T) {
	home := t.TempDir()
	for _, name := range []string{"", ".", "../xy", "xy/nested", `/xy`, `xy\nested`} {
		if _, err := asset.New(asset.Options{Name: name, ConfigHome: home}); err == nil {
			t.Fatalf("accepted namespace %q", name)
		}
	}
	r, err := asset.New(asset.Options{Name: "xy", ConfigHome: home})
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"", ".", "../outside", "/absolute", `prompts\system.md`} {
		if _, err := r.Read(name); !errors.Is(err, fs.ErrInvalid) {
			t.Fatalf("Read(%q) = %v", name, err)
		}
	}
	if _, err := os.Stat(filepath.Join(home, "xy")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("resolver installed a user directory: %v", err)
	}
}

func TestUserFragmentSelection(t *testing.T) {
	home, share := t.TempDir(), t.TempDir()
	put(t, home, "ky/config.d/00-other.yaml", "not xy")
	put(t, share, "config.d/00-installed.yaml", "not user")
	r, err := asset.New(asset.Options{Name: "xy", ConfigHome: home, ShareDir: share})
	if err != nil {
		t.Fatal(err)
	}
	if fragments, err := r.ReadOverrides("config.d"); err != nil || len(fragments) != 0 {
		t.Fatalf("read another namespace/tier: %+v %v", fragments, err)
	}
	put(t, home, "xy/config.d/90-last.yaml", "last")
	put(t, home, "xy/config.d/10-first.yaml", "first")
	put(t, home, "xy/config.d/ignored.yml", "ignored")
	put(t, home, "xy/config.d/nested/ignored.yaml", "ignored")
	fragments, err := r.ReadOverrides("config.d")
	if err != nil || len(fragments) != 2 || string(fragments[0].Bytes) != "first" || string(fragments[1].Bytes) != "last" || fragments[0].Source != "user" {
		t.Fatalf("fragment selection/order = %+v %v", fragments, err)
	}
	if err := os.Symlink("missing", filepath.Join(home, "xy/config.d/20-broken.yaml")); err != nil {
		t.Fatal(err)
	}
	if _, err := r.ReadOverrides("config.d"); err == nil || !strings.Contains(err.Error(), "20-broken.yaml") {
		t.Fatalf("silently skipped selected broken file: %v", err)
	}
	if err := os.Symlink("missing", filepath.Join(home, "xy/broken.d")); err != nil {
		t.Fatal(err)
	}
	if _, err := r.ReadOverrides("broken.d"); err == nil || !strings.Contains(err.Error(), "broken.d") {
		t.Fatalf("silently skipped selected broken directory: %v", err)
	}
	if _, err := r.ReadOverrides("../ky/config.d"); !errors.Is(err, fs.ErrInvalid) {
		t.Fatalf("accepted traversal: %v", err)
	}
}
