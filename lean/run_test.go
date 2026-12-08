package lean_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kybernata/ky/application"
	"github.com/kybernata/ky/asset"
	"github.com/kybernata/ky/internal/harness"
	"github.com/kybernata/ky/lean"
)

type noInput struct{}

func (noInput) Read([]byte) (int, error) { panic("headless read stdin") }

func TestHeadlessReadinessResumeAndCleanup(t *testing.T) {
	runtime := t.TempDir()
	t.Setenv("XDG_RUNTIME_DIR", runtime)
	store := t.TempDir()
	var output bytes.Buffer
	spec := application.Spec{Assets: asset.Options{ConfigHome: t.TempDir()}, Stdout: &output, Stderr: io.Discard}
	args := []string{"--headless", "--store", store, "--base-url", "https://provider.invalid", "--model", "fixture", "--key-env", ""}
	var previous harness.State
	for iteration := range 2 {
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() { done <- lean.Run(ctx, args, spec, noInput{}) }()
		var descriptor struct {
			Socket  string
			Initial harness.State `json:"initial_state"`
		}
		var path string
		deadline := time.Now().Add(5 * time.Second)
		for path == "" && time.Now().Before(deadline) {
			matches, _ := filepath.Glob(filepath.Join(runtime, "ky", "*.json"))
			if len(matches) > 0 {
				b, err := os.ReadFile(matches[0])
				if err == nil && json.Unmarshal(b, &descriptor) == nil {
					path = matches[0]
				}
			}
			select {
			case err := <-done:
				cancel()
				t.Fatalf("owner exited before readiness: %v", err)
			default:
			}
			time.Sleep(time.Millisecond)
		}
		if path == "" {
			cancel()
			t.Fatal("headless discovery not published")
		}
		transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", descriptor.Socket)
		}}
		client := &http.Client{Transport: transport, Timeout: time.Second}
		response, err := client.Get("http://ky/v1/state")
		if err != nil {
			cancel()
			t.Fatal(err)
		}
		var state harness.State
		err = json.NewDecoder(response.Body).Decode(&state)
		_ = response.Body.Close()
		if err != nil || state.Active || state.Target != descriptor.Initial.Target {
			cancel()
			t.Fatal("unqualified readiness", err)
		}
		if state.Application != "ky" || descriptor.Initial.Application != "ky" {
			cancel()
			t.Fatalf("default application not published: state %q descriptor %q", state.Application, descriptor.Initial.Application)
		}
		if iteration == 1 && (state.Session.ID != previous.Session.ID || state.Store != previous.Store || state.Execution == previous.Execution) {
			cancel()
			t.Fatal("resume lost conversation or reused execution")
		}
		response, err = client.Get("http://ky/v1/history")
		if err != nil {
			cancel()
			t.Fatal(err)
		}
		var records []harness.Record
		err = json.NewDecoder(response.Body).Decode(&records)
		_ = response.Body.Close()
		if err != nil || len(records) != 0 {
			cancel()
			t.Fatal("startup/resume performed inference", err)
		}
		// An interrupt proves admission/receipt availability without inference.
		command := harness.Command{Caller: "headless-test", ID: "interrupt-" + state.Execution, Target: state.Target, Kind: "interrupt"}
		b, _ := json.Marshal(command)
		response, err = client.Post("http://ky/v1/commands", "application/json", strings.NewReader(string(b)))
		if err != nil {
			cancel()
			t.Fatal(err)
		}
		if response.StatusCode != 200 {
			cancel()
			t.Error("native interrupt refused")
		}
		_ = response.Body.Close()
		// A fresh client can inspect the original key; disconnect is not exit.
		transport.CloseIdleConnections()
		response, err = client.Get("http://ky/v1/receipt?caller_id=headless-test&command_id=" + command.ID)
		if err != nil {
			cancel()
			t.Fatal(err)
		}
		var receipt harness.Receipt
		err = json.NewDecoder(response.Body).Decode(&receipt)
		_ = response.Body.Close()
		if err != nil || receipt.ID != command.ID || receipt.Admission != "accepted" {
			cancel()
			t.Fatal("receipt changed after reconnect", err)
		}
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("headless shutdown hung")
		}
		if strings.Contains(output.String(), "7501;") {
			t.Fatal("terminal status leaked into headless output")
		}
		transport.CloseIdleConnections()
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatal("descriptor survived normal shutdown")
		}
		if _, err := os.Stat(descriptor.Socket); !os.IsNotExist(err) {
			t.Fatal("socket survived normal shutdown")
		}
		previous = state
		args = append(args, "--resume", state.Session.ID)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func sseReply(r *http.Request, content string) *http.Response {
	frame, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"index": 0, "delta": map[string]any{"content": content}, "finish_reason": "stop"}}})
	body := fmt.Sprintf("data: %s\n\ndata: [DONE]\n\n", frame)
	return &http.Response{
		StatusCode:    http.StatusOK,
		Proto:         "HTTP/1.1",
		ProtoMajor:    1,
		ProtoMinor:    1,
		Header:        http.Header{"Content-Type": []string{"text/event-stream"}},
		Body:          io.NopCloser(strings.NewReader(body)),
		ContentLength: int64(len(body)),
		Request:       r,
	}
}

