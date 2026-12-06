// Package mcp connects explicitly configured MCP tool servers.
package mcp

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/kybernata/ky/application"
	"github.com/kybernata/ky/config"
	protocol "github.com/modelcontextprotocol/go-sdk/mcp"
)

// Connect discovers a startup snapshot of tools. An unavailable server does not
// disable other servers or ordinary Ky tools. shutdown must run after work joins.
// Configuration loading and offline commands never call this function.
func Connect(ctx context.Context, cfg config.MCPConfig, directory string, diagnostics io.Writer, namespace ...string) (tools []application.Tool, shutdown func()) {
	var sessions []*protocol.ClientSession
	shutdown = func() {
		for _, session := range sessions {
			_ = session.Close()
		}
	}
	if !cfg.Enabled {
		return nil, shutdown
	}
	names := make([]string, 0, len(cfg.Servers))
	for name := range cfg.Servers {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		if ctx.Err() != nil {
			break
		}
		server := cfg.Servers[name]
		if !server.Enabled {
			continue
		}
		startup, cancel := context.WithTimeout(ctx, 10*time.Second)
		session, discovered, err := connect(startup, name, server.Connection, directory, namespace...)
		cancel()
		if err != nil {
			// Never print SDK/exec errors or child stderr: those can contain
			// arguments, credentials, raw protocol frames or server-supplied text.
			_, _ = fmt.Fprintf(diagnostics, "MCP server %q unavailable: %v\n", name, err)
			continue
		}
		sessions = append(sessions, session)
		tools = append(tools, discovered...)
	}
	return tools, shutdown
}

