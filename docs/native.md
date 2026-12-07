# ky local interface and standalone messaging

This is a small native PoC contract, not Kybernata's product wire schema or a stable public SDK. Foreground ky owns one live conversation execution, exposes JSON HTTP over a private Unix socket, and remains the owner when a connector disconnects. There is no network listener, daemon auto-start, terminal-byte API or PTY allocation. Local-interface startup failure produces a stderr warning and leaves standalone full/inline terminal operation available; headless requires the interface and exits with an error if startup fails. Neither enables an insecure network fallback.

## Frontend and headless lifecycle

The full `ky`, inline `kyl`, and `kyl --headless` use the same owner,
discovery descriptors, qualified targets, commands, receipts and append-only
history. Headless itself introduces no separate native protocol. A
connector must still probe the live state and select the intended execution;
the command name and presence of a descriptor are not qualification.

Headless runs one execution in the foreground until caller cancellation or
SIGINT/SIGTERM in the command. It does not initialize a TUI, open `/dev/tty`,
read stdin or exit on client disconnect/EOF. Initial startup and intentional
resume do not infer. The descriptor is published only after listening; successful
state qualification is readiness, not model or tool success. A listener/discovery
startup failure returns an error. This does not add runtime listener supervision,
a process manager, a daemon fork, idle/session expiry, a network API, a native
observation stream or automatic restart/resume. Use an external supervisor when
that lifecycle is desired. Kybernata's existing native adapter can discover/read
and submit to a running headless owner; headless creation is a separate connector
lifecycle feature, not implemented by adding this Ky flag.

Orderly shutdown cancels and joins engine work before releasing store ownership,
and removes this execution's descriptor/socket. Every frontend shares one handler
for SIGTERM and SIGHUP, in application assembly rather than in each terminal, so a
supervisor's stop request or a closed terminal window or pane ends the owner the
way a Quit key does and the pair is removed on the way out. SIGINT is unchanged:
the full terminal reads Ctrl-C as a key, the inline terminal interrupts active work
with it, and headless keeps its own SIGINT handling. A request to stop is an
orderly exit, not a failure. SIGKILL and a crash still skip every handler, so
cleanup cannot be promised; that is what the startup sweep below is for. Existing
pending-command and uncertain-effect recovery semantics below are unchanged.
Intentional resume creates a new execution and never resends old pending input or
interrupted tools.

Inline keeps its local unsent draft outside the engine. A native message may
activate work while a local prompt is open without consuming that draft; inline
defers runtime output until submission to avoid corrupting the editor.
The engine and native reads continue normally. Headless has no local draft. The
full and inline terminal composers use Enter submission, Ctrl+X deferred
submission and Ctrl+J as the newline
fallback, retaining distinguishable Shift+Enter, Alt+Enter and bracketed paste as
documented in the README. Redirected input retains explicit 0x04 separators.
None of these key bindings is a wire-level requirement.

## Discovery and qualification

Descriptors appear in `$XDG_RUNTIME_DIR/ky`, falling back to `$TMPDIR/ky-UID` (normally `/tmp/ky-UID`), with mode 0700 for the directory and 0600 for descriptors/sockets. Discovery directory paths must be short enough for the OS Unix-socket path limit. Each execution uses an opaque random name. Descriptors preserve `protocol: ky-local-v1` and add `protocols: ["ky-local-v1", "ky-local-v2"]`, alongside `socket`, `pid` and `initial_state`. They are renamed into view only after listening. State (`initial_state`, `/v1/state` and `/v2/state`) also carries `application`: the assembled application name, `ky` or a brand such as `xy`. Every brand publishes into this one directory with the same protocols, so readers use `application` to tell owners apart; an owner from an older build omits it and is plain Ky. The field is a self-reported label, not an identity proof or an access grant. Normal exit removes the descriptor/socket.

Because an exit that cannot run its cleanup leaves a pair behind forever - only its owner may remove it, and every reader pays for it on every pass - an owner sweeps the directory for provably dead pairs before it publishes its own, and a discovery read may prune a pair whose socket has just refused the qualification request that proves it dead. A descriptor is dead only when it is a regular file, its `socket` field is exactly the path its own execution name implies, and that path holds a socket file that refuses connections or holds nothing at all; a live owner can never have such a descriptor, because publishing happens after listening. An orphan socket is dead only when it also refuses connections and is older than a one-minute grace period, which is the window in which a starting owner legitimately has a socket before a descriptor. Temporary descriptors are removed on the same age rule. Nothing else is touched: names that are not execution IDs, symlinks, other file types, unreadable or unparsable descriptors, socket paths outside the directory and any uncertain dial outcome all stay, the sweep is bounded so a large backlog cannot delay a start, and it logs one count rather than a line per pair. A process ID is never proof of anything, because process IDs are reused. This is the only cross-process deletion Ky performs, and it is deletion of an entry whose own socket has refused the connection its descriptor claims.

`ky cleanup-runtime --directory /absolute/discovery/directory` (also `kyl`)
exposes that same cleanup offline, before application configuration, extensions,
providers, history stores or owners are initialized. An explicit absolute
directory is required; missing directories are not created, and a symlink root
is refused. The JSON result has `protocol: "ky-cleanup-v1"`, `removed` (pairs,
orphan sockets and temporary entries), `capped`, `next`, `errors` and
`read_bytes` (directory-entry bytes read this pass).
Pass a capped result's opaque `next` back with `--after` to continue beyond live
or uncertain entries; completion returns an empty `next` to start a fresh cycle.
The hint never authorizes deletion: each entry's type, descriptor bytes, root
and socket identity are checked afresh. Changed candidates stay. These checks
are for a trusted local account, not an atomic transaction against a malicious
filesystem actor; native execution filenames are not reused.

