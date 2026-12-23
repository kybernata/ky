# Public application composition

**Date**: 2026-12-08

**Status**: implemented

---

## Overview

`github.com/kybernata/ky/app` runs the same foreground runtime and TUI for Ky and
branded clients. Ky's executable calls `app.Run(context.Background(), args,
app.Spec{})`. A branded client supplies `Spec.Assets` and optionally `Spec.Extend`.
`github.com/kybernata/ky/application` owns these terminal-neutral types; all the
original `app` type names remain aliases, and `app.Run` remains the full-interface
entry point. Existing Xy clients need no source changes. The engine, store,
provider loop, compaction and frontend implementations stay internal. There is
no dynamic Go plugin loader or second scheduling loop. Configured executable
observers use a separate passive binding, described in
[executable extensions](executable-extensions.md).

**Related Documents**:

- [Architecture overview](../architecture/overview.md)
- [Application registry](application-registry.md)
- [Compiled observation plugins](observation-plugins.md)
- [Executable extensions](executable-extensions.md)
- [Public configuration and assets](asset-resolution.md)
- [Configuration merge and application precedence](configuration.md)
- [Provider-owned models and budgets](provider-models.md)

---

## Full and lean frontends

`github.com/kybernata/ky/lean` exposes
`Run(ctx context.Context, args []string, spec application.Spec, input io.Reader) error`.
It uses the shared assembly for an inline transcript, or `--headless` for native
API-only ownership. A nil input defaults to stdin; headless never reads it.
Unlike `app.Run`, lean writes the inline transcript to `Spec.Stdout` (default
stdout). `Spec.Stderr` receives startup/flag diagnostics in either frontend.
Import `application` plus `lean`, not `app`, when building a client without the
full TUI: importing `app` also brings in its TUI dependency graph.

In inline mode the caller retains ownership of input. Files, pipes and terminals
use interruptible reads where supported; a custom blocking `io.Reader` must
itself unblock on caller cancellation so shutdown can join the read goroutine.
Headless does not have this requirement because it never starts a reader.

## Small public boundary

```go
func Run(ctx context.Context, args []string, spec Spec) error

type Spec struct {
    Assets asset.Options
    Extend func(Services) (Extensions, error)
    Stdout io.Writer
    Stderr io.Writer
}

type Services struct {
    Assets *asset.Resolver
    Config *config.Config
    Settings config.Settings
}