func awaitModel(t *testing.T, seen <-chan string, want string) {
	t.Helper()
	deadline := time.After(10 * time.Second)
	for {
		select {
		case got := <-seen:
			if got == want {
				return
			}
		case <-deadline:
			t.Fatalf("timed out waiting for provider model %q", want)
		}
	}
}

// A headless owner switches through the same socket a peer uses: admission is
// pending while engaged, application lands at the run boundary, and evidence
// names native_command rather than the local owner.
// A branded owner shares the ky discovery directory and protocols, so readers
// tell it apart only by the application it reports.
func TestHeadlessPublishesBrandedApplication(t *testing.T) {
	// Keep the socket path under the Unix limit; see the model-switch test.
	runtime, err := os.MkdirTemp("", "kytest")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(runtime) })
	t.Setenv("XDG_RUNTIME_DIR", runtime)
	spec := application.Spec{Assets: asset.Options{Name: "xy", ConfigHome: t.TempDir()}, Stdout: io.Discard, Stderr: io.Discard}
	args := []string{"--headless", "--store", t.TempDir(), "--base-url", "https://provider.invalid", "--model", "fixture", "--key-env", ""}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- lean.Run(ctx, args, spec, noInput{}) }()
	defer func() {
		cancel()
		<-done
	}()
	var raw map[string]json.RawMessage
	var descriptor struct {
		Socket  string
		Initial harness.State `json:"initial_state"`
	}
	deadline := time.Now().Add(5 * time.Second)
	for descriptor.Socket == "" && time.Now().Before(deadline) {
		matches, _ := filepath.Glob(filepath.Join(runtime, "ky", "*.json"))
		if len(matches) > 0 {
			b, err := os.ReadFile(matches[0])
			if err == nil && json.Unmarshal(b, &raw) == nil && json.Unmarshal(b, &descriptor) == nil {
				break
			}
		}
		select {
		case err := <-done:
			done <- err
			t.Fatalf("owner exited before readiness: %v", err)
		default:
		}
		time.Sleep(time.Millisecond)
	}
	if descriptor.Socket == "" {
		t.Fatal("branded owner not published in the shared ky discovery directory")
	}
	if string(raw["protocol"]) != `"ky-local-v1"` || descriptor.Initial.Application != "xy" {
		t.Fatalf("descriptor protocol %s application %q", raw["protocol"], descriptor.Initial.Application)
	}
	client := &http.Client{Timeout: time.Second, Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", descriptor.Socket)
	}}}
	for _, path := range []string{"/v1/state", "/v2/state"} {
		response, err := client.Get("http://ky" + path)
		if err != nil {
			t.Fatal(err)
		}
		var state struct {
			Application string `json:"application"`
		}
		err = json.NewDecoder(response.Body).Decode(&state)
		_ = response.Body.Close()
		if err != nil || state.Application != "xy" {
			t.Fatalf("%s application %q: %v", path, state.Application, err)
		}
	}
}

