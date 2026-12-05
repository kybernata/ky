package inline_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/iotest"
	"time"

	"github.com/creack/pty"
	"github.com/kybernata/ky/application"
	"github.com/mattn/go-runewidth"
	"golang.org/x/term"

	"github.com/kybernata/ky/config"
	"github.com/kybernata/ky/internal/harness"
	"github.com/kybernata/ky/internal/inline"
	"github.com/kybernata/ky/internal/skills"
)

type transport func(*http.Request) (*http.Response, error)

func (f transport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type capture struct {
	mu     sync.Mutex
	buffer bytes.Buffer
}

func (c *capture) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.buffer.Write(p)
}

func (c *capture) text() string { c.mu.Lock(); defer c.mu.Unlock(); return c.buffer.String() }

func await(t *testing.T, condition func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !condition() {
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for observable output")
		}
		time.Sleep(time.Millisecond)
	}
}

func frame(content string) string {
	b, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"delta": map[string]string{"content": content}, "finish_reason": nil}}})
	return "data: " + string(b) + "\n\n"
}

func TestSkillCaptureStaysOutOfObservedAndReopenedTranscript(t *testing.T) {
	for _, name := range []string{"inspecting", "missing"} {
		t.Run(name, func(t *testing.T) {
			workspace, directory := t.TempDir(), t.TempDir()
			skillDir := filepath.Join(workspace, "inspecting")
			if err := os.Mkdir(skillDir, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte("---\nname: inspecting\ndescription: Inspects a fixture.\n---\nPRIVATE_SKILL_BODY\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			store, err := harness.OpenStore(directory, false)
			if err != nil {
				t.Fatal(err)
			}
			session, err := store.Create(workspace, "fixture")
			if err != nil {
				t.Fatal(err)
			}
			provider := harness.Provider{BaseURL: "https://fixture.invalid", Model: "fixture", Client: &http.Client{Transport: transport(func(*http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(frame("Observed the request.") + "data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")), Header: http.Header{"Content-Type": {"text/event-stream"}}}, nil
			})}}
			engine, err := harness.NewEngine(store, provider, session)
			if err != nil {
				t.Fatal(err)
			}
			defer func() {
				_ = engine.Close()
				_ = store.Close()
			}()
			engine.Skills = skills.Discover(config.SkillsConfig{Enabled: true, Sources: map[string]config.SkillSourceConfig{"fixture": {Enabled: true, Path: workspace}}}, workspace, nil)
			for _, phase := range []string{"observed", "reopened"} {
				input := "/skill:" + name + " inspect the fixture\x04"
				if phase == "reopened" {
					if err := engine.Close(); err != nil {
						t.Fatal(err)
					}
					if err := store.Close(); err != nil {
						t.Fatal(err)
					}
					store, err = harness.OpenStore(directory, false)
					if err != nil {
						t.Fatal(err)
					}
					engine, err = harness.NewEngine(store, provider, session)
					if err != nil {
						t.Fatal(err)
					}
					input = "" // Read retained history without another submission.
				}
				var out bytes.Buffer
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				err := inline.Run(ctx, engine, "fixture", strings.NewReader(input), &out, true)
				cancel()
				if err != nil {
					t.Fatal(err)
				}
				if !strings.Contains(out.String(), "Observed the request.") || !strings.Contains(out.String(), "/skill:"+name+" inspect the fixture") || engine.State().LastError != "" {
					t.Errorf("%s lost ordinary assistant output: %s", phase, &out)
				}
				for _, private := range []string{"Record · skill_expansion", "PRIVATE_SKILL_BODY", "message_sequence", skillDir} {
					if strings.Contains(out.String(), private) {
						t.Errorf("%s dumped private evidence %q: %s", phase, private, &out)
					}
				}
				found := false
				records, err := store.History(session.ID)
				if err != nil {
					t.Fatal(err)
				}
				for _, record := range records {
					if record.Kind == "skill_expansion" {
						var expansion harness.SkillExpansion
						if err := json.Unmarshal(record.Data, &expansion); err != nil {
							t.Fatal(err)
						}
						found = expansion.Capture != nil && expansion.Capture.Text == "PRIVATE_SKILL_BODY\n" || name == "missing" && expansion.Error != ""
					}
				}
				if !found {
					t.Errorf("%s lost inspectable raw capture history", phase)
				}
			}
		})
	}
}

