# Scoped inspection — shared handoff

Status: planning artifact. Nothing here is implemented. The decisions in §3 are
settled with the application owner; §8 holds open sub-decisions whose defaults
stand unless vetoed, and §9 is the deferred engine decision, expanded so it can
be made with the tradeoffs in one place.

Lives in this repository because every item touches `internal/harness`,
`assets/prompts/system.md` or `README.md` here. Xy inherits the composed prompt
and the built-in tools, so I-3 through I-7 change Xy's behavior without an Xy
commit — see §2.4.

Reading order: this file top to bottom. §2 is grounding — read it before §4,
because several work items exist only because of a fact in §2. Line numbers are
approximate and will drift; anchors are file + function.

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

What it is **not**: containment, a sandbox, or a permission boundary. `bash`
execes with the user's OS-account authority and any path it can name; `find
"$d"` and `xargs` will always reach anywhere. Every check below is a
**tripwire that makes breadth visible and deliberate**, and the shipped framing
in `README.md` ("this is not a sandbox or a workspace permission boundary") and
in the `bash` tool description stays verbatim. A guardrail-shaped check that the
owner believes is a guardrail is worse than the gap, so nothing here may be
documented as one.

Also not in scope: a model-call classifier for command text (rejected, D6); a
`read_bytes` tool (rejected, D5); a `wide` escape hatch on `bash` (dropped this
round, D4); vendor/tree-sitter-style shell parsing (moot — see D2).

## 2. Grounding — the facts this plan rests on

Each was read from this tree or measured on this host. Verified behavior is
marked; inference is labeled.

### 2.1 The anchor

- `os.Getwd()` appears exactly once in the whole tree — `internal/assembly/run.go`,
  inside `if *resume == ""`, feeding `s.Create(cwd, *model)`. The launching
  process cwd therefore enters a session **once, at creation**; resume never
  re-derives it.
- `sessions.directory` is written by `Store.Create` (`internal/harness/store.go`)
  and never updated: the only `UPDATE sessions` statements set `model`
  (`Store.saveModel`, and the switch path). So the anchor is immutable per row,
  while mutable native metadata (title, model/provider) is deliberately reloaded
  by `NewEngine` ("instead of trusting a caller's old snapshot").
- Live ownership is a nonblocking `flock` on
  `<store.Directory>/<session.ID>.lock` in `NewEngine`; a second process gets
  "conversation already has an execution owner; attach instead of starting
  another". Two engines cannot race one session — but the lock path is keyed by
  *store* directory, so `--store` selects the namespace.
- Resume of an unknown ID returns `Store.Session`'s error
  (`internal/assembly/run.go`); it does not silently create a session at the new
  cwd.
- `bash` re-applies the anchor per command: `internal/harness/tools.go`,
  `RunTool`, case `"bash"` sets `cmd.Dir = directory`, overridden only by the
  `cwd` argument, resolved through `resolve` (absolute passes through, otherwise
  joined onto the anchor). Every command is a fresh `bash -c`, so a `cd` inside
  one command cannot persist. The same field renders `{{.Directory}}` in the
  prompt (`internal/harness/compaction.go`, `capturePrompt` → `e.Compose`), so
  the label the model is told and the `chdir` it gets are one value.

### 2.2 Measured `cmd.Dir` behavior (verified with throwaway programs under `/tmp`, deleted, not committed)

| Recorded anchor | Result |
| --- | --- |
| exists | runs there |
| deleted | **loud**: `chdir …: no such file or directory`, command never runs |
| moved aside and recreated at the same path | **silent**: runs in the new tree |
| path is now a symlink elsewhere | **silent**: runs through the symlink |
| relative value stored | resolves against the **launcher's** cwd, so the same session follows wherever `ky` was started |

Anchor identity is therefore **the path string**. Nothing compares device or
inode, and nothing validates that the stored value is absolute. The
`os.Getwd()`-stores-an-absolute-path invariant is the only thing preventing the
last row, and there is no check enforcing it.

### 2.3 Tool layer

- `read`: `RunTool` case `"read"` — `Seek(offset)`, `io.LimitReader(limit+1)`,
  then `bytes.IndexByte(b, 0) >= 0` → `errors.New("binary file; use bash for
  inspection")`. Three properties: classification is **window-dependent** (the
  same file reads at one offset and refuses at another), **all-or-nothing** (an
  error returns no bytes, so not even the magic number is available), and
  **NUL-only** (invalid UTF-8 without a zero byte passes as text). The tool
  description says only "Read a UTF-8 file", so the rule is undocumented.
