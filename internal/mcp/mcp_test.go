package mcp_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/kybernata/ky/application"
	"github.com/kybernata/ky/config"
	"github.com/kybernata/ky/internal/mcp"
)

// This independent wire fixture implements ordinary legacy MCP, including a
// paginated tool list. It has no Ky handshake or observation interface.
func TestServerProcess(_ *testing.T) {
	if os.Getenv("KY_MCP_FIXTURE") != "1" {
		return
	}
	if os.Getenv("KY_MCP_LAUNCHER") == "1" {
		command := exec.Command(os.Args[0], os.Args[1:]...)
		command.Env = append(os.Environ(), "KY_MCP_LAUNCHER=0")
		command.Stdin, command.Stdout, command.Stderr = os.Stdin, os.Stdout, os.Stderr
		if command.Start() != nil {
			os.Exit(2)
		}
		_ = os.WriteFile(os.Getenv("KY_MCP_LOG")+".pid", []byte(strconv.Itoa(command.Process.Pid)), 0o600)
		_ = command.Wait()
		os.Exit(0)
	}
	log := func(s string) {
		f, err := os.OpenFile(os.Getenv("KY_MCP_LOG"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			os.Exit(2)
		}
		_, _ = fmt.Fprintln(f, s)
		_ = f.Close()
	}
	if os.Getenv("KY_MCP_MODE") == "blocked-input" {
		terminated := make(chan os.Signal, 1)
		signal.Notify(terminated, syscall.SIGTERM)
		go func() {
			<-terminated
			log("terminated")
			os.Exit(0)
		}()
	}
	_, _ = fmt.Fprintln(os.Stderr, "fixture-secret-must-not-leak")
	scanner := bufio.NewScanner(os.Stdin)
	for scanner.Scan() {
		if bytes.HasPrefix(bytes.TrimSpace(scanner.Bytes()), []byte("[")) {
			continue // Legacy batch responses to this fixture's server pings.
		}
		var request struct {
			ID     any            `json:"id"`
			Method string         `json:"method"`
			Params map[string]any `json:"params"`
		}
		decoder := json.NewDecoder(bytes.NewReader(scanner.Bytes()))
		decoder.UseNumber()
		if decoder.Decode(&request) != nil {
			os.Exit(2)
		}
		var result any
		switch request.Method {
		case "initialize":
			if os.Getenv("KY_MCP_MODE") == "startup-hang" {
				continue
			}
			version := "2025-06-18"
			if os.Getenv("KY_MCP_MODE") == "bad-version" {
				version = "unsupported-secret"
			}
			if strings.HasSuffix(os.Getenv("KY_MCP_MODE"), "id-ping") {
				version = "2025-03-26" // This negotiated version permits batches.
			}
			caps := map[string]any{"tools": map[string]any{}}
			if os.Getenv("KY_MCP_MODE") == "no-tools" {
				caps = map[string]any{}
			}
			result = map[string]any{"protocolVersion": version, "capabilities": caps, "serverInfo": map[string]any{"name": "wire-fixture", "version": "1"}}
		case "tools/list":
			if os.Getenv("KY_MCP_MODE") == "pagination-cycle" {
				result = map[string]any{"tools": []any{}, "nextCursor": "second"}
			} else if request.Params["cursor"] == nil {
				result = map[string]any{"tools": []any{map[string]any{"name": "echo", "description": "Echo arguments", "inputSchema": json.RawMessage(`{"type":"object","properties":{"number":{"type":"integer","enum":[9007199254740993],"minimum":9007199254740993,"maximum":9007199254740995}}}`)}}, "nextCursor": "second"}
			} else {
				var tools []any
				for _, name := range []string{"block", "crash", "error"} {
					tools = append(tools, map[string]any{"name": name, "inputSchema": map[string]any{"type": "object"}})
				}
				result = map[string]any{"tools": tools}
			}
		case "tools/call":
			name, _ := request.Params["name"].(string)
			log(name)
			switch name {
			case "crash":
				os.Exit(9)
			case "block":
				continue
			}
			cwd, _ := os.Getwd()
			result = map[string]any{
				"content":           []any{map[string]any{"type": "text", "text": "hello from standard MCP"}},
				"structuredContent": map[string]any{"arguments": request.Params["arguments"], "cwd": cwd, "env": os.Getenv("KY_MCP_VALUE"), "arg": os.Args[len(os.Args)-1]},
				"isError":           name == "error",
			}
		case "notifications/cancelled":
			log("canceled")
			continue
		case "": // Client responses to server-initiated requests.
			continue
		default:
			if request.ID == nil {
				continue
			}
			_ = json.NewEncoder(os.Stdout).Encode(map[string]any{"jsonrpc": "2.0", "id": request.ID, "error": map[string]any{"code": -32601, "message": "Method not found"}})
			continue
		}
		response := map[string]any{"jsonrpc": "2.0", "id": request.ID, "result": result}
		if request.Method == "tools/list" && strings.HasSuffix(os.Getenv("KY_MCP_MODE"), "id-ping") {
			pingID := request.ID
			if os.Getenv("KY_MCP_MODE") == "different-id-ping" {
				pingID = json.Number("999" + fmt.Sprint(request.ID))
			}
			_ = json.NewEncoder(os.Stdout).Encode([]any{response, map[string]any{"jsonrpc": "2.0", "id": pingID, "method": "ping"}})
		} else {
			_ = json.NewEncoder(os.Stdout).Encode(response)
		}
		if os.Getenv("KY_MCP_MODE") == "blocked-input" && request.Method == "tools/list" && request.Params["cursor"] != nil {
			// Observe the next request starting, then stop draining stdin before
			// its large frame fits. Tests cancel only after this evidence.
			if _, err := os.Stdin.Read(make([]byte, 1)); err != nil {
				os.Exit(2)
			}
			log("input-started")
			for {
				time.Sleep(time.Hour)
			}
		}
	}
	log("closed")
	os.Exit(0)
}

func fixture(t *testing.T) (config.ServerConfig, string) {
	t.Helper()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "calls")
	return config.ServerConfig{Enabled: true, Connection: &config.Connection{
		Transport: "stdio", Command: executable, Args: []string{"-test.run=^TestServerProcess$", "--", "literal $(not-a-shell)"},
		Env: map[string]config.Environment{"KY_MCP_FIXTURE": {Value: str("1")}, "KY_MCP_LOG": {Value: &path}},
	}}, path
}