func TestStatusIsLocalAndLiteralEscapePreservesOtherInput(t *testing.T) {
	for _, input := range []string{"/status\x04", "/status\x04//status\x04//other\x04"} {
		t.Run(input, func(t *testing.T) {
			store, err := harness.OpenStore("", true)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = store.Close() }()
			session, err := store.Create(t.TempDir(), "fixture")
			if err != nil {
				t.Fatal(err)
			}
			var submitted []string
			client := &http.Client{Transport: transport(func(r *http.Request) (*http.Response, error) {
				var body struct{ Messages []harness.Message }
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					return nil, err
				}
				submitted = append(submitted, body.Messages[len(body.Messages)-1].Content)
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(frame("answer") + "data: [DONE]\n\n")), Header: http.Header{"Content-Type": {"text/event-stream"}}}, nil
			})}
			e, err := harness.NewEngine(store, harness.Provider{BaseURL: "https://fixture.invalid", Client: client, Model: "fixture"}, session)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = e.Close() }()
			e.TerminalStatus = true
			e.ReportIntegration("herdr", application.IntegrationStatus{Attached: true, Resume: "omitted", ReasonCode: "not_on_path"})
			var out bytes.Buffer
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if err := inline.Run(ctx, e, "fixture", strings.NewReader(input), &out, true); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(out.String(), "herdr · attached: true · resume: omitted · last report: unknown · not_on_path") {
				t.Fatalf("missing local status: %s", &out)
			}
			if strings.Contains(out.String(), "7501;") {
				t.Fatal("OSC status leaked into redirected output")
			}
			history, err := store.History(session.ID)
			if err != nil {
				t.Fatal(err)
			}
			if input == "/status\x04" {
				if len(history) != 0 || len(submitted) != 0 {
					t.Fatal("local status reached inference/history")
				}
			} else if !reflect.DeepEqual(submitted, []string{"/status", "//other"}) {
				t.Fatalf("literal/ordinary input changed: %q", submitted)
			}
		})
	}
}

func TestInlineStreamingToolsAndExplicitMultilineSubmission(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(dir+"/fixture.txt", []byte("REAL-FILE-RESULT"), 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := harness.OpenStore("", true)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	session, err := s.Create(dir, "fixture")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Append(session.ID, "older-run", "future_record", map[string]string{"note": "inspectable unfamiliar record"}); err != nil {
		t.Fatal(err)
	}
	if err := s.Append(session.ID, "older-run", "run", map[string]string{"state": "settled"}); err != nil {
		t.Fatal(err)
	}
	var requests atomic.Int32
	stream, provider := io.Pipe()
	defer func() { _ = provider.Close(); _ = stream.Close() }()
	client := &http.Client{Transport: transport(func(r *http.Request) (*http.Response, error) {
		n := requests.Add(1)
		var input struct{ Messages []harness.Message }
		if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
			return nil, err
		}
		if n == 1 {
			if input.Messages[len(input.Messages)-1].Content != "question\npasted second line\n" {
				t.Error("multiline input changed or submitted early")
			}
			return &http.Response{StatusCode: 200, Body: stream, Header: http.Header{"Content-Type": {"text/event-stream"}}}, nil
		}
		last := input.Messages[len(input.Messages)-1]
		if last.Role != "tool" || !strings.Contains(last.Content, "REAL-FILE-RESULT") {
			t.Error("tool was not executed/correlated")
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(frame("Final answer") + "data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")), Header: http.Header{"Content-Type": {"text/event-stream"}}}, nil
	})}
	e, err := harness.NewEngine(s, harness.Provider{BaseURL: "https://provider.invalid", Model: "fixture", Client: client}, session)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = e.Close() }()
	in, keyboard, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = in.Close(); _ = keyboard.Close() }()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var out capture
	done := make(chan error, 1)
	go func() { done <- inline.Run(ctx, e, "ky", in, &out, true) }()
	await(t, func() bool { return strings.Contains(out.text(), "> ") })
	if _, err := io.WriteString(keyboard, "question\npasted second line\n"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond)
	if requests.Load() != 0 {
		t.Fatal("pasted newline submitted a draft")
	}
	if _, err := keyboard.Write([]byte{4}); err != nil {
		t.Fatal(err)
	}
	await(t, func() bool { return requests.Load() == 1 })
	if _, err := io.WriteString(provider, frame("\n \n\n  ")); err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(provider, frame("  First α")); err != nil {
		t.Fatal(err)
	}
	await(t, func() bool { return strings.Contains(out.text(), "First α") })
	// Complete an already-visible prefix, then cross a tool boundary in the
	// same run. A renderer keyed only by run would duplicate or lose text.
	if _, err := io.WriteString(provider, frame("β\x1b[31m")+"data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"read-1\",\"function\":{\"name\":\"read\",\"arguments\":\"{\\\"path\\\":\\\"fixture.txt\\\"}\"}}]},\"finish_reason\":\"tool_calls\"}]}\n\ndata: [DONE]\n\n"); err != nil {
		t.Fatal(err)
	}
	if err := provider.Close(); err != nil {
		t.Fatal(err)
	}
	await(t, func() bool {
		return strings.Contains(out.text(), "Final answer") && strings.Count(out.text(), "Run settled") == 2
	})
	text := out.text()
	if !strings.Contains(text, "\n\nAssistant\n    First αβ[31m\n\nTool ·") {
		t.Fatalf("assistant spacing or code indentation changed: %q", text)
	}
	for _, want := range []string{"First αβ[31m", "REAL-FILE-RESULT", "Tool outcome · read-1 · success", "Final answer", "inspectable unfamiliar record"} {
		if strings.Count(text, want) != 1 {
			t.Errorf("missing/duplicated %q in %s", want, text)
		}
	}
	if strings.Contains(text, "Run settled · 0s") {
		t.Fatal("invented elapsed time for older untimed run")
	}
	if strings.ContainsAny(text, "\x1b\r") || requests.Load() != 2 {
		t.Fatalf("control leak or unintended inference: %q", text)
	}
	if _, err := keyboard.Write([]byte{4}); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("idle exit hung")
	}
}

