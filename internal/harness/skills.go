package harness

import (
	"encoding/json"
	"strings"
	"unicode"

	"github.com/kybernata/ky/internal/skills"
)

// SkillExpansion binds derived model input to one immutable admitted message.
// Original user text and incoming command/receipt identity remain unchanged.
type SkillExpansion struct {
	Sequence int64           `json:"message_sequence"`
	Original string          `json:"original"`
	Input    string          `json:"input"`
	Capture  *skills.Capture `json:"capture,omitempty"`
	Error    string          `json:"error,omitempty"`
}

func skillExpansions(records []Record) (map[int64]SkillExpansion, error) {
	result := map[int64]SkillExpansion{}
	for _, r := range records {
		if r.Kind == "skill_expansion" {
			var expansion SkillExpansion
			if err := json.Unmarshal(r.Data, &expansion); err != nil {
				return nil, err
			}
			result[expansion.Sequence] = expansion
		}
	}
	return result, nil
}

func (s SkillExpansion) content(original string) string {
	// Preserve native peer and mid-run envelopes around the submitted suffix.
	return strings.TrimSuffix(original, s.Original) + s.Input
}

func (e *Engine) expandSkill(text string) *SkillExpansion {
	if e.Skills == nil || !strings.HasPrefix(text, "/skill:") {
		return nil
	}
	selector, arguments := strings.TrimPrefix(text, "/skill:"), ""
	if split := strings.IndexFunc(selector, unicode.IsSpace); split >= 0 {
		selector, arguments = selector[:split], strings.TrimSpace(selector[split:])
	}
	// The JSON selector form supports any configured source ID, including spaces
	// and colons, without narrowing BDS-279's accepted source names.
	name, source := selector, ""
	if strings.HasPrefix(selector, "{") {
		var selection struct {
			Name   string `json:"name"`
			Source string `json:"source"`
		}
		decoder := json.NewDecoder(strings.NewReader(strings.TrimPrefix(text, "/skill:")))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&selection); err != nil {
			return &SkillExpansion{Original: text, Error: "invalid /skill: JSON selector", Input: "Skill invocation failed: invalid /skill: JSON selector. No skill was loaded."}
		}
		name, source = selection.Name, selection.Source
		arguments = strings.TrimSpace(strings.TrimPrefix(text, "/skill:")[decoder.InputOffset():])
	}
	result := &SkillExpansion{Original: text}
	capture, err := e.Skills.Load(name, source)
	if err != nil {
		result.Error = err.Error()
		result.Input = "Skill invocation failed: " + err.Error() + ". No skill was loaded. Original submission: " + text
		return result
	}
	result.Capture = &capture
	result.Input = capture.Instructions() + "\n\nUser request:\n" + arguments
	return result
}
