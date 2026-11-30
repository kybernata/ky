package harness

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// This file is in-package because the anchor mark is asserted on the text
// capturePrompt records, which has no exported entry point short of a full
// provider round trip.

func TestAnchorIdentityStates(t *testing.T) {
	for _, tc := range []struct {
		name string
		// setup returns the directory to create the session in, and a mutation
		// applied after creation.
		setup func(t *testing.T, root string) (string, func())
		want  string
	}{
		{"identical", func(t *testing.T, root string) (string, func()) {
			return mkdir(t, root, "work"), func() {}
		}, "same"},
		{"recreated at the same path", func(t *testing.T, root string) (string, func()) {
			dir := mkdir(t, root, "work")
			return dir, func() {
				if err := os.Rename(dir, filepath.Join(root, "aside")); err != nil {
					t.Fatal(err)
				}
				mkdir(t, root, "work")
			}
		}, "changed"},
		{"symlink retargeted elsewhere", func(t *testing.T, root string) (string, func()) {
			link := filepath.Join(root, "link")
			symlink(t, mkdir(t, root, "first"), link)
			return link, func() {
				if err := os.Remove(link); err != nil {
					t.Fatal(err)
				}
				symlink(t, mkdir(t, root, "second"), link)
			}
		}, "changed"},
		{"launched through an unchanged symlink", func(t *testing.T, root string) (string, func()) {
			link := filepath.Join(root, "link")
			symlink(t, mkdir(t, root, "target"), link)
			return link, func() {}
		}, "same"},
		{"deleted", func(t *testing.T, root string) (string, func()) {
			dir := mkdir(t, root, "work")
			return dir, func() {
				if err := os.Remove(dir); err != nil {
					t.Fatal(err)
				}
			}
		}, "missing"},
		{"unreadable at creation", func(t *testing.T, root string) (string, func()) {
			dir := filepath.Join(root, "later")
			return dir, func() { mkdir(t, root, "later") }
		}, "unknown"},
		{"relative stored value", func(*testing.T, string) (string, func()) {
			return "relative/work", func() {}
		}, "relative"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			storeDir := t.TempDir()
			directory, mutate := tc.setup(t, root)
			store, err := OpenStore(storeDir, false)
			if err != nil {
				t.Fatal(err)
			}
			session, err := store.Create(directory, "model")
			if err != nil {
				t.Fatal(err)
			}
			if err := store.Close(); err != nil {
				t.Fatal(err)
			}
			mutate()
			// Reopen so the identity is read back from storage, as resume does.
			store, err = OpenStore(storeDir, false)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = store.Close() }()
			saved, err := store.Session(session.ID)
			if err != nil {
				t.Fatal(err)
			}
			got := CheckAnchor(saved)
			if got.State != tc.want {
				t.Fatalf("state = %q (%s); want %q", got.State, got.Detail, tc.want)
			}
			if (got.Notice() == "") != (tc.want == "same" || tc.want == "unknown") {
				t.Fatalf("notice %q does not match state %q", got.Notice(), got.State)
			}
		})
	}
}

// TestAnchorPreMigrationRowIsUnknown pins that a conversation with no anchor
// row makes no claim, rather than reading zero values as an identity.
func TestAnchorPreMigrationRowIsUnknown(t *testing.T) {
	store, err := OpenStore(t.TempDir(), false)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	session, err := store.Create(t.TempDir(), "model")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.Exec("DELETE FROM session_anchors WHERE session=?", session.ID); err != nil {
		t.Fatal(err)
	}
	saved, err := store.Session(session.ID)
	if err != nil {
		t.Fatal(err)
	}
	if saved.Anchor.Known || CheckAnchor(saved).State != "unknown" {
		t.Fatalf("pre-migration session read as %+v / %+v", saved.Anchor, CheckAnchor(saved))
	}
	listed, err := store.Sessions()
	if err != nil || len(listed) != 1 || listed[0].Anchor.Known {
		t.Fatalf("listing = %+v, %v", listed, err)
	}
}

// TestAnchorMarkReachesEveryPromptSource pins that a changed anchor is stated
// in the captured instructions whichever source produced them.
func TestAnchorMarkReachesEveryPromptSource(t *testing.T) {
	for _, source := range []string{"builtin", "application", "composed"} {
		t.Run(source, func(t *testing.T) {
			root := t.TempDir()
			dir := mkdir(t, root, "work")
			store, err := OpenStore(t.TempDir(), false)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = store.Close() }()
			session, err := store.Create(dir, "model")
			if err != nil {
				t.Fatal(err)
			}
			engine, err := NewEngine(store, Provider{BaseURL: "https://provider.invalid", Model: "model"}, session)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = engine.Close() }()
			switch source {
			case "application":
				engine.Prompt = func(context.Context, string) (string, error) { return "custom prompt", nil }
			case "composed":
				engine.Compose = func(context.Context, string) (Composition, error) {
					return Composition{Instructions: Document{Text: "composed prompt", Source: "test"}}, nil
				}
			}
			before, err := engine.capturePrompt(context.Background(), "run-1")
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(before, "Working directory notice") {
				t.Fatalf("unchanged anchor marked: %q", before)
			}
			if err := os.Rename(dir, filepath.Join(root, "aside")); err != nil {
				t.Fatal(err)
			}
			mkdir(t, root, "work")
			after, err := engine.capturePrompt(context.Background(), "run-2")
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(after, "Working directory notice: the path "+dir+" now denotes a different directory") {
				t.Fatalf("changed anchor not marked: %q", after)
			}
			if engine.AnchorNotice() == "" {
				t.Fatal("startup notice empty for a changed anchor")
			}
		})
	}
}

func mkdir(t *testing.T, parent, name string) string {
	t.Helper()
	dir := filepath.Join(parent, name)
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	return dir
}

func symlink(t *testing.T, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
}
