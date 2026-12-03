// Package buildinfo reports the identity stamped into the ky and kyl binaries.
package buildinfo

import (
	"fmt"
	"io"
)

// Info is the build identity. The mains fill it from -ldflags
// (-X main.version, main.commit, main.date), so a Makefile build and a Nix
// build use the same variable names.
type Info struct {
	Name    string
	Version string
	Commit  string
	Date    string
}

// Line returns the single identity line: "<name> <version> (commit <commit> <date>)".
func (i Info) Line() string {
	return fmt.Sprintf("%s %s (commit %s %s)", i.Name, i.Version, i.Commit, i.Date)
}

// Handle answers `version` and `--version` when, and only when, that is the
// first argument. It needs no store, provider, config or terminal. It reports
// whether it handled the arguments; the caller then stops without starting the
// application, exiting non-zero only if err is non-nil. Extra arguments are an
// error. The line is written in one call, so a reader that exits early cannot
// raise SIGPIPE between writes.
func Handle(args []string, info Info, w io.Writer) (handled bool, err error) {
	if len(args) == 0 || (args[0] != "version" && args[0] != "--version") {
		return false, nil
	}
	if len(args) > 1 {
		return true, fmt.Errorf("%s takes no arguments", args[0])
	}
	_, err = io.WriteString(w, info.Line()+"\n")
	return true, err
}
