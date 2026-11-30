package harness_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/kybernata/ky/internal/harness"
)

// fixtureURL uses a host reserved by RFC 6761, which provably never resolves.
// The address is only ever answered in process by fixtureTransport, and if a
// call site ever forgets to inject Client, the request fails instead of
// silently reaching a real provider.
const fixtureURL = "https://provider.invalid"

// fixtureServer serves an http.Handler inside the test process through an
// injected RoundTripper, so a provider fixture opens no listening socket at
// all.
//
// This replaces httptest.NewServer for the ordinary fixtures. That matters off
// Linux: under WSL's mirrored networking mode a listener created in the
// distro is a host-visible Windows loopback listener, and a test binary that
// rapidly opens and closes many of them on ephemeral ports matches a
// port-scan signature, so host endpoint security can block test traffic. The
// exposed surface (URL, Client, Close) matches the httptest.Server call sites
// it replaced.
//
// Provider.Complete only ever needs the response bytes, so serving a buffered
// response in process keeps every handler assertion working, including route,
// header and request-body checks, and SSE frame parsing.
type fixtureServer struct {
	URL       string
	Client    *http.Client
	transport *fixtureTransport
}

// inMemoryServer serves handler for every request, mirroring a bare
// httptest.NewServer, so handlers keep their own path assertions.
func inMemoryServer(handler http.Handler) *fixtureServer {
	transport := &fixtureTransport{handler: handler, closed: new(atomic.Bool)}
	return &fixtureServer{URL: fixtureURL, Client: &http.Client{Transport: transport}, transport: transport}
}

// completionServer mounts handler on the chat completions route, so a fixture
// still rejects a wrong method or path the way the real endpoint would.
func completionServer(handler http.Handler) *fixtureServer {
	mux := http.NewServeMux()
	mux.Handle("POST /chat/completions", handler)
	return inMemoryServer(mux)
}

// Close stops serving. Requests arriving afterwards fail rather than being
// answered, which mirrors a closed listener and turns late or replayed
// inference into a visible error. In-flight requests are left alone.
func (f *fixtureServer) Close() { f.transport.closed.Store(true) }

type fixtureTransport struct {
	handler http.Handler
	closed  *atomic.Bool
}

func (t *fixtureTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if t.closed.Load() {
		return nil, errors.New("fixture provider is closed")
	}
	var body []byte
	if r.Body != nil {
		b, err := io.ReadAll(r.Body)
		if err != nil {
			_ = r.Body.Close()
			return nil, err
		}
		_ = r.Body.Close()
		body = b
	}
	req := r.Clone(r.Context())
	req.Body = io.NopCloser(bytes.NewReader(body))
	req.ContentLength = int64(len(body))

	recorder := httptest.NewRecorder()
	if recovered := serveProtected(t.handler, recorder, req); recovered != nil {
		// A fixture bug fails one test rather than killing the test binary,
		// keeping the behaviour httptest provided for free.
		if recorder.Body.Len() == 0 {
			recorder.WriteHeader(http.StatusInternalServerError)
			_, _ = fmt.Fprintf(recorder, "fixture handler panic: %v\n", recovered)
		}
	}
	response := recorder.Body.Bytes()
	return &http.Response{
		Proto:         "HTTP/1.1",
		ProtoMajor:    1,
		ProtoMinor:    1,
		StatusCode:    recorder.Code,
		Status:        fmt.Sprintf("%d %s", recorder.Code, http.StatusText(recorder.Code)),
		Header:        recorder.Header().Clone(),
		Body:          io.NopCloser(bytes.NewReader(response)),
		ContentLength: int64(len(response)),
		Request:       req,
	}, nil
}

// serveProtected runs the handler and turns a panic into a returned value.
func serveProtected(handler http.Handler, w http.ResponseWriter, r *http.Request) (recovered any) {
	defer func() {
		if p := recover(); p != nil {
			recovered = p
		}
	}()
	handler.ServeHTTP(w, r)
	return nil
}

// TestFixturePanicBecomesProviderError guards the fixture itself: a panicking
// provider handler must fail one test as a provider error rather than killing
// the test binary, which is a guarantee httptest provided implicitly.
func TestFixturePanicBecomesProviderError(t *testing.T) {
	server := inMemoryServer(http.HandlerFunc(func(_ http.ResponseWriter, _ *http.Request) {
		panic("fixture bug")
	}))
	defer server.Close()
	_, err := (harness.Provider{BaseURL: server.URL, Model: "fixture", Client: server.Client}).Complete(context.Background(), nil, nil)
	if err == nil {
		t.Fatal("panicking fixture was reported as success")
	}
	if !strings.Contains(err.Error(), "HTTP 500") {
		t.Fatalf("panicking fixture: got %v, want a provider HTTP 500 error", err)
	}
}

// TestFixtureCloseRefusesLateRequests guards that closing a fixture turns late
// or replayed inference into an error instead of a silent answer.
func TestFixtureCloseRefusesLateRequests(t *testing.T) {
	server := inMemoryServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		stream(w, harness.Message{Role: "assistant", Content: "should not be served"})
	}))
	if _, err := (harness.Provider{BaseURL: server.URL, Model: "fixture", Client: server.Client}).Complete(context.Background(), nil, nil); err != nil {
		t.Fatalf("before close: %v", err)
	}
	server.Close()
	if _, err := (harness.Provider{BaseURL: server.URL, Model: "fixture", Client: server.Client}).Complete(context.Background(), nil, nil); err == nil {
		t.Fatal("closed fixture served a request")
	}
}

// TestProviderLoopbackWireFidelity is the one fixture that keeps a real
// listener, proving that Complete works against an actual HTTP server: socket
// framing, response headers and SSE read incrementally off the wire. The
// in-process fixtures deliberately do not cover that, so removing every
// listener would otherwise remove the only test of the real transport.
//
// Set KY_SKIP_LOOPBACK=1 to skip it, which leaves a full run binding no
// loopback socket at all.
func TestProviderLoopbackWireFidelity(t *testing.T) {
	if os.Getenv("KY_SKIP_LOOPBACK") != "" {
		t.Skip("KY_SKIP_LOOPBACK is set: skipping the loopback listener fixture")
	}
	var path, auth, agent, accept string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path, auth, agent, accept = r.URL.Path, r.Header.Get("Authorization"), r.UserAgent(), r.Header.Get("Accept")
		stream(w, harness.Message{Role: "assistant", Content: "wire ok", ToolCalls: []harness.ToolCall{call("read", `{"path":"x"}`)}})
	}))
	defer server.Close()

	message, err := (harness.Provider{
		BaseURL: server.URL + "/v1",
		Model:   "fixture",
		APIKey:  "wire-key",
		Client:  server.Client(),
	}).Complete(context.Background(), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if path != "/v1/chat/completions" || auth != "Bearer wire-key" || agent != "ky/0.1-dev" || accept != "text/event-stream" {
		t.Fatalf("wire request: path=%q auth=%q agent=%q accept=%q", path, auth, agent, accept)
	}
	if message.Content != "wire ok" || len(message.ToolCalls) != 1 ||
		message.ToolCalls[0].Function.Name != "read" || message.ToolCalls[0].Function.Arguments != `{"path":"x"}` {
		t.Fatalf("wire response: %+v", message)
	}
}