func TestInlineNativeWorkPreservesDraftAndEOFDoesNotSubmit(t *testing.T) {
	for _, submitDraft := range []bool{false, true} {
		t.Run(fmt.Sprint(submitDraft), func(t *testing.T) {
			s, err := harness.OpenStore("", true)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = s.Close() }()
			session, err := s.Create(t.TempDir(), "fixture")
			if err != nil {
				t.Fatal(err)
			}
			var requests atomic.Int32
			client := &http.Client{Transport: transport(func(_ *http.Request) (*http.Response, error) {
				requests.Add(1)
				return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(frame("Native/context answer") + "data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n"))}, nil
			})}
			e, err := harness.NewEngine(s, harness.Provider{BaseURL: "https://provider.invalid", Model: "fixture", Client: client}, session)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = e.Close() }()
			in, keyboard, err := os.Pipe()
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = in.Close(); _ = keyboard.Close() }()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			var out capture
			done := make(chan error, 1)
			go func() { done <- inline.Run(ctx, e, "ky", in, &out, true) }()
			await(t, func() bool { return strings.Contains(out.text(), "> ") })
			if _, err := io.WriteString(keyboard, "UNSENT-DRAFT\n"); err != nil {
				t.Fatal(err)
			}
			if _, err := e.Execute(harness.Command{Caller: "native", ID: "original", Target: e.Target, Kind: "message", Text: "NATIVE-MESSAGE"}); err != nil {
				t.Fatal(err)
			}
			await(t, func() bool { return requests.Load() == 1 && !e.State().Active })
			records, err := s.History(session.ID)
			if err != nil {
				t.Fatal(err)
			}
			for _, r := range records {
				if strings.Contains(string(r.Data), "UNSENT-DRAFT") {
					t.Fatal("native work consumed local draft")
				}
			}
			if submitDraft {
				if _, err := keyboard.Write([]byte{4}); err != nil {
					t.Fatal(err)
				}
				await(t, func() bool { return requests.Load() == 2 && strings.Count(out.text(), "Run settled") == 2 })
			}
			if err := keyboard.Close(); err != nil {
				t.Fatal(err)
			}
			select {
			case err := <-done:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("EOF exit hung")
			}
			want := int32(1)
			if submitDraft {
				want = 2
			}
			if requests.Load() != want {
				t.Fatal("EOF submitted an unsent draft")
			}
		})
	}
}

