// Command kyl runs an inline terminal conversation or a headless Ky owner.
package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/kybernata/ky/application"
	"github.com/kybernata/ky/lean"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM)
	defer stop()
	if err := lean.Run(ctx, os.Args[1:], application.Spec{}, os.Stdin); err != nil {
		_, _ = fmt.Fprintln(os.Stderr, "kyl:", err)
		os.Exit(1)
	}
}
