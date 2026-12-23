# ADR-0003: Re-derive budgets on switch and keep CLI overrides launch-scoped

**Status**: accepted

**Date**: 2026-11-30

**Decision-Makers**: TODO: name the application owner who settled this decision

## Context

At launch, budgets resolve from the selected definition, and CLI flags can
override them. A mid-session switch has to decide which of those values
apply to the new pair. Capacity is per-model metadata, while a launch flag
was an operator statement about the launch pair. Keeping auto-compact off is
a behavior preference that must not silently re-enable. The learned
accounting ratio is a fact about one endpoint's tokenizer.

## Decision

On switch, we re-resolve from the catalog: max-output, context window, and
compact reserve/recent/output all re-derive from the definition (direct
route: `model_budgets`). CLI overrides are launch-scoped and are not
reapplied, and this is documented. The exception is `--auto-compact`
(compaction disabled): it is owner behavior, not model-derived, so it
persists across switches while all model-derived fields re-resolve. The
capacity guardrail is re-checked, and over-limit is an error that refuses the
switch, never a clamp. The learned accounting ratio is discarded on switch.

## Consequences

### Positive

- Compaction that the owner turned off stays off across switches.

### Negative

- A CLI override given at launch does not carry over to a switched pair.
- A switch whose budgets exceed the new definition's declared capacity is
  refused rather than clamped.

### Neutral

- After a switch, pricing falls back to the byte ceiling until the new
  model's first usage report
  ([accounting reset](../specs/model-selection.md#accounting-reset)).

---

## Notes

- This decision was formerly D4; code comments can still cite that ID.
- The resulting behavior is specified in
  [budget re-derivation](../specs/model-selection.md#budget-re-derivation).
- Related to [ADR-0002](0002-apply-model-switches-at-the-next-model-boundary.md):
  the re-derived budgets take effect at the boundary where the switch
  applies.
- Related to [ADR-0001](0001-switch-models-only-through-owner-channels.md).

## Amendments
