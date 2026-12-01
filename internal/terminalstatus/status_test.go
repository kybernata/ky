package terminalstatus_test

import (
	"bytes"
	"encoding/base64"
	"errors"
	"strings"
	"testing"

	"github.com/creack/pty"
	"github.com/kybernata/ky/internal/harness"
	"github.com/kybernata/ky/internal/terminalstatus"
)

type rejectingWriter struct{}

func (rejectingWriter) Write([]byte) (int, error) { return 0, errors.New("unsupported") }

func TestTerminalOptOutEncodingAndCleanup(t *testing.T) {
	t.Setenv("TERM", "xterm")
	s, err := harness.OpenStore("", true)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	session, err := s.Create(t.TempDir(), "fixture")
	if err != nil {
		t.Fatal(err)
	}
	e, err := harness.NewEngine(s, harness.Provider{}, session)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = e.Close() }()
	master, terminal, err := pty.Open()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = master.Close(); _ = terminal.Close() }()
	if r := terminalstatus.Start(e, "fixture", terminal); r != nil {
		t.Fatal("terminal reporting ignored disabled flag")
	}
	e.TerminalStatus = true
	var redirected bytes.Buffer
	if r := terminalstatus.Start(e, "fixture", &redirected); r != nil {
		t.Fatal("reporting enabled on redirected output")
	}
	t.Setenv("TERM", "dumb")
	if r := terminalstatus.Start(e, "fixture", terminal); r != nil {
		t.Fatal("reporting enabled on dumb terminal")
	}
	t.Setenv("TERM", "xterm")
	name := "Branded:Ky\x1b\\\n"
	r := terminalstatus.Start(e, name, terminal)
	if r == nil {
		t.Fatal("enabled terminal did not attach")
	}
	want := "\x1b]7501;state=idle:app=ky:title=" + base64.StdEncoding.EncodeToString([]byte(name)) + "\x1b\\"
	if got := r.String(); got != want || strings.Contains(got, name) {
		t.Fatalf("protocol encoding = %q, want %q", got, want)
	}
	if got := r.String(); got != "" {
		t.Fatalf("unchanged idle repeated: %q", got)
	}
	r.Close(&redirected)
	if got := redirected.String(); got != "\x1b]7501;state=clear\x1b\\" {
		t.Fatalf("cleanup = %q", got)
	}
	// Rejection is presentation-only, and cleanup remains idempotent.
	r = terminalstatus.Start(e, name, terminal)
	r.Close(rejectingWriter{})
	r.Close(rejectingWriter{})
	if got := e.StopProgramStatus(); len(got) != 0 {
		t.Fatalf("cleanup did not detach: %v", got)
	}
}
