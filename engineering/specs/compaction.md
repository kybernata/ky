# Compaction, raw history and prepared input

**Date**: 2026-12-07

**Status**: implemented

---

## Overview

Compaction is local context maintenance, not a native delivery command or a new
work run. `GET` history continues to return original append-only records.

**Related Documents**:

- [Native local interface](native-local-interface.md)
- [Adopted v2 message contract](native-messages-v2.md)
- [Model selection and switching](model-selection.md)
- [Provider-owned models and budgets: per-model budgets](provider-models.md#per-model-budgets)
- [Offline retained-history interface](retained-history.md)

---

## State and controls

State adds `compaction: {status, estimated_tokens, context_window, last_usage?, auto_disabled?, error?, id?}`;
`last_usage` is the accounting the endpoint reported for the most recent work
request, absent when it reports none. A reopened process restores it from the
durable report; a committed checkpoint ends it, because the figure prices content
that the checkpoint has just replaced, and an applied
[model switch](model-selection.md) ends it the same way, because the figure
priced a pair that no longer serves. `active` and `run_id` still describe work,
not idle summarization. No native manual-compaction write endpoint is added. The
TUI's F6 uses the engine directly; existing interrupt cancels pending/active
maintenance as well as work.
`auto_disabled` reflects the invocation's automatic-compaction setting; manual
compaction remains available. The TUI hides passive idle status when automatic
compaction is disabled or the context window is unknown, but retains maintenance
progress, results and errors.

## Record kinds

New additive record kinds are:

- `prompt`: rendered instruction `text`, `source` (`builtin` or `application`)
  and SHA-256 `hash`, scoped by the record's run. Current instructions are
  captured once before that run's first work request, not reread between tools.
  Historical prompt records are evidence, never additional system messages.
- `model_input`: prepared `snapshot` sequence, optional `compaction` ID,
  inclusive summarized boundary `after`, and `prompt_hash`. This is preparation,
  not proof of network transmission, provider acknowledgment or task completion.
- `usage`: endpoint-reported `prompt_tokens` and `completion_tokens` for one
  work request, appended after that request's assistant message and absent when
  the endpoint reports nothing. It describes the request that produced it, is
  never re-sent as model input, and is separate from the aggregate usage stored
  inside a `compaction` checkpoint. Optional `view_bytes` is the input ceiling Ky
  had computed for the view that produced the report; it is what lets a reopened
  process price its first request from measurement instead of from the ceiling.
  Optional `completion_tokens_details.reasoning_tokens` retains the provider's
  reported reasoning count, not an inferred count. Bounded `provider_response`
  diagnostics retain usage even when generation fails; missing usage remains
  unknown. `provider_request` also records requested `max_tokens`.
- `compaction`: version 1, ID/previous ID, inclusive `covered_through`,
  `first_retained` message locator, source `snapshot`, summary, reason, model,
  credential-free endpoint identity, timestamp, summarizer prompt/hash, work
  prompt hash and optional aggregate provider usage. Original sequence values
  are store-scoped and can have gaps. Only a complete, shrinking checkpoint is
  appended; partial/canceled/failed generation does not replace the prior view.

## Summarization errors and allowance

Provider errors during summarization identify the 1-based failed fragment, requested output
allowance and available usage, without installing partial text. The default
summary allowance is 8,192 tokens (at most 10% of a smaller known window).
[Per-model settings](provider-models.md#per-model-budgets) apply to the
effective model on each invocation; they do not change saved conversation
identity, receipts or the no-replay resume contract.

## Prepared model input

Model input uses current instructions, one labeled historical summary, retained
messages and exact runtime recovery evidence for omitted uncertain effects.
Complete tool batches stay together, including synthetic unknown-result repair.
Recovery correlation remains run plus tool-call ID. Native references, opaque
requests/bindings and recorded backend evidence come from original journals,
not lossy summary prose. A sending tool's completion does not establish delivery.
Inspection, reply resolution, deduplication and command receipts continue to use
the original records. Compaction performs no send, replay or target change.

## Original history access

`read_history({sequence?, offset?, limit?})` is local to the current conversation
in both messaging backends. Defaults are sequence/offset zero and 8,192 bytes;
limit is 1..65,536 bytes. The result contains one original record's `sequence`,
`run_id`, `kind`, `data_fragment`, byte `offset`, and `next_sequence`/`next_offset`.
Follow that cursor until `done: true`. A page can finish a UTF-8 rune up to three
bytes beyond the requested limit. Reassemble fragments by their offsets to
recover exact JSON; no other conversation can be selected through this tool.
These are response page bounds, not history-retention or execution quotas.

## Scheduling during maintenance

Maintenance and work share one serialized owner. Arrivals during summarization
remain admitted without blocking on the network request; eligible
`next_model_boundary` input catches up before the next prepared work request.
`after_current_run` still refers only to a real work run. A new message during
idle maintenance has no fictitious run barrier. Canceling idle maintenance does
not wake held input. A fresh deliberate message retains its existing wake
semantics, and unsent TUI drafts remain local.

## Resume and compatibility

Intentional resume creates a fresh execution without inference or tool replay,
then uses the persisted summary on deliberate continuation with current
instructions. Unsupported/corrupt checkpoints leave raw history accessible but
fail affected inference with an attributable diagnostic, rather than guessing a
cutoff. Older binaries ignore these additive records and can send all raw
messages again. The CLI's known-window/estimation controls and failure behavior
are described in [Controls and sizing](#controls-and-sizing). Configuration/asset loading,
tokenizer accuracy, real-model summary quality and arbitrary cross-provider
reasoning compatibility are not established by the deterministic compaction
tests.

---

## Controls and sizing

### Manual compaction

**F6** requests manual compaction without submitting or clearing your draft.
During a run it waits for a safe boundary after the complete tool batch; when
idle it only summarizes, without starting a work run. Ctrl+C cancels active work
or pending/active compaction; Ctrl+Q exits. `/compact` remains ordinary message
text, not a hidden command.

### Automatic compaction

Automatic compaction is enabled by default when you supply
`--context-window TOKENS` for the **selected model's actual window**, including
on resume. Ky does not guess gateway aliases or reject an unknown model. With the
default zero window, ordinary inference and F6 still work, but automatic sizing
is unavailable.

| Flag | Default behavior |
| --- | --- |
| `--context-window` | `0`: unknown, no automatic sizing |
| `--auto-compact=false` | Disable automatic compaction and its estimated input-budget check; manual F6 remains available |
| `--compact-reserve` | `0`: reserve 20% of the known window, at least explicit `--max-output` |
| `--compact-recent` | `0`: target 25% of a known window, otherwise 20,000 estimated tokens; complete tool exchanges can exceed the target |
| `--compact-output` | `0`: summary response max_tokens is 8,192, reduced to 10% of a known window when smaller |

The recent-history target is a preference, not a minimum. Ky can retain a
shorter safe suffix rather than keep an oversized older exchange solely to fill
that target. Tool batches and newly submitted input awaiting its first work
request remain protected. A smaller reserve/recent target can be selected for
the intended model rather than treating these defaults as provider facts.

For a direct connection without a named provider, `model_budgets` in user
configuration supplies defaults for these sizes and work `max_output` using the
exact selected model ID (including gateway aliases such as `Aboleth`); see
[per-model budgets](provider-models.md#per-model-budgets). Explicit flags,
including zero, win. Resume selects the saved model's current budget unless
CLI/environment selects another model. Budgets are request settings, not
execution quotas or provider-limit discovery.

### The context figure

The footer is the only place a size is printed, before the model and provider,
whether or not anything is compacting. While an attempt is queued or running,
the status row simply reports `Compacting`, in place of the run's own phase
(`Preparing`, `Writing`, `Calling` and friends) if a work run happens to be
waiting on it. The state field's wire values stay lowercase; only the display is
cased.

That number names its source. When the endpoint reports token accounting for the
work request (ky asks for it with `stream_options.include_usage`), the footer
shows `≈N` real tokens, e.g. `≈12.3k` — the input size of the request that
produced it, not of the one about to be sent. When it reports nothing, the
footer shows `≤N`, because UTF-8 bytes plus message/tool overhead is counted one
byte per token and a token is never shorter than a byte. Endpoints that refuse
`stream_options` are asked once and then left alone for the rest of the process.

Automatic maintenance is triggered by that same reported figure where it exists:
the number the endpoint stated carries the base, and only content admitted since
that report is estimated, at the densest bytes-per-token ratio any of its
reports has shown. A view nothing has priced yet — the first request of a
process, the one immediately after a checkpoint commits, or anything from an
endpoint that reports no accounting — is still gated by the byte ceiling, so the
conservative rule is the fallback rather than the answer. The reserve, not the
ceiling, is what absorbs a mispriced increment.

Both figures survive closing and reopening a conversation: Ky reads the stored
reports back and recomputes the ceiling for the current view, so the footer says
something before you send anything and the first request after a reopen is
priced by measurement rather than by the ceiling. A committed checkpoint ends
the printed measurement, which prices content that has just been summarized
away, so the footer falls back to the freshly recomputed ceiling until the next
report returns the measured one. Neither figure is a guarantee against overflow,
and neither is a session total: reported accounting is stored per request as a
`usage` history record if you want to add the costs up later.

### Summaries and original records

Compaction saves a rolling summary of an older prefix and retains recent
messages verbatim. Later compactions incorporate the preceding summary and newly
covered records rather than stacking summaries into model input. Original
messages, tool outputs, receipts, journals and earlier summaries are not deleted
or rewritten. Summary notices are copyable and show original-record boundaries.
Each maintenance outcome in history is one dim line that discloses its detail
when opened — a failed attempt reveals the recorded error, a successful one its
full summary ID and stored text. Summaries can omit details, especially after
repeated compaction: use original history to recover them.

Tool calls and their result batches stay paired. Missing results and structured
outcome gaps remain uncertain; runtime-derived recovery notes retain original
run/call identity and native/opaque request references independently of summary
prose. A completed sending tool can still have uncertain admission. Compaction
never resends a message, replays an interrupted tool, retargets a command or
turns a tool result into task success. Opaque port responses stay inspectable
without guessing their semantics.

### Summarization and failure

Summarization uses the explicitly selected provider/model, adds model usage and
cannot execute tools. Large historical prefixes are summarized through ordered
fragments without silently dropping their middle. A failed, canceled, empty or
non-shrinking summary leaves the previous view intact. Failures do not loop
automatically on the same source. If estimated input still cannot fit, only that
inference is held; history and drafts remain available. A very large protected
new input, instruction set or unresolved-effect set may need operator
adjustment. There is no automatic retry of a failed work-provider request and no
conversation lifetime, turn or tool budget.

A provider failure during summarization names its fragment and requested
`max_tokens`, plus reported input/output and reasoning tokens when available.
Missing usage is marked unavailable, not zero; `finish_reason="length"` does not
alone distinguish an output cap from a context limit. Failed-attempt usage is
also retained in provider diagnostics, separately from the last work-request
usage shown in the context meter.

### Instructions across resume

Resume reuses the latest valid saved summary without a model call. Deliberate
continuation captures current instructions once for the run, stable across tool
continuations; old prompt snapshots remain evidence, not additional system
instructions. Application assembly loads current prompt assets and optional
company context; compaction consumes the captured composition and does not run
the composer for idle maintenance. Changed composition is marked "Instructions
changed for this run" without displaying private context. Saved mode retains
prompt/summary provenance; ephemeral mode keeps it only in memory. An older Ky
binary ignores compaction records and may send all raw messages again; backward
readability does not preserve the compacted model view.

---

## Revision History

| Version | Date | Changes |
| --- | --- | --- |
| 1 | 2026-12-07 | Initial version |
