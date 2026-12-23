# Search, grep, read and edit tools

**Date**: 2026-11-30

**Status**: implemented

---

## Overview

This work does two things at once, which is why they are on one page:

- **Making scope visible.** A conversation declares a working directory.
  Without a check, nothing proves the path still denotes the tree it named,
  and a single `bash` argument can read the entire account and several
  unrelated projects into context. The anchor's identity is recorded and
  checked ([workspace anchor identity](workspace-anchor.md)), broad `bash`
  walks are refused ([bash walk check](bash-walk-check.md)), and the model gets
  a first-class way to look at files that cannot accidentally look at
  everything.
- **A `search`/`grep` tool pair**, plus a fix of the binary-file behavior of
  `read`/`edit` so that the new tools do not leave the old ones contradicting
  them.

None of this is containment, a sandbox or a permission boundary; every check
is a tripwire (see
[ADR-0004](../decisions/0004-inspection-checks-are-fail-open-tripwires.md)).

**Related Documents**:

- [ADR-0004: Inspection checks are fail-open tripwires, not boundaries](../decisions/0004-inspection-checks-are-fail-open-tripwires.md)
- [ADR-0005: Search and grep use a Go walk with RE2](../decisions/0005-search-and-grep-use-a-go-walk-with-re2.md)
- [Workspace anchor identity](workspace-anchor.md)
- [Bash walk check](bash-walk-check.md)
- [Private tools participate in the existing loop](application-composition.md#private-tools-participate-in-the-existing-loop)

---

## Design principles

- **`read` decodes instead of refusing, and the fix is a flag, not a new
  tool.** Owner's call, adopted.
- **One shared traversal-and-policy core for `search` and `grep`**
  (`internal/harness/scan.go`). Two tools, one set of breadth rules; separate
  cores would drift.
- **Every result states its own authority**: resolved root, root
  classification, engine (name and version where relevant), what was
  skipped, and whether the result is capped. "Not found here" must be
  distinguishable from "did not look there"; that property is the point of
  the whole change.
- **`search` and `grep` are Ky built-ins**, not a plugin or private-tool
  contribution: the scope core belongs where the anchor lives.
- **The engine is a Go walk with RE2** (see
  [ADR-0005](../decisions/0005-search-and-grep-use-a-go-walk-with-re2.md)).

## Cross-cutting invariants

- No new module dependencies without an owner decision. Promoting
  `golang.org/x/sys` from an indirect to a direct requirement is
  pre-approved (it is a direct requirement in `go.mod` today); anything else
  is a question of the same tier as the engine choice.
- No shell in `search`/`grep`. Ever. It is the premise of two decisions: the
  new tools carry no shell
  ([ADR-0005](../decisions/0005-search-and-grep-use-a-go-walk-with-re2.md)),
  and the `bash` check acts only on what it can prove
  ([ADR-0004](../decisions/0004-inspection-checks-are-fail-open-tripwires.md)).
- Determinism beats capability. A rule that fires sometimes is a rule the
  model cannot learn and cannot be tested.
- Every result reports its own authority and its own gaps. An empty result
  from a run that skipped 40 unreadable directories must not read as "no
  matches".
- Recorded history must keep meaning one thing. Tool records store argument
  text, not resolved roots, which is why resolved roots and engines are
  echoed *in the result* rather than only implied by the anchor.

---

## Behavior

### The shared walk core

- **Engine.** Go directory walk with RE2, in `internal/harness/scan.go`. The
  walk order is lexical `os.ReadDir`. Ignore files (`.gitignore` and others)
  are not honored, and the descriptions say so.
- **Symlinks.** Symlinks are listed and never followed, and the descriptions
  say so. There is no `follow_symlinks` parameter: equivalence with `find -L`
  is real work.
- **Bounds.** `maxdepth` is 12 by default (1 to 64), `limit` is 200 by default
  (1 to 2000), and a call visits at most 100000 entries, returns at most
  64 KiB of results, and shows at most 2048 bytes of one grep line. Each bound
  that stops a walk is reported in the header or in the footer cursor.
- **Cursors.** A cursor is the last emitted path in lexical walk order, not an
  index, so the next page restarts after that path and the cursor stays valid
  when the tree changes between pages. The form is `<path>` for `search`, and
  `<line>:<path>` or `end:<path>` for `grep`. A capped result names the cursor
  to continue with; the caller keeps the other arguments.
- **Filesystems.** The walk does not cross filesystems (`find -xdev`
  semantics). A mount point is recognized from the mount table before it is
  touched; a device that differs from the root's device is the backstop for
  bind mounts. The header names the mounts not entered (the first five, then
  a count). On a WSL host `/mnt/c` is a 9p mount, the stall case that the
  [bash walk check](bash-walk-check.md) names.
- **Root policy.** A root held by a stall-prone mount is refused, in the same
  text style as the `bash` check: `refusing to walk <root> (<reason>): name a
  path on a local filesystem`. Other wide roots, including `/`, are allowed,
  labeled and bounded by `maxdepth` and `limit`. `search` has bounds that
  `bash` does not have, so it need not refuse them. The label is one of "the
  conversation directory", "inside the conversation directory", or "outside
  the conversation directory", the last with "the filesystem root", "a parent
  of it" or "<root>, a very large tree" where that applies.
- **Excludes.** `exclude` replaces the default set `.git`, `node_modules`,
  `vendor`, `result`, `.direnv`, `target`, `dist`, `__pycache__`,
  `/nix/store`. An entry with no `/` matches a base name at any depth; an
  entry that starts with `/` matches that resolved path exactly. `[]`
  excludes nothing. Excludes are overridable but never silent: the header
  counts each rule's matches.
- **Hidden entries.** Dot entries are skipped unless `hidden` is true, and the
  header reports how many were skipped.

### Output shape

The output shape is the whole value: one authority header, then results, then
a footer.

- The header states the root and its classification, the engine with the
  regex dialect and glob for `grep`, the `maxdepth`, the number of entries
  visited, and every gap: excluded counts per rule, hidden entries skipped,
  directories at `maxdepth` not entered, unreadable directories, and other
  filesystems not entered, or "nothing skipped".
- The footer is `[complete: …]` or `[capped: …; continue with cursor …]`.
- Paths are framed so a filename containing a newline or a
  `[capped …]`-looking string **cannot forge a result line**. A path with
  control characters, invalid UTF-8 or a leading `[` or `"` is quoted, and a
  leading `-` gains `./`. Tool output is data, and data that can impersonate
  the framing is an injection into the transcript.

### `search` — files by name or attribute

`search` takes typed parameters only; nothing here is a shell fragment. No
parameter is required. The parameters match the schema in
`localToolDefinitions` (`internal/harness/tools.go`):

| name | default | notes |
| --- | --- | --- |
| `path` | the conversation directory | root directory; a relative path joins the conversation directory; outside roots are allowed and labeled; network/FUSE roots are refused |
| `glob` | none | `path.Match` per segment; `**` spans directories; without `/` it matches the base name at any depth |
| `type` | `any` | `any`, `file`, `dir`, `symlink` |
| `maxdepth` | 12 | 1 to 64; not unlimited: the default is the guardrail |
| `hidden` | false | dot entries are skipped by default, and that is reported |
| `exclude` | built-in set | see [Excludes](#the-shared-walk-core); replaces the defaults; `[]` excludes nothing |
| `limit` | 200 | 1 to 2000 entries; results are also capped at 64 KiB; a capped result ends with a cursor |
| `cursor` | none | from a capped result; keep the other arguments; `sort: "path"` only |
| `mtime_after_days` | 0 | 0 means no filter; otherwise only entries modified in the last N days |
| `size_gt`, `size_lt` | none | bytes |
| `executable` | false | mode bit filter; regular files with an execute bit |
| `sort` | `path` | `path` supports a cursor; `mtime` lists newest first over one bounded candidate set |

Results are lines `<f|d|l|o> <relative path>`: file, directory, symlink or
other.

`sort: "mtime"` needs a stat of every candidate, so it ranks one bounded
candidate set of 10000 entries, and the header says so. It has no cursor, and
a cursor in that mode is an error. When the candidate ceiling or the visit
budget is reached, the footer says the result is partial and asks for a
narrower `path`, `glob` or `maxdepth`.

### `grep` — content

`grep` uses the same core, the same root rules, header and cursor as
`search`. Its parameters:

| name | default | notes |
| --- | --- | --- |
| `pattern` | required | RE2 (Go `regexp`), per line |
| `path` | the conversation directory | root directory, or one regular file to search |
| `glob`, `maxdepth`, `hidden`, `exclude`, `cursor` | as in `search` | |
| `limit` | 200 | 1 to 2000 results: matching lines, or files in `count` and `files_with_matches` mode |
| `fixed_strings` | false | the pattern is a literal string |
| `ignore_case` | false | |
| `smart_case` | false | case-insensitive when the pattern has no uppercase letter |
| `context_before`, `context_after` | 0 | 0 to 20 lines |
| `count` | false | counts per file only: the cheap first move |
| `files_with_matches` | false | exclusive with `count` |
| `text` | false | also search binary files |

- The regex dialect is disclosed in the description and in the header,
  because a miss is otherwise indistinguishable from an absence. RE2 has no
  lookaround and no backreferences; unsupported syntax is an error that says
  so, not a miss. There is no `multiline` mode.
- `grep` opens regular files only. A FIFO blocks forever, and `/dev/zero`
  never ends. Other entries (symlinks, pipes, devices) are not opened, and
  the header counts them. A `path` that names one regular file searches it by
  name, which bypasses the hidden and exclude rules; binary classification
  still applies.
- **Binary files** are skipped and counted, with the `text` flag to search
  them anyway. This composes with every result stating what it skipped.
- Lines are `path:N:text`; context lines are `path-N-text`, with `--` between
  groups. Control and invalid bytes show as `\xNN`.

### `read` — decode, don't refuse

- The file is classified over a **fixed head**: its first 512 bytes,
  regardless of `offset`, combining the NUL test with
  `net/http.DetectContentType` (stdlib, no dependency). One file has one
  classification, whatever window is read, and magic numbers are covered.
- `view` is `auto`, `text` or `hex`, default `auto`. On non-text under `auto`,
  `read` returns a labeled lossy view instead of an error: the detected type,
  the total size from `Stat`, the byte range shown, a hexdump of the
  **requested** window (so paging works, 16 bytes per line), and the same
  continuation-cursor format as text. Most binary questions are answered by
  the header alone, and the model stops instead of walking the account.
  `text` refuses a non-text window and names `view:"hex"`; `hex` always dumps.
- **Invalid UTF-8.** `net/http.DetectContentType` returns `text/plain;
  charset=utf-8` for any bytes outside its control-byte set, so Latin-1
  passes the head as text. The provider JSON encoder would then replace each
  invalid byte with U+FFFD, which breaks "never silently modify output". So
  each returned window gets a `utf8.Valid` check; when it fails, the window
  is shown as hex, with a label.
- **Split runes.** A `limit` can end inside a rune. The cut is extended by up
  to 3 bytes to finish the UTF-8 sequence, the `read_history` rule
  (`internal/harness/history.go`, and the `read_history` description in
  `localToolDefinitions`).
- **Text head, binary window.** When the head says text but the window holds a
  NUL or invalid UTF-8, that window is shown as hex, with a label that says
  the head classified the file as text. The view of a window can differ, and
  the label says why; the file classification does not.
- **Hex size.** A 16-byte hexdump line is about 4× its source. `limit` counts
  source bytes; the default is 65536 for text and 4096 for hex, and the
  description states both.
- **Non-regular files.** `read` stats before it opens, and refuses a FIFO,
  socket or device, naming the file type. The order is load-bearing: opening
  a FIFO for reading blocks. A `/proc` file reports size 0, so the header
  shows the size as unknown, not 0. Regular `/proc` reads keep working.
- A directory is refused with a hint to use `search`.
- The description names the behavior: "The file is classified once by its
  first 512 bytes. view auto (default) returns valid UTF-8 text, else a
  labeled hexdump; text refuses non-text; hex always dumps." The tool errors
  teach the flag too.

### `edit` parity

`edit` applies the same stat and head classification, and refuses a file
classified binary. The escape hatch is a deliberate `allow_binary: true` on
`edit`, with the error text pointing at `read view:"hex"` first. This closes
the read/edit contradiction, where the file `read` could not show was also the
one `edit` could freely rewrite.

`old` and `new` arrive as JSON strings, so they can only hold valid UTF-8
(see [`write` and raw bytes](#write-and-raw-bytes)). With `allow_binary`,
`edit` can match and insert valid UTF-8 only. All other bytes of the file stay
as they are, because Go strings are byte strings. The `edit` description says
this next to the flag.

If genuine byte editing is ever wanted, `write` needs an explicit bytes
channel (a base64 or hex parameter), because the JSON string path cannot carry
raw bytes. That is a separate decision.

### `write` and raw bytes

`write` arguments arrive as JSON text, and `encoding/json` **replaces**
invalid UTF-8 sequences with U+FFFD rather than erroring or passing raw bytes
through (verified: `{"s":"a\x80\xffb"}` decodes to bytes
`61 ef bf bd ef bf bd 62`, no error). So `write` cannot emit arbitrary byte
sequences regardless of `os.WriteFile` semantics, and a "successful" write of
binary-looking content silently rewrites it. This is why the binary escape
hatch is about `edit`, not `write`.

### Pointer consistency

- `read` no longer refuses a binary file with a "use bash" hint; its
  directory error names `search`.
- The `bash`, `search` and `grep` descriptions disambiguate explicitly: a
  model picks the familiar shell route under pressure unless the scoped tools
  are described as the default and `bash` as the exception. `bash` says
  "Prefer search and grep"; `search` and `grep` say to prefer them over
  `bash find`, `grep -r` or `rg`.
- The new tools have `additionalProperties: false` argument sets that match
  the `allowed/required` switch in `RunTool`.
- A derived app can register its own search variant through the
  `ToolDefinitions()` registration path that
  [private tools](application-composition.md#private-tools-participate-in-the-existing-loop)
  use, without forking.

### TUI rows

The TUI groups calls as "file search(es)" and "content search(es)". The row
label prefers `pattern`, then `glob`, then `path`.

---

## Implementation Notes

### Settled defaults and the alternatives considered

- **`grep` binary policy**: skip-with-count plus the `text` flag. The
  alternatives were to stop and report, like ripgrep's "matched binary data",
  or to treat binary as text under `text: true` only.
- **`edit`'s binary escape hatch**: the typed `allow_binary: true` flag, so the
  intent is recorded in the tool call rather than hidden in a shell string.
  The alternative was no hatch, with byte edits going through `bash`.
- **`read view:"hex"`**: a real hexdump, 16 bytes per line, capped. The
  alternative was a truncated base64 block.
- **Built-ins**: `search` and `grep` are Ky built-ins; the alternative was a
  plugin or private-tool contribution.

### Test discipline

- **`read`/`edit` classification**: NUL at byte 0 vs byte 9000 (same file,
  different offsets, same file classification), invalid UTF-8 without NUL,
  empty file, exactly-512-byte file, ELF/PNG/SQLite/gzip magics, file shorter
  than the head, `offset` beyond EOF, and a file larger than the capture cap.
- **Framing**: a filename containing `\n`, a fake `[capped …]` marker, and a
  leading dash. The transcript must not be forgeable by a path.
- **Walk safety**: a FIFO in the tree (must not block), and a nested mount
  where a test can make one; otherwise a device-mismatch unit test on the
  predicate.
- **Wording**: assert that the `command` description and the refusal strings
  name the replacement tools, and, if the optional pin test of the
  [bash walk check](bash-walk-check.md#open-questions) is taken, the
  agreement of the asset and the builtin text.
- Keep tool tests hermetic: no network, no real `~/.config`, and no reliance
  on `rg` being present. If an accelerator is ever added (see
  [ADR-0005](../decisions/0005-search-and-grep-use-a-go-walk-with-re2.md)),
  the fallback path needs its own fixtures, and a differential test
  comparing both engines on a fixed tree is the only way to see them drift.

---

## Revision History

| Version | Date | Changes |
| --- | --- | --- |
| 1 | 2026-11-30 | Initial version |
