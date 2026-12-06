package assembly

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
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

func TestMCPOperationsPrecedeRuntime(t *testing.T) {
	root := t.TempDir()
	t.Setenv("XDG_DATA_HOME", filepath.Join(root, "credentials"))
	t.Setenv("XDG_STATE_HOME", filepath.Join(root, "history"))
	configHome := filepath.Join(root, "config")
	if err := os.MkdirAll(filepath.Join(configHome, "branded"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(configHome, "branded", "config.yaml"), []byte(`model: no-inference-route
mcp:
  servers:
    remote:
      connection:
        transport: streamable_http
        url: https://resource.invalid/mcp
        auth:
          type: oauth
          registration: {type: dynamic, redirect_uri: 'http://127.0.0.1:49151/oauth/callback'}
    files:
      connection: {transport: stdio, command: must-not-run}
extensions:
  observe:
    connection: {transport: stdio, command: must-not-run}
    hooks: {subscriptions: [execution.state]}
`), 0o600); err != nil {
		t.Fatal(err)
	}
	var out, diagnostics bytes.Buffer
	spec := application.Spec{
		Assets: asset.Options{Name: "branded", ConfigHome: configHome}, Stdout: &out, Stderr: &diagnostics,
		Extend: func(application.Services) (application.Extensions, error) {
			t.Fatal("MCP operator command invoked extensions")
			return application.Extensions{}, nil
		},
	}
	frontend := Frontend{Run: func(context.Context, *harness.Engine, string) error {
		t.Fatal("operator command entered frontend")
		return nil
	}}
	for _, args := range [][]string{{"mcp", "status"}, {"mcp", "--help"}} {
		if err := Run(t.Context(), args, spec, frontend); err != nil {
			t.Fatal(err)
		}
	}
	if !strings.Contains(out.String(), `"credential_state":"auth_required"`) || !strings.Contains(out.String(), `"offline":true`) || strings.Contains(out.String(), "resource.invalid") {
		t.Fatal("offline MCP status missing or leaked endpoint")
	}
	for _, path := range []string{filepath.Join(root, "history"), filepath.Join(root, "credentials")} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("offline command created runtime state at %s", path)
		}
	}
}

