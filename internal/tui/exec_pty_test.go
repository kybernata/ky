package tui

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"
	"github.com/creack/pty"
	"github.com/kybernata/ky/internal/harness"
)

func TestRunApplicationBrandAndCancellation(t *testing.T) {
	if os.Getenv("KY_TUI_APPLICATION_TEST") == "1" {
		_, engine, _, _ := newFixtureModel(t)
		engine.TerminalStatus = true
		if _, err := engine.SetTitle(harness.TitleCommand{Caller: "fixture", ID: "name", Target: engine.Target, Title: "Renamed fixture session", ExpectedRevision: engine.State().Session.Title.Revision}); err != nil {
			t.Fatal(err)
		}
		engine.Prompt = func(context.Context, string) (string, error) { return "", errors.New("fixture composition failure") }
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		work := time.AfterFunc(300*time.Millisecond, func() {
			_, _ = engine.Execute(harness.Command{Caller: "fixture", ID: "fast", Target: engine.Target, Kind: "message", Text: "not sent to a provider"})
		})
		defer work.Stop()
		timer := time.AfterFunc(2*time.Second, cancel)
		defer timer.Stop()
		err := RunApplication(ctx, engine, "Example App")
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected caller cancellation, got %v", err)
		}
		return
	}
	ft := startFakeTerminal(t)
	close(ft.gate)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	// This child runs RunApplication directly on a fixture engine, so it never
	// reaches harness.Listen and publishes no discovery pair. It is still given a
	// private XDG_RUNTIME_DIR: a later change that routed it through application
	// assembly would otherwise leak a pair into the developer's directory.
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestRunApplicationBrandAndCancellation$")
	cmd.Env = append(os.Environ(), "KY_TUI_APPLICATION_TEST=1", "TERM=xterm-256color", "XDG_RUNTIME_DIR="+privateRuntimeDir(t))
	cmd.Stdin, cmd.Stdout, cmd.Stderr = ft.slave, ft.slave, ft.slave
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill() })
	waitForScreen(t, ft, "Message Example App…", 5*time.Second)
	if err := cmd.Wait(); err != nil {
		t.Fatalf("foreground application failed to exit on cancellation: %v\n%s", err, ft.screen())
	}
	deadline := time.Now().Add(time.Second)
	for !strings.Contains(ft.output(), "\x1b]7501;state=clear\x1b\\") && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	raw := ft.output()
	reports := regexp.MustCompile("\x1b\\]7501;state=([a-z]+)(?::app=ky:title=[A-Za-z0-9+/=]*)?\x1b\\\\").FindAllStringSubmatch(raw, -1)
	var states []string
	for _, report := range reports {
		states = append(states, report[1])
	}
	if strings.Count(raw, "\x1b]7501;") != len(reports) || strings.Join(states, ",") != "idle,working,error,clear" {
		t.Fatalf("missing, reordered or interleaved OSC reports: %q in %q", states, raw)
	}
	if !strings.Contains(raw, ":app=ky:title=RXhhbXBsZSBBcHA=\x1b\\") {
		t.Fatal("branded status title missing or not encoded")
	}
	// The rename reaches the window title on a real terminal, which is what a
	// tab, pane or window menu reads. Whether the footer can hold the title
	// depends on the fixture path's width, which follows TMPDIR, so the
	// unit-level TestNativeTitleLeadsFooterAndWindow pins the footer instead.
	if !strings.Contains(raw, "\x1b]2;Renamed fixture session\x07") {
		t.Fatalf("native title never reached the terminal window title: %q", raw)
	}
	// The terminal's own title is saved before the program starts and
	// restored after Bubble Tea clears the one it set.
	push, cleared, pop := strings.Index(raw, "\x1b[22;0t"), strings.LastIndex(raw, "\x1b]2;\x07"), strings.LastIndex(raw, "\x1b[23;0t")
	if push < 0 || cleared < push || pop < cleared {
		t.Fatalf("terminal title was not saved, cleared and restored in order (push %d, clear %d, pop %d): %q", push, cleared, pop, raw)
	}
}

// buildKy compiles the real ky binary once per test run.
func buildKy(t *testing.T) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "ky")
	cmd := exec.Command("go", "build", "-o", bin, "github.com/kybernata/ky/cmd/ky")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}
	return bin
}

