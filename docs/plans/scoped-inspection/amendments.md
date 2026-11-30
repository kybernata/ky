# Scoped inspection — amendments to `common.md`

Status: planning artifact, written 2026-11-23 after a review of `common.md`
against the tree. Nothing here is implemented. `common.md` stays unchanged as
the original record. Where this file and `common.md` disagree, this file wins.

Reading order: `common.md` first, then this file. Each amendment names the
`common.md` section it changes. Anchors are file + function, as in `common.md`.

## 0. Verdict

The direction holds. D1–D10, the §5 invariants, the VETO defaults, I-5, I-8 and
the §9 analysis need no change. The review found:

- 3 errors in the grounding (A-1 to A-3);
- 1 design bug that fires on every resume of a symlinked session (A-4);
- 3 contradictions inside the plan (A-5 to A-7);
- 6 gaps to close before slice C (A-8 to A-13).

D9 is now settled (§ "D9 settled" below).

## Errors in the grounding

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

### A-2 — I-3 pin test fails as written (changes §4 I-3, §6 "Wording")

The optional test asserts that the rendered `system.md` equals
`defaultInstructions` modulo the app name. That is false today.
`assets/prompts/system.md` has a second paragraph (the `whoami` hint) that
`defaultInstructions` (`internal/harness/engine.go`) does not have.

Replacement: the owner decides if the builtin gains the `whoami` paragraph.
The test then asserts equality of the agreed text. The I-3 note about the
hardcoded "ky" stays.

### A-3 — history does not record the tool set (changes §2.4, §7)

`common.md` §2.4 says the recorded composition is "what history claims was in
force". That is true for instructions only. The `prompt` record
(`capturePrompt`, `internal/harness/compaction.go`) stores text, source and
hashes. It does not store tool definitions. So history does not show which
tools, or which tool descriptions, a run saw.

Replacement for §7, `docs/application.md` bullet: say that composition
immutability covers instructions and reference documents, not tool schemas. A
resumed conversation gets the current tool set and current descriptions on its
next request. This matters for I-3 and I-9, because both change descriptions.

## Design bug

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

## Contradictions inside the plan

### A-5 — I-2 must use the typed `cwd` argument (changes §4 I-2, §6 "`bash` gate")

The I-2 trigger needs a literal absolute path argument. Thus `bash
{command:"find .", cwd:"/"}` walks `/` and passes. The `cwd` value is a typed
field, so it is the most provable input the tool has. The refusal text even
tells the model to "pass cwd=<subtree>". For the same reason the verb row
"`rg`/`ag` without an explicit path" can never fire.

Replacement: when a walk verb has no path argument, or a relative one, its
root is the resolved `cmd.Dir` (the anchor, or `resolve(cwd)`). Apply the I-2
predicate to that root. Add corpus cases: `find .` with `cwd:"/"` (refuse),
`rg foo` with `cwd:"/"` (refuse), `find .` with `cwd` inside the anchor
(silent).

### A-6 — I-2 refuses what I-3 recommends (changes §4 I-2, §6 "`bash` gate")

I-3 tells the model that `/etc`, `$HOME/.config` and the Nix store are correct
places to widen to. I-2 refuses them:

- `/etc` is outside the anchor at depth 1, so "outside and depth ≤ 2" fires.
- With prefix match, the enormous set refuses `/usr/share/doc`,
  `/nix/store/<hash>-pkg` and a literal `/home/<user>/.config`.
