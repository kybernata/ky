package assembly

import (
	"bufio"
	"context"
	"encoding/json"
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
	"github.com/kybernata/ky/internal/harness"
)

func TestExecutableObservationProcess(_ *testing.T) {
	mode := os.Getenv("KY_EXTENSION_ASSEMBLY_FIXTURE")
	if mode == "" {
		return
	}
	reader := bufio.NewReader(os.Stdin)
	if _, err := reader.ReadBytes('\n'); err != nil {
		os.Exit(2)
	}
	if mode == "hang" {
		_, _ = io.Copy(io.Discard, reader)
		os.Exit(0)
	}
	_, _ = fmt.Fprintln(os.Stdout, `{"type":"initialized","protocol":"ky-extension-v1","subscriptions":["execution.state"]}`)
	f, err := os.Create(os.Getenv("KY_EXTENSION_CAPTURE"))
	if err != nil {
		os.Exit(3)
	}
	count := 0
	for {
		line, err := reader.ReadBytes('\n')
		if err != nil {
			_ = f.Close()
			os.Exit(0)
		}
		if _, err := f.Write(line); err != nil {
			os.Exit(4)
		}
		count++
		if mode == "slow" && count == 1 {
			for {
				if _, err := os.Stat(os.Getenv("KY_EXTENSION_GATE")); err == nil {
					break
				}
				time.Sleep(10 * time.Millisecond)
			}
		}
	}
}

func observerConfig(t *testing.T, mode string) (config.ExtensionConfig, string, string) {
	t.Helper()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	capture, gate := filepath.Join(t.TempDir(), "samples.jsonl"), filepath.Join(t.TempDir(), "resume")
	literal := func(s string) config.Environment { return config.Environment{Value: &s} }
	return config.ExtensionConfig{Enabled: true, Connection: &config.Connection{
		Transport: "stdio", Command: executable, Args: []string{"-test.run=^TestExecutableObservationProcess$"},
		Env: map[string]config.Environment{"KY_EXTENSION_ASSEMBLY_FIXTURE": literal(mode), "KY_EXTENSION_CAPTURE": literal(capture), "KY_EXTENSION_GATE": literal(gate)},
	}, Hooks: config.Hooks{Subscriptions: []string{"execution.state"}}}, capture, gate
}

// Decode independently of the binding's wire types. Incomplete last writes are
// ignored until the next poll, never treated as valid captured evidence.
func observerSamples(path string) []map[string]any {
	data, _ := os.ReadFile(path)
	var samples []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		var sample map[string]any
		if json.Unmarshal([]byte(line), &sample) != nil {
			break
		}
		samples = append(samples, sample)
	}
	return samples
}

func awaitObserver(ctx context.Context, path string, target harness.Target) error {
	for {
		for _, sample := range observerSamples(path) {
			qualified, _ := sample["target"].(map[string]any)
			if qualified["store_id"] == target.Store && qualified["conversation_id"] == target.Conversation && qualified["execution_id"] == target.Execution && sample["snapshot"] != nil {
				return nil
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(10 * time.Millisecond):
		}
	}
}

func TestExecutableObserverIsolationAndGapRecovery(t *testing.T) {
	store, err := harness.OpenStore(t.TempDir(), false)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	session, err := store.Create(t.TempDir(), "fixture")
	if err != nil {
		t.Fatal(err)
	}
	e, err := harness.NewEngine(store, harness.Provider{}, session)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = e.Close() }()
	setTitle := func(id, title string) {
		t.Helper()
		if _, err := e.SetTitle(harness.TitleCommand{Caller: "test", ID: id, Target: e.Target, Title: title, ExpectedRevision: e.State().Session.Title.Revision}); err != nil {
			t.Fatal(err)
		}
	}
	// Large metadata fills the OS pipe on the next publication, rather than
	// merely delaying an observer that can still buffer every small sample.
	setTitle("large", strings.Repeat("large-metadata-", 32*1024))
	slow, capture, gate := observerConfig(t, "slow")
	hanging, _, _ := observerConfig(t, "hang")
	sampled := make(chan struct{}, 16)
	plugins := append(extension.Plugins(map[string]config.ExtensionConfig{"slow": slow, "hanging": hanging}), application.Plugin{Name: "compiled", Start: func(context.Context, application.Execution) (application.Observer, error) {
		return application.Observer{Run: func(ctx context.Context, feed application.Feed) error {
			for {
				_, err := feed.Next(ctx)
				if err != nil {
					return err
				}
				select {
				case sampled <- struct{}{}:
				default:
				}
			}
		}}, nil
	}})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	start := time.Now()
	stop, err := startPlugins(ctx, e, application.Execution{Application: "ky", Target: application.Target{Store: e.Target.Store, Conversation: e.Target.Conversation, Execution: e.Target.Execution}, Directory: session.Directory}, plugins, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	if time.Since(start) > time.Second {
		t.Fatal("negotiation blocked owner startup")
	}
	if err := awaitObserver(ctx, capture, e.Target); err != nil {
		t.Fatal(err)
	}
	for range 6 {
		select {
		case <-sampled:
		case <-ctx.Done():
			t.Fatal("slow or unnegotiated executable blocked compiled observation")
		}
	}
	setTitle("fresh", "Fresh asymmetric title")
	if err := os.WriteFile(gate, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for {
		samples := observerSamples(capture)
		for i, sample := range samples {
			if gap, ok := sample["gap"].(map[string]any); ok && i > 0 && i+1 < len(samples) {
				before, _ := samples[i-1]["snapshot"].(map[string]any)
				fresh, _ := samples[i+1]["snapshot"].(map[string]any)
				state, _ := fresh["state"].(map[string]any)
				if gap["after"] != before["through"] || state["title"] != "Fresh asymmetric title" || fresh["through"] == before["through"] {
					t.Fatal("wire gap did not recover a fresh snapshot after the last publication")
				}
				return
			}
		}
		select {
		case <-ctx.Done():
			t.Fatal("slow observer never recovered with a qualified gap and fresh snapshot")
		case <-time.After(10 * time.Millisecond):
		}
	}
}
