package extension_test

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kybernata/ky/application"
	"github.com/kybernata/ky/config"
	"github.com/kybernata/ky/internal/extension"
)

// A separate OS process speaks the documented wire protocol without importing
// the binding's codec or wire types. Its output file is test-owned evidence.
func TestObserverProcess(_ *testing.T) {
	mode := os.Getenv("KY_OBSERVER_FIXTURE")
	if mode == "" {
		return
	}
	f, err := os.Create(os.Getenv("KY_OBSERVER_CAPTURE"))
	if err != nil {
		os.Exit(3)
	}
	defer func() { _ = f.Close() }()
	fail := func(err error) {
		if err != nil {
			os.Exit(4)
		}
	}
	fail(json.NewEncoder(f).Encode(map[string]any{"pid": os.Getpid(), "cwd": mustCwd(), "literal": os.Getenv("LITERAL"), "reference": os.Getenv("REFERENCE"), "args": os.Args[1:]}))
	reader := bufio.NewReader(os.Stdin)
	line, err := reader.ReadBytes('\n')
	fail(err)
	_, err = f.Write(line)
	fail(err)
	_, _ = fmt.Fprintln(os.Stderr, "fixture-secret-do-not-log")
	switch mode {
	case "version":
		_, _ = fmt.Fprintln(os.Stdout, `{"type":"initialized","protocol":"ky-extension-v999","subscriptions":["execution.state"]}`)
	case "capability":
		_, _ = fmt.Fprintln(os.Stdout, `{"type":"initialized","protocol":"ky-extension-v1","subscriptions":["input.transform"]}`)
	case "mcp":
		_, _ = fmt.Fprintln(os.Stdout, `{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":"2025-11-25","capabilities":{"tools":{}}}}`)
	case "malformed":
		_, _ = fmt.Fprintln(os.Stdout, `fixture-secret-do-not-log`)
	case "oversize":
		_, _ = fmt.Fprintln(os.Stdout, strings.Repeat("x", 128*1024))
	case "hang":
		_, _ = io.Copy(io.Discard, reader) // negotiation never completes
		os.Exit(0)
	default:
		_, _ = fmt.Fprintln(os.Stdout, `{"type":"initialized","protocol":"ky-extension-v1","subscriptions":["execution.state"]}`)
	}
	if mode == "immediate-detach" {
		_, _ = fmt.Fprintln(os.Stdout, `{"type":"detach"}`)
		_, _ = io.Copy(io.Discard, reader)
		os.Exit(0)
	}
	if mode == "blocked" {
		// Keep pipes open without reading. Host cancellation must unblock its
		// full-pipe write, not wait for a cooperative observer response.
		for {
			time.Sleep(time.Hour)
		}
	}
	for {
		line, err := reader.ReadBytes('\n')
		if err != nil {
			os.Exit(0)
		}
		_, err = f.Write(line)
		fail(err)
		switch mode {
		case "crash":
			os.Exit(9)
		case "disconnect":
			_ = os.Stdout.Close()
			_, _ = io.Copy(io.Discard, reader)
			os.Exit(0)
		case "detach":
			_, _ = fmt.Fprintln(os.Stdout, `{"type":"detach"}`)
			_, _ = io.Copy(io.Discard, reader)
			os.Exit(0)
		case "control":
			_, _ = fmt.Fprintln(os.Stdout, `{"type":"cancel","secret":"fixture-secret-do-not-log"}`)
		}
	}
}

func mustCwd() string {
	d, _ := os.Getwd()
	return d
}

type updateFeed struct {
	updates chan application.Update
	read    chan struct{}
}

func (f updateFeed) Next(ctx context.Context) (application.Update, error) {
	select {
	case <-ctx.Done():
		return application.Update{}, ctx.Err()
	case u := <-f.updates:
		if f.read != nil {
			f.read <- struct{}{}
		}
		return u, nil
	}
}

func registration(t *testing.T, mode string) (config.ExtensionConfig, string) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	capture := filepath.Join(t.TempDir(), "capture.jsonl")
	literal := func(s string) config.Environment { return config.Environment{Value: &s} }
	return config.ExtensionConfig{Enabled: true, Connection: &config.Connection{
		Transport: "stdio", Command: exe, Args: []string{"-test.run=^TestObserverProcess$", "--", "literal argument; not a shell"},
		Env: map[string]config.Environment{"KY_OBSERVER_FIXTURE": literal(mode), "KY_OBSERVER_CAPTURE": literal(capture)},
	}, Hooks: config.Hooks{Subscriptions: []string{"execution.state"}}, Options: map[string]any{"profile": "test-only"}}, capture
}

