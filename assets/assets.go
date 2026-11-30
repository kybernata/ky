// Package assets provides Ky's embedded defaults for independent applications.
package assets

import "embed"

// FS contains config.default.yaml, prompts/system.md and examples/models.yaml.
// Applications can put their own filesystem ahead of this one without replacing the
// whole tree, per file: a brand layer holding only examples/models.yaml changes the
// printed catalog example and nothing else.
//
//go:embed config.default.yaml prompts/system.md examples/models.yaml
var FS embed.FS
