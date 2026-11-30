# Slice 1 — engine primitive and thin TUI trigger

Read `common.md` first; this slice implements common §4 in full.

Status: **implemented.** The engine seam is `internal/harness/switch.go`
(plus the engine/compaction/store seams it threads through), the assembly
resolver is `internal/assembly/models.go`, and the F7 sheet is in
`internal/tui/tui.go`. Tests: `internal/harness/switch_test.go`,
`internal/harness/switch_internal_test.go` (in-package for the internal
pricing state), `internal/tui/picker_test.go`. See the implementation record
at the end of this file for corrections made while building it and for the
one acceptance item still open.

## Goal

An owner execution can switch its provider/model pair mid-session with
boundary timing, persistence, evidence and budget re-resolution — and the
TUI can do it with one key. After this slice the semantics are final;
slices 2 and 3 add surface and protocol without changing them.

## Non-goals (this slice)

- Picker polish, filtering, limits display, status-area pending indicator
  (slice 2).
- Direct-route model-ID *picker row* (the engine seam supports it from day
  one; the UI row is slice 2).
- Native endpoint, receipt table, capabilities (slice 3).
- Any inline `kyl` surface (VETO-1 default: none).
- Any change to inline or composer input handling. Enter stays verbatim.

## Work items

### 1. Harness: the seam (`internal/harness`)

- `ModelChoice`, `ModelSelection`, `ModelSource` types per common §4.1;
  `Engine.ModelSource` field (nil = switching unsupported).
- `Engine.SelectModel(provider, model string) (outcome, error)` per common
  §4.2: validate under the lock, resolve offline, apply immediately when
  disengaged or record pending when engaged; supersede on second pending;
  journal `pending` at admission when not immediate and `applied` at
  application; apply per the six-step order in §4.2.
- Pending switch application at the boundary seam in `work()`
  (`internal/harness/engine.go`): the settle seam before the next run
  (including the disengage-on-hold exit and the idle return), ordered
  before the next run's compaction gate and before queued/held input
  proceeds. An interrupt must not cancel it; `Close` drops it.
- `State` gains the pending pair (common §4.4).
- `inputAccounting` reset method that clears the measured base *and* the
  learned ratio (common §4.2 step 5; distinct from `discardBase`).

### 2. Harness: run-scoped provider snapshots (common §4.3)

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

### 3. Assembly: the `ModelSource` implementation (`internal/assembly/run.go`)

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

### 4. TUI: F7 minimal picker (`internal/tui`)

- `case "f7"` in `key()` alongside F6 (`tui.go:281` is the precedent):
  overlay listing `ModelSource.Choices()` — IDs with display names, current
  entry marked; ↑/↓ select, Enter applies, Esc cancels; focus model follows
  the existing focus discipline; mouse unaffected is acceptable.
- Feedback: reuse the existing flash/error line. Immediate apply →
  "switched to <pair>"; pending → "switch queued; applies at the next
  model boundary"; refusal → the resolver's error, verbatim.
- No composer or draft interaction of any kind (invariant, common §5).
- The footer needs no change — `footerRow` reads `engine.Session.Model` and
  the provider label live (`tui.go:1282`).

## Tests (`internal/harness` + `internal/tui`)

Fixture providers only (common §7). At minimum:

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

## Acceptance

- `make check` and `make race` pass; no new listening sockets in tests.
- README "Run" and `docs/public-services.md` updated per common §8 (F7
  mention; switch policy incl. launch-scoped overrides, the auto-compact
  exception, and the resume wording).
- A manual smoke test on a real endpoint: switch while a tool loop runs,
  observe the boundary application, footer change, and resume command
  restoring the switched pair.

## Out of scope reminders

No native endpoint or receipts (slice 3), no picker polish or direct-ID
row (slice 2), no inline surface (VETO-1), no agent-initiated switching
ever (D7).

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
