# Compaction, raw history and prepared input

Compaction is local context maintenance, not a native delivery command or a new
work run. `GET` history continues to return original append-only records. State
adds `compaction: {status, estimated_tokens, context_window, last_usage?, auto_disabled?, error?, id?}`;
`last_usage` is the accounting the endpoint reported for the most recent work
request, absent when it reports none. A reopened process restores it from the
durable report; a committed checkpoint ends it, because the figure prices content
that the checkpoint has just replaced, and an applied model switch ends it the
same way, because the figure priced a pair that no longer serves. `active` and `run_id` still describe work, not idle summarization. No native
manual-compaction write endpoint is added. The TUI's F6 uses the engine directly;
existing interrupt cancels pending/active maintenance as well as work.
`auto_disabled` reflects the invocation's automatic-compaction setting; manual
compaction remains available. The TUI hides passive idle status when automatic
compaction is disabled or the context window is unknown, but retains maintenance
progress, results and errors.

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
  process price its first request from measurement instead of from the ceiling. Optional `completion_tokens_details.reasoning_tokens`
  retains the provider's reported reasoning count, not an inferred count. Bounded
  `provider_response` diagnostics retain usage even when generation fails; missing
  usage remains unknown. `provider_request` also records requested `max_tokens`.
- `compaction`: version 1, ID/previous ID, inclusive `covered_through`,
  `first_retained` message locator, source `snapshot`, summary, reason, model,
  credential-free endpoint identity, timestamp, summarizer prompt/hash, work
  prompt hash and optional aggregate provider usage. Original sequence values
  are store-scoped and can have gaps. Only a complete, shrinking checkpoint is
  appended; partial/canceled/failed generation does not replace the prior view.

Provider errors during summarization identify the 1-based failed fragment, requested output
allowance and available usage, without installing partial text. The default
summary allowance is 8,192 tokens (at most 10% of a smaller known window).
Per-model settings apply to the effective model on each invocation; they do not
change saved conversation identity, receipts or the no-replay resume contract.

Model input uses current instructions, one labeled historical summary, retained
messages and exact runtime recovery evidence for omitted uncertain effects.
Complete tool batches stay together, including synthetic unknown-result repair.
Recovery correlation remains run plus tool-call ID. Native references, opaque
requests/bindings and recorded backend evidence come from original journals,
not lossy summary prose. A sending tool's completion does not establish delivery.
Inspection, reply resolution, deduplication and command receipts continue to use
the original records. Compaction performs no send, replay or target change.

`read_history({sequence?, offset?, limit?})` is local to the current conversation
in both messaging backends. Defaults are sequence/offset zero and 8,192 bytes;
limit is 1..65,536 bytes. The result contains one original record's `sequence`,
`run_id`, `kind`, `data_fragment`, byte `offset`, and `next_sequence`/`next_offset`.
Follow that cursor until `done: true`. A page can finish a UTF-8 rune up to three
bytes beyond the requested limit. Reassemble fragments by their offsets to
recover exact JSON; no other conversation can be selected through this tool.
These are response page bounds, not history-retention or execution quotas.

Maintenance and work share one serialized owner. Arrivals during summarization
remain admitted without blocking on the network request; eligible
`next_model_boundary` input catches up before the next prepared work request.
`after_current_run` still refers only to a real work run. A new message during
idle maintenance has no fictitious run barrier. Canceling idle maintenance does
not wake held input. A fresh deliberate message retains its existing wake
semantics, and unsent TUI drafts remain local.

Intentional resume creates a fresh execution without inference or tool replay,
then uses the persisted summary on deliberate continuation with current
instructions. Unsupported/corrupt checkpoints leave raw history accessible but
fail affected inference with an attributable diagnostic, rather than guessing a
cutoff. Older binaries ignore these additive records and can send all raw
messages again. The CLI's known-window/estimation controls and failure behavior
are described in the README. Configuration/asset loading, tokenizer accuracy,
real-model summary quality and arbitrary cross-provider reasoning compatibility
are not established by the deterministic compaction tests.

