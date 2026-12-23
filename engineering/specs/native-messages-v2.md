# Adopted v2 message contract

**Date**: 2026-12-07

**Status**: implemented

---

## Overview

Implemented from **Concrete Ky contract — adopted**, [design revision 4](https://ampcode.com/artifacts/inter-agent-inbox-design-51246c03-6946-42b6-ae1a-aeea44116db4), November 17, 2026. V2 adds communication to the existing foreground owner, not a daemon, broker, Hub API, permission layer, product quota or offline queue. Saved history remains the default and trusted file/shell tools remain available. A process must already be alive to receive a message; discovery and sending never launch or resume it.

**Related Documents**:

- [Native local interface](native-local-interface.md)
- [Optional opaque messaging port](messaging-port.md)
- [Optional native conversation titles](conversation-titles.md)
- [Compaction, raw history and prepared input](compaction.md)
- [Model selection and switching](model-selection.md)

---

## Endpoints

- `GET /v2/state` adds `capabilities`, the same optional `history_head` as v1, current `run_id` when active, and `hold_reason` when queued input is held. Capabilities advertise `message_protocol: ky-message-v1`, `timings: [next_model_boundary, after_current_run]`, `idle_activation: start_run`, and `pending_lifetime: execution`. `retention: saved | owner_lifetime` describes retained evidence, not future delivery.
- `POST /v2/commands` admits one complete message and returns immediately with admission/delivery/run evidence. It never waits for a model answer. V2 accepts messages only; interrupt remains a distinct v1 control.
- `GET /v2/receipt?caller_id=…&command_id=…` reads the original command and current evidence in this conversation. No scheduling, resend or read acknowledgment occurs.
- `GET /v2/messages` returns full `incoming` and locally retained `outgoing` snapshots, including qualified references. Incoming includes admitted-but-pending messages; it is not a transcript or delivery acknowledgment. [`/v1/history`](native-local-interface.md#compatible-v1-endpoints) retains native records, including `incoming_message` envelopes and `outgoing_send` journal phases. Re-read full snapshots after a connection gap; there is no cursor/watch protocol.

### Target qualification

A sending client verifies the live v2 state and exact target before sending. A v1-only owner is unsupported, not a reason to submit a text envelope through v1 instead. A handle contains the complete target and socket, with directory and capabilities for discovery diagnostics. Labels, PID and cwd do not identify a destination. The model tool schema requires `to.target` and `to.socket`; the runtime checks live capabilities rather than trusting a model-supplied capability claim.

## Immutable commands and attribution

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

### Deduplication

Deduplication compares decoded canonical fields, including the normalized timing default, before checking the current execution. Exact duplicates return retained evidence without enqueueing, even through a resumed owner. Changed text, source, target, timing or reply relation under the same key conflicts. A new key must address the exact current execution. A receipt lookup on a resumed owner may read an old command; it does not authorize a new admission to that old execution.

### Attribution

When source is absent, attribution is `external_client`, never an invented agent sender. A declared source, including `ky_agent`, has receiver attribution `declared_local_client`. The sender's own outgoing journal can establish `native_runtime_tool_context` binding; it is not receiver-authenticated provenance. Native tools supply source, caller/key, run and tool-call identity themselves; their schemas let the model supply none of those claims. A received `in_reply_to` is labeled `declared_unverified`: it records a relation, not proof that a body answers a question or permission to disclose history. The reply tool verifies its incoming reference locally and uses that message's source execution; there is no arbitrary reply-to address.

### Rendering to the model

V2 input is rendered as labeled peer content with its qualified command metadata available to the model, even when the provider representation uses the user role. It is not a system instruction or human authorization. Structured source and correlation are retained independently of that representation. Local Enter remains ordinary human input. Incoming messages never read or mutate the local unsent editor draft, and ordinary assistant prose is never forwarded automatically.

## One shared scheduler, two inclusion boundaries

A run is one scheduler-owned model/tool loop ending in a terminal run record. A run ID exists before the owner is exposed as active. Admission, target validation, sequence assignment, barrier capture and run transitions are serialized by the same scheduler lock. Local Enter and v1 messages share this scheduler and retain next-safe-boundary behavior.

- **`next_model_boundary` (default):** include before the next uncommitted model-input snapshot. A provider request already in flight is unchanged. Finish its entire tool-result batch before adding new input. A tool-free final answer settles that run; new queued input then starts a subsequent run.
- **`after_current_run`:** capture `wait_for_run_id` if a run is active at admission. Exclude the message from every input snapshot of that run, including tool continuations. It becomes eligible after that run terminates. With no active run, it is immediately eligible and starts work; it does not wait for an unrelated future run or broader task success.
- At a boundary, include eligible messages in admission order. A deferred message does not block a later eligible default message. An arrival after the snapshot waits for the next boundary. No maximum latency, priority lane or fairness guarantee against an indefinitely continuing run is claimed.
- The mid-run marker applies only when the including run already committed a `model_input` record. Run-initial input — including eligible input caught up before a run's first prepared snapshot after [compaction](compaction.md) — and input deferred into a later run carry no marker.
- A normal settlement allows pending eligible input to start the next run. Failure/interruption establishes `hold_reason: previous_run_failed_or_interrupted` and holds already queued messages. A newly admitted message or deliberate local Enter releases the hold and includes eligible pending input in order. Reads, reconnects and exact duplicates do not wake it. An admission ordered before failure settlement stays held; one ordered after settlement releases the hold. An ordinary tool error is a tool result, not automatically a failed run.

## Evidence and storage boundaries

V2 receipts echo the full normalized `command` and its `reference`. `admission` has `state: accepted` and `sequence`. `delivery` has independent `state: pending | included | not_included_execution_ended`, optional `wait_for_run_id`, `included_run_id`, `history_sequence`, and `basis: native_model_input_history` once included. Pending reasons distinguish `awaiting_model_boundary`, `awaiting_run_end`, and the failure/interruption hold. `run` independently reports `running | settled | failed_or_interrupted | unknown` and its run ID. `attribution`, optional `reply_relation`, and `retention` qualify those facts. Replies are separate messages with `in_reply_to`, not a receipt success state.

Admission stores the immutable command and selected barrier transactionally before acknowledgment or enqueue. Inclusion atomically stores its provider-context message, structured envelope and run/history evidence. Receipt reads join those facts in one SQLite snapshot. Admission sequence is ordering, not a history cursor; history sequence identifies saved model input, not provider receipt. If the next provider call fails, delivery remains included while the run records failure. A settled run is not verification that a requested task succeeded.

Pending input is execution-bound. Close/resume never restores it, silently retargets it, or relaunches an owner. Under the exclusive conversation lock, a new owner may mark old pending messages ended only with intact native evidence and no committed inclusion. Missing/corrupt evidence is reported explicitly, not converted to invented success or non-delivery. There is no distributed transaction between sender and receiver and no exactly-once provider/tool-effect guarantee.

## Sender recovery and model tools

- `whoami({})` returns `{target:{store_id,conversation_id,execution_id},backend:"standalone"|"port"}` from the current owner, plus `run_id`, `tool_call_id`, `provider`, `model`, `title`, `executable`, `ephemeral` and `resume_command`. Conversation is the retained session/history ID; execution is the exclusive owner and changes on resume; run is the current scheduler-owned model/tool loop; tool-call identity is scoped to that run. Provider is empty for direct connections. `title` is the current native [conversation title](conversation-titles.md), empty while the Conversation is untitled; it is the saved value the next refresh reads, so a rename by another client is what a later call reports. Knowing it grants no rename: the tool still has no metadata-write capability. The resume command addresses saved history through the invoked executable and absolute store path, excluding credentials, endpoints and invocation overrides; it is empty for ephemeral sessions or when executable identity is unavailable. Normal ownership and provider configuration still apply. It is read-only and local even when discovery or the selected integration is unavailable. Intentional resume retains store/conversation but reports the new execution. It does not bind the integration, invent an externally addressable handle, expose a provider request ID, or add metadata-write capabilities to native state.
- `list_recipients({})` enumerates the configured local discovery directory and verifies live v2 descriptors. Model results add `is_self` by exact store/conversation/execution equality, not cwd, model, label or store alone. Self remains included and sendable. Discovery neither creates an allowlist nor launches owners.
- `send_message({to, text, when?})` binds runtime source/key, saves the intended command and target, then records `dispatch_entered` before making one POST. It returns admission, definite refusal, conflict or uncertainty promptly, never waits for a reply, and never falls back to another transport.
- `inspect_message({reference})` reads local incoming evidence or refreshes the original outgoing key. It may find the same saved store/conversation through a resumed live owner, by reads only. It retains the old target and does not resend, release holds or retarget delivery. A refresh cannot regress included evidence. Locally captured refresh results remain inspectable in outgoing history.
- `reply({reference, text, when?})` resolves a retained incoming message, uses its original source execution, and creates a new runtime-bound send with `in_reply_to`. Missing/unusable sources and stale executions fail rather than following a same-name replacement.

### Re-executing a sending tool call

Re-executing a recorded sending tool call consults its original intent. After entry into dispatch, only original-key inspection is allowed; a 404 means absent at lookup time, not proof that an older handler cannot still admit. A positively established pre-dispatch failure can continue that original intent. A newly generated model call is a new intention, not a recovery shortcut. Unknown-result context on intentional resume retains the original send reference and never replays the tool. History repair correlates the owning run and tool-call ID together, so a provider reusing a call ID in a later run cannot replace an earlier unresolved send's reference. Canceling the sender's wait does not cancel recipient admission or work.

## Error Handling

V2 error bodies name codes: HTTP 400 `invalid_command`, 409 `command_conflict` or `stale_or_wrong_target`, 404 `not_recorded`, 500 `storage_error`. All advertised timings are implemented; clients recognize 422 `unsupported_delivery` when a qualified peer refuses an unavailable timing. Transport loss, malformed responses and 5xx retain uncertainty. Only a validated pre-admission refusal establishes no admission for that request; a conflict requires inspection of the existing key. There is no API to close/fence an unadmitted key, edit/withdraw a queue entry, launch an owner or change permissions.

## Verification

`nix develop --command make check` and `nix develop --command make race` exercise the unchanged v1 tests and v2 acceptance cases: multi-step timing and snapshots, complete tool batches, ordinary tool errors, failure/interruption holds versus reads/duplicates, wake order, execution end/resume, lost admission response with one POST, structured provenance/reply correlation, stale reply refusal, and unknown sending-tool context without replay. Synthetic provider tests are not real-model evidence. A separately authorized hybrid trial used OpenCode Go `deepseek-v4.1-flash`: A chose discovery/send, B used its own fixture/tools and chose correlated replies, and A incorporated them. A built-executable terminal trial also exercised both timings while preserving an unsent draft. These demonstrate local Linux feasibility, not provider comprehension guarantees, macOS qualification, authenticated remote agents or production deployment.

---

## Revision History

| Version | Date | Changes |
| --- | --- | --- |
| 1 | 2026-12-07 | Initial version |