- `edit`: no classification at all — `os.ReadFile`, `strings.Count(string(b), old)`,
  `os.WriteFile`. So the tool set can refuse to *show* a file it will happily
  *rewrite*; a successful `edit` on bytes the model cannot see is a coincidence
  reported as verification.
- `write`: arguments arrive as JSON text, and `encoding/json` **replaces** invalid
  UTF-8 sequences with U+FFFD rather than erroring or passing raw bytes through
  (verified: `{"s":"a\x80\xffb"}` decodes to bytes `61 ef bf bd ef bf bd 62`, no
  error). So `write` cannot emit arbitrary byte sequences regardless of
  `os.WriteFile` semantics, and a "successful" write of binary-looking content
  silently rewrites it. Worth stating once in docs rather than discovering — and
  it is why I-7's `allow_binary` question has to be about `edit`, not `write`.
- Capture: `toolOutput` caps stored output at 128 KiB and appends
  "[output capture truncated; execution was not stopped]". That marker reads as
  reassurance, so an extremely expensive command costs the model nothing to
  attempt and nothing to observe. (`read` already has the better pattern:
  `[capture truncated; continue with offset N]` — a cursor, not a warning.)
- Argument validation is a fixed `allowed/required` switch per tool with
  `additionalProperties: false` in the schema, and validation failures return
  terse strings that the model sees as tool errors. That channel is the
  reliable place to teach a flag.
