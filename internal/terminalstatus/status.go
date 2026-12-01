// Package terminalstatus encodes optional, presentation-only OSC 7501 reports.
package terminalstatus

import (
	"encoding/base64"
	"io"
	"os"
	"strings"

	"golang.org/x/term"

	"github.com/kybernata/ky/internal/harness"
)

// Reporter is owned by one foreground output coordinator, not by the engine.
type Reporter struct {
	engine *harness.Engine
	title  string
}

// Start does not query the terminal or need a Herdr environment. Reporting must
// be enabled and output must be a real, non-dumb terminal, even with --plain.
func Start(e *harness.Engine, name string, output io.Writer) *Reporter {
	f, ok := output.(interface{ Fd() uintptr })
	if !e.TerminalStatus || !ok || !term.IsTerminal(int(f.Fd())) || os.Getenv("TERM") == "dumb" {
		return nil
	}
	e.StartProgramStatus()
	return &Reporter{engine: e, title: base64.StdEncoding.EncodeToString([]byte(name))}
}

// String drains only when the output coordinator actually handles the report.
// In Bubble Tea this is evaluated by RawMsg handling, not an asynchronous Cmd,
// so quitting cannot strand transitions inside an unprocessed raw message.
func (r *Reporter) String() string {
	if r == nil {
		return ""
	}
	return r.encode(r.engine.ProgramStatuses())
}

// Close runs after rendering stops. Reporting errors never fail native work.
func (r *Reporter) Close(output io.Writer) {
	if r != nil {
		_, _ = io.WriteString(output, r.encode(r.engine.StopProgramStatus()))
	}
}

func (r *Reporter) encode(states []string) string {
	var b strings.Builder
	for _, state := range states {
		b.WriteString("\x1b]7501;state=" + state)
		if state != "clear" {
			b.WriteString(":app=ky:title=" + r.title)
		}
		b.WriteString("\x1b\\")
	}
	return b.String()
}
