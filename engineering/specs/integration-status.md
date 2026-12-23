# Current integration status

**Date**: 2026-12-07

**Status**: implemented

---

## Overview

Both `GET /v1/state` and `GET /v2/state` include optional `integrations`.
Each item has `name`, `attached`, and plugin-specific `resume`, `reason_code`,
`reason`, and optional `last_report_ok`. An absent list means no reported
integrations, not a broken native API. This is a **current snapshot, not a
receipt**: it belongs to the qualified `execution_id`, is never appended to
history, and starts afresh on resume. Reading it does not contact Herdr.

**Related Documents**:

- [Native local interface: compatible v1 endpoints](native-local-interface.md#compatible-v1-endpoints)
- [Adopted v2 message contract](native-messages-v2.md)
- [Compiled observation plugins](observation-plugins.md)
- [Herdr agent presence](herdr-presence.md)

---

## Herdr status

For Herdr, complete inherited pane context means `attached: true`; outside
Herdr no item is reported and no observer, sampler or goroutine starts.
`resume` is `omitted` when the local recipe cannot be sent, `pending` when
eligible but not yet accepted, or `registered` after a successful `report-agent`
with the recipe. A later failed refresh does not erase that last acceptance.
Registered is not proof of a saved layout, future restoration, or task success.
`last_report_ok` is absent before any attempt; thereafter it is the success of
the latest agent, metadata or release CLI call, not specifically registration.
It can therefore be false alongside `registered`, or true alongside `omitted`.

### Omission codes

Omission codes are `ephemeral_history`, `resume_unavailable`, `not_on_path`,
`executable_unavailable`, `executable_mismatch`, `unsupported_argument`,
`unsupported_executable`, and `argument_limits`. `reason` is explanatory text,
not a stable enum; it may contain local paths. Remote translators should forward
only status fields and `reason_code`, not `reason`, unless separately opted in.
Normal Herdr status is not printed to stderr.

## Terminal status views

The full TUI opens its read-only status sheet with **F9** (F9/Esc closes,
↑/↓ or PageUp/PageDown scrolls). Inline **`/status`** prints this snapshot
locally; exact **`//status`** sends literal `/status` to the model. Other text,
including multiline text and other slash-prefixed lines, is unchanged. The
local command requires normal explicit submission (Enter or redirected 0x04),
never reaches inference or history, and does not consume an inference turn.

---

## Revision History

| Version | Date | Changes |
| --- | --- | --- |
| 1 | 2026-12-07 | Initial version |