func connect(ctx context.Context, name string, connection *config.Connection, directory string, namespace ...string) (*protocol.ClientSession, []application.Tool, error) {
	if connection == nil {
		return nil, nil, errors.New("a connection is required")
	}
	var transport protocol.Transport
	var schemas *schemaCapture
	var local *stdio
	switch connection.Transport {
	case "stdio":
		var err error
		local, err = startProcess(connection, directory)
		if err != nil {
			return nil, nil, err
		}
		transport, schemas = &protocol.IOTransport{Reader: local, Writer: local}, &local.schemaCapture
	case "streamable_http":
		var err error
		appName := "ky"
		if len(namespace) > 0 {
			appName = namespace[0]
		}
		transport, schemas, err = httpTransport(connection, appName, name)
		if err != nil {
			return nil, nil, err
		}
	default:
		return nil, nil, errors.New("unsupported transport")
	}
	client := protocol.NewClient(&protocol.Implementation{Name: "ky", Version: "0.1-dev"}, &protocol.ClientOptions{
		Capabilities: &protocol.ClientCapabilities{},
		Logger:       slog.New(slog.NewTextHandler(io.Discard, nil)),
		// Input-required round trips are outside this tool-only client. Return
		// their result for inspection rather than automatically recalling a tool.
		MultiRoundTrip: &protocol.MultiRoundTripOptions{Disabled: true},
	})
	// The SDK's stdio writer cannot interrupt an os.Pipe write after it
	// starts. Give ordinary protocol cancellation time to finish; only close
	// this server if a canceled request is still stuck (for example, full stdin
	// while the server has stopped reading). Do not impose a tool-call budget.
	client.AddSendingMiddleware(func(next protocol.MethodHandler) protocol.MethodHandler {
		return func(ctx context.Context, method string, request protocol.Request) (protocol.Result, error) {
			if method == "tools/call" {
				if admitted, ok := ctx.Value(toolInvocationKey{}).(*atomic.Bool); ok && admitted.Swap(true) {
					return nil, errors.New("implicit MCP tool recall refused; make a new deliberate call")
				}
			}
			if local == nil {
				return next(ctx, method, request)
			}
			done := make(chan struct{})
			defer close(done)
			go func() {
				select {
				case <-done:
					return
				case <-ctx.Done():
				}
				timer := time.NewTimer(250 * time.Millisecond)
				defer timer.Stop()
				select {
				case <-done:
				case <-timer.C:
					_ = local.Close()
				}
			}()
			return next(ctx, method, request)
		}
	})
	session, err := client.Connect(ctx, transport, nil)
	if err != nil {
		if local != nil {
			_ = local.Close()
		}
		reason := "protocol negotiation failed (check server configuration, endpoint and authentication)"
		if connection.Auth != nil && connection.Auth.Type == "oauth" {
			reason += "; OAuth: run mcp login for this server, then reopen/restart"
		}
		if ctx.Err() != nil {
			reason = "startup canceled or timed out"
		}
		return nil, nil, errors.New(reason)
	}
	fail := func(reason string) (*protocol.ClientSession, []application.Tool, error) {
		_ = session.Close()
		return nil, nil, errors.New(reason)
	}
	if caps := session.InitializeResult().Capabilities; caps == nil || caps.Tools == nil {
		return fail("server does not advertise tools capability")
	}
	var tools []application.Tool
	seen := map[string]bool{}
	cursors := map[string]bool{}
	params := &protocol.ListToolsParams{}
	for {
		if ctx.Err() != nil {
			return fail("tool discovery canceled or timed out")
		}
		page, err := session.ListTools(ctx, params)
		if err != nil {
			return fail("tool discovery failed or timed out")
		}
		for _, tool := range page.Tools {
			parameters := schemas.schema(tool.Name)
			var schema struct{ Type string }
			if json.Unmarshal(parameters, &schema) != nil || schema.Type != "object" || seen[tool.Name] {
				return fail("invalid or duplicate tool definition")
			}
			seen[tool.Name] = true
			nativeName := tool.Name
			tools = append(tools, application.Tool{
				Name: toolName(name, nativeName), Description: tool.Description,
				Parameters: parameters,
				Run: func(ctx context.Context, call application.Call) (string, error) {
					if err := ctx.Err(); err != nil {
						return "", err
					}
					var arguments map[string]json.RawMessage
					if json.Unmarshal(call.Arguments, &arguments) != nil || arguments == nil {
						return "", errors.New("MCP tool arguments must be a JSON object")
					}
					// SDK CallTool may refresh headers and recall after HeaderMismatch.
					// One Ky invocation admits only the first tools/call send, even
					// when the SDK makes more than one trip through middleware.
					ctx = context.WithValue(ctx, toolInvocationKey{}, new(atomic.Bool))
					result, err := session.CallTool(ctx, &protocol.CallToolParams{Name: nativeName, Arguments: arguments})
					if err != nil {
						// Once entered, neither cancellation nor a broken connection
						// proves the server did not perform an effect. Never reconnect
						// or replay the call, including after server crash.
						if ctx.Err() != nil {
							return "", fmt.Errorf("MCP call canceled; outcome may be unknown, not retried: %w", ctx.Err())
						}
						if connection.Auth != nil && connection.Auth.Type == "oauth" {
							return "", errors.New("MCP call failed; outcome may be unknown, not retried. If authorization expired, run mcp login for this server, then reopen/restart; permission denial may require service-side access")
						}
						return "", errors.New("MCP call failed (server/protocol unavailable); outcome may be unknown, not retried")
					}
					// Preserve text, structured output, isError and other supported
					// content together in the ordinary string tool/history channel.
					data, err := json.Marshal(result)
					if err != nil {
						return "", errors.New("MCP result could not be encoded; call not retried")
					}
					return string(data), nil
				},
			})
		}
		if page.NextCursor == "" {
			break
		}
		if cursors[page.NextCursor] {
			return fail("tool discovery returned a repeated pagination cursor")
		}
		cursors[page.NextCursor] = true
		params.Cursor = page.NextCursor
	}
	return session, tools, nil
}

type toolInvocationKey struct{}

// Keep names provider-compatible (ASCII, <=64 bytes), stable across discovery
// order, and distinct even when sanitization/truncation produces identical slugs.
func toolName(server, tool string) string {
	slug := func(s string) string {
		var b strings.Builder
		for _, c := range s {
			if b.Len() == 20 {
				break
			}
			if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '-' {
				b.WriteRune(c)
			} else {
				b.WriteByte('_')
			}
		}
		return b.String()
	}
	hash := sha256.Sum256([]byte(server + "\x00" + tool))
	return fmt.Sprintf("mcp_%s_%s_%x", slug(server), slug(tool), hash[:8])
}
