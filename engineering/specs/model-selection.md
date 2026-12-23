# Model selection and switching

| # | Decision | Rationale (short) |
|---|----------|-------------------|
| D3 | **Scope: full provider+model pairs from the catalog.** Model-only change within the current provider is a sub-case (pick the same provider, different model). Direct-route model-ID change is supported at the engine seam from day one; its picker row is slice 2. | Model IDs are only meaningful within a provider (`Resolve` is a pair); a cross-provider "same ID" rule would be invented resolution semantics. |

| D5 | **Persistence: save + journal now** (new pair becomes the saved pair; `model_switch` records). **Receipt machinery tied to the native endpoint** (slice 3) on the same seam — see §6. | "The saved pair is authoritative metadata, persisted under execution ownership." Receipts only pay for themselves when a remote caller needs idempotent replay. |
| D6 | **Validation is offline-only:** resolve the pair, check supported API/auth, check the key env is set (definition policy). No liveness probe, no inference, no tokens spent to switch. Failure = visible error, no state change, nothing journaled (VETO-5). No fallback in any case. | Matches `--list-models` discipline and the no-fallback philosophy. |

## 1. What this feature is

The running owner execution can change the provider/model pair it uses for
subsequent runs, mid-session, without relaunching. It is an owner act, like
renaming a title or pressing F6 — never model input, never automatic, and
never a fallback. What it is **not**: agent-initiated switching (rejected,
D7), conversation-history translation (the new model receives the same
verbatim history), or any form of "try this model, else keep that one".

## 4. Engine primitive specification

Slice 1 builds all of this. Later slices reuse it unchanged (§6).

### 4.1 The `ModelSource` seam

`internal/harness` defines the vocabulary; `assembly` registers the
implementation, following the existing injection pattern (`Compose`,
`ConfigureTools`, `ConfigureMessagingPort`). Shape, not final API:

```go
type ModelChoice struct { /* provider key+label, model ID+label, current marker */ }
type ModelSelection struct {
    Provider   Provider          // fully built; APIKey resolved from the named env
    Compaction CompactionOptions // re-derived budgets; Disabled preserved (D4)
}
type ModelSource interface {
    Choices() []ModelChoice                                // offline listing for pickers
    Select(provider, model string) (ModelSelection, error) // offline validation + build
}
```

`Engine.ModelSource` is the registered seam. Nil leaves switching
unsupported — a choice for embedded/branded apps, not an error state.

Assembly's implementation:

- `Select` **re-loads `models.yaml` through the asset resolver on every
  call**, so mid-session catalog edits are honored at the next switch, the
  same way "the next invocation reads current definitions" works for
  resume. All offline.
- Pair switch: `models.Resolve(provider, model)`; supported API/auth check;
  budgets from the definition; capacity guardrail (`max_output` /
  `SummaryTokens()` above declared `limits.max_output` → refuse);
  definition-named `auth.env` must be non-empty in the process environment
  or refuse — matching the launch-time definition policy.
- Direct route (`provider == ""`): keep the launch-resolved `base_url` and
  `key_env` and their launch-time permissiveness (a config-file-named unset
  env that was allowed to proceed keyless at launch stays keyless); swap
  the model ID; budgets from `settings.ModelBudgets[newModel]`; no
  declared capacity, so no new capacity errors.
- `Choices()` returns the `models.List()` entries, with the launch route
  marked as current. Never invents entries; never returns a fallback.

### 4.2 `SelectModel` admission and boundary application

Under the engine lock: validate the pair shape; resolve via `ModelSource`
(error → refuse, no state change, nothing journaled). Then either apply
immediately (loop disengaged) or record **pending** (loop engaged — work
run or maintenance). A second pending switch supersedes the first (local
last-writer-wins; superseded admission records remain as intent evidence).

Application, under the lock, in order:

