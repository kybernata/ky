# Optional opaque messaging port

**Date**: 2026-12-07

**Status**: implemented

---

## Overview

`--messaging-port /path/to/port.sock` (or `KY_MESSAGING_PORT`) explicitly selects a generic JSON-over-Unix integration. With neither set, the standalone Ky-native backend ([native local interface](native-local-interface.md) and [v2 message contract](native-messages-v2.md)) is unchanged. Ky imports no Hub IDs, product records or Edge storage. Port failure does not switch backends or stop ordinary foreground work. The external service is optional; Ky does not launch it.

**Related Documents**:

- [Native local interface](native-local-interface.md)
- [Adopted v2 message contract](native-messages-v2.md)

---

## Binding

The integration's `/bind` receives Ky's runtime-owned `{store_id, conversation_id, execution_id}` and returns opaque `binding` and `scope`. It must qualify that identity against configured native exposure; this is trusted-account runtime attribution, not hostile-process authentication. A binding is immutable for one execution. Reconnect recovers the same scope; resume/replacement has a new binding for fresh sends. Old saved requests retain their original binding and remain inspectable under the integration's applicable read access.

## Model tools

Model tools use the configured backend:

- `list_recipients({edge?, harness?, directory?})`: `/recipients` returns recipient handles, labels, offers and integration-owned `is_self` markers relative to the bound source. Self remains included and sendable. Ky preserves these opaque results without decoding handles or comparing remote native targets; an older integration omitting the marker supplies no self determination. Handles are not paths or Ky peer targets. Local `whoami` remains available without a successful binding.
- `describe_recipient({handle})`: `/describe` refreshes offers for that exact recipient or return target, never a replacement. An offer describes its supported timings, idle activation, reply context, pending lifetime and evidence. Select an explicitly supplied offer, or the only matching offer automatically; unsupported semantics fail before sending.
- `send_message({to, text, when?, offer?})`: chooses content and destination, not source. Default timing remains `next_model_boundary`; `after_current_run` is explicit. `to` may be a handle or a recipient name; Ky resolves it once through `/describe`, which answers with the single matching recipient or refuses, and sends to the returned handle. A refused offer selection names the timings the recipient does offer.
- `reply({reference, text, when?, offer?})`: the reference identifies a local incoming command. Ky resolves its saved opaque `reply_handle` and refreshes its offers; the model cannot override the sender/return address. This works with non-Ky-shaped handles.
- `inspect_message({request:{scope,id}})`: inspects an original locally recorded outgoing request through its retained binding. It performs no native write, wakes no hold and never resends.

With a port configured, `whoami` adds this session's `directory` and a `messaging_listing` note: peers can list the session only while its directory is inside an enabled scope of the Edge's ky component, and only after its first prompt is saved, about a minute before it appears. Instant listing is not provided.

## Sender status

The TUI status row shows the newest `send_message` or `reply` from this session's history, by the last part of the recipient name `/describe` returned, usually its title: `sending`, `admission unknown, don't resend`, `refused, nothing sent`, or `admitted` followed by `delivered (pending)`, `delivered (included)`, `held by recipient` or `not delivered: recipient ended`, and `reply received` once an incoming message whose `in_reply_to.local_request` names that request is in history. It reads only saved `port_send` evidence, which changes when Ky or the model inspects, so it never polls, inspects or sends on its own. A linked reply also counts as admission.

### Native default timing

The external backend additionally accepts explicit `when: "native_default"`
for a recipient advertising weaker native semantics (for example Pi custom
steer). It is never selected as a fallback: the omitted timing remains
`next_model_boundary`, and unsupported offers fail before a send. Standalone
Ky-native tools and incoming timing guarantees are unchanged. Reply context
and backend admission are independent of a recipient's native receipt strength.

## Port operations

All port operations are POST JSON. Read requests carry `{binding, handle?}` or `{binding, request}`. `/send_message` and `/reply` carry `{binding, request, run_id, tool_call_id, kind, input}`; `input` contains `recipient` or `reply_handle`, selected `offer`, `text` and normalized `when`. Ky saves the immutable request, binding and run/tool identity as `port_send` history before dispatch, then saves `dispatch_entered` before the call. Request identity is distinct from transport and model tool-call IDs. Once dispatch may have occurred, recovery only calls `/inspect`. History repair retains the owning run as well as tool-call ID. No uncertain replay or routing fallback is permitted.

The port returns backend-qualified `admission`, independent `native_admission`, `delivery`, freshness/gaps and readable reply handles. Ky preserves the response as inspectable JSON rather than treating Hub acceptance as native inclusion or task success. Lost results retain the original request: Ky inspects it once at once, and reports "nothing was sent" only when the port refused and holds no record of the request. An answer whose `admission.state` is still `unknown`, such as a view the Edge saved after the Hub's response was lost, is settled the same way. While admission stays unknown, the tool result tells the model that the message may still arrive, that it must not resend or offer a resend, even a manual one, and that `inspect_message` on the same request shows progress. A view whose admission was refused carries the Hub's reason and the step that applies: relist and choose again when the recipient changed, never retarget automatically. A later identical `send_message` or `reply` (same handle, offer, text and timing) whose earlier request may still take effect is inspected and returned, not sent again; only a known refusal or settled admission lets the same message go as a new request. `/v2/messages` adds `port_outgoing` alongside the standalone journal.

## Incoming integration context

V2 commands may carry `integration_context` with opaque `binding`, `message_handle`, optional `reply_handle`, `origin:{label,basis}`, and optional `in_reply_to:{message_handle,local_request?:{scope,id}}`. Ky stores this context with the command and incoming history, never decodes it as a remote Ky target, and renders it as attributed peer content rather than higher-priority instructions. `reply_handle` is a destination; `in_reply_to` is a separate correlation relation. The latter can correlate an early reply to an already journaled local request before the original send result arrives. Live offers do not enter incoming history. Native capability `integration_context: opaque-v1` advertises this addition.

## Authority boundaries

The native owner still controls exact target admission, scheduler barriers, idle activation, failure/interruption holds, execution-bound pending lifetime, trusted tools and draft isolation. No port adds authority to a message. A handle is a scoped lookup key, not a credential or permission to disclose history. The reusable Kybernata integration, when selected, lives outside Ky in Edge and routes through Hub admission even for same-Edge peers.

---

## Revision History

| Version | Date | Changes |
| --- | --- | --- |
| 1 | 2026-12-07 | Initial version |
| 2 | 2026-12-29 | Unknown admission after an answered send, no resend offers, whoami listing note, sender status |