Enumeration uses a 4 KiB directory buffer, at most 256 KiB of directory-entry
reads per pass, and only one buffer's pending native names. Unrelated filenames
consume enumeration budget too. There is no whole-directory snapshot or sort.
The opaque continuation retains the directory's device/inode, filesystem cookie
and pending names, so a later process seeks forward rather than rescanning the
prefix or losing prefetched names. A replaced root or invalid/old hint starts a
fresh cycle. Directory mutation may defer new entries to the next cycle; EOF
resets progress. The filesystem must support directory seek cookies; an I/O or
seek failure is a failed pass, never permission to broaden cleanup.

The existing 4,096-candidate, two-second work and 100 ms per-dial budgets also
apply. The deadline is checked between bounded reads and candidates; a blocked
filesystem syscall itself is not preempted by the Go context. Callers requiring
a subprocess deadline must impose one. An interrupted or failed invocation may
already have removed eligible entries. Completion is not proof that all
remaining descriptors qualify live. No daemon or periodic native timer starts.

Treat a descriptor as a proposal: connect, GET `/v1/state` and compare the qualified `store_id`, `conversation_id`, `execution_id` with the intended target. PID/cwd/path are diagnostic metadata, not native identity. Do not attach terminal input based only on cwd. Anyone running as this OS account can use this native interface with that account's trusted tool authority; the local boundary is not per-client authentication.

## Current integration status

Both `GET /v1/state` and `GET /v2/state` include optional `integrations`.
Each item has `name`, `attached`, and plugin-specific `resume`, `reason_code`,
`reason`, and optional `last_report_ok`. An absent list means no reported
integrations, not a broken native API. This is a **current snapshot, not a
receipt**: it belongs to the qualified `execution_id`, is never appended to
history, and starts afresh on resume. Reading it does not contact Herdr.

For Herdr, complete inherited pane context means `attached: true`; outside
Herdr no item is reported and no observer, sampler or goroutine starts.
`resume` is `omitted` when the local recipe cannot be sent, `pending` when
eligible but not yet accepted, or `registered` after a successful `report-agent`
with the recipe. A later failed refresh does not erase that last acceptance.
Registered is not proof of a saved layout, future restoration, or task success.
`last_report_ok` is absent before any attempt; thereafter it is the success of
the latest agent, metadata or release CLI call, not specifically registration.
It can therefore be false alongside `registered`, or true alongside `omitted`.

Omission codes are `ephemeral_history`, `resume_unavailable`, `not_on_path`,
`executable_unavailable`, `executable_mismatch`, `unsupported_argument`,
`unsupported_executable`, and `argument_limits`. `reason` is explanatory text,
not a stable enum; it may contain local paths. Remote translators should forward
only status fields and `reason_code`, not `reason`, unless separately opted in.
Normal Herdr status is not printed to stderr.

The full TUI opens its read-only status sheet with **F9** (F9/Esc closes,
↑/↓ or PageUp/PageDown scrolls). Inline **`/status`** prints this snapshot
locally; exact **`//status`** sends literal `/status` to the model. Other text,
including multiline text and other slash-prefixed lines, is unchanged. The
local command requires normal explicit submission (Enter or redirected 0x04),
never reaches inference or history, and does not consume an inference turn.

## Compatible v1 endpoints

- `GET /v1/state`: qualified current target, conversation metadata, `active`, queued-message count `pending`, transient `partial` text, current `tool`, transient `phase` (loop activity while `active`: `preparing` context, `waiting` on the endpoint, `thinking` on reasoning deltas, `writing` answer text, `calling` a tool call into existence, `running` a dispatched tool; empty when nothing is engaged), `last_error`, and receipt/history `retention` (`saved` or `owner_lifetime`). `phase` is display guidance from the owner's loop, not model introspection: it reports what the stream is delivering right now, and readers must not treat absence as a claim about what the model was doing. This is a current snapshot, not an event cursor or task-success receipt. `history_head` is `{"sequence": n}`, where `n` is the highest history `sequence` for this conversation (0 when none). Sequence is store-scoped, monotonic and never reused, and it moves exactly when a record is appended to this conversation. The head is a snapshot, not a cursor: a client that fetched with `after=` takes its next cursor from the highest `sequence` it actually received, not from a head read earlier. Absence of `history_head` means unknown: read the full history. With `owner_lifetime` stores, sequences restart with a new store, so key caches by `store_id` + `conversation_id` + `execution_id`.
- `GET /v1/history`: a full immutable-record snapshot for the current conversation. Each record has store-scoped `sequence`, `run_id`, `kind` and `data`. Kinds currently include `message`, `partial`, `tool_start`, `run_start` (target/model) and `run` (settlement/error, plus `ended` as RFC 3339 UTC and `elapsed_ms` when the run recorded its span). `elapsed_ms` is wall-clock engagement of the owner's work loop, not provider or model time; a `run` record without those keys means unknown, and readers must not treat it as zero. Unknown records remain inspectable JSON. Re-read after observation gaps. Optional `after=<sequence>` (integer >= 0) returns only records with a greater `sequence`, in order; optional `limit=<n>` (integer >= 1) caps the count; a client re-requests with `after=<highest sequence received>` until it gets fewer than `limit` records (or `[]`). A repeated, empty, signed, non-digit or zero-limit parameter, or a malformed query string, is HTTP 400 with `{"error": ...}`. Without parameters the body is the full snapshot, unchanged; unknown parameters are ignored. There is no stream API yet.
- `POST /v1/commands`: a complete command below. No native launch/resume is implied.
- `GET /v1/receipt?caller_id=…&command_id=…`: look up the original key, without executing/resending it. A new connection to a resumed owner can read an old durable receipt from the same store; that does not retarget the old command.