1. Append a `model_switch` record, phase `applied`: `{from, to, reason:
   "owner_local"}` (the field set leaves room for slice 3's
   `native_command` attribution). Admission journals phase `pending` first
   when it does not apply immediately — the port_send
   intended→observed pattern; an immediate application journals only the
   `applied` record.
2. `saveModel(session)` — the new pair becomes the pair resume restores.
3. Swap `e.Provider` (preserve `SessionID`; `configureToolDefinitions`
   re-derives `Tools` immediately after — local/port tool sets are
   unaffected by the pair).
4. `ConfigureCompaction(new options)` with `Disabled` carried over (D4).
5. **Accounting reset:** a new `inputAccounting` method that clears
   `tokens`, `bound`, `pending` **and `ratio`** — distinct from
   `discardBase()`, which deliberately preserves the ratio. Pricing falls
   back to the byte ceiling until the new model's first usage report.
6. Update `e.Session.Provider/Model` (the TUI footer reads these today and
   updates for free).

**Boundary definition.** The pending switch applies at the seam where a
run settles — success, failure *or* interrupt — before the next run
starts, including the disengage-on-hold exit and the return to idle.
Consecutive queued runs do not skip the seam: `work()` iterates once per
run. At the seam the order is fixed: **apply pending switch → the next
run's compaction gate evaluates under the new options → queued/held input
proceeds on the new pair.** Pending compaction maintenance starts under
the new pair and the new window. An interrupt does not cancel a pending
switch (metadata is not hostage to model success). `Close` drops a pending
switch without applying it; its `pending` admission record remains, honestly
never applied, and resume restores the saved (pre-switch) pair. Ephemeral
stores: identical behavior, `retention: owner_lifetime`.

Refused switches journal nothing (VETO-5). The error returns to the caller
(the TUI flashes it); slice 3 receipts capture remote attempts.

### 4.3 Run-scoped provider snapshots — the refactor

At run start, under the lock, capture `provider := e.Provider` and the
run's compaction options; thread both through:

- `work()`: `run_start` journal fields (this also fixes the existing
  unlocked `e.Provider` read);
- `turn()`: `e.complete(ctx, snapshot, ...)` per request;
- compaction: `summarize()` builds from the snapshot; the gate and the
  post-catch-up budget check price against the snapshot's options and
  `MaxTokens`;
- `configureToolDefinitions` remains live-state (called at setup and at
  switch application only).

Every `run_start` then journals the pair the run actually used.

### 4.4 State surface

`State` gains the pending switch (provider + model) or none — additive
JSON; native readers already tolerate unknown fields (`docs/native.md`).
The v1/v2 state endpoints expose it automatically in slice 3. The TUI
footer needs no change (it reads `engine.Session`/`engine.Provider`
directly); pending indication in the status area is slice 2 polish.

## 5. Cross-slice invariants

- Enter text is never intercepted; it stays verbatim human input.
- No fallback: a refused switch changes nothing; no cross-provider retry;
  no "keep the old one if the new one errors".
- No clamping: capacity violations refuse the switch.
- Offline validation only; switching spends no tokens.
- Evidence before effect: admission journal precedes application journal.
- Admission, application and usage are distinct facts (title-protocol and
  `AGENTS.md` discipline); an admission receipt never claims delivery.
- History is replayed verbatim to the new model. No translation, no
  rewriting, and prior compaction summaries remain ordinary text.
- The saved pair is authoritative session metadata, updated under
  execution ownership.

## 6. Persistence and receipts across slices (the D5 tie)

Now (slice 1): `saveModel` + `model_switch` journal records. No schema
migration — the records table is kind+JSON and `saveModel`'s columns exist.

Slice 3 (tied to the native endpoint, per D1/D5): a title-parallel receipt
table (one additive `CREATE TABLE IF NOT EXISTS`, like `title_commands`),
idempotent replay by store-wide caller/key, and conflict semantics — all
reusing slice 1's single application path. The distinction to preserve:
**an admission receipt reports the admission decision (applied now /
pending / refused); application truth lives in `model_switch` records via
the history API.** Nothing in the receipt claims the model was ever used.