// fakeTerminal records everything the child writes and answers terminal
// queries the way a real terminal would. It can inject input at chosen
// moments, fragment its replies (including splitting an ST terminator),
// answer with invalid specs, or stay silent entirely.
type fakeTerminal struct {
	master *os.File
	slave  *os.File

	mu       sync.Mutex
	out      []byte
	sent     map[string]int
	noReply  bool
	badReply bool
	fragment bool
	splitST  bool
	// gate blocks reply writes until closed, letting the test inject input
	// while a query is provably still unanswered.
	gate chan struct{}
	// storeDir holds the child's durable history so tests can verify the
	// exact submitted content instead of guessing from terminal output.
	storeDir string
	// runtimeDir is the child's whole XDG_RUNTIME_DIR, so its discovery
	// directory (<runtimeDir>/ky) holds only this test's own descriptors and
	// sockets.
	runtimeDir string
	// exited closes when launch's single reaper has collected the child, and
	// exitErr is what that Wait returned. exec.Cmd allows one Wait, so tests
	// read the outcome through waitExit and never call cmd.Wait themselves.
	exited  chan struct{}
	exitErr error
}

type termOpt func(*fakeTerminal)

func withNoReply() termOpt  { return func(ft *fakeTerminal) { ft.noReply = true } }
func withBadReply() termOpt { return func(ft *fakeTerminal) { ft.badReply = true } }
func withFragment() termOpt { return func(ft *fakeTerminal) { ft.fragment = true } }
func withSplitST() termOpt  { return func(ft *fakeTerminal) { ft.splitST = true } }

func startFakeTerminal(t *testing.T, opts ...termOpt) *fakeTerminal {
	t.Helper()
	master, slave, err := pty.Open()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = master.Close(); _ = slave.Close() })
	if err := pty.Setsize(slave, &pty.Winsize{Rows: 24, Cols: 100}); err != nil {
		t.Fatal(err)
	}
	ft := &fakeTerminal{master: master, slave: slave, sent: map[string]int{}, gate: make(chan struct{}), storeDir: t.TempDir(), runtimeDir: privateRuntimeDir(t)}
	for _, o := range opts {
		o(ft)
	}
	go ft.pump()
	return ft
}

var termQueries = []struct {
	pattern string
	reply   string
	bad     string
}{
	{"]10;?", "\x1b]10;rgb:ffff/0000/8080\x1b\\", "\x1b]10;bogus\x1b\\"},
	{"]11;?", "\x1b]11;rgb:0000/0000/0000\x1b\\", "\x1b]11;bogus\x1b\\"},
	{"[6n", "\x1b[1;1R", ""},
}

// pump drains the master side, records output, and answers each query once.
// OSC replies are always written before cursor replies so the order the
// child sees is deterministic.
func (ft *fakeTerminal) pump() {
	buf := make([]byte, 4096)
	for {
		n, err := ft.master.Read(buf)
		if err != nil {
			return
		}
		ft.mu.Lock()
		ft.out = append(ft.out, buf[:n]...)
		var osc, csi []string
		for _, q := range termQueries {
			for bytes.Count(ft.out, []byte(q.pattern)) > ft.sent[q.pattern] {
				ft.sent[q.pattern]++
				reply := q.reply
				if ft.badReply && q.bad != "" {
					reply = q.bad
				}
				if strings.HasPrefix(reply, "\x1b]") {
					osc = append(osc, reply)
				} else {
					csi = append(csi, reply)
				}
			}
		}
		ft.mu.Unlock()
		for _, r := range append(osc, csi...) {
			if ft.noReply {
				continue
			}
			<-ft.gate
			switch {
			case ft.splitST && strings.HasSuffix(r, "\x1b\\"):
				// Deliver the reply in two writes split between the ST
				// terminator's ESC and backslash, 25ms apart — inside the
				// parser's escape timeout but across a read boundary.
				_, _ = ft.master.Write([]byte(r[:len(r)-1]))
				time.Sleep(25 * time.Millisecond)
				_, _ = ft.master.Write([]byte(r[len(r)-1:]))
			case ft.fragment:
				// Split the reply so the parser must reassemble it across
				// reads, and keep each gap far inside the reader's escape
				// timeout (ultraviolet.DefaultEscTimeout, 50ms): a reader that
				// waits longer flushes the partial sequence, which both drops
				// the reply and leaks its payload into the composer as typed
				// text. Sleeps are minimums, so a loaded or race-instrumented
				// machine stretches them; a quarter of the timeout with a
				// handful of chunks keeps that margin. A chunk never ends on
				// the ESC of an ST terminator.
				for i := 0; i < len(r); {
					end := min(i+8, len(r))
					if end < len(r) && r[end-1] == 0x1b && r[end] == '\\' {
						end++
					}
					_, _ = ft.master.Write([]byte(r[i:end]))
					i = end
					time.Sleep(12 * time.Millisecond)
				}
			default:
				_, _ = ft.master.Write([]byte(r))
			}
		}
	}
}