type Extensions struct {
    Compose func(context.Context, RunContext) (Context, error)
    Tools []Tool
    Plugins []Plugin
}
```

`Assets.Name` is the application name, config/state namespace, environment prefix
and composer label. The zero spec selects `ky` and Ky's embedded defaults; a nil
embedded-layer slice selects those same defaults even for another name. To
override or add embedded files, pass ordered layers explicitly, including
`assets.FS` when inheriting Ky files. Resolution remains per file; an overridden
default YAML file must retain the common settings you want. This does not
implicitly rename the credential variable inside that file. The name
`ky-applications` is reserved for the [application registry](application-registry.md)
and `asset.New` refuses it.

`Extend` runs once after effective settings and saved-conversation selection,
before native listening or foreground work. `Config` is merged file data (including
private sections); `Settings` reflects actual flag/environment/file selection,
including the saved model on resume. Neither contains the provider's credential
value. The caller owns clients/resources captured by Compose/Tools and closes
them after `Run` returns; plugins can instead pair execution setup and cleanup
as described in [compiled observation plugins](observation-plugins.md). Registration errors are returned, not process exits.

`Stdout` and `Stderr` are diagnostic/JSON writers, defaulting to process writers.
They do not redirect the TUI: it still owns the foreground terminal. Canceling
the caller context gracefully stops the TUI, then cancels and joins engine work
and closes native discovery/history resources. Private handlers must honor their
context; this cannot forcibly stop an arbitrary Go callback that ignores it.

## Configuration, state and resume

The existing CLI and compaction controls are preserved. Supported environment
variables use the uppercase application prefix: `KY_PROVIDER`, `KY_BASE_URL`, `KY_MODEL`,
`KY_MESSAGING_PORT` for Ky; `XY_…` for Xy. Explicit flags win, followed by supported
nonempty environment values, user YAML, then embedded defaults. Empty key/port
flags and zero output flags are explicit. `--system-prompt` selects a template
asset; it otherwise comes from `system_prompt` configuration.

Scalars are captured at startup. File `provider` and `model` default new conversations only;
resume keeps the saved pair and directory unless CLI/environment explicitly
selects another. `--model` never discards a provider; `--provider ''` selects
direct routing explicitly. Named definitions come from optional `models.yaml`,
resolved as one asset file. `Services.Settings` includes the effective provider,
model and connection without credentials. Named model defaults, or a direct
connection's current `model_budgets` entry, supply request/compaction defaults;
explicit size flags, including zero, win. The common
`max_output` is used when the entry omits it. See [per-model budgets](provider-models.md#per-model-budgets).
Reopening starts no inference. `--help`, `--list` and
`--history` bypass provider/config/prompt/extension initialization, so a broken
private client setup does not prevent history recovery.

`--list-models` loads only the optional definitions, not common config, history,
extensions or a frontend. `--print-models-example` resolves only the shipped
`examples/models.yaml` through the installed and embedded layers and writes it out, so
an application can replace that one asset with its own annotated example; it loads no
definitions and creates no
store. See [provider-owned models](provider-models.md)
for the two-file format, precedence and deferred protocol/authentication work.

Default histories are `$XDG_STATE_HOME/<name>` or `~/.local/state/<name>`.
`--store` remains explicit, and no histories are migrated. Native discovery and
protocols remain shared between Ky and Xy under the existing OS-account runtime
directory. Separate histories are not a sandbox or separate access grants.
Each owner reports its application name as `application` in its native
state, so a reader of the shared directory can tell Xy owners from Ky owners.

## Composition is once per work run

The selected system asset is resolved and rendered with Go `text/template`, using
`AppName` and the saved conversation `Directory`, at the start of each work run.
Missing template fields fail that run rather than falling back to another asset.
`Compose(ctx, RunContext{Directory, Base})` then returns the complete `Context`:
nonempty `Instructions` plus optional reference `Documents`. Each `Document`
carries `Name`, rendered `Text`, `Source` and optional `Path`. Retain `Base` to
inherit instructions or replace them intentionally; there is no hidden merge.

Reference documents are appended in order using `Reference document: <name>`
delimiters. These delimiters are presentation, not protection against prompt
injection. Callbacks supply origin metadata; Ky computes hashes over the actual
captured composition and final system text. Both are retained in append-only
`prompt` records. Private text is therefore present in saved history and model
requests; ephemeral mode retains it only for the owner lifetime locally.

Composition stays fixed across the run's tool/provider continuations. It covers
instructions and reference documents, not tool schemas: the `prompt` record does
not store tool definitions, so a resumed conversation gets the current tool set
and descriptions on its next request, and history does not show which tools an
earlier run saw. When the conversation directory now denotes a different
directory than at creation, Ky appends a "Working directory notice" after the
composed text, whatever the prompt source, so the text hash changes too. The next
work run re-reads assets, including after resume. Configuration must be reloaded
by reopening the application to change scalar settings or which asset name is
selected. Idle compaction uses the last captured work text without calling the
composer. Historical captures never become additional system messages. The TUI
marks changed composition hashes with “Instructions changed for this run” without
printing the private text. Changed origins can trigger this notice even when the
rendered words match. Provenance is evidence, not a model-adherence guarantee.

## Private tools participate in the existing loop

`Tool{Name, Description, Parameters, Run}` registers a function schema and handler
together before work. `Parameters` is raw JSON with top-level `type: object`.
Registrations require nonempty unique names and non-nil handlers; names belonging
to either built-in messaging backend are reserved. Selecting a messaging port
does not erase private tools or replace built-ins. The built-in set can grow,
and a new built-in reserves its name: `search` and `grep` are built-ins, so an
application that registered a private tool with either name now fails
`ConfigureTools` with "duplicate or reserved tool name". A private variant of a
built-in needs its own name; it cannot replace the built-in.

The handler receives `Call{Directory, RunID, ToolID, Arguments}` and a cancellable
context. Ky rejects non-object argument JSON; the handler owns typed validation,
required properties and business rules. Advertising a JSON Schema is not generic
schema enforcement. Results and errors go through the same correlated tool
history, UI and provider continuation as built-ins. `tool_start` is stored before
the handler; errors become tool results, not automatic retries. Closing or
resuming does not replay a private tool. Preserve operation identities when
reconciling an uncertain external effect: returning an error does not prove the
effect never occurred. Tools retain trusted OS-account access and current policy;
no new approval/quota layer or parallel execution is introduced.

## Runnable branded example

[`examples/xy`](../../examples/xy/main.go) embeds a complete default YAML, system
template and fictional company data; it inherits the remaining Ky asset files,
composes reference context, and registers `company_part`. It imports only public
packages and can be copied into an independent Go module pinned to a tested Ky
revision. It is not a private company application or a company-system integration.

Build with `go build -o .amp/bin/xy-example ./examples/xy`. `--help` needs no
provider. For deliberate inference, use the intended endpoint/model via `XY_…`
or `~/.config/xy/config.yaml` and the named credential variable, exactly as with
Ky. Users can override `prompts/system.md` and `company/context.md` under their
Xy config tree without rebuilding; Ky's user tree is not searched. The example catalog
`examples/models.yaml` is the shipped asset users cannot override, because it is printed
for copying and never loaded.

## Revision History

| Version | Date | Changes |
| --- | --- | --- |
| 1 | 2026-12-08 | Initial version |
