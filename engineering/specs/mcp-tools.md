# MCP tools

**Date**: 2026-12-08

**Status**: implemented

---

## Overview

Ky can expose the tools of operator-configured MCP servers to the model, over a
local `stdio` process or a remote Streamable HTTP endpoint. Both transports use
the same manager, tool identity, provider continuation and saved-history path in
full Ky, inline Kyl and headless Kyl. Configured standalone MCP tools are
available in both frontends.

**Related Documents**:

- [Configuration](configuration.md#integration-configuration-foundation): how
  `mcp.servers` entries compose and validate
- [MCP OAuth](mcp-oauth.md): native OAuth login for remote servers
- [Executable extensions](executable-extensions.md): a separate Ky protocol,
  stdio only
- [Agent Skills](agent-skills.md)

---

## Behavior

### Local stdio servers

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
shell, in the saved conversation workspace. Bare commands use Ky's PATH. A
relative command containing a separator is passed unchanged to the operating
system, so it resolves against the conversation workspace. TODO:
`config.Connection` documents resolution against the defining configuration
file, but `internal/mcp/stdio.go` does not implement it; decide which is
intended (see [Configuration](configuration.md#paths)). No new provider or credential route is selected.

### Activation and discovery

Servers activate on ordinary startup/reopen, not on help, history, model-list or
effective-config inspection. The existing default-enabled policy applies;
`mcp.enabled: false` disables all MCP activation, and a server's `enabled: false`
retains its definition without starting it. Standard protocol negotiation and
paginated tool discovery produce a startup snapshot.

### Tool names and results

Tools use stable names `mcp_<server-slug>_<tool-slug>_<hash>` (ASCII, at most 64
bytes; slugs truncate at 20 bytes). The hash distinguishes names that
sanitize/truncate identically. Text and structured results, including
`isError`, are JSON in the existing tool result, provider continuation and
retained history channels. Ky does not elevate server instructions or enable
sampling, elicitation or custom host hooks.

### Remote Streamable HTTP servers

Register a complete connection in `config.yaml` or `config.d/*.yaml`:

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
see [MCP OAuth](mcp-oauth.md) for configuration, headless login and limits.
A missing token or rejected authentication leaves only that server unavailable.
Inference credentials are not reused. Use HTTPS for remote/protected traffic:
explicitly configured HTTP is supported but does not protect bearer credentials
in transit.

### Validation Rules

- The URL must be absolute HTTP(S), without userinfo or fragment. Nonsecret
  query parameters are supported; never place credentials in a URL.
- Inspection redacts the entire URL conservatively, while preserving auth mode,
  environment reference and connection provenance.
- Redirects are not followed: configure the final endpoint explicitly.
- HTTP connections forbid `command`, `args` and `env`; stdio forbids `url` and
  `auth`.
- Replacing `connection` erases its entire previous transport/auth record;
  `enabled` stays independently overlayable.
- Executable extensions remain stdio-only.

---

## Edge Cases

### Unavailable server

- **Scenario**: an unavailable executable, a negotiation/discovery failure or a
  missing environment reference.
- **Behavior**: a nonsecret server diagnostic; other work stays usable.
- **Rationale**: raw child stderr and SDK/protocol error text are deliberately
  not printed because they may include credentials. Server-returned tool content
  is ordinary retained content, not a sanitized diagnostic; trust the configured
  server accordingly.

### Timeouts and cancellation of stdio calls

- **Scenario**: a slow server or an interrupted call.
- **Behavior**: startup/discovery has a ten-second per-server timeout. Calls
  have no independent time/turn budget: interruption sends standard
  cancellation. If cancellation is stuck writing to an unresponsive process, Ky
  closes its local pipes after a 250 ms grace period; ordinary canceled calls
  leave responsive servers usable.

### Shutdown of stdio servers

- **Scenario**: the owner exits.
- **Behavior**: shutdown closes the pipes, allows one second for EOF exit, then
  sends TERM and, 250 ms later, KILL before reaping the launcher. Linux/macOS
  signals target the server's dedicated process group, including ordinary
  launcher children, not just its direct PID. Descendants that deliberately
  detach into another group are not managed; other source-build platforms only
  guarantee direct-child cleanup.

### Uncertain effects

- **Scenario**: cancellation or transport loss during a call.
- **Behavior**: the effect can stay unknown. Ky never reconnects or
  automatically replays the call. Intentional resume retains history and the
  existing unknown-tool recovery semantics, not live server state. Tool-list hot
  reload and same-execution reconnect are not implemented.

### Remote authentication failure

- **Scenario**: HTTP 401/403 from a remote server.
- **Behavior**: no interactive authorization and no repeated tool POST. The
  SDK's implicit header-mismatch tool recall is refused; its definition refresh
  does not authorize another send.

### Remote transport failure

- **Scenario**: cancellation, truncated responses, transport errors or expired
  legacy sessions.
- **Behavior**: the original call keeps its possibly-unknown outcome and is
  never resent. Legacy SSE may retrieve the original response by GET with its
  event ID; that is not a new tool POST. Modern GET resumption is refused
  locally (SDK retry scheduling can still delay reporting until
  cancellation/exhaustion). Reopen may negotiate a new session but never
  replays retained tools. Failures remain local to a call/server, not a global
  halt. Server result content remains trusted-as-configured ordinary content,
  not privileged instructions or sanitized diagnostics.

### Fixed tool snapshot

- **Scenario**: a remote server changes its tools.
- **Behavior**: the startup snapshot stays fixed; reopen to rediscover for
  future work.

---

## Implementation Notes

Tested tool-only subset with Go MCP SDK v1.9.0: modern `2026-07-28` discovery,
request metadata and parameter-header mirroring; legacy `2025-11-25` sessionful
and sessionless negotiation; JSON and POST-SSE responses, pagination and exact
numeric input schemas. Invalid header annotations are filtered by the SDK
without losing valid neighboring tools. Microsoft Learn was separately exercised
with negotiated `2025-06-18`, one public documentation search, deterministic
(not live model) provider continuation, saved history and inference-free reopen.
This is not full-MCP compliance or qualification of every server/version. No
deprecated separate `/sse` transport, resources, prompts, standalone
notification GET stream, sampling, elicitation or roots are enabled.

---

## Revision History

| Version | Date | Changes |
|---------|------|---------|
| 1 | 2026-12-08 | Initial version |
