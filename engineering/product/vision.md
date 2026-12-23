# ky vision

**Date**: 2026-12-23

**Status**: draft

---

## Problem Statement

### The Scenario

TODO: describe who needs ky, when, and what the problem costs them. The
exploration that selected this direction is recorded outside this repository,
in the [planning charter](https://github.com/kybernata/planning/blob/main/docs/exploration-charter.md),
and the [design discussion](https://ampcode.com/artifacts/minimal-native-harness-0c627f84-0471-4b64-9ec4-4c1c1bc9cc3d)
separates the selected defaults from later proposals. Both stay the reference;
this page does not copy them.

---

## Product Vision

ky is a small standalone foreground coding harness: an agent loop with trusted
local tools that runs in the terminal you launch it from. It is an early local
proof of concept. Pre-1.0 releases are available, but it is not a complete
Kybernata integration.

The selected defaults:

1. **Go**: the runtime and both binaries are Go, built without cgo.
2. **Streaming OpenAI-compatible Chat Completions**: the one implemented
   provider protocol.
3. **Explicit API-key configuration**: the operator names the endpoint, the
   model and the key variable. No account or provider fallback is selected for
   you.
4. **Trusted local tools without routine approvals**: tools run with the
   operator's OS-account authority. Scope checks are tripwires, not a sandbox
   (see [ADR-0004](../decisions/0004-inspection-checks-are-fail-open-tripwires.md)).
5. **Saved conversations and intentional resume**: history is saved by default
   and persistence stays optional (`--ephemeral`). Resume never replays
   interrupted tools.
6. **Foreground operation**: no daemon starts and no extra PTY is allocated.
   Ordinary local use needs no Herdr- or tmux-specific code.
7. **ky owns its loop**: its loop, native identity, tools, history and
   permission policy belong to ky. Kybernata's Edge is a separate translator
   that reads these facts; it does not import ky internals, and ky imports no
   Hub IDs, product wire records or Edge storage.

---

## Non-Goals

What ky does not do in the current checkpoint:

- **A live observation stream or terminal attachment adapter**: history and
  state can be polled instead.
- **ChatGPT-plan login, subscription login or OAuth for inference**: inference
  uses an explicitly configured API key.
- **Image input**: not supported.
- **A general provider framework**: there are no native Anthropic Messages,
  Responses or Codex transports, and no model aliases or presets.
- **A server process**: the local socket does not make ky an independent
  server, and no daemon or Hub is required.

---

## Related Documents

- [Architecture overview](../architecture/overview.md)
- [Native local interface](../specs/native-local-interface.md)
- [Model selection and switching](../specs/model-selection.md)
- [Decisions](../decisions/)
