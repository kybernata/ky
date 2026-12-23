# Executable extensions

**Date**: 2026-12-06

**Status**: implemented

---

## Overview

An operator-configured executable can passively observe the same metadata feed
as a [compiled plugin](observation-plugins.md), without
exposing model tools or rebuilding Ky. Both `ky` and `kyl`, including branded
applications using their shared assembly, load these registrations on ordinary
startup/reopen. No project executable discovery, package manager, live reload,
automatic restart or durable observation replay is added. Help, configuration
inspection and offline history commands never start them.

The same registration can also request the blocking
[submitted-input transformation](#submitted-input-transformation) interceptor.

**Related Documents**:

- [Compiled observation plugins](observation-plugins.md)
- [Integration configuration foundation](configuration.md#integration-configuration-foundation)
- [Public application composition](application-composition.md)
- [Current integration status](integration-status.md)
- [ky local interface and standalone messaging](native-local-interface.md)
- [Adopted v2 message contract](native-messages-v2.md)
- [Agent skills](agent-skills.md)
- [MCP tools](mcp-tools.md)

---

## Configuration and trust

Build the standalone, standard-library-only example with
`go build -o .amp/bin/ky-observer ./examples/observer`, then deliberately register
its absolute executable and output paths in an operator-owned config layer:

```yaml
extensions:
  state-file:
    connection:
      transport: stdio
      command: /absolute/path/to/ky-observer
      args: [--output, /absolute/path/to/latest-ky-state.json]
    hooks:
      subscriptions: [execution.state]
    options: {}
```

The example replaces one owner-readable file with the latest qualified snapshot
or gap. It is a disposable view, **not a history/event log**. A stale file can
outlive its execution; the file's existence is not evidence of a live owner.
The example's input frame ceiling is a consumer limitation, not a Ky execution
quota. It must not be used to infer task success from idle state.

Existing named-entry composition, provenance and default-enabled semantics
apply. `enabled: false` retains a definition without starting its process.
Grouped `connection` records use the same direct `command`, literal `args`, and
`env: {NAME: {value: ... | from_env: ...}}` semantics as MCP. Bare commands
use PATH. A relative command containing a separator is passed unchanged to the
operating system, so it resolves against the conversation workspace. TODO:
`config.Connection` documents resolution against the defining config file, but
`internal/extension/extension.go` does not implement it; decide which is intended
(see [Configuration](configuration.md#paths)). The working directory is the saved conversation workspace.
Environment overrides are applied to the inherited environment: this is **not
a sandbox or secret isolation boundary**. Configure only trusted executables.
They run with the account's existing permissions and can independently perform
side effects. Passive protocol authority does not restrict their OS authority.

`options` is passed only to that executable during initialization. Options,
arguments, environment values, raw child stderr and raw protocol/error text are
not echoed in runtime diagnostics. Metadata itself includes local directories,
title, provider/model and a credential-free resume recipe, just like compiled
observation; it is not an anonymous/public telemetry surface. No prompt, draft,
message text, tool arguments/results, provider response or raw error body is
projected into the observation frames. User-chosen titles can still be sensitive.

`execution.state` is the sole passive subscription. `input.transform` is the
sole blocking interceptor; a registration can request either or both on one
child connection. A registration with neither is unavailable. Passive
subscriptions, targeted control requests and blocking interceptors remain
distinct categories. No tool veto, transcript mutation, general execution
control, provider rewriting or extension-contributed model tool is added.

## Separate Ky protocol: `ky-extension-v1`

Each registration owns one stdio child connection. Frames are single UTF-8 JSON
objects terminated by a newline; stdout is protocol-only. Observation has no
request IDs; transformations have qualified invocation correlation as below.
There are no batches or MCP envelopes. This is **not standard MCP**.
Ordinary `mcp.servers` negotiate only MCP and require no Ky capabilities.
The MCP Go SDK v1.9.0 checks incoming methods against its protocol method table
before middleware and also supports explicitly registered custom server methods.
Separate Ky JSON-lines connections are the chosen boundary here, not a claim
that custom MCP methods are impossible. Standard MCP itself defines no Ky
observation capability. No MCP-channel sharing or extension-contributed MCP
registration is claimed. Distinct configured entries
are distinct process instances; matching executable paths do not silently merge
roles or registrations.

Host → child, first frame (options is the configured object, or null if absent):

```json
{"type":"initialize","protocol":"ky-extension-v1","subscriptions":["execution.state"],"options":{}}
```

Child → host, first frame, selecting the exact version and requested capability:

```json
{"type":"initialized","protocol":"ky-extension-v1","subscriptions":["execution.state"]}
```

Unknown fields in this reply are ignored; missing/wrong type, version or
hook selection, malformed/trailing JSON, or an incoming frame at or
above the 64 KiB scanner ceiling (8 MiB when transformation is configured) fails
the binding. These are incoming transport-frame bounds, not session quotas.
No execution metadata is
sent before successful negotiation. Handshake read/write has a ten-second
deadline **in that observer's worker**, not a delay imposed on frontend startup
or a session lifetime. The deadline is an implementation connection-latency
choice, not an operator execution budget. There is no per-sample timeout or
model/turn/tool-call quota.

After negotiation, observation frames contain exactly one `snapshot` or `gap`.
Every frame includes the native target, including gaps:

```json
{
  "type": "execution.state",
  "target": {"store_id": "S", "conversation_id": "C", "execution_id": "E"},
  "snapshot": {
    "execution": {
      "application": "ky",
      "target": {"store_id": "S", "conversation_id": "C", "execution_id": "E"},
      "directory": "/workspace",
      "resumed": false,
      "resume": {
        "executable": "/bin/ky",
        "directory": "/workspace",
        "args": ["--resume", "C"],
        "unavailable": ""
      }
    },
    "through": "opaque-publication-cursor",
    "state": {
      "active": true,
      "compaction_active": false,
      "phase": "writing",
      "held": false,
      "has_last_error": false,
      "title": "Current title",
      "title_revision": "opaque-title-revision",
      "model": "selected-model",
      "provider": "selected-provider"
    }
  }
}
```

All snapshot fields shown above are present; resume `args` may be null when
absent. A nonempty `resume.unavailable` forbids treating it as a usable recipe.
Resume retains store/conversation identity but creates a new execution; it does
not transfer pending input, live tools or observation cursors. Startup/native
identity is not proof that the optional native socket is available.

```json
{"type":"execution.state","target":{"store_id":"S","conversation_id":"C","execution_id":"E"},"gap":{"after":"last-emitted-snapshot-cursor"}}
```

The first consumed feed item is a synchronized current snapshot, even if
negotiation took time. The host's existing 500 ms sampler has one independent
latest-state mailbox per observer. Slow writes block only that observer's
worker; overwritten sampled publications produce a gap followed by a fresh
synchronized snapshot. Already-written pipe bytes can contain older samples
before the gap. `through` and `gap.after` order feed publications within this
execution, **not history, transport acknowledgments, event counts or outcomes**.
Short native transitions can be missed without a gap, unchanged samples can
repeat, and a consumer can fail after a successful host write. A gap does not
claim which messages/tools/events were missed. For admission, inclusion or
outcomes use native receipts/history; never infer success or resend uncertain
effects from idle state or observation loss.

## Detach and owned-child lifecycle

Child → host may send `{"type":"detach"}` to end its binding without an error.
EOF, broken pipes, malformed/unsupported post-handshake frames or feed failure
also detach **only this registration**, with a nonsecret failure diagnostic.
Pending transformations then fail without including their input. No child-to-host
command is dispatched. Ky does not reconnect, replay or restart.
Other observers, MCP tools, ordinary work and reading remain available.

The existing [integration-status](integration-status.md) surfaces report
`extension:<configured-id>`.
`attached: true` means negotiation completed, not delivery/processing of any
sample. Reason codes are `connecting`, `observation_unavailable` or `detached`;
these current execution-local facts are not persisted in history. They use the
existing native/F9/inline status rendering; no UI components are added.

On orderly shutdown or binding failure the worker cancels, closes its own pipe
ends to unblock reads/writes, joins its reader, permits one second for EOF exit,
then sends TERM to the owned Unix process group, waits 250 ms and sends KILL.
It reaps the leader only after the last signal, preventing PID/group reuse from
targeting an unrelated process. Observer workers join during existing plugin
shutdown; compiled observers' Close ordering and contracts are unchanged.
Shutdown is not a guaranteed final sample or engine-settlement event.

Linux/macOS own the process group, including ordinary launcher descendants;
deliberately detached process groups escape it. Other source-build platforms
can guarantee only direct-child cleanup. A launcher descendant retaining stdout
can postpone EOF/crash detection until it closes that pipe or owner shutdown;
there is no heartbeat/liveness promise from an open pipe. An abrupt Ky kill
cannot run orderly cleanup, and process groups are not OS crash containment.

## Submitted-input transformation

Build `go build -o .amp/bin/ky-input-transform ./examples/input-transform`.
This standard-library-only example prepends/appends literal text, or responds
unchanged when both flags are empty. Register deliberately, for example:

```yaml
extensions:
  framing:
    connection:
      transport: stdio
      command: /absolute/path/to/ky-input-transform
      args: [--prefix, "Consider carefully: "]
    hooks:
      interceptors:
        input.transform:
          order: 10
          timeout_ms: 5000
          on_error: reject_submission
```

Subscription is optional. Initialization adds `"interceptors":["input.transform"]`
to both initialize/initialized; `subscriptions` is `[]` or null when absent.
The reply must select exactly the requested hook arrays. Old observer-only
executables remain compatible when only observation is configured; a child
that omits a requested modifier is unavailable, never treated as a no-op.

The shared scheduler invokes hooks after explicit admission and local command
routing, at the intended inclusion boundary, **before Skills expansion**. Local
Enter/Ctrl+X, redirected explicitly delimited input and native v1/v2/headless
messages all use this boundary. Unsent drafts never enter it. Transformed
`/status` is model text, not a command; transformed `/skill:name` selects that
skill. `load_skill` results, provider/tool continuations and captured expanded
history are internal derived content, not fresh submissions: they are neither
transformed recursively nor expanded again. Native peer attribution and mid-run
envelopes remain host-owned around the effective text. No attachment API is added
or modified; only the command's text is derived. Target, caller/key, source/reply
metadata, run barriers and timing intent remain unchanged.

Enabled handlers compose serially by integer `order` (default 0), then configured
extension ID. Each receives the previous result. The defining hooks config path,
order and extension ID are captured with each invocation; `--explain-config`
shows the registration contributors offline.

Host → child (text is the current effective text, not the editor draft):

```json
{"type":"input.transform","target":{"store_id":"S","conversation_id":"C","execution_id":"E"},"reference":{"target":{"store_id":"S","conversation_id":"C","execution_id":"E"},"caller_id":"local","command_id":"submission-key"},"invocation_id":"unique-hook-attempt","text":"submitted text"}
```

Child → host echoes the **complete** correlation and chooses one action:

```json
{"type":"input.transform.result","target":{"store_id":"S","conversation_id":"C","execution_id":"E"},"reference":{"target":{"store_id":"S","conversation_id":"C","execution_id":"E"},"caller_id":"local","command_id":"submission-key"},"invocation_id":"unique-hook-attempt","action":"replace","text":"derived text"}
```

`unchanged` must omit `text`; `replace` requires a nonblank UTF-8 string. Unknown
fields, incomplete/wrong correlation, malformed/trailing JSON and unsupported
actions are refused. Responses for expired/unknown invocation IDs cannot modify
another submission. A response is not a request to execute a command or select a
different target. Observation frames still contain no submission content.

The chosen initial runtime policy is five seconds per hook, configurable with
positive `timeout_ms`; this includes readiness and write waiting. Only
`reject_submission` is supported (also the default). Timeout, cancellation,
invalid response or disconnect excludes this submission without fail-open
bypass or automatic replay. `input.transform.cancel` carries the same target,
reference and invocation ID, with no text/action, as a best-effort cancellation
notification. It is not proof the child stopped an effect. Already blocked OS
writes may complete later; undelivered expired requests still in the local queue
are skipped. The child runs with ordinary account authority, not in a sandbox.

The original command is admitted durably before scheduling. History adds
`input_transform_started`, pre/post-hook `input_transform_progress` (including
the invocation ID before child entry), and final `input_transform` records.
Each capture retains immutable original/effective text, step provenance and
host-observed admission origin (`owner`, `native_v1` or `native_v2`). `owner`
means a local frontend or direct Engine API, not authenticated human identity.
Successful inclusion atomically binds the final derivation and optional
`skill_expansion` to the original user-message sequence. Provider views and
compaction apply those captures; transcripts show original intent plus a changed
notice, not raw private captures. Reopen uses saved captures, never current
hook/skill files for old messages, and invokes no old transform or inference.

Failed final records retain the original for recovery and have no included
message sequence. The receipt becomes `not_included_transform_failed` (v1 and
v2), not `included` or a model/task result. Identical-key duplicates only read
that receipt. Failed input is shown copyably in history, not restored over a
newer unsent editor draft. Fix/disable the registration and deliberately submit again with a
**new** key (local Enter supplies one). Reading and unrelated queued work remain
available. If all initial input fails, no provider request is made; existing work
can continue without the rejected arrival. Existing run failure/interruption hold
semantics remain in effect. A capture/storage failure can leave an inspectable
pending receipt and uncertain attempt; it is removed from the runnable queue and
is never automatically invoked again. Orderly close/reopen ends old pending
input under the existing execution-bound receipt policy, not by replaying it.

---

## Revision History

| Version | Date | Changes |
| --- | --- | --- |
| 1 | 2026-12-06 | Initial version |
