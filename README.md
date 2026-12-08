# ky

A small standalone foreground coding harness. Early local PoC: pre-1.0 releases are available, but this is not a complete Kybernata integration.

Selected defaults: Go, streaming OpenAI-compatible Chat Completions, explicit API-key configuration, trusted local tools without routine approvals, saved conversations, and intentional resume. No daemon starts, no extra PTY is allocated, and no account/provider fallback is selected for you. Works in the terminal you launch it from; no Herdr/tmux-specific code is required for ordinary local use.

## Install

Released binaries (`ky` and `kyl`) are built for Linux amd64 and macOS arm64. With Nix:

```sh
nix profile install github:kybernata/ky/stable
```

`stable` names the latest release. To pin a release, use its `bin-` tag:

```sh
nix profile install github:kybernata/ky/bin-vX.Y.Z
```

For the latest `main` build instead of a release, use `github:kybernata/ky/unstable` (built daily on a schedule, plus manual runs; not a release, and only the newest 10 builds stay downloadable, so pin `stable` or a `bin-` tag when you need a pin to last). [Tooling](docs/tooling.md#unstable-track) has the details.

Or with the installer, which verifies both binaries against the release's `SHA256SUMS` and installs them to `~/.local/bin` (set `KY_INSTALL_DIR` to change it, and `KY_VERSION=vX.Y.Z` to pin a release):

```sh
curl -fsSL https://github.com/kybernata/ky/releases/latest/download/ky-install.sh | sh
```

On any other platform, build from source: the Develop section below, or Go 1.26 or newer with `go build -o .amp/bin/ ./cmd/ky ./cmd/kyl` (without `-o`, Go discards the output of a multi-package build; `.amp/` is ignored). [Tooling](docs/tooling.md#releases) describes how releases are made.

## Develop

Install Nix with flakes enabled, then:

```sh
nix develop
make hooks
make check
make race
```

`.envrc` offers the same shell through direnv. [Tooling](docs/tooling.md) documents pins, hooks, CI and attribution. `make build` produces `.amp/bin/ky` (the unchanged full TUI) and `.amp/bin/kyl` (inline/headless, without Bubble Tea or other Charm packages). `ky version` and `kyl version` (or `--version`, as the only argument) print one line, `<name> <version> (commit <commit> <date>)`, without opening history, configuration or a terminal; extra arguments are an error. A plain `make build` stamps `dev` unless HEAD is described by a `vX.Y.Z` tag. Go 1.26 or newer can also build `./cmd/ky` or `./cmd/kyl` directly; Nix is development convenience, not a runtime dependency. The build checks the lightweight command's dependency graph so it cannot silently acquire the full interface.

### Shared application and public services

Independent branded applications can call `app.Run(ctx, args, spec)` to use the
same runtime and TUI with their own assets, company context and private tools.
The engine and store stay internal; there is no second loop or dynamic Go
plugin loader. Separately configured executables can use the passive observation
binding below. See [Application composition](docs/application.md) and the complete
[reference Xy client](examples/xy/main.go). The reusable `asset`, `assets` and
`config` services remain usable independently; [Public services](docs/public-services.md)
documents their resolution and merge contracts.

`application` holds the shared, terminal-neutral composition types. The original
`app.Run` and all `app` type names remain source-compatible aliases/facades for
full-interface clients such as Xy. New lightweight branded clients can call
`lean.Run` with the same specification without importing `app` or linking its TUI.

**F9** opens a read-only integration-status sheet in the full TUI. In `kyl`
(and branded inline clients such as `xyl`), submit **`/status`** for the same
local snapshot; submit **`//status`** to send literal `/status` to the model.
Status is execution-local, not history or a restart/task-success receipt.
See [status semantics](docs/native.md#current-integration-status).

### Optional terminal program status (OSC 7501)

`ky` and `kyl` report root program status by default for terminals such as
released Herdr Core v0.1.22. Use `--terminal-status=false` to opt out; restart
recipes preserve that choice. Branded full and lean applications inherit the
same default and flag. Reporting requires real terminal output and skips
`TERM=dumb`, redirected output, offline commands and `--headless`; it performs
no capability query and requires no `HERDR_*` context. Disable it if a terminal
or multiplexer mishandles OSC 7501. `--plain` and `NO_COLOR` only affect styling,
not program-status reporting.

Reports contain `app=ky`, the base64-encoded application name as display `title`,
and one state: initially `idle`, `working` during a work run or idle compaction,
`idle` on settlement/interruption, or `error` on failure. Automatic compaction
stays inside the work run's busy interval; idle maintenance has its own interval.
No `done`, progress percentage or speculative `blocked` state is reported.
Failed/interrupted queued input keeps its existing native hold semantics.
Orderly frontend cleanup sends `clear`, including when work has not yet stopped;
a killed process cannot promise that cleanup report.

Transitions are captured under the scheduler lock and drained in order by the
foreground output coordinator, including complete turns between render frames.
They do not use the plugins' 500 ms sampled feed. Full TUI reports pass through
Bubble Tea's serialized raw-output path; inline reports share the transcript and
editor coordinator. Reporting has no terminal replies to consume, and report
write failures do not fail agent work. Terminal backpressure still has the normal
frontend output limitations; this is not a durable delivery journal.

Herdr increments its turn whenever the root leaves `working`, including error,
interruption, maintenance settlement or clear. That counter is **not task success,
native admission or proof of an answer**. Native receipts/history remain the
source of truth; reports include no conversation IDs, prompts, tools, credentials
or provider data and are never saved in history. The original Herdr TUI plugin
and its inherited-context `report-agent`/metadata/release behavior are unchanged;
`--herdr=false` disables that plugin only. OSC 7577 resume is not implemented.

## Run

Set `KY_BASE_URL` to the intended API prefix (including `/v1` when applicable), `KY_MODEL` to the gateway model ID and `KY_API_KEY` in your shell or secret manager. Do not put credentials on the command line or in tracked files. ky does not load `.env` automatically. Another credential variable can be selected with `--key-env LITELLM_API_KEY`; `--key-env ''` is available for a deliberately keyless local server. No key is saved in history.

Optional `$XDG_CONFIG_HOME/ky/config.yaml` (normally `~/.config/ky/config.yaml`
on Linux) can supply `provider`, `base_url`, `model`, `key_env`, `max_output`, `messaging_port`
and `system_prompt`, plus [per-model budgets](docs/public-services.md#per-model-budgets).

Operator-owned `config.d/*.yaml` files load lexically before `config.yaml`.
Existing settings still replace top-level values; new `mcp.servers`, `extensions`
and `skills.sources` compose by entry with atomic connections/hooks/options/lists.
`ky --explain-config` (also `kyl`) shows redacted effective **file** values and
entry/field origins offline, without opening history or starting integrations.
See the [configuration foundation](docs/public-services.md#integration-configuration-foundation).
Configured standalone MCP tools and [Agent Skills](#agent-skills) are
available in both frontends. [Executable extensions](docs/executable-extensions.md)
adapt the existing sampled metadata feed through a separately negotiated Ky
stdio protocol. An explicitly configured `input.transform` interceptor can also
derive submitted text before Skills expansion; it exposes no tools or general
execution control. Passive observation remains nonblocking.

### Local MCP tools

Register an ordinary installed MCP server in operator-owned configuration, for
example `~/.config/ky/config.d/files.yaml`:

```yaml
mcp:
  servers:
    files:
      connection:
        transport: stdio
        command: /absolute/path/to/mcp-server-filesystem
        args: [/absolute/path/to/allowed/workspace]
        env:
          EXAMPLE_TOKEN:
            from_env: MY_SERVER_TOKEN
```

Use your server's actual command/arguments and environment names; the example
does not install software or define credentials. Omit `env` when not needed.
Each mapping has exactly one `value` (literal string) or `from_env` (environment
variable name). A missing reference makes only that server unavailable. Mappings
override the inherited child environment; this is not a sandbox or secret
isolation. Commands execute directly with literal arguments, without an implicit
shell, in the saved conversation workspace. Relative command paths containing a
separator resolve from the defining configuration file; bare commands use Ky's
PATH. No new provider or credential route is selected.

Servers activate on ordinary startup/reopen, not on help, history, model-list or
effective-config inspection. The existing default-enabled policy applies;
`mcp.enabled: false` disables all MCP activation, and a server's `enabled: false`
retains its definition without starting it. Standard protocol negotiation and
paginated tool discovery produce a startup snapshot. Tools use stable names
`mcp_<server-slug>_<tool-slug>_<hash>` (ASCII, at most 64 bytes; slugs truncate at
20 bytes). The hash distinguishes names that sanitize/truncate identically.
Text and structured results, including `isError`, are JSON in the existing tool
result, provider continuation and retained history channels. Ky does not elevate
server instructions or enable sampling, elicitation or custom host hooks.

An unavailable executable, negotiation/discovery failure or missing environment
reference produces a nonsecret server diagnostic and leaves other work usable.
Raw child stderr and SDK/protocol error text are deliberately not printed because
they may include credentials. Server-returned tool content is ordinary retained
content, not a sanitized diagnostic; trust the configured server accordingly.
Startup/discovery has a ten-second per-server timeout. Calls have no independent
time/turn budget: interruption sends standard cancellation. If cancellation is
stuck writing to an unresponsive process, Ky closes its local pipes after a
250 ms grace period; ordinary canceled calls leave responsive servers usable.
Shutdown closes the pipes, allows one second for EOF exit, then sends TERM and,
250 ms later, KILL before reaping the launcher. Linux/macOS signals target the
server's dedicated process group, including ordinary launcher children, not just
its direct PID. Descendants that deliberately detach into another group are not
managed; other source-build platforms only guarantee direct-child cleanup.
Cancellation or transport loss can leave an effect unknown: Ky never reconnects
or automatically replays the call. Intentional resume retains history and the
existing unknown-tool recovery semantics, not live server state. Tool-list hot
reload and same-execution reconnect are not implemented.

#### Remote Streamable HTTP tools

Remote servers use the same manager, tool identity, provider continuation and
saved-history path in full Ky, inline Kyl and headless Kyl. Register a complete
connection in `config.yaml` or `config.d/*.yaml`:

```yaml
mcp:
  servers:
    microsoft-docs:
      connection:
        transport: streamable_http
        url: https://learn.microsoft.com/api/mcp
        auth: {type: none}
```

For an already-issued bearer token use
`auth: {type: bearer, token: {from_env: DOCS_MCP_TOKEN}}`. Tokens resolve only on
activation, never during help/history/config/model inspection. Native OAuth with
durable credentials and explicit `mcp login/status/logout` is also available;
see [MCP OAuth](docs/mcp-oauth.md) for configuration, headless login and limits.
A missing token or rejected authentication leaves only that server unavailable. Inference
credentials are not reused. Use HTTPS for remote/protected traffic: explicitly
configured HTTP is supported but does not protect bearer credentials in transit.

The URL must be absolute HTTP(S), without userinfo or fragment. Nonsecret query
parameters are supported; never place credentials in a URL. Inspection redacts
the entire URL conservatively, while preserving auth mode, environment reference
and connection provenance. Redirects are not followed: configure the final
endpoint explicitly. HTTP connections forbid `command`, `args` and `env`;
stdio forbids `url` and `auth`. Replacing `connection` erases its entire previous
transport/auth record; `enabled` stays independently overlayable. Executable
extensions remain stdio-only.

Tested tool-only subset with Go MCP SDK v1.9.0: modern `2026-07-28` discovery,
request metadata and parameter-header mirroring; legacy `2025-11-25` sessionful
and sessionless negotiation; JSON and POST-SSE responses, pagination and exact
numeric input schemas. Invalid header annotations are filtered by the SDK without
losing valid neighboring tools. Microsoft Learn was separately exercised with
negotiated `2025-06-18`, one public documentation search, deterministic (not live
model) provider continuation, saved history and inference-free reopen. This is
not full-MCP compliance or qualification of every server/version. No deprecated
separate `/sse` transport, resources, prompts, standalone notification GET stream,
sampling, elicitation or roots are enabled.

HTTP 401/403 does not trigger interactive authorization or repeat a tool POST. The SDK's
implicit header-mismatch tool recall is refused; its definition refresh does not
authorize another send. The startup snapshot stays fixed; reopen to rediscover
for future work. Cancellation, truncated responses, transport errors and expired
legacy sessions retain the original call's possibly-unknown outcome and never
resend it. Legacy SSE may retrieve the original response by GET with its event
ID; that is not a new tool POST. Modern GET resumption is refused locally (SDK
retry scheduling can still delay reporting until cancellation/exhaustion).
Reopen may negotiate a new session but never replays retained tools. Failures
remain local to a call/server, not a global halt. Server result content remains
trusted-as-configured ordinary content, not privileged instructions or sanitized
diagnostics.

### Provider and model selection

Alternatively, define exact models under providers in optional
[`models.yaml`](docs/public-services.md#provider-owned-models), and set `provider`
and `model` in `config.yaml`. `--provider acme-openai --model Aboleth` selects a
pair; `--model Roc` changes only the model, retaining the provider. `--list-models`
lists definitions offline, without keys, inference or creating a history store, and
`--print-models-example` writes a commented starting catalog to stdout from the same
offline rules. An application can ship its own annotated example, which outranks the
generic one it replaces.

In the TUI, **F7 switches the provider/model pair mid-session**. The sheet lists
the offline catalog: each row pairs display names with the exact provider/model
IDs that remain the lookup names, marks the live pair `current`, and shows the
declared context window, output capacity and request defaults — undeclared
sizes read `unknown`, never zero — plus support status and the file each entry
came from. Typing filters across IDs and labels; ↑/↓ select, Enter applies,
Esc cancels, and the draft is never touched. The sheet windows the catalog to
eight rows at a time and pages as the selection passes the end; a terminal with
less room shows fewer rows and never loses the composer or the footer. On the
direct route a final row accepts a free-text model ID for the launch-resolved
endpoint and key environment, through the same validation; with no catalog
configured a catalog
route says so rather than inventing a list. The selection is
validated offline — no request, key or token is spent to switch — and while a run
is engaged the switch applies at the next model boundary, exactly where queued
input waits; the status row names the queued pair until then, and a one-line
notice names the pair that applied. Each run's `run_start` evidence still names
the pair that served it, and until the new model's first usage report the
context readout falls back to the ceiling estimate rather than showing the old
endpoint's measurement.
The new pair becomes the saved pair, so resume continues on it. Switching
re-derives `max_output` and compaction budgets from the selected definition (or
`model_budgets` on the direct route): CLI overrides are launch-scoped and are
not reapplied, while `--auto-compact` stays an owner preference across switches.
A definition-named key environment that is unset refuses the switch, and no
fallback ever runs. Refusals change nothing and are shown verbatim. `kyl` has no
switch surface: its lines stay verbatim input, and a headless owner switches
through the native `POST /v2/model` endpoint instead.
Resume retains its saved provider/model pair, not today's file defaults. Current
definitions and budgets are read on the next invocation, not during a run —
except that an in-session F7 switch updates the saved pair under execution
ownership.
There are no aliases/presets, native Anthropic/Responses transports or OAuth yet.

Explicit flags override supported nonempty environment
variables, then user YAML, then embedded defaults. `--max-output 0`, `--key-env ''`
and `--messaging-port ''` remain explicit overrides. A file model defaults **new**
conversations only; resume retains its saved model unless CLI/environment selects
another. The selected system template is resolved and rendered anew per work run,
not during help/history or merely reopening a conversation. Scalar configuration
is fixed for the invocation. See [Application composition](docs/application.md).

### Agent Skills

Both frontends discover [standard Agent Skills](https://agentskills.io/specification) only from configured named sources. There are **no implicit skill directories**. For example, an operator-owned `config.d/skills.yaml` can contain:

```yaml
skills:
  sources:
    research-pack:
      path: ~/.local/share/research/skills
    workspace:
      path: .agents/skills
  disabled: []
```

A source can name one skill directory containing `SKILL.md`, or a directory whose immediate children are skill directories. Sources and the global subsystem retain BDS-279's default-enabled composition; `skills.enabled: false`, a source's `enabled: false`, or a skill name in `skills.disabled` disables the corresponding discovery. `~` and `~/` expand to the current account's home; relative source paths resolve against the **saved conversation workspace**, including on resume, not the launch shell's directory. No recursive tree scan, project registration execution, installation or MCP activation occurs.

At execution startup/reopen Ky reads name, description and optional standard metadata from YAML frontmatter, reports malformed/missing sources without hiding valid siblings, and supplies this metadata (not instruction bodies or assets) to the model. Names follow the Agent Skills rules and match their containing directory. Unknown frontmatter fields are ignored, never executed. `compatibility` is descriptive, not a package installer; `allowed-tools` is retained as metadata and does not override Ky's existing trusted-tool policy.

Submit `/skill:inspecting inspect the release files` to load that skill's current instructions explicitly. The model can also call `load_skill` with a discovered `name` and optional `source` when relevant. Duplicate names are reported with every source/path; an unqualified load fails rather than choosing by precedence. Explicitly select with `load_skill`'s `source` argument or submit `/skill:{"name":"inspecting","source":"research-pack"} inspect the release files`. The JSON selector permits arbitrary configured source IDs, including spaces. `//skill:...` stays literal text. An unsuccessful explicit expansion supplies a no-skill-loaded diagnostic to the model and captures the error; it does not install a dependency or stop unrelated work. With skills disabled or no sources configured, no skill tool or expansion is added.

Loaded instructions carry the absolute skill directory. Resolve references such as `references/guide.md`, `scripts/check.sh` and `assets/template.txt` against that base using ordinary tools (absolute `read` paths or explicit `bash` cwd); the conversation cwd and tool permissions do not change. Assets load only when a tool reads/runs them. Missing programs/tools remain visible through ordinary tool errors or inspection, with no provisioning or second permission layer.

Ky retains the original submitted message/receipt and separately captures explicit `skill_expansion` input, source ID/path, defining config contributors, standard metadata, instruction body and SHA-256 of the loaded `SKILL.md`. Model-selected loads retain the same capture in normal tool-result history. Reopening never rereads an old capture or replays a script; new invocations read current files, and compaction summarizes the captured expanded input while preserving original records. Bundled assets themselves are not snapshotted by discovery; their ordinary tool results remain history. Older Ky binaries ignore `skill_expansion` and see the original invocation rather than reproducing the derived input.

Optional [submitted-input transformation](docs/executable-extensions.md#submitted-input-transformation) runs after admission/host-command routing and before skill expansion. Effective text selects the skill; original text, each transform and loaded-skill provenance remain immutable history. No transformed text is rerouted as a host command.

### Office LiteLLM setup

No configuration file is required. The first provider path is OpenAI-compatible **Chat Completions**, not Responses or Anthropic Messages.

| Setting | Value |
| --- | --- |
| `KY_BASE_URL` | Your LiteLLM API prefix, typically `https://your-office-gateway/v1`. ky appends `/chat/completions`; do not include that suffix yourself. |
| `KY_MODEL` | The gateway alias from your existing configuration, such as `Aboleth`, `Roc` or `Wyvern`, rather than the underlying Qwen model name. |
| `KY_API_KEY` | Your LiteLLM API key. Alternatively, keep the existing `LITELLM_API_KEY` variable and launch with `--key-env LITELLM_API_KEY`. |

From the checkout, build with `nix develop --command make build`. In Bash, configure and launch with:

```bash
export KY_BASE_URL='https://your-office-gateway/v1'
export KY_MODEL='Aboleth' # Example alias; select the one you want to use.
read -r -s -p 'LiteLLM API key: ' KY_API_KEY
printf '\n'
export KY_API_KEY
KY_BIN="$(pwd)/.amp/bin/ky"
# Change to your intended task directory before launching:
# cd /path/to/your/workspace
"$KY_BIN"
```

The hidden prompt keeps the key out of shell command history. Environment variables are inherited by tools running as your account; this is trusted local execution, not secret isolation from the bash tool. `.envrc` only activates the development shell and does not load credentials. HTTPS uses normal system certificate verification; install your office CA in the workstation's trust store if needed rather than disabling verification. There is no automatic provider/account fallback.

Provider HTTP errors include bounded OpenAI-format `error.message`, `type`, `code`
and `param` strings when available. Ky reads at most 16 KiB plus one overflow byte,
caps each displayed field at 512 escaped bytes, removes known API/session credentials
and exact echoed message text, and filters credential patterns, URLs and labeled
request dumps. Controls are escaped; raw bodies, headers and nested metadata are
not displayed or saved separately. Oversized, malformed or unrecognized bodies
are withheld. Redaction of unfamiliar provider prose is best effort, not proof
that every upstream secret format is recognizable; review diagnostics before
sharing them. Work errors may remain in ordinary history. No automatic retry is added.

### Herdr agent presence

Ky, Kyl and branded clients automatically include the compiled
[`extensions/herdr`](extensions/herdr) plugin. Inside a complete inherited Herdr
context it shows the execution in Herdr's agents panel. The shared observer host
samples activity every 500 ms, reports `working` during a run or compaction and
`idle` otherwise, and releases its agent entry on orderly exit. Native messages
and terminal input use the same activity. Idle does not mean a task succeeded.

No activation flag is needed. `HERDR_ENV=1` and nonempty `HERDR_BIN_PATH`,
`HERDR_SOCKET_PATH` and `HERDR_PANE_ID` select that exact inherited pane, never a
default session or directory-based association. Missing or incomplete context
starts no Herdr observer or sampling timer. Other active plugins can still use
the shared sampler. Legacy `--herdr` remains accepted; `--herdr=false` disables
the bundled plugin. Reporting has short timeouts;
a missing or failing Herdr does not stop Ky. State is refreshed every five
seconds and after changes; brief transitions between polls may be missed.
Native conversation titles are projected as display-only pane titles, with an
agent/short-ID fallback when untitled. Operator agent names and pane labels are
not changed. Namespaced `ky_title`, `ky_model`, optional `ky_provider` and `ky_activity`
tokens support Herdr display templates; activity may be a native phase,
`compacting`, `held`, `error` or `idle`, not a tool or delivery outcome.
Metadata refreshes every five seconds and expires after ten seconds without
refresh, rather than clearing a replacement reporter's values on exit.
Saved sessions also register structured restart-resume argv. It preserves the
invoked executable variant, absolute store and conversation ID, resolved provider
settings and compaction options, and lean frontend flags. Reopening creates a new
execution; it does not submit a prompt or replay interrupted tools. Orderly exit
releases the recipe; a Herdr restart may reopen a session still registered when
its layout was saved. This is history resume, not recovery of live process state.

Herdr requires a plain PATH command: the invoked basename must resolve to the
same executable when registering, and the restored shell must still find it.
Ephemeral sessions do not advertise resume. Herdr also rejects apostrophes,
control characters, more than 64 arguments or more than 8192 argument bytes.
An incompatible recipe is omitted silently, without disabling presence or native
work. Endpoint userinfo/query/fragment are not saved; credential values are never
copied. Resume requires the intended configuration, assets, credential environment
and executable to remain available in the restored shell; application-specific
environment is not snapshotted. Ky's tool cwd comes from the saved conversation;
Herdr owns restoration of the surrounding shell's directory.

No prompts, transcript, tool arguments/results, credential values or terminal
input are sent. The nonsecret resume settings and title are visible to Herdr and
its authorized clients and saved layout. This is not a native event stream,
new-agent launch integration or Moshi-specific hook. Dependent clients need to
update and rebuild against this Ky version to gain the flag.

Herdr's default sidebar does not show metadata titles or custom tokens. To show
them, optionally adapt its row configuration (this runtime never edits it):

```toml
[ui.sidebar.agents]
rows = [
  ["state_icon", "agent", "state_text"],
  ["$ky_title"],
  ["$ky_model", "$ky_activity"],
]
```

The shared token names apply to Ky and branded clients such as Xy. Herdr truncates
custom token values to 80 characters; the native title remains unchanged.

### Working in the terminal

Both terminal frontends use Ctrl+J as the newline fallback and retain
Shift+Enter when distinguishable. Alt+Enter remains supported, but terminal or
host bindings can intercept it before Ky receives it.

Start `.amp/bin/ky` from the intended working directory. The composer grows from one to five rows as you type and scrolls internally beyond that; Enter sends the complete draft (pasted newlines are preserved, never submitted), Ctrl+X sends it deferred until the current run ends, Alt+Enter inserts a newline, and you may edit another draft while tools run. Tab or Shift+Tab moves between the composer and history; in history, ↑/↓ select a message, tool group or tool row, ←/→ fold or unfold groups and results, Enter or Space toggles disclosure, `c` or the dimmed `copy` label copies a completed message or a recorded tool result (OSC 52 clipboard request, including failed and collapsed results; pending and empty results report instead), clicking a group or tool row outside `copy` does the same, `t` turns thinking output on or off (recorded reasoning is hidden by default — spans, group rows and the summary word — and opt-in per session; reasoning is always stored and sent back to the model regardless of this display), and Esc returns to the draft. The mouse wheel and PgUp/PgDn scroll history without changing your draft or its focus. Reading older content pauses automatic following of new output; the `↓ Latest` action or Ctrl+End returns to the bottom and resumes following. Mouse reporting is enabled while Ky runs, so terminal text selection may require Shift-drag (depending on your terminal). Ctrl+C interrupts active work or exits when idle; Ctrl+Q exits. Tools (`read`, exact-match `edit`, `write`, `bash`, `search`, `grep`) run with your OS-account access: **this is not a sandbox or a workspace permission boundary**. `search` (files by name or attribute) and `grep` (contents, RE2 patterns) walk one root in Go without a shell, do not honor `.gitignore`, never follow symlinks or enter other filesystems, and start every result with what they skipped (default excludes, hidden entries, depth limit, unreadable directories, binary files), so an empty result says where it did not look; capped results end with a cursor. `grep`'s root may also be one named regular file, which it searches even where the hidden and exclude rules would skip it; binary classification still applies. `read` classifies a file once by its first 512 bytes and shows a non-text window as a labeled hexdump instead of refusing (`view` selects `auto`, `text` or `hex`); `edit` refuses a binary-classified file unless the call passes `allow_binary`. `write` and `edit` receive text as JSON strings, which carry valid UTF-8 only: invalid byte sequences arrive as U+FFFD, so neither tool can write arbitrary bytes. `bash` refuses a recursive walk (`find`, `grep -r`, `rg`, `du`, `tree` and similar) when its root is a literal path or `cwd` that is `/`, a parent of the conversation directory, exactly a very large system tree such as `/nix/store`, `/proc` or `/usr`, or on or above a network or FUSE mount. This is a breadth tripwire, not a boundary: a root it cannot prove from the command text (a variable, a substitution, a glob, `xargs`) runs untouched. The `bash` tool runs your command as `bash -c`, resolved through `PATH` so a pinned or installed Bash wins; where no bash is on `PATH` it falls back to `sh`, and Bash-only syntax fails there. Commands have no ky-imposed timeout; interrupt attempts to kill the owned process group, not undo completed effects. When a run ends with a recorded span, history adds its own dim `Crunched for 18s · done 4:47 PM` row, indented to the gutter of the marked sections but carrying no glyph, at the point that run ended, so every run in the conversation reports its own pacing. The figure is that run's recorded span read back from saved history, so it survives closing and reopening ky, and it measures the work loop being engaged — provider latency, tool execution and history capture alike. It is not model time. A run whose record carries no usable timing contributes no row rather than `0s`, and the status row carries only live activity, never a settled figure.

The `copy` label appears while hovering anywhere in its message or tool-result block, or while that item is keyboard-selected in history. Pointing directly at `copy` underlines the label. Its gutter stays reserved so hovering does not rewrap text. Below 24 terminal columns the label is hidden; keyboard `c` still works. Hover requires your terminal and any multiplexer to forward unbuttoned mouse motion; keyboard selection does not.

Default history: `$XDG_STATE_HOME/ky`, or `~/.local/state/ky`. `--store DIR` selects a different store. SQLite is pure Go. Normal records are immutable, with store-scoped sequence positions. `--ephemeral` keeps history and receipts only in memory; live discovery still publishes cwd/identity/socket metadata while the process is running. It does not erase provider/tool/terminal records elsewhere.

```sh
.amp/bin/ky --list
.amp/bin/ky --history CONVERSATION_ID
.amp/bin/ky --resume CONVERSATION_ID
```

Listing/reading makes no provider call; reopening starts no inference until you send a message. Resume retains the conversation ID but creates a new execution ID. It does not replay tools or old pending native commands. The original conversation directory remains the tool cwd. Ky records that directory's device and inode when the conversation is created; when the path later denotes a different directory (moved aside and recreated, or a symlink retargeted), launch prints a notice and each run's instructions say so. The launch is not refused, because a relocated repository is legitimate, and conversations created before this record existed make no claim either way. Endpoint credentials are supplied again; the original model is the resume default unless explicitly overridden. `--max-output` maps to the provider's `max_tokens` field; zero leaves the provider default. This is a per-response provider option, not a session budget.

At startup, ky prints `Session: <conversation ID>` to stderr, outside the TUI history, adding `· resumed` for `--resume` and the history directory when it is not the default. After the frontend exits, saved sessions print `Resume: <invoked executable> [--store <history directory>] --resume <conversation ID>`. The command uses the invoked full, lean or custom executable name, not the application asset namespace, shortened to its base name only when PATH resolves that name to the same file. Words are POSIX-shell quoted only when they need it, and `--store` appears only for a non-default history directory. The command contains no keys, endpoint or copied invocation flags; supply the intended provider configuration again, and close the current owner before reopening. The native identity's `resume_command` keeps the absolute, fully quoted form for programs. Both lines are dim on a terminal unless `NO_COLOR` is set or `TERM=dumb`. The saved provider/model pair remains the resume default. Ephemeral sessions show their ID at startup, explicitly say they cannot resume after exit, and print nothing at exit. The local discovery descriptor's path is not printed; peers find it by scanning the discovery directory. The full TUI footer shows the selected model's display name followed by its provider's, each defaulting to the key it was defined under, and omits the provider when empty. A titled conversation leads that footer's left group and also becomes the terminal window title; an untitled one changes neither, and a frame too narrow for title and path keeps the path. F6 still requests compaction, without a footer hint.

Ask the agent about this chat's session or execution to use the read-only `whoami` tool. It reports native store/conversation/execution identity, the current run and tool-call IDs, selected provider/model, the saved conversation title (empty while untitled), invoking executable, persistence mode and resume command. These are runtime facts, not Hub Thread IDs or provider request IDs. A run is one scheduled model/tool loop; a tool-call ID identifies that provider-issued call within the run. Old identity results remain historical evidence after resume; call the tool again for the current owner. This adds no metadata-write, rename, resume or replay capability. Returned paths and IDs are local metadata, not credentials, and the title is user-chosen text rather than runtime identity; like other tool results, they enter the selected provider's context and saved history when requested.

### Lightweight terminal and headless owner

```sh
.amp/bin/kyl                     # Inline transcript in normal scrollback
.amp/bin/kyl --plain             # No color or animated progress
.amp/bin/kyl --headless          # Native API only; no terminal or stdin reads
.amp/bin/kyl --headless --resume CONVERSATION_ID
```

Both commands share configuration, assets, tools, storage, native v1/v2 contracts
and resume semantics. They can reopen each other's saved conversations after the
previous owner exits; they cannot concurrently own the same conversation.
`--list`, `--history`, `debug-recent-errors` and `paths --json` (an offline
self-description, see [application registry](docs/application.md#application-registry))
are available in both builds.
There are no new execution, turn, tool or storage quotas.

The inline frontend streams assistant text, prints tool arguments/results and
recorded outcomes, and uses a single-line braille activity indicator when output
is a capable terminal. It does not use the alternate screen, mouse reporting,
folding, app clipboard or a scroll region: selection/copy and scrollback belong
to your terminal. `--plain`, `NO_COLOR`, `TERM=dumb`, or redirected output disable
color and animation. Provider/tool control characters are filtered before display;
original evidence remains in history. Reasoning and private prompt/diagnostic
records are not printed into the normal transcript.

Local terminal input uses a small inline editor: **Enter submits**; **Ctrl+X
submits after the current run ends**. Shift+Enter
adds a newline when the terminal sends a distinguishable modified key;
Ctrl+J is the newline fallback; Alt+Enter remains supported. Legacy Shift+Enter
can be identical to Enter and therefore submit; terminal, host and multiplexer bindings can
intercept keys before Ky receives them. Ky requests Kitty key disambiguation
where supported and decodes CSI-u and xterm modifyOtherKeys Enter sequences;
this is not proof of support through any particular WezTerm/Herdr/tmux/SSH path.
Bracketed paste is enabled: multiline paste remains a draft until a separate
Enter. Without paste brackets, Ky cannot distinguish pasted CR from typed Enter.
The editor supports left/right, Home/End (Ctrl+A/E), Delete and Backspace; large
drafts use a local viewport, not an input-size quota. Ctrl+D exits only at an
empty prompt. Ctrl+C interrupts active work, or exits when idle and discards
unsent input. Ctrl+X queues the draft until the current run ends. Ctrl+\\ requests manual compaction. Native commands can still
start work while a local draft is open; they never consume it, and terminal
output waits until submission. Typing during a run opens the next draft.
Locally displayed submissions are not repeated as Input blocks; retained and
external inputs still appear. Initial assistant blank lines are hidden without
removing code indentation or changing saved history. Redirected stdin is
unchanged and requires an explicit byte 0x04 submission separator; ordinary EOF
discards an unsent tail, never sends it. This is not a one-shot
`echo question | kyl` interface.

`--headless` is one foreground, externally supervised native owner, **not** a
self-daemonizing server, multi-conversation service or network API. It never
opens a terminal, reads stdin, or exits when a client disconnects. Readiness is
the published discovery descriptor plus a successful live state query; stdout
is not an event stream. It exits unsuccessfully if its private Unix API cannot
start, rather than leaving an unreachable owner running. SIGINT/SIGTERM stop
the command, cancel/join work and remove normal-exit discovery resources, and
SIGHUP requests the same orderly stop. Crash
recovery, restart policy, spawning/resuming and Edge/Hub lifecycle integration
remain the supervisor/connector's responsibility; this change adds none of them
to Kybernata. [Native lifecycle details](docs/native.md#frontend-and-headless-lifecycle).

The lightweight dependency cut does not remove pure-Go SQLite, provider HTTP/TLS,
trusted tools, or effect journals. It is not a local model or an embedded-platform
qualification: endpoint access, writable state (or explicit `--ephemeral`), shell
availability and OS Unix-socket support still matter. Cross-compilation is not a
claim of measured memory use or successful execution on an SBC.

### Exporting recent errors

```sh
umask 077
.amp/bin/ky debug-recent-errors > recent-errors.json
# Optional: choose an existing store, conversation, count and neighboring records.
.amp/bin/ky debug-recent-errors --store /path/to/history --session CONVERSATION_ID --limit 5 --context 2 > recent-errors.json
```

This reads the existing SQLite store with `mode=ro`, without configuration,
extensions, native discovery, inference, session ownership or tool replay. A
missing store is an error, not a new empty database. The default store follows
the application name (including branded applications). JSON goes to stdout;
a sensitive-history warning goes to stderr. Nothing is uploaded.

The versioned export selects the newest 10 **error records**, ordered by
store sequence, not session creation time. Run failures/interruption, failed
provider attempts, compaction failures and explicit tool-error outcomes qualify;
the word "error" in successful output does not. One incident can have multiple
error records. Each includes two preceding/following records from that same
conversation, plus the latest preceding same-run prompt, model-input boundary,
run-start, provider request/response, user message and latest message/tool evidence. `--limit`, `--context` and
`--session` narrow or expand this read; neither is a runtime quota.

New work and summary requests retain attempt IDs, timestamps, model, output
setting, request SHA-256, input-source boundary, client/build identity, HTTP
status, selected choice's finish reason, assembled tool count/delta count and
whether `[DONE]` or EOF was seen. HTTP-attempt counts and `usage_fallback` mark
the existing compatibility resend when an endpoint refuses optional accounting;
the request hash describes the last HTTP request. Failed requests also retain the **last 16 SSE
data events**, each capped at 2 KiB (32 KiB total before JSON encoding), with
dropped-frame counts and truncation marked. Known API/session credentials,
credential patterns and URLs are scrubbed best-effort; raw headers and request
bodies are not captured. Successful attempts retain metadata without frames.
Diagnostic storage failures warn on stderr rather than invalidate an otherwise
usable provider answer. Normal effect-journal requirements remain unchanged.

**Review before sharing:** neighboring history and frame text may contain private
code, tool arguments/results or secrets. The export is not universally redacted,
a complete model input, or wire-exact traffic. Source locators refer to original
history available through `--history`; gaps are explicit. Older errors remain
exportable, but missing historical frames cannot be recovered retroactively.
This adds evidence, not a fix for provider protocol disagreements or an automatic retry.

### Compaction keeps saved history intact

**F6** requests manual compaction without submitting or clearing your draft. During a run it waits for a safe boundary after the complete tool batch; when idle it only summarizes, without starting a work run. Ctrl+C cancels active work or pending/active compaction; Ctrl+Q exits. `/compact` remains ordinary message text, not a hidden command.

Automatic compaction is enabled by default when you supply `--context-window TOKENS` for the **selected model's actual window**, including on resume. Ky does not guess gateway aliases or reject an unknown model. With the default zero window, ordinary inference and F6 still work, but automatic sizing is unavailable. The footer is the only place a size is printed, before the model and provider, whether or not anything is compacting. While an attempt is queued or running, the status row simply reports `Compacting`, in place of the run's own phase (`Preparing`, `Writing`, `Calling` and friends) if a work run happens to be waiting on it. The state field's wire values stay lowercase; only the display is cased. That number names its source. When the endpoint reports token accounting for the work request (ky asks for it with `stream_options.include_usage`), the footer shows `≈N` real tokens, e.g. `≈12.3k` — the input size of the request that produced it, not of the one about to be sent. When it reports nothing, the footer shows `≤N`, because UTF-8 bytes plus message/tool overhead is counted one byte per token and a token is never shorter than a byte. Endpoints that refuse `stream_options` are asked once and then left alone for the rest of the process. Automatic maintenance is triggered by that same reported figure where it exists: the number the endpoint stated carries the base, and only content admitted since that report is estimated, at the densest bytes-per-token ratio any of its reports has shown. A view nothing has priced yet — the first request of a process, the one immediately after a checkpoint commits, or anything from an endpoint that reports no accounting — is still gated by the byte ceiling, so the conservative rule is the fallback rather than the answer. The reserve, not the ceiling, is what absorbs a mispriced increment. Both figures
survive closing and reopening a conversation: Ky reads the stored reports back and
recomputes the ceiling for the current view, so the footer says something before you
send anything and the first request after a reopen is priced by measurement rather
than by the ceiling. A committed checkpoint ends the printed measurement, which
prices content that has just been summarized away, so the footer falls back to the
freshly recomputed ceiling until the next report returns the measured one. Neither figure is a guarantee against overflow, and neither is a session total: reported accounting is stored per request as a `usage` history record if you want to add the costs up later. A smaller reserve/recent target can be selected for the intended model rather than treating these defaults as provider facts.

| Flag | Default behavior |
| --- | --- |
| `--context-window` | `0`: unknown, no automatic sizing |
| `--auto-compact=false` | Disable automatic compaction and its estimated input-budget check; manual F6 remains available |
| `--compact-reserve` | `0`: reserve 20% of the known window, at least explicit `--max-output` |
| `--compact-recent` | `0`: target 25% of a known window, otherwise 20,000 estimated tokens; complete tool exchanges can exceed the target |
| `--compact-output` | `0`: summary response max_tokens is 8,192, reduced to 10% of a known window when smaller |

The recent-history target is a preference, not a minimum. Ky can retain a shorter safe suffix rather than keep an oversized older exchange solely to fill that target. Tool batches and newly submitted input awaiting its first work request remain protected.

For a direct connection without a named provider, `model_budgets` in user configuration supplies defaults for these sizes and work
`max_output` using the exact selected model ID (including gateway aliases such as
`Aboleth`). Explicit flags, including zero, win. Resume selects the saved model's
current budget unless CLI/environment selects another model. Budgets are request
settings, not execution quotas or provider-limit discovery. A provider failure during summarization now
names its fragment and requested `max_tokens`, plus reported input/output and
reasoning tokens when available. Missing usage is marked unavailable, not zero;
`finish_reason="length"` does not alone distinguish an output cap from a context
limit. Failed-attempt usage is also retained in provider diagnostics, separately
from the last work-request usage shown in the context meter.

Compaction saves a rolling summary of an older prefix and retains recent messages verbatim. Later compactions incorporate the preceding summary and newly covered records rather than stacking summaries into model input. Original messages, tool outputs, receipts, journals and earlier summaries are not deleted or rewritten. Summary notices are copyable and show original-record boundaries. Each maintenance outcome in history is one dim line that discloses its detail when opened — a failed attempt reveals the recorded error, a successful one its full summary ID and stored text. `read_history` lets the model retrieve exact original JSON, including omitted detail, using pages and within-record cursors. A page limit is a response capture bound, not a history-retention or session quota.

Tool calls and their result batches stay paired. Missing results and structured outcome gaps remain uncertain; runtime-derived recovery notes retain original run/call identity and native/opaque request references independently of summary prose. A completed sending tool can still have uncertain admission. Compaction never resends a message, replays an interrupted tool, retargets a command or turns a tool result into task success. Opaque port responses stay inspectable without guessing their semantics.

Summarization uses the explicitly selected provider/model, adds model usage and cannot execute tools. Large historical prefixes are summarized through ordered fragments without silently dropping their middle. A failed, canceled, empty or non-shrinking summary leaves the previous view intact. Failures do not loop automatically on the same source. If estimated input still cannot fit, only that inference is held; history and drafts remain available. A very large protected new input, instruction set or unresolved-effect set may need operator adjustment. There is no automatic retry of a failed work-provider request and no conversation lifetime, turn or tool budget.

Resume reuses the latest valid saved summary without a model call. Deliberate continuation captures current instructions once for the run, stable across tool continuations; old prompt snapshots remain evidence, not additional system instructions. Application assembly loads current prompt assets and optional company context; compaction consumes the captured composition and does not run the composer for idle maintenance. Changed composition is marked “Instructions changed for this run” without displaying private context. Saved mode retains prompt/summary provenance; ephemeral mode keeps it only in memory. Summaries can omit details, especially after repeated compaction: use original history to recover them. An older Ky binary ignores compaction records and may send all raw messages again; backward readability does not preserve the compacted model view.

## Native integration

Each foreground owner attempts to expose a private local Unix socket and discovery descriptor. If that local interface cannot start, ky warns on stderr and continues standalone rather than making integration a prerequisite. [Native contract](docs/native.md) covers compatible v1 controls and v2 structured messaging. Model-callable `list_recipients`, `send_message`, `inspect_message` and `reply` use qualified live executions, runtime-bound outgoing records and original-key recovery. TUI and native messages share one scheduler; the default is the next safe model-input boundary, with explicit `after_current_run` delivery available (Ctrl+X in both terminal composers). Input committed after a run already prepared model input is stored with a scheduling note — stripped from both transcripts — telling the model to address the arrival and resume the interrupted work unless the message redirects, pauses or cancels it. Idle sends activate an existing owner, while failed/interrupted runs hold queued input until a fresh deliberate message. Neither timing mutates an unsent draft. A local socket does not turn ky into an independent server process; no daemon or Hub is required.

An optional generic messaging integration can be selected with `--messaging-port /path/to/port.sock` or `KY_MESSAGING_PORT`. Its opaque handles replace only remote addressing; Ky retains native scheduling, history and tool policy. Empty configuration preserves direct standalone Ky-to-Ky messaging. The reusable Kybernata backend is implemented separately in Kybernata's Edge, not imported here. See the [opaque port contract](docs/native.md#optional-opaque-messaging-port).

The current checkpoint has no live observation stream, terminal attachment adapter, ChatGPT-plan login, image input or general provider framework. History/state can be polled. A stale descriptor is not proof that a native owner is alive: an owner sweeps provably dead pairs out of the shared discovery directory before it publishes its own, and a discovery read prunes a pair whose own socket just refused the request that proves it dead. [Details](docs/native.md#discovery-and-qualification). A missing receipt is not permission to resend an uncertain operation. Saved context does not restore process state.

The [design discussion](https://ampcode.com/artifacts/minimal-native-harness-0c627f84-0471-4b64-9ec4-4c1c1bc9cc3d) distinguishes selected defaults from later proposals. The [planning charter](https://github.com/kybernata/planning/blob/main/docs/exploration-charter.md) remains the exploration reference. ky owns its loop, native identity, tools and history; the Edge component belongs in Kybernata and translates these facts rather than importing ky internals.

## Verification limits

Local fixture tests cover actual file tools, stream assembly, both message timings across multiple model/tool steps, failure/interruption holds, lost admission-response inspection without resend, original-key conflict/deduplication, structured reply correlation, stale-execution/reply refusal and interrupted sending-tool history without replay. These use synthetic providers. Separately authorized Linux dogfooding used the existing OpenCode Go subscription and `deepseek-v4.1-flash`: A selected discovery/send, B inspected its own fixture and selected correlated replies, and A incorporated the answers. A built-executable terminal trial verified both timings while preserving an unsent draft. No running Kybernata backend or unrelated conversation was used. This is local feasibility evidence, not authenticated remote-agent messaging or a guarantee that a model answers correctly.

A separate disposable trial on the same model exercised two automatic compactions, manual compaction, exact omitted-detail retrieval and inference-free reopen. Follow-up samples with the default 2,048 summary-output allowance completed two automatic summaries and one manual summary; this does not guarantee adequacy or summary quality for every workload. Changed current instructions were delivered correctly, but the model sometimes repeated an old answer prefix with both compacted and full history (one of three replies in each condition), while retaining the tested facts. Historical reasoning fields remain preserved; a small omission probe does not establish a cause or justify stripping provider-required reasoning. One summary weakened peer-attribution wording. Current prompt delivery and retained provenance are not guarantees of model adherence or accurate summary prose.

Release binaries are cgo-disabled builds for linux-amd64 and darwin-arm64, cross-compiled on a Linux runner. The linux-amd64 binaries are static; the darwin-arm64 binaries are not: they link only macOS system libraries and frameworks (libSystem, libresolv, CoreFoundation, Security). Linux linkage is inspected during local verification. Only linux-amd64 has been runtime-tested, locally; the darwin-arm64 binaries are built but never executed, and macOS runtime testing is still pending. Glibc and musl distribution smoke tests are also still pending, so portability across Linux distributions is expected from the static linux build but not yet verified.

## License

ky is licensed under the [MIT License](LICENSE), copyright 2026 Beau Simensen. The existing [Toolsmith notice](docs/third-party/toolsmith.LICENSE) is retained for reused tooling.
