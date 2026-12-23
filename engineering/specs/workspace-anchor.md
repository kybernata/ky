# Workspace anchor identity

**Date**: 2026-11-30

**Status**: implemented

---

## Overview

A conversation records the identity (device and inode) of its working
directory, the anchor, when it is created, and checks on every run whether the
path still denotes that tree. Anchor identity is recorded and verified before
anything else. Every scope predicate of the inspection tools is stated relative
to the anchor, and the anchor path can denote a different tree wearing the same
name: a directory moved aside and recreated at the same path, or a path that is
now a symlink elsewhere, runs commands silently in the new tree. Sequencing is
therefore fixed, not stylistic.

The check is a tripwire, not proof and not a boundary. It never refuses a
launch, and it never stays silent about a tree that changed.

**Related Documents**:

- [ADR-0004: Inspection checks are fail-open tripwires, not boundaries](../decisions/0004-inspection-checks-are-fail-open-tripwires.md)
- [Bash walk check](bash-walk-check.md)
- [Search, grep, read and edit tools](inspection-tools.md)
- [Public application composition](application-composition.md)

---

## Behavior

### Recording identity

- `OpenStore` creates the side table `session_anchors(session TEXT PRIMARY KEY
  REFERENCES sessions(id), device INTEGER NOT NULL, inode INTEGER NOT NULL)`
  with `CREATE TABLE IF NOT EXISTS` (`internal/harness/store.go`).
- `Store.Create` writes the row in its transaction, from `statIdentity` on the
  directory it is about to store. A directory that cannot be stat'ed at
  creation leaves no row and reads back as unknown, never as a guess.
- `Store.Session` and `Store.Sessions` read the row with a `LEFT JOIN` into
  `Session.Anchor` (`json:"-"`, so the wire shape is unchanged). A missing row
  means "unknown identity". This covers sessions created before the table
  existed. Unknown identity still allows the scope classification but
  disables any claim that the tree is unchanged. Identity is not backfilled by
  guessing.

### Why a side table

No `ALTER TABLE` exists in the tree. The precedent is a side table:
`session_providers` and `session_titles` are created with `CREATE TABLE IF NOT
EXISTS` in `OpenStore` and joined in `Store.Session` and `Store.Sessions`
(`internal/harness/store.go`). The `saveModel` comment states the reason:
"existing four-column session databases need no rewrite".

A missing row also replaces a zero-valued-column rule. A zero value cannot
tell "pre-migration" from "stat returned 0", but a missing row can.

### Checking identity

`statIdentity` uses `syscall.Stat`, which follows symlinks, both at creation
and at the check (`internal/harness/anchor.go`). `os.Getwd` returns `$PWD`
when `$PWD` names the current directory, and `$PWD` can contain a symlink.
Checking with `os.Lstat` (which does not follow) against an identity recorded
with `Stat` would make every session launched through a symlinked path report
"different tree" on every resume. A path that is now a symlink elsewhere is
still caught, because the target's device and inode differ.

`CheckAnchor` returns one of these states:

| State | When | Notice |
| --- | --- | --- |
| `relative` | the recorded directory is not an absolute path (checked first) | yes: the path resolves against wherever the process was started rather than one fixed tree |
| `unknown` | no `session_anchors` row | none |
| `missing` | the directory cannot be stat'ed now | yes: commands that run there will fail |
| `changed` | device or inode differs from the recorded identity | yes: the path now denotes a different directory than at creation (moved, recreated or relinked) |
| `same` | device and inode match | none |

Device and inode are a tripwire, not proof: a filesystem can reuse an inode
after delete-and-recreate. Birth time (`statx`) is not compared.

### Outcomes

A mismatch, a missing directory or a relative path does **not** refuse the
launch: a relocated repository is legitimate (see
[ADR-0004](../decisions/0004-inspection-checks-are-fail-open-tripwires.md)).
The result is never silent and never fatal by default:

- **Startup notice.** `internal/assembly/run.go` prints
  `<name>: Working directory notice: …` to stderr before the session notice.
- **Composition mark.** `capturePrompt` (`internal/harness/compaction.go`)
  appends "Working directory notice: …" as its own paragraph after the text
  from any prompt source has been produced, as the "Reference document" text
  is appended. Every prompt source (composed, application, builtin) then
  carries it, so the model is told plainly that the path now denotes a
  different tree than at creation. `capturePrompt` re-checks on every run,
  not only at launch, so a tree replaced mid-session is also stated.

The mark is not a template field. The template gets only `{AppName,
Directory}`, and a custom system asset or the `e.Prompt` path in
`capturePrompt` would not use a new field, so the mark would be dropped with
no error. A side effect helps: the text hash changes, so the TUI's existing
"Instructions changed for this run" notice fires with no new UI.

---

## Implementation Notes

The anchor test (`internal/harness/anchor_test.go`) is table-driven over:
identical, recreated at the same path, symlink retargeted elsewhere, launched
through an unchanged symlink (must report a match), deleted, unreadable at
creation, and relative stored value. A separate test covers a pre-migration
session with no `session_anchors` row, which must read as unknown. The
recreated-at-the-same-path case is built with `t.TempDir()` + `os.Rename` +
recreate, the same steps that show the silent case on a real host.

---

## Revision History

| Version | Date | Changes |
| --- | --- | --- |
| 1 | 2026-11-30 | Initial version |