func TestInlineRedirectedInputEndsWithoutLosingExplicitSubmissions(t *testing.T) {
	for _, source := range []string{"file", "null", "bytes-with-eof"} {
		t.Run(source, func(t *testing.T) {
			s, err := harness.OpenStore("", true)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = s.Close() }()
			session, err := s.Create(t.TempDir(), "fixture")
			if err != nil {
				t.Fatal(err)
			}
			var messages []string
			client := &http.Client{Transport: transport(func(r *http.Request) (*http.Response, error) {
				var input struct{ Messages []harness.Message }
				if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
					return nil, err
				}
				messages = append(messages, input.Messages[len(input.Messages)-1].Content)
				return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(frame("Answer") + "data: [DONE]\n\n"))}, nil
			})}
			e, err := harness.NewEngine(s, harness.Provider{BaseURL: "https://provider.invalid", Model: "fixture", Client: client}, session)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = e.Close() }()
			text := "first\x04second\x04UNSUBMITTED"
			input := iotest.DataErrReader(strings.NewReader(text))
			if source != "bytes-with-eof" {
				path := os.DevNull
				if source == "file" {
					path = t.TempDir() + "/input"
					if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
						t.Fatal(err)
					}
				}
				f, err := os.Open(path)
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = f.Close() }()
				input = f
			}
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			var out bytes.Buffer
			if err := inline.Run(ctx, e, "ky", input, &out, true); err != nil {
				t.Fatal(err)
			}
			if err := ctx.Err(); err != nil {
				t.Fatal("input failed to finish:", err)
			}
			want := "first|second"
			if source == "null" {
				want = ""
			}
			if got := strings.Join(messages, "|"); got != want {
				t.Fatalf("submitted messages = %q, want %q", got, want)
			}
		})
	}
}

func TestInlineActivityFitsTerminalWidth(t *testing.T) {
	for _, columns := range []uint16{12, 14, 80} {
		t.Run(fmt.Sprint(columns), func(t *testing.T) {
			t.Setenv("TERM", "xterm-256color")
			t.Setenv("NO_COLOR", "")
			master, output, err := pty.Open()
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = master.Close(); _ = output.Close() }()
			if err := pty.Setsize(output, &pty.Winsize{Rows: 24, Cols: columns}); err != nil {
				t.Fatal(err)
			}
			var out capture
			copied := make(chan struct{})
			go func() { _, _ = io.Copy(&out, master); close(copied) }()
			defer func() { _ = output.Close(); _ = master.Close(); <-copied }()
			s, err := harness.OpenStore("", true)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = s.Close() }()
			session, err := s.Create(t.TempDir(), "fixture")
			if err != nil {
				t.Fatal(err)
			}
			stream, provider := io.Pipe()
			defer func() { _ = stream.Close(); _ = provider.Close() }()
			client := &http.Client{Transport: transport(func(_ *http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: stream}, nil
			})}
			e, err := harness.NewEngine(s, harness.Provider{BaseURL: "https://provider.invalid", Model: "fixture", Client: client}, session)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = stream.Close(); _ = e.Close() }()
			e.TerminalStatus = true
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			done := make(chan error, 1)
			go func() { done <- inline.Run(ctx, e, "ky", strings.NewReader("question\x04"), output, false) }()
			frames := regexp.MustCompile("\r([⠋⠙⠹⠸⠼⠴⠦⠧⠇⠏][^\r\n\x1b]*)")
			await(t, func() bool { return len(frames.FindAllStringSubmatch(out.text(), -1)) >= 3 })
			if _, err := io.WriteString(provider, frame("Answer")+"data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n"); err != nil {
				t.Fatal(err)
			}
			select {
			case err := <-done:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("inline run did not finish")
			}
			await(t, func() bool { return strings.Contains(out.text(), "Run settled") })
			await(t, func() bool { return strings.Contains(out.text(), "\x1b]7501;state=clear\x1b\\") })
			text := out.text()
			reports := regexp.MustCompile("\x1b\\]7501;state=([a-z]+)(?::[^\x1b]*)?\x1b\\\\").FindAllStringSubmatch(text, -1)
			var states []string
			for _, report := range reports {
				states = append(states, report[1])
			}
			if want := []string{"idle", "working", "idle", "clear"}; !reflect.DeepEqual(states, want) {
				t.Fatalf("inline terminal reports = %v, want %v", states, want)
			}
			for _, match := range frames.FindAllStringSubmatch(text, -1) {
				if width := runewidth.StringWidth(match[1]); width >= int(columns) {
					t.Errorf("activity %q occupies %d columns in a %d-column terminal", match[1], width, columns)
				}
			}
			if columns == 80 && !strings.Contains(text, "Waiting ·") {
				t.Fatal("normal-width activity lost its phase and timing")
			}
		})
	}
}