func (ft *fakeTerminal) output() string {
	ft.mu.Lock()
	defer ft.mu.Unlock()
	return string(ft.out)
}

// screen returns the recorded output with ANSI sequences stripped; the v2
// renderer splits text across diff frames, so matching happens on the
// concatenated visible text rather than the raw byte stream.
func (ft *fakeTerminal) screen() string {
	return ansi.Strip(ft.output())
}

// privateRuntimeDir is a whole XDG_RUNTIME_DIR for one test's children. Its mode
// stays private because Listen refuses a discovery directory that grants group or
// other access, and its name is terse because a Unix socket path is a short kernel
// address that a descriptive test directory can overflow.
func privateRuntimeDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "kyrt-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

// launch starts the built ky binary on the slave side of the PTY with a
// disposable durable store. The child environment is sanitized of color
// overrides inherited from the developer's shell so profile detection is
// deterministic; the parent's own preferences are untouched.
func (ft *fakeTerminal) launch(t *testing.T, bin string, env ...string) *exec.Cmd {
	t.Helper()
	cmd := exec.Command(bin, "--store", ft.storeDir)
	envMap := map[string]string{}
	for _, kv := range os.Environ() {
		if i := strings.IndexByte(kv, '='); i > 0 {
			envMap[kv[:i]] = kv[i+1:]
		}
	}
	for k, v := range map[string]string{
		"TERM":        "xterm-256color",
		"COLORTERM":   "truecolor",
		"KY_BASE_URL": "http://127.0.0.1:1/v1",
		"KY_MODEL":    "test-model",
		"HOME":        t.TempDir(),
		// An owner publishes one descriptor and one socket where
		// XDG_RUNTIME_DIR points, and only its own process can remove them.
		// Without this, every child that is stopped before it can close adds a
		// permanent pair to the developer's discovery directory.
		"XDG_RUNTIME_DIR": ft.runtimeDir,
	} {
		envMap[k] = v
	}
	// Color-suppression variables must not leak in from the invoking
	// environment: the fixture decides the terminal's capabilities.
	for _, k := range []string{"NO_COLOR", "CLICOLOR", "CLICOLOR_FORCE"} {
		delete(envMap, k)
	}
	for _, kv := range env {
		if i := strings.IndexByte(kv, '='); i > 0 {
			envMap[kv[:i]] = kv[i+1:]
		} else {
			delete(envMap, kv)
		}
	}
	cmd.Env = nil
	for k, v := range envMap {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	cmd.Stdin = ft.slave
	cmd.Stdout = ft.slave
	cmd.Stderr = ft.slave
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	ft.exited = make(chan struct{})
	go func() {
		ft.exitErr = cmd.Wait()
		close(ft.exited)
	}()
	t.Cleanup(func() { stopOwner(t, cmd, ft.exited) })
	return cmd
}

// waitExit reports whether the launched child exited within the bound and, if
// it did, what its Wait returned.
func (ft *fakeTerminal) waitExit(within time.Duration) (bool, error) {
	select {
	case <-ft.exited:
		return true, ft.exitErr
	case <-time.After(within):
		return false, nil
	}
}

// stopOwner ends a launched owner the way a closing terminal or pane does:
// SIGTERM first, so the owner runs its own cleanup and removes its descriptor and
// socket, and SIGKILL only for a child that ignored the request - which is itself
// a failure, because a foreground owner must stop when asked. A child that has
// already exited is left alone. exited comes from launch's own reaper, so this
// never starts a second Wait.
func stopOwner(t *testing.T, cmd *exec.Cmd, exited <-chan struct{}) {
	t.Helper()
	select {
	case <-exited:
		return
	default:
	}
	// Signal refuses a process its reaper has already collected, so a child
	// that exits between the check above and this call is never mistaken for
	// whatever process later reuses its ID.
	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		<-exited
		return
	}
	select {
	case <-exited:
		return
	case <-time.After(ownerShutdown):
	}
	t.Errorf("ky child pid %d ignored SIGTERM for %v; a terminated owner must remove its discovery pair", cmd.Process.Pid, ownerShutdown)
	_ = cmd.Process.Kill()
	select {
	case <-exited:
	case <-time.After(ownerShutdown):
		t.Errorf("ky child pid %d survived SIGKILL", cmd.Process.Pid)
	}
}

