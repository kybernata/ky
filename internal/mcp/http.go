package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"os"
	"strings"

	"github.com/kybernata/ky/config"
	protocol "github.com/modelcontextprotocol/go-sdk/mcp"
)

func httpTransport(connection *config.Connection, identity ...string) (protocol.Transport, *schemaCapture, error) {
	var token string
	var credentialToken func(context.Context) (string, error)
	if connection.Auth == nil {
		return nil, nil, errors.New("HTTP requires explicit authentication configuration")
	}
	switch connection.Auth.Type {
	case "none":
	case "bearer":
		if connection.Auth.Token == nil || connection.Auth.Token.FromEnv == nil {
			return nil, nil, errors.New("bearer requires an environment reference")
		}
		token = os.Getenv(*connection.Auth.Token.FromEnv)
		if strings.TrimSpace(token) == "" || strings.ContainsAny(token, "\r\n") {
			return nil, nil, errors.New("bearer environment reference is missing, empty or invalid")
		}
	case "oauth":
		if len(identity) != 2 {
			return nil, nil, errors.New("OAuth requires application and server identity")
		}
		store, err := storeFor(identity[0], identity[1], connection)
		if err != nil {
			return nil, nil, err
		}
		c, err := store.read()
		if err != nil {
			return nil, nil, err
		}
		if c == nil || c.Token == nil {
			return nil, nil, errAuthRequired
		}
		credentialToken = func(ctx context.Context) (string, error) { return oauthCredential(ctx, store, c.Generation) }
	default:
		return nil, nil, errors.New("unsupported HTTP authentication type")
	}
	schemas := new(schemaCapture)
	return &protocol.StreamableClientTransport{
		Endpoint: connection.URL, DisableStandaloneSSE: true,
		// No OAuthHandler: 401/403 must not trigger auth or replay a POST.
		HTTPClient: &http.Client{
			Transport: &schemaHTTP{base: http.DefaultTransport, schemas: schemas, token: token, credentialToken: credentialToken},
			// A redirect must not change the selected endpoint or resend a tool.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}, schemas, nil
}

// Observe only discovery responses at the HTTP boundary. Do not wrap the SDK
// Connection: that would hide its protocol/session/cancellation interfaces.
type schemaHTTP struct {
	base            http.RoundTripper
	schemas         *schemaCapture
	token           string
	credentialToken func(context.Context) (string, error)
}

func (h *schemaHTTP) RoundTrip(request *http.Request) (*http.Response, error) {
	// SDK v1.9.0 can try legacy GET resumption even for a modern POST stream
	// carrying an event ID. Modern HTTP has no GET/resumption semantics.
	if request.Method == http.MethodGet && request.Header.Get("Mcp-Protocol-Version") >= "2026-07-28" {
		return nil, errors.New("modern MCP response stream cannot be resumed by GET")
	}
	list := false
	if request.Method == http.MethodPost && request.GetBody != nil {
		body, err := request.GetBody()
		if err != nil {
			return nil, err
		}
		var frame struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
		}
		err = json.NewDecoder(body).Decode(&frame)
		_ = body.Close()
		if err == nil && frame.Method == "tools/list" {
			list = true
			h.schemas.mu.Lock()
			h.schemas.listID, h.schemas.schemas = frame.ID, nil
			h.schemas.mu.Unlock()
		}
	}
	request = request.Clone(request.Context())
	token := h.token
	if h.credentialToken != nil {
		var err error
		token, err = h.credentialToken(request.Context())
		if err != nil {
			return nil, err
		}
	}
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	response, err := h.base.RoundTrip(request)
	if err != nil {
		return nil, err
	}
	if list || request.Method == http.MethodGet && request.Header.Get("Last-Event-ID") != "" {
		media, _, _ := mime.ParseMediaType(response.Header.Get("Content-Type"))
		if media == "application/json" || media == "text/event-stream" {
			response.Body = &schemaBody{ReadCloser: response.Body, schemas: h.schemas, sse: media == "text/event-stream"}
		}
	}
	return response, nil
}

// A narrow, streaming observer, not an MCP transport/parser. It forwards bytes
// unchanged and captures only correlated tools/list JSON before SDK decoding.
// SSE data lines are joined exactly as in the SDK (LF/CRLF, optional one space,
// default/message events, EOF dispatch). Its event bound matches the SDK's.
type schemaBody struct {
	io.ReadCloser
	schemas *schemaCapture
	sse     bool
	line    []byte
	data    []byte
	name    string
	size    int
	invalid bool
}

func (b *schemaBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if !b.sse {
		b.data = append(b.data, p[:n]...)
		if err == io.EOF {
			b.schemas.captureSchemas(b.data)
			b.data = nil
		}
		return n, err
	}
	for _, c := range p[:n] {
		b.size++
		if b.size > protocol.DefaultMaxEventSize {
			b.invalid = true // the SDK rejects the oversized event too
			b.line, b.data = nil, nil
		}
		if !b.invalid {
			b.line = append(b.line, c)
		}
		if c == '\n' {
			b.finishLine()
		}
	}
	if err == io.EOF && !b.invalid {
		b.finishLine()
		b.finishEvent()
	}
	return n, err
}

func (b *schemaBody) finishLine() {
	line := bytes.TrimRight(b.line, "\r\n")
	if len(line) == 0 {
		b.finishEvent()
		b.size = 0
	} else {
		key, value, _ := bytes.Cut(line, []byte{':'})
		value = bytes.TrimPrefix(value, []byte{' '})
		switch string(key) {
		case "event":
			b.name = string(value)
		case "data":
			b.data = append(b.data, value...)
			b.data = append(b.data, '\n')
		}
	}
	b.line = b.line[:0]
}

func (b *schemaBody) finishEvent() {
	if !b.invalid && (b.name == "" || b.name == "message") {
		b.schemas.captureSchemas(bytes.TrimSuffix(b.data, []byte{'\n'}))
	}
	b.data, b.name = nil, ""
}
