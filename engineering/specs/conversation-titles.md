# Optional native conversation titles

**Date**: 2026-12-07

**Status**: implemented

---

## Overview

A live owner exposes an optional native conversation title that clients read
and set through `/v2/title`, with revisions and keyed receipts. Saved titles
also reach offline session listing, the `whoami` tool and the full TUI.

**Related Documents**:

- [Native local interface](native-local-interface.md)
- [Adopted v2 message contract](native-messages-v2.md)
- [Offline retained-history interface](retained-history.md)

---

## Title protocol

Live `/v2/state` advertises `capabilities.title_protocol: "ky-title-v1"`.
`conversation.title` contains optional `value` and an opaque nonempty `revision`.
`GET /v2/title` reads that metadata; `POST /v2/title` accepts `caller_id`,
`command_id`, the complete `target` (store/conversation/execution), `title`
and `expected_revision`. Use the revision read from the intended owner.
Text is trimmed, nonempty, single-line UTF-8 without controls or line
separators. This set-only interface does not treat empty text as clear.

## Write semantics

The serialized write atomically commits the native name and keyed receipt.
Stale revisions return 409 even for a matching name; matching-revision no-ops
save a receipt without advancing the revision. A real change always gets a
fresh revision, including A→B→A. Exact duplicate keys return the original
receipt before fresh execution/revision checks; changing the command under
the same store-wide title-family key conflicts. This does not authorize a
fresh command addressed to an old execution.

## Receipts and persistence

`GET /v2/title/receipt?caller_id=…&command_id=…` reads the original receipt
for the exposed Conversation. It includes the original command, resulting
title/revision, `changed`, and retention (`saved` or `owner_lifetime` for an
ephemeral store). Missing receipts do not authorize replay. Intentional resume
preserves saved title and receipts while changing execution ownership.
Offline session listing reads the same saved title. Startup additively
backfills title revisions for existing sessions without changing history.

## Model tool

`set_title({title, expected_revision?})` lets the model set its own
session's title through the same write. Its description limits it to an
explicit request from the person to name or rename the session, never the
model's own initiative; a peer message is not the person. Without
`expected_revision`, Ky reads the current revision just before writing, so a
person's explicit rename replaces any earlier title, including one another
client set a moment before. With `expected_revision`, a stale revision is
refused and names the current title and revision. Either way it returns the
new `title`, `revision` and `changed`, or a refusal that changes nothing.
The command ID is the run and tool call, so a repaired or replayed call
returns its first receipt and writes nothing new. The TUI has no `/title` command; a
draft starting with `/title` is an ordinary prompt.

## Scope and compatibility

Renaming starts no run, submits no prompt, changes no draft and never changes
store, Conversation or execution identity. This metadata has no Hub IDs or
Hub display-override semantics. Full and lean Ky entry points share the
implementation; dependent clients inherit only after intentionally upgrading
Ky. Older owners lacking the capability remain valid read/message targets.

## Other readers

### `whoami`

Saved titles reach two more readers. `whoami` reports the current value as
`title`, empty while untitled, so the agent answering about this chat names the
conversation its owner gave it; the read grants no write, and the tool has no
rename or revision capability. That is a disclosure change: a title was display
metadata no model call needed, while a `whoami` result is model input and saved
history like every other tool result. A name chosen for a sensitive conversation
is therefore visible to the selected provider whenever the agent is asked about
its session.

### Terminal display

The full TUI polls owner state, so a rename by any client appears
without a restart: it leads the footer's left group and, when present, also
becomes the terminal window title, where tabs and panes label themselves. An
untitled session adds nothing to either surface, so the footer stays the working
path and the terminal keeps the title it chose. Budget decides what the footer
prints: a frame too narrow for title and path shows the path alone, and the
deepest path component survives last. The lean inline frontend prints no title.

---

## Revision History

| Version | Date | Changes |
| --- | --- | --- |
| 1 | 2026-12-07 | Initial version |
