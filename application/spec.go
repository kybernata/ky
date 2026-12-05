// Package application defines terminal-neutral application composition.
package application

import (
	"context"
	"encoding/json"
	"io"

	"github.com/kybernata/ky/asset"
	"github.com/kybernata/ky/config"
)

// Spec supplies application identity and extensions, not a replacement runtime.
// A zero Spec selects Ky's embedded defaults and process diagnostic writers.
type Spec struct {
	Assets asset.Options
	Extend func(Services) (Extensions, error)
	Stdout io.Writer
	Stderr io.Writer
}

// Services contains file configuration and effective invocation settings.
// Credentials are never included; KeyEnv names the variable the provider reads.
type Services struct {
	Assets   *asset.Resolver
	Config   *config.Config
	Settings config.Settings
}

// Extensions are fixed before work starts. Compose runs once per work run;
// tool handlers run under the existing execution and history lifecycle.
type Extensions struct {
	Compose func(context.Context, RunContext) (Context, error)
	Tools   []Tool
	Plugins []Plugin
}

// Document carries rendered instructions or reference text with its origin.
type Document struct {
	Name   string
	Text   string
	Source string
	Path   string
}

// Context is the complete composition. References supplement Instructions.
type Context struct {
	Instructions Document
	Documents    []Document
}

// RunContext supplies the saved conversation directory and freshly rendered base.
type RunContext struct {
	Directory string
	Base      Context
}

// Tool registers its schema and handler together. Parameters must describe an
// object; the handler owns typed argument validation and any external effects.
type Tool struct {
	Name        string
	Description string
	Parameters  json.RawMessage
	Run         func(context.Context, Call) (string, error)
}

// Call identifies this tool attempt. An error does not prove no effect occurred;
// handlers should retain these identities when reconciling external operations.
type Call struct {
	Directory string
	RunID     string
	ToolID    string
	Arguments json.RawMessage
	// RequestPrivateInput asks the local terminal operator for an ephemeral
	// value, bound to this handler invocation. Headless/redirected sessions
	// return an unavailable error. The prompt must contain no secrets.
	// The trusted handler must not return, log, persist, or otherwise expose
	// the answer through model-visible output. This is not an OS sandbox.
	RequestPrivateInput func(context.Context, string) (string, error) `json:"-"`
}
