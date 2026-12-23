# Add Agent Skills

**Date**: 2026-12-08

## Goal

Make [Agent Skills](https://agentskills.io/specification) available to ky, and
load one on demand.

## Prerequisites

- One or more skill directories, each with a `SKILL.md`. ky reads skills only
  from sources you configure; there are no implicit skill directories.

## Steps

1. Create an operator-owned file such as `~/.config/ky/config.d/skills.yaml`:

   ```yaml
   skills:
     sources:
       research-pack:
         path: ~/.local/share/research/skills
       workspace:
         path: .agents/skills
     disabled: []
   ```

   A relative path resolves against the conversation's workspace, not the
   directory you launch from.
2. Start or reopen ky. The model now sees each skill's name and description.
3. Load a skill explicitly by submitting:

   ```text
   /skill:inspecting inspect the release files
   ```

   When two sources hold the same name, select one:
   `/skill:{"name":"inspecting","source":"research-pack"} inspect the release files`.

## Result

The skill's current instructions enter the conversation, and the model can
also load skills itself with the `load_skill` tool.

## Troubleshooting

### `/skill:` is sent as plain text

Type `//skill:...` only when you want literal text. Check that skills are not
disabled (`skills.enabled`, the source's `enabled`, or `skills.disabled`).

### "no skill loaded"

The name did not match, or it is a duplicate. The diagnostic lists every
source and path.

The discovery, capture and history rules are in
[Agent Skills](../../engineering/specs/agent-skills.md).
