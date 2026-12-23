# Provider diagnostics

**Date**: 2026-12-08

**Status**: implemented

---

## Overview

Ky shows a bounded, scrubbed form of provider HTTP errors, retains metadata for
each provider attempt in history, and can export recent error records with their
neighboring evidence through the offline `debug-recent-errors` command. None of
this adds an automatic retry.

**Related Documents**:

- [CLI reference](../reference/cli.md#debug-recent-errors)
- [Compaction](compaction.md): summarization failures and their usage
- [Provider-owned models and budgets](provider-models.md)

---

## Provider HTTP errors

Provider HTTP errors include bounded OpenAI-format `error.message`, `type`,
`code` and `param` strings when available. Ky reads at most 16 KiB plus one
overflow byte, caps each displayed field at 512 escaped bytes, removes known
API/session credentials and exact echoed message text, and filters credential
patterns, URLs and labeled request dumps. Controls are escaped; raw bodies,
headers and nested metadata are not displayed or saved separately. Oversized,
malformed or unrecognized bodies are withheld. Redaction of unfamiliar provider
prose is best effort, not proof that every upstream secret format is
recognizable; review diagnostics before sharing them. Work errors may remain in
ordinary history. No automatic retry is added.

---

## Attempt evidence in history

New work and summary requests retain attempt IDs, timestamps, model, output
setting, request SHA-256, input-source boundary, client/build identity, HTTP
status, selected choice's finish reason, assembled tool count/delta count and
whether `[DONE]` or EOF was seen. HTTP-attempt counts and `usage_fallback` mark
the existing compatibility resend when an endpoint refuses optional accounting;
the request hash describes the last HTTP request. Failed requests also retain
the **last 16 SSE data events**, each capped at 2 KiB (32 KiB total before JSON
encoding), with dropped-frame counts and truncation marked. Known API/session
credentials, credential patterns and URLs are scrubbed best-effort; raw headers
and request bodies are not captured. Successful attempts retain metadata
without frames. Diagnostic storage failures warn on stderr rather than
invalidate an otherwise usable provider answer. Normal effect-journal
requirements remain unchanged.

---

## Exporting recent errors

```sh
umask 077
ky debug-recent-errors > recent-errors.json
# Optional: choose an existing store, conversation, count and neighboring records.
ky debug-recent-errors --store /path/to/history --session CONVERSATION_ID --limit 5 --context 2 > recent-errors.json
```

### Normal Flow

This reads the existing SQLite store with `mode=ro`, without configuration,
extensions, native discovery, inference, session ownership or tool replay. A
missing store is an error, not a new empty database. The default store follows
the application name (including branded applications). JSON goes to stdout; a
sensitive-history warning goes to stderr. Nothing is uploaded.

### Selection

The versioned export selects the newest 10 **error records**, ordered by store
sequence, not session creation time. Run failures/interruption, failed provider
attempts, compaction failures and explicit tool-error outcomes qualify; the
word "error" in successful output does not. One incident can have multiple
error records. Each includes two preceding/following records from that same
conversation, plus the latest preceding same-run prompt, model-input boundary,
run-start, provider request/response, user message and latest message/tool
evidence. `--limit`, `--context` and `--session` narrow or expand this read;
neither is a runtime quota.

### Limits

**Review before sharing:** neighboring history and frame text may contain
private code, tool arguments/results or secrets. The export is not universally
redacted, a complete model input, or wire-exact traffic. Source locators refer
to original history available through `--history`; gaps are explicit. Older
errors remain exportable, but missing historical frames cannot be recovered
retroactively. This adds evidence, not a fix for provider protocol
disagreements or an automatic retry.

---

## Revision History

| Version | Date | Changes |
|---------|------|---------|
| 1 | 2026-12-08 | Initial version |
