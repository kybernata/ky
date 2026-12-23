# Search and grep use a Go walk with RE2

- **D2 — the new tools carry no shell.** `search`/`grep` assemble argv (or
  traverse in Go) and reuse the exec plumbing (`cmd.Dir`, `toolOutput`,
  setpgid/cancel) without `bash -c`. This is what removes the need for lexical
  argv analysis in the new tools, kills the quoting/injection surface for paths
  containing `$()` or `;`, and makes `wide` unnecessary there.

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