## 7. Test discipline

In-process provider fixtures only (`internal/harness/fixture_test.go`
RoundTripper injection — no listening sockets, per `AGENTS.md`; the one
deliberate loopback-fidelity test is unrelated and stays as-is). `make
check` and `make race` are the gates; the race profile must include a
switch admitted during an active run. Switch-time validation tests assert
that a *refused* switch leaves provider, session, accounting and compaction
options bit-for-bit unchanged.

- **VETO-3** — F7 (F6 is the compaction precedent; F7 is unused today).
  *Default: F7.*
- **VETO-4** — slice 3 conflict semantics: expected-current-pair in the
  command (mirrors title's conditional write without a new revision
  counter) vs. a revision counter. *Default: expected pair.*
- **VETO-5** — refused local switches leave no durable record. *Default:
  none; slice 3 receipts capture remote attempts.*
- **Naming** — implementation may choose `SelectModel` vs. `SwitchModel`;
  user-facing text says "switch". Avoid "fallback" vocabulary everywhere.

## Implementation record

Landed as specified, with three corrections the implementation itself
surfaced:

1. **Close during an engaged run** also settles that run, so the post-run
   seam needed an explicit `!e.closed` guard to honor "Close drops a pending
   switch" — otherwise a queued switch would commit at the very boundary
   where the execution is ending. Covered by
   `TestSelectModelPersistenceAndCloseDropsPending`.
2. **The return to idle after maintenance compaction** is a settle seam of
   its own: a switch admitted while maintenance runs applies when the
   maintenance settles, not only when the next run wakes the loop. Covered
   by `TestSelectModelAppliesWhenMaintenanceSettles`, which also pins that
   the summary itself runs under the pair maintenance started with.
3. **The TUI footer read the live pair unlocked**, which was always benign
   only because the pair was immutable. Switching makes it mutable, so the
   footer now reads `Engine.DisplayPair()`, a lock-held snapshot accessor;
   no other frontend reads mutable engine state.

Naming (common §9): the engine method is `SelectModel`, matching the
`SelectCommand` family slice 3 plans.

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

**An in-session switch updates the saved pair.** The TUI's F7 sheet is the
local switch surface; a headless owner's channel is the native
`POST /v2/model` endpoint described in [native.md](native.md#optional-native-model-selection).
The sheet lists catalog entries with the same fields `--list-models`
reports — display names beside the exact IDs, declared limits, request defaults,
support status and file origin — and filters across them as the owner types.
On the direct route its final row accepts a free-text model ID aimed at the
launch-resolved base URL and key environment, submitted through the same
selection path as a catalog row, so it inherits identical offline validation
and refusal; it is never confused with a catalog entry because the sheet says
so on the row. With no catalog configured the sheet states that rather than
inventing a list, and a catalog route offers no direct-ID row at all. The
selection resolves offline through the same asset layers as launch —
credentials are checked by
name, never spent — and a switch admitted while a run is engaged applies at the
next model boundary, never mid-run, so `run_start` and summary evidence keep
naming the pair that actually served each run. Application commits the new pair
and a `model_switch` journal record atomically; a pending admission is journaled
as intent, and closing the execution drops it unapplied. The offline rules are
launch resolution minus the command line: the selected definition's `max_output`
and compaction budgets re-derive (direct route: `model_budgets`), CLI overrides
are launch-scoped and not reapplied, and `--auto-compact` persists as an owner
preference. Over-limit `max_output`/`compact_output` refuses the switch rather
than clamping, and no fallback runs in any case. The v1/v2 state carries a
`pending_switch` pair while one is queued. There is deliberately no inline
(`kyl`) switch surface: inline lines remain verbatim human input and no
inline keys are spare, so switching a headless owner goes through the native
endpoint — the same offline validation, boundary application and
`model_switch` evidence, with `native_command` attribution on the records.
