package assembly

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/kybernata/ky/application"
	"github.com/kybernata/ky/asset"
	"github.com/kybernata/ky/config"
	"github.com/kybernata/ky/internal/extension"
	"github.com/kybernata/ky/internal/harness"
	"gopkg.in/yaml.v3"
)

// A real child implements the public protocol independently of host wire types.
// "late" withholds its response until the next invocation, not a timing guess.
func TestInputTransformProcess(_ *testing.T) {
	mode := os.Getenv("KY_TRANSFORM_FIXTURE")
	if mode == "" {
		return
	}
	log, err := os.OpenFile(os.Getenv("KY_TRANSFORM_CAPTURE"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		os.Exit(2)
	}
	defer func() { _ = log.Close() }()
	scanner := bufio.NewScanner(os.Stdin)
	encoder := json.NewEncoder(os.Stdout)
	var late map[string]any
	for scanner.Scan() {
		line := append([]byte(nil), scanner.Bytes()...)
		_, _ = log.Write(append(line, '\n'))
		var frame map[string]any
		if json.Unmarshal(line, &frame) != nil {
			os.Exit(3)
		}
		switch frame["type"] {
		case "initialize":
			_ = encoder.Encode(map[string]any{"type": "initialized", "protocol": "ky-extension-v1", "subscriptions": frame["subscriptions"], "interceptors": frame["interceptors"]})
		case "input.transform":
			text, _ := frame["text"].(string)
			response := map[string]any{"type": "input.transform.result", "target": frame["target"], "reference": frame["reference"], "invocation_id": frame["invocation_id"], "action": "unchanged"}
			replace := func(text string) { response["action"], response["text"] = "replace", text }
			if mode == "first" {
				switch text {
				case "seed":
					replace("z:seed")
				case "skill":
					replace("/skill:inspecting transformed task")
				case "slash":
					replace("/status")
				case "invalid":
					replace(" ")
				case "null":
					response["text"] = nil // Not the documented unchanged shape.
				case "crash":
					os.Exit(7)
				case "malformed":
					_, _ = fmt.Fprintln(os.Stdout, "fixture-secret-invalid-json")
					continue
				case "wrong-target":
					response["target"] = map[string]string{"store_id": "other", "conversation_id": "other", "execution_id": "other"}
				case "late", "cancel":
					replace("WRONG_LATE_INPUT")
					late = response
					continue
				}
			}
			if mode == "wrap" && strings.Contains(text, "seed") {
				replace("[" + text + "]")
			}
			if mode == "suffix" && strings.Contains(text, "seed") {
				replace(text + "!")
			}
			if late != nil {
				_ = encoder.Encode(late)
				late = nil
			}
			_ = encoder.Encode(response)
		}
	}
	os.Exit(0)
}

func transformConfig(t *testing.T, mode string, order int) (config.ExtensionConfig, string) {
	t.Helper()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	capture := filepath.Join(t.TempDir(), "transform.jsonl")
	literal := func(s string) config.Environment { return config.Environment{Value: &s} }
	timeout := 500
	return config.ExtensionConfig{Enabled: true, Connection: &config.Connection{Transport: "stdio", Command: executable, Args: []string{"-test.run=^TestInputTransformProcess$"}, Env: map[string]config.Environment{
		"KY_TRANSFORM_FIXTURE": literal(mode), "KY_TRANSFORM_CAPTURE": literal(capture),
	}}, Hooks: config.Hooks{Subscriptions: []string{"execution.state"}, Interceptors: map[string]config.TransformHook{"input.transform": {Order: order, TimeoutMS: &timeout}}}}, capture
}

func waitTransform(ctx context.Context, t *testing.T, e *harness.Engine) {
	t.Helper()
	for e.State().Active {
		select {
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-time.After(time.Millisecond):
		}
	}
}

func TestInputTransformAdmissionSkillsAndReopen(t *testing.T) {
	t.Setenv("XDG_RUNTIME_DIR", t.TempDir())
	configHome, directory, store := t.TempDir(), t.TempDir(), t.TempDir()
	skill := filepath.Join(directory, "inspecting")
	if err := os.Mkdir(skill, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(skill, "SKILL.md"), []byte("---\nname: inspecting\ndescription: A transform fixture\n---\nCAPTURED_SKILL_BODY\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	first, capture := transformConfig(t, "first", -10)
	wrap, _ := transformConfig(t, "wrap", 20)
	suffix, _ := transformConfig(t, "suffix", 20)
	configuration, err := yaml.Marshal(map[string]any{
		"extensions": map[string]any{"z-first": first, "a-wrap": wrap, "b-suffix": suffix},
		"skills":     map[string]any{"sources": map[string]any{"fixture": map[string]any{"path": skill}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(configHome, "ky"), 0o700); err != nil {
		t.Fatal(err)
	}
	configFile := filepath.Join(configHome, "ky", "config.yaml")
	if err := os.WriteFile(configFile, configuration, 0o600); err != nil {
		t.Fatal(err)
	}
	var observed []string
	client := &http.Client{Transport: herdrProvider(func(request *http.Request) (*http.Response, error) {
		var input struct {
			Messages []harness.Message `json:"messages"`
		}
		if err := json.NewDecoder(request.Body).Decode(&input); err != nil {
			return nil, err
		}
		last := input.Messages[len(input.Messages)-1].Content
		observed = append(observed, last)
		if len(observed) == 6 {
			all, _ := json.Marshal(input.Messages)
			if !bytes.Contains(all, []byte("[z:seed]!")) || !bytes.Contains(all, []byte("CAPTURED_SKILL_BODY")) {
				return nil, fmt.Errorf("reopen lost effective text or captured Skills input")
			}
		}
		if strings.Contains(last, "WRONG_LATE_INPUT") || strings.Contains(last, "fixture-secret") {
			return nil, fmt.Errorf("late/invalid input reached inference")
		}
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader("data: {\"choices\":[{\"delta\":{\"content\":\"fixture answer\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n"))}, nil
	})}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	var conversation string
	var original harness.Command
	var diagnostics bytes.Buffer
	spec := application.Spec{Assets: asset.Options{ConfigHome: configHome}, Stdout: io.Discard, Stderr: &diagnostics}
	err = Run(ctx, []string{"--store", store, "--base-url=https://fixture.invalid/v1", "--model=fixture", "--key-env="}, spec, Frontend{Client: client, Run: func(ctx context.Context, e *harness.Engine, _ string) error {
		conversation = e.Session.ID
		for _, text := range []string{"keep", "seed", "skill", "slash", "invalid", "null", "late", "recover"} {
			command := harness.Command{Caller: "test", ID: text, Target: e.Target, Kind: "message", Text: text, When: "after_current_run"}
			if _, err := e.Execute(command); err != nil {
				return err
			}
			waitTransform(ctx, t, e)
			receipt, err := e.Store.Lookup(command.Caller, command.ID)
			if err != nil || !reflect.DeepEqual(receipt.Command, command) {
				return fmt.Errorf("original target/key/timing/text changed: %+v %v", receipt, err)
			}
			if text == "invalid" || text == "null" || text == "late" {
				if receipt.Delivery != "not_included_transform_failed" {
					return fmt.Errorf("failed input not fenced: %+v", receipt)
				}
				before, _ := os.ReadFile(capture)
				if _, err := e.Execute(command); err != nil {
					return err
				}
				after, _ := os.ReadFile(capture)
				if !bytes.Equal(before, after) || e.State().Active {
					return fmt.Errorf("duplicate failed key replayed or activated work")
				}
			} else if receipt.Delivery != "included" {
				return fmt.Errorf("valid input not included: %+v", receipt)
			}
			if text == "seed" {
				original = command
			}
		}
		return nil
	}})
	if err != nil {
		t.Fatalf("transform integration: %v; %s", err, &diagnostics)
	}
	if len(observed) != 5 || observed[0] != "keep" || observed[1] != "[z:seed]!" || !strings.Contains(observed[2], "CAPTURED_SKILL_BODY") || !strings.HasSuffix(observed[2], "User request:\ntransformed task") || observed[3] != "/status" || observed[4] != "recover" {
		t.Fatalf("wrong effective inputs: %#v", observed)
	}
	saved, err := harness.ReadRetained(ctx, store, conversation)
	if err != nil {
		t.Fatal(err)
	}
	var derivation harness.InputTransform
	for _, record := range saved.Records {
		if record.Kind == "input_transform" {
			var input harness.InputTransform
			if err := json.Unmarshal(record.Data, &input); err != nil {
				t.Fatal(err)
			}
			if input.Original == "seed" {
				derivation = input
			}
		}
	}
	if derivation.Reference != (harness.MessageReference{Target: original.Target, Caller: original.Caller, ID: original.ID}) || derivation.Input != "[z:seed]!" || derivation.Sequence == 0 || len(derivation.Steps) != 3 {
		t.Fatalf("lost derivation: %+v", derivation)
	}
	for i, id := range []string{"z-first", "a-wrap", "b-suffix"} {
		step := derivation.Steps[i]
		if step.Extension != id || step.Invocation == "" || step.Source != configFile {
			t.Fatalf("missing source/order/correlation: %+v", step)
		}
	}
	// Reopen with changed registration and missing skill files: historic derived
	// text must still project from captured records without invoking old hooks.
	if err := os.Remove(filepath.Join(skill, "SKILL.md")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(configFile, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	err = Run(ctx, []string{"--store", store, "--resume", conversation, "--base-url=https://fixture.invalid/v1", "--key-env="}, spec, Frontend{Client: client, Run: func(ctx context.Context, e *harness.Engine, _ string) error {
		if e.State().Active || len(observed) != 5 {
			return fmt.Errorf("reopen inferred")
		}
		records, err := e.Store.History(e.Session.ID)
		if err != nil || !reflect.DeepEqual(records, saved.Records) {
			return fmt.Errorf("reopen mutated captured history: %v", err)
		}
		if _, err := e.Execute(harness.Command{Caller: "test", ID: "continuation", Target: e.Target, Kind: "message", Text: "continue"}); err != nil {
			return err
		}
		waitTransform(ctx, t, e)
		return nil
	}})
	if err != nil || len(observed) != 6 {
		t.Fatalf("reopen continuation: %v, observed %#v", err, observed)
	}
}

func TestInputTransformFailureIsolationAndCancellation(t *testing.T) {
	for _, text := range []string{"crash", "malformed", "wrong-target", "cancel"} {
		t.Run(text, func(t *testing.T) {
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
			entry, capture := transformConfig(t, "first", 0)
			if text == "cancel" {
				hook := entry.Hooks.Interceptors["input.transform"]
				timeout := 2000
				hook.TimeoutMS = &timeout
				entry.Hooks.Interceptors["input.transform"] = hook
			}
			host := extension.New(map[string]config.ExtensionConfig{"fixture": entry}, nil)
			e.Transform = host.Transform()
			ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
			defer cancel()
			activeSample := make(chan struct{}, 8)
			plugins := append(host.Plugins, application.Plugin{Name: "compiled", Start: func(context.Context, application.Execution) (application.Observer, error) {
				return application.Observer{Run: func(ctx context.Context, feed application.Feed) error {
					for {
						update, err := feed.Next(ctx)
						if err != nil {
							return err
						}
						if update.Snapshot != nil && update.Snapshot.State.Active {
							select {
							case activeSample <- struct{}{}:
							default:
							}
						}
					}
				}}, nil
			}})
			stop, err := startPlugins(ctx, e, application.Execution{Directory: session.Directory}, plugins, io.Discard)
			if err != nil {
				t.Fatal(err)
			}
			defer stop()
			command := harness.Command{Caller: "test", ID: text, Target: e.Target, Kind: "message", Text: text}
			if _, err := e.Execute(command); err != nil {
				t.Fatal(err)
			}
			if text == "cancel" {
				for !bytes.Contains(mustRead(t, capture), []byte(`"text":"cancel"`)) {
					select {
					case <-ctx.Done():
						t.Fatal(ctx.Err())
					case <-time.After(time.Millisecond):
					}
				}
				// State and native interrupt must acquire the admission lock while
				// the hook is waiting; a lock-held implementation deadlocks here.
				if !e.State().Active {
					t.Fatal("hook not engaged")
				}
				select {
				case <-activeSample:
				case <-ctx.Done():
					t.Fatal("compiled observer blocked by transform")
				}
				if _, err := e.Execute(harness.Command{Caller: "test", ID: "interrupt", Target: e.Target, Kind: "interrupt"}); err != nil {
					t.Fatal(err)
				}
			}
			waitTransform(ctx, t, e)
			receipt, err := store.Lookup("test", text)
			if err != nil || receipt.Delivery != "not_included_transform_failed" || strings.Contains(e.State().LastError, "fixture-secret") {
				t.Fatalf("failure escaped or included input: %+v %v %+v", receipt, err, e.State())
			}
			if text == "cancel" {
				deadline := time.Now().Add(time.Second)
				for !bytes.Contains(mustRead(t, capture), []byte(`"type":"input.transform.cancel"`)) && time.Now().Before(deadline) {
					time.Sleep(time.Millisecond)
				}
				if !bytes.Contains(mustRead(t, capture), []byte(`"type":"input.transform.cancel"`)) {
					t.Fatal("responsive child did not receive cancellation")
				}
			}
		})
	}
}

func mustRead(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return data
}
