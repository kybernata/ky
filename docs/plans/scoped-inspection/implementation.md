# Scoped inspection — implementation record (slices A, B, C)

Status: implemented 2026-11-23, not yet committed. Read with `common.md` and
`amendments.md`; this file records what was built and every place it departs
from them. Slice D (I-8, cost visibility) stays deferred (VETO-5).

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

## Slice B — `bash` walk check and wording (I-2, I-3, A-5, A-6, A-7)

- `internal/harness/walkgate.go`: a hand-rolled lexer and a table of walk verbs
  (find, grep/egrep -r, rg, ag, du, tree, cloc, chmod/chown -R, rsync, tar -c).
  A missing or relative root resolves against `cmd.Dir`, so the typed `cwd`
  counts.
- Root policy, in order: inside the conversation directory is silent; then
  refuse a root held by a stall-prone mount, `/`, a parent of the conversation
  directory, an exact enormous root, or a stall-prone mount below the root
  (unless the verb's own stay-on-one-filesystem flag is present).
- Mount tables: `/proc/self/mountinfo` on Linux, `getfsstat(MNT_NOWAIT)` on
  Darwin, none elsewhere. The table is read before the root is stat'ed, so a
  dead mount cannot block the check.
- Departure: `overlay`-of-elsewhere is not in the stall-prone set. It has no
  provable definition, and overlay is the normal root type in containers.
- Departure: the plan's "hand-rolled literal scan" also looks through `time`,
  `command`, `exec` and `nohup`. It does not look through `sudo`, `env` or
  `nice`.
- Observed on this WSL host: `/usr/lib/wsl/drivers` is a 9p mount, so a walk of
  `/usr/lib` without `-xdev` is refused. This is correct by the rule. Watch it
  for VETO-7.
- The scope sentence is in both `assets/prompts/system.md` and
  `defaultInstructions`. The A-2 pin test is not added: the `whoami` paragraph
  decision is still the owner's.

## Slice C — `search`, `grep`, `read`, `edit` (I-4…I-7, I-9, A-8…A-12)

- Engine: Option B (D9 settled), `internal/harness/scan.go`. Walk order is
  lexical `os.ReadDir`. Cursors are paths in walk order: `<path>` for search,
  `<line>:<path>` or `end:<path>` for grep.
- Bounds: maxdepth 12 by default (up to 64), limit 200 by default (up to
  2000), 100000 entries visited per call, 64 KiB of results per call, and 2048
  bytes shown per grep line. Each bound that stops a walk is reported in the
  header or in the footer cursor.
- Departure: `follow_symlinks` is not offered. Symlinks are listed and never
  followed, and the description says so (§9 footgun).
- Departure: `sort: "mtime"` ranks one bounded candidate set (10000) and has no
  cursor. A cursor in that mode is an error.
- `read`: `view` `auto|text|hex`, head classification over 512 bytes, a
  `utf8.Valid` check on each window, cuts that finish a UTF-8 sequence, a hex
  default of 4096 source bytes, and a stat before open that refuses pipes,
  sockets and devices. The stat-before-open order is load-bearing: opening a
  FIFO for reading blocks.
- `edit`: same stat and head check; `allow_binary` is the escape hatch.
- TUI rows: "file search(es)" and "content search(es)". The row label prefers
  `pattern`, then `glob`, then `path`.

## Cost and test changes worth review

- The built-in tool definitions grew from 6211 to about 11000 estimated bytes,
  about 1200 more tokens on every request. Most of this is the 29 typed
  parameters of `search` and `grep`. Dropping parameters is the owner's call.
- Two tests had absolute context windows tuned to the old tool size:
  - `TestAutomaticCompactionAcrossToolBatchesFreezesRunPrompt` now uses
    `toolBudget() + 21000 - 6211`, which keeps the same room above the tools.
  - `TestSelectModelAppliesImmediatelyWhileIdle` and its sibling use 111111 and
    99999 in place of 11111 and 9999. They assert only that the window is
    re-derived.
- `TestHerdrActivityAndRelease` and `TestPluginIsolationGapRecoveryAndOwnerCleanup`
  read the developer's real `~/.config/<app>/` because their specs set no
  `ConfigHome`, so a `provider:` default there rejected the `fixture` model.
  This predated the change. A follow-up commit gives both an empty config
  home, as the other launch tests already do, and the gate now passes with
  the real config present.