func TestTerminalEnterPasteEditingAndLocalEcho(t *testing.T) {
	s, err := harness.OpenStore("", true)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	session, err := s.Create(t.TempDir(), "fixture")
	if err != nil {
		t.Fatal(err)
	}
	const want = "α\n    code\nnext\nlegacy\nctrl-j\nencoded-j\nkitty-j\nxterm"
	if err := s.Append(session.ID, "old", "message", harness.Message{Role: "user", Content: want}); err != nil {
		t.Fatal(err)
	}
	requests := make(chan string, 4)
	stream, provider := io.Pipe()
	defer func() { _ = provider.Close(); _ = stream.Close() }()
	var count atomic.Int32
	client := &http.Client{Transport: transport(func(r *http.Request) (*http.Response, error) {
		var input struct{ Messages []harness.Message }
		if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
			return nil, err
		}
		requests <- input.Messages[len(input.Messages)-1].Content
		if count.Add(1) == 1 {
			return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: stream}, nil
		}
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(frame("\n \n    answer\n  code") + "data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n"))}, nil
	})}
	e, err := harness.NewEngine(s, harness.Provider{BaseURL: "https://provider.invalid", Model: "fixture", Client: client}, session)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = e.Close() }()
	master, slave, err := pty.Open()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = master.Close(); _ = slave.Close() }()
	if err := pty.Setsize(slave, &pty.Winsize{Rows: 12, Cols: 32}); err != nil {
		t.Fatal(err)
	}
	before, err := term.GetState(int(slave.Fd()))
	if err != nil {
		t.Fatal(err)
	}
	var out capture
	copied := make(chan struct{})
	go func() { _, _ = io.Copy(&out, master); close(copied) }()
	defer func() { _ = slave.Close(); _ = master.Close(); <-copied }()
	defer func() {
		if t.Failed() {
			t.Logf("terminal bytes: %q", out.text())
		}
	}()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- inline.Run(ctx, e, "ky", slave, slave, true) }()
	await(t, func() bool { return strings.Contains(out.text(), "> ") })
	if _, err := io.WriteString(master, "/status\r"); err != nil {
		t.Fatal(err)
	}
	await(t, func() bool { return strings.Contains(out.text(), "No integrations attached.") })
	if count.Load() != 0 {
		t.Fatal("interactive /status reached inference")
	}
	// Fragment both UTF-8 and escape sequences at every byte. The pasted CRLF,
	// Ctrl+C and Ctrl+D must stay data, not submit/interrupt/exit actions.
	keys := "α\x1b[13;2u\x1b[200~    code\r\nnext\x03\x04\x1b[201~\x1b\rlegacy\nctrl-j\x1b[27;5;106~encoded-j\x1b[106;5ukitty-j\x1b[27;2;13~xterX\x7fm"
	for _, b := range []byte(keys) {
		if _, err := master.Write([]byte{b}); err != nil {
			t.Fatal(err)
		}
	}
	await(t, func() bool { return strings.Contains(out.text(), "xterm") })
	select {
	case text := <-requests:
		t.Fatalf("newline/paste submitted before Enter: %q", text)
	default:
	}
	if _, err := master.Write([]byte{'\r'}); err != nil {
		t.Fatal(err)
	}
	select {
	case text := <-requests:
		if text != want {
			t.Fatalf("input = %q, want %q", text, want)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("bare Enter did not submit")
	}
	if _, err := io.WriteString(provider, frame("\n \n    ans")); err != nil {
		t.Fatal(err)
	}
	await(t, func() bool { return strings.Contains(out.text(), "    ans") })
	if _, err := io.WriteString(master, "during-run"); err != nil {
		t.Fatal(err)
	}
	await(t, func() bool { return strings.Contains(out.text(), "during-run") })
	if _, err := io.WriteString(provider, frame("wer\n  code")+"data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n"); err != nil {
		t.Fatal(err)
	}
	if _, err := master.Write([]byte{'\r'}); err != nil {
		t.Fatal(err)
	}
	await(t, func() bool { return strings.Count(out.text(), "Run settled") == 2 })
	if !strings.Contains(out.text(), "Assistant (continued)\r\nwer\r\n  code") {
		t.Fatalf("opening a draft duplicated or lost streamed output: %q", out.text())
	}
	// Same text, different command identity: it must remain in the transcript.
	if _, err := e.Execute(harness.Command{Caller: "external", ID: "same-text", Target: e.Target, Kind: "message", Text: want}); err != nil {
		t.Fatal(err)
	}
	await(t, func() bool {
		r, err := s.Lookup("external", "same-text")
		return err == nil && r.Delivery == "included" && !e.State().Active
	})
	// A second deliberate submission closes the open draft and reveals native
	// work without suppressing its user record or the earlier retained input.
	if _, err := master.Write([]byte("second\r")); err != nil {
		t.Fatal(err)
	}
	await(t, func() bool { return strings.Count(out.text(), "Run settled") == 4 })
	text := out.text()
	if strings.Count(text, "\nInput\r\n") != 2 {
		t.Fatalf("local echo suppression hid external/retained input or duplicated local input: %q", text)
	}
	if !strings.Contains(text, "\r\n\r\nAssistant\r\n    answer\r\n  code\r\n\r\nRun settled") {
		t.Fatalf("header spacing/assistant indentation changed: %q", text)
	}
	records, err := s.History(session.ID)
	if err != nil {
		t.Fatal(err)
	}
	users, answers := 0, 0
	for _, r := range records {
		if r.Kind != "message" {
			continue
		}
		var m harness.Message
		if err := json.Unmarshal(r.Data, &m); err != nil {
			t.Fatal(err)
		}
		if m.Role == "user" && m.Content == want {
			users++
		}
		if m.Role == "assistant" && m.Content == "\n \n    answer\n  code" {
			answers++
		}
	}
	if users != 3 || answers != 4 {
		t.Fatalf("raw history altered: users=%d answers=%d", users, answers)
	}
	if _, err := master.Write([]byte{4}); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("empty Ctrl+D did not exit")
	}
	after, err := term.GetState(int(slave.Fd()))
	if err != nil || !reflect.DeepEqual(before, after) {
		t.Fatalf("terminal state not restored: %v", err)
	}
	await(t, func() bool { return strings.Contains(out.text(), "\x1b[<u\x1b[?2004l") })
}

