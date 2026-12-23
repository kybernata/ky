# Architecture overview

**Date**: 2026-12-08

**Status**: implemented

---

## System Context

### Overview

ky is a small standalone foreground coding harness written in Go. One process
owns one live conversation execution: it runs the model loop, the tools, the
saved history and the permission policy, in the terminal that launched it. It
streams OpenAI-compatible Chat Completions, runs trusted local tools without
routine approval prompts, and saves conversations for intentional resume. No
daemon starts and no network listener opens; other local programs reach the
owner through a private Unix socket. The same runtime serves Ky's own binaries
(`ky`, `kyl`) and branded clients built on the public Go packages, such as the
`examples/xy` reference client.

```text
                      operator (terminal)
                              |
                              v
  native clients  ---->  ky / kyl / branded client  ---->  OpenAI-compatible provider
  (Unix socket)               |        |        |          (HTTPS, Chat Completions)
                              |        |        +------->  Herdr (herdr executable)
                              |        +---------------->  executable extensions (stdio)
                              +------------------------->  MCP servers (stdio or HTTP)
```

### External Dependencies

| System | Purpose | Protocol | Spec |
| --- | --- | --- | --- |
| OpenAI-compatible provider endpoint | Model inference for work runs and compaction summaries | Streaming HTTP(S) Chat Completions (`<base_url>/chat/completions`) with an API key from a named environment variable | [Provider-owned models and budgets](../specs/provider-models.md), [Model selection and switching](../specs/model-selection.md) |
| MCP servers | Extra model tools from explicitly configured servers | MCP over a local `stdio` child process or a `streamable_http` endpoint, optionally with OAuth | [MCP tools](../specs/mcp-tools.md), [Native MCP OAuth](../specs/mcp-oauth.md), [Configuration](../specs/configuration.md#integration-configuration-foundation) |
| Executable extensions | Configured executables that observe execution state and can transform submitted input | Ky's own `ky-extension-v1` JSON-lines protocol over the child's stdio (not MCP) | [Executable extensions](../specs/executable-extensions.md) |
| Herdr | Agent presence in the Herdr pane that launched the owner | Runs the inherited Herdr executable (`HERDR_BIN_PATH`) with report/release commands | [Herdr presence](../specs/herdr-presence.md), [Compiled observation plugins](../specs/observation-plugins.md) |
| Native clients | Local programs that read state and history and submit commands to the live owner | JSON HTTP over a private Unix socket (mode 0600 in a 0700 discovery directory); `ky-local-v1` and `ky-local-v2` | [Native local interface](../specs/native-local-interface.md), [Adopted v2 message contract](../specs/native-messages-v2.md) |

---

## Containers

### Container Diagram

Arrows point from the importing package to the imported package. Only
`github.com/kybernata/ky/...` imports are shown, taken from non-test Go files.

```text
cmd/ky ---------> app ----------> internal/assembly ---> internal/harness
                   |  \                 |   |   \            |
                   |   +-> internal/tui |   |    +-> internal/mcp
                   |        |           |   |    +-> internal/extension -> internal/harness
                   |        +-> internal/harness, internal/status,
                   |            internal/terminalstatus
                   +-> extensions/herdr ------------------> application
cmd/kyl --------> lean ---------> internal/assembly
                   +-----------> internal/inline --> internal/harness, internal/status,
                   |                                 internal/terminalstatus
                   +-----------> internal/harness
                   +-----------> extensions/herdr

examples/xy ----> app, asset, assets

internal/assembly -> application, asset, assets, config, internal/extension,
                     internal/harness, internal/mcp, internal/skills
internal/harness  -> application, internal/skills
internal/skills   -> config
internal/mcp      -> application, config
internal/status   -> application
internal/terminalstatus -> internal/harness
application       -> asset, config
config            -> asset
cmd/ky, cmd/kyl   -> internal/buildinfo, plus app (ky) or application and lean (kyl)
```

`internal/assembly` imports neither frontend: `app` passes it
`tui.RunApplication`, and `lean` passes an inline or headless runner, through
`assembly.Frontend`.

### Container Descriptions

| Container | Technology | Purpose |
| --- | --- | --- |
| `cmd/ky` | Go command | Runs the foreground coding harness or reads saved conversations; calls `app.Run` with the zero `app.Spec`. |
| `cmd/kyl` | Go command | Runs an inline terminal conversation or a headless Ky owner; calls `lean.Run`. |
| `app` | Public Go package | Runs the full Ky application with its terminal interface; its type names are aliases of `application`. |
| `application` | Public Go package | Defines terminal-neutral application composition: `Spec`, `Services`, `Extensions`, private tools and compiled plugins. |
| `lean` | Public Go package | Runs Ky without the full terminal interface (inline transcript or `--headless` native owner), using the same neutral types as `app`. |
| `asset` | Public Go package | Resolves read-only application assets with per-file overrides (user, share, embedded layers). |
| `assets` | Public Go package | Provides Ky's embedded defaults (`config.default.yaml`, prompts, examples) for independent applications. |
| `config` | Public Go package | Loads application defaults and user YAML without reading credentials, applying flags/environment, or starting an execution; also loads `models.yaml`. |
| `internal/assembly` | Internal Go package | Owns the shared application lifecycle, not its presentation: configuration, extensions, store/engine and native API lifetime. |
| `internal/harness` | Internal Go package | Owns native conversations, admission, inference and tools: the engine, store, provider loop, compaction and native socket API. |
| `internal/tui` | Internal Go package | Full-screen terminal view and draft editor, never a second execution owner. |
| `internal/inline` | Internal Go package | Presents a streaming transcript in normal terminal scrollback; owns local input and presentation, never the engine's admission policy. |
| `internal/mcp` | Internal Go package | Connects explicitly configured MCP tool servers. |
| `internal/extension` | Internal Go package | Binds configured executables to the passive application observer feed; implements a Ky protocol, not MCP. |
| `internal/skills` | Internal Go package | Discovers explicitly configured Agent Skills instruction sources; never starts executables or grants tool permissions. |
| `internal/status` | Internal Go package | Formats current integration facts for local frontends. |
| `internal/terminalstatus` | Internal Go package | Encodes optional, presentation-only OSC 7501 terminal reports. |
| `internal/buildinfo` | Internal Go package | Reports the identity stamped into the `ky` and `kyl` binaries. |
| `extensions/herdr` | Public Go package (compiled plugin) | Reports one owned Ky execution to its inherited Herdr pane; observes public application facts and has no submission or tool authority. Both frontends bundle it. |
| `examples/xy` | Go command | Reference branded client, not a private company application; imports only public packages. |

---

## Key Components

The engine in `internal/harness` is the single execution owner. The assembly
builds it once per invocation and hands it to one frontend; the frontends only
present state and submit complete commands.

### Assembly and engine

| Component | Purpose |
| --- | --- |
| `assembly.Run` | Assembles one execution, or performs an offline help/history operation, for the frontend it is given. |
| `assembly.Frontend` | Selects the internal presentation and its invocation-specific flags (`Kind`, `Run`, `Flags`, `RequireNative`, bundled `Plugins`). |
| `harness.Engine` | Admits commands, runs the model loop and tools, and writes history. |
| `harness.ModelSource` | Seam through which the engine resolves provider/model switches offline; `assembly` registers the implementation (`modelCatalog` in `internal/assembly/models.go`). |

**The engine is catalog-blind.** `internal/harness` imports no public
packages other than `application`; only `assembly` reads `models.yaml`
(`config.LoadModels`, `config.Resolve`). Model metadata cannot move into the
engine without breaking this layering, so the switch resolver is injected
through `ModelSource`. The one public import, `application`, supplies the
`IntegrationStatus` type that the engine reports in its state.

### Frontend boundary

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

---

## Communication Patterns

### Internal Communication

| From | To | Method | Purpose |
| --- | --- | --- | --- |
| `cmd/ky`, `examples/xy` | `app` | `app.Run(ctx, args, spec)` | Start the full application. |
| `cmd/kyl` | `lean` | `lean.Run(ctx, args, spec, input)` | Start the inline or headless application. |
| `app`, `lean` | `internal/assembly` | `assembly.Run` with an `assembly.Frontend` | Share one lifecycle across frontends. |
| `internal/assembly` | `internal/harness` | Builds the engine and registers composer, tools, messaging port and `ModelSource` | Own one execution. |
| `internal/tui`, `internal/inline` | `internal/harness` | Engine observation and command submission | Present state and submit complete commands. |
| `internal/assembly` | plugins (`extensions/herdr`, application plugins, `internal/extension`) | `application.Plugin` Start/Run/Close over a sampled `Feed` | Passive observation of execution state. |
| `internal/assembly` | `internal/mcp`, `internal/skills` | `mcp.Connect`, `skills.Discover` | Add configured MCP tools and skill sources to the engine. |

### External Communication

| Direction | Endpoint | Purpose |
| --- | --- | --- |
| Outbound | OpenAI-compatible `<base_url>/chat/completions` | Inference for work runs and compaction. |
| Outbound | MCP servers (stdio child or streamable HTTP) | Tool listing and tool calls. |
| Outbound | Executable extensions (stdio child) | `execution.state` subscription and `input.transform` interception. |
| Outbound | Herdr executable | Report and release agent presence. |
| Inbound | Private Unix socket in the discovery directory | Native clients read state/history and submit commands. |
| Inbound | Terminal stdin (TUI or inline) | Operator input; headless never reads it. |

---

## Related Documents

- [Public application composition](../specs/application-composition.md)
- [Compiled observation plugins](../specs/observation-plugins.md)
- [Application registry](../specs/application-registry.md)
- [Public configuration and assets](../specs/asset-resolution.md)
- [Configuration merge and application precedence](../specs/configuration.md)
- [Provider-owned models and budgets](../specs/provider-models.md)
- [Model selection and switching](../specs/model-selection.md)
- [Native local interface](../specs/native-local-interface.md)
- [Executable extensions](../specs/executable-extensions.md)
- [MCP tools](../specs/mcp-tools.md)
- [Herdr presence](../specs/herdr-presence.md)
- [ADR-0001: Switch models only through explicit owner channels](../decisions/0001-switch-models-only-through-owner-channels.md)
