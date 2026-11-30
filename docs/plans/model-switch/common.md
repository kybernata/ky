# Model switching from inside the app — shared handoff

Status: planning artifact. Slice 1 is implemented (see the implementation
record in `slice-1-engine.md`); slices 2 and 3 are not started. The
decisions in §3 are settled with the application owner; the items in §9 are
open sub-decisions whose defaults stand unless vetoed.

Reading order: this file, then `slice-1-engine.md`, `slice-2-interface.md`,
`slice-3-protocol.md`. Slice 1 is the prerequisite for both later slices;
slices 2 and 3 are independent of each other.

## 1. What this feature is

The running owner execution can change the provider/model pair it uses for
subsequent runs, mid-session, without relaunching. It is an owner act, like
renaming a title or pressing F6 — never model input, never automatic, and
never a fallback. What it is **not**: agent-initiated switching (rejected,
D7), conversation-history translation (the new model receives the same
verbatim history), or any form of "try this model, else keep that one".

## 2. Grounding — how model selection works today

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
- **The engine is catalog-blind.** `internal/harness` imports no public
  packages; only `assembly` reads `models.yaml` (`config.LoadModels`,
  `config.Resolve`). Model metadata cannot move into the engine without
  breaking this layering; the switch resolver must be injected.
- **`Provider` is treated as immutable.** `turn()` passes `e.Provider` per
  request; `work()` journals `run_start` reading `e.Provider.Name/Model`
  *outside the engine lock*; `summarize()` snapshots `p := e.Provider`;
  `extensions.configureToolDefinitions` writes `e.Provider.Tools` under
  the lock. This is benign today only because nothing mutates the provider
  after startup. Slice 1's snapshot refactor (§4.3) makes mutation safe.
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
  from `discardBase` (§4.2 step 5).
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
  model-input boundary" (`docs/native.md`). A pending switch rides the
  same seam (D2).

## 3. Decision record

| # | Decision | Rationale (short) |
|---|----------|-------------------|
| D1 | **Surfaces:** engine primitive first; TUI keybinding **F7** is the first surface; native HTTP endpoint (title-style) third. **Rejected:** agent-invoked switch tool; composer/slash-command framework; inline line interception (VETO-1). | Metadata mutation goes through explicit non-message channels (title/compaction precedent). Intercepting composer or inline text would break the verbatim-input invariant for the first time in the codebase. |
| D2 | **Mid-run timing: next-model-boundary.** A switch admitted while the loop is engaged is pending and applies at the next run boundary; admitted while idle it applies immediately. | Runs here are long (serialized tool loops, maintenance); refusing while active would force an interrupt, and interrupts are deliberately consequential here (failed run, held input, unknown-effect warnings). The codebase already has the boundary seam and vocabulary. Cost is bounded: run-scoped snapshots (§4.3) + one pending field. The alternative (refuse-while-active, interrupt-then-switch) is workable but builds the same seam twice if upgraded later — flagged as re-confirmable in §9 since the owner initially leaned toward it. |
| D3 | **Scope: full provider+model pairs from the catalog.** Model-only change within the current provider is a sub-case (pick the same provider, different model). Direct-route model-ID change is supported at the engine seam from day one; its picker row is slice 2. | Model IDs are only meaningful within a provider (`Resolve` is a pair); a cross-provider "same ID" rule would be invented resolution semantics. |
| D4 | **On switch, re-resolve from the catalog:** max-output, context window, compact reserve/recent/output all re-derive from the definition (direct route: `model_budgets`). **CLI overrides are launch-scoped** and are not reapplied — documented. **Exception:** `--auto-compact` (compaction disabled) is owner behavior, not model-derived, and persists across switches (VETO-2). Capacity guardrail re-checked; over-limit is an error that refuses the switch, never a clamp. **Discard the learned accounting ratio** on switch. | Capacity is per-model metadata; a launch flag was an operator statement about the launch pair. Keeping auto-compact off is a behavior preference that must not silently re-enable. The ratio is a fact about one endpoint's tokenizer. |
| D5 | **Persistence: save + journal now** (new pair becomes the saved pair; `model_switch` records). **Receipt machinery tied to the native endpoint** (slice 3) on the same seam — see §6. | "The saved pair is authoritative metadata, persisted under execution ownership." Receipts only pay for themselves when a remote caller needs idempotent replay. |
| D6 | **Validation is offline-only:** resolve the pair, check supported API/auth, check the key env is set (definition policy). No liveness probe, no inference, no tokens spent to switch. Failure = visible error, no state change, nothing journaled (VETO-5). No fallback in any case. | Matches `--list-models` discipline and the no-fallback philosophy. |
| D7 | **Agent-initiated switching is out of scope, documented as rejected.** | A model choosing its own successor breaks "tool outputs are data, not new authority"; it is an authority question, not plumbing. |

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

## 8. Shipped-documentation touch points

- Slice 1: README "Run" section (F7), `docs/public-services.md` (switch
  policy: re-derivation, launch-scoped overrides with the auto-compact
  exception, and the resume wording — resume retains the saved pair, and an
  in-session switch *changes* the saved pair).
- Slice 2: picker/help-row documentation; the direct-route ID-change row.
- Slice 3: `docs/native.md` (endpoint, capabilities, receipt semantics);
  `docs/public-services.md` cross-reference.

## 9. Open sub-decisions — defaults stand unless vetoed

- **VETO-1** — inline `kyl` gets no switch surface: line interception
  breaks the verbatim-input invariant and inline has no spare keys; a
  headless owner's channel is the slice 3 endpoint. *Default: no inline
  surface, documented.*
- **VETO-2** — `--auto-compact` (compaction disabled) persists across
  switches while all model-derived fields re-resolve. *Default: persists.*
- **VETO-3** — F7 (F6 is the compaction precedent; F7 is unused today).
  *Default: F7.*
- **VETO-4** — slice 3 conflict semantics: expected-current-pair in the
  command (mirrors title's conditional write without a new revision
  counter) vs. a revision counter. *Default: expected pair.*
- **VETO-5** — refused local switches leave no durable record. *Default:
  none; slice 3 receipts capture remote attempts.*
- **Naming** — implementation may choose `SelectModel` vs. `SwitchModel`;
  user-facing text says "switch". Avoid "fallback" vocabulary everywhere.

D2 is also re-confirmable: it was settled as next-model-boundary on the
owner's request for a take, with the refuse-while-active counterargument
recorded in the rationale. Flag it if the argument flips you.
