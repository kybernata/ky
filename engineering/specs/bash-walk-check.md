# Bash walk check

### I-2 `bash` breadth tripwire

- In `RunTool` case `"bash"`, before `exec.CommandContext`: a hand-rolled
  literal scan of the command (no parser dependency — D2/D3 make best-effort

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

- **`bash` gate**: corpus asserting `{refuse, silent}` over workspace-relative,
  `$HOME/.config`, `$(go env GOMODCACHE)`, `/nix/store`, `/proc`, ancestor
  roots, `/`, `find / -xdev`, `d=/; find "$d"`, quoted expansions, `xargs`,
  pipelines, subshells, globs, and non-walk verbs at deep absolute paths
  (must be silent). Precision matters more than coverage here: a false-positive
  test is as important as a true-positive one.

### A-2 — I-3 pin test fails as written (changes §4 I-3, §6 "Wording")

The optional test asserts that the rendered `system.md` equals
`defaultInstructions` modulo the app name. That is false today.
`assets/prompts/system.md` has a second paragraph (the `whoami` hint) that
`defaultInstructions` (`internal/harness/engine.go`) does not have.

Replacement: the owner decides if the builtin gains the `whoami` paragraph.
The test then asserts equality of the agreed text. The I-3 note about the
hardcoded "ky" stays.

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

- The scope sentence is in both `assets/prompts/system.md` and
  `defaultInstructions`. The A-2 pin test is not added: the `whoami` paragraph
  decision is still the owner's.