// Ctrl+X defers a draft behind the active run while Enter steers at the next
// boundary. Input committed after a prepared snapshot carries the scheduling
// marker for the model, but the marker never reaches the transcript.
func TestTerminalQueueChordAndMidRunMarker(t *testing.T) {
	dir := t.TempDir()
	s, err := harness.OpenStore("", true)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	session, err := s.Create(dir, "fixture")
	if err != nil {
		t.Fatal(err)
	}
	users := make(chan []string, 4)
	stream, provider := io.Pipe()
	defer func() { _ = provider.Close(); _ = stream.Close() }()
	var count atomic.Int32
	client := &http.Client{Transport: transport(func(r *http.Request) (*http.Response, error) {
		var input struct{ Messages []harness.Message }
		if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
			return nil, err
		}
		var list []string
		for _, m := range input.Messages {
			if m.Role == "user" {
				list = append(list, m.Content)
			}
		}
		users <- list
		if count.Add(1) == 1 {
			return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: stream}, nil
		}
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(frame("done") + "data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n"))}, nil
	})}
	e, err := harness.NewEngine(s, harness.Provider{BaseURL: "https://provider.invalid", Model: "fixture", Client: client}, session)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = e.Close() }()
	master, slave, err := pty.Open()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = master.Close(); _ = slave.Close() }()
	if err := pty.Setsize(slave, &pty.Winsize{Rows: 24, Cols: 80}); err != nil {
		t.Fatal(err)
	}
	var out capture
	copied := make(chan struct{})
	go func() { _, _ = io.Copy(&out, master); close(copied) }()
	defer func() { _ = slave.Close(); _ = master.Close(); <-copied }()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- inline.Run(ctx, e, "ky", slave, slave, true) }()
	await(t, func() bool { return strings.Contains(out.text(), "> ") })
	next := func() []string {
		t.Helper()
		select {
		case list := <-users:
			return list
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for provider request")
			return nil
		}
	}
	if _, err := io.WriteString(master, "first\r"); err != nil {
		t.Fatal(err)
	}
	if list := next(); len(list) == 0 || list[len(list)-1] != "first" {
		t.Fatalf("run-initial input: %q", list)
	}
	// Give the in-flight request a gated tool so the run reaches a second
	// model boundary only after the mid-run arrivals are admitted.
	if _, err := io.WriteString(provider, "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"gate-1\",\"function\":{\"name\":\"bash\",\"arguments\":\"{\\\"command\\\":\\\"touch started; while ! test -f gate; do sleep 0.01; done\\\"}\"}}]},\"finish_reason\":\"tool_calls\"}]}\n\ndata: [DONE]\n\n"); err != nil {
		t.Fatal(err)
	}
	await(t, func() bool { _, err := os.Stat(dir + "/started"); return err == nil })
	if _, err := io.WriteString(master, "second\x18"); err != nil {
		t.Fatal(err)
	}
	await(t, func() bool { return strings.Contains(out.text(), "Queued until the current run ends.") })
	if _, err := io.WriteString(master, "third\r"); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Execute(harness.Command{Caller: "edge", ID: "note", Target: e.Target, Kind: "message", Text: "external note"}); err != nil {
		t.Fatal(err)
	}
	// Typed input reaches admission through the pty and the inline loop, not
	// synchronously like the external note. Open the gate only once both are
	// admitted, or a slow runner reaches the boundary without "third".
	await(t, func() bool {
		messages, err := e.Messages()
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range messages.Incoming {
			if m.Command.Text == "third" && m.Admission.State == "accepted" {
				return true
			}
		}
		return false
	})
	if err := os.WriteFile(dir+"/gate", nil, 0o600); err != nil {
		t.Fatal(err)
	}
	// The second boundary of run one carries both arrivals marked; the
	// deferred message opens its own run unmarked.
	boundary := next()
	markedThird, markedExternal := false, false
	for _, text := range boundary {
		markedThird = markedThird || text == harness.MidRunPrefix+"third"
		markedExternal = markedExternal || text == harness.MidRunPrefix+"external note"
	}
	if !markedThird || !markedExternal {
		t.Fatalf("mid-run arrivals missing marker: %q", boundary)
	}
	if list := next(); len(list) == 0 || list[len(list)-1] != "second" {
		t.Fatalf("deferred run-initial input: %q", list)
	}
	await(t, func() bool { return strings.Count(out.text(), "Run settled") == 2 })
	text := out.text()
	if !strings.Contains(text, "external note") || strings.Contains(text, "arrived while you were working") {
		t.Fatalf("mid-run marker leaked into transcript: %q", text)
	}
	if _, err := master.Write([]byte{4}); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("empty Ctrl+D did not exit")
	}
}

