# Model selection and switching

**Date**: 2026-12-07

**Status**: implemented

---

## Overview

The running owner execution can change the provider/model pair it uses for
subsequent runs, mid-session, without relaunching. It is an owner act, like
renaming a title or pressing F6 — never model input, never automatic, and
never a fallback. What it is **not**: agent-initiated switching (rejected; see
[ADR-0001](../decisions/0001-switch-models-only-through-owner-channels.md)),
conversation-history translation (the new model receives the same verbatim
history), or any form of "try this model, else keep that one".

Launch resolution of the pair and the catalog it reads are described in
[provider-owned models](provider-models.md) and
[per-model budgets](provider-models.md#per-model-budgets). This page covers
the pair after launch: the saved pair that resume restores, the switch
semantics, and the two switch surfaces — the TUI's [F7 sheet](#f7-model-sheet)
and the native [`POST /v2/model` endpoint](#native-model-selection).

**Related Documents**:

- [ADR-0001: Switch models only through explicit owner channels](../decisions/0001-switch-models-only-through-owner-channels.md)
- [ADR-0002: Apply model switches at the next model boundary](../decisions/0002-apply-model-switches-at-the-next-model-boundary.md)
- [ADR-0003: Re-derive budgets on switch and keep CLI overrides launch-scoped](../decisions/0003-re-derive-budgets-on-switch-keep-cli-overrides-launch-scoped.md)
- [Provider-owned models and budgets](provider-models.md)
- [ky local interface and standalone messaging](native-local-interface.md)
- [Adopted v2 message contract](native-messages-v2.md)
- [Optional native conversation titles](conversation-titles.md), the protocol the switch endpoint parallels
- [Compaction, raw history and prepared input](compaction.md)

---

## Behavior

### Scope of a switch

A switch names a full provider+model pair from the catalog. A model-only
change within the current provider is a sub-case: pick the same provider and a
different model. Model IDs are only meaningful within a provider (`Resolve`
takes a pair), so a cross-provider "same ID" rule would be invented resolution
semantics, and there is none. A direct-route model-ID change (an empty
provider) is supported at the engine seam too, and the [F7 sheet](#f7-model-sheet)
offers it as its own row.

### Offline validation and the `ModelSource` seam

Validation is offline-only: resolve the pair, check the supported API/auth,
check that the key env is set (definition policy). There is no liveness probe
and no inference, and no tokens are spent to switch. A failure is a visible
error with no state change, and no fallback runs in any case. This matches the
`--list-models` discipline and the no-fallback philosophy.

`internal/harness` defines the vocabulary (`internal/harness/switch.go`), and
`assembly` registers the implementation by setting `Engine.ModelSource` in
`internal/assembly/run.go`, beside the existing injection calls (`Compose`,
`ConfigureTools`, `ConfigureMessagingPort`). The engine stays catalog-blind:
only `assembly` reads `models.yaml`. The declarations:

```go
// ModelLimits are the sizes a catalog entry declares. Zero means unknown,
// never verified, matching the file's own contract.
type ModelLimits struct {
	ContextWindow int `json:"context_window"`
	MaxOutput     int `json:"max_output"`
}

// ModelDefaults are the request preferences a catalog entry declares. A nil
// MaxOutput or a zero size means the field was not declared; the file treats
// zero as "use the default", so zero is never itself a declared preference.
type ModelDefaults struct {
	MaxOutput      *int `json:"max_output,omitempty"`
	CompactReserve int  `json:"compact_reserve"`
	CompactRecent  int  `json:"compact_recent"`
	CompactOutput  int  `json:"compact_output"`
}

// ModelOrigin identifies the file a catalog was read from, so a picker can
// say where an entry came from rather than implying it was verified.
type ModelOrigin struct {
	Source string `json:"source"`
	Path   string `json:"path"`
}
```

A choice carries those values; a selection is what a valid choice resolves
to:

```go
// ModelChoice is one offline catalog entry for a picker, never a request.
// The IDs stay the lookup names; display names are labels only.
type ModelChoice struct {
	Provider            string `json:"provider"`
	ProviderDisplayName string `json:"provider_display_name"`
	Model               string `json:"model"`
	ModelDisplayName    string `json:"model_display_name"`
	// Supported reports whether the declared API/auth combination is
	// implemented. An unsupported entry still lists; applying it refuses.
	Supported bool          `json:"supported"`
	Limits    ModelLimits   `json:"limits"`
	Defaults  ModelDefaults `json:"defaults"`
	Origin    ModelOrigin   `json:"origin"`
	Current   bool          `json:"current,omitempty"`
}

// ModelSelection is one validated replacement pair. Compaction budgets are
// re-derived per selection; the engine carries the owner's compaction
// Disabled preference over whatever the resolver left in that field.
type ModelSelection struct {
	Provider   Provider
	Compaction CompactionOptions
}

// ModelSource resolves pairs offline: no credential is spent, no endpoint is
// contacted, no history is written. An error refuses a switch, and nothing
// here may offer a fallback. Assembly registers the implementation, keeping
// the engine catalog-blind exactly as launch resolution does.
type ModelSource interface {
	// Choices lists catalog entries for pickers, sorted and complete.
	Choices() []ModelChoice
	// Select validates and builds one replacement pair.
	Select(provider, model string) (ModelSelection, error)
}
```

`Engine.ModelSource` is the registered seam. Nil leaves switching
unsupported — a choice for embedded/branded apps, not an error state.
`SelectModel` then refuses with "model switching is not configured for this
application", a native select command records that refusal, and `/v2/state`
does not advertise `model_protocol`.

Assembly's implementation is `modelCatalog` (`internal/assembly/models.go`).
It applies the launch resolution rules minus this invocation's command line:

- `Select` **re-loads `models.yaml` through the asset resolver on every
  call** (`config.LoadModels`), so mid-session catalog edits are honored at
  the next switch, the same way "the next invocation reads current
  definitions" works for resume. All offline.
- Pair switch: `models.Resolve(provider, model)` with its supported API/auth
  check; budgets from the definition; capacity guardrail (`max_output` /
  `SummaryTokens()` above declared `limits.max_output` → refuse); the
  definition-named `auth.env` must be non-empty in the process environment or
  the switch refuses — matching the launch-time definition policy.
- Direct route (`provider == ""`): keep the launch-resolved `base_url` and
  `key_env` and their launch-time permissiveness (a config-file-named unset
  env that was allowed to proceed keyless at launch stays keyless); swap the
  model ID; budgets from `settings.ModelBudgets[newModel]`; no declared
  capacity, so no new capacity errors. A direct route inherits no display
  label and no capacity from a lookalike catalog entry. When the execution
  resolved no API prefix, a direct switch refuses.
- `Choices()` returns the `models.List()` entries with their limits,
  defaults, support status and origin. A catalog that does not load yields no
  entries rather than an invented list; `Select` reports the same failure when
  a switch is attempted. `Engine.ModelChoices()` marks the entry that matches
  the live pair as current. It never invents entries and never returns a
  fallback.

### Admission

`Engine.SelectModel(provider, model string) (SelectOutcome, error)` is the
local admission path; the F7 sheet calls it. It trims both IDs, refuses an
empty model ID (`ErrInvalid`), and resolves through `ModelSource` before it
takes the engine lock. A resolver error refuses the switch: no state changes,
nothing is journaled, and the error returns to the caller (the TUI shows it).
Refused local switches leave no durable record; native receipts capture
remote attempts (see [Native model selection](#native-model-selection)).

Under the engine lock, a closed engine refuses (`ErrTarget`), and the owner's
compaction `Disabled` preference is carried over the re-derived options,
which are then validated. The switch then either applies immediately (loop
disengaged) or is recorded **pending** (loop engaged — work run or
maintenance). A second pending switch supersedes the first (local
last-writer-wins; superseded admission records remain as intent evidence).

```go
// SelectOutcome reports what one switch admission did. The empty value
// accompanies an error and makes no claim.
type SelectOutcome string

const (
	// SelectApplied means the pair changed before the call returned.
	SelectApplied SelectOutcome = "applied"
	// SelectPending means the loop was engaged and the switch applies at the
	// next model boundary, exactly where a next_model_boundary message waits.
	SelectPending SelectOutcome = "pending"
	// SelectRefused is a recorded admission decision, never a SelectModel
	// result: local callers see resolver errors instead. The native command
	// receipt reports it so a remote attempt stays inspectable.
	SelectRefused SelectOutcome = "refused"
)
```

The engine method is named `SelectModel`, matching the `SelectCommand` family
of the native endpoint. User-facing text says "switch", and no surface uses
"fallback" vocabulary.

### Boundary timing

A switch admitted while the loop is engaged is pending and applies at the
next model boundary; admitted while idle it applies immediately
([ADR-0002](../decisions/0002-apply-model-switches-at-the-next-model-boundary.md)).
The switch never applies mid-run, so `run_start` and summary evidence keep
naming the pair that actually served each run.

The pending switch applies at the seam where a run settles — success, failure
*or* interrupt — before the next run starts, including the
disengage-on-hold exit and the return to idle. Consecutive queued runs do not
skip the seam: `work()` iterates once per run, and each run start also applies
a pending switch before it captures its pair. At the seam the order is fixed:
**apply pending switch → the next run's compaction gate evaluates under the
new options → queued/held input proceeds on the new pair.**

Pending compaction maintenance starts under the new pair and the new window: a
switch that waits when maintenance starts applies first, so the summary prices
and answers under the pair that serves the next run. The return to idle after
maintenance compaction is a settle seam of its own: a switch admitted while
maintenance runs applies when the maintenance settles, not only when the next
run wakes the loop, and the summary itself runs under the pair maintenance
started with (`TestSelectModelAppliesWhenMaintenanceSettles`).

An interrupt does not cancel a pending switch (metadata is not hostage to
model success). `Close` drops a pending switch without applying it; its
`pending` admission record remains, honestly never applied, and resume
restores the saved (pre-switch) pair. Close during an engaged run also
settles that run, so both settle seams check `!e.closed` before they apply;
otherwise a queued switch would commit at the very boundary where the
execution is ending (`TestSelectModelPersistenceAndCloseDropsPending`).
Ephemeral stores: identical behavior, `retention: owner_lifetime`.

When committing a pending switch fails at a seam, the engine drops the pending
switch and sets `last_error` to "model switch failed; selection unchanged: …".
The previous selection stays fully in effect, and the owner can admit the
switch again rather than trust a silent retry.

### Application order

Application runs under the engine lock, at a boundary the caller owns, in this
order (`applySwitchLocked`):

1. The store commits one transaction (`Store.applyModelSwitch`): the saved
   pair (`sessions.model` and `session_providers`), so the new pair becomes
   the pair resume restores; a `model_switch` record with phase `applied`,
   `{from, to, reason}`; and, for an immediate native admission, its receipt.
   A switch that did not apply immediately journaled a `pending` record at
   admission first — the `port_send` intended→observed pattern; an immediate
   application journals only the `applied` record. Live state changes only
   after this commit succeeds, so a failed switch leaves nothing half-applied.
2. `e.Session.Provider/Model` take the new pair.
3. `e.Provider` is swapped, preserving `SessionID`; `configureToolDefinitions`
   re-derives `Tools` immediately after — tool definitions belong to the
   execution, not the pair, so local/port tool sets are unaffected.
4. `configureCompactionLocked(new options)` with `Disabled` carried over
   ([ADR-0003](../decisions/0003-re-derive-budgets-on-switch-keep-cli-overrides-launch-scoped.md)).
5. The [accounting reset](#accounting-reset).

### Budget re-derivation

On switch, the budgets re-resolve from the catalog
([ADR-0003](../decisions/0003-re-derive-budgets-on-switch-keep-cli-overrides-launch-scoped.md)).
The offline rules are launch resolution minus the command line: the selected
definition's `max_output` and compaction budgets — max-output, context
window, compact reserve/recent/output — re-derive (direct route:
`model_budgets`). The ordinary file `max_output` applies unless the selected
entry declares its own default, and zero-valued compaction fields are left to
the engine's existing defaulting policy. CLI overrides are launch-scoped and
are not reapplied, while `--auto-compact` (compaction disabled) persists as an
owner preference: the engine carries the `Disabled` field across the switch,
not the resolver. The capacity guardrail is re-checked: over-limit
`max_output`/`compact_output` refuses the switch rather than clamping, and no
fallback runs in any case. The learned accounting ratio is discarded on
switch.

### Persistence and `model_switch` records

An in-session switch updates the saved pair: the new pair becomes the saved
pair, and `model_switch` journal records capture intent and application. "The
saved pair is authoritative metadata, persisted under execution ownership."
Receipt machinery is tied to the [native endpoint](#native-model-selection)
and uses the same seam and the single application path; receipts only pay
for themselves when a remote caller needs idempotent replay.

The records need no schema migration — the records table is kind+JSON and the
saved-pair columns exist. The native receipts add one table,
`select_commands`, created by an additive `CREATE TABLE IF NOT EXISTS` like
`title_commands`.

```go
// ModelPair names one provider/model selection. An empty Provider is the
// direct route. It is evidence and display vocabulary, never a request.
type ModelPair struct {
	Provider string `json:"provider,omitempty"`
	Model    string `json:"model"`
}

// ModelSwitch is the journal record for one switch admission or application.
// Phase "pending" is intent that had not applied when written; "applied" is
// the boundary it did apply at. Reason names the acting surface, leaving
// room for a native command family beside the local owner.
type ModelSwitch struct {
	From   ModelPair `json:"from"`
	To     ModelPair `json:"to"`
	Phase  string    `json:"phase"`
	Reason string    `json:"reason"`
}
```

`reason` is `owner_local` for the F7 sheet and `native_command` for native
admissions. A pending admission commits its `pending` record (plus a native
receipt, when there is one) in one transaction (`Store.journalModelSwitch`).
Evidence precedes effect: failing to capture the pending record refuses the
queue. Application commits the new pair and its `applied` record atomically;
closing the execution drops a pending switch unapplied. Both phases are
reachable through `/v1/history`.

### Accounting reset

`inputAccounting.forgetEndpoint()` clears `tokens`, `bound`, `pending` **and
`ratio`** — distinct from `discardBase()`, which deliberately preserves the
ratio across a compaction because the endpoint is unchanged. The learned
ratio is a fact about one endpoint's tokenizer, and a switched model may pack
bytes differently or be another host entirely, so pricing falls back to the
byte ceiling until the new model's first usage report.

The switch also drops the last reported usage, which was the old endpoint's
accounting for the view it served. The TUI context readout therefore shows the
ceiling estimate with `≤` rather than the `≈` it uses for a reported figure:
the readout keeps its meaning and does not look measured while it is
ceiling-priced. When accounting is primed on reopen, usage reports recorded
before the latest applied `model_switch` restore neither the measurement nor
the learned ratio; a pending admission that never applied bounds nothing.

### Run-scoped provider snapshots

At run start, under the lock and after any pending switch has applied, the
engine captures `provider := e.Provider` and the run's compaction options,
and threads both through:

- `work()`: the `run_start` journal fields come from the snapshot, not from
  an unlocked `e.Provider` read;
- `turn()`: `e.complete(ctx, snapshot, ...)` per request;
- compaction: `compactContext()` and `summarize()` build from the snapshot;
  the gate and the post-catch-up budget check price against the snapshot's
  options and `MaxTokens`;
- `configureToolDefinitions` remains live-state (called at setup and at
  switch application only).

Maintenance (compaction) runs capture their own snapshot at start, after any
pending switch has applied. Every `run_start` journals the pair the run
actually used.

### State surface

`State.PendingSwitch` (`pending_switch`, a `ModelPair`, omitted when there is
none) names an admitted switch waiting for the next model boundary. It is
additive JSON; native readers do not reject unknown JSON fields
([v2 message contract](native-messages-v2.md)). The v1/v2 state endpoints
expose it, and the TUI shows "switch queued: <pair>" in its status area while
it is set.

The TUI footer reads `Engine.DisplayPair()`, a lock-held snapshot accessor,
so a mid-session switch can never tear a label from its ID. Reading the live
pair unlocked was benign only while the pair was immutable; switching makes it
mutable. No other frontend reads mutable engine state.

---

## F7 model sheet

The TUI's F7 sheet is the local switch surface; F6 manual compaction is the
precedent for this kind of TUI-local control. A headless owner's channel is
the native [`POST /v2/model` endpoint](#native-model-selection). F7 opens the
sheet and F7 again closes it.

The sheet lists catalog entries with the same fields `--list-models`
reports — display names beside the exact IDs (the IDs stay the lookup names;
a label never replaces them), declared limits, request defaults, support
status and file origin — and filters across IDs and labels as the owner
types. The live pair is marked current and the sheet opens on it when the
catalog contains it. A declared limit of zero prints as unknown, never as
zero. An unsupported entry is listed and can be selected; applying it refuses
with the resolver's error. ↑/↓ move the selection, Enter applies and Esc
closes. The sheet is modal: while it is open no key edits the draft, moves
through history or submits, and Enter text is never intercepted. The sheet
windows the catalog to eight rows at a time and pages as the selection passes
the end; a terminal with less room shows fewer rows and never loses the
composer or the footer.

On the direct route the sheet's final row accepts a free-text model ID aimed
at the launch-resolved base URL and key environment, submitted through the
same selection path (`SelectModel`) as a catalog row, so it inherits
identical offline validation and refusal. It is never confused with a catalog
entry because the sheet says so on the row ("direct model ID — same
connection, not a catalog entry"). With no catalog configured the sheet
states that rather than inventing a list: on the direct route it offers only
the direct-ID row, and on a catalog route F7 shows "no model catalog
configured; set models.yaml or launch with --model". A catalog route offers no
direct-ID row at all.

The selection resolves offline through the same asset layers as launch —
credentials are checked by name, never spent. Feedback reuses the TUI's
flash and error line:

- immediate application: "switched to <pair>";
- pending: "switch queued: <pair> applies at the next model boundary", plus
  the status-area indicator while the switch waits, and one "switched to
  <pair>" notice when it applies (a queued switch dropped without applying
  claims no notice);
- refusal: the resolver's error, verbatim, with nothing changed.

The history hints row lists "F7 model" alongside "F6 compact".

There is deliberately no inline (`kyl`) switch surface
([ADR-0001](../decisions/0001-switch-models-only-through-owner-channels.md)):
inline lines remain verbatim human input and no inline keys are spare, so
switching a headless owner goes through the native endpoint — the same offline
validation, boundary application and `model_switch` evidence, with
`native_command` attribution on the records.

---

## Native model selection

Live `/v2/state` advertises `capabilities.model_protocol: "ky-model-v1"` on
owners that can resolve a switch; an owner without a model source omits the
field rather than claiming support it cannot serve. `conversation.provider`
and `conversation.model` name the live pair, and `pending_switch` names an
admitted switch waiting for the next model boundary.

`POST /v2/model` admits one select command: `caller_id`, `command_id`, the
complete `target`, `provider`, `model` and `expected` — the provider/model
pair the caller believes is current, as read from `/v2/state`. `provider` is
explicitly empty-able for the direct route. Decoding is strict, as for every
v2 write: unknown fields and trailing JSON are refused. Admission validates
the pair shape, checks the store-wide select-family key, confirms the exact
live target and expected pair, then resolves offline through the same catalog
rules launch applies: no credential is spent, no endpoint contacted, no
inference run. `expected` is lost-update protection, not authentication — a
stale pair returns 409 `model_pair_changed` and changes nothing, and the
refused attempt consumes no key. The expected-current-pair check mirrors the
title protocol's conditional write without a new revision counter, because
`/v2/state` already reports the current pair.

```go
// SelectCommand keys one native provider/model switch admission, never model
// input. Provider is explicitly empty-able for the direct route; Expected
// names the caller's believed current pair — the lost-update check /v2/state
// supplies — not a revision counter.
type SelectCommand struct {
	Caller   string    `json:"caller_id"`
	ID       string    `json:"command_id"`
	Target   Target    `json:"target"`
	Provider string    `json:"provider"`
	Model    string    `json:"model"`
	Expected ModelPair `json:"expected"`
}

// SelectReceipt is committed atomically with the admission it records,
// including refusals. Decision reports applied, pending or refused — never
// that the model was used; application truth stays in model_switch records.
type SelectReceipt struct {
	Command   SelectCommand `json:"command"`
	Decision  SelectOutcome `json:"decision"`
	Error     string        `json:"error,omitempty"`
	Retention string        `json:"retention"`
}
```

The receipt reports the admission decision only: `applied` when the loop was
idle, `pending` when application waits for the next model boundary (a second
admitted switch supersedes it), or `refused` carrying the resolver's error.
An admitted command's receipt commits in the same transaction as its pending
evidence or its application; a resolver refusal commits a refused receipt
alone, so remote attempts stay inspectable even when nothing changes. The
receipt's `retention` is `saved`, or `owner_lifetime` on an ephemeral store.
`GET /v2/model/receipt?caller_id=…&command_id=…` replays the original
receipt; a key with no receipt returns 404 `not_recorded`. Exact duplicate
keys return it without re-admitting — including after the pair has moved
on — and a different body under the same key conflicts. Receipts never claim
the model was used: application truth lives in `model_switch` history
records, which carry `reason: "native_command"` for native admissions versus
`owner_local` for the TUI's F7 sheet, each with `pending`/`applied` phases
reachable through `/v1/history`.

The switch protocol is structurally parallel to the
[title protocol](conversation-titles.md): the same receipt table pattern, the
same conflict and replay semantics, and the same strict decoding.

Socket access is the authority boundary: the 0600 socket in a 0700 discovery
directory already lets any admitted client send messages and interrupts, so
admitting a switch is not a privilege escalation. `expected` guards a
client's read-then-write gap; it authenticates nothing.

---

## Provider compatibility and request identity

Conversation metadata adds optional `provider`; old conversations without one
retain direct routing. Intentional resume keeps the saved provider/model pair,
with current definitions read at invocation startup. The pair is saved
atomically under existing execution ownership. Neither reopen nor a model
switch replays tools or rewrites history. Explicit overrides affect future
requests only. Run-start, provider-request and compaction records add
provider/API provenance; messages remain the existing Chat-shaped
representation. This does not establish cross-protocol or arbitrary
reasoning/signature compatibility. Definitions and request defaults are
documented in [provider-owned models](provider-models.md).

Ky identifies requests as `ky/0.1-dev` and sends a stable conversation ID in
`x-opencode-session` across model/tool continuations and intentional resume.
This satisfies the documented OpenCode Go coding-agent requirements without
impersonating OpenCode. The caller still explicitly selects endpoint, model
and key; no account, billing or provider fallback is added.

---

## Invariants

- Enter text is never intercepted; it stays verbatim human input.
- No fallback: a refused switch changes nothing; no cross-provider retry;
  no "keep the old one if the new one errors".
- No clamping: capacity violations refuse the switch.
- Offline validation only; switching spends no tokens.
- Evidence before effect: admission journal precedes application journal.
- Admission, application and usage are distinct facts (the title-protocol
  and [`AGENTS.md`](../../AGENTS.md) discipline); an admission receipt never
  claims delivery.
- History is replayed verbatim to the new model. No translation, no
  rewriting, and prior compaction summaries remain ordinary text.
- The saved pair is authoritative session metadata, updated under
  execution ownership.

---

## Testing

In-process provider fixtures only (`internal/harness/fixture_test.go`
RoundTripper injection — no listening sockets, per
[`AGENTS.md`](../../AGENTS.md); the one deliberate loopback-fidelity test is
unrelated). `make check` and `make race` are the gates; the race profile must
include a switch admitted during an active run. Switch-time validation tests
assert that a *refused* switch leaves provider, session, accounting and
compaction options bit-for-bit unchanged.

The tests live in `internal/harness/switch_test.go`,
`internal/harness/switch_internal_test.go` (in-package, for the internal
pricing state), `internal/harness/select_test.go` (the native endpoint) and
`internal/tui/picker_test.go` (the F7 sheet).

---

## Revision History

| Version | Date | Changes |
| --- | --- | --- |
| 1 | 2026-12-07 | Initial version |
