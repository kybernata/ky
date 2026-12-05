package skills_test

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kybernata/ky/config"
	"github.com/kybernata/ky/internal/skills"
)

func writeSkill(t *testing.T, root, name, text string) string {
	t.Helper()
	path := filepath.Join(root, name, "SKILL.md")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestSourcesSelectionAndProgressiveCapture(t *testing.T) {
	workspace, home := t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	text := "---\nname: inspecting\ndescription: Inspects a fixture when asked.\nlicense: MIT\ncompatibility: Requires a test CLI.\nmetadata: {author: test}\nallowed-tools: Bash Read\nforeign-field: ignored\n---\nBODY_NOT_DISCOVERY\n"
	path := writeSkill(t, filepath.Join(workspace, "pack"), "inspecting", text)
	writeSkill(t, filepath.Join(home, "pack"), "inspecting", strings.Replace(text, "BODY_NOT_DISCOVERY", "OTHER_SOURCE", 1))
	writeSkill(t, filepath.Join(workspace, "pack"), "broken", "---\nname: mismatched\ndescription: Invalid directory name.\n---\n")
	writeSkill(t, filepath.Join(workspace, "pack"), "disabled", "---\nname: disabled\ndescription: Disabled skill.\n---\n")
	settings := config.SkillsConfig{Enabled: true, Disabled: []string{"disabled"}, Sources: map[string]config.SkillSourceConfig{
		"workspace": {Enabled: true, Path: "pack"},
		"home":      {Enabled: true, Path: "~/pack"},
		"off":       {Path: "/missing/disabled/source"},
		"missing":   {Enabled: true, Path: "missing"},
	}}
	origins := map[string][]config.Origin{"workspace": {{Source: "user", Path: "config.d/pack.yaml"}}}
	catalog := skills.Discover(settings, workspace, origins)
	metadata, _ := json.Marshal(catalog)
	if len(catalog.Entries) != 2 || len(catalog.Diagnostics) != 4 || strings.Contains(string(metadata), "BODY_NOT_DISCOVERY") || strings.Contains(string(metadata), "/missing/disabled") {
		t.Fatalf("unexpected catalog: %s", metadata)
	}
	if _, err := catalog.Load("inspecting", ""); err == nil {
		t.Fatal("duplicate skill silently selected a source")
	}
	if _, err := catalog.Load("disabled", "workspace"); err == nil {
		t.Fatal("disabled skill loaded")
	}
	// Instructions are read at invocation, not cached during metadata discovery.
	text = strings.Replace(text, "BODY_NOT_DISCOVERY", "CURRENT_BODY", 1)
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	capture, err := catalog.Load("inspecting", "workspace")
	if err != nil {
		t.Fatal(err)
	}
	hash := sha256.Sum256([]byte(text))
	if capture.Text != "CURRENT_BODY\n" || capture.SHA256 != hex.EncodeToString(hash[:]) || capture.Directory != filepath.Dir(path) || capture.Path != path || len(capture.Origins) != 1 || capture.Origins[0].Path != "config.d/pack.yaml" {
		t.Fatalf("incorrect source capture: %+v", capture)
	}
	settings.Enabled = false
	if disabled := skills.Discover(settings, workspace, nil); len(disabled.Entries)+len(disabled.Diagnostics) != 0 {
		t.Fatalf("globally disabled discovery: %+v", disabled)
	}
	if empty := skills.Discover(config.SkillsConfig{Enabled: true}, workspace, nil); len(empty.Entries)+len(empty.Diagnostics) != 0 {
		t.Fatal("implicit source discovered")
	}
	settings.Enabled, settings.Disabled = true, nil
	settings.Sources = map[string]config.SkillSourceConfig{"direct": {Enabled: true, Path: filepath.Dir(path)}}
	if direct := skills.Discover(settings, workspace, nil); len(direct.Entries) != 1 || direct.Entries[0].Path != path {
		t.Fatalf("direct source not discovered: %+v", direct)
	}
}

func TestMalformedSkillsDoNotHideValidSiblings(t *testing.T) {
	for _, malformed := range []string{
		"name: inspecting\ndescription: no frontmatter",
		"---\nname: inspecting\ndescription: missing delimiter\n",
		"---\nname: inspecting\nname: inspecting\ndescription: duplicate\n---\n",
		"---\nname: inspecting\ndescription: 42\n---\n",
		"---\nname: inspecting\ndescription: ''\n---\n",
		"---\nname: inspecting\ndescription: good\nmetadata: {version: 3}\n---\n",
		"---\nname: inspecting\ndescription: good\ncompatibility: ''\n---\n",
		"---\nname: inspecting\ndescription: good\nallowed-tools: [read]\n---\n",
		"---\nname: inspecting\ndescription: " + strings.Repeat("x", 1025) + "\n---\n",
	} {
		t.Run(malformed, func(t *testing.T) {
			root := t.TempDir()
			writeSkill(t, root, "inspecting", malformed)
			writeSkill(t, root, "working", "---\nname: working\ndescription: Valid sibling.\n---\nWorks.\n")
			catalog := skills.Discover(config.SkillsConfig{Enabled: true, Sources: map[string]config.SkillSourceConfig{"pack": {Enabled: true, Path: root}}}, root, nil)
			if len(catalog.Entries) != 1 || catalog.Entries[0].Name != "working" || len(catalog.Diagnostics) != 1 {
				t.Fatalf("malformed skill affected sibling: %+v", catalog)
			}
		})
	}
}