- Tool schemas are **compiled-in Go literals** (`internal/harness/tools.go`,
  `localToolDefinitions` and `ToolDefinitions`). No config file or asset
  overrides them; there is no test pinning their wording (grep for "not a
  sandbox" in `*_test.go` returns nothing).

### 2.4 Prompt composition

- The rendered system instructions come from `assets/prompts/system.md`, a Go
  `text/template` with exactly two fields — `{AppName, Directory}` — assembled in
  `internal/assembly/run.go`, `compose`, with `missingkey=error`.
- `defaultInstructions(directory)` (`internal/harness/engine.go`) hardcodes the
  same sentence with the literal name "ky". It is the `source: "builtin"`
  fallback in `capturePrompt`, and it is the argument passed at the idle
  maintenance call site (`work()` → `compactContext`). **Correction to a claim
  made while planning:** `compactContext` with `run == ""` calls
  `lastPromptComposition(records)` and overrides `instructions` when a
  composition was recorded, so the deferred compaction pass normally uses the
  *recorded composed* prompt, not the builtin string. The builtin only survives
  for history that carries no recorded composition. §4 I-3 is scoped
  accordingly, but the drift risk between the asset and the literal is real and
  unpinned.
- Composition is captured per run and stays fixed across that run's tool
  continuations (`docs/application.md`). Adding a tool or rewording a
  description does not retroactively change a resumed conversation's earlier
  runs, and the recorded composition is what history claims was in force.
- Applications extend the base rather than replace it: Xy's
  `Extensions.Compose` (`xy/application.go`) appends a reference `Document`,
  which `capturePrompt` concatenates as "Reference document: …". Xy ships no
  prompt asset of its own — its `config.default.yaml` selects
  `prompts/system.md`, which resolves to the embedded Ky layer. So an asset
  change here is an Xy change too.

### 2.5 Host facts (this machine; presence is PATH luck, not an invariant)

`find` 4.11.0 (GNU findutils, Nix store), `grep` 3.12 (GNU, Nix store), `rg`
15.1.0 (`~/.nix-profile/bin`), `od`/`strings` (coreutils / gcc wrapper, store),
`xxd`, `hexdump`, `sqlite3` (`/usr/bin`), `file` 5.48 (store). `ugrep`, `ag`,
`fd`, `ack` absent. Root filesystem is ext2/ext3. So "use bash for inspection"
happens to be satisfiable here from five unrelated store paths, and is
unsatisfiable-by-luck on a leaner host — the same fragility Ky already concedes
for `bash` vs `sh`.

### 2.6 Dependency budget

`go.mod`: 10 direct requires (charm stack, creack/pty, runewidth, cancelreader,
uniseg, x/term, yaml.v3, modernc.org/sqlite). `golang.org/x/sys v0.49.0` is
already **indirect**, so `Stat_t`, `Statfs` and rusage use are a promotion to
direct, not a new module. No shell parser, no `ripgrep` library, no ignore-file
matcher is present today.

## 3. Decision record

- **D1 — anchor identity is recorded and verified before anything else.** Every
  scope predicate below is stated relative to the anchor, and §2.2 shows the
  anchor can be a different tree wearing the same name. Sequencing is therefore
  fixed, not stylistic.
- **D2 — the new tools carry no shell.** `search`/`grep` assemble argv (or
  traverse in Go) and reuse the exec plumbing (`cmd.Dir`, `toolOutput`,
  setpgid/cancel) without `bash -c`. This is what removes the need for lexical
  argv analysis in the new tools, kills the quoting/injection surface for paths
  containing `$()` or `;`, and makes `wide` unnecessary there.
- **D3 — `bash`'s check acts only on what it can prove, and fails open
  otherwise.** A wrong refusal teaches the model to route around the check,
  which is strictly worse than the gap it was meant to close.
- **D4 — no `wide` flag on `bash` this round.** The gate is a speed bump by
  design; the override for anything genuinely intended is that the provable set
  is deliberately tiny. Reintroducing `wide` needs an owner veto (§8).
- **D5 — `read` decodes instead of refusing, and the fix is a flag, not a new
  tool.** Owner's call, adopted.
- **D6 — no model-call classifier.** Nondeterministic policy is a policy the
  model cannot learn; it also adds a round trip and a second failure mode per
  command, and needs conversation context to judge correctly. The model's own
  understanding is used where it is cheap and reliable: as a *typed declaration*
  in the schema, compared deterministically — not as a judge of a string.
- **D7 — one shared traversal-and-policy core for `search` and `grep`.** Two
  tools, one set of breadth rules; separate cores will drift.
- **D8 — every result states its own authority**: resolved root, root
  classification, engine (name+version where relevant), what was skipped, and
  whether the result is capped. "Not found here" must be distinguishable from
  "did not look there" — that property is the point of the whole change.
- **D9 — the engine choice is deferred to the next session** (§9). Nothing in
  §4 I-4/I-5 depends on it except the disclosure wording, so the rest can be
  built against an interface that returns an engine label.
- **D10 — shipped framing is unchanged.** "Trusted OS-account access, not a
  sandbox" stays in the prompt and in `README.md`; the docs added here describe
  tripwires.

## 4. Work items

Ordered so each is independently shippable. A = I-1, B = I-2…I-3, C = I-4…I-7,
D = I-8. C's I-4/I-5 land after the engine decision in §9; C's shared core does
not depend on it.

### I-1 Record and verify the anchor identity

- Add `anchor_device`, `anchor_inode` columns (`ALTER TABLE sessions ADD
  COLUMN`, additive-over-original-schema precedent, per the model-switch plan)
  and write them in `Store.Create` from `syscall.Stat(name)` on the cwd it is
  about to store.
- On startup, after `NewEngine` reloads the session: `os.Lstat` the anchor,
  compare device+inode, and require an absolute stored path.
- Outcomes, default (VETO-1): mismatch or relative path does **not** refuse the
  launch — a relocated repo is legitimate. It emits a startup notice and marks
  the composition, so the "Working directory: …" line says plainly that the
  path now denotes a different tree than at creation. Never silent, never
  fatal-by-default.
- Sessions created before the migration have zero-valued columns: treat as
  "unknown identity", which enables the scope classification but disables any
  claim that the tree is unchanged. Do not backfill by guessing.

### I-2 `bash` breadth tripwire

- In `RunTool` case `"bash"`, before `exec.CommandContext`: a hand-rolled
  literal scan of the command (no parser dependency — D2/D3 make best-effort
  correct here). Trigger only on the conjunction of: a known recursive-walk
  verb (`find`, `grep -r`, `du`, `rg`/`ag` without an explicit path, `chmod`/
  `chown -R`, `rsync`, `tar -c`, `tree`, `cloc`) **and** an argument that is a
  literal absolute path, unquoted-with-no-expansion, and which satisfies a
  policy predicate on the *resolved* path, not the string:
  - equals `/`;
  - is a strict ancestor of the anchor;
  - is outside the anchor's subtree **and** at depth ≤ 2;
  - is on a different filesystem than the anchor, or a mountpoint whose type is
    in a stall-prone set (`fuse`, `nfs`, `cifs`, `9p`, `sshfs`,
    `overlay`-of-elsewhere) — via `Statfs`/`/proc/self/mountinfo`;
  - is in a known-enormous prefix (`/nix/store`, `/proc`, `/sys`, `/dev`, `/run`,
    `/home`, `/Users`, `/var`, `/usr`).
- Refusal text names what to do instead, because that is the only documentation
  the model reads at the moment of need: `refusing walk rooted at / (ancestor of
  the conversation anchor): pass cwd=<subtree>, or use search with path=…`.
- Anything unresolvable (`d=/; find "$d"`, `$(…)`, globs, `xargs`, subshells)
  runs untouched. Do not log a guess. Keep the verb list in one table-driven
  file so it is reviewable.

### I-3 Prompt and schema wording

- `command` property description gains the default-of-caution: start inside the
  workspace; widen to a named path when the thing is by definition outside it
  (`$HOME/.config`, `/etc`, `$(go env GOMODCACHE)`, the Nix store); a `/`-rooted
  walk hits the store, `/proc` and unrelated checkouts, can hang on a mount with
  no timeout here, and pulls content outside the user's request into context.
  Phrase as default + reason + escape, never as "never".
- Add the search/grep rows to the tool list sentence in `README.md` and keep the
  "not a sandbox" bold clause untouched.
- Optional (owner's taste): pin the asset/literal agreement with a test that
  renders `system.md` and asserts it equals `defaultInstructions` modulo the app
  name. This closes the drift that §2.4 shows is currently unobserved; it also
  exposes that `defaultInstructions` hardcodes "ky", which is wrong for any
  derived app reaching the builtin fallback — parameterize it if the test is
  added.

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

### I-8 Cost visibility for `bash` (lowest priority, safe to defer)

Post-hoc annotation only: `getrusage(RUSAGE_CHILDREN)` around `Wait` or
`/proc/<pid>/io` deltas, combined with the existing `dropped` flag and a count
of distinct top-level directories visited, to append one factual line to the
result. Note the caveats when implementing: `RUSAGE_CHILDREN` is cumulative
across reaped children so concurrent tools blur it, and no unprivileged
mechanism exists for true visit accounting (`fanotify FAN_MARK_MOUNT` needs
`CAP_SYS_ADMIN`; recursive inotify hits watch limits). This layer cannot prevent
a stall, which is why I-2's mount/fstype predicate carries that risk instead.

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
- Fail open, refuse narrow, never silently modify output.
- Do not describe any of this as a boundary. Use "tripwire"/"visible"/
  "deliberate" in docs; the sentence "not a sandbox" stays.

## 6. Test discipline

- **Anchor**: table-driven over (identical, recreated-at-same-path, symlinked
  elsewhere, relative stored value, pre-migration zero columns). The
  recreated-at-same-path case is constructible in a test with `t.TempDir()` +
  `os.Rename` + recreate, exactly as in the §2.2 measurement.
- **`bash` gate**: corpus asserting `{refuse, silent}` over workspace-relative,
  `$HOME/.config`, `$(go env GOMODCACHE)`, `/nix/store`, `/proc`, ancestor
  roots, `/`, `find / -xdev`, `d=/; find "$d"`, quoted expansions, `xargs`,
  pipelines, subshells, globs, and non-walk verbs at deep absolute paths
  (must be silent). Precision matters more than coverage here: a false-positive
  test is as important as a true-positive one.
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

## 7. Documentation touch points

- `README.md`, the tools sentence: add `search`/`grep`, keep the "not a sandbox"
  clause, and state the read/edit binary behavior.
- `docs/application.md`: tool registration/schema enforcement and the per-run
  composition immutability note (§2.4) — new tools land in a conversation whose
  earlier runs never saw them.
- `assets/prompts/system.md` and/or `defaultInstructions`: one sentence about
  default scope. Prefer the literal if it must reach sessions with no recorded
  composition.
- This plan: convert to an implementation record in a `slice-*.md` per the
  model-switch precedent when each slice lands.

## 8. Open sub-decisions — defaults stand unless vetoed

- **VETO-1** — anchor mismatch is a notice + composition mark, never a refused
  launch. *Default: notice.* Argument for refusal: it is the only way a moved
  repo can't silently mis-scope. Argument against: legitimate relocation is the
  common case and resume would break.
- **VETO-2** — `grep` binary policy: skip-with-count (recommended, composes with
  D8), or stop-and-report like ripgrep's "matched binary data", or treat as text
  under `text: true`. *Default: skip-with-count plus the flag.*
- **VETO-3** — `edit`'s binary escape hatch: a typed `allow_binary: true`, or no
  hatch (byte edits go through `bash`). *Default: the flag, so the intent is
  recorded in the tool call rather than hidden in a shell string.*
- **VETO-4** — whether `read view:"hex"` renders a real hexdump or a truncated
  base64 block. *Default: hexdump, 16 bytes/line, capped.*
- **VETO-5** — I-8 ships or stays deferred. *Default: deferred.*
- **VETO-6** — whether `search`/`grep` are Ky built-ins or a plugin/private-tool
  contribution. *Default: built-ins; the scope core belongs where the anchor
  lives.*
- **VETO-7** — reintroducing `wide` on `bash`. *Default: no (D4).* Only revisit
  if I-2's refusals turn out to block legitimate work in practice, which would
  mean the provable set was drawn too wide.
- **VETO-8** — honoring ignore files. *Default: don't*, and say so in the
  description. See §9 — this is a result-set semantics question, not a
  performance one, and it is the sharpest consequence of the engine choice.

## 9. The engine decision, expanded

The question is narrow: for `search`/`grep`, does the actual work happen in a Go
implementation, by execing a system binary, or by execing one when available and
falling back? **The decision that matters is not speed — it is which files are
in the result set and what a "no matches" means.** Options:

### Option A — exec the system `find` / `grep`

- *For:* real dialects, familiar flags, mature traversal, `grep`'s PCRE option,
  no traversal code to own.
- *Against / footguns:* the tool's meaning becomes a function of the host. GNU
  `findutils` 4.11 here, BSD `find` on macOS, BusyBox `find` in a container, and
  flags like `-printf`/`-regextype`/`-P` either vanish or change meaning, so the
  same recorded tool call is not the same operation across machines — which
  collides head-on with "recorded history must mean one thing" (§5). You also
  inherit exit-code semantics that must be decoded rather than trusted: `grep`
  exits 1 for no-match and 2 for error, and conflating them converts "not found"
  into "absent"; `find` exits non-zero on any unreadable directory *and* on a
  syntax error, so failure and partial success look identical. Output parsing
  needs NUL-delimited records to survive paths with newlines. `grep -P` requires
  PCRE support compiled in — verify or don't offer it. Every flag you expose is
  then a flag you must translate per dialect, and the translation table is the
  maintenance cost that never ends.

### Option B — Go: `filepath.WalkDir` + `regexp` (RE2)

- *For:* deterministic and identical on every host; zero new dependencies;
  breadth policy (depth caps, mount/exclude rules, root classification) lives in
  your own code where it can be tested rather than requested of a foreign binary;
  and RE2 is **linear-time**, so a pathological pattern cannot hang the walk the
  way PCRE-style backtracking can — the only option that structurally removes
  that DoS. Errors are Go errors, not exit codes: "couldn't read" and "no match"
  are different types, which is exactly the D8 distinction, for free.
- *Against / footguns:* RE2 has no lookaround and no backreferences. The saving
  grace is that `regexp.Compile` **errors loudly** on those constructs rather
  than returning wrong answers — but it must say "RE2" in the description and in
  the result header, or a model writes muscle-memory PCRE and misreads the
  failure as an absent pattern. Case handling, smart case, context-line
  extraction, and multi-file ordering all become your code. Sorting by mtime
  requires a stat pass over everything, which is a cap/limit design question
  before it is a performance question. WalkDir does **not** follow symlinks, so
  `find -L` equivalence is real work and a footgun if advertised casually.
  Permission errors during a broad walk must be aggregated into a skipped count,
  not surfaced per directory (context flooding) and not swallowed (D8). And
  `.gitignore` semantics are a project of their own: if you don't implement them,
  build output and vendored trees appear in results where ripgrep would have
  hidden them; if you do, you must match rg's precedence, negation and
  directory-rule behavior, or results differ by more than flags explain. This is
  the single biggest semantic difference to Option C and the reason VETO-8 exists.

### Option C — `ripgrep` as a verified accelerator, Go as the floor

- *For:* fastest by a wide margin, and it is what a human would type. `rg` 15.1
  exists on this host but in `~/.nix-profile/bin` while `grep`/`find` come from
  the store — presence is genuinely user-environment luck, so it must be probed,
  never assumed.
- *Against / footguns:* two engines means **two result-set semantics** — rg
  honors `.gitignore`/`.ignore`/`.rgignore`, hides dotfiles, skips binary files
  with its own rule, and has no multi-line mode by default. The same query
  through two paths answers two different questions, and the model cannot tell
  which one produced an empty result unless the header says so. Two engines also
  means two test suites, and the least-tested path is the one real users hit —
  CI without `rg` exercises the fallback forever. Feature probing must be
  version- and feature-level (`rg --version` reports whether PCRE2 is enabled),
  and you need a decision on whether an `rg` that is present but *old* is used,
  ignored, or reported as an engine mismatch. If you go here, treat Go as the
  **oracle**: a differential test over a fixed fixture tree comparing both
  engines is the only mechanism that reveals divergence, and the header must name
  the engine and version for every result (D8, D9).
- `ugrep`/`ag`/`ack` are absent here; do not build for them. Adding more than one
  optional engine multiplies the semantics problem, not just the code.

### Option D — a Go library instead of a binary

A narrower version of "add a dependency": `github.com/dlclark/regexp2` gives
backreferences/lookaround but reintroduces non-linear worst-case behavior and
drops RE2's DoS property; ignore-file and glob matchers (`go-gitignore`,
`doublestar`) have their **own** dialect differences from rg on negation and `**`
anchoring, so a hybrid risks three subtly different answers to "is this path
ignored". Each also counts against the 10-direct-dep budget in §2.6. Worth
revisiting only if the Go floor (Option B) measurably fails, and then as one
library at a time.

### Recommendation

**Option B as the correctness floor, ship it, and defer Option C until a measured
need.** The reasoning: the accelerator's cost is not code, it is semantic
divergence in the exact place this plan is trying to make results trustworthy; the
Go path is the only option that satisfies §5's determinism invariant
unconditionally; it adds no dependency; and its weaknesses are all *disclosable*
(RE2 by name in the description and the header) rather than host-dependent.
Speed is a cap-and-cursor problem first — a bounded walk with a continuation
cursor is rarely slower than an unbounded `find /`, which is the comparison the
tools exist to change.

If measurement later says otherwise, the migration is narrow by construction: the
engine sits behind one internal interface that already returns an engine label, the
Go path stays as the differential oracle, `rg`'s presence and version get probed
rather than assumed, and VETO-8 flips from "don't honor ignore files" to a stated
per-engine rule. What must not happen is `rg`-when-available with an unlabeled
result.
