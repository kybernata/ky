// Command ky runs the foreground coding harness or reads saved conversations.
package main

import (
	"context"
	"fmt"
	"os"

	"github.com/kybernata/ky/app"
)

func main() {
	if err := app.Run(context.Background(), os.Args[1:], app.Spec{}); err != nil {
		_, _ = fmt.Fprintln(os.Stderr, "ky:", err)
		os.Exit(1)
	}
}
