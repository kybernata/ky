# Terminal program status

**Date**: 2026-12-08

**Status**: implemented

---

## Overview

`ky` and `kyl` report root program status by default through OSC 7501, for
terminals such as released Herdr Core v0.1.22. Use `--terminal-status=false` to
opt out; restart recipes preserve that choice. Branded full and lean
applications inherit the same default and flag.

**Related Documents**:

- [Herdr agent presence](herdr-presence.md): the separate Herdr plugin
- [Terminal frontends](terminal-frontends.md)
- [CLI reference](../reference/cli.md)

---

## Behavior

### When Ky reports

Reporting requires real terminal output and skips `TERM=dumb`, redirected
output, offline commands and `--headless`; it performs no capability query and
requires no `HERDR_*` context. Disable it if a terminal or multiplexer
mishandles OSC 7501. `--plain` and `NO_COLOR` only affect styling, not
program-status reporting.

### State Machine

Reports contain `app=ky`, the base64-encoded application name as display
`title`, and one state:

| State | Description | Transitions |
|-------|-------------|-------------|
| `idle` | Initial state, and the state after settlement or interruption | → `working` (on a work run or idle compaction) |
| `working` | During a work run or idle compaction | → `idle` (on settlement or interruption), → `error` (on failure) |
| `error` | The run failed | → `working` (on the next work run) |
| `clear` | Sent by orderly frontend cleanup, including when work has not yet stopped | Terminal |

Automatic compaction stays inside the work run's busy interval; idle
maintenance has its own interval. No `done`, progress percentage or speculative
`blocked` state is reported. Failed/interrupted queued input keeps its existing
native hold semantics. A killed process cannot promise the cleanup report.

### Delivery

Transitions are captured under the scheduler lock and drained in order by the
foreground output coordinator, including complete turns between render frames.
They do not use the plugins' 500 ms sampled feed. Full TUI reports pass through
Bubble Tea's serialized raw-output path; inline reports share the transcript and
editor coordinator. Reporting has no terminal replies to consume, and report
write failures do not fail agent work. Terminal backpressure still has the
normal frontend output limitations; this is not a durable delivery journal.

---

## Integration Points

### With Herdr

Herdr increments its turn whenever the root leaves `working`, including error,
interruption, maintenance settlement or clear. That counter is **not task
success, native admission or proof of an answer**. Native receipts/history
remain the source of truth; reports include no conversation IDs, prompts,
tools, credentials or provider data and are never saved in history. The
original Herdr TUI plugin and its inherited-context `report-agent`/metadata/
release behavior are unchanged; `--herdr=false` disables that plugin only.
OSC 7577 resume is not implemented.

---

## Revision History

| Version | Date | Changes |
|---------|------|---------|
| 1 | 2026-12-08 | Initial version |
