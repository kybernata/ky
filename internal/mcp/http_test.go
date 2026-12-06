package mcp_test

import (
	"bytes"
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kybernata/ky/application"
	"github.com/kybernata/ky/config"
	"github.com/kybernata/ky/internal/mcp"
	protocol "github.com/modelcontextprotocol/go-sdk/mcp"
)

type remoteTransport func(*http.Request) (*http.Response, error)

func (f remoteTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// An independent wire fixture, injected below HTTP without a listening socket.
// Counters count received operations, not calls of Ky's outer closure.
type remoteWire struct {
	t                          *testing.T
	mu                         sync.Mutex
	version, format, failure   string
	session                    bool
	calls, lists, gets, closes int
	responseID                 json.RawMessage
	started                    chan struct{}
}

func wireResponse(status int, format, body string) *http.Response {
	return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {format}}, Body: io.NopCloser(strings.NewReader(body))}
}

func (w *remoteWire) RoundTrip(r *http.Request) (*http.Response, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if r.URL.Host != "remote.invalid" || r.Header.Get("Authorization") != "Bearer fixture-secret" {
		w.t.Errorf("wrong endpoint/credential route")
	}
	if r.Method == http.MethodDelete {
		w.closes++
		return wireResponse(200, "application/json", ""), nil
	}
	if r.Method == http.MethodGet {
		w.gets++
		if w.version != "2025-11-25" || r.Header.Get("Last-Event-ID") != "original-response" {
			w.t.Errorf("unexpected GET or non-original response lookup")
		}
		return wireResponse(200, "text/event-stream", "data: "+string(w.result(w.responseID))+"\n\n"), nil
	}
	var req struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
		Params struct {
			Cursor    string          `json:"cursor"`
			Arguments json.RawMessage `json:"arguments"`
			Meta      map[string]any  `json:"_meta"`
		} `json:"params"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		return nil, err
	}
	if w.failure == "startup-tls" {
		return nil, x509.UnknownAuthorityError{}
	}
	if strings.HasPrefix(req.Method, "notifications/") {
		return wireResponse(202, "application/json", ""), nil
	}
	var result any
	switch req.Method {
	case "server/discover":
		if w.version != "2026-07-28" {
			return wireResponse(404, "application/json", fmt.Sprintf(`{"jsonrpc":"2.0","id":%s,"error":{"code":-32601,"message":"unsupported"}}`, req.ID)), nil
		}
		caps, _ := json.Marshal(req.Params.Meta["io.modelcontextprotocol/clientCapabilities"])
		if bytes.Contains(caps, []byte("sampling")) || bytes.Contains(caps, []byte("elicitation")) || bytes.Contains(caps, []byte("roots")) {
			w.t.Errorf("unrequested client capabilities: %s", caps)
		}
		result = map[string]any{"supportedVersions": []string{w.version}, "capabilities": map[string]any{"tools": map[string]any{}}, "instructions": "UNTRUSTED_SERVER_INSTRUCTIONS"}
	case "initialize":
		result = map[string]any{"protocolVersion": w.version, "capabilities": map[string]any{"tools": map[string]any{}}, "serverInfo": map[string]string{"name": "independent-wire", "version": "1"}}
	case "tools/list":
		w.lists++
		if w.session && r.Header.Get("Mcp-Session-Id") != "fixture-session" {
			w.t.Error("legacy session ID missing")
		}
		header := "Region"
		if w.calls > 0 && w.failure == "header-mismatch" {
			header = "Zone"
		}
		if req.Params.Cursor == "" {
			schema := fmt.Sprintf(`{"type":"object","properties":{"region":{"type":"string","x-mcp-header":%q},"number":{"type":"integer","enum":[9007199254740993],"minimum":9007199254740993,"maximum":9007199254740995}}}`, header)
			result = map[string]any{"tools": []any{map[string]any{"name": "echo", "inputSchema": json.RawMessage(schema)}, map[string]any{"name": "invalid", "inputSchema": json.RawMessage(`{"type":"object","x-mcp-header":"Invalid"}`)}}, "nextCursor": "tail"}
		} else {
			result = map[string]any{"tools": []any{map[string]any{"name": "other", "inputSchema": json.RawMessage(`{"type":"object"}`)}}}
		}
	case "tools/call":
		w.calls++
		if w.version == "2026-07-28" && (r.Header.Get("Mcp-Method") != "tools/call" || r.Header.Get("Mcp-Name") != "echo" || r.Header.Get("Mcp-Param-Region") != "west-37" || req.Params.Meta["io.modelcontextprotocol/protocolVersion"] != w.version) {
			w.t.Errorf("modern metadata/header mirroring missing: %v / %v", r.Header, req.Params.Meta)
		}
		switch w.failure {
		case "401", "403", "404", "500", "429":
			var status int
			_, _ = fmt.Sscan(w.failure, &status)
			response := wireResponse(status, "application/json", `{"secret":"must-not-leak"}`)
			response.Header.Set("WWW-Authenticate", `Bearer resource_metadata="https://unrelated.invalid/auth"`)
			return response, nil
		case "redirect":
			response := wireResponse(307, "text/plain", "must-not-leak")
			response.Header.Set("Location", "https://unrelated.invalid/steal")
			return response, nil
		case "network":
			return nil, errors.New("must-not-leak: lost after server effect")
		case "json-truncated":
			return wireResponse(200, "application/json", `{"jsonrpc":"2.0","result":`), nil
		case "sse-truncated":
			return wireResponse(200, "text/event-stream", "data: {broken\n\n"), nil
		case "resume":
			w.responseID = req.ID
			return wireResponse(200, "text/event-stream", "id: original-response\nretry: 1\n\n"), nil
		case "header-mismatch":
			return wireResponse(400, "application/json", fmt.Sprintf(`{"jsonrpc":"2.0","id":%s,"error":{"code":%d,"message":"changed"}}`, req.ID, protocol.CodeHeaderMismatch)), nil
		case "cancel":
			close(w.started)
			w.mu.Unlock()
			<-r.Context().Done()
			w.mu.Lock()
			return nil, r.Context().Err()
		}
		return wireResponse(200, "application/json", string(w.result(req.ID))), nil
	default:
		w.t.Errorf("unexpected method %s", req.Method)
	}
	data, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": result})
	response := wireResponse(200, "application/json", string(data))
	if w.format == "sse" {
		// CRLF, multiline data, comments and an ignored event exercise capture
		// without letting unrelated frames win.
		body := fmt.Sprintf(": comment\r\nevent: ignored\r\ndata: {\"id\":%s}\r\n\r\nevent: message\r\ndata: %s\r\ndata: \r\n\r\n", req.ID, data)
		response = wireResponse(200, "text/event-stream; charset=utf-8", body)
	}
	if req.Method == "initialize" && w.session {
		response.Header.Set("Mcp-Session-Id", "fixture-session")
	}
	return response, nil
}

func (w *remoteWire) result(id json.RawMessage) []byte {
	data, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{
		"content":           []any{map[string]string{"type": "text", "text": "37 pears, 19 apples"}},
		"structuredContent": map[string]any{"verified": "asymmetric"}, "isError": true,
	}})
	return data
}

func remoteConfig() config.MCPConfig {
	return config.MCPConfig{Enabled: true, Servers: map[string]config.ServerConfig{"remote": {Enabled: true, Connection: &config.Connection{
		Transport: "streamable_http", URL: "https://remote.invalid/mcp?nonsecret=query", Auth: &config.MCPAuth{Type: "bearer", Token: &config.Environment{FromEnv: str("KY_TEST_REMOTE_TOKEN")}},
	}}}}
}

func installRemote(t *testing.T, transport http.RoundTripper) {
	t.Helper()
	previous := http.DefaultTransport
	http.DefaultTransport = transport
	t.Cleanup(func() { http.DefaultTransport = previous })
	t.Setenv("KY_TEST_REMOTE_TOKEN", "fixture-secret")
}

func TestHTTPProtocolsSchemasAndResults(t *testing.T) {
	for _, version := range []string{"2026-07-28", "2025-11-25"} {
		for _, format := range []string{"json", "sse"} {
			for _, session := range []bool{false, true} {
				if version == "2026-07-28" && session {
					continue
				}
				t.Run(fmt.Sprintf("%s/%s/session=%v", version, format, session), func(t *testing.T) {
					w := &remoteWire{t: t, version: version, format: format, session: session}
					installRemote(t, w)
					var diagnostics bytes.Buffer
					tools, shutdown := mcp.Connect(t.Context(), remoteConfig(), t.TempDir(), &diagnostics)
					if len(tools) != 2 || diagnostics.Len() != 0 {
						t.Fatalf("discovery: %d tools, %s", len(tools), &diagnostics)
					}
					echo := find(t, tools, "echo")
					for _, exact := range []string{`"enum":[9007199254740993]`, `"minimum":9007199254740993`, `"maximum":9007199254740995`} {
						if !bytes.Contains(echo.Parameters, []byte(exact)) {
							t.Fatalf("rounded schema: %s", echo.Parameters)
						}
					}
					result, err := echo.Run(t.Context(), application.Call{Arguments: json.RawMessage(`{"region":"west-37","number":9007199254740993}`)})
					if err != nil || !strings.Contains(result, "37 pears, 19 apples") || !strings.Contains(result, `"isError":true`) || !strings.Contains(result, `"structuredContent":{"verified":"asymmetric"}`) {
						t.Fatalf("result %s, %v", result, err)
					}
					shutdown()
					if w.calls != 1 || w.lists != 2 || w.gets != 0 || session && w.closes != 1 || !session && w.closes != 0 {
						t.Fatalf("wire counts: calls=%d lists=%d gets=%d deletes=%d", w.calls, w.lists, w.gets, w.closes)
					}
				})
			}
		}
	}
}

func TestHTTPFailureNeverReposts(t *testing.T) {
	for _, version := range []string{"2026-07-28", "2025-11-25"} {
		for _, failure := range []string{"401", "403", "404", "500", "429", "redirect", "network", "json-truncated", "sse-truncated", "resume", "header-mismatch", "cancel"} {
			t.Run(version+"/"+failure, func(t *testing.T) {
				w := &remoteWire{t: t, version: version, failure: failure, started: make(chan struct{})}
				healthy := &remoteWire{t: t, version: version}
				installRemote(t, remoteTransport(func(r *http.Request) (*http.Response, error) {
					if r.URL.Path == "/healthy" {
						return healthy.RoundTrip(r)
					}
					return w.RoundTrip(r)
				}))
				cfg := remoteConfig()
				cfg.Servers["healthy"] = remoteConfig().Servers["remote"]
				cfg.Servers["healthy"].Connection.URL = "https://remote.invalid/healthy"
				tools, shutdown := mcp.Connect(t.Context(), cfg, t.TempDir(), io.Discard)
				t.Cleanup(shutdown)
				ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
				defer cancel()
				if failure == "cancel" {
					go func() { <-w.started; cancel() }()
				}
				result, err := find(t, tools, "remote_echo").Run(ctx, application.Call{Arguments: json.RawMessage(`{"region":"west-37"}`)})
				if failure == "resume" && version == "2025-11-25" {
					if err != nil || !strings.Contains(result, "37 pears") {
						t.Fatalf("original response retrieval: %s %v", result, err)
					}
				} else if err == nil || !strings.Contains(err.Error(), "outcome may be unknown, not retried") || strings.Contains(err.Error(), "must-not-leak") {
					t.Fatalf("failure classification: %s %v", result, err)
				}
				if result, err := find(t, tools, "healthy_echo").Run(t.Context(), application.Call{Arguments: json.RawMessage(`{"region":"west-37"}`)}); err != nil || !strings.Contains(result, "37 pears") {
					t.Fatalf("failure disabled neighboring server: %s %v", result, err)
				}
				w.mu.Lock()
				defer w.mu.Unlock()
				wantGET := 0
				if failure == "resume" && version == "2025-11-25" {
					wantGET = 1
				}
				if w.calls != 1 || w.gets != wantGET || failure == "header-mismatch" && version == "2026-07-28" && w.lists != 3 {
					t.Fatalf("replayed/missing interception: calls=%d gets=%d lists=%d", w.calls, w.gets, w.lists)
				}
			})
		}
	}
}

func TestHTTPUnavailableAndDisablesAreIsolated(t *testing.T) {
	contacts := 0
	installRemote(t, remoteTransport(func(*http.Request) (*http.Response, error) { contacts++; return nil, x509.UnknownAuthorityError{} }))
	cfg := remoteConfig()
	cfg.Enabled = false
	_, stop := mcp.Connect(t.Context(), cfg, t.TempDir(), io.Discard)
	stop()
	cfg.Enabled = true
	entry := cfg.Servers["remote"]
	entry.Enabled = false
	cfg.Servers["remote"] = entry
	_, stop = mcp.Connect(t.Context(), cfg, t.TempDir(), io.Discard)
	stop()
	if contacts != 0 {
		t.Fatal("disabled server contacted network")
	}
	entry.Enabled = true
	cfg.Servers["remote"] = entry
	local, _ := fixture(t)
	cfg.Servers["stdio"] = local
	var diagnostic bytes.Buffer
	tools, stop := mcp.Connect(t.Context(), cfg, t.TempDir(), &diagnostic)
	defer stop()
	if len(tools) != 4 || !strings.Contains(diagnostic.String(), `server "remote" unavailable`) || contacts == 0 {
		t.Fatalf("failed TLS server disabled stdio: %d %s", len(tools), &diagnostic)
	}
	if _, err := find(t, tools, "echo").Run(t.Context(), application.Call{Arguments: json.RawMessage(`{}`)}); err != nil {
		t.Fatal(err)
	}
}