func runObserver(t *testing.T, entry config.ExtensionConfig, execution application.Execution, feed application.Feed) (context.CancelFunc, <-chan error) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	o, err := extension.Plugins(map[string]config.ExtensionConfig{"capture": entry})[0].Start(ctx, execution)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	exited := make(chan struct{})
	go func() {
		defer close(exited)
		done <- o.Run(ctx, feed)
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case <-exited:
		case <-time.After(4 * time.Second):
			t.Error("observer cleanup did not join")
		}
	})
	return cancel, done
}

func frames(t *testing.T, path string, count int) []map[string]any {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		data, _ := os.ReadFile(path)
		lines := strings.Split(strings.TrimSpace(string(data)), "\n")
		if len(lines) >= count {
			result := make([]map[string]any, 0, len(lines))
			for _, line := range lines {
				var frame map[string]any
				if json.Unmarshal([]byte(line), &frame) != nil {
					break // last file write may still be in progress
				}
				result = append(result, frame)
			}
			if len(result) >= count {
				return result
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("observer did not capture %d frames", count)
	return nil
}

func joined(t *testing.T, done <-chan error) error {
	t.Helper()
	select {
	case err := <-done:
		return err
	case <-time.After(4 * time.Second):
		t.Fatal("observer did not detach and join")
		return nil
	}
}

func TestExecutableSnapshotsAndGaps(t *testing.T) {
	entry, capture := registration(t, "capture")
	t.Setenv("EXTENSION_TEST_REFERENCE", "referenced-test-value")
	literal, reference := "literal-test-value", "EXTENSION_TEST_REFERENCE"
	entry.Connection.Env["LITERAL"] = config.Environment{Value: &literal}
	entry.Connection.Env["REFERENCE"] = config.Environment{FromEnv: &reference}
	execution := application.Execution{
		Application: "xy", Target: application.Target{Store: "store-A", Conversation: "conversation-B", Execution: "execution-C"}, Directory: t.TempDir(), Resumed: true,
		Resume: application.ResumePlan{Executable: "/bin/xy", Directory: "/workspace/D", Args: []string{"--resume", "conversation-B"}},
	}
	feed := updateFeed{updates: make(chan application.Update, 3)}
	feed.updates <- application.Update{Snapshot: &application.Snapshot{Execution: execution, Through: "cursor-17", State: application.StateView{Active: true, Phase: "writing", Held: true, Title: "asymmetric title", TitleRevision: "revision-3", Model: "model-E", Provider: "provider-F"}}}
	feed.updates <- application.Update{Gap: &application.Gap{After: "cursor-17"}}
	feed.updates <- application.Update{Snapshot: &application.Snapshot{Execution: execution, Through: "cursor-29", State: application.StateView{CompactionActive: true, HasLastError: true}}}
	cancel, done := runObserver(t, entry, execution, feed)
	got := frames(t, capture, 5)
	if got[0]["cwd"] != execution.Directory || got[0]["literal"] != literal || got[0]["reference"] != "referenced-test-value" {
		t.Fatalf("direct process context lost: %#v", got[0])
	}
	if args := got[0]["args"].([]any); args[len(args)-1] != "literal argument; not a shell" {
		t.Fatalf("arguments not literal: %#v", args)
	}
	if got[1]["protocol"] != "ky-extension-v1" || got[1]["options"].(map[string]any)["profile"] != "test-only" {
		t.Fatalf("initialization: %#v", got[1])
	}
	for _, frame := range got[2:] {
		if frame["type"] != "execution.state" || frame["target"].(map[string]any)["execution_id"] != "execution-C" {
			t.Fatalf("unqualified publication: %#v", frame)
		}
	}
	first := got[2]["snapshot"].(map[string]any)
	state := first["state"].(map[string]any)
	if first["through"] != "cursor-17" || state["active"] != true || state["compaction_active"] != false || state["phase"] != "writing" || state["held"] != true || state["has_last_error"] != false || state["title"] != "asymmetric title" || state["title_revision"] != "revision-3" || state["model"] != "model-E" || state["provider"] != "provider-F" {
		t.Fatalf("wrong metadata: %#v", first)
	}
	wireExecution := first["execution"].(map[string]any)
	if wireExecution["application"] != "xy" || wireExecution["resumed"] != true || wireExecution["resume"].(map[string]any)["executable"] != "/bin/xy" || wireExecution["target"].(map[string]any)["conversation_id"] != "conversation-B" {
		t.Fatalf("wrong execution facts: %#v", wireExecution)
	}
	if got[3]["snapshot"] != nil || got[3]["gap"].(map[string]any)["after"] != "cursor-17" || got[4]["snapshot"].(map[string]any)["through"] != "cursor-29" {
		t.Fatalf("gap/fresh recovery lost: %#v", got[3:])
	}
	cancel()
	if err := joined(t, done); !errors.Is(err, context.Canceled) {
		t.Fatalf("shutdown: %v", err)
	}
}

func TestUnavailableExecutablesAndUnsupportedHooks(t *testing.T) {
	for _, mode := range []string{"version", "capability", "mcp", "malformed", "oversize", "missing", "environment", "interceptor", "no-subscription"} {
		t.Run(mode, func(t *testing.T) {
			entry, capture := registration(t, mode)
			switch mode {
			case "missing":
				entry.Connection.Command = filepath.Join(t.TempDir(), "does-not-exist")
			case "environment":
				absent := "KY_EXTENSION_ABSENT_ENV_5729"
				entry.Connection.Env["KEY"] = config.Environment{FromEnv: &absent}
			case "interceptor":
				entry.Hooks.Interceptors = map[string]config.TransformHook{"input.transform": {}}
			case "no-subscription":
				entry.Hooks.Subscriptions = nil
			}
			_, done := runObserver(t, entry, application.Execution{Directory: t.TempDir()}, updateFeed{updates: make(chan application.Update)})
			if err := joined(t, done); err == nil || strings.Contains(err.Error(), "fixture-secret") {
				t.Fatalf("missing safe negotiation diagnostic: %v", err)
			}
			data, _ := os.ReadFile(capture)
			if strings.Contains(string(data), `"type":"execution.state"`) {
				t.Fatalf("sent state without agreed capability: %s", data)
			}
			if (mode == "missing" || mode == "environment" || mode == "interceptor" || mode == "no-subscription") && len(data) != 0 {
				t.Fatal("unavailable registration launched a child")
			}
		})
	}
	entry, _ := registration(t, "capture")
	entry.Enabled = false
	if plugins := extension.Plugins(map[string]config.ExtensionConfig{"disabled": entry}); len(plugins) != 0 {
		t.Fatalf("disabled registration got a worker: %#v", plugins)
	}
}

func TestCrashDisconnectDetachAndCancellation(t *testing.T) {
	for _, mode := range []string{"crash", "disconnect", "detach", "immediate-detach", "control", "blocked", "hang"} {
		t.Run(mode, func(t *testing.T) {
			entry, capture := registration(t, mode)
			feed := updateFeed{updates: make(chan application.Update, 1), read: make(chan struct{}, 1)}
			feed.updates <- application.Update{Snapshot: &application.Snapshot{State: application.StateView{Title: strings.Repeat("z", 1024*1024)}}}
			statuses := make(chan application.IntegrationStatus, 4)
			cancel, done := runObserver(t, entry, application.Execution{Directory: t.TempDir(), ReportStatus: func(s application.IntegrationStatus) { statuses <- s }}, feed)
			frames(t, capture, 2)
			switch mode {
			case "blocked":
				select {
				case <-feed.read:
				case <-time.After(4 * time.Second):
					t.Fatal("observer did not begin blocked write")
				}
				cancel()
			case "hang":
				cancel()
			}
			err := joined(t, done)
			if mode == "detach" || mode == "immediate-detach" {
				if err != nil {
					t.Fatalf("explicit detach failed: %v", err)
				}
			} else if err == nil {
				t.Fatal("lost observer reported success")
			}
			close(statuses)
			var last application.IntegrationStatus
			for s := range statuses {
				last = s
			}
			if last.Attached || ((mode == "detach" || mode == "immediate-detach") && last.ReasonCode != "detached") {
				t.Fatalf("stale attachment status: %#v", last)
			}
		})
	}
}

func TestNegotiationDeadline(t *testing.T) {
	entry, capture := registration(t, "hang")
	_, done := runObserver(t, entry, application.Execution{Directory: t.TempDir()}, updateFeed{updates: make(chan application.Update)})
	frames(t, capture, 2)
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "timed out") {
			t.Fatalf("negotiation did not fail with a bounded diagnostic: %v", err)
		}
	case <-time.After(14 * time.Second):
		t.Fatal("handshake deadline did not release the observer")
	}
}