func TestHeadlessModelSwitchThroughNativeSocket(t *testing.T) {
	// The discovery path must stay short: the Unix socket lives under it, and
	// t.TempDir's test-name directory can push the bind past the path limit.
	runtime, err := os.MkdirTemp("", "kytest")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(runtime) })
	t.Setenv("XDG_RUNTIME_DIR", runtime)
	store := t.TempDir()
	seen := make(chan string, 8)
	release := make(chan struct{})
	previous := http.DefaultTransport
	http.DefaultTransport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			return nil, err
		}
		var request struct {
			Model string `json:"model"`
		}
		_ = json.Unmarshal(body, &request)
		seen <- request.Model
		if request.Model == "model-a" {
			<-release
		}
		return sseReply(r, "ok"), nil
	})
	t.Cleanup(func() { http.DefaultTransport = previous })
	spec := application.Spec{Assets: asset.Options{ConfigHome: t.TempDir()}, Stdout: io.Discard, Stderr: io.Discard}
	args := []string{"--headless", "--store", store, "--base-url", "https://provider.invalid", "--model", "model-a", "--key-env", ""}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- lean.Run(ctx, args, spec, noInput{}) }()
	var descriptor struct {
		Socket  string
		Initial harness.State `json:"initial_state"`
	}
	var socket string
	deadline := time.Now().Add(5 * time.Second)
	for socket == "" && time.Now().Before(deadline) {
		matches, _ := filepath.Glob(filepath.Join(runtime, "ky", "*.json"))
		if len(matches) > 0 {
			b, err := os.ReadFile(matches[0])
			if err == nil && json.Unmarshal(b, &descriptor) == nil {
				socket = descriptor.Socket
			}
		}
		select {
		case err := <-done:
			cancel()
			t.Fatalf("owner exited before readiness: %v", err)
		default:
		}
		time.Sleep(time.Millisecond)
	}
	if socket == "" {
		cancel()
		t.Fatal("headless discovery not published")
	}
	transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", socket)
	}}
	client := &http.Client{Transport: transport, Timeout: 10 * time.Second}
	get := func(path string, output any) int {
		t.Helper()
		resp, err := client.Get("http://ky" + path)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		if output != nil {
			if err := json.NewDecoder(resp.Body).Decode(output); err != nil {
				t.Fatal(err)
			}
		}
		return resp.StatusCode
	}
	post := func(path string, input, output any) int {
		t.Helper()
		b, err := json.Marshal(input)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := client.Post("http://ky"+path, "application/json", strings.NewReader(string(b)))
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		if output != nil {
			if err := json.NewDecoder(resp.Body).Decode(output); err != nil {
				t.Fatal(err)
			}
		}
		return resp.StatusCode
	}
	var state harness.MessageState
	if code := get("/v2/state", &state); code != 200 || state.Capabilities.ModelProtocol != "ky-model-v1" {
		t.Fatalf("state/capability: %d %+v", code, state.Capabilities)
	}
	target := state.Target
	message := harness.Command{Caller: "headless-test", ID: "first-" + target.Execution, Target: target, Kind: "message", Text: "first"}
	if code := post("/v1/commands", message, nil); code != 200 {
		t.Fatalf("first message: %d", code)
	}
	awaitModel(t, seen, "model-a")
	selectCommand := harness.SelectCommand{
		Caller: "headless-test", ID: "switch-" + target.Execution, Target: target,
		Provider: "", Model: "model-b",
		Expected: harness.ModelPair{Provider: state.Session.Provider, Model: state.Session.Model},
	}
	var receipt harness.SelectReceipt
	if code := post("/v2/model", selectCommand, &receipt); code != 200 || receipt.Decision != harness.SelectPending {
		t.Fatalf("select while engaged: %d %+v", code, receipt)
	}
	if code := get("/v2/state", &state); code != 200 || state.PendingSwitch == nil || state.PendingSwitch.Model != "model-b" {
		t.Fatalf("pending switch not visible: %d %+v", code, state.PendingSwitch)
	}
	close(release)
	deadline = time.Now().Add(10 * time.Second)
	for {
		// Decode into a fresh value: omitempty fields absent from the JSON must
		// not retain the previous poll's snapshot.
		var polled harness.MessageState
		code := get("/v2/state", &polled)
		state = polled
		if code == 200 && !state.Active && state.PendingSwitch == nil && state.Session.Model == "model-b" {
			break
		}
		if time.Now().After(deadline) {
			cancel()
			t.Fatalf("boundary application not observed: %+v", state.Session)
		}
		time.Sleep(5 * time.Millisecond)
	}
	followup := harness.Command{Caller: "headless-test", ID: "second-" + target.Execution, Target: target, Kind: "message", Text: "second"}
	if code := post("/v1/commands", followup, nil); code != 200 {
		t.Fatalf("second message: %d", code)
	}
	awaitModel(t, seen, "model-b")
	deadline = time.Now().Add(10 * time.Second)
	for state.Active && time.Now().Before(deadline) {
		get("/v2/state", &state)
		time.Sleep(5 * time.Millisecond)
	}
	var records []harness.Record
	if code := get("/v1/history", &records); code != 200 {
		t.Fatalf("history: %d", code)
	}
	var swaps []harness.ModelSwitch
	for _, record := range records {
		if record.Kind == "model_switch" {
			var swap harness.ModelSwitch
			if err := json.Unmarshal(record.Data, &swap); err != nil {
				t.Fatal(err)
			}
			swaps = append(swaps, swap)
		}
	}
	if len(swaps) != 2 || swaps[0].Phase != "pending" || swaps[1].Phase != "applied" || swaps[1].Reason != "native_command" {
		t.Fatalf("switch evidence: %+v", swaps)
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("headless shutdown hung")
	}
}

