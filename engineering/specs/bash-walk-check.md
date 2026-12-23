# Bash walk check

**Date**: 2026-11-30

**Status**: implemented

---

## Overview

Before `bash` runs a command, a hand-rolled literal scan of the command text
looks for a recursive walk whose root is provably too broad, and refuses that
command with text that names what to do instead. The check is a breadth
tripwire, not a boundary: it acts only on what it can prove and lets
everything else run untouched (see
[ADR-0004](../decisions/0004-inspection-checks-are-fail-open-tripwires.md)).

The same work sets the prompt and schema wording that tells the model where to
start and when to widen (formerly I-3; see
[Prompt and schema wording](#prompt-and-schema-wording)).

**Related Documents**:

- [ADR-0004: Inspection checks are fail-open tripwires, not boundaries](../decisions/0004-inspection-checks-are-fail-open-tripwires.md)
- [ADR-0005: Search and grep use a Go walk with RE2](../decisions/0005-search-and-grep-use-a-go-walk-with-re2.md)
- [Workspace anchor identity](workspace-anchor.md)
- [Search, grep, read and edit tools](inspection-tools.md)
- [Former IDs](../reference/former-ids.md)

---

## Behavior

### Where the check runs

In `RunTool` case `"bash"`, before `exec.CommandContext`, `checkBashWalk`
(`internal/harness/walkgate.go`) scans the command with a hand-rolled lexer.
There is no parser dependency: the new tools carry no shell (see
[ADR-0005](../decisions/0005-search-and-grep-use-a-go-walk-with-re2.md)) and
this check fails open, so best effort is correct here.

### What triggers it

The check fires only on the conjunction of a known recursive-walk verb and a
provable root that the root policy below refuses.

- **Verbs.** The verbs are in one table-driven file so the list is
  reviewable (`walkVerbs` in `internal/harness/walkgate.go`): `find`,
  `grep`/`egrep -r`, `rg`, `ag`, `du`, `tree`, `cloc`, `chmod`/`chown -R`,
  `rsync`, `tar -c`.
- **Wrappers.** The scan looks through `time`, `command`, `exec` and `nohup`.
  It does not look through `sudo`, `env` or `nice`.
- **Roots.** A root is provable when it is a literal path argument (no
  expansion, substitution, glob, tilde or brace). When a walk verb has no path
  argument, or a relative one, its root is the resolved `cmd.Dir`: the anchor,
  or `resolve(cwd)`. The typed `cwd` value is the most provable input the tool
  has, and the refusal text tells the model to pass it. Without this rule,
  `bash {command:"find .", cwd:"/"}` would walk `/` and pass, and `rg` or `ag`
  without an explicit path could never fire.

### Root policy

The policy applies to the root, in this order:

1. Inside the conversation directory (the anchor as written, or with symlinks
   resolved): silent.
2. Refuse a root held by a stall-prone mount. This is checked against the
   mount table on the literal path, before anything touches the path.
3. Refuse when the root is `/`.
4. Refuse when the root is a parent (strict ancestor) of the conversation
   directory.
5. Refuse when the root is **exactly equal** to an entry in the enormous set
   (`/nix/store`, `/proc`, `/sys`, `/dev`, `/run`, `/home`, `/Users`, `/var`,
   `/usr`). A path below an entry does not match.
6. Refuse when a stall-prone mount lies below the root, unless the verb's own
   stay-on-one-filesystem flag is present (for example `find -xdev`, `du -x`).
7. Otherwise silent.

The stall-prone set is the network and FUSE filesystem types: `nfs`, `nfs4`,
`cifs`, `smb3`, `smbfs`, `9p`, `fuse`, `sshfs`, `ceph`, `glusterfs`, `davfs`,
`afs`, `afpfs`, `webdav`, `macfuse`, `osxfuse`, and every `fuse.*` type.
`fuseblk` is a local block device through FUSE and is not included.
`overlay`-of-elsewhere is not in the set: it has no provable definition, and
overlay is the normal root type in containers.

Mount tables come from `/proc/self/mountinfo` on Linux,
`getfsstat(MNT_NOWAIT)` on Darwin, and nowhere on other systems. The table is
read before the root is stat'ed, so a dead mount cannot block the check. An
unreadable table yields no mounts, and the stall rules then stay silent rather
than guess.

### Why these rules and not wider ones

The wording below tells the model that `/etc`, `$HOME/.config` and the Nix
store are correct places to widen to, so the check must not refuse them.
Wider rules would:

- refuse `/etc` under an "outside the anchor and depth ≤ 2" rule;
- refuse `/usr/share/doc`, `/nix/store/<hash>-pkg` and a literal
  `/home/<user>/.config` under a prefix match on the enormous set, while
  `$HOME/.config` passes because an expansion fails open. The same directory
  would then be refused or allowed by spelling, and a rule that fires
  sometimes is a rule the model cannot learn (see the
  [cross-cutting invariants](inspection-tools.md#cross-cutting-invariants));
- refuse `du -sh /tmp/x` on tmpfs under a plain "different filesystem than the
  anchor" rule.

So the check has no generic "outside and depth ≤ 2" rule and no plain
"different filesystem" rule.

### Refusal text

The refusal names what to do instead, because that is the only documentation
the model reads at the moment of need:

```text
refusing walk rooted at <root> (<reason>): pass cwd=<a narrower directory>, name a narrower path, or use search/grep with path=<root> (bounded, and they report what they skip). This is a breadth tripwire, not a permission boundary
```

The reason is one of "the filesystem root", "a parent of the conversation
directory <anchor>", "<root> is very large", "it is on a <type> mount at
<point>, where a walk can hang with no timeout", or "the walk reaches a <type>
mount at <point>, where it can hang with no timeout". In the last case, when
the verb has a stay-on-one-filesystem flag, the hint adds ", or keep the walk
on one filesystem (<flag>)", for example `find -xdev` or `du -x`.

### What runs untouched

Anything unresolvable runs untouched: `d=/; find "$d"`, `$(…)`, globs,
`xargs`, subshells, groups, heredoc bodies and wrappers the scan does not know.
The check logs no guess.

---

## Prompt and schema wording

- The `command` property description of `bash` carries the default of
  caution: start inside the workspace; widen to a named path when the thing is
  by definition outside it; a `/`-rooted walk hits the store, `/proc` and
  unrelated checkouts, can hang on a mount with no timeout here, and pulls
  content outside the user's request into context. It is phrased as default +
  reason + escape, never as "never". The named example targets are
  `$HOME/.config`, `/etc`, `$(go env GOMODCACHE)` and the Nix store; the
  shipped text (`internal/harness/tools.go`) reads: "Start in the conversation
  directory; widen only to a named path the task needs ($HOME/.config, /etc,
  one Nix store path). Walks from / or a parent reach /nix/store, /proc and
  unrelated checkouts, can hang on mounts, and flood context."
- The `bash` tool description says "Prefer search and grep to locate files or
  text" and states which recursive walks are refused, as a tripwire, not a
  boundary.
- The tool list in [Terminal frontends](terminal-frontends.md#tools) includes
  `search` and `grep`, and the bold "not a sandbox" clause is unchanged there
  and in the root [`README.md`](../../README.md).
- The scope sentence "Inspect files inside the working directory first; widen
  to another named path only when the task needs it." is in both
  `assets/prompts/system.md` and `defaultInstructions`
  (`internal/harness/engine.go`).

---

## Edge Cases

### A system directory that holds a network mount

- **Scenario**: on a WSL host, `/usr/lib/wsl/drivers` is a 9p mount.
- **Behavior**: a walk of `/usr/lib` without `-xdev` is refused.
- **Rationale**: this is correct by the rule. Watch it as evidence for
  reintroducing a `wide` flag on `bash` (see
  [ADR-0004](../decisions/0004-inspection-checks-are-fail-open-tripwires.md)).

---

## Implementation Notes

The `bash` gate corpus (`internal/harness/walkgate_test.go`) asserts
`{refuse, silent}` over workspace-relative roots, `$HOME/.config`,
`$(go env GOMODCACHE)`, `/nix/store`, `/proc`, ancestor roots, `/`,
`find / -xdev`, `d=/; find "$d"`, quoted expansions, `xargs`, pipelines,
subshells, globs, and non-walk verbs at deep absolute paths (must be silent).
Precision matters more than coverage here: a false-positive test is as
important as a true-positive one.

The corpus also covers:

- the typed `cwd`: `find .` with `cwd:"/"` (refuse), `rg foo` with `cwd:"/"`
  (refuse), `find .` with `cwd` inside the anchor (silent);
- the wording's named targets as must-be-silent cases: `/etc`, a literal
  `/home/<user>/.config`, `/nix/store/<hash>-pkg`, `/usr/share/doc`, `/tmp/x`.

---

## Open Questions

- [ ] Should a test pin the agreement of the asset and the builtin text? The
  optional test (owner's taste) renders `system.md` and asserts that it equals
  `defaultInstructions` modulo the app name. It would close the drift between
  the asset and the literal, which no test observes today. As written it
  fails: `assets/prompts/system.md` has a second paragraph (the `whoami` hint)
  that `defaultInstructions` does not have. The owner decides if the builtin
  gains the `whoami` paragraph; the test then asserts equality of the agreed
  text. The test is not added. It would also expose that
  `defaultInstructions` hardcodes "ky", which is wrong for any derived app
  reaching the builtin fallback; parameterize it if the test is added.

---

## Revision History

| Version | Date | Changes |
| --- | --- | --- |
| 1 | 2026-11-30 | Initial version |
