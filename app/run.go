// Package app runs the full Ky application with its terminal interface.
package app

import (
	"context"

	"github.com/kybernata/ky/application"
	"github.com/kybernata/ky/extensions/herdr"
	"github.com/kybernata/ky/internal/assembly"
	"github.com/kybernata/ky/internal/tui"
)

type (
	// Spec supplies application identity and extensions.
	Spec = application.Spec
	// Services contains effective configuration and assets.
	Services = application.Services
	// Extensions supplies composition, private tools and compiled plugins.
	Extensions = application.Extensions
	// Document retains composed text and provenance.
	Document = application.Document
	// Context contains instructions and references.
	Context = application.Context
	// RunContext identifies the current composition input.
	RunContext = application.RunContext
	// Tool registers a private tool schema and handler.
	Tool = application.Tool
	// Call identifies a private tool attempt.
	Call = application.Call
)

// Run runs the full application or reads saved conversations. The caller closes
// resources captured by Compose/Tools after Run; plugins pair their own cleanup.
func Run(ctx context.Context, args []string, spec Spec) error {
	return assembly.Run(ctx, args, spec, assembly.Frontend{
		Kind: "full", Run: tui.RunApplication, Plugins: []application.Plugin{herdr.Plugin()},
	})
}
