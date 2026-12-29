# Terminal frontends

**Date**: 2026-12-08

**Status**: implemented

---

## Overview

ky has two terminal frontends over one runtime: `ky`, the full terminal
interface, and `kyl`, an inline transcript in normal scrollback that can also
run headless as a native owner with no terminal. Both share configuration,
assets, tools, storage, native v1/v2 contracts and resume semantics. They can
reopen each other's saved conversations after the previous owner exits; they
cannot concurrently own the same conversation. There are no new execution,
turn, tool or storage quotas.

**Related Documents**:

- [Native local interface](native-local-interface.md#frontend-and-headless-lifecycle):
  the shared owner lifecycle
- [Architecture overview](../architecture/overview.md)
- [Search, grep, read and edit tools](inspection-tools.md),
  [Bash walk check](bash-walk-check.md),
  [Workspace anchor identity](workspace-anchor.md)
- [Compaction](compaction.md), [Model selection and switching](model-selection.md)
- [Terminal program status](terminal-status.md)
- [CLI reference](../reference/cli.md)

---

## Shared input keys

Both terminal frontends use Ctrl+J as the newline fallback and retain
Shift+Enter when distinguishable. Alt+Enter remains supported, but terminal or
host bindings can intercept it before Ky receives it. Enter submits the complete
draft, and Ctrl+X submits it deferred until the current run ends. None of these
key bindings is a wire-level requirement.

---

## Full terminal interface (`ky`)

### Composer and history

Start `ky` from the intended working directory. The composer grows from one to
five rows as you type and scrolls internally beyond that; Enter sends the
complete draft (pasted newlines are preserved, never submitted), Ctrl+X sends it
deferred until the current run ends, Alt+Enter inserts a newline, and you may
edit another draft while tools run.

Tab or Shift+Tab moves between the composer and history; in history, ↑/↓ select
a message, tool group or tool row, ←/→ fold or unfold groups and results, Enter
or Space toggles disclosure, `c` or the dimmed `copy` label copies a completed
message or a recorded tool result (OSC 52 clipboard request, including failed
and collapsed results; pending and empty results report instead), clicking a
group or tool row outside `copy` does the same, `t` turns thinking output on or
off (recorded reasoning is hidden by default — spans, group rows and the summary
word — and opt-in per session; reasoning is always stored and sent back to the
model regardless of this display), and Esc returns to the draft. The mouse wheel
and PgUp/PgDn scroll history without changing your draft or its focus. Reading
older content pauses automatic following of new output; the `↓ Latest` action or
Ctrl+End returns to the bottom and resumes following. Mouse reporting is enabled
while Ky runs, so terminal text selection may require Shift-drag (depending on
your terminal). Ctrl+C interrupts active work or exits when idle; Ctrl+Q exits.
F6 requests compaction (see [Compaction](compaction.md#manual-compaction)), F7
switches the model (see [Model selection and switching](model-selection.md)),
and F9 opens the integration-status sheet (see
[Integration status](integration-status.md)).

### The `copy` label

The `copy` label appears while hovering anywhere in its message or tool-result
block, or while that item is keyboard-selected in history. Pointing directly at
`copy` underlines the label. Its gutter stays reserved so hovering does not
rewrap text. Below 24 terminal columns the label is hidden; keyboard `c` still
works. Hover requires your terminal and any multiplexer to forward unbuttoned
mouse motion; keyboard selection does not.

### Run pacing rows

When a run ends with a recorded span, history adds its own dim
`Crunched for 18s · done 4:47 PM` row, indented to the gutter of the marked
sections but carrying no glyph, at the point that run ended, so every run in the
conversation reports its own pacing. The figure is that run's recorded span read
back from saved history, so it survives closing and reopening ky, and it
measures the work loop being engaged — provider latency, tool execution and
history capture alike. It is not model time. A run whose record carries no
usable timing contributes no row rather than `0s`, and the status row carries
only live activity, never a settled figure.

### Footer and window title

The full TUI footer shows the selected model's display name followed by its
provider's, each defaulting to the key it was defined under, and omits the
provider when empty. A titled conversation leads that footer's left group and
also becomes the terminal window title; an untitled one changes neither, and a
frame too narrow for title and path keeps the path. F6 still requests
compaction, without a footer hint.

---

## Tools

The built-in tools are `read`, exact-match `edit`, `write`, `bash`, `search`
and `grep`. They run with your OS-account access: **this is not a sandbox or a
workspace permission boundary**. Their scope rules are in
[Search, grep, read and edit tools](inspection-tools.md) and
[Bash walk check](bash-walk-check.md), and their framing in
[ADR-0004](../decisions/0004-inspection-checks-are-fail-open-tripwires.md).

The `bash` tool runs your command as `bash -c`, resolved through `PATH` so a
pinned or installed Bash wins; where no bash is on `PATH` it falls back to `sh`,
and Bash-only syntax fails there. Commands have no ky-imposed timeout; interrupt
attempts to kill the owned process group, not undo completed effects.

---

## History, sessions and resume

Default history: `$XDG_STATE_HOME/ky`, or `~/.local/state/ky`. `--store DIR`
selects a different store. SQLite is pure Go. Normal records are immutable, with
store-scoped sequence positions. `--ephemeral` keeps history and receipts only
in memory; live discovery still publishes cwd/identity/socket metadata while the
process is running. It does not erase provider/tool/terminal records elsewhere.

```sh
ky --list
ky --history CONVERSATION_ID
ky --resume CONVERSATION_ID
```

Listing/reading makes no provider call; reopening starts no inference until you
send a message. Resume retains the conversation ID but creates a new execution
ID. It does not replay tools or old pending native commands. The original
conversation directory remains the tool cwd; when that path later denotes a
different directory, launch prints a notice (see
[Workspace anchor identity](workspace-anchor.md)). Endpoint credentials are
supplied again; the original model is the resume default unless explicitly
overridden. `--max-output` maps to the provider's `max_tokens` field; zero
leaves the provider default. This is a per-response provider option, not a
session budget.

### Session and resume lines

At startup, ky prints `Session: <conversation ID>` to stderr, outside the TUI
history, adding `· resumed` for `--resume` and the history directory when it is
not the default. After the frontend exits, saved sessions print
`Resume: <invoked executable> [--store <history directory>] --resume <conversation ID>`.
The command uses the invoked full, lean or custom executable name, not the
application asset namespace, shortened to its base name only when PATH resolves
that name to the same file. Words are POSIX-shell quoted only when they need it,
and `--store` appears only for a non-default history directory. The command
contains no keys, endpoint or copied invocation flags; supply the intended
provider configuration again, and close the current owner before reopening. The
native identity's `resume_command` keeps the absolute, fully quoted form for
programs. Both lines are dim on a terminal unless `NO_COLOR` is set or
`TERM=dumb`. The saved provider/model pair remains the resume default. Ephemeral
sessions show their ID at startup, explicitly say they cannot resume after exit,
and print nothing at exit. The local discovery descriptor's path is not printed;
peers find it by scanning the discovery directory.

### The `whoami` tool

Ask the agent about this chat's session or execution to use the read-only
`whoami` tool. It reports native store/conversation/execution identity, the
current run and tool-call IDs, selected provider/model, the saved conversation
title (empty while untitled), invoking executable, persistence mode and resume
command. These are runtime facts, not Hub Thread IDs or provider request IDs. A
run is one scheduled model/tool loop; a tool-call ID identifies that
provider-issued call within the run. Old identity results remain historical
evidence after resume; call the tool again for the current owner. This adds no
metadata-write, rename, resume or replay capability. Returned paths and IDs are
local metadata, not credentials, and the title is user-chosen text rather than
runtime identity; like other tool results, they enter the selected provider's
context and saved history when requested. The result fields are in
[Native messages v2](native-messages-v2.md).

---

## Inline frontend (`kyl`)

```sh
kyl                     # Inline transcript in normal scrollback
kyl --plain             # No color or animated progress
kyl --headless          # Native API only; no terminal or stdin reads
kyl --headless --resume CONVERSATION_ID
```

`--list`, `--history`, `debug-recent-errors` and `paths --json` (an offline
self-description, see [Application registry](application-registry.md)) are
available in both builds.

### Output

The inline frontend streams assistant text, prints tool arguments/results and
recorded outcomes, and uses a single-line braille activity indicator when output
is a capable terminal. It does not use the alternate screen, mouse reporting,
folding, app clipboard or a scroll region: selection/copy and scrollback belong
to your terminal. `--plain`, `NO_COLOR`, `TERM=dumb`, or redirected output
disable color and animation. Provider/tool control characters are filtered
before display; original evidence remains in history. Reasoning and private
prompt/diagnostic records are not printed into the normal transcript.

### Editor

Local terminal input uses a small inline editor: **Enter submits**; **Ctrl+X
submits after the current run ends**. A draft of `/title <text>` submitted with Enter is not a prompt: it renames this conversation through the same revision-checked native title write that Work Desk uses, and the name is what other sessions see when they list recipients. Shift+Enter adds a newline when the
terminal sends a distinguishable modified key; Ctrl+J is the newline fallback;
Alt+Enter remains supported. Legacy Shift+Enter can be identical to Enter and
therefore submit; terminal, host and multiplexer bindings can intercept keys
before Ky receives them. Ky requests Kitty key disambiguation where supported
and decodes CSI-u and xterm modifyOtherKeys Enter sequences; this is not proof
of support through any particular WezTerm/Herdr/tmux/SSH path. Bracketed paste
is enabled: multiline paste remains a draft until a separate Enter. Without
paste brackets, Ky cannot distinguish pasted CR from typed Enter. The editor
supports left/right, Home/End (Ctrl+A/E), Delete and Backspace; large drafts use
a local viewport, not an input-size quota. Ctrl+D exits only at an empty prompt.
Ctrl+C interrupts active work, or exits when idle and discards unsent input.
Ctrl+X queues the draft until the current run ends. Ctrl+\\ requests manual
compaction. `/status` prints the integration status snapshot (see
[Integration status](integration-status.md)).

Native commands can still start work while a local draft is open; they never
consume it, and terminal output waits until submission. Typing during a run
opens the next draft. Locally displayed submissions are not repeated as Input
blocks; retained and external inputs still appear. Initial assistant blank lines
are hidden without removing code indentation or changing saved history.

### Redirected input

Redirected stdin is unchanged and requires an explicit byte 0x04 submission
separator; ordinary EOF discards an unsent tail, never sends it. This is not a
one-shot `echo question | kyl` interface.

---

## Headless owner (`kyl --headless`)

`--headless` is one foreground, externally supervised native owner, **not** a
self-daemonizing server, multi-conversation service or network API. It never
opens a terminal, reads stdin, or exits when a client disconnects. Readiness is
the published discovery descriptor plus a successful live state query; stdout
is not an event stream. It exits unsuccessfully if its private Unix API cannot
start, rather than leaving an unreachable owner running. SIGINT/SIGTERM stop the
command, cancel/join work and remove normal-exit discovery resources, and SIGHUP
requests the same orderly stop. Crash recovery, restart policy,
spawning/resuming and Edge/Hub lifecycle integration remain the
supervisor/connector's responsibility; ky adds none of them to Kybernata. The
lifecycle contract is in
[Native local interface](native-local-interface.md#frontend-and-headless-lifecycle).

---

## Implementation Notes

The lightweight dependency cut does not remove pure-Go SQLite, provider
HTTP/TLS, trusted tools, or effect journals. It is not a local model or an
embedded-platform qualification: endpoint access, writable state (or explicit
`--ephemeral`), shell availability and OS Unix-socket support still matter.
Cross-compilation is not a claim of measured memory use or successful execution
on an SBC. The build checks `kyl`'s dependency graph so it cannot silently
acquire the full interface (see [Development and build](../reference/development.md)).

---

## Revision History

| Version | Date | Changes |
|---------|------|---------|
| 1 | 2026-12-08 | Initial version |
