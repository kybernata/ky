# Executable observation extensions

An operator-configured executable can passively observe the same metadata feed
as a [compiled plugin](application.md#compiled-observation-plugins), without
exposing model tools or rebuilding Ky. Both `ky` and `kyl`, including branded
applications using their shared assembly, load these registrations on ordinary
startup/reopen. No project executable discovery, package manager, live reload,
automatic restart or durable observation replay is added. Help, configuration
inspection and offline history commands never start them.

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
`env: {NAME: {value: ... | from_env: ...}}` semantics as MCP. Relative commands
containing a separator resolve against the defining config file; bare commands
use PATH. The working directory is the saved conversation workspace.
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

Only `execution.state` subscriptions run. A registration with configured
interceptors (including the previously reserved `input.transform` config shape)
is explicitly unavailable and is **not launched**; Ky must not pretend its
requested modifier ran. A registration with no supported subscription is also
unavailable. Passive subscriptions, targeted control requests and blocking
interceptors remain distinct categories; the latter two are not implemented by
this protocol. There are no cancellation/veto/control configuration placeholders.

## Separate Ky protocol: `ky-extension-v1`

Each registration owns one stdio child connection. Frames are single UTF-8 JSON
objects terminated by a newline; stdout is protocol-only. There are no request
IDs, batches or MCP envelopes. This is a Ky protocol, **not standard MCP**.
Ordinary `mcp.servers` negotiate only MCP and require no Ky capabilities.
The MCP Go SDK v1.9.0 checks incoming methods against its protocol method table
before middleware and also supports explicitly registered custom server methods.
Separate Ky JSON-lines connections are the chosen boundary here, not a claim
that custom MCP methods are impossible. Standard MCP itself defines no Ky
observation capability. No wire multiplexing, instance sharing or
extension-contributed MCP registration is claimed. Distinct configured entries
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
subscription selection, malformed/trailing JSON, or an incoming frame at or
above the 64 KiB scanner ceiling fails the binding. No execution metadata is
sent before successful negotiation. Handshake read/write has a ten-second
deadline **in that observer's worker**, not a delay imposed on frontend startup
or a session lifetime. The deadline is an implementation connection-latency
choice, not an operator execution budget. There is no per-sample timeout or
model/turn/tool-call quota.

After negotiation, host → child frames contain exactly one `snapshot` or `gap`.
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
also detach **only this observer**, with a nonsecret failure diagnostic. No
child-to-host command is dispatched. Ky does not reconnect, replay or restart.
Other observers, MCP tools, ordinary work and reading remain available.

The existing integration-status surfaces report `extension:<configured-id>`.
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
