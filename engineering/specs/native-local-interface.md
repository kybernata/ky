# Native local interface

**Date**: 2026-12-07

**Status**: implemented

---

## Overview

This is a small native PoC contract, not Kybernata's product wire schema or a stable public SDK. Foreground ky owns one live conversation execution, exposes JSON HTTP over a private Unix socket, and remains the owner when a connector disconnects. There is no network listener, daemon auto-start, terminal-byte API or PTY allocation. Local-interface startup failure produces a stderr warning and leaves standalone full/inline terminal operation available; headless requires the interface and exits with an error if startup fails. Neither enables an insecure network fallback.

**Related Documents**:

- [Adopted v2 message contract](native-messages-v2.md)
- [Optional opaque messaging port](messaging-port.md)
- [Current integration status](integration-status.md)
- [Optional native conversation titles](conversation-titles.md)
- [Compaction, raw history and prepared input](compaction.md)
- [Offline retained-history interface](retained-history.md)
- [Executable extensions: submitted-input transformation](executable-extensions.md#submitted-input-transformation)

---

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

### Shutdown signals

Orderly shutdown cancels and joins engine work before releasing store ownership,
and removes this execution's descriptor/socket. Every frontend shares one handler
for SIGTERM and SIGHUP, in application assembly rather than in each terminal, so a
supervisor's stop request or a closed terminal window or pane ends the owner the
way a Quit key does and the pair is removed on the way out. SIGINT is unchanged:
the full terminal reads Ctrl-C as a key, the inline terminal interrupts active work
with it, and headless keeps its own SIGINT handling. A request to stop is an
orderly exit, not a failure. SIGKILL and a crash still skip every handler, so
cleanup cannot be promised; that is what the
[startup sweep](#stale-entry-sweep) is for. The pending-command and
uncertain-effect recovery semantics in
[Loss, shutdown and continuation](#loss-shutdown-and-continuation) are unchanged.
Intentional resume creates a new execution and never resends old pending input or
interrupted tools.

### Local drafts and key bindings

Inline keeps its local unsent draft outside the engine. A native message may
activate work while a local prompt is open without consuming that draft; inline
defers runtime output until submission to avoid corrupting the editor.
The engine and native reads continue normally. Headless has no local draft. The
full and inline terminal composers use Enter submission, Ctrl+X deferred
submission and Ctrl+J as the newline fallback, retaining distinguishable
Shift+Enter, Alt+Enter and bracketed paste as documented in the
[Terminal frontends](terminal-frontends.md#shared-input-keys). Redirected input retains
explicit 0x04 separators. None of these key bindings is a wire-level requirement.

## Discovery and qualification

Descriptors appear in `$XDG_RUNTIME_DIR/ky`, falling back to `$TMPDIR/ky-UID` (normally `/tmp/ky-UID`), with mode 0700 for the directory and 0600 for descriptors/sockets. Discovery directory paths must be short enough for the OS Unix-socket path limit. Each execution uses an opaque random name. Descriptors preserve `protocol: ky-local-v1` and add `protocols: ["ky-local-v1", "ky-local-v2"]`, alongside `socket`, `pid` and `initial_state`. They are renamed into view only after listening. State (`initial_state`, `/v1/state` and `/v2/state`) also carries `application`: the assembled application name, `ky` or a brand such as `xy`. Every brand publishes into this one directory with the same protocols, so readers use `application` to tell owners apart; an owner from an older build omits it and is plain Ky. The field is a self-reported label, not an identity proof or an access grant. Normal exit removes the descriptor/socket.

### Qualifying a descriptor

Treat a descriptor as a proposal: connect, GET `/v1/state` and compare the qualified `store_id`, `conversation_id`, `execution_id` with the intended target. PID/cwd/path are diagnostic metadata, not native identity. Do not attach terminal input based only on cwd. Anyone running as this OS account can use this native interface with that account's trusted tool authority; the local boundary is not per-client authentication.

### Stale-entry sweep

Because an exit that cannot run its cleanup leaves a pair behind forever - only its owner may remove it, and every reader pays for it on every pass - an owner sweeps the directory for provably dead pairs before it publishes its own, and a discovery read may prune a pair whose socket has just refused the qualification request that proves it dead. A descriptor is dead only when it is a regular file, its `socket` field is exactly the path its own execution name implies, and that path holds a socket file that refuses connections or holds nothing at all; a live owner can never have such a descriptor, because publishing happens after listening. An orphan socket is dead only when it also refuses connections and is older than a one-minute grace period, which is the window in which a starting owner legitimately has a socket before a descriptor. Temporary descriptors are removed on the same age rule. Nothing else is touched: names that are not execution IDs, symlinks, other file types, unreadable or unparsable descriptors, socket paths outside the directory and any uncertain dial outcome all stay, the sweep is bounded so a large backlog cannot delay a start, and it logs one count rather than a line per pair. A process ID is never proof of anything, because process IDs are reused. This is the only cross-process deletion Ky performs, and it is deletion of an entry whose own socket has refused the connection its descriptor claims.

### Offline cleanup command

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

### Cleanup bounds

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

## Compatible v1 endpoints

- `GET /v1/state`: qualified current target, conversation metadata, `active`, queued-message count `pending`, transient `partial` text, current `tool`, transient `phase` (loop activity while `active`: `preparing` context, `waiting` on the endpoint, `thinking` on reasoning deltas, `writing` answer text, `calling` a tool call into existence, `running` a dispatched tool; empty when nothing is engaged), `last_error`, and receipt/history `retention` (`saved` or `owner_lifetime`). `phase` is display guidance from the owner's loop, not model introspection: it reports what the stream is delivering right now, and readers must not treat absence as a claim about what the model was doing. This is a current snapshot, not an event cursor or task-success receipt. `history_head` is `{"sequence": n}`, where `n` is the highest history `sequence` for this conversation (0 when none). Sequence is store-scoped, monotonic and never reused, and it moves exactly when a record is appended to this conversation. The head is a snapshot, not a cursor: a client that fetched with `after=` takes its next cursor from the highest `sequence` it actually received, not from a head read earlier. Absence of `history_head` means unknown: read the full history. With `owner_lifetime` stores, sequences restart with a new store, so key caches by `store_id` + `conversation_id` + `execution_id`.
- `GET /v1/history`: a full immutable-record snapshot for the current conversation. Each record has store-scoped `sequence`, `run_id`, `kind` and `data`. Kinds currently include `message`, `partial`, `tool_start`, `run_start` (target/model) and `run` (settlement/error, plus `ended` as RFC 3339 UTC and `elapsed_ms` when the run recorded its span). `elapsed_ms` is wall-clock engagement of the owner's work loop, not provider or model time; a `run` record without those keys means unknown, and readers must not treat it as zero. Unknown records remain inspectable JSON. Re-read after observation gaps. Optional `after=<sequence>` (integer >= 0) returns only records with a greater `sequence`, in order; optional `limit=<n>` (integer >= 1) caps the count; a client re-requests with `after=<highest sequence received>` until it gets fewer than `limit` records (or `[]`). A repeated, empty, signed, non-digit or zero-limit parameter, or a malformed query string, is HTTP 400 with `{"error": ...}`. Without parameters the body is the full snapshot, unchanged; unknown parameters are ignored. There is no stream API yet.
- `POST /v1/commands`: a complete command (see [Command admission](#command-admission)). No native launch/resume is implied.
- `GET /v1/receipt?caller_id=…&command_id=…`: look up the original key, without executing/resending it. A new connection to a resumed owner can read an old durable receipt from the same store; that does not retarget the old command.

### Command admission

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

### Scheduling while busy

When busy, newly admitted messages wait until the next valid model-input boundary: after all tool results for the previous assistant message. They never edit a TUI draft or splice between a function call and its result. Input committed after the run already prepared a model-input snapshot is stored with a scheduling prefix telling the model the message arrived mid-work, to address it, and to resume the interrupted task unless the message redirects, pauses or cancels it; the prefix is part of the saved user message, not separate evidence, and both transcripts strip it for display. Tools execute sequentially. Model stream fragments are never tool authorization; only a fully completed, correlated tool response can be dispatched. There are no automatic provider retries or lifetime/tool-call budgets.

### Error statuses

An existing key with the identical full command returns its existing receipt without another enqueue. Reusing it for another payload/target returns HTTP 409 `command_conflict`. A new command aimed at another/old execution returns HTTP 409 `stale_or_wrong_target`. A missing key returns HTTP 404. Ordinary storage errors return HTTP 500. Invalid JSON returns HTTP 400. These statuses are not a guarantee that a connector saw the original write outcome.

## Loss, shutdown and continuation

After a lost reply, reconnect and look up the **same caller/key**; never manufacture a new key to retry uncertainty. A 404 is absence at that instant, not proof that an already in-flight handler cannot later admit. This interface has no close/fence operation for that ambiguity. Keep observing or report uncertainty. The eventual Edge must persist its native target and original command identity before phase entry/write, and reconcile by reads only.

Accepted messages not yet included remain inspectable receipts. After a failed/interrupted turn, the in-memory queue waits for another deliberate message; it is not silently canceled or sent in the background. Closing/resuming does not restore that queue or redirect its old commands to a new execution. Pending message receipts become `not_included_execution_ended` on orderly close or when an exclusive new owner establishes the old execution has ended from intact native evidence. Corrupt or inconsistent evidence fails recovery explicitly rather than guessing delivery. Included evidence never regresses to pending. Interrupt receipts remain separate cancellation-request evidence.

### Submitted-input transformation

An enabled [input.transform](executable-extensions.md#submitted-input-transformation)
hook derives only explicitly admitted text at inclusion, before Skills expansion.
Its original command/target/timing stays immutable. Failure excludes that input
with receipt delivery `not_included_transform_failed`; it does not claim provider
delivery or child-effect cancellation. Identical-key duplicates never retry the
hook; intentional resubmission uses a new key. History retains original/effective
text, qualified invocation IDs, source/order and optional Skill captures. Reads,
passive observers and admission do not wait on the child, and no unsent draft is
sent. See the [hook contract](executable-extensions.md#submitted-input-transformation)
for cancellation, deadline and storage-uncertainty details. Existing pending
execution-end and run-hold semantics remain unchanged.

### Uncertain tool effects

Tool intent is stored before dispatch and tool results afterward. If execution ends in the gap, missing effects stay unknown. Resume constructs explicit unknown-result context for unmatched tool calls; it does not execute them. A model can still decide on a new action after an intentional continuation, so this is no general exactly-once-effect guarantee or safety sandbox. There is no automatic crash recovery, process snapshot, or filesystem rollback.

## Integration Points

### With Kybernata Edge

The first Edge integration must add product scopes, native qualification/mapping, phase/evidence journaling, observation/reconciliation and Hub routing in Kybernata. ky must not mint Hub Thread IDs or access Edge databases. General terminal-host pairing, input coordination and pending permission/question responses are deferred; discovery and native messaging do not claim atomic terminal-input fences.

---

## Revision History

| Version | Date | Changes |
| --- | --- | --- |
| 1 | 2026-12-07 | Initial version |