// ownerShutdown bounds how long a stopped owner has to unwind. An owner that
// needs longer is treated as hung, so a leaked child cannot stall the suite.
const ownerShutdown = 10 * time.Second

func waitForScreen(t *testing.T, ft *fakeTerminal, want string, within time.Duration) {
	t.Helper()
	deadline := time.Now().Add(within)
	for time.Now().Before(deadline) {
		if strings.Contains(ft.screen(), want) {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	tail := ft.screen()
	if len(tail) > 800 {
		tail = tail[len(tail)-800:]
	}
	t.Fatalf("timed out waiting for %q in output; tail: %q", want, tail)
}

// waitForAnyQuery returns once the first OSC color query appears; Bubble
// Tea may write the foreground and background queries in either order.
func waitForAnyQuery(t *testing.T, ft *fakeTerminal, within time.Duration) {
	t.Helper()
	deadline := time.Now().Add(within)
	for time.Now().Before(deadline) {
		out := ft.output()
		if strings.Contains(out, "]10;?") || strings.Contains(out, "]11;?") {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for color query")
}

// typeAndSubmit sends the draft text, submits it with Enter, and waits for
// the submitted user message to be recorded in the durable store — proof
// the complete draft reached the engine rather than the terminal echo.
// want is the exact content expected in history, which may differ from the
// just-typed text when earlier input is already in the draft.
func typeAndSubmit(t *testing.T, ft *fakeTerminal, bin, text, want string) {
	t.Helper()
	_, _ = ft.master.Write([]byte(text))
	time.Sleep(150 * time.Millisecond)
	_, _ = ft.master.Write([]byte("\r"))
	waitForSubmitted(t, bin, ft.storeDir, want, 10*time.Second)
}

// submittedUserTexts reads back the exact user messages the child recorded,
// using the product's own --list/--history commands against its store.
func submittedUserTexts(t *testing.T, bin, storeDir string) []string {
	t.Helper()
	listOut, err := exec.Command(bin, "--store", storeDir, "--list").Output()
	if err != nil {
		t.Fatalf("ky --list: %v", err)
	}
	var sessions []struct {
		ID string `json:"conversation_id"`
	}
	if err := json.Unmarshal(listOut, &sessions); err != nil {
		t.Fatalf("ky --list output: %v\n%s", err, listOut)
	}
	var texts []string
	for _, s := range sessions {
		histOut, err := exec.Command(bin, "--store", storeDir, "--history", s.ID).Output()
		if err != nil {
			t.Fatalf("ky --history %s: %v", s.ID, err)
		}
		var records []struct {
			Kind string          `json:"kind"`
			Data json.RawMessage `json:"data"`
		}
		if err := json.Unmarshal(histOut, &records); err != nil {
			t.Fatalf("ky --history output: %v\n%s", err, histOut)
		}
		for _, r := range records {
			if r.Kind != "message" {
				continue
			}
			var m struct {
				Role    string `json:"role"`
				Content string `json:"content"`
			}
			if err := json.Unmarshal(r.Data, &m); err == nil && m.Role == "user" {
				texts = append(texts, m.Content)
			}
		}
	}
	return texts
}

// waitForSubmitted polls the durable store until a user message with the
// exact expected content is recorded.
func waitForSubmitted(t *testing.T, bin, storeDir, want string, within time.Duration) {
	t.Helper()
	deadline := time.Now().Add(within)
	for time.Now().Before(deadline) {
		for _, got := range submittedUserTexts(t, bin, storeDir) {
			if got == want {
				return
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for submitted %q; recorded: %q", want, submittedUserTexts(t, bin, storeDir))
}

// TestExecutableTerminationRemovesNativePair runs the real ky binary in a PTY,
// waits until it has published its discovery pair, then stops it with each signal
// that used to kill an owner where it stood: SIGTERM from a supervisor and SIGHUP
// from a closed terminal window or pane. Both must leave neither descriptor nor
// socket behind, because anything left in the shared directory can never be
// removed by the process that owned it.
func TestExecutableTerminationRemovesNativePair(t *testing.T) {
	bin := buildKy(t)
	for _, tc := range []struct {
		name string
		sig  syscall.Signal
	}{
		{"SIGTERM", syscall.SIGTERM},
		{"SIGHUP", syscall.SIGHUP},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ft := startFakeTerminal(t)
			cmd := ft.launch(t, bin)
			close(ft.gate)
			waitForScreen(t, ft, "test-model", 15*time.Second)
			waitForDiscoveryPair(t, ft)

			if err := cmd.Process.Signal(tc.sig); err != nil {
				t.Fatalf("%s: %v", tc.name, err)
			}
			exited, err := ft.waitExit(ownerShutdown)
			if !exited {
				t.Fatalf("ky did not stop on %s within %v", tc.name, ownerShutdown)
			}
			if err != nil {
				t.Fatalf("ky did not stop cleanly on %s: %v\nscreen: %s", tc.name, err, ft.screen())
			}

			// The child's whole discovery directory must be empty: its own
			// descriptor and socket are gone, and nothing else was published here.
			if leftovers := listDir(t, ft); len(leftovers) != 0 {
				t.Fatalf("%s left %v behind in the discovery directory", tc.name, leftovers)
			}
		})
	}
}

// TestExecutableHangupRemovesNativePair closes the terminal itself rather than
// signalling the child: the kernel hangs up the PTY and sends SIGHUP, and every
// later write to the terminal fails. The owner must still remove its pair, and a
// stop it was asked for must not exit as a failure because its farewell notice
// had nowhere to go.
func TestExecutableHangupRemovesNativePair(t *testing.T) {
	bin := buildKy(t)
	ft := startFakeTerminal(t)
	ft.launch(t, bin)
	close(ft.gate)
	waitForScreen(t, ft, "test-model", 15*time.Second)
	waitForDiscoveryPair(t, ft)

	if err := ft.master.Close(); err != nil {
		t.Fatalf("close the terminal: %v", err)
	}
	// The pump may hold the blocking master in a read, and the descriptor stays
	// open until that read returns. One byte through the slave ends the read, so
	// the close lands and the kernel hangs up the PTY.
	_, _ = ft.slave.Write([]byte{' '})
	exited, err := ft.waitExit(ownerShutdown)
	if !exited {
		t.Fatalf("ky did not stop on hangup within %v", ownerShutdown)
	}
	if err != nil {
		t.Fatalf("ky did not stop cleanly on hangup: %v", err)
	}
	if leftovers := listDir(t, ft); len(leftovers) != 0 {
		t.Fatalf("hangup left %v behind in the discovery directory", leftovers)
	}
}

// waitForDiscoveryPair blocks until the launched owner has published its
// descriptor, which only happens after its socket is already listening.
func waitForDiscoveryPair(t *testing.T, ft *fakeTerminal) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		if len(listDir(t, ft)) >= 2 {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("ky never published a discovery pair in %s: %v", filepath.Join(ft.runtimeDir, "ky"), listDir(t, ft))
}

func listDir(t *testing.T, ft *fakeTerminal) []string {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(ft.runtimeDir, "ky"))
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		t.Fatalf("read the child's discovery directory: %v", err)
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	return names
}

// TestExecutableTerminalIO runs the real ky binary in a PTY and verifies
// that Bubble Tea owns the input stream: keystrokes typed while color
// queries are in flight survive startup, replies arrive as framework
// messages, and missing, invalid, fragmented or non-truecolor replies never
// block editing or leak protocol bytes into the draft. Submitted content is
// verified against the durable history store, not terminal output.
func TestExecutableTerminalIO(t *testing.T) {
	bin := buildKy(t)

	t.Run("delayed replies", func(t *testing.T) {
		ft := startFakeTerminal(t)
		ft.launch(t, bin)

		// Inject EARLY the moment the first color query appears, and only
		// then release the fake terminal's replies — so EARLY provably
		// lands while the query is still unanswered.
		waitForAnyQuery(t, ft, 10*time.Second)
		_, _ = ft.master.Write([]byte("EARLY"))
		close(ft.gate)

		// Wait for the composer footer, then type LATE.
		waitForScreen(t, ft, "test-model", 15*time.Second)
		typeAndSubmit(t, ft, bin, "LATE", "EARLYLATE")

		// The framework issues each color query exactly once.
		out := ft.output()
		if !strings.Contains(out, "\x1b]7501;state=idle:app=ky:") {
			t.Fatal("foreground executable did not report OSC status by default")
		}
		if got := strings.Count(out, "]10;?"); got != 1 {
			t.Fatalf("OSC 10 queries = %d, want 1", got)
		}
		if got := strings.Count(out, "]11;?"); got != 1 {
			t.Fatalf("OSC 11 queries = %d, want 1", got)
		}
		// Truecolor profile plus both replies produced the 60/40 blend.
		if !strings.Contains(out, "38;2;153;0;77") {
			t.Fatal("truecolor secondary blend missing from output")
		}
	})

	t.Run("no replies", func(t *testing.T) {
		ft := startFakeTerminal(t, withNoReply())
		ft.launch(t, bin)

		// Input typed while the unanswered query scans must still survive,
		// and startup must stay bounded.
		waitForAnyQuery(t, ft, 10*time.Second)
		_, _ = ft.master.Write([]byte("EARLY"))

		waitForScreen(t, ft, "test-model", 30*time.Second)
		typeAndSubmit(t, ft, bin, "LATE", "EARLYLATE")

		// No replies means the ANSI faint fallback stays.
		if !strings.Contains(ft.output(), "\x1b[2m") {
			t.Fatal("faint fallback missing without color replies")
		}
		if strings.Contains(ft.output(), "38;2;153") {
			t.Fatal("blend applied without color replies")
		}
	})

	t.Run("invalid replies", func(t *testing.T) {
		ft := startFakeTerminal(t, withBadReply())
		ft.launch(t, bin)

		waitForAnyQuery(t, ft, 10*time.Second)
		close(ft.gate)
		waitForScreen(t, ft, "test-model", 15*time.Second)
		typeAndSubmit(t, ft, bin, "EARLYLATE", "EARLYLATE")

		// Unparseable replies produce no usable color: faint fallback.
		if strings.Contains(ft.output(), "38;2;153") {
			t.Fatal("blend applied from invalid replies")
		}
	})

	t.Run("fragmented replies", func(t *testing.T) {
		ft := startFakeTerminal(t, withFragment())
		ft.launch(t, bin)

		waitForAnyQuery(t, ft, 10*time.Second)
		_, _ = ft.master.Write([]byte("EARLY"))
		close(ft.gate)
		waitForScreen(t, ft, "test-model", 15*time.Second)
		typeAndSubmit(t, ft, bin, "LATE", "EARLYLATE")

		// The split OSC sequences still reassembled into real colors.
		if !strings.Contains(ft.output(), "38;2;153;0;77") {
			t.Fatal("fragmented replies did not produce the blend")
		}
	})

	t.Run("split ST terminator", func(t *testing.T) {
		// Known upstream limitation: ultraviolet's OSC parser treats a
		// trailing ESC as an already-terminated sequence, so a read
		// boundary between the ST terminator's ESC and backslash drops
		// the reply and leaks the backslash as a keypress. Reproduced
		// end-to-end: the durable history records EARLY followed by two
		// stray backslashes and LATE. charmbracelet/ultraviolet fixes this
		// in PR #201 (unmerged at the pinned release); unskip once the
		// dependency carries that fix.
		t.Skip("charmbracelet/ultraviolet#200: ST split across reads drops OSC replies")
		ft := startFakeTerminal(t, withSplitST())
		ft.launch(t, bin)

		// Each OSC reply arrives in two writes split between the ST
		// terminator's ESC and backslash. The reply must still parse and
		// no stray backslash may reach the draft.
		waitForAnyQuery(t, ft, 10*time.Second)
		_, _ = ft.master.Write([]byte("EARLY"))
		close(ft.gate)
		waitForScreen(t, ft, "test-model", 15*time.Second)
		typeAndSubmit(t, ft, bin, "LATE", "EARLYLATE")

		if !strings.Contains(ft.output(), "38;2;153;0;77") {
			t.Fatal("split-ST replies did not produce the blend")
		}
	})

	t.Run("non-truecolor", func(t *testing.T) {
		ft := startFakeTerminal(t)
		// xterm-256color without COLORTERM detects ANSI256, not truecolor.
		ft.launch(t, bin, "COLORTERM")

		waitForAnyQuery(t, ft, 10*time.Second)
		close(ft.gate)
		waitForScreen(t, ft, "test-model", 15*time.Second)
		typeAndSubmit(t, ft, bin, "EARLYLATE", "EARLYLATE")

		if strings.Contains(ft.output(), "38;2;153") {
			t.Fatal("blend applied on a non-truecolor profile")
		}
	})

	t.Run("controls and clean exit", func(t *testing.T) {
		ft := startFakeTerminal(t)
		ft.launch(t, bin)
		close(ft.gate)
		waitForScreen(t, ft, "test-model", 15*time.Second)

		// Ordinary typing, Alt+Enter newline, bracketed paste with a
		// newline, arrow keys, and a standalone Escape that must not merge
		// with the following keystrokes.
		_, _ = ft.master.Write([]byte("AB"))
		time.Sleep(120 * time.Millisecond)
		_, _ = ft.master.Write([]byte("\x1b\r")) // alt+enter
		time.Sleep(120 * time.Millisecond)
		_, _ = ft.master.Write([]byte("CD"))
		time.Sleep(120 * time.Millisecond)
		// The observed WSL/Herdr Ctrl+J encodings and distinguishable Shift+Enter
		// must all insert newlines, never submit a partial draft.
		_, _ = ft.master.Write([]byte("\nJI\x1b[27;5;106~XM\x1b[106;5uKU\x1b[13;2uSE\x1b[27;2;13~XS"))
		_, _ = ft.master.Write([]byte("\x1b[200~EF\nGH\x1b[201~"))
		time.Sleep(200 * time.Millisecond)
		_, _ = ft.master.Write([]byte("\x1b[D\x1b[C")) // left, right
		time.Sleep(120 * time.Millisecond)
		_, _ = ft.master.Write([]byte{0x1b}) // standalone escape
		time.Sleep(300 * time.Millisecond)
		_, _ = ft.master.Write([]byte("ZZ"))
		time.Sleep(150 * time.Millisecond)
		_, _ = ft.master.Write([]byte("\r")) // submit

		// The multiline draft must reach history byte-for-byte: pasted
		// newlines stayed text, the escape did not eat ZZ, and arrows
		// changed nothing.
		waitForSubmitted(t, bin, ft.storeDir, "AB\nCD\nJI\nXM\nKU\nSE\nXSEF\nGHZZ", 10*time.Second)

		// Ctrl+Q quits cleanly and restores the terminal.
		_, _ = ft.master.Write([]byte{0x11})
		exited, err := ft.waitExit(10 * time.Second)
		if !exited {
			t.Fatal("ky did not exit on ctrl+q")
		}
		if err != nil {
			t.Fatalf("ky exited with error: %v", err)
		}
	})

	// Copy uses Bubble Tea's supported OSC 52 transport: pressing 'c' in
	// history focus on the submitted message must emit the clipboard
	// sequence carrying the exact source payload. Whether a real terminal
	// applies it to the system clipboard is outside this fixture's scope —
	// the assertion covers the emitted request only.
	t.Run("copy sends OSC 52", func(t *testing.T) {
		ft := startFakeTerminal(t)
		ft.launch(t, bin)
		close(ft.gate)
		waitForScreen(t, ft, "test-model", 15*time.Second)

		payload := "clipboard **me** → 🦊"
		typeAndSubmit(t, ft, bin, payload, payload)
		// Exercise the real decoder with unbuttoned SGR motion, then click
		// the revealed gutter. This is injected PTY input, not proof that
		// every terminal/multiplexer forwards motion reports.
		time.Sleep(400 * time.Millisecond)
		if !strings.Contains(ft.output(), "\x1b[?1003h") {
			t.Fatal("terminal did not enable all-motion tracking")
		}
		_, _ = ft.master.Write([]byte("\x1b[<35;2;1M"))
		waitForScreen(t, ft, "copy", 5*time.Second)
		_, _ = ft.master.Write([]byte("\x1b[<0;99;1M\x1b[<0;99;1m"))
		want := "\x1b]52;c;" + base64.StdEncoding.EncodeToString([]byte(payload)) + "\x07"
		// Keyboard copying must emit a second independent request.
		_, _ = ft.master.Write([]byte("\t"))
		time.Sleep(300 * time.Millisecond)
		_, _ = ft.master.Write([]byte("c"))

		deadline := time.Now().Add(10 * time.Second)
		for time.Now().Before(deadline) {
			if strings.Count(ft.output(), want) >= 2 {
				return
			}
			time.Sleep(50 * time.Millisecond)
		}
		t.Fatalf("no OSC 52 clipboard request for %q; output tail: %q", payload, ft.output())
	})
}
