package inline

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"time"
	"unicode"

	"golang.org/x/term"

	"github.com/kybernata/ky/internal/harness"
)

// transcript is the only writer of runtime output. Its live prefix belongs to
// one assistant exchange, not every answer in a multi-step run.
type transcript struct {
	out        io.Writer
	styled     bool
	err        error
	cursor     int64
	liveAfter  int64
	liveRun    string
	liveText   string
	livePaused bool
	progress   bool
	tick       int
	hidden     map[int64]bool
}

func (t *transcript) write(text string) {
	if t.err == nil {
		_, t.err = io.WriteString(t.out, text)
	}
}

func clean(text string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) && r != '\n' && r != '\t' {
			return -1
		}
		return r
	}, strings.ToValidUTF8(text, "�"))
}

func (t *transcript) clearProgress() {
	if t.progress {
		t.write("\r\x1b[2K")
		t.progress = false
	}
}

func (t *transcript) heading(text string) {
	t.clearProgress()
	t.write("\n")
	if t.styled {
		t.write("\x1b[36m" + clean(text) + "\x1b[0m\n")
	} else {
		t.write(clean(text) + "\n")
	}
}

func (t *transcript) endLive() {
	if t.liveAfter != 0 {
		t.write("\n")
	}
	t.liveAfter, t.liveRun, t.liveText = 0, "", ""
}

func (t *transcript) message(r harness.Record, m harness.Message) {
	if m.Role == "user" && t.hidden[r.Sequence] {
		delete(t.hidden, r.Sequence)
		return
	}
	if m.Role == "assistant" && t.liveAfter != 0 && r.RunID == t.liveRun && r.Sequence > t.liveAfter {
		if strings.HasPrefix(m.Content, t.liveText) {
			t.write(clean(strings.TrimPrefix(assistantText(m.Content), assistantText(t.liveText))))
			t.endLive()
			return
		}
		// Do not invent a common prefix if retained evidence differs.
		t.endLive()
		t.heading("Assistant (recorded text differs from live preview)")
	} else {
		t.endLive()
		switch m.Role {
		case "assistant":
			if m.Content == "" {
				return
			}
			t.heading("Assistant")
		case "user":
			t.heading("Input")
		case "tool":
			t.heading("Tool result · " + m.ToolCallID)
		default:
			t.heading("Message · " + m.Role)
		}
	}
	if m.Role == "assistant" {
		t.write(clean(assistantText(m.Content)) + "\n")
	} else {
		content := m.Content
		if m.Role == "user" {
			content = strings.TrimPrefix(content, harness.MidRunPrefix)
		}
		t.write(clean(content) + "\n")
	}
}

// Drop complete initial blank lines, not indentation on the first content line.
// An all-whitespace streaming prefix waits for content before being displayed.
func assistantText(text string) string {
	for {
		line, rest, found := strings.Cut(text, "\n")
		if !found || strings.TrimSpace(line) != "" {
			break
		}
		text = rest
	}
	if strings.TrimSpace(text) == "" {
		return ""
	}
	return text
}

func (t *transcript) record(r harness.Record) {
	switch r.Kind {
	case "message", "partial":
		var m harness.Message
		if json.Unmarshal(r.Data, &m) == nil && m.Role != "" {
			t.message(r, m)
			if r.Kind == "partial" {
				t.heading("[incomplete provider output]")
			}
			return
		}
	case "tool_start":
		var c harness.ToolCall
		if json.Unmarshal(r.Data, &c) == nil {
			t.endLive()
			t.heading("Tool · " + c.Function.Name + " · " + c.ID)
			t.write(clean(c.Function.Arguments) + "\n")
			return
		}
	case "tool_outcome":
		var o harness.ToolOutcome
		if json.Unmarshal(r.Data, &o) == nil {
			t.heading("Tool outcome · " + o.CallID + " · " + o.Outcome)
			return
		}
	case "run":
		var end struct {
			Error   string
			Elapsed *int64 `json:"elapsed_ms"`
		}
		if json.Unmarshal(r.Data, &end) == nil {
			t.endLive()
			if end.Error != "" {
				t.heading("Run interrupted/failed · " + end.Error)
			} else if end.Elapsed == nil || *end.Elapsed < 0 {
				t.heading("Run settled")
			} else {
				t.heading(fmt.Sprintf("Run settled · %s", (time.Duration(*end.Elapsed) * time.Millisecond).Round(time.Millisecond)))
			}
			return
		}
	case "compaction", "compaction_error":
		t.endLive()
		t.heading(r.Kind)
		t.write(clean(string(r.Data)) + "\n")
		return
	case "input_transform":
		var input harness.InputTransform
		if json.Unmarshal(r.Data, &input) == nil && input.Notice() != "" {
			t.endLive()
			t.heading(input.Notice())
			if input.Error != "" {
				t.write(clean(input.Original) + "\n")
			}
		}
		return
	case "prompt", "model_input", "usage", "run_start", "provider_request", "provider_response", "incoming_message", "outgoing_message", "port_send", "port_outgoing", "skill_expansion", "input_transform_started", "input_transform_progress":
		// Evidence remains in original history; do not print private prompts or
		// diagnostic captures into the ordinary transcript.
		return
	}
	t.endLive()
	t.heading("Record · " + r.Kind)
	t.write(clean(string(r.Data)) + "\n")
}

func (t *transcript) observe(o harness.Observation) {
	t.clearProgress()
	if t.livePaused {
		t.heading("Assistant (continued)")
		t.livePaused = false
	}
	for _, r := range o.Records {
		t.record(r)
		t.cursor = r.Sequence
	}
	// A full page may precede the current output; drain it before previewing.
	if len(o.Records) == 256 || o.OutputAfter == 0 || !o.State.Active || o.State.Tool != "" || o.State.Partial == "" {
		return
	}
	if t.liveAfter != o.OutputAfter || t.liveRun != o.State.RunID {
		t.endLive()
		t.heading("Assistant")
		t.liveAfter, t.liveRun = o.OutputAfter, o.State.RunID
	}
	if strings.HasPrefix(o.State.Partial, t.liveText) {
		t.write(clean(strings.TrimPrefix(assistantText(o.State.Partial), assistantText(t.liveText))))
		t.liveText = o.State.Partial
	}
}

func (t *transcript) activity(s harness.State, started time.Time) {
	if !t.styled || t.liveAfter != 0 {
		return
	}
	t.clearProgress()
	frames := []string{"⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"}
	// The status words are the owner's lowercase wire vocabulary; the progress
	// line capitalizes whatever it displays, so a tool name keeps its registered
	// spelling and only the leading word is cased.
	label := s.Phase
	if s.Tool != "" {
		label = "running " + s.Tool
	}
	if s.Compaction.Status == "active" || s.Compaction.Status == "pending" {
		label = "compacting"
	}
	if label != "" {
		label = strings.ToUpper(label[:1]) + label[1:]
	}
	width, _, err := term.GetSize(int(t.out.(interface{ Fd() uintptr }).Fd()))
	if err != nil {
		return
	}
	label = strings.NewReplacer("\n", " ", "\t", " ").Replace(clean(label))
	frame := frames[t.tick%len(frames)]
	line := fmt.Sprintf("%s %s · %s", frame, label, time.Since(started).Round(time.Second))
	// UTF-8 byte length conservatively bounds the cells occupied by this
	// control-free line. Keep a spare column to avoid terminal autowrap,
	// falling back to just the spinner without a Unicode layout dependency.
	if len(line) >= width {
		line = frame
	}
	if len(line) >= width {
		return
	}
	t.write("\r" + line)
	t.tick++
	t.progress = true
}
