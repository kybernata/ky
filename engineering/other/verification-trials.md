# Verification trials

A disposable OpenCode Go / DeepSeek trial separately exercised compaction,
original-history retrieval and inference-free reopen. Three default-allowance
summary samples completed, but summary prose weakened peer attribution in one
sample. A controlled changed-prompt comparison produced a stale answer prefix
with both compacted and full history despite correct current prompt delivery.
Treat prepared-input evidence as evidence of the selected input, not model
adherence; keep original qualified records available for operational decisions.

| Target | Registration / protocol / redirect | Evidence |
| --- | --- | --- |
| Local OAuth fixture | Native DCR; SDK v1.9.0; 2026-07-28 MCP tool fixture; exact IPv4 loopback callback | Deterministic fixture, not a real account/provider |
| Pre-registered public client | Issuer-qualified client ID; same exact loopback callback | Fixture login/exchange without DCR, wrong-issuer rejection; no real provider qualification claimed |
| Linear `/mcp/readonly` | SDK v1.9.0; DCR with an exact external HTTPS callback; MCP 2026-07-28; token-response scope `read` | Observed December 6, 2026: login/exchange, 42 tools, one successful account-specific read through deterministic provider/history continuation, cached reopen and isolated missing-grant recovery |

The December 6, 2026 bounded Linear trial used one replacement test-owned DCR
registration with a fresh authorization request. Linear accepted the exact external
HTTPS redirect and public-client token authentication (`none`). Ky requested a
`web` application type; the registration response omitted `application_type`, so
acceptance is not a response echo of that field. The operator personally selected
the intended existing account/workspace and Read-only consent. Successful exchange
and durable storage reported `read` with `token_response` evidence, not merely
requested scopes or an inference from the endpoint's tool restrictions.

Native discovery exposed 42 tools. One successful deliberate account-specific read
continued through the ordinary Ky tool, deterministic in-process provider and saved
history path; no paid inference was used. An initial scratch-provider selection
error called a different read tool and received an input-validation error. That
failed result and continuation remain in history; the corrected read was a distinct
intent in the same saved conversation, not a replay. The corrected run made one
tool POST and two provider requests; this is **not** a one-POST lifetime claim.
Cached reopen created a fresh idle execution, preserved all 31 records and did not
infer or replay a tool. An isolated empty credential namespace also reopened
noninteractively, reported explicit login/reopen recovery, made zero HTTP requests
and preserved identical history without changing the real grant.

**Live refresh, rotation, expiry and revocation/revoked-grant recovery remain
unobserved.** A refresh token was available, but the access token remained valid;
no forced expiry, token edits, logout/revocation or repeated consent were performed.
The synthetic lifecycle coverage above is separate evidence, not proof of those
Linear behaviors. No mutation tool or provider-side write/team boundary was tested.
The dedicated HTTPS callback closed after login as designed; it is not a permanent
service. The loopback configuration above remains a separate supported example;
this trial used the explicit HTTPS arrangement, not assumed cross-device loopback.
