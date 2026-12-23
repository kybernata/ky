# Agent Skills

**Date**: 2026-12-08

**Status**: implemented

---

## Overview

Both frontends discover [standard Agent Skills](https://agentskills.io/specification)
only from configured named sources, supply their metadata to the model, and load
a skill's instructions when the owner or the model asks for it. There are **no
implicit skill directories**.

**Related Documents**:

- [Configuration](configuration.md#integration-configuration-foundation): how
  `skills.sources` entries compose
- [Executable extensions](executable-extensions.md#submitted-input-transformation):
  the input transformation that runs before skill expansion
- [Compaction](compaction.md)

---

## Behavior

### Sources

For example, an operator-owned `config.d/skills.yaml` can contain:

```yaml
skills:
  sources:
    research-pack:
      path: ~/.local/share/research/skills
    workspace:
      path: .agents/skills
  disabled: []
```

A source can name one skill directory containing `SKILL.md`, or a directory
whose immediate children are skill directories. Sources and the global
subsystem retain the default-enabled composition of
[configuration](configuration.md#integration-configuration-foundation);
`skills.enabled: false`, a source's `enabled: false`, or a skill name in
`skills.disabled` disables the corresponding discovery. `~` and `~/` expand to
the current account's home; relative source paths resolve against the **saved
conversation workspace**, including on resume, not the launch shell's
directory. No recursive tree scan, project registration execution,
installation or MCP activation occurs.

### Discovery

At execution startup/reopen Ky reads name, description and optional standard
metadata from YAML frontmatter, reports malformed/missing sources without
hiding valid siblings, and supplies this metadata (not instruction bodies or
assets) to the model. Names follow the Agent Skills rules and match their
containing directory. Unknown frontmatter fields are ignored, never executed.
`compatibility` is descriptive, not a package installer; `allowed-tools` is
retained as metadata and does not override Ky's existing trusted-tool policy.

### Loading a skill

Submit `/skill:inspecting inspect the release files` to load that skill's
current instructions explicitly. The model can also call `load_skill` with a
discovered `name` and optional `source` when relevant. Duplicate names are
reported with every source/path; an unqualified load fails rather than choosing
by precedence. Explicitly select with `load_skill`'s `source` argument or submit
`/skill:{"name":"inspecting","source":"research-pack"} inspect the release files`.
The JSON selector permits arbitrary configured source IDs, including spaces.
`//skill:...` stays literal text. With skills disabled or no sources configured,
no skill tool or expansion is added.

Loaded instructions carry the absolute skill directory. Resolve references such
as `references/guide.md`, `scripts/check.sh` and `assets/template.txt` against
that base using ordinary tools (absolute `read` paths or explicit `bash` cwd);
the conversation cwd and tool permissions do not change. Assets load only when a
tool reads/runs them. Missing programs/tools remain visible through ordinary
tool errors or inspection, with no provisioning or second permission layer.

### Order with input transformation

Optional [submitted-input transformation](executable-extensions.md#submitted-input-transformation)
runs after admission/host-command routing and before skill expansion. Effective
text selects the skill; original text, each transform and loaded-skill
provenance remain immutable history. No transformed text is rerouted as a host
command.

---

## Data Schema

### `skill_expansion` capture

Ky retains the original submitted message/receipt and separately captures
explicit `skill_expansion` input, source ID/path, defining config contributors,
standard metadata, instruction body and SHA-256 of the loaded `SKILL.md`.
Model-selected loads retain the same capture in normal tool-result history.
Reopening never rereads an old capture or replays a script; new invocations read
current files, and compaction summarizes the captured expanded input while
preserving original records. Bundled assets themselves are not snapshotted by
discovery; their ordinary tool results remain history. Older Ky binaries ignore
`skill_expansion` and see the original invocation rather than reproducing the
derived input.

---

## Error Handling

An unsuccessful explicit expansion supplies a no-skill-loaded diagnostic to the
model and captures the error; it does not install a dependency or stop unrelated
work.

---

## Revision History

| Version | Date | Changes |
|---------|------|---------|
| 1 | 2026-12-08 | Initial version |
