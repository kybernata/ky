// Package lean runs Ky without the full terminal interface. Application
// composition uses the same neutral types as the full app facade.
package lean

import (
	"context"
	"flag"
	"io"
	"os"
	"os/signal"

	"github.com/kybernata/ky/application"
	"github.com/kybernata/ky/extensions/herdr"
	"github.com/kybernata/ky/internal/assembly"
	"github.com/kybernata/ky/internal/harness"
	"github.com/kybernata/ky/internal/inline"
)

// Run runs an inline conversation, --headless native owner, or offline command.
// It does not own the supplied input; cancellation must be supported by the
// reader if the caller supplies something other than a file/terminal.
func Run(ctx context.Context, args []string, spec application.Spec, input io.Reader) error {
	if input == nil {
		input = os.Stdin
	}
	out := spec.Stdout
	if out == nil {
		out = os.Stdout
	}
	var headless, plain bool
	return assembly.Run(ctx, args, spec, assembly.Frontend{
		Kind:    "lean",
		Plugins: []application.Plugin{herdr.Plugin()},
		Flags: func(f *flag.FlagSet) {
			f.BoolVar(&headless, "headless", false, "serve the native API without reading stdin or initializing a terminal")
			f.BoolVar(&plain, "plain", false, "disable inline color and animated progress")
		},
		RequireNative: func() bool { return headless },
		Run: func(ctx context.Context, e *harness.Engine, name string) error {
			if headless {
				ctx, stop := signal.NotifyContext(ctx, os.Interrupt)
				defer stop()
				<-ctx.Done()
				return nil
			}
			return inline.Run(ctx, e, name, input, out, plain)
		},
	})
}
