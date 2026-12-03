// Command kyl runs an inline terminal conversation or a headless Ky owner.
package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/kybernata/ky/application"
	"github.com/kybernata/ky/internal/buildinfo"
	"github.com/kybernata/ky/lean"
)

// version, commit and date are set with -ldflags (-X main.version and so on)
// by the Makefile; the Nix package uses the same names.
var (
	version = "dev"
	commit  = "unknown"
	date    = "unknown"
)

func main() {
	info := buildinfo.Info{Name: "kyl", Version: version, Commit: commit, Date: date}
	if handled, err := buildinfo.Handle(os.Args[1:], info, os.Stdout); handled {
		if err != nil {
			_, _ = fmt.Fprintln(os.Stderr, "kyl:", err)
			os.Exit(1)
		}
		return
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM)
	defer stop()
	if err := lean.Run(ctx, os.Args[1:], application.Spec{}, os.Stdin); err != nil {
		_, _ = fmt.Fprintln(os.Stderr, "kyl:", err)
		os.Exit(1)
	}
}