// Set KY_TEST_MCP_FILESYSTEM to an installed, unmodified
// @modelcontextprotocol/server-filesystem/dist/index.js to run the same end to
// end contract against that non-Ky server as well as the normal process fixture.
// KY_TEST_MCP_LEARN=1 adds one public documentation search (no live model).
func TestMCPToolsContinueProviderAndRetainHistory(t *testing.T) {
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	type testCase struct {
		name, command string
		args          []string
		env           map[string]any
	}
	cases := []testCase{
		{"fixture", executable, []string{"-test.run=^TestMCPReadFileProcess$"}, map[string]any{"KY_MCP_READ_FIXTURE": map[string]any{"value": "1"}}},
		{name: "http-fixture"},
		{name: "http-lost-result"},
	}
	if os.Getenv("KY_TEST_MCP_LEARN") == "1" {
		cases = append(cases, testCase{name: "microsoft-learn"})
	}
	if script := os.Getenv("KY_TEST_MCP_FILESYSTEM"); script != "" {
		node, err := exec.LookPath("node")
		if err != nil {
			t.Fatal(err)
		}
		cases = append(cases, testCase{"published-filesystem", node, []string{script}, nil})
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("XDG_RUNTIME_DIR", t.TempDir())
			configHome, directory, store := t.TempDir(), t.TempDir(), t.TempDir()
			path := filepath.Join(directory, "sample.txt")
			content := "BDS-281 asymmetric file evidence: 37 pears, 19 apples"
			toolSuffix, prompt := "_read_file_", "Read the fixture file"
			arguments, _ := json.Marshal(map[string]string{"path": path})
			connection := map[string]any{"transport": "stdio", "command": tc.command, "args": tc.args, "env": tc.env}
			var wireMu sync.Mutex
			var wire []map[string]string
			toolPosts := 0
			if strings.HasPrefix(tc.name, "http-") || tc.name == "microsoft-learn" {
				endpoint := "https://fixture.invalid/mcp"
				base := http.DefaultTransport
				if strings.HasPrefix(tc.name, "http-") {
					server := protocol.NewServer(&protocol.Implementation{Name: "http-read-fixture", Version: "1"}, nil)
					protocol.AddTool(server, &protocol.Tool{Name: "read_file"}, func(_ context.Context, _ *protocol.CallToolRequest, input struct {
						Path string `json:"path"`
					},
					) (*protocol.CallToolResult, any, error) {
						data, err := os.ReadFile(input.Path)
						return &protocol.CallToolResult{Content: []protocol.Content{&protocol.TextContent{Text: string(data)}}}, nil, err
					})
					handler := protocol.NewStreamableHTTPHandler(func(*http.Request) *protocol.Server { return server }, &protocol.StreamableHTTPOptions{Stateless: true})
					base = herdrProvider(func(r *http.Request) (*http.Response, error) {
						out := httptest.NewRecorder()
						handler.ServeHTTP(out, r)
						return out.Result(), nil
					})
				} else {
					endpoint = "https://learn.microsoft.com/api/mcp"
					content, toolSuffix, prompt = "https://learn.microsoft.com/", "_microsoft_docs_searc", "What is Azure Blob Storage?"
					arguments, _ = json.Marshal(map[string]string{"query": prompt})
				}
				connection = map[string]any{"transport": "streamable_http", "url": endpoint, "auth": map[string]string{"type": "none"}}
				previous := http.DefaultTransport
				http.DefaultTransport = herdrProvider(func(r *http.Request) (*http.Response, error) {
					method := ""
					if r.GetBody != nil {
						body, _ := r.GetBody()
						var frame struct {
							Method string `json:"method"`
						}
						_ = json.NewDecoder(body).Decode(&frame)
						_ = body.Close()
						method = frame.Method
					}
					wireMu.Lock()
					wire = append(wire, map[string]string{"http_method": r.Method, "rpc_method": method, "protocol": r.Header.Get("Mcp-Protocol-Version")})
					if method == "tools/call" {
						toolPosts++
					}
					wireMu.Unlock()
					response, err := base.RoundTrip(r)
					if tc.name == "http-lost-result" && method == "tools/call" && err == nil {
						_ = response.Body.Close()
						response.Header.Set("Content-Type", "application/json")
						response.Body = io.NopCloser(strings.NewReader(`{"jsonrpc":"2.0","result":`))
					}
					return response, err
				})
				t.Cleanup(func() { http.DefaultTransport = previous })
			}
			if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
			if tc.name == "http-lost-result" {
				content = "outcome may be unknown, not retried"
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
			if connection["transport"] == "stdio" {
				connection["args"] = args
			}
			observer, observerCapture, _ := observerConfig(t, "capture")
			transformer, transformCapture := transformConfig(t, "first", 0)
			configuration, err := yaml.Marshal(map[string]any{
				"mcp":        map[string]any{"servers": map[string]any{"files": map[string]any{"connection": connection}}},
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
						if strings.Contains(tool.Function.Name, toolSuffix) {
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
				if _, err := e.Execute(harness.Command{Caller: "test", ID: "mcp", Target: e.Target, Kind: "message", Text: prompt}); err != nil {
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
			if connection["transport"] == "streamable_http" {
				wireMu.Lock()
				defer wireMu.Unlock()
				if toolPosts != 1 {
					t.Fatalf("reopen replayed remote call: %d POSTs", toolPosts)
				}
				t.Logf("remote evidence: %v; provider requests=%d, tool POSTs=%d, retained/reopened records=%d/%d", wire, requests, toolPosts, len(saved.Records), len(reopened.Records))
				if directory := os.Getenv("KY_TEST_MCP_EVIDENCE"); directory != "" && tc.name == "microsoft-learn" {
					report, _ := json.MarshalIndent(map[string]any{"wire": wire, "provider_requests": requests, "tool_posts": toolPosts, "saved": saved, "reopened": reopened}, "", "  ")
					if err := os.WriteFile(filepath.Join(directory, "microsoft-learn.json"), report, 0o600); err != nil {
						t.Fatal(err)
					}
				}
			}
		})
	}
}
