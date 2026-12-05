package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kybernata/ky/internal/harness"
)

func TestSkillInstructionsAssetsAndReopen(t *testing.T) {
	for _, mode := range []string{"explicit", "tool"} {
		t.Run(mode, func(t *testing.T) {
			spec := applicationSpec(t)
			workspace := t.TempDir() // Different from the invocation's process cwd.
			root := filepath.Join(workspace, "pack", "inspecting")
			skillPath := filepath.Join(root, "SKILL.md")
			body := "Read references/value.txt, then run scripts/check.sh with bash. Report a missing optional CLI without installing it. BODY_LOADED_ON_DEMAND\n"
			skillText := "---\nname: inspecting\ndescription: Inspects a CLI fixture when asked.\ncompatibility: Optional absent CLI may be unavailable.\nmetadata: {author: external-pack}\n---\n" + body
			writeFile(t, skillPath, skillText)
			writeFile(t, filepath.Join(root, "references/value.txt"), "asset-value-37\n")
			writeFile(t, filepath.Join(root, "scripts/check.sh"), "printf 'cli-proof-83\\n'\n")
			fragment := filepath.Join(spec.Assets.ConfigHome, "xy", "config.d", "skills.yaml")
			writeFile(t, fragment, "skills:\n  sources:\n    external pack: {path: pack}\n")
			spec.Extend = func(Services) (Extensions, error) {
				return Extensions{Tools: []Tool{{Name: "private_tool", Description: "Private test tool", Parameters: json.RawMessage(`{"type":"object"}`), Run: func(context.Context, Call) (string, error) { return "private", nil }}}}, nil
			}
			store := filepath.Join(t.TempDir(), "history")
			s, err := harness.OpenStore(store, false)
			if err != nil {
				t.Fatal(err)
			}
			session, err := s.Create(workspace, "file-model")
			if err != nil {
				t.Fatal(err)
			}
			_ = s.Close()
			original := "/skill:inspecting\ninspect the fixture"
			if mode == "tool" {
				original = "Use the inspecting skill to inspect the fixture"
			}
			var requests atomic.Int32
			var reopened atomic.Bool
			client := &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
				var request struct {
					Messages []harness.Message `json:"messages"`
					Tools    []json.RawMessage `json:"tools"`
				}
				if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
					return nil, err
				}
				n := requests.Add(1)
				last := request.Messages[len(request.Messages)-1]
				wire, _ := json.Marshal(request.Messages)
				if !strings.Contains(string(wire), workspace) || !strings.Contains(string(wire), "Inspects a CLI fixture") {
					t.Error("saved workspace or discovery metadata missing")
				}
				definitions := string(mustMarshal(t, request.Tools))
				if !strings.Contains(definitions, "private_tool") || !strings.Contains(definitions, "load_skill") {
					t.Error("skills replaced private tools or load tool unavailable")
				}
				answer := harness.Message{Role: "assistant", Content: "asset-value-37; cli-proof-83; optional CLI unavailable, no installation"}
				if reopened.Load() {
					if !strings.Contains(string(wire), "BODY_LOADED_ON_DEMAND") || strings.Contains(string(wire), "REPLACEMENT_BODY") || last.Content != "continue from retained evidence" {
						t.Error("reopen lost captured instructions or reread the changed skill")
					}
				} else {
					step := n
					if mode == "tool" {
						if n == 1 {
							if strings.Contains(string(wire), "BODY_LOADED_ON_DEMAND") {
								t.Error("discovery eagerly included the body")
							}
							answer.Content, answer.ToolCalls = "", []harness.ToolCall{skillCall("load_skill", `{"name":"inspecting","source":"external pack"}`)}
						}
						step--
					}
					switch step {
					case 1:
						if !strings.Contains(last.Content, "BODY_LOADED_ON_DEMAND") || !strings.Contains(last.Content, root) {
							t.Error("instructions or skill asset base missing at activation")
						}
						answer.Content, answer.ToolCalls = "", []harness.ToolCall{skillCall("read", string(mustMarshal(t, map[string]string{"path": filepath.Join(root, "references/value.txt")})))}
					case 2:
						if last.Role != "tool" || last.Content != "asset-value-37\n" {
							t.Errorf("skill-relative reference read failed: %+v", last)
						}
						answer.Content, answer.ToolCalls = "", []harness.ToolCall{skillCall("bash", string(mustMarshal(t, map[string]string{"command": "bash scripts/check.sh", "cwd": root})))}
					case 3:
						if !strings.Contains(last.Content, "cli-proof-83") {
							t.Errorf("skill CLI failed: %+v", last)
						}
						answer.Content, answer.ToolCalls = "", []harness.ToolCall{skillCall("bash", `{"command":"command -v ky_bds282_absent_cli || printf 'optional CLI unavailable\\n'"}`)}
					case 4:
						if !strings.Contains(last.Content, "optional CLI unavailable") {
							t.Errorf("missing CLI not visible: %+v", last)
						}
					}
				}
				calls := []map[string]any{}
				for i, call := range answer.ToolCalls {
					calls = append(calls, map[string]any{"index": i, "id": call.ID, "type": "function", "function": call.Function})
				}
				delta := map[string]any{"content": answer.Content, "tool_calls": calls}
				reason := "stop"
				if len(calls) > 0 {
					reason = "tool_calls"
				}
				payload := mustMarshal(t, map[string]any{"choices": []any{map[string]any{"delta": delta, "finish_reason": reason}}})
				return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(fmt.Sprintf("data: %s\n\ndata: [DONE]\n\n", payload)))}, nil
			})}
			submit := func(text string) {
				t.Helper()
				if err := run(context.Background(), []string{"--store", store, "--resume", session.ID}, spec, func(_ context.Context, e *harness.Engine, _ string) error {
					_, err := e.Execute(harness.Command{Caller: "test", ID: harness.ID(), Target: e.Target, Kind: "message", Text: text})
					if err != nil {
						return err
					}
					deadline := time.Now().Add(10 * time.Second)
					for e.State().Active && time.Now().Before(deadline) {
						time.Sleep(time.Millisecond)
					}
					if state := e.State(); state.Active || state.LastError != "" {
						return fmt.Errorf("work did not settle successfully: %+v", state)
					}
					return nil
				}, client); err != nil {
					t.Fatal(err)
				}
			}
			submit(original)
			want := int32(4)
			if mode == "tool" {
				want++
			}
			if requests.Load() != want {
				t.Fatalf("unexpected provider calls: got %d want %d", requests.Load(), want)
			}
			writeFile(t, skillPath, strings.Replace(skillText, body, "REPLACEMENT_BODY\n", 1))
			reopened.Store(true)
			submit("continue from retained evidence")
			s, err = harness.OpenStore(store, false)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = s.Close() }()
			records, err := s.History(session.ID)
			if err != nil {
				t.Fatal(err)
			}
			hash := sha256.Sum256([]byte(skillText))
			captured, originalSaved := false, false
			for _, record := range records {
				text := string(record.Data)
				if (record.Kind == "skill_expansion" || record.Kind == "message") && strings.Contains(text, hex.EncodeToString(hash[:])) && strings.Contains(text, fragment) && strings.Contains(text, "BODY_LOADED_ON_DEMAND") {
					captured = true
				}
				if record.Kind == "incoming_message" {
					var command harness.Command
					_ = json.Unmarshal(record.Data, &command)
					originalSaved = originalSaved || command.Text == original
				}
			}
			if !captured || !originalSaved {
				t.Fatalf("source/instruction capture or original lost: captured=%v original=%v", captured, originalSaved)
			}
		})
	}
}

func skillCall(name, args string) harness.ToolCall {
	c := harness.ToolCall{ID: harness.ID(), Type: "function"}
	c.Function.Name, c.Function.Arguments = name, args
	return c
}

func mustMarshal(t *testing.T, value any) []byte {
	t.Helper()
	b, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return b
}
