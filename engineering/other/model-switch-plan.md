# Model switch plan

## Model switching from inside the app — shared handoff

Reading order: the [model selection spec](../specs/model-selection.md), this
section, then [Slice 1](#slice-1--engine-primitive-and-thin-tui-trigger),
[Slice 2](#slice-2--the-real-picker-and-owner-feedback) and
[Slice 3](#slice-3--the-native-protocol-and-receipts). Slice 1 is the
prerequisite for both later slices; slices 2 and 3 are independent of each
other.

### 2. Grounding — how model selection works today

Facts an implementer must know. Each is anchored where it lives in the code.

- **Startup-only resolution**, in `internal/assembly/run.go`: CLI flags →
  prefix environment variables → `config.yaml` settings → `models.yaml`
  definition (when a provider is named) → saved pair on resume. One
  `harness.Provider` is built and passed to `NewEngine`. A `visited` map
  distinguishes explicit flags from defaults; budgets resolve from the
  definition into `CompactionOptions` plus a max-output guardrail
  (max-output/compact-output above declared `limits.max_output` is an
  error, never clamped); a definition- or CLI-named key env that is unset
  is an error before the first request, while a config-file-named unset env
  only warns and proceeds keyless.

- **`Provider` is treated as immutable.** `turn()` passes `e.Provider` per
  request; `work()` journals `run_start` reading `e.Provider.Name/Model`
  *outside the engine lock*; `summarize()` snapshots `p := e.Provider`;
  `extensions.configureToolDefinitions` writes `e.Provider.Tools` under
  the lock. This is benign today only because nothing mutates the provider
  after startup. Slice 1's snapshot refactor
  ([run-scoped provider snapshots](../specs/model-selection.md#run-scoped-provider-snapshots))
  makes mutation safe.
- **Per-run evidence already exists.** `run_start` records carry
  `{target, provider, api, model}`; compaction records carry
  provider/model/endpoint. A mid-session switch is visible in history even
  before new record kinds — but slice 1 adds an explicit `model_switch`
  record for the boundary and intent.
- **Persistence is built for exactly one write.** `Store.saveModel`
  (`internal/harness/store.go`) updates `sessions.model` and
  `session_providers`, additive columns over the original schema, and is
  called only from `NewEngine` under the execution flock. `Session`
  exposes Provider/Model; resume restores the saved pair when flags do not
  override. `ResumeCommand` (`identity.go`) embeds no model/provider, so it
  is unaffected by which pair is saved.
- **Input accounting is endpoint knowledge.** `inputAccounting`
  (`compaction.go`) keeps endpoint-reported tokens for a paired view plus
  the densest bytes/token ratio ever observed. `discardBase()` clears the
  measured base but *deliberately keeps the ratio*, because the ratio is "a
  fact about the endpoint"; without it, pricing falls back to the
  one-byte-per-token ceiling. A model switch changes the endpoint's
  tokenizer, so the ratio must go too — this needs a new reset distinct
  from `discardBase` ([accounting reset](../specs/model-selection.md#accounting-reset)).
- **Three frontends share one engine.** Full TUI (`internal/tui`; F6 manual
  compaction is the precedent for a TUI-local control with no protocol
  surface), inline `kyl` (`internal/inline`; lines submit verbatim, no
  spare keys), and headless native owner (`lean -headless` serves the
  v1/v2 HTTP API over a 0600 unix socket in a 0700 directory).
- **There is no text-command concept anywhere.** Enter text becomes a
  message record verbatim, in every frontend. The only message-shaped
  metadata-mutation precedent is the **title protocol**
  (`internal/harness/title.go` + `POST /v2/title` + `title_commands`
  receipt table + revision conflict + idempotent replay), which is
  HTTP-only; compaction (F6) is TUI-only. Metadata channels are
  surface-appropriate and deliberately unmirrored.
- **Timing vocabulary exists.** Messaging `when: next_model_boundary |
  after_current_run`; "newly admitted messages wait until the next valid
  model-input boundary" ([local interface](../specs/native-local-interface.md#compatible-v1-endpoints)). A pending switch rides the
  same seam (D2).

### 8. Shipped-documentation touch points

- Slice 1: README "Run" section (F7), the
  [model selection spec](../specs/model-selection.md) (switch policy:
  re-derivation, launch-scoped overrides with the auto-compact exception,
  and the resume wording — resume retains the saved pair, and an in-session
  switch *changes* the saved pair).
- Slice 2: picker/help-row documentation; the direct-route ID-change row.
- Slice 3: [native model selection](../specs/model-selection.md#native-model-selection)
  (endpoint, capabilities, receipt semantics); cross-reference from the
  switch policy.

## Slice 1 — engine primitive and thin TUI trigger

Read the [model selection spec](../specs/model-selection.md) first; this
slice implements its [engine behavior](../specs/model-selection.md#behavior)
in full.

Status: **implemented.** The engine seam is `internal/harness/switch.go`
(plus the engine/compaction/store seams it threads through), the assembly
resolver is `internal/assembly/models.go`, and the F7 sheet is in
`internal/tui/tui.go`. Tests: `internal/harness/switch_test.go`,
`internal/harness/switch_internal_test.go` (in-package for the internal
pricing state), `internal/tui/picker_test.go`. See
[boundary timing](../specs/model-selection.md#boundary-timing) and
[state surface](../specs/model-selection.md#state-surface) for corrections
made while building it, and the end of this section for the one acceptance
item still open.

### Goal

An owner execution can switch its provider/model pair mid-session with
boundary timing, persistence, evidence and budget re-resolution — and the
TUI can do it with one key. After this slice the semantics are final;
slices 2 and 3 add surface and protocol without changing them.

### Non-goals (this slice)

- Picker polish, filtering, limits display, status-area pending indicator
  (slice 2).
- Direct-route model-ID *picker row* (the engine seam supports it from day
  one; the UI row is slice 2).
- Native endpoint, receipt table, capabilities (slice 3).
- Any inline `kyl` surface (VETO-1 default: none).
- Any change to inline or composer input handling. Enter stays verbatim.

### Work items

#### 1. Harness: the seam (`internal/harness`)

- `ModelChoice`, `ModelSelection`, `ModelSource` types per
  [the `ModelSource` seam](../specs/model-selection.md#offline-validation-and-the-modelsource-seam);
  `Engine.ModelSource` field (nil = switching unsupported).
- `Engine.SelectModel(provider, model string) (outcome, error)` per
  [admission](../specs/model-selection.md#admission) and
  [application order](../specs/model-selection.md#application-order):
  validate under the lock, resolve offline, apply immediately when
  disengaged or record pending when engaged; supersede on second pending;
  journal `pending` at admission when not immediate and `applied` at
  application; apply in the planned six-step order (the shipped order is in
  [application order](../specs/model-selection.md#application-order)).
- Pending switch application at the boundary seam in `work()`
  (`internal/harness/engine.go`): the settle seam before the next run
  (including the disengage-on-hold exit and the idle return), ordered
  before the next run's compaction gate and before queued/held input
  proceeds. An interrupt must not cancel it; `Close` drops it.
- `State` gains the pending pair
  ([state surface](../specs/model-selection.md#state-surface)).
- `inputAccounting` reset method that clears the measured base *and* the
  learned ratio ([accounting reset](../specs/model-selection.md#accounting-reset);
  distinct from `discardBase`).

#### 2. Harness: run-scoped provider snapshots

See [run-scoped provider snapshots](../specs/model-selection.md#run-scoped-provider-snapshots).

Exact call-site inventory, so none are missed:

- `engine.go` `work()`: the `run_start` append reads `e.Provider.Name` and
  `.Model` outside the lock today — journal from the run-scoped snapshot.
- `engine.go` `turn()`: `e.complete(ctx, e.Provider, ...)` per request —
  pass the snapshot.
- `compaction.go` `summarize()`: `p := e.Provider`, the endpoint URL parse,
  and the `Compaction` record's `Provider/Model/Endpoint` fields — take the
  snapshot as a parameter.
- `compaction.go` gate and post-catch-up budget check: price against the
  run's captured options and `MaxTokens`, not live engine state.
- `extensions.go` `configureToolDefinitions()`: unchanged — live state,
  called at setup and at switch application only.

Maintenance (compaction) runs capture their own snapshot at start, after
any pending switch has applied.

#### 3. Assembly: the `ModelSource` implementation (`internal/assembly/run.go`)

Register on the engine alongside the existing configuration calls, closing
over the launch-resolved direct-route settings (`base_url`, `key_env` and
its permissiveness, `UserAgent`, resolver):

- `Select(provider, model)`: fresh `config.LoadModels(resolver)` per call;
  pair route resolves via `models.Resolve` with supported API/auth check,
  definition budgets, capacity guardrail, and definition key-env-present
  policy; direct route keeps launch base/key-env, swaps the model, takes
  budgets from `settings.ModelBudgets[newModel]`. Errors refuse; never a
  fallback. Launch-scoped CLI overrides are *not* reapplied (D4), with the
  `--auto-compact` `Disabled` exception carried by the engine, not the
  resolver.
- `Choices()`: `models.List()` entries with the current route marked.

#### 4. TUI: F7 minimal picker (`internal/tui`)

- `case "f7"` in `key()` alongside F6 (`tui.go:281` is the precedent):
  overlay listing `ModelSource.Choices()` — IDs with display names, current
  entry marked; ↑/↓ select, Enter applies, Esc cancels; focus model follows
  the existing focus discipline; mouse unaffected is acceptable.
- Feedback: reuse the existing flash/error line. Immediate apply →
  "switched to <pair>"; pending → "switch queued; applies at the next
  model boundary"; refusal → the resolver's error, verbatim.
- No composer or draft interaction of any kind
  ([invariants](../specs/model-selection.md#invariants)).
- The footer needs no change — `footerRow` reads `engine.Session.Model` and
  the provider label live (`tui.go:1282`).

### Tests (`internal/harness` + `internal/tui`)

Fixture providers only ([testing](../specs/model-selection.md#testing)). At minimum:

1. Idle admission applies immediately: provider, session pair, saved pair
   (`saveModel`), accounting reset, compaction options all updated; one
   `model_switch` record, phase `applied`.
2. Mid-run admission: run completes on the old pair (fixture observes the
   old model ID in the request body; `run_start` records it), the boundary
   applies the switch, the next request carries the new model ID.
3. Boundary after failure and after interrupt: pending still applies;
   held input wakes on the new pair.
4. Superseded pending: last writer wins; both admission records exist,
   one `applied`.
5. Refusals leave everything bit-for-bit unchanged: unknown pair,
   unsupported API, definition key env unset, capacity guardrail. Error
   surfaces; nothing journaled.
6. Persistence: reopen the store; `Session` reports the new pair; resume
   of a store saved *before* application restores the old pair (pending
   dropped at `Close`).
7. Ephemeral store: identical behavior, `retention: owner_lifetime`.
8. Accounting: after a switch, `tokensFor` falls back to the ceiling until
   the next usage report re-learns a ratio for the new endpoint.
9. Race: a switch admitted during an active run under `make race`.
10. TUI: F7 lists choices, Enter applies, Esc cancels, error/pending
    feedback, footer pair updates, and Enter text still submits verbatim.

### Acceptance

- `make check` and `make race` pass; no new listening sockets in tests.
- README "Run" and the [model selection spec](../specs/model-selection.md)
  updated per the shipped-documentation touch points above (F7
  mention; switch policy incl. launch-scoped overrides, the auto-compact
  exception, and the resume wording).
- A manual smoke test on a real endpoint: switch while a tool loop runs,
  observe the boundary application, footer change, and resume command
  restoring the switched pair.

### Out of scope reminders

No native endpoint or receipts (slice 3), no picker polish or direct-ID
row (slice 2), no inline surface (VETO-1), no agent-initiated switching
ever (D7).


Still open from acceptance: the manual smoke test against a real endpoint —
switch during a live tool loop, observe the boundary application, the
footer change, and the resume command restoring the switched pair. No
credentials are available in this workspace, so that observation belongs to
the owner.

Pre-existing and unrelated: `internal/assembly`'s herdr/plugins tests fail
in this environment because they resolve through the operator's real
`~/.config/ky/models.yaml` (provider `opencode-go`, no fixture model
defined). Reproduced on pristine HEAD via a temporary worktree before any
of this work was in place; the switch change neither caused nor masks them.
A follow-up could isolate `XDG_CONFIG_HOME` in those tests.

## Slice 2 — the real picker and owner feedback

Read the [model selection spec](../specs/model-selection.md) first.
Prerequisite: [slice 1](#slice-1--engine-primitive-and-thin-tui-trigger). This
slice changes presentation only — engine semantics from slice 1 are frozen.

### Goal

The F7 surface becomes the real interface: a legible, filterable catalog
picker with honest per-model metadata, plus the owner feedback that makes a
boundary-timed switch observable. And the one engine-capable route that
slice 1's picker did not expose — direct-route model-ID change — gets its
row.

### Work items

#### 1. Picker (`internal/tui`)

- Rows built from `ModelSource.Choices()`, showing display names with the
  exact IDs (IDs stay the lookup names — a label never replaces them,
  matching [provider-owned models](../specs/provider-models.md)), the current entry marked, plus
  declared `limits.context_window` / `limits.max_output` and `defaults`
  where the entry declares them, the `supported` status, and the file
  `origin`. Unknown (zero) limits print as unknown, never as zero.
- Type-to-filter across IDs and labels; ↑/↓ and Enter/Esc as in slice 1.
- A final row for **direct-route model-ID change** (engine seam exists
  since slice 1, [scope of a switch](../specs/model-selection.md#scope-of-a-switch)):
  free-text entry for a new model ID on the
  launch-resolved base URL and key env, labelled as such so it is never
  confused with catalog entries. It submits through the same
  `SelectModel` path and inherits the same refusal behavior.
- When `ModelSource` is nil or `Choices()` is empty, F7 explains that no
  catalog is configured and offers only the direct-ID row when the route
  is direct. Never a fabricated list.

#### 2. Status and feedback

- Pending switch shown in the status area while a run is engaged (from the
  `State` field slice 1 added): "switch queued: <pair>".
- On application: a one-line notice naming the applied pair.
- After a switch, the context readout falls back to the ceiling estimate
  until the new model's first usage report (slice 1's accounting reset).
  Surface this honestly: the readout keeps its meaning; no special state
  is invented, but the slice should verify the readout does not *look*
  measured while it is ceiling-priced. If a distinguishing mark is
  needed, it must be presentational only.
- Help/hints row (`historyHints`) mentions F7 alongside F6.

#### 3. Inline `kyl` — decision recorded, not implemented

No inline surface (VETO-1 default): inline lines submit verbatim and there
are no spare keys; a headless owner's channel is the slice 3 endpoint.
This slice *documents* that in `README.md` and the
[model selection spec](../specs/model-selection.md#f7-model-sheet) so
the absence is a stated design, not a gap. The owner may still veto the
default ([ADR-0001](../decisions/0001-switch-models-only-through-owner-channels.md));
a veto reopens a line-command design and its
verbatim-invariant tradeoff — do not presume the outcome.

#### 4. Documentation

- `README.md` "Run": F7 described with the picker's capabilities.
- [Model selection spec](../specs/model-selection.md): the direct-ID row, the launch-scoped override
  wording verified against what slice 1 shipped, and the inline note above.

### Tests (`internal/tui`)

- Picker rendering: labels with IDs, current marker, unknown-vs-zero
  limits, origin, unsupported entries rendered and selectable-but-refused
  on apply (refusal surfaces the resolver error).
- Filter behavior across IDs and labels; Enter/Esc; focus discipline and
  draft preservation while the overlay is open.
- Direct-ID row: valid ID applies through `SelectModel`; invalid refuses
  with no state change.
- Pending indicator appears while engaged and clears on application;
  notice text on application; hints include F7.

### Acceptance

- `make check` and `make race` pass.
- A cold catalog (no `models.yaml`) and a rich catalog both render
  honestly; an unsupported entry can be selected and its refusal read.
- Enter text still submits verbatim with the overlay closed; the draft is
  untouched by F7 in every state.

## Slice 3 — the native protocol and receipts

Read the [model selection spec](../specs/model-selection.md) first, especially
[persistence and `model_switch` records](../specs/model-selection.md#persistence-and-model_switch-records)
(the D5 tie this slice completes).
Prerequisite: slice 1. Independent of slice 2.

### Goal

A native client of a running owner — a peer, a `kyl -headless` owner's
attached client, a branded integration — can switch the owner's model with
the same admission, idempotency and conflict discipline the title protocol
established, reusing slice 1's application path unchanged.

### Work items

#### 1. Receipts (the D5 "C" half)

`internal/harness`, mirroring the title family
(`title.go`, `title_commands`, `ErrTitleRevision`):

- `SelectCommand`: `{caller_id, command_id, target, provider, model}` with
  `provider` explicitly empty-able for the direct route. Conflict
  semantics: an **expected-current-pair** field (VETO-4 default) mirrors
  the title revision check without inventing a new revision counter —
  `/v2/state` already reports the current pair.
- One additive table (`CREATE TABLE IF NOT EXISTS` in `OpenStore`, the
  `title_commands` precedent; no rewrite of existing rows).
- Idempotent replay: same caller/key returns the original receipt; a
  different body for the same key is a conflict error; the family key is
  store-wide like title's.
- The receipt reports the **admission decision** — `applied` (loop was
  idle), `pending` (applies at the next boundary), or a refusal with the
  resolver's error. It never claims the model was used; application truth
  stays in `model_switch` records, reachable through the history API.
  `reason: "native_command"` rides the record field slice 1 reserved.
- Supersede: a second admitted switch supersedes a pending one; receipts
  and records remain truthful about which one applied.

#### 2. Endpoints (`internal/harness/native.go`)

- `POST /v2/model` admitting a `SelectCommand` (strict decoding:
  `DisallowUnknownFields`, no trailing JSON — the v2 discipline).
- `GET /v2/model/receipt` replaying by `caller_id`/`command_id`.
- `GET /v2/state` already carries the pair and (since slice 1) the pending
  switch; no new read endpoint is needed.

#### 3. Capabilities

`Capabilities` gains `model_protocol: "ky-model-v1"` alongside
`title_protocol: "ky-title-v1"` (`messaging.go`), so a sending client can
verify support before composing a switch — the runtime checks live
capabilities rather than trusting a claim, as with messaging offers.

#### 4. Authority note (documented, not new machinery)

Socket access is the existing authority boundary: a 0600 socket in a 0700
directory, and any client that can already admit messages or interrupts
can admit a switch. Switching is not a privilege escalation beyond
existing command admission; the expected-current-pair check is
lost-update protection, not authentication. State this in the docs.

### Documentation

- [Native model selection](../specs/model-selection.md#native-model-selection):
  the two endpoints, the admission-vs-application distinction, capabilities
  field, receipt/replay/conflict semantics, and the authority note.
- [F7 model sheet](../specs/model-selection.md#f7-model-sheet): cross-reference; headless owners switch
  through the endpoint (this is inline `kyl`'s channel per VETO-1).
- `README.md`: one sentence where `--list-models`/title endpoints are
  described.

### Tests (`internal/harness`)

Fixtures only ([testing](../specs/model-selection.md#testing)):

1. Admission while idle: receipt says `applied`; the pair is live and
   saved; `model_switch` records exist.
2. Admission while engaged: receipt says `pending`; application at the
   boundary; records carry `reason: "native_command"`.
3. Idempotent replay of both; conflict on a different body for the same
   key; store-wide family key.
4. Expected-pair mismatch refuses with no change (a second client's
   switch between read and write is the scenario).
5. Refusals (unknown pair, unsupported API, unset definition key env,
   capacity) return the error and change nothing.
6. Capabilities advertise `model_protocol`; a v1-only owner does not
   advertise it.
7. `kyl -headless` end-to-end: an attached client switches the owner via
   the socket; boundary application observable through `/v2/state`.

### Acceptance

- `make check` and `make race` pass; no new listening sockets in tests
  (in-process HTTP against the mux, per the fixture discipline).
- The title protocol and the switch protocol are structurally parallel:
  same receipt table pattern, same conflict/replay semantics, same strict
  decoding — a reader of
  [native model selection](../specs/model-selection.md#native-model-selection)
  should recognize the family.
