package assembly

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kybernata/ky/application"
	"github.com/kybernata/ky/asset"
	"github.com/kybernata/ky/internal/harness"
	protocol "github.com/modelcontextprotocol/go-sdk/mcp"
	"gopkg.in/yaml.v3"
)

func TestMCPReadFileProcess(_ *testing.T) {
	if os.Getenv("KY_MCP_READ_FIXTURE") != "1" {
		return
	}
	server := protocol.NewServer(&protocol.Implementation{Name: "read-fixture", Version: "1"}, nil)
	protocol.AddTool(server, &protocol.Tool{Name: "read_file", Description: "Read one file"}, func(_ context.Context, _ *protocol.CallToolRequest, input struct {
		Path string `json:"path"`
	},
	) (*protocol.CallToolResult, any, error) {
		data, err := os.ReadFile(input.Path)
		return &protocol.CallToolResult{Content: []protocol.Content{&protocol.TextContent{Text: string(data)}}}, nil, err
	})
	if err := server.Run(context.Background(), &protocol.StdioTransport{}); err != nil {
		os.Exit(2)
	}
	os.Exit(0)
}

// Set KY_TEST_MCP_FILESYSTEM to an installed, unmodified
// @modelcontextprotocol/server-filesystem/dist/index.js to run the same end to
// end contract against that non-Ky server as well as the normal process fixture.
func TestMCPToolsContinueProviderAndRetainHistory(t *testing.T) {
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name, command string
		args          []string
		env           map[string]any
	}{{"fixture", executable, []string{"-test.run=^TestMCPReadFileProcess$"}, map[string]any{"KY_MCP_READ_FIXTURE": map[string]any{"value": "1"}}}}
	if script := os.Getenv("KY_TEST_MCP_FILESYSTEM"); script != "" {
		node, err := exec.LookPath("node")
		if err != nil {
			t.Fatal(err)
		}
		cases = append(cases, struct {
			name, command string
			args          []string
			env           map[string]any
		}{"published-filesystem", node, []string{script}, nil})
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("XDG_RUNTIME_DIR", t.TempDir())
			configHome, directory, store := t.TempDir(), t.TempDir(), t.TempDir()
			path := filepath.Join(directory, "sample.txt")
			const content = "BDS-281 asymmetric file evidence: 37 pears, 19 apples"
			if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
			skillRoot := filepath.Join(directory, "inspecting")
			if err := os.MkdirAll(skillRoot, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(skillRoot, "SKILL.md"), []byte("---\nname: inspecting\ndescription: MCP coexistence skill\n---\nBODY_ON_DEMAND\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			args := append([]string(nil), tc.args...)
			if tc.name == "published-filesystem" {
				args = append(args, directory)
			}
			observer, observerCapture, _ := observerConfig(t, "capture")
			transformer, transformCapture := transformConfig(t, "first", 0)
			configuration, err := yaml.Marshal(map[string]any{
				"mcp":        map[string]any{"servers": map[string]any{"files": map[string]any{"connection": map[string]any{"transport": "stdio", "command": tc.command, "args": args, "env": tc.env}}}},
				"skills":     map[string]any{"sources": map[string]any{"coexistence": map[string]any{"path": skillRoot}}},
				"extensions": map[string]any{"observer": observer, "transformer": transformer},
			})
			if err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(filepath.Join(configHome, "ky"), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(configHome, "ky", "config.yaml"), configuration, 0o600); err != nil {
				t.Fatal(err)
			}
			requests := 0
			client := &http.Client{Transport: herdrProvider(func(request *http.Request) (*http.Response, error) {
				requests++
				var input struct {
					Messages []harness.Message `json:"messages"`
					Tools    []struct {
						Function struct{ Name string } `json:"function"`
					} `json:"tools"`
				}
				if err := json.NewDecoder(request.Body).Decode(&input); err != nil {
					return nil, err
				}
				var delta any
				finish := "stop"
				if requests == 1 {
					name := ""
					hasSkillTool := false
					for _, tool := range input.Tools {
						if tool.Function.Name == "load_skill" {
							hasSkillTool = true
						}
						if strings.Contains(tool.Function.Name, "_read_file_") {
							name = tool.Function.Name
						}
					}
					if name == "" {
						return nil, fmt.Errorf("MCP read_file absent from provider tools: %s", configuration)
					}
					messages, _ := json.Marshal(input.Messages)
					if !hasSkillTool || !bytes.Contains(messages, []byte("MCP coexistence skill")) || bytes.Contains(messages, []byte("BODY_ON_DEMAND")) {
						return nil, fmt.Errorf("MCP startup lost Skills tool/catalog wiring or eagerly loaded its body")
					}
					arguments, _ := json.Marshal(map[string]string{"path": path})
					delta = map[string]any{"tool_calls": []any{map[string]any{"index": 0, "id": "mcp-call", "type": "function", "function": map[string]string{"name": name, "arguments": string(arguments)}}}}
					finish = "tool_calls"
				} else {
					last := input.Messages[len(input.Messages)-1]
					if requests != 2 || last.Role != "tool" || last.ToolCallID != "mcp-call" || !strings.Contains(last.Content, content) {
						return nil, fmt.Errorf("provider continuation lost correlated MCP result: %+v", last)
					}
					delta = map[string]string{"content": "MCP result received"}
				}
				event, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"delta": delta, "finish_reason": finish}}})
				return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader("data: " + string(event) + "\n\ndata: [DONE]\n\n"))}, nil
			})}
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			var diagnostics bytes.Buffer
			var conversation string
			spec := application.Spec{Assets: asset.Options{ConfigHome: configHome}, Stdout: io.Discard, Stderr: &diagnostics}
			err = Run(ctx, []string{"--store", store, "--base-url=https://fixture.invalid/v1", "--model=fixture", "--key-env="}, spec, Frontend{Client: client, Run: func(ctx context.Context, e *harness.Engine, _ string) error {
				conversation = e.Session.ID
				if err := awaitObserver(ctx, observerCapture, e.Target); err != nil {
					return fmt.Errorf("configured observer did not receive native target: %w", err)
				}
				if _, err := e.Execute(harness.Command{Caller: "test", ID: "mcp", Target: e.Target, Kind: "message", Text: "Read the fixture file"}); err != nil {
					return err
				}
				for e.State().Active {
					select {
					case <-ctx.Done():
						return ctx.Err()
					case <-time.After(time.Millisecond):
					}
				}
				if state := e.State(); state.LastError != "" {
					return fmt.Errorf("work failed: %s", state.LastError)
				}
				return nil
			}})
			if err != nil || requests != 2 {
				t.Fatalf("MCP end to end: %v, requests %d; %s", err, requests, &diagnostics)
			}
			saved, err := harness.ReadRetained(ctx, store, conversation)
			if err != nil {
				t.Fatal(err)
			}
			raw, _ := json.Marshal(saved)
			if !bytes.Contains(raw, []byte(content)) || !bytes.Contains(raw, []byte("mcp-call")) || !bytes.Contains(raw, []byte("MCP result received")) {
				t.Fatalf("offline retained history lost MCP evidence: %s", raw)
			}
			// Reopen starts a new connection, not another inference request or
			// a replay of the retained MCP tool call.
			if err := Run(ctx, []string{"--store", store, "--resume", conversation, "--base-url=https://fixture.invalid/v1", "--key-env="}, spec, Frontend{Client: client, Run: func(ctx context.Context, e *harness.Engine, _ string) error {
				if e.State().Active {
					return fmt.Errorf("reopen started work")
				}
				return awaitObserver(ctx, observerCapture, e.Target)
			}}); err != nil || requests != 2 {
				t.Fatalf("reopen inferred/replayed: %v, requests %d", err, requests)
			}
			reopened, err := harness.ReadRetained(ctx, store, conversation)
			if err != nil || len(reopened.Records) != len(saved.Records) {
				t.Fatalf("reopen changed history: %v, records %d -> %d", err, len(saved.Records), len(reopened.Records))
			}
			frames, err := os.ReadFile(transformCapture)
			if err != nil || bytes.Count(frames, []byte(`"type":"input.transform"`)) != 1 {
				t.Fatalf("MCP tool continuation/reopen transformed twice: %s, %v", frames, err)
			}
		})
	}
}