func str(s string) *string { return &s }

func find(t *testing.T, tools []application.Tool, name string) application.Tool {
	t.Helper()
	for _, tool := range tools {
		if strings.Contains(tool.Name, "_"+name+"_") {
			return tool
		}
	}
	t.Fatalf("missing tool %s in %v", name, tools)
	return application.Tool{}
}

func TestDiscoveryCallsCancellationAndShutdown(t *testing.T) {
	server, path := fixture(t)
	t.Setenv("KY_MCP_VALUE", "inherited")
	t.Setenv("KY_MCP_SOURCE", "explicit override")
	server.Connection.Env["KY_MCP_VALUE"] = config.Environment{FromEnv: str("KY_MCP_SOURCE")}
	directory := t.TempDir()
	var diagnostics bytes.Buffer
	tools, closeServers := mcp.Connect(context.Background(), config.MCPConfig{Enabled: true, Servers: map[string]config.ServerConfig{"local": server}}, directory, &diagnostics)
	t.Cleanup(closeServers)
	if len(tools) != 4 || diagnostics.Len() != 0 {
		t.Fatalf("discovery: %d tools, %s", len(tools), &diagnostics)
	}
	var advertised struct {
		Properties map[string]struct {
			Enum    []json.Number
			Minimum json.Number
			Maximum json.Number
		}
	}
	parameters := find(t, tools, "echo").Parameters
	if err := json.Unmarshal(parameters, &advertised); err != nil {
		t.Fatal(err)
	}
	number := advertised.Properties["number"]
	if len(number.Enum) != 1 || number.Enum[0] != "9007199254740993" || number.Minimum != "9007199254740993" || number.Maximum != "9007199254740995" {
		t.Errorf("discovery changed schema numbers: %s", parameters)
	}
	call := application.Call{Arguments: json.RawMessage(`{"number":9007199254740993,"word":"asymmetric"}`)}
	text, err := find(t, tools, "echo").Run(context.Background(), call)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"hello from standard MCP", `9007199254740993`, `"word":"asymmetric"`, directory, "explicit override", "literal $(not-a-shell)"} {
		if !strings.Contains(text, want) {
			t.Errorf("result %s missing %q", text, want)
		}
	}
	text, err = find(t, tools, "error").Run(context.Background(), call)
	if err != nil || !strings.Contains(text, `"isError":true`) || !strings.Contains(text, "structuredContent") {
		t.Fatalf("tool error content lost: %s, %v", text, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	_, err = find(t, tools, "block").Run(ctx, call)
	if err == nil || !strings.Contains(err.Error(), "outcome may be unknown") {
		t.Fatalf("cancellation: %v", err)
	}
	// A canceled call does not kill useful work or replay the interrupted call.
	if _, err := find(t, tools, "echo").Run(context.Background(), call); err != nil {
		t.Fatal(err)
	}
	closeServers()
	log, _ := os.ReadFile(path)
	if strings.Count(string(log), "block\n") != 1 || !strings.Contains(string(log), "canceled\n") || !strings.HasSuffix(string(log), "closed\n") {
		t.Fatalf("cancellation/shutdown evidence: %s", log)
	}
}

func TestCrashIsNotReplayed(t *testing.T) {
	server, path := fixture(t)
	tools, closeServers := mcp.Connect(context.Background(), config.MCPConfig{Enabled: true, Servers: map[string]config.ServerConfig{"local": server}}, t.TempDir(), io.Discard)
	defer closeServers()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_, err := find(t, tools, "crash").Run(ctx, application.Call{Arguments: json.RawMessage(`{}`)})
	if err == nil || !strings.Contains(err.Error(), "outcome may be unknown") || ctx.Err() != nil {
		t.Fatalf("crash failure: %v (deadline %v)", err, ctx.Err())
	}
	_, _ = find(t, tools, "echo").Run(ctx, application.Call{Arguments: json.RawMessage(`{}`)})
	log, _ := os.ReadFile(path)
	if string(log) != "crash\n" {
		t.Fatalf("crashed process restarted/replayed: %s", log)
	}
}

func TestDiscoveryWithServerPing(t *testing.T) {
	for _, mode := range []string{"same-id-ping", "different-id-ping"} {
		t.Run(mode, func(t *testing.T) {
			server, _ := fixture(t)
			server.Connection.Env["KY_MCP_MODE"] = config.Environment{Value: &mode}
			var diagnostics bytes.Buffer
			tools, closeServers := mcp.Connect(context.Background(), config.MCPConfig{Enabled: true, Servers: map[string]config.ServerConfig{"ping": server}}, t.TempDir(), &diagnostics)
			defer closeServers()
			if len(tools) != 4 || diagnostics.Len() != 0 {
				t.Fatalf("discovery: %d tools, %s", len(tools), &diagnostics)
			}
			tool := find(t, tools, "echo")
			if !bytes.Contains(tool.Parameters, []byte(`"enum":[9007199254740993]`)) {
				t.Fatalf("server ping replaced tool schema: %s", tool.Parameters)
			}
			if result, err := tool.Run(context.Background(), application.Call{Arguments: json.RawMessage(`{}`)}); err != nil || !strings.Contains(result, "hello from standard MCP") {
				t.Fatalf("tool after server ping: %s, %v", result, err)
			}
		})
	}
}

func TestStartupCancellationIsBounded(t *testing.T) {
	server, path := fixture(t)
	server.Connection.Env["KY_MCP_MODE"] = config.Environment{Value: str("startup-hang")}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	started := time.Now()
	var diagnostics bytes.Buffer
	tools, closeServers := mcp.Connect(ctx, config.MCPConfig{Enabled: true, Servers: map[string]config.ServerConfig{"hang": server}}, t.TempDir(), &diagnostics)
	closeServers()
	if len(tools) != 0 || time.Since(started) > 4*time.Second || !strings.Contains(diagnostics.String(), "startup canceled or timed out") {
		t.Fatalf("startup cancellation: %s", &diagnostics)
	}
	// The SDK sends notifications/cancelled for the abandoned initialize
	// asynchronously, so it may or may not arrive before stdin closes.
	log, _ := os.ReadFile(path)
	if string(log) != "closed\n" && string(log) != "canceled\nclosed\n" {
		t.Fatalf("startup left process running: %s", log)
	}
}

func TestCancellationWhenServerStopsReading(t *testing.T) {
	for _, launcher := range []bool{false, true} {
		t.Run(fmt.Sprintf("launcher=%v", launcher), func(t *testing.T) {
			testBlockedInput(t, launcher)
		})
	}
}

func testBlockedInput(t *testing.T, launcher bool) {
	t.Helper()
	server, path := fixture(t)
	if launcher {
		server.Connection.Env["KY_MCP_LAUNCHER"] = config.Environment{Value: str("1")}
		// Keep a failing regression bounded too: kill only this fixture's child
		// before deferred shutdown if the old launcher-only watchdog hangs.
		defer func() {
			log, _ := os.ReadFile(path)
			if strings.Contains(string(log), "terminated\n") {
				return
			}
			data, _ := os.ReadFile(path + ".pid")
			pid, _ := strconv.Atoi(string(data))
			if pid > 0 {
				process, _ := os.FindProcess(pid)
				_ = process.Kill()
			}
		}()
	}
	server.Connection.Env["KY_MCP_MODE"] = config.Environment{Value: str("blocked-input")}
	tools, closeServers := mcp.Connect(context.Background(), config.MCPConfig{Enabled: true, Servers: map[string]config.ServerConfig{"blocked": server}}, t.TempDir(), io.Discard)
	t.Cleanup(closeServers)
	tool := find(t, tools, "echo")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	arguments, _ := json.Marshal(map[string]string{"text": strings.Repeat("a", 1<<20)})
	done := make(chan error, 1)
	go func() {
		_, err := tool.Run(ctx, application.Call{Arguments: arguments})
		done <- err
	}()
	started := time.Now()
	for {
		log, _ := os.ReadFile(path)
		if strings.Contains(string(log), "input-started\n") {
			break
		}
		if time.Since(started) > 4*time.Second {
			t.Fatal("server did not observe request bytes before cancellation")
		}
		time.Sleep(time.Millisecond)
	}
	cancel()
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "outcome may be unknown") {
			t.Fatalf("blocked write: %v", err)
		}
	case <-time.After(4 * time.Second):
		t.Fatal("cancellation stuck writing to a server that stopped reading")
	}
	closeServers()
	log, _ := os.ReadFile(path)
	if !strings.Contains(string(log), "terminated\n") {
		t.Fatalf("shutdown did not terminate the server (launcher=%v): %s", launcher, log)
	}
}