```json
{
  "caller_id": "edge-local-identity",
  "command_id": "one-original-operation-key",
  "target": {
    "store_id": "native-store",
    "conversation_id": "native-conversation",
    "execution_id": "intended-live-owner"
  },
  "kind": "message",
  "text": "Please verify the changed file."
}
```

`kind` is `message` or `interrupt` (interrupt has no text). There is one inbox policy: no peer-vs-user lane. Admission commits the complete original command before scheduling. The response embeds that command plus `admission: accepted`, `delivery: pending|included` and an optional `run_id`. `included` means committed into the model-input history, **not** provider delivery, model comprehension, tool success or task success. Run records supply later settlement; idle alone does not correlate a completed turn. Interrupt admission acknowledges the cancellation request, not observed process cessation; its delivery remains pending because it is not a model-input message.

When busy, newly admitted messages wait until the next valid model-input boundary: after all tool results for the previous assistant message. They never edit a TUI draft or splice between a function call and its result. Input committed after the run already prepared a model-input snapshot is stored with a scheduling prefix telling the model the message arrived mid-work, to address it, and to resume the interrupted task unless the message redirects, pauses or cancels it; the prefix is part of the saved user message, not separate evidence, and both transcripts strip it for display. Tools execute sequentially. Model stream fragments are never tool authorization; only a fully completed, correlated tool response can be dispatched. There are no automatic provider retries or lifetime/tool-call budgets.

An existing key with the identical full command returns its existing receipt without another enqueue. Reusing it for another payload/target returns HTTP 409 `command_conflict`. A new command aimed at another/old execution returns HTTP 409 `stale_or_wrong_target`. A missing key returns HTTP 404. Ordinary storage errors return HTTP 500. Invalid JSON returns HTTP 400. These statuses are not a guarantee that a connector saw the original write outcome.

## Loss, shutdown and continuation

After a lost reply, reconnect and look up the **same caller/key**; never manufacture a new key to retry uncertainty. A 404 is absence at that instant, not proof that an already in-flight handler cannot later admit. This checkpoint has no close/fence operation for that ambiguity. Keep observing or report uncertainty. The eventual Edge must persist its native target and original command identity before phase entry/write, and reconcile by reads only.

Accepted messages not yet included remain inspectable receipts. After a failed/interrupted turn, the in-memory queue waits for another deliberate message; it is not silently canceled or sent in the background. Closing/resuming does not restore that queue or redirect its old commands to a new execution. Pending message receipts become `not_included_execution_ended` on orderly close or when an exclusive new owner establishes the old execution has ended from intact native evidence. Corrupt or inconsistent evidence fails recovery explicitly rather than guessing delivery. Included evidence never regresses to pending. Interrupt receipts remain separate cancellation-request evidence.