func TestTerminalInterruptAndCancellationRestoreInput(t *testing.T) {
	for _, tc := range []struct {
		interrupt string
		coalesced bool
	}{
		{"\x03", false},
		{"\x1b[99;5u", false},
		{"\x1b[27;5;99~", false},
		{"\x03", true},
		{"\x1b[99;5u", true},
		{"\x1b[27;5;99~", true},
	} {
		t.Run(fmt.Sprintf("%q/coalesced=%t", tc.interrupt, tc.coalesced), func(t *testing.T) {
			s, err := harness.OpenStore("", true)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = s.Close() }()
			session, err := s.Create(t.TempDir(), "fixture")
			if err != nil {
				t.Fatal(err)
			}
			started := make(chan struct{})
			client := &http.Client{Transport: transport(func(r *http.Request) (*http.Response, error) {
				close(started)
				<-r.Context().Done()
				return nil, r.Context().Err()
			})}
			e, err := harness.NewEngine(s, harness.Provider{BaseURL: "https://provider.invalid", Model: "fixture", Client: client}, session)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = e.Close() }()
			master, slave, err := pty.Open()
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = master.Close(); _ = slave.Close() }()
			before, err := term.GetState(int(slave.Fd()))
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			var out capture
			done := make(chan error, 1)
			go func() {
				done <- inline.Run(ctx, e, "ky", slave, &out, true)
				close(done)
			}()
			defer func() { cancel(); <-done }()
			await(t, func() bool { return strings.Contains(out.text(), "> ") })
			input := "go\r"
			if tc.coalesced {
				input += tc.interrupt
			}
			if _, err := io.WriteString(master, input); err != nil {
				t.Fatal(err)
			}
			if !tc.coalesced {
				select {
				case <-started:
				case <-time.After(5 * time.Second):
					t.Fatal("Enter did not start work")
				}
				if _, err := e.Execute(harness.Command{Caller: "native", ID: "queued", Target: e.Target, Kind: "message", Text: "HELD-MESSAGE"}); err != nil {
					t.Fatal(err)
				}
				for _, b := range []byte(tc.interrupt) {
					if _, err := master.Write([]byte{b}); err != nil {
						t.Fatal(err)
					}
				}
				await(t, func() bool { return strings.Contains(out.text(), "Run interrupted/failed") })
				await(t, func() bool {
					return strings.Contains(out.text(), "Queued input held · previous_run_failed_or_interrupted\n\n> ")
				})
			} else {
				// Immediate cancellation can precede worker startup, so no run
				// record or provider request is guaranteed. Work must still stop
				// and input return without another terminal read.
				await(t, func() bool { return !e.State().Active && strings.Count(out.text(), "> ") >= 3 })
			}
			messages, err := e.Messages()
			if err != nil {
				t.Fatal(err)
			}
			want := 1
			if !tc.coalesced {
				want = 2
				if len(messages.Incoming) != want || messages.Incoming[1].Delivery.State != "pending" {
					t.Fatalf("interruption released held input: %+v", messages.Incoming)
				}
			}
			if len(messages.Incoming) != want || messages.Incoming[0].Command.Text != "go" || messages.Incoming[0].Admission.State != "accepted" {
				t.Fatalf("interruption did not retain exactly one submitted input: %+v", messages.Incoming)
			}
			if _, err := io.WriteString(master, "UNSENT"); err != nil {
				t.Fatal(err)
			}
			await(t, func() bool { return strings.Contains(out.text(), "UNSENT") })
			cancel()
			select {
			case err := <-done:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("cancellation did not release terminal input")
			}
			after, err := term.GetState(int(slave.Fd()))
			if err != nil || !reflect.DeepEqual(before, after) {
				t.Fatalf("terminal state not restored: %v", err)
			}
			records, err := s.History(session.ID)
			if err != nil {
				t.Fatal(err)
			}
			for _, r := range records {
				if strings.Contains(string(r.Data), "UNSENT") {
					t.Fatal("cancellation admitted the unsent draft")
				}
			}
		})
	}
}

