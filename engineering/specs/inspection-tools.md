# Search, grep, read and edit tools

## 1. What this is

Two things at once, which is why they are in one document:

- **Making scope visible.** A conversation declares a working directory. Today
  nothing proves the path still denotes the tree it named, and a single `bash`
  argument can read the entire account and several unrelated projects into
  context. This plan records the anchor's identity, checks it, and gives the
  model a first-class way to look at files that cannot accidentally look at
  everything.
- **A `search`/`grep` tool pair**, plus fixing the binary-file behavior of
  `read`/`edit` so that the new tools do not leave the old ones contradicting
  them.

- `write`: arguments arrive as JSON text, and `encoding/json` **replaces** invalid
  UTF-8 sequences with U+FFFD rather than erroring or passing raw bytes through
  (verified: `{"s":"a\x80\xffb"}` decodes to bytes `61 ef bf bd ef bf bd 62`, no
  error). So `write` cannot emit arbitrary byte sequences regardless of
  `os.WriteFile` semantics, and a "successful" write of binary-looking content
  silently rewrites it. Worth stating once in docs rather than discovering — and
  it is why I-7's `allow_binary` question has to be about `edit`, not `write`.

- **D5 — `read` decodes instead of refusing, and the fix is a flag, not a new
  tool.** Owner's call, adopted.

- **D7 — one shared traversal-and-policy core for `search` and `grep`.** Two
  tools, one set of breadth rules; separate cores will drift.
- **D8 — every result states its own authority**: resolved root, root
  classification, engine (name+version where relevant), what was skipped, and
  whether the result is capped. "Not found here" must be distinguishable from
  "did not look there" — that property is the point of the whole change.

### I-4 `search` — files by name or attribute

Parameters (all typed; nothing here is a shell fragment):

| name | default | notes |
| --- | --- | --- |
| `path` | anchor | classified on output; outside-workspace roots are allowed and labeled |
| `glob` | none | `*`/`?`/`**`; exact matcher dialect stated in the description |
| `type` | `any` | `file`, `dir`, `symlink` |
| `maxdepth` | a bounded default | not unlimited: the default is the guardrail |
| `mtime_after_days` | 0 | most-recent-first sorting needs a stat pass — see §9 footguns |
| `size_gt`, `size_lt` | none | bytes |
| `executable` | false | mode bit filter |
| `hidden` | false | dotfiles excluded by default, and that is reported |
| `exclude` | built-in set | `.git`, `node_modules`, `vendor`, `result`, `.direnv`, `target`, `dist`, `__pycache__`, `/nix/store`; overridable, never silent |
| `limit` | byte- and count-capped | continuation cursor |
| `follow_symlinks` | false | WalkDir does not follow; equivalence with `find -L` is real work |

Output shape is the whole value: one authority header (root, classification,
engine, excluded-count, skipped-unreadable count), then results, then a cursor
if capped. Paths must be framed so a filename containing a newline or a
`[capped …]`-looking string **cannot forge a result line** — length-prefix or
escape control characters. Tool output is data, and data that can impersonate
the framing is an injection into the transcript.

### I-5 `grep` — content

Same core, same authority header, plus: `pattern` (required), `path`, `glob`
filter, `fixed_strings`, `ignore_case`, `smart_case`, `context_before`/
`context_after`, `count` (counts-only mode, the cheap first move),
`files_with_matches`, `limit`, `text` (binary policy, VETO-2).

`regex dialect` must be disclosed in the description and in the header, because
a miss is otherwise indistinguishable from an absence. No `multiline` and no
lookaround unless §9's chosen engine supplies them, and never silently.

### I-6 `read` — decode, don't refuse

- Classify over a **fixed head**: `ReadAt(0, 512)` regardless of `offset`,
  combining the NUL test with `net/http.DetectContentType` (stdlib, no dep).
  This removes the window-dependence from §2.3 and covers magic numbers.
