# Workspace anchor identity

- **D1 — anchor identity is recorded and verified before anything else.** Every
  scope predicate below is stated relative to the anchor, and §2.2 shows the
  anchor can be a different tree wearing the same name. Sequencing is therefore
  fixed, not stylistic.

- Outcomes, default (VETO-1): mismatch or relative path does **not** refuse the
  launch — a relocated repo is legitimate. It emits a startup notice and marks
  the composition, so the "Working directory: …" line says plainly that the
  path now denotes a different tree than at creation. Never silent, never
  fatal-by-default.

- **Anchor**: table-driven over (identical, recreated-at-same-path, symlinked
  elsewhere, relative stored value, pre-migration zero columns). The
  recreated-at-same-path case is constructible in a test with `t.TempDir()` +
  `os.Rename` + recreate, exactly as in the §2.2 measurement.

### A-1 — I-1 migration: side table, not `ALTER TABLE` (changes §4 I-1)

`common.md` says `ALTER TABLE sessions ADD COLUMN`, "per the model-switch
plan". No `ALTER TABLE` exists in the tree. The real precedent is a side table:
`session_providers` and `session_titles` are created with `CREATE TABLE IF NOT
EXISTS` in `OpenStore` and joined in `Store.Session` and `Store.Sessions`
(`internal/harness/store.go`). The `saveModel` comment states the reason:
"existing four-column session databases need no rewrite".

Replacement:

- Add `session_anchors(session TEXT PRIMARY KEY REFERENCES sessions(id),
  device INTEGER NOT NULL, inode INTEGER NOT NULL)` in `OpenStore`.
- Write the row in the `Store.Create` transaction.
- Read it with a `LEFT JOIN`. A missing row means "unknown identity".

This replaces the zero-valued-column rule. A zero value cannot tell
"pre-migration" from "stat returned 0", but a missing row can.

### A-4 — use `Stat` on both sides of the anchor check (changes §4 I-1, §6 "Anchor")

`common.md` records identity with `syscall.Stat` (follows symlinks) and checks
it with `os.Lstat` (does not follow). `os.Getwd` returns `$PWD` when `$PWD`
names the current directory, and `$PWD` can contain a symlink. Thus every
session launched through a symlinked path reports "different tree" on every
resume.

Replacement:

- Use `Stat` at creation and at the check.
- The "path is now a symlink elsewhere" row of §2.2 is still caught, because
  the target's device+inode differ.
- Add a §6 case: "launched through a symlink, symlink unchanged" must report
  a match.
- State the limit in the docs: a filesystem can reuse an inode after
  delete-and-recreate, so device+inode is a tripwire, not proof. Do not add
  `statx` birth time in this round.

### A-13 — put the anchor mark in `capturePrompt`, not the template (changes §4 I-1)

"Marks the composition" cannot use a template field. The template gets only
`{AppName, Directory}`. A custom system asset, or the `e.Prompt` path in
`capturePrompt`, will not use a new field, so the mark would be dropped with
no error.

Replacement: append the mark in `capturePrompt`, after the prompt source has
produced its text, as the "Reference document" text is appended. Every prompt
source (composed, application, builtin) then carries it. A side effect helps:
the text hash changes, so the TUI's existing "Instructions changed for this
run" notice fires with no new UI. The engine holds the anchor result, set in
`NewEngine` after it reloads the session, so `capturePrompt` can read it.

## Slice A — anchor identity (I-1, A-1, A-4, A-13)

- `session_anchors(session, device, inode)` side table, written in
  `Store.Create`, read with a `LEFT JOIN` into `Session.Anchor` (`json:"-"`, so
  the wire shape is unchanged). A directory that cannot be stat'ed at creation
  leaves no row and reads back as unknown.
- `statIdentity` uses `syscall.Stat` (follows symlinks) on both sides.
  `CheckAnchor` returns `same`, `unknown`, `changed`, `missing` or `relative`
  (`internal/harness/anchor.go`).
- The startup notice prints before the session notice in
  `internal/assembly/run.go`. `capturePrompt` appends
  "Working directory notice: …" after the text from any prompt source. It
  re-checks on every run, not only at launch, so a tree replaced mid-session is
  also stated.