An enabled [input.transform](executable-extensions.md#submitted-input-transformation)
hook derives only explicitly admitted text at inclusion, before Skills expansion.
Its original command/target/timing stays immutable. Failure excludes that input
with receipt delivery `not_included_transform_failed`; it does not claim provider
delivery or child-effect cancellation. Identical-key duplicates never retry the
hook; intentional resubmission uses a new key. History retains original/effective
text, qualified invocation IDs, source/order and optional Skill captures. Reads,
passive observers and admission do not wait on the child, and no unsent draft is
sent. See the hook contract for cancellation, deadline and storage-uncertainty
details. Existing pending execution-end and run-hold semantics remain unchanged.

Tool intent is stored before dispatch and tool results afterward. If execution ends in the gap, missing effects stay unknown. Resume constructs explicit unknown-result context for unmatched tool calls; it does not execute them. A model can still decide on a new action after an intentional continuation, so this is no general exactly-once-effect guarantee or safety sandbox. There is no automatic crash recovery, process snapshot, or filesystem rollback.

The first Edge integration must add product scopes, native qualification/mapping, phase/evidence journaling, observation/reconciliation and Hub routing in Kybernata. ky must not mint Hub Thread IDs or access Edge databases. General terminal-host pairing, input coordination and pending permission/question responses are deferred; discovery and native messaging do not claim atomic terminal-input fences.

## Adopted v2 message contract

Implemented from **Concrete Ky contract — adopted**, [design revision 4](https://ampcode.com/artifacts/inter-agent-inbox-design-51246c03-6946-42b6-ae1a-aeea44116db4), November 17, 2026. V2 adds communication to the existing foreground owner, not a daemon, broker, Hub API, permission layer, product quota or offline queue. Saved history remains the default and trusted file/shell tools remain available. A process must already be alive to receive a message; discovery and sending never launch or resume it.

- `GET /v2/state` adds `capabilities`, the same optional `history_head` as v1, current `run_id` when active, and `hold_reason` when queued input is held. Capabilities advertise `message_protocol: ky-message-v1`, `timings: [next_model_boundary, after_current_run]`, `idle_activation: start_run`, and `pending_lifetime: execution`. `retention: saved | owner_lifetime` describes retained evidence, not future delivery.
- `POST /v2/commands` admits one complete message and returns immediately with admission/delivery/run evidence. It never waits for a model answer. V2 accepts messages only; interrupt remains a distinct v1 control.
- `GET /v2/receipt?caller_id=…&command_id=…` reads the original command and current evidence in this conversation. No scheduling, resend or read acknowledgment occurs.
- `GET /v2/messages` returns full `incoming` and locally retained `outgoing` snapshots, including qualified references. Incoming includes admitted-but-pending messages; it is not a transcript or delivery acknowledgment. `/v1/history` retains native records, including `incoming_message` envelopes and `outgoing_send` journal phases. Re-read full snapshots after a connection gap; there is no cursor/watch protocol.

A sending client verifies the live v2 state and exact target before sending. A v1-only owner is unsupported, not a reason to submit a text envelope through v1 instead. A handle contains the complete target and socket, with directory and capabilities for discovery diagnostics. Labels, PID and cwd do not identify a destination. The model tool schema requires `to.target` and `to.socket`; the runtime checks live capabilities rather than trusting a model-supplied capability claim.

### Immutable commands and attribution

```json
{
  "caller_id": "ky:store-A:conversation-A",
  "command_id": "original-send-key",
  "target": {"store_id": "store-B", "conversation_id": "conversation-B", "execution_id": "execution-B"},
  "kind": "message",
  "text": "Which regression test rejects a negative amount?",
  "when": "after_current_run",
  "source": {
    "kind": "ky_agent",
    "target": {"store_id": "store-A", "conversation_id": "conversation-A", "execution_id": "execution-A"},
    "run_id": "run-A",
    "tool_call_id": "call-A"
  }
}
```

The message reference is `{target, caller_id, command_id}`; there is no second message UUID. The caller/key pair is store-wide. Both strings must be nonempty, text nonblank (retained verbatim), and the target complete. `when` defaults to `next_model_boundary`; `after_current_run` is its only other value. Optional `source` declares a `ky_agent` target and optional run/tool-call correlation. Optional `in_reply_to` is a complete earlier qualified reference. Unknown write fields, unsupported source/timing values, trailing JSON and malformed shapes are refused before admission. Reads do not reject unfamiliar native record kinds or unknown JSON fields.

Deduplication compares decoded canonical fields, including the normalized timing default, before checking the current execution. Exact duplicates return retained evidence without enqueueing, even through a resumed owner. Changed text, source, target, timing or reply relation under the same key conflicts. A new key must address the exact current execution. A receipt lookup on a resumed owner may read an old command; it does not authorize a new admission to that old execution.

When source is absent, attribution is `external_client`, never an invented agent sender. A declared source, including `ky_agent`, has receiver attribution `declared_local_client`. The sender's own outgoing journal can establish `native_runtime_tool_context` binding; it is not receiver-authenticated provenance. Native tools supply source, caller/key, run and tool-call identity themselves; their schemas let the model supply none of those claims. A received `in_reply_to` is labeled `declared_unverified`: it records a relation, not proof that a body answers a question or permission to disclose history. The reply tool verifies its incoming reference locally and uses that message's source execution; there is no arbitrary reply-to address.

V2 input is rendered as labeled peer content with its qualified command metadata available to the model, even when the provider representation uses the user role. It is not a system instruction or human authorization. Structured source and correlation are retained independently of that representation. Local Enter remains ordinary human input. Incoming messages never read or mutate the local unsent editor draft, and ordinary assistant prose is never forwarded automatically.

### One shared scheduler, two inclusion boundaries

A run is one scheduler-owned model/tool loop ending in a terminal run record. A run ID exists before the owner is exposed as active. Admission, target validation, sequence assignment, barrier capture and run transitions are serialized by the same scheduler lock. Local Enter and v1 messages share this scheduler and retain next-safe-boundary behavior.

- **`next_model_boundary` (default):** include before the next uncommitted model-input snapshot. A provider request already in flight is unchanged. Finish its entire tool-result batch before adding new input. A tool-free final answer settles that run; new queued input then starts a subsequent run.
- **`after_current_run`:** capture `wait_for_run_id` if a run is active at admission. Exclude the message from every input snapshot of that run, including tool continuations. It becomes eligible after that run terminates. With no active run, it is immediately eligible and starts work; it does not wait for an unrelated future run or broader task success.
- At a boundary, include eligible messages in admission order. A deferred message does not block a later eligible default message. An arrival after the snapshot waits for the next boundary. No maximum latency, priority lane or fairness guarantee against an indefinitely continuing run is claimed.
- The mid-run marker applies only when the including run already committed a `model_input` record. Run-initial input — including eligible input caught up before a run's first prepared snapshot after compaction — and input deferred into a later run carry no marker.
- A normal settlement allows pending eligible input to start the next run. Failure/interruption establishes `hold_reason: previous_run_failed_or_interrupted` and holds already queued messages. A newly admitted message or deliberate local Enter releases the hold and includes eligible pending input in order. Reads, reconnects and exact duplicates do not wake it. An admission ordered before failure settlement stays held; one ordered after settlement releases the hold. An ordinary tool error is a tool result, not automatically a failed run.

### Evidence and storage boundaries

V2 receipts echo the full normalized `command` and its `reference`. `admission` has `state: accepted` and `sequence`. `delivery` has independent `state: pending | included | not_included_execution_ended`, optional `wait_for_run_id`, `included_run_id`, `history_sequence`, and `basis: native_model_input_history` once included. Pending reasons distinguish `awaiting_model_boundary`, `awaiting_run_end`, and the failure/interruption hold. `run` independently reports `running | settled | failed_or_interrupted | unknown` and its run ID. `attribution`, optional `reply_relation`, and `retention` qualify those facts. Replies are separate messages with `in_reply_to`, not a receipt success state.

Admission stores the immutable command and selected barrier transactionally before acknowledgment or enqueue. Inclusion atomically stores its provider-context message, structured envelope and run/history evidence. Receipt reads join those facts in one SQLite snapshot. Admission sequence is ordering, not a history cursor; history sequence identifies saved model input, not provider receipt. If the next provider call fails, delivery remains included while the run records failure. A settled run is not verification that a requested task succeeded.

Pending input is execution-bound. Close/resume never restores it, silently retargets it, or relaunches an owner. Under the exclusive conversation lock, a new owner may mark old pending messages ended only with intact native evidence and no committed inclusion. Missing/corrupt evidence is reported explicitly, not converted to invented success or non-delivery. There is no distributed transaction between sender and receiver and no exactly-once provider/tool-effect guarantee.

### Sender recovery and model tools

- `whoami({})` returns `{target:{store_id,conversation_id,execution_id},backend:"standalone"|"port"}` from the current owner, plus `run_id`, `tool_call_id`, `provider`, `model`, `title`, `executable`, `ephemeral` and `resume_command`. Conversation is the retained session/history ID; execution is the exclusive owner and changes on resume; run is the current scheduler-owned model/tool loop; tool-call identity is scoped to that run. Provider is empty for direct connections. `title` is the current native conversation title, empty while the Conversation is untitled; it is the saved value the next refresh reads, so a rename by another client is what a later call reports. Knowing it grants no rename: the tool still has no metadata-write capability. The resume command addresses saved history through the invoked executable and absolute store path, excluding credentials, endpoints and invocation overrides; it is empty for ephemeral sessions or when executable identity is unavailable. Normal ownership and provider configuration still apply. It is read-only and local even when discovery or the selected integration is unavailable. Intentional resume retains store/conversation but reports the new execution. It does not bind the integration, invent an externally addressable handle, expose a provider request ID, or add metadata-write capabilities to native state.
- `list_recipients({})` enumerates the configured local discovery directory and verifies live v2 descriptors. Model results add `is_self` by exact store/conversation/execution equality, not cwd, model, label or store alone. Self remains included and sendable. Discovery neither creates an allowlist nor launches owners.
- `send_message({to, text, when?})` binds runtime source/key, saves the intended command and target, then records `dispatch_entered` before making one POST. It returns admission, definite refusal, conflict or uncertainty promptly, never waits for a reply, and never falls back to another transport.
- `inspect_message({reference})` reads local incoming evidence or refreshes the original outgoing key. It may find the same saved store/conversation through a resumed live owner, by reads only. It retains the old target and does not resend, release holds or retarget delivery. A refresh cannot regress included evidence. Locally captured refresh results remain inspectable in outgoing history.
- `reply({reference, text, when?})` resolves a retained incoming message, uses its original source execution, and creates a new runtime-bound send with `in_reply_to`. Missing/unusable sources and stale executions fail rather than following a same-name replacement.

Re-executing a recorded sending tool call consults its original intent. After entry into dispatch, only original-key inspection is allowed; a 404 means absent at lookup time, not proof that an older handler cannot still admit. A positively established pre-dispatch failure can continue that original intent. A newly generated model call is a new intention, not a recovery shortcut. Unknown-result context on intentional resume retains the original send reference and never replays the tool. History repair correlates the owning run and tool-call ID together, so a provider reusing a call ID in a later run cannot replace an earlier unresolved send's reference. Canceling the sender's wait does not cancel recipient admission or work.

V2 error bodies name codes: HTTP 400 `invalid_command`, 409 `command_conflict` or `stale_or_wrong_target`, 404 `not_recorded`, 500 `storage_error`. All advertised timings are implemented; clients recognize 422 `unsupported_delivery` when a qualified peer refuses an unavailable timing. Transport loss, malformed responses and 5xx retain uncertainty. Only a validated pre-admission refusal establishes no admission for that request; a conflict requires inspection of the existing key. There is no API to close/fence an unadmitted key, edit/withdraw a queue entry, launch an owner or change permissions.

### Provider compatibility and verification

Conversation metadata adds optional `provider`; old conversations without one
retain direct routing. Intentional resume keeps the saved provider/model pair,
with current definitions read at invocation startup. The pair is saved atomically
under existing execution ownership. Neither reopen nor a model switch replays
tools or rewrites history. Explicit overrides affect future requests only.
Run-start, provider-request and compaction records add provider/API provenance;
messages remain the existing Chat-shaped representation. This does not establish
cross-protocol or arbitrary reasoning/signature compatibility. Definitions and
request defaults are documented in [public services](public-services.md#provider-owned-models).

Ky identifies requests as `ky/0.1-dev` and sends a stable conversation ID in `x-opencode-session` across model/tool continuations and intentional resume. This satisfies the documented OpenCode Go coding-agent requirements without impersonating OpenCode. The caller still explicitly selects endpoint, model and key; no account, billing or provider fallback is added.

`nix develop --command make check` and `nix develop --command make race` exercise the unchanged v1 tests and v2 acceptance cases: multi-step timing and snapshots, complete tool batches, ordinary tool errors, failure/interruption holds versus reads/duplicates, wake order, execution end/resume, lost admission response with one POST, structured provenance/reply correlation, stale reply refusal, and unknown sending-tool context without replay. Synthetic provider tests are not real-model evidence. A separately authorized hybrid trial used OpenCode Go `deepseek-v4.1-flash`: A chose discovery/send, B used its own fixture/tools and chose correlated replies, and A incorporated them. A built-executable terminal trial also exercised both timings while preserving an unsent draft. These demonstrate local Linux feasibility, not provider comprehension guarantees, macOS qualification, authenticated remote agents or production deployment.

## Optional opaque messaging port

`--messaging-port /path/to/port.sock` (or `KY_MESSAGING_PORT`) explicitly selects a generic JSON-over-Unix integration. With neither set, the standalone Ky-native backend above is unchanged. Ky imports no Hub IDs, product records or Edge storage. Port failure does not switch backends or stop ordinary foreground work. The external service is optional; Ky does not launch it.

The integration's `/bind` receives Ky's runtime-owned `{store_id, conversation_id, execution_id}` and returns opaque `binding` and `scope`. It must qualify that identity against configured native exposure; this is trusted-account runtime attribution, not hostile-process authentication. A binding is immutable for one execution. Reconnect recovers the same scope; resume/replacement has a new binding for fresh sends. Old saved requests retain their original binding and remain inspectable under the integration's applicable read access.

Model tools use the configured backend:

- `list_recipients({})`: `/recipients` returns recipient handles, labels, offers and integration-owned `is_self` markers relative to the bound source. Self remains included and sendable. Ky preserves these opaque results without decoding handles or comparing remote native targets; an older integration omitting the marker supplies no self determination. Handles are not paths or Ky peer targets. Local `whoami` remains available without a successful binding.
- `describe_recipient({handle})`: `/describe` refreshes offers for that exact recipient or return target, never a replacement. An offer describes its supported timings, idle activation, reply context, pending lifetime and evidence. Select an explicitly supplied offer, or the only matching offer automatically; unsupported semantics fail before sending.
- `send_message({to, text, when?, offer?})`: chooses content and destination, not source. Default timing remains `next_model_boundary`; `after_current_run` is explicit.
- `reply({reference, text, when?, offer?})`: the reference identifies a local incoming command. Ky resolves its saved opaque `reply_handle` and refreshes its offers; the model cannot override the sender/return address. This works with non-Ky-shaped handles.
- `inspect_message({request:{scope,id}})`: inspects an original locally recorded outgoing request through its retained binding. It performs no native write, wakes no hold and never resends.

All port operations are POST JSON. Read requests carry `{binding, handle?}` or `{binding, request}`. `/send_message` and `/reply` carry `{binding, request, run_id, tool_call_id, kind, input}`; `input` contains `recipient` or `reply_handle`, selected `offer`, `text` and normalized `when`. Ky saves the immutable request, binding and run/tool identity as `port_send` history before dispatch, then saves `dispatch_entered` before the call. Request identity is distinct from transport and model tool-call IDs. Once dispatch may have occurred, recovery only calls `/inspect`. History repair retains the owning run as well as tool-call ID. No uncertain replay or routing fallback is permitted.

The port returns backend-qualified `admission`, independent `native_admission`, `delivery`, freshness/gaps and readable reply handles. Ky preserves the response as inspectable JSON rather than treating Hub acceptance as native inclusion or task success. Lost results retain the original request. `/v2/messages` adds `port_outgoing` alongside the standalone journal.

V2 commands may carry `integration_context` with opaque `binding`, `message_handle`, optional `reply_handle`, `origin:{label,basis}`, and optional `in_reply_to:{message_handle,local_request?:{scope,id}}`. Ky stores this context with the command and incoming history, never decodes it as a remote Ky target, and renders it as attributed peer content rather than higher-priority instructions. `reply_handle` is a destination; `in_reply_to` is a separate correlation relation. The latter can correlate an early reply to an already journaled local request before the original send result arrives. Live offers do not enter incoming history. Native capability `integration_context: opaque-v1` advertises this addition.

The native owner still controls exact target admission, scheduler barriers, idle activation, failure/interruption holds, execution-bound pending lifetime, trusted tools and draft isolation. No port adds authority to a message. A handle is a scoped lookup key, not a credential or permission to disclose history. The reusable Kybernata integration, when selected, lives outside Ky in Edge and routes through Hub admission even for same-Edge peers.

The external backend additionally accepts explicit `when: "native_default"`
for a recipient advertising weaker native semantics (for example Pi custom
steer). It is never selected as a fallback: the omitted timing remains
`next_model_boundary`, and unsupported offers fail before a send. Standalone
Ky-native tools and incoming timing guarantees are unchanged. Reply context
and backend admission are independent of a recipient's native receipt strength.

## Optional native conversation titles

Live `/v2/state` advertises `capabilities.title_protocol: "ky-title-v1"`.
`conversation.title` contains optional `value` and an opaque nonempty `revision`.
`GET /v2/title` reads that metadata; `POST /v2/title` accepts `caller_id`,
`command_id`, the complete `target` (store/conversation/execution), `title`
and `expected_revision`. Use the revision read from the intended owner.
Text is trimmed, nonempty, single-line UTF-8 without controls or line
separators. This set-only interface does not treat empty text as clear.

The serialized write atomically commits the native name and keyed receipt.
Stale revisions return 409 even for a matching name; matching-revision no-ops
save a receipt without advancing the revision. A real change always gets a
fresh revision, including A→B→A. Exact duplicate keys return the original
receipt before fresh execution/revision checks; changing the command under
the same store-wide title-family key conflicts. This does not authorize a
fresh command addressed to an old execution.

`GET /v2/title/receipt?caller_id=…&command_id=…` reads the original receipt
for the exposed Conversation. It includes the original command, resulting
title/revision, `changed`, and retention (`saved` or `owner_lifetime` for an
ephemeral store). Missing receipts do not authorize replay. Intentional resume
preserves saved title and receipts while changing execution ownership.
Offline session listing reads the same saved title. Startup additively
backfills title revisions for existing sessions without changing history.

Renaming starts no run, submits no prompt, changes no draft and never changes
store, Conversation or execution identity. This metadata has no Hub IDs or
Hub display-override semantics. Full and lean Ky entry points share the
implementation; dependent clients inherit only after intentionally upgrading
Ky. Older owners lacking the capability remain valid read/message targets.

Saved titles reach two more readers. `whoami` reports the current value as
`title`, empty while untitled, so the agent answering about this chat names the
conversation its owner gave it; the read grants no write, and the tool has no
rename or revision capability. That is a disclosure change: a title was display
metadata no model call needed, while a `whoami` result is model input and saved
history like every other tool result. A name chosen for a sensitive conversation
is therefore visible to the selected provider whenever the agent is asked about
its session. The full TUI polls owner state, so a rename by any client appears
without a restart: it leads the footer's left group and, when present, also
becomes the terminal window title, where tabs and panes label themselves. An
untitled session adds nothing to either surface, so the footer stays the working
path and the terminal keeps the title it chose. Budget decides what the footer
prints: a frame too narrow for title and path shows the path alone, and the
deepest path component survives last. The lean inline frontend prints no title.

## Optional native model selection

Live `/v2/state` advertises `capabilities.model_protocol: "ky-model-v1"` on
owners that can resolve a switch; an owner without a model source omits the
field rather than claiming support it cannot serve. `conversation.provider`
and `conversation.model` name the live pair, and `pending_switch` names an
admitted switch waiting for the next model boundary.

`POST /v2/model` admits one select command: `caller_id`, `command_id`, the
complete `target`, `provider`, `model` and `expected` — the provider/model
pair the caller believes is current, as read from `/v2/state`. `provider` is
explicitly empty-able for the direct route. Admission validates the pair
shape, checks the store-wide select-family key, confirms the exact live
target and expected pair, then resolves offline through the same catalog
rules launch applies: no credential is spent, no endpoint contacted, no
inference run. `expected` is lost-update protection, not authentication — a
stale pair returns 409 `model_pair_changed` and changes nothing, and the
refused attempt consumes no key.

The receipt reports the admission decision only: `applied` when the loop was
idle, `pending` when application waits for the next model boundary (a second
admitted switch supersedes it), or `refused` carrying the resolver's error.
`GET /v2/model/receipt?caller_id=…&command_id=…` replays the original
receipt. Exact duplicate keys return it without re-admitting — including
after the pair has moved on — and a different body under the same key
conflicts. Receipts never claim the model was used: application truth lives
in `model_switch` history records, which carry `reason: "native_command"`
for native admissions versus `owner_local` for the TUI's F7 sheet, each with
`pending`/`applied` phases reachable through `/v1/history`.

Socket access is the authority boundary: the 0600 socket in a 0700 discovery
directory already lets any admitted client send messages and interrupts, so
admitting a switch is not a privilege escalation. `expected` guards a
client's read-then-write gap; it authenticates nothing.

## Compaction, raw history and prepared input

Compaction is local context maintenance, not a native delivery command or a new
work run. `GET` history continues to return original append-only records. State
adds `compaction: {status, estimated_tokens, context_window, last_usage?, auto_disabled?, error?, id?}`;
`last_usage` is the accounting the endpoint reported for the most recent work
request, absent when it reports none. A reopened process restores it from the
durable report; a committed checkpoint ends it, because the figure prices content
that the checkpoint has just replaced, and an applied model switch ends it the
same way, because the figure priced a pair that no longer serves. `active` and `run_id` still describe work, not idle summarization. No native
manual-compaction write endpoint is added. The TUI's F6 uses the engine directly;
existing interrupt cancels pending/active maintenance as well as work.
`auto_disabled` reflects the invocation's automatic-compaction setting; manual
compaction remains available. The TUI hides passive idle status when automatic
compaction is disabled or the context window is unknown, but retains maintenance
progress, results and errors.

New additive record kinds are:

- `prompt`: rendered instruction `text`, `source` (`builtin` or `application`)
  and SHA-256 `hash`, scoped by the record's run. Current instructions are
  captured once before that run's first work request, not reread between tools.
  Historical prompt records are evidence, never additional system messages.
- `model_input`: prepared `snapshot` sequence, optional `compaction` ID,
  inclusive summarized boundary `after`, and `prompt_hash`. This is preparation,
  not proof of network transmission, provider acknowledgment or task completion.
- `usage`: endpoint-reported `prompt_tokens` and `completion_tokens` for one
  work request, appended after that request's assistant message and absent when
  the endpoint reports nothing. It describes the request that produced it, is
  never re-sent as model input, and is separate from the aggregate usage stored
  inside a `compaction` checkpoint. Optional `view_bytes` is the input ceiling Ky
  had computed for the view that produced the report; it is what lets a reopened
  process price its first request from measurement instead of from the ceiling. Optional `completion_tokens_details.reasoning_tokens`
  retains the provider's reported reasoning count, not an inferred count. Bounded
  `provider_response` diagnostics retain usage even when generation fails; missing
  usage remains unknown. `provider_request` also records requested `max_tokens`.
- `compaction`: version 1, ID/previous ID, inclusive `covered_through`,
  `first_retained` message locator, source `snapshot`, summary, reason, model,
  credential-free endpoint identity, timestamp, summarizer prompt/hash, work
  prompt hash and optional aggregate provider usage. Original sequence values
  are store-scoped and can have gaps. Only a complete, shrinking checkpoint is
  appended; partial/canceled/failed generation does not replace the prior view.

Provider errors during summarization identify the 1-based failed fragment, requested output
allowance and available usage, without installing partial text. The default
summary allowance is 8,192 tokens (at most 10% of a smaller known window).
Per-model settings apply to the effective model on each invocation; they do not
change saved conversation identity, receipts or the no-replay resume contract.

Model input uses current instructions, one labeled historical summary, retained
messages and exact runtime recovery evidence for omitted uncertain effects.
Complete tool batches stay together, including synthetic unknown-result repair.
Recovery correlation remains run plus tool-call ID. Native references, opaque
requests/bindings and recorded backend evidence come from original journals,
not lossy summary prose. A sending tool's completion does not establish delivery.
Inspection, reply resolution, deduplication and command receipts continue to use
the original records. Compaction performs no send, replay or target change.

`read_history({sequence?, offset?, limit?})` is local to the current conversation
in both messaging backends. Defaults are sequence/offset zero and 8,192 bytes;
limit is 1..65,536 bytes. The result contains one original record's `sequence`,
`run_id`, `kind`, `data_fragment`, byte `offset`, and `next_sequence`/`next_offset`.
Follow that cursor until `done: true`. A page can finish a UTF-8 rune up to three
bytes beyond the requested limit. Reassemble fragments by their offsets to
recover exact JSON; no other conversation can be selected through this tool.
These are response page bounds, not history-retention or execution quotas.

Maintenance and work share one serialized owner. Arrivals during summarization
remain admitted without blocking on the network request; eligible
`next_model_boundary` input catches up before the next prepared work request.
`after_current_run` still refers only to a real work run. A new message during
idle maintenance has no fictitious run barrier. Canceling idle maintenance does
not wake held input. A fresh deliberate message retains its existing wake
semantics, and unsent TUI drafts remain local.

Intentional resume creates a fresh execution without inference or tool replay,
then uses the persisted summary on deliberate continuation with current
instructions. Unsupported/corrupt checkpoints leave raw history accessible but
fail affected inference with an attributable diagnostic, rather than guessing a
cutoff. Older binaries ignore these additive records and can send all raw
messages again. The CLI's known-window/estimation controls and failure behavior
are described in the README. Configuration/asset loading, tokenizer accuracy,
real-model summary quality and arbitrary cross-provider reasoning compatibility
are not established by the deterministic compaction tests.

A disposable OpenCode Go / DeepSeek trial separately exercised compaction,
original-history retrieval and inference-free reopen. Three default-allowance
summary samples completed, but summary prose weakened peer attribution in one
sample. A controlled changed-prompt comparison produced a stale answer prefix
with both compacted and full history despite correct current prompt delivery.
Treat prepared-input evidence as evidence of the selected input, not model
adherence; keep original qualified records available for operational decisions.

## Offline retained-history interface

`ky retained-history --store /absolute/existing/store` (also `kyl`) lists saved
conversation metadata with `protocol: "ky-retained-v1"`, the native `store_id`
and `conversations`. Adding `--conversation <native-id>` selects exactly that
conversation and adds its original ordered `records` (absent for empty history).
Record envelopes, sequence gaps, unknown kinds and raw JSON are preserved; this
is not a prepared/compacted model-input view. Missing conversations fail rather
than selecting a recent conversation. Store and metadata/records come from one
SQLite read transaction. No live execution ID or control handle is invented.

Unlike the legacy `--list`/`--history` path, this command runs before application
configuration, extensions, providers, owner locks, runtime discovery or engine
initialization. An explicit absolute store path is required. It opens only an
existing database with SQLite `mode=ro` and `query_only`, creates no directories,
performs no migrations, acquires no execution and never reconciles pending
commands or interrupted tools. Older stores without optional provider/title
tables return absent metadata without backfilling them. Existing offline flags
and live v1/v2 owner contracts are unchanged.

Ordinary SQLite WAL shared-memory/sidecar coordination may still be needed when
a writer is open; read-only does not claim an immutable filesystem or permit
ignoring uncheckpointed WAL. Saved records and schema are never changed. Access
is the existing local OS-account boundary; connectors remain responsible for
selected stores and conversation scopes. No recursive discovery, subprocess
supervision service, native launch, inference, resume or tool replay is added.
The snapshot is currently unpaged; callers may bound transport and project
their own pages without treating sequence gaps as missing records. Ephemeral
owner-lifetime history cannot be recovered through this interface.

### Batched discovery summaries

Inventory additionally advertises `summary_protocol: "ky-retained-summary-v1"`.
Readers that do not see that exact capability keep using ordinary conversation
exports without probing another command. Both `ky` and `kyl` implement the same
shared reader; the lightweight executable does not have a separate store engine.

After filtering inventory by enabled read scope and excluding qualified live
owners, call `retained-history --store /absolute/existing/store --summaries`.
Supply JSON on stdin (not transcript data or an unbounded argv list):

```json
{
  "store_id": "native-store-id",
  "conversations": [
    {"conversation_id": "native-conversation-id", "directory": "/selected/cwd"}
  ]
}
```

The store ID must match; each requested ID must be unique and have an absolute
expected cwd. In one read-only transaction, the reader rechecks store and cwd
before scanning any records for a target. It returns `protocol:
"ky-retained-summary-v1"`, `store_id`, an empty `conversations` array and
`summaries` in request order. Each summary carries current `conversation`
metadata, `revision` and optional `run_ended`. No original record bodies are
returned. Request input is bounded to 64 MiB as a transport protection, not a
conversation or retention quota.

`revision` is lowercase SHA-256 of the JSON array of original records in sequence
order, with the same field shape/JSON escaping as ordinary exports; empty history
hashes `[]`. Positive strictly increasing positions are required, but gaps are
valid. `run_ended` is the latest valid RFC3339Nano `ended` timestamp after the
Unix epoch among `run` records, normalized to UTC. Creation time is separate
metadata, so consumers retain their own creation-versus-run activity rule.

An individual missing/moved target returns `error: "target_changed"`; invalid
records return `invalid_history`, and a record query/read fault returns
`history_unavailable`. Such items have no revision. Unrequested and moved
conversations' records are not read. A store mismatch, metadata failure, failed
transaction or malformed request fails the command rather than publishing a
successful empty batch. Consumers may recover through fresh qualified exports;
they must distinguish a broken advertised capability from an older reader.

Summaries stream each selected history through the digest calculation; they do
not cache records, persist summary state, change schemas or avoid native record
scans. They reduce helper startup and full-history transport for discovery.
Metadata/content are reread each invocation, including same-head replacement
bytes and title-only changes. Native paging, watches, live history-head caching,
execution/control qualification and owner lifecycle are unchanged.
