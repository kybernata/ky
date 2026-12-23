# Compiled observation plugins

**Date**: 2026-12-08

**Status**: implemented

---

## Overview

`Plugins` registers trusted Go packages, not dynamic Go shared objects or
filesystem-discovered code. Each registration has a unique nonempty name and
Start function. Both frontends bundle `extensions/herdr`; names must also be
unique across bundled and application plugins. Compose and Tools are unchanged.

**Related Documents**:

- [Public application composition](application-composition.md)
- [Executable extensions](executable-extensions.md)
- [Current integration status](integration-status.md)
- [Herdr presence](herdr-presence.md)
- [Architecture overview](../architecture/overview.md)

---

## Data Schema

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

## Start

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

## Sampled feed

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

## Error Handling and shutdown

Run errors detach that observer with a diagnostic, without stopping Ky or
automatically restarting/replaying the callback. Returning from Run does not
call Close or prove owner shutdown. On orderly application return the host
cancels and joins observation, then invokes successful registrations' Close
functions in reverse order, before closing native/engine ownership. Each Close
receives a fresh one-second context; cleanup failures are diagnosed. This is
best-effort resource cleanup, not a final engine-settlement event. Crashes cannot
run it. Start, Run and Close must cooperate with cancellation: in-process Go
code cannot be forcibly stopped or isolated from memory, secrets or panics.

## Integration Points

This compiled surface supplies no mutation/control authority, prompt/tool
payloads, interception hooks or installation manager. The separately negotiated
[executable binding](executable-extensions.md) adapts these detached facts and
lifetime rules without exposing the engine/store graph or changing this API.
Compiled applications pin a compatible Ky Go
module revision and rebuild. See [`extensions/herdr`](../../extensions/herdr/herdr.go)
for a complete consumer using only this public boundary, and
[Herdr presence](herdr-presence.md) for automatic activation.

### Integration status reports

Plugins may call optional `Execution.ReportStatus(IntegrationStatus)` from
Start, Run or Close. The host binds the item name to the registration, copies
the value, and replaces only that plugin's execution-local snapshot. The sink
is safe to call concurrently and supplies no submission/tool authority. It can
be nil in another host. Merely reporting status does not start a feed/timer;
an unattached plugin can continue returning an empty Observer without reporting.
Do not include secrets. Local reason text may contain paths; translators must
not forward it by default. See [native status](integration-status.md).

## Revision History

| Version | Date | Changes |
| --- | --- | --- |
| 1 | 2026-12-08 | Initial version |
