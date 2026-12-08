# Public application composition

`github.com/kybernata/ky/app` runs the same foreground runtime and TUI for Ky and
branded clients. Ky's executable calls `app.Run(context.Background(), args,
app.Spec{})`. A branded client supplies `Spec.Assets` and optionally `Spec.Extend`.
`github.com/kybernata/ky/application` owns these terminal-neutral types; all the
original `app` type names remain aliases, and `app.Run` remains the full-interface
entry point. Existing Xy clients need no source changes. The engine, store,
provider loop, compaction and frontend implementations stay internal. There is
no dynamic Go plugin loader or second scheduling loop. Configured executable
observers use a separate passive binding described below.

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
`ky-applications` is reserved for the [application registry](#application-registry)
and `asset.New` refuses it.

`Extend` runs once after effective settings and saved-conversation selection,
before native listening or foreground work. `Config` is merged file data (including
private sections); `Settings` reflects actual flag/environment/file selection,
including the saved model on resume. Neither contains the provider's credential
value. The caller owns clients/resources captured by Compose/Tools and closes
them after `Run` returns; plugins can instead pair execution setup and cleanup
as described below. Registration errors are returned, not process exits.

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
`max_output` is used when the entry omits it. See [per-model budgets](public-services.md#per-model-budgets).
Reopening starts no inference. `--help`, `--list` and
`--history` bypass provider/config/prompt/extension initialization, so a broken
private client setup does not prevent history recovery.

`--list-models` loads only the optional definitions, not common config, history,
extensions or a frontend. `--print-models-example` resolves only the shipped
`examples/models.yaml` through the installed and embedded layers and writes it out, so
an application can replace that one asset with its own annotated example; it loads no
definitions and creates no
store. See [provider-owned models](public-services.md#provider-owned-models)
for the two-file format, precedence and deferred protocol/authentication work.

Default histories are `$XDG_STATE_HOME/<name>` or `~/.local/state/<name>`.
`--store` remains explicit, and no histories are migrated. Native discovery and
protocols remain shared between Ky and Xy under the existing OS-account runtime
directory. Separate histories are not a sandbox or separate access grants.
Each owner reports its application name as `application` in its native
state, so a reader of the shared directory can tell Xy owners from Ky owners.

## Application registry

Each Ky-based application records one lasting entry for its namespace, so a
tool can find variants that are not running (for example, to write a
`config.d` fragment). The registry is a documented JSON contract. Consumers
read the files directly and do not import the Ky module.

Find the registry folder from the environment:
`$XDG_STATE_HOME/ky-applications/`, or `~/.local/state/ky-applications/` when
`XDG_STATE_HOME` is empty. This is the same state base as the default history
store, but not a namespace store; `ky-applications` is a reserved namespace
name. Each namespace has one entry, `<name>.json`. Read only `*.json` files;
the lock (`<name>.lock`) and the temporary files (`.<name>.json.tmp-*`) never
end in `.json`, so every `*.json` file is a complete entry. The folder has mode
0700 and entries have mode 0600.

```json
{
  "schema": 1,
  "application": "xy",
  "config_dir": "/home/u/.config/xy",
  "config_d": "/home/u/.config/xy/config.d",
  "state_dir": "/home/u/.local/state/xy",
  "ky_version": "v0.5.0",
  "capabilities": ["config.d", "mcp.servers", "skills.sources"],
  "binaries": [
    {"path": "/home/u/.local/bin/xy", "frontend": "full"},
    {"path": "/home/u/.local/bin/xyl", "frontend": "lean"}
  ]
}
```

- `schema`: integer contract version, now 1. A new field does not change it; a
  changed meaning or a removed field does. Ignore fields you do not know.
- `application`: the namespace (`Assets.Name`), which is also the file name.
  The full and lean frontends of one application share one entry.
- `config_dir`: the absolute user configuration folder that the asset resolver
  reads for this namespace, including a non-default `ConfigHome`.
- `config_d`: the absolute `config.d` folder that configuration loading reads.
  The folder may not exist yet.
- `state_dir`: the absolute default history folder,
  `$XDG_STATE_HOME/<name>`. A per-run `--store` does not change it.
- `ky_version`: the Ky Go module version from the binary's build information:
  the main module version for Ky, the `github.com/kybernata/ky` dependency
  version for a variant. It is `(devel)` for an unversioned build of Ky itself
  or for a variant that replaces Ky with a local folder, and empty when the
  build information is unavailable.
- `capabilities`: names of the facilities this build supports. Check for each
  name you need; never infer one from `ky_version`. Names in schema 1:
  `config.d` (lexical `config.d/*.yaml` fragments), `mcp.servers`
  (`mcp.servers` configuration) and `skills.sources` (`skills.sources`
  configuration).
- `binaries`: one `{path, frontend}` object for each executable that recorded
  this entry, sorted by `path`. `path` is the invoked executable path made
  absolute, not the resolved symlink target. `frontend` is `full` (`app.Run`)
  or `lean` (`lean.Run`).

An application writes its entry on a normal run, after asset resolution and
configuration loading succeed. `--help`, `--list`, `--history`,
`--list-models`, `--print-models-example`, `--explain-config`,
`debug-recent-errors`, `cleanup-runtime`, `retained-history`, `mcp …` and
`paths` never write it. A writer holds the lock, merges its own binary into `binaries`,
drops listed binaries whose path no longer exists, and replaces the file with
a rename. It rewrites the file only when the content changes, so the entry has
no "last seen" time. The other fields come from the most recent writer. A
writer leaves an entry with a higher `schema` unchanged. A registry failure
never stops the application: it prints one diagnostic and continues.

Every field is self-reported. Treat an entry as a suggestion, not as an
identity proof or an access grant. An entry can outlive its application; check
that a listed binary still exists before you rely on it.

### Self-description before the first run

A binary can describe itself before it has a registry entry:
`<binary> paths --json` (for example `ky paths --json` or `xyl paths --json`)
prints one JSON document with the same `schema` and fields as the registry
entry, except that one `executable` object (`{path, frontend}`) for the binary
that answered replaces the `binaries` list. The command is offline and
side-effect free: it opens no history store, registry, native discovery
directory, provider or MCP connection. It resolves paths from the asset options
only and does not load configuration, so a broken `config.yaml` changes neither
its output nor its exit status. `--json` is required; it is the only output
format.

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

## Compiled observation plugins

`Plugins` registers trusted Go packages, not dynamic Go shared objects or
filesystem-discovered code. Each registration has a unique nonempty name and
Start function. Both frontends bundle `extensions/herdr`; names must also be
unique across bundled and application plugins. Compose and Tools are unchanged.

```go
type Plugin struct {
    Name string
    Start func(context.Context, Execution) (Observer, error)
}

type Observer struct {
    Run func(context.Context, Feed) error
    Close func(context.Context) error
}

type Feed interface {
    Next(context.Context) (Update, error)
}
```

Start runs once after native startup has been attempted and before the frontend
runs. Native listening can be unavailable in frontends where it is optional;
Start is not proof that a socket exists. `Execution` supplies the application
name, qualified native `Target{Store, Conversation, Execution}`, directory,
new/resumed origin and a nonsecret `ResumePlan`. Resume opens saved history with
a new execution; it does not restore in-flight tools or queue work. An unavailable
recipe has an explanatory `Unavailable` value and must not be used. Recipes
include executable, directory and detached args, not a shell command or secrets.

Start returns an empty Observer when inactive. Inactive plugins receive no feed
or observer goroutine; with no active observers the host starts no sampling
timer. A Close-only observer can own resources without sampling. Setup errors
are diagnosed and leave that integration unavailable; Start must clean up any
partial acquisition before returning an error. Registration-shape errors instead
fail startup before invoking any plugin.

Run receives a metadata-only sampled feed. The first Next returns a synchronized
current Snapshot even when consumption starts late. Later snapshots include
activity, compaction activity, phase, held/error indicators, title/revision and
model/provider, along with the captured execution and an opaque publication
cursor. All views are detached; mutating one cannot alter native state or another
observer. Calls to Next are serial within an observer.

One 500 ms sampler supplies independent latest-state mailboxes. A slow consumer
cannot block the scheduler or another consumer. Overwritten publications produce
Gap with the last delivered cursor, followed by a fresh synchronized Snapshot.
Cursors order publications in this execution, not history or title revisions.
Unchanged samples can repeat; short transitions can be missed even without a
Gap. This is not a durable event log or a run/tool/message outcome feed. Use
native receipts/history for admission, inclusion and outcomes, retaining original
operation keys and uncertainty rather than inferring success from idle state.

Run errors detach that observer with a diagnostic, without stopping Ky or
automatically restarting/replaying the callback. Returning from Run does not
call Close or prove owner shutdown. On orderly application return the host
cancels and joins observation, then invokes successful registrations' Close
functions in reverse order, before closing native/engine ownership. Each Close
receives a fresh one-second context; cleanup failures are diagnosed. This is
best-effort resource cleanup, not a final engine-settlement event. Crashes cannot
run it. Start, Run and Close must cooperate with cancellation: in-process Go
code cannot be forcibly stopped or isolated from memory, secrets or panics.

This compiled surface supplies no mutation/control authority, prompt/tool
payloads, interception hooks or installation manager. The separately negotiated
[executable binding](executable-extensions.md) adapts these detached facts and
lifetime rules without exposing the engine/store graph or changing this API.
Compiled applications pin a compatible Ky Go
module revision and rebuild. See [`extensions/herdr`](../extensions/herdr/herdr.go)
for a complete consumer using only this public boundary, and
[Herdr presence](../README.md#herdr-agent-presence) for automatic activation.

Plugins may call optional `Execution.ReportStatus(IntegrationStatus)` from
Start, Run or Close. The host binds the item name to the registration, copies
the value, and replaces only that plugin's execution-local snapshot. The sink
is safe to call concurrently and supplies no submission/tool authority. It can
be nil in another host. Merely reporting status does not start a feed/timer;
an unattached plugin can continue returning an empty Observer without reporting.
Do not include secrets. Local reason text may contain paths; translators must
not forward it by default. See [native status](native.md#current-integration-status).

## Runnable branded example

[`examples/xy`](../examples/xy/main.go) embeds a complete default YAML, system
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

## Future draft editor boundary

`internal/assembly` owns configuration, extensions, store/engine and native API
lifetime. It accepts an internal frontend runner; it imports neither frontend.
`app` selects the existing full TUI; `lean` selects headless waiting or inline
input/output. Native wire protocols and saved data are unchanged.

Within inline, the unsent draft and input reader belong to the frontend, separate
from engine observation and command admission. Only explicit submission calls
the existing scheduler with a complete immutable message and original operation
identity. A future editor can replace cooked input and add draft redraws to the
single output coordinator without changing the engine, native API, storage or
application composition. Editing during output will require cursor-aware
redrawing and revised signal/input handling in that frontend; it is not already
implemented or a zero-cost option. No speculative public editor/event framework
is introduced now.

The inline observer batches original history with a synchronized live-state
snapshot and output boundary. That boundary distinguishes assistant exchanges
within the same run, so streamed prefixes are reconciled with committed messages
across tool continuations. This is an internal presentation helper, not a new
native incremental/event API. Original history and native receipts remain the
source of evidence.

No public engine/store graph, arbitrary frontend SDK, hot-swapped tools, event
bus or middleware hook families are implied by these entry points. Composer and
tool callbacks execute work; they are not passive event observers.
