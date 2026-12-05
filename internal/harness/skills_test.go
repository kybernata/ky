package harness_test

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/kybernata/ky/config"
	"github.com/kybernata/ky/internal/harness"
	"github.com/kybernata/ky/internal/skills"
)

func TestSkillSelectionFailuresRecoverAndCompactionUsesCapture(t *testing.T) {
	root := t.TempDir()
	for _, source := range []string{"first", "second"} {
		directory := filepath.Join(root, source, "inspecting")
		if err := os.MkdirAll(directory, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(directory, "SKILL.md"), []byte("---\nname: inspecting\ndescription: Inspect a fixture.\n---\nCAPTURE_"+source+strings.Repeat(" expanded instruction", 100)+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	var work, summaries atomic.Int32
	server := completionServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		input := decodeContext(t, r)
		last := input.Messages[len(input.Messages)-1].Content
		if len(input.Tools) == 0 {
			summaries.Add(1)
			if !strings.Contains(last, "CAPTURE_second") || strings.Contains(last, "CAPTURE_first") {
				t.Error("summary lost selected expanded instructions or selected wrong source")
			}
			stream(w, harness.Message{Role: "assistant", Content: "Preserve the selected second source and the operator's fixture task."})
			return
		}
		switch work.Add(1) {
		case 1:
			if !strings.Contains(last, "found 2 matches") || strings.Contains(last, "CAPTURE_") {
				t.Error("ambiguous invocation silently selected instructions")
			}
		case 2:
			if !strings.Contains(last, "invalid /skill: JSON selector") {
				t.Error("malformed selector not diagnosed")
			}
		case 3:
			if !strings.Contains(last, "CAPTURE_second") || !strings.HasSuffix(last, "User request:\nselected task") {
				t.Error("explicit source or newline arguments not expanded correctly")
			}
		case 4:
			if last != "//skill:inspecting literal" {
				t.Error("escaped invocation changed")
			}
		case 5:
			if !strings.Contains(last, "readable regular file") {
				t.Error("disappeared instructions not diagnosed")
			}
		}
		stream(w, harness.Message{Role: "assistant", Content: "Observed the request."})
	}))
	defer server.Close()
	s, e := open(t, root, harness.Provider{BaseURL: server.URL, Client: server.Client, Model: "fixture"})
	e.Skills = skills.Discover(config.SkillsConfig{Enabled: true, Sources: map[string]config.SkillSourceConfig{
		"first": {Enabled: true, Path: "first"}, "second pack": {Enabled: true, Path: "second"},
	}}, root, nil)
	if err := e.ConfigureCompaction(harness.CompactionOptions{KeepRecent: 100}); err != nil {
		t.Fatal(err)
	}
	sendContext(t, e, "/skill:inspecting ambiguous")
	sendContext(t, e, `/skill:{bad} invalid`)
	sendContext(t, e, "/skill:{\"name\":\"inspecting\",\"source\":\"second pack\"}\nselected task")
	sendContext(t, e, "//skill:inspecting literal")
	if err := os.Remove(filepath.Join(root, "second", "inspecting", "SKILL.md")); err != nil {
		t.Fatal(err)
	}
	sendContext(t, e, `/skill:{"name":"inspecting","source":"second pack"} missing`)
	compact(t, e)
	if summaries.Load() == 0 || work.Load() != 5 {
		t.Fatal("missing work or compaction evidence")
	}
	records, err := s.History(e.Session.ID)
	if err != nil {
		t.Fatal(err)
	}
	errors, captures := 0, 0
	for _, r := range records {
		if r.Kind != "skill_expansion" {
			continue
		}
		var expansion harness.SkillExpansion
		if err := json.Unmarshal(r.Data, &expansion); err != nil {
			t.Fatal(err)
		}
		if expansion.Error != "" {
			errors++
		} else if expansion.Capture != nil && expansion.Capture.Source == "second pack" {
			captures++
		}
	}
	if errors != 3 || captures != 1 {
		t.Fatalf("lost scoped failures or capture: errors=%d captures=%d", errors, captures)
	}
}