func TestIdleInterruptEndsThePromptLine(t *testing.T) {
	for _, draft := range []string{"", "line one\nline two"} {
		t.Run(fmt.Sprintf("draft=%q", draft), func(t *testing.T) {
			s, err := harness.OpenStore("", true)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = s.Close() }()
			session, err := s.Create(t.TempDir(), "fixture")
			if err != nil {
				t.Fatal(err)
			}
			e, err := harness.NewEngine(s, harness.Provider{BaseURL: "https://provider.invalid", Model: "fixture"}, session)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = e.Close() }()
			master, slave, err := pty.Open()
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = master.Close(); _ = slave.Close() }()
			var out capture
			done := make(chan error, 1)
			go func() { done <- inline.Run(context.Background(), e, "ky", slave, &out, true) }()
			await(t, func() bool { return strings.Contains(out.text(), "> ") })
			// Ctrl+J adds the draft's line break; Ctrl+A moves the cursor off the
			// last row, so the exit must still land below the whole draft.
			keys := draft + "\x01\x03"
			if _, err := io.WriteString(master, keys); err != nil {
				t.Fatal(err)
			}
			select {
			case err := <-done:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("idle Ctrl+C did not exit")
			}
			text := strings.TrimSuffix(out.text(), "\x1b[<u\x1b[?2004l")
			last := text[strings.LastIndex(text, "> "):]
			if !strings.HasSuffix(text, "\n") || !strings.Contains(last, "line two") && draft != "" {
				t.Fatalf("prompt line left open for the next output: %q", last)
			}
			// The final repaint must not move the cursor up from the last row.
			if repaint := text[strings.LastIndex(text, "\x1b[J"):]; strings.Contains(repaint, "A") {
				t.Fatalf("exit left the cursor above the draft's last row: %q", repaint)
			}
		})
	}
}
