package harness

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// ResumeCommand addresses saved conversation history, not the current execution.
// It deliberately excludes credentials and invocation overrides. Reopening still
// requires the normal provider configuration and exclusive ownership. Machine
// consumers run it as given, so it stays absolute and fully quoted; the human
// notices below shorten it.
func (e *Engine) ResumeCommand() string {
	if e.Store.Ephemeral || e.Executable == "" {
		return ""
	}
	directory, err := filepath.Abs(e.Store.Directory)
	if err != nil {
		return ""
	}
	quote := func(s string) string { return "'" + strings.ReplaceAll(s, "'", "'\"'\"'") + "'" }
	return quote(e.Executable) + " --store " + quote(directory) + " --resume " + quote(e.Session.ID)
}

// StartNotice names the session before the frontend opens. defaultStore is the
// history directory a bare --resume would open, so only another store is shown.
func (e *Engine) StartNotice(defaultStore string, resumed bool) string {
	notice := "Session: " + e.Session.ID
	if e.Store.Ephemeral {
		return notice + " · ephemeral; cannot resume after exit"
	}
	if resumed {
		notice += " · resumed"
	}
	if directory, ok := e.otherStore(defaultStore); ok {
		notice += " · " + noticeWord(directory)
	}
	return notice
}

// ExitNotice gives the command that reopens saved history, shortened for a
// person to copy. Ephemeral history has nothing to reopen, so it is empty.
func (e *Engine) ExitNotice(defaultStore string) string {
	if e.Store.Ephemeral {
		return ""
	}
	if e.ResumeCommand() == "" {
		return "Session: " + e.Session.ID + " · resume command unavailable"
	}
	command := noticeWord(invokedName(e.Executable))
	if directory, ok := e.otherStore(defaultStore); ok {
		command += " --store " + noticeWord(directory)
	}
	return "Resume: " + command + " --resume " + noticeWord(e.Session.ID)
}

// otherStore reports the absolute history directory when it is not the default.
func (e *Engine) otherStore(defaultStore string) (string, bool) {
	directory, err := filepath.Abs(e.Store.Directory)
	if err != nil {
		return e.Store.Directory, true
	}
	if defaultStore != "" {
		if want, err := filepath.Abs(defaultStore); err == nil && want == directory {
			return directory, false
		}
	}
	return directory, true
}

// invokedName shortens an executable to its base name only when PATH resolves
// that name to the same file, so the shortened command still runs.
func invokedName(executable string) string {
	name := filepath.Base(executable)
	resolved, err := exec.LookPath(name)
	if err != nil {
		return executable
	}
	want, err := os.Stat(executable)
	if err != nil {
		return executable
	}
	got, err := os.Stat(resolved)
	if err != nil || !os.SameFile(want, got) {
		return executable
	}
	return name
}

// noticeWord quotes s for a POSIX shell only when it holds a character the
// shell would treat specially.
func noticeWord(s string) string {
	if s != "" && !strings.ContainsFunc(s, func(r rune) bool {
		return (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') && !strings.ContainsRune("_@%+:,./-", r)
	}) {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", "'\"'\"'") + "'"
}
