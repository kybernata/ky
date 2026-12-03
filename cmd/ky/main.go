// Command ky runs the foreground coding harness or reads saved conversations.
package main

import (
	"context"
	"fmt"
	"os"

	"github.com/kybernata/ky/app"
	"github.com/kybernata/ky/internal/buildinfo"
)

// version, commit and date are set with -ldflags (-X main.version and so on)
// by the Makefile; the Nix package uses the same names.
var (
	version = "dev"
	commit  = "unknown"
	date    = "unknown"
)

func main() {
	info := buildinfo.Info{Name: "ky", Version: version, Commit: commit, Date: date}
	if handled, err := buildinfo.Handle(os.Args[1:], info, os.Stdout); handled {
		if err != nil {
			_, _ = fmt.Fprintln(os.Stderr, "ky:", err)
			os.Exit(1)
		}
		return
	}
	if err := app.Run(context.Background(), os.Args[1:], app.Spec{}); err != nil {
		_, _ = fmt.Fprintln(os.Stderr, "ky:", err)
		os.Exit(1)
	}
}
