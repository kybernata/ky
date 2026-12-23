# ADR-0002: Apply model switches at the next model boundary

**Status**: accepted

**Date**: 2026-11-30

**Decision-Makers**: TODO: name the application owner who settled this decision

## Context

An owner can admit a model switch while the loop is engaged. Runs here are
long (serialized tool loops, maintenance), and interrupts are deliberately
consequential (failed run, held input, unknown-effect warnings). The codebase
already has the boundary seam and vocabulary: messages admitted with
`when: next_model_boundary` wait for the next valid model-input boundary.

## Decision

A switch admitted while the loop is engaged is pending and applies at the
next run boundary; admitted while idle it applies immediately. The boundary
and its application order are specified in
[model selection and switching](../specs/model-selection.md#boundary-timing).

## Consequences

### Positive

- The owner does not have to interrupt a run to switch models.

### Negative

- The engine needs [run-scoped provider snapshots](../specs/model-selection.md#run-scoped-provider-snapshots)
  and one pending field. The cost is bounded to those two.

---

## Notes

- Rejected: refuse-while-active (interrupt, then switch). Refusing while
  active would force an interrupt, and interrupts are deliberately
  consequential here. The alternative is workable, but it builds the same
  seam twice if it is upgraded later.
- The owner initially leaned toward refuse-while-active. The choice was
  settled as next-model-boundary on the owner's request for a take, with the
  refuse-while-active counterargument recorded, and it was marked
  re-confirmable: the owner may flag it if the argument flips.
- Related to [ADR-0001](0001-switch-models-only-through-owner-channels.md):
  every owner channel admits through this boundary-timed path.
- Related to [ADR-0003](0003-re-derive-budgets-on-switch-keep-cli-overrides-launch-scoped.md):
  the re-derived budgets take effect at the boundary where the switch
  applies.

## Amendments