func TestUnavailableServersAreIsolatedAndDiagnosticsSafe(t *testing.T) {
	for _, mode := range []string{"missing-executable", "missing-env", "bad-version", "no-tools", "pagination-cycle"} {
		t.Run(mode, func(t *testing.T) {
			bad, _ := fixture(t)
			good, _ := fixture(t)
			switch mode {
			case "missing-executable":
				bad.Connection.Command = "/no-such-executable/fixture-secret-must-not-leak"
			case "missing-env":
				bad.Connection.Env["TOKEN"] = config.Environment{FromEnv: str("KY_MCP_ABSENT")}
			default:
				bad.Connection.Env["KY_MCP_MODE"] = config.Environment{Value: &mode}
			}
			var diagnostics bytes.Buffer
			tools, closeServers := mcp.Connect(context.Background(), config.MCPConfig{Enabled: true, Servers: map[string]config.ServerConfig{"bad": bad, "good": good}}, t.TempDir(), &diagnostics)
			defer closeServers()
			if len(tools) != 4 || !strings.Contains(diagnostics.String(), `MCP server "bad" unavailable:`) || strings.Contains(diagnostics.String(), "secret") {
				t.Fatalf("tools %d, diagnostics %s", len(tools), &diagnostics)
			}
		})
	}
}

