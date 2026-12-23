# Offline retained-history interface

**Date**: 2026-12-07

**Status**: implemented

---

## Overview

`ky retained-history --store /absolute/existing/store` (also `kyl`) lists saved
conversation metadata with `protocol: "ky-retained-v1"`, the native `store_id`
and `conversations`. Adding `--conversation <native-id>` selects exactly that
conversation and adds its original ordered `records` (absent for empty history).
Record envelopes, sequence gaps, unknown kinds and raw JSON are preserved; this
is not a prepared/compacted model-input view. Missing conversations fail rather
than selecting a recent conversation. Store and metadata/records come from one
SQLite read transaction. No live execution ID or control handle is invented.

**Related Documents**:

- [Native local interface](native-local-interface.md)
- [Compaction, raw history and prepared input](compaction.md)
- [Optional native conversation titles](conversation-titles.md)

---

## Read-only access

Unlike the legacy `--list`/`--history` path, this command runs before application
configuration, extensions, providers, owner locks, runtime discovery or engine
initialization. An explicit absolute store path is required. It opens only an
existing database with SQLite `mode=ro` and `query_only`, creates no directories,
performs no migrations, acquires no execution and never reconciles pending
commands or interrupted tools. Older stores without optional provider/title
tables return absent metadata without backfilling them. Existing offline flags
and live v1/v2 owner contracts are unchanged.

Ordinary SQLite WAL shared-memory/sidecar coordination may still be needed when
a writer is open; read-only does not claim an immutable filesystem or permit
ignoring uncheckpointed WAL. Saved records and schema are never changed. Access
is the existing local OS-account boundary; connectors remain responsible for
selected stores and conversation scopes. No recursive discovery, subprocess
supervision service, native launch, inference, resume or tool replay is added.
The snapshot is currently unpaged; callers may bound transport and project
their own pages without treating sequence gaps as missing records. Ephemeral
owner-lifetime history cannot be recovered through this interface.

## Batched discovery summaries

Inventory additionally advertises `summary_protocol: "ky-retained-summary-v1"`.
Readers that do not see that exact capability keep using ordinary conversation
exports without probing another command. Both `ky` and `kyl` implement the same
shared reader; the lightweight executable does not have a separate store engine.

### Summary request

After filtering inventory by enabled read scope and excluding qualified live
owners, call `retained-history --store /absolute/existing/store --summaries`.
Supply JSON on stdin (not transcript data or an unbounded argv list):

```json
{
  "store_id": "native-store-id",
  "conversations": [
    {"conversation_id": "native-conversation-id", "directory": "/selected/cwd"}
  ]
}
```

The store ID must match; each requested ID must be unique and have an absolute
expected cwd. In one read-only transaction, the reader rechecks store and cwd
before scanning any records for a target. It returns `protocol:
"ky-retained-summary-v1"`, `store_id`, an empty `conversations` array and
`summaries` in request order. Each summary carries current `conversation`
metadata, `revision` and optional `run_ended`. No original record bodies are
returned. Request input is bounded to 64 MiB as a transport protection, not a
conversation or retention quota.

### Revision and run end

`revision` is lowercase SHA-256 of the JSON array of original records in sequence
order, with the same field shape/JSON escaping as ordinary exports; empty history
hashes `[]`. Positive strictly increasing positions are required, but gaps are
valid. `run_ended` is the latest valid RFC3339Nano `ended` timestamp after the
Unix epoch among `run` records, normalized to UTC. Creation time is separate
metadata, so consumers retain their own creation-versus-run activity rule.

### Summary errors

An individual missing/moved target returns `error: "target_changed"`; invalid
records return `invalid_history`, and a record query/read fault returns
`history_unavailable`. Such items have no revision. Unrequested and moved
conversations' records are not read. A store mismatch, metadata failure, failed
transaction or malformed request fails the command rather than publishing a
successful empty batch. Consumers may recover through fresh qualified exports;
they must distinguish a broken advertised capability from an older reader.

### Cost

Summaries stream each selected history through the digest calculation; they do
not cache records, persist summary state, change schemas or avoid native record
scans. They reduce helper startup and full-history transport for discovery.
Metadata/content are reread each invocation, including same-head replacement
bytes and title-only changes. Native paging, watches, live history-head caching,
execution/control qualification and owner lifecycle are unchanged.

---

## Revision History

| Version | Date | Changes |
| --- | --- | --- |
| 1 | 2026-12-07 | Initial version |