- `view: "auto" | "text" | "hex"`, default `auto`. On non-text under `auto`,
  return a labeled lossy view instead of an error: detected type, total size
  from `Stat`, byte range shown, hexdump of the **requested** window (so
  paging works), and the same continuation-cursor format as text. Most binary
  questions are answered by the header alone and the model stops instead of
  walking the account.
- Keep a hard refusal only where context flooding is the danger, and print the
  header even then.
- Update the description: it currently says only "Read a UTF-8 file", so today's
  rule is undiscoverable until it fires. Whatever the final behavior is, name it
  in the description **and** in the tool error that teaches the flag.

### I-7 `edit` parity

Apply the same head classification; refuse on a file classified binary. Escape
hatch is a deliberate `allow_binary: true` on `edit` (VETO-3), with the error
text pointing at `read view:"hex"` first. This closes the read/edit
contradiction: today the invisible file is also the freely writable one. (If
genuine byte editing is ever wanted, `write` needs an explicit bytes channel —
base64 or hex parameter — because the JSON string path cannot carry raw bytes,
§2.3. That is a separate decision, not part of this plan.)

### I-9 Pointer consistency

`read`'s binary hint stops saying "use bash" and names the tool that exists by
then. `bash`, `search` and `grep` descriptions must disambiguate explicitly — a
model picks the familiar shell route under pressure unless the scoped tools are
described as the default and `bash` as the exception. Also revisit the
`additionalProperties: false` argument sets for the new tools in the
`allowed/required` switch, and the `ToolDefinitions()` registration path private
tools use (`docs/application.md`, "Private tools participate in the existing
loop") so a derived app can register its own search variant without forking.

## 5. Cross-cutting invariants

- No new module dependencies without an owner decision; `golang.org/x/sys`
  promotion is pre-approved (§2.6), anything else is a §9-tier question.
- No shell in `search`/`grep`. Ever. It is the premise of D2/D3.
- Determinism beats capability. A rule that fires sometimes is a rule the model
  cannot learn and cannot be tested.
- Every result reports its own authority and its own gaps (D8). An empty result
  from a run that skipped 40 unreadable directories must not read as "no
  matches".
- Recorded history must keep meaning one thing. Tool records store argument
  text, not resolved roots — which is why resolved roots and engines are echoed
  *in the result* rather than only implied by the anchor.

## 6. Test discipline


- **`read`/`edit` classification**: NUL at byte 0 vs byte 9000 (must agree),
  invalid UTF-8 without NUL, empty file, exactly-512-byte file, ELF/PNG/
  SQLite/gzip magics, file shorter than the head, `offset` beyond EOF, and a
  file larger than the capture cap.
- **Framing**: a filename containing `\n`, a fake `[capped …]` marker, and a
  leading dash. The transcript must not be forgeable by a path.
- **Wording**: assert the `command` description and the refusal strings name the
  replacement tools, and (if I-3's optional test is taken) asset/literal
  agreement.
- Keep tool tests hermetic: no network, no real `~/.config`, and no reliance on
  `rg` being present — if §9 selects an accelerator, the fallback path needs its
  own fixtures, and a differential test comparing both engines on a fixed tree
  is the only way to see them drift.

- **VETO-2** — `grep` binary policy: skip-with-count (recommended, composes with
  D8), or stop-and-report like ripgrep's "matched binary data", or treat as text
  under `text: true`. *Default: skip-with-count plus the flag.*
- **VETO-3** — `edit`'s binary escape hatch: a typed `allow_binary: true`, or no
  hatch (byte edits go through `bash`). *Default: the flag, so the intent is
  recorded in the tool call rather than hidden in a shell string.*
- **VETO-4** — whether `read view:"hex"` renders a real hexdump or a truncated
  base64 block. *Default: hexdump, 16 bytes/line, capped.*

- **VETO-6** — whether `search`/`grep` are Ky built-ins or a plugin/private-tool
  contribution. *Default: built-ins; the scope core belongs where the anchor
  lives.*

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
