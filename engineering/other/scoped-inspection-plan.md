# Scoped inspection plan

## Scoped inspection — shared handoff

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

### 2. Grounding — the facts this plan rests on

Each was read from this tree or measured on this host. Verified behavior is
marked; inference is labeled.

#### 2.1 The anchor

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

#### 2.2 Measured `cmd.Dir` behavior (verified with throwaway programs under `/tmp`, deleted, not committed)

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

#### 2.3 Tool layer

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

#### 2.4 Prompt composition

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

#### 2.5 Host facts (this machine; presence is PATH luck, not an invariant)

`find` 4.11.0 (GNU findutils, Nix store), `grep` 3.12 (GNU, Nix store), `rg`
15.1.0 (`~/.nix-profile/bin`), `od`/`strings` (coreutils / gcc wrapper, store),
`xxd`, `hexdump`, `sqlite3` (`/usr/bin`), `file` 5.48 (store). `ugrep`, `ag`,
`fd`, `ack` absent. Root filesystem is ext2/ext3. So "use bash for inspection"
happens to be satisfiable here from five unrelated store paths, and is
unsatisfiable-by-luck on a leaner host — the same fragility Ky already concedes
for `bash` vs `sh`.

#### 2.6 Dependency budget

`go.mod`: 10 direct requires (charm stack, creack/pty, runewidth, cancelreader,
uniseg, x/term, yaml.v3, modernc.org/sqlite). `golang.org/x/sys v0.49.0` is
already **indirect**, so `Stat_t`, `Statfs` and rusage use are a promotion to
direct, not a new module. No shell parser, no `ripgrep` library, no ignore-file
matcher is present today.

### 3. Decision record

- **D9 — the engine choice is deferred to the next session** (§9). Nothing in
  §4 I-4/I-5 depends on it except the disclosure wording, so the rest can be
  built against an interface that returns an engine label.

### 4. Work items

Ordered so each is independently shippable. A = I-1, B = I-2…I-3, C = I-4…I-7,
D = I-8. C's I-4/I-5 land after the engine decision in §9; C's shared core does
not depend on it.

#### I-1 Record and verify the anchor identity

- Add `anchor_device`, `anchor_inode` columns (`ALTER TABLE sessions ADD
  COLUMN`, additive-over-original-schema precedent, per the model-switch plan)
  and write them in `Store.Create` from `syscall.Stat(name)` on the cwd it is
  about to store.
- On startup, after `NewEngine` reloads the session: `os.Lstat` the anchor,
  compare device+inode, and require an absolute stored path.

- Sessions created before the migration have zero-valued columns: treat as
  "unknown identity", which enables the scope classification but disables any
  claim that the tree is unchanged. Do not backfill by guessing.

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

### 7. Documentation touch points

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

### 8. Open sub-decisions — defaults stand unless vetoed

## Scoped inspection — amendments to `common.md`

Status: planning artifact, written 2026-11-23 after a review of `common.md`
against the tree. Nothing here is implemented. `common.md` stays unchanged as
the original record. Where this file and `common.md` disagree, this file wins.

Reading order: `common.md` first, then this file. Each amendment names the
`common.md` section it changes. Anchors are file + function, as in `common.md`.

### 0. Verdict

The direction holds. D1–D10, the §5 invariants, the VETO defaults, I-5, I-8 and
the §9 analysis need no change. The review found:

- 3 errors in the grounding (A-1 to A-3);
- 1 design bug that fires on every resume of a symlinked session (A-4);
- 3 contradictions inside the plan (A-5 to A-7);
- 6 gaps to close before slice C (A-8 to A-13).

D9 is now settled (§ "D9 settled" below).

### Errors in the grounding

#### A-3 — history does not record the tool set (changes §2.4, §7)

`common.md` §2.4 says the recorded composition is "what history claims was in
force". That is true for instructions only. The `prompt` record
(`capturePrompt`, `internal/harness/compaction.go`) stores text, source and
hashes. It does not store tool definitions. So history does not show which
tools, or which tool descriptions, a run saw.

Replacement for §7, `docs/application.md` bullet: say that composition
immutability covers instructions and reference documents, not tool schemas. A
resumed conversation gets the current tool set and current descriptions on its
next request. This matters for I-3 and I-9, because both change descriptions.

### Design bug

### Contradictions inside the plan

#### A-7 — slice order: no tool name before the tool exists (changes §4 header, I-2, I-3, I-9)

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

### Gaps to close before slice C

#### A-12 — new built-in names are a compatibility change (changes §4 I-9, §7)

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

## Scoped inspection — implementation record (slices A, B, C)

Status: implemented 2026-11-23, not yet committed. Read with `common.md` and
`amendments.md`; this file records what was built and every place it departs
from them. Slice D (I-8, cost visibility) stays deferred (VETO-5).

- Observed on this WSL host: `/usr/lib/wsl/drivers` is a 9p mount, so a walk of
  `/usr/lib` without `-xdev` is refused. This is correct by the rule. Watch it
  for VETO-7.

### Cost and test changes worth review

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
