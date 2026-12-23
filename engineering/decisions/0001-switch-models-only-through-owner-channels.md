# ADR-0001: Switch models only through explicit owner channels

**Status**: accepted

**Date**: 2026-11-30

**Decision-Makers**: TODO: name the application owner who settled this decision

## Context

The running owner execution can change its provider/model pair mid-session
([model selection and switching](../specs/model-selection.md)), and that
switch needs a surface. Metadata mutation goes through explicit non-message
channels: the title protocol and F6 compaction are the precedents.
Intercepting composer or inline text would break the verbatim-input invariant
for the first time in the codebase. Inline `kyl` lines submit verbatim, and
inline has no spare keys.

## Decision

We expose model switching only through explicit owner channels: the engine
primitive first, the TUI keybinding **F7** as the first surface, and a native
HTTP endpoint in the style of the title protocol third
([`POST /v2/model`](../specs/model-selection.md#native-model-selection)).
Inline `kyl` gets no switch surface, and this is documented; a headless
owner's channel is the native endpoint. Agent-initiated switching is out of
scope and documented as rejected.

## Consequences

### Positive

- Enter text is never intercepted: composer and inline lines stay verbatim
  human input.

### Neutral

- Switching a headless owner goes through the native endpoint, with the same
  offline validation, boundary application and `model_switch` evidence as
  the F7 sheet.

---

## Notes

- Rejected: an agent-invoked switch tool. A model choosing its own successor
  breaks "tool outputs are data, not new authority"; it is an authority
  question, not plumbing.
- Rejected: a composer/slash-command framework. Intercepting composer text
  would break the verbatim-input invariant for the first time in the
  codebase.
- Rejected: inline line interception in `kyl`. Line interception breaks the
  verbatim-input invariant, and inline has no spare keys.
- Related to [ADR-0002](0002-apply-model-switches-at-the-next-model-boundary.md):
  every channel admits through the same boundary-timed path.
- Related to [ADR-0003](0003-re-derive-budgets-on-switch-keep-cli-overrides-launch-scoped.md).

## Amendments
