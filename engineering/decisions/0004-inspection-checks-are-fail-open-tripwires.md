# ADR-0004: Inspection checks are fail-open tripwires, not boundaries

**Status**: accepted

**Date**: 2026-11-23

**Decision-Makers**: TODO: name the application owner who settled this decision

## Context

The scoped-inspection work records the anchor identity
([workspace anchor identity](../specs/workspace-anchor.md)), checks broad
`bash` walks ([bash walk check](../specs/bash-walk-check.md)) and adds the
`search`/`grep` tools ([search, grep, read and edit tools](../specs/inspection-tools.md)).
None of it can be containment, a sandbox, or a permission boundary. `bash`
execes with the user's OS-account authority and any path it can name; `find
"$d"` and `xargs` will always reach anywhere. A guardrail-shaped check that
the owner believes is a guardrail is worse than the gap.

A wrong refusal teaches the model to route around the check, which is
strictly worse than the gap it was meant to close. And a rule that fires
sometimes is a rule the model cannot learn.

## Decision

Every inspection check is a **tripwire that makes breadth visible and
deliberate**, and nothing here may be documented as a boundary.

- **`bash`'s check acts only on what it can prove, and fails open
  otherwise.**
- **No `wide` flag on `bash` this round.** The gate is a speed bump by design;
  the override for anything genuinely intended is that the provable set is
  deliberately tiny. Reintroducing `wide` needs an owner veto.
- **No model-call classifier** for command text. Nondeterministic policy is a
  policy the model cannot learn; it also adds a round trip and a second
  failure mode per command, and needs conversation context to judge
  correctly. The model's own understanding is used where it is cheap and
  reliable: as a *typed declaration* in the schema, compared
  deterministically, not as a judge of a string.
- **Shipped framing is unchanged.** "Trusted OS-account access, not a
  sandbox" stays in the prompt and in `README.md`. The framing in `README.md`
  ("this is not a sandbox or a workspace permission boundary") and in the
  `bash` tool description stays verbatim; the docs added here describe
  tripwires.
- **An anchor mismatch is a notice and a composition mark, never a refused
  launch.**
- Fail open, refuse narrow, never silently modify output.
- Do not describe any of this as a boundary. Use "tripwire", "visible" and
  "deliberate" in docs; the sentence "not a sandbox" stays.

## Consequences

### Positive

- The check never teaches the model to route around it with a wrong refusal.
- A legitimately relocated repository keeps working, and resume does not
  break.

### Negative

- `bash` still reaches anywhere through any path it cannot prove, such as
  `find "$d"` or `xargs`.
- A moved repository can still mis-scope; it is stated, not prevented.

---

## Notes

- Rejected: a model-call classifier for command text. Nondeterministic policy
  cannot be learned, and it adds a round trip, a second failure mode per
  command, and a need for conversation context.
- Rejected: a `read_bytes` tool. `read` decodes instead of refusing, and the
  fix is a flag, not a new tool (see
  [inspection tools](../specs/inspection-tools.md#design-principles)).
- Rejected: a `wide` escape hatch on `bash` (dropped this round). Revisit it
  only if the `bash` walk check's refusals turn out to block legitimate work
  in practice, which would mean the provable set was drawn too wide.
- Rejected: vendor or tree-sitter-style shell parsing. It is moot because the
  new tools carry no shell (see
  [ADR-0005](0005-search-and-grep-use-a-go-walk-with-re2.md)).
- Rejected: refusing the launch on an anchor mismatch. The argument for it:
  it is the only way a moved repository cannot silently mis-scope. The
  argument against it: legitimate relocation is the common case, and resume
  would break.
- Related to [ADR-0005: Search and grep use a Go walk with RE2](0005-search-and-grep-use-a-go-walk-with-re2.md).

## Amendments