func TestHeadlessRequiresNativeAPIAndOfflineHelpDoesNot(t *testing.T) {
	runtime := t.TempDir()
	if err := os.WriteFile(filepath.Join(runtime, "ky"), []byte("not a directory"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("XDG_RUNTIME_DIR", runtime)
	t.Setenv("KY_API_KEY", "test-only-secret") // the embedded default names this key source
	spec := application.Spec{Assets: asset.Options{ConfigHome: t.TempDir()}, Stdout: io.Discard, Stderr: io.Discard}
	args := []string{"--headless", "--ephemeral", "--base-url", "https://provider.invalid", "--model", "fixture"}
	if err := lean.Run(context.Background(), args, spec, noInput{}); err == nil || !strings.Contains(err.Error(), "native API required") {
		t.Fatalf("unreachable headless owner admitted: %v", err)
	}
	if err := lean.Run(context.Background(), []string{"--headless", "--help"}, spec, noInput{}); err != nil {
		t.Fatal(err)
	}
}

func TestInlineRunRecordsLeanRegistryEntry(t *testing.T) {
	state := t.TempDir()
	t.Setenv("XDG_STATE_HOME", state)
	t.Setenv("XDG_RUNTIME_DIR", t.TempDir())
	for _, key := range []string{"KY_PROVIDER", "KY_BASE_URL", "KY_MODEL", "KY_MESSAGING_PORT"} {
		t.Setenv(key, "")
	}
	spec := application.Spec{Assets: asset.Options{ConfigHome: t.TempDir()}, Stdout: io.Discard, Stderr: io.Discard}
	args := []string{"--ephemeral", "--plain", "--base-url", "https://provider.invalid", "--model", "fixture", "--key-env", ""}
	if err := lean.Run(context.Background(), args, spec, strings.NewReader("")); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(state, asset.ReservedName, "ky.json"))
	if err != nil {
		t.Fatal(err)
	}
	var entry struct {
		Application string
		Binaries    []struct{ Path, Frontend string }
	}
	if err := json.Unmarshal(b, &entry); err != nil {
		t.Fatal(err)
	}
	executable, err := filepath.Abs(os.Args[0])
	if err != nil {
		t.Fatal(err)
	}
	if entry.Application != "ky" || len(entry.Binaries) != 1 || entry.Binaries[0].Path != executable || entry.Binaries[0].Frontend != "lean" {
		t.Fatalf("entry = %s", b)
	}
}