func TestDisabledAndStableNames(t *testing.T) {
	server, path := fixture(t)
	tools, closeServers := mcp.Connect(context.Background(), config.MCPConfig{Servers: map[string]config.ServerConfig{"off": server}}, t.TempDir(), io.Discard)
	closeServers()
	if len(tools) != 0 {
		t.Fatal("disabled subsystem produced tools")
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("disabled server started")
	}
	server.Enabled = false
	tools, closeServers = mcp.Connect(context.Background(), config.MCPConfig{Enabled: true, Servers: map[string]config.ServerConfig{"off": server}}, t.TempDir(), io.Discard)
	closeServers()
	if len(tools) != 0 {
		t.Fatal("disabled entry produced tools")
	}
	server.Enabled = true
	cfg := config.MCPConfig{Enabled: true, Servers: map[string]config.ServerConfig{"same.name": server, "same_name": server}}
	seen := map[string]bool{}
	for round := 0; round < 2; round++ {
		tools, closeServers = mcp.Connect(context.Background(), cfg, t.TempDir(), io.Discard)
		if len(tools) != 8 {
			t.Fatalf("expected both servers: %d", len(tools))
		}
		for _, tool := range tools {
			if len(tool.Name) > 64 || round == 0 && seen[tool.Name] || round == 1 && !seen[tool.Name] {
				t.Fatalf("unstable/duplicate name %q", tool.Name)
			}
			seen[tool.Name] = true
		}
		closeServers()
	}
}
