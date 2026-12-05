# Public application composition

`github.com/kybernata/ky/app` runs the same foreground runtime and TUI for Ky and
branded clients. Ky's executable calls `app.Run(context.Background(), args,
app.Spec{})`. A branded client supplies `Spec.Assets` and optionally `Spec.Extend`.
`github.com/kybernata/ky/application` owns these terminal-neutral types; all the
original `app` type names remain aliases, and `app.Run` remains the full-interface
entry point. Existing Xy clients need no source changes. The engine, store,
provider loop, compaction and frontend implementations stay internal. There is
no runtime plugin loader or second scheduling loop.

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
implicitly rename the credential variable inside that file.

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

### Local ephemeral private input

Trusted compiled tool handlers also receive
`Call.RequestPrivateInput(ctx, prompt) (string, error)`. It asks the attached
local terminal operator for one value, without putting that value in the tool
schema, arguments, normal composer, model request, tool result or saved history.
This does not register a generic model-facing secret-reading tool. Stock built-in
tools do not request private input; applications opt in by using the callback in
their own trusted handlers. Keep the prompt non-secret and return only a safe
operation status, never the answer or an error containing it.

For example, this complete application registers a synthetic-only tool through
`Spec.Extend`. The input is not a tool parameter. When the model invokes the
tool, Ky asks the local operator for the value and returns only the fixed check
result to the model. It does not perform an external operation or use credentials.

```go
package main

import (
    "context"
    "encoding/json"
    "fmt"
    "os"

    "github.com/kybernata/ky/app"
)

func main() {
    err := app.Run(context.Background(), os.Args[1:], app.Spec{
        Extend: func(app.Services) (app.Extensions, error) {
            return app.Extensions{Tools: []app.Tool{{
                Name: "synthetic_input_check",
                Description: "Ask the local operator for synthetic test input and report whether it matches the demo marker. Use only when the operator requests this demonstration. No credential or external operation is involved.",
                Parameters: json.RawMessage(`{"type":"object","properties":{},"additionalProperties":false}`),
                Run: func(ctx context.Context, call app.Call) (string, error) {
                    value, err := call.RequestPrivateInput(ctx,
                        "Synthetic demo: enter SYNTHETIC-DEMO-ONLY; do not enter credentials")
                    if err != nil {
                        return "Input unavailable or canceled; check not performed.", nil
                    }
                    if value != "SYNTHETIC-DEMO-ONLY" {
                        return "Synthetic input did not match.", nil
                    }
                    return "Synthetic input matched; value withheld.", nil
                },
            }}}, nil
        },
    })
    if err != nil {
        _, _ = fmt.Fprintln(os.Stderr, err)
        os.Exit(1)
    }
}
```

This example uses the application's ordinary provider configuration; launching
it and asking the model to invoke the tool may make provider calls. A match result
is deliberately disclosed for this synthetic marker. A real consumer must decide
which operation results are safe to disclose, keep the value inside the intended
operation, and avoid returning raw downstream errors or logging sensitive data.
Do not put the value in model context, process arguments/environment or a file.

The full and inline terminal frontends announce the requesting tool. **Ctrl+S**
opens a separate masked editor; the ordinary unsent draft stays untouched. Enter
delivers, Ctrl+C cancels private input (Esc also cancels in the full interface).
In the full interface, requester and purpose wrap without truncation. Use ↑/↓,
PgUp/PgDn, Home/End or the mouse wheel to inspect the entire form when it exceeds
the terminal height; the bottom line shows the visible row range. Scrolling does
not edit or submit input. At a one-row terminal height, the row is reserved for
form content and the scroll hint is omitted.
After delivery or cancellation, the private editor discards additional input
until an explicit Ctrl+S returns to the conversation. Bracketed paste never
submits. Headless, redirected input or redirected output has no answer surface
and returns an unavailable error; there is no `/dev/tty` or native-API fallback.

Ky assigns the request ID and binds it to this execution, run, tool call and
registered consumer. An answer is delivered at most once, to that exact live
request; wrong, duplicate, canceled or late answers are refused. Cancellation,
frontend detach and owner shutdown end a pending request. The callback expires
when its handler returns. Requests and answers are memory-only, never restored
or replayed on resume. Delivery is not evidence that the consumer completed its
operation; existing uncertain-effect rules still apply. Handlers make requests
sequentially, as the runtime executes tools sequentially.

**Trust boundary:** the consumer, Ky process, terminal and OS account are trusted.
The consumer receives plaintext and can leak it if incorrectly written; Ky does
not scrub arbitrary tool output or revoke existing tool permissions. No durable
secret store, environment injection, credential proxy/broker, private-file grant,
remote routing or secret-answer native endpoint is added. There is no promise of
memory zeroization, protection from swap/core dumps/terminal instrumentation,
or isolation from malicious agent-controlled same-account execution. Such
isolation requires a separate protected credential holder and a constrained
operation interface, not another masked prompt.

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

This surface supplies no mutation/control authority, prompt/tool payloads,
interception hooks, installation manager or executable protocol. A future
executable binding can adapt these detached facts and lifetime rules without
exposing the engine/store graph. Compiled applications pin a compatible Ky Go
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