- `$HOME/.config` passes, because an expansion fails open. The same directory
  is refused or allowed by spelling, which breaks §5 ("a rule that fires
  sometimes is a rule the model cannot learn").
- "Different filesystem than the anchor" refuses `du -sh /tmp/x` on tmpfs.

Replacement predicate, on the resolved root, in this order:

1. Inside the anchor subtree: silent.
2. Refuse when the root is `/`.
3. Refuse when the root is a strict ancestor of the anchor.
4. Refuse when the root is **exactly equal** to an entry in the enormous set
   (`/nix/store`, `/proc`, `/sys`, `/dev`, `/run`, `/home`, `/Users`, `/var`,
   `/usr`). A path below an entry does not match.
5. Refuse when the root is on a stall-prone filesystem type (`fuse`, `nfs`,
   `cifs`, `9p`, `sshfs`, `overlay`-of-elsewhere).
6. Otherwise silent.

Drop the generic "outside and depth ≤ 2" rule and the plain "different
filesystem" rule. Add I-3's named targets to the §6 corpus as must-be-silent
cases: `/etc`, a literal `/home/<user>/.config`, `/nix/store/<hash>-pkg`,
`/usr/share/doc`, `/tmp/x`.

### A-7 — slice order: no tool name before the tool exists (changes §4 header, I-2, I-3, I-9)

I-2's refusal text ("or use search with path=…") and I-3's README row name
`search`. Both are in slice B. `search` lands in slice C. This is the defect
that I-9 fixes for `read` ("use bash"). Also, I-9 has no slice in the A–D map.

Replacement slice map:

| Slice | Items |
| --- | --- |
| A | I-1 |
| B | I-2 and I-3. Refusal text names only `cwd=`. No `search`/`grep` text. |
| C | I-4, I-5, I-6, I-7, I-9, plus the `search`/`grep` text in the I-2 refusal, the `command` description and `README.md` |
| D | I-8 |

## Gaps to close before slice C

### A-8 — the walk core must not block or cross mounts (changes §4 I-4, I-5, §6)

- `grep` opens regular files only. A FIFO blocks forever, and `/dev/zero`
  never ends. Count other types as skipped, by type.
- The walk does not cross filesystems by default (`find -xdev` semantics).
  Compare the device of each directory with the root's device. Report each
  mount not entered in the header. On this WSL host `/mnt/c` is a 9p mount,
  the stall case that I-2 names.
- Root policy for `search`/`grep`, from the shared core (D7): a stall-prone
  root is refused, with the same text style as I-2. Other wide roots,
  including `/`, are allowed, labeled, and bounded by `maxdepth` and `limit`.
  `search` has bounds that `bash` does not have, so it need not refuse them.
- Add §6 fixtures: a FIFO in the tree (must not block) and a nested mount
  (where a test can make one; otherwise a device-mismatch unit test on the
  predicate).

### A-9 — I-4 parameter table loose ends (changes §4 I-4)

- `mtime_after_days` mentions most-recent-first sorting, but the table has no
  `sort` parameter. Add `sort: "path" | "mtime"`, default `path`. `mtime`
  needs a stat of every candidate, so it applies to the capped candidate set
  and the header says so.
- `exclude` mixes basenames (`.git`) with an absolute path (`/nix/store`).
  Define the dialect: an entry with no `/` matches a basename at any depth; an
  entry that starts with `/` matches that resolved path exactly.
- The continuation cursor is the last emitted path in lexical walk order, not
  an index. `WalkDir` walks in lexical order, so the next page restarts after
  that path. A path cursor stays valid when the tree changes between pages.
- The `maxdepth` default is a stated number in the tool description, not "a
  bounded default". Choose it in the slice C record.

### A-10 — I-6 text rules (changes §4 I-6, §6 "`read`/`edit` classification")

- **Invalid UTF-8.** `net/http.DetectContentType` returns `text/plain;
  charset=utf-8` for any bytes outside its control-byte set, so Latin-1 passes
  as text. The provider JSON encoder then replaces each invalid byte with
  U+FFFD, which breaks "never silently modify output" (§5). Add a `utf8.Valid`
  check on the returned window. When it fails, show that window as hex, with a
  label.
- **Split runes.** A `limit` can end inside a rune. Reuse the `read_history`
  rule: extend by up to 3 bytes to finish UTF-8 (`internal/harness/history.go`,
  and the `read_history` description in `localToolDefinitions`).
- **Text head, binary window.** When the head says text but the window holds a
  NUL, show that window as hex, with a label that says the head classified the
  file as text. Restate the §6 test: "same file, different offsets, same file
  classification". The view of a window can differ, and the label says why.
- **Hex size.** A 16-byte hexdump line is about 4× its source. Under
  `view:"hex"`, `limit` counts source bytes and has its own smaller default.
  State both defaults in the description.
- **Non-regular files.** `read` of a FIFO, socket or char device blocks today.
  `Stat` first and refuse those, naming the file type. A `/proc` file reports
  size 0, so the header shows the size as unknown, not 0. Regular `/proc`
  reads keep working.

### A-11 — I-7 `allow_binary` limit (changes §4 I-7)

`old` and `new` arrive as JSON strings, so they can only hold valid UTF-8
(§2.3). With `allow_binary`, `edit` can match and insert valid UTF-8 only. All
other bytes of the file stay as they are, because Go strings are byte strings.
State this in the `edit` description next to the flag.

### A-12 — new built-in names are a compatibility change (changes §4 I-9, §7)

`ConfigureTools` (`internal/harness/extensions.go`) rejects a private tool
whose name is a built-in name ("duplicate or reserved tool name"). Built-in
`search` and `grep` therefore stop any derived app that registers those names
from starting. Xy registers only `company_context`, so nothing breaks today.

Replacement:

- Add a line to `docs/application.md`, "Private tools participate in the
  existing loop": built-in names can grow, and a new built-in reserves its
  name.
- I-9's "register its own search variant" means a tool with a different name.
  A derived app cannot replace a built-in.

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

## D9 settled — Option B (changes §3 D9, §4 I-4/I-5, §9)

Decided 2026-11-23 with the application owner: Option B. The engine is Go
`filepath.WalkDir` with `regexp` (RE2). No accelerator.

Consequences:

- I-4 and I-5 descriptions and result headers name the engine as a Go walk
  and the regex dialect as RE2.
- VETO-8 stands: ignore files are not honored, and the descriptions say so.
- Option C (ripgrep) stays deferred until a measured need. The internal engine
  interface still returns an engine label, so a later move stays narrow, as §9
  describes.
- §6's differential-test requirement applies only if Option C returns.
