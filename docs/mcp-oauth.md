# Native MCP OAuth

Full Ky, inline Kyl, headless Kyl and branded full/lean compositions use the same
MCP manager and credential namespace. OAuth is for explicitly configured remote
MCP servers, not inference providers. It uses Go MCP SDK v1.9.0 `auth`/`oauthex`
and `golang.org/x/oauth2`, without a wrapper process or a separate agent loop.

## Configure and deliberately log in

Add a complete connection to your application's `config.d/*.yaml`:

```yaml
mcp:
  servers:
    linear-office:
      connection:
        transport: streamable_http
        url: https://mcp.linear.app/mcp/readonly
        auth:
          type: oauth
          registration:
            type: dynamic
            redirect_uri: http://127.0.0.1:49151/oauth/callback
```

Choose an available local callback port and retain its exact URI. Login binds it
before registration/consent, so a conflicting listener fails without opening a
browser or registering a client. Loopback DCR requests a native client, that exact redirect,
authorization-code/refresh grants and public-client token authentication. A service
may return a client secret and supported `client_secret_post`/`client_secret_basic`;
that issued registration is stored privately, never added to YAML. Client/secret
expiry and the selected auth method survive restarts. No embedded confidential
client secret or hosted client metadata document is required.

An existing public client can instead use `type: preregistered`, `client_id` and
`issuer`, together with its exact registered `redirect_uri`. The discovered
issuer must match exactly, including its trailing slash. Static confidential-client
secrets, device flow, enterprise managed auth and CIMD hosting are not implemented.

```sh
ky mcp status
ky mcp login linear-office
ky mcp logout linear-office
```

Kyl uses identical commands. A branded composition uses its asset name, not the
executable filename, for configuration and credentials. `mcp status [server]` is
offline JSON Lines: configured activation, cached/expired/auth-required/storage
availability, expiry, refresh availability and last-known scopes/evidence. It
does not assert a live connection, read environment bearer values, create a store,
take a credential lock, refresh or contact a server. A damaged record does not
hide neighboring status entries. Requested scopes without a token `scope`
response are explicitly not confirmed grants.

Login/status/logout run before conversation stores, inference route resolution,
Skills discovery, executable hooks, composition extensions and frontends. Login
does discovery, registration, consent and token exchange only: it lists/calls no
MCP tools and creates no conversation. It prints a private authorization URL in
the operator output channel. Open that link in a browser; do not copy it into
chat, logs or a saved conversation. Ky does not automatically open a browser or
read stdin. Ctrl-C/SIGTERM/SIGHUP or caller cancellation closes the callback.

Discovery honors Bearer challenge metadata, path/root protected-resource metadata,
OAuth/OIDC authorization metadata, exact resource/issuer identities and S256 PKCE.
Only absent metadata (404) permits trying the next location; invalid data, TLS
errors and denied metadata never become a synthetic credential-bearing issuer.
The SDK selects the first advertised authorization server; there is no automatic
alternate account/issuer chooser. Login shows its issuer and requested scopes.
Challenge scopes take precedence over resource-supported scopes; previously
granted scopes are retained on deliberate step-up. `offline_access` is added only
when advertised. The callback requires the exact method/host/path, a correlated
state and issuer, rejects duplicate critical fields, and consumes one correlated
code/error. Matching unadvertised `iss` is accepted; advertised `iss` is required.
Unrelated callbacks leave login pending. The browser page acknowledges receipt,
not successful token exchange or durable storage.

## Headless and remote browser arrangements

A headless execution never waits for browser consent. Use a separate operator
process on the **same host, OS account and asset/data namespace** to run login,
then start/reopen the headless execution. The callback listener is on the Ky host,
not automatically the machine displaying your terminal. The loopback lifecycle
fixture exercises an actual HTTP browser callback, including invalid callbacks,
consent denial and cancellation; issuer/token traffic stays in deterministic
fixtures. It does not require or exercise a desktop browser installation.

For a browser on your laptop and Ky on a host reachable through your existing SSH
account, establish the exact callback forward **before** login:

```sh
ssh -N -o ExitOnForwardFailure=yes -L 127.0.0.1:49151:127.0.0.1:49151 your-ky-host
```

Run `ky mcp login linear-office` on that host in another terminal. Open its URL
on the laptop; the selected browser callback travels through the SSH tunnel to
Ky's bound loopback listener. Keep both ends loopback-only. If the local port is
occupied, choose another port and update the registered URI before login; do not
forward publicly or replace the callback with an arbitrary hosted URL. This is
an SSH deployment recipe, not an automated SSH broker or a claim that every host
offers SSH. Actual SSH authentication/forwarding is not covered by the fixture.
A browser running on the Ky host itself needs no forward. No public callback
relay, new account or device-flow service is required.

For a browser on another device without SSH forwarding, explicitly configure a
dedicated HTTPS callback on the Ky host instead:

```yaml
registration:
  type: dynamic
  redirect_uri: https://your-host.example:49152/oauth/callback
  listen_address: 0.0.0.0:49152
  tls_cert_file: /absolute/existing/hostname-chain.pem
  tls_key_file: /absolute/existing/hostname-key.pem
```

The redirect is the browser-visible address; `listen_address` is the local bind.
The wildcard example intentionally accepts connections through LAN and tailnet
interfaces. A high port or tailnet hostname is not access control. Select the
bind appropriate to the operator's intended reachability. HTTPS uses the existing
certificate/key by file reference, with TLS 1.2 or newer. Login verifies that the
pair loads, the leaf certificate is current and matches the redirect hostname,
and the listener binds before DCR; it neither issues certificates nor changes
trust stores, proxies, firewall rules or Tailscale settings. The browser must
trust the certificate chain; do not bypass certificate warnings. Status and
configuration inspection do not open TLS files.

While an explicit HTTPS login is pending, open the redirect's origin with `/`
(for example `https://your-host.example:49152/`) to enter its already-created
authorization request. This exact-host GET-only, query-free entry point sends
a no-store redirect; it does not create another registration or store the
authorization URL. Everyone able to reach this deliberately exposed listener
is trusted to open that pending sign-in surface. Keep its bind within the
operator's intended network boundary. HTTP loopback login keeps its terminal
URL workflow unchanged.

External HTTPS redirects request a `web` client rather than a native loopback
client. The provider must accept that exact redirect and registration type;
general HTTPS support is not proof of a particular provider's DCR policy. The
same exact Host/path/state/issuer/PKCE and cancellation checks apply over TLS.
Changing the configured redirect creates a different credential context; an old
loopback registration is not silently retargeted. Existing HTTP loopback
configuration and saved credential bindings remain unchanged.

## Ordinary operation and recovery

Startup is always noninteractive. Available cached credentials are used and
expired tokens may refresh before their first request. A missing/rejected grant
leaves that server unavailable and reports explicit login/reopen recovery; other
MCP servers, stdio, built-ins, Skills, hooks and conversation work remain usable.
Refresh HTTP work uses the current request's context, not the canceled startup
context; individual credential HTTP operations have a 30-second network timeout,
not a session/tool/model-call budget.

Login followed by ordinary reopen/restart rebuilds the startup tool snapshot.
This is a new execution, not same-execution reconnect or transfer of pending
commands. Retained history and unknown tool outcomes remain; nothing is requeued.
No browser, consent escalation or automatic tool POST retry follows a 401/403,
including insufficient scope and plain permission denial. Refresh before the
first send is distinct from retrying a tool. Invocation-local admission and raw
JSON/SSE schema capture remain in place, including integers above 2^53.

## Credential boundary and lifecycle

Credentials live at `$XDG_DATA_HOME/<asset-name>/mcp-auth/` (default
`~/.local/share/<asset-name>/mcp-auth/`), separate from configuration, conversation
state and exports. Keep data/config/history/export roots separate; do not point
history stores or recursive export jobs at this private credential directory.
History deletion/ephemeral history does not log out. Linux and macOS use an
account-owned 0700 directory, 0600 regular single-link files, no-follow opens,
symlink refusal, synced atomic replacement and interprocess locks. Other source
build platforms report OAuth storage unavailable rather than using insecure
fallbacks; stdio, unauthenticated HTTP and environment bearer routes remain usable.
This is OS-account protection, **not encryption at rest**, a keyring integration
or protection from a malicious process running as the same account. Symlinked
credential roots are refused rather than silently followed.

The complete serialized credential record has a 1 MiB storage-format limit,
including discovery and registration metadata. Writes check that same read bound
before replacing the previous record; oversized login state is an error, not
durable success. For an already damaged/oversized owned private regular record,
run explicit `mcp logout <server>` then `mcp login <server>`. Logout clears only
that selected record with a fresh-generation tombstone, without trusting damaged
revocation metadata; the provider grant may remain. Unsafe permissions, symlinks
or unavailable storage still require filesystem repair, not a bypass.

Keys include asset namespace, server ID and the complete endpoint/auth connection.
Records additionally retain exact discovered resource, issuer, selected client,
registration metadata/auth method/expiry, tokens, scope evidence and generation.
Separate server IDs provide separate Linear workspace contexts. Changing the
endpoint, client, issuer or redirect configuration does not inherit credentials;
old records are not silently retargeted. This does not prove server-side audience
enforcement or revalidate discovery on every ordinary authenticated request.

Registration survives canceled consent; a prior matching grant remains until a
successful replacement. Refresh is serialized across owners and includes the
bound `resource` and client. Rotated tokens must reach disk before a send receives
them; an absent replacement preserves the latest refresh token. A durable
refresh-entry marker prevents another owner from replaying a possibly consumed
refresh after crash, lost response or failed persistence. Only that grant then
requires deliberate login. No refresh token is a normal provider policy: expiry
requires login, not an automatic interactive prompt or hidden credential loop.

Logout writes a new-generation, secret-free tombstone before best-effort remote
revocation. Running owners check generation before later sends/refreshes; login
does not revive their old generation. This does not undo an already admitted or
in-flight request. Only the selected record's refresh/access tokens are submitted
to its advertised revocation endpoint. An accepted revocation request is reported
as such, not independent proof of grant removal. Unsupported/failed revocation
means **removed locally; provider grant may remain**; use the service's connected
application settings. No other contexts, daily sessions or grants are revoked.
Environment-backed bearer logout cannot erase the operator's environment source.

## Evidence and compatibility limits

The local fixture suite covers SDK authorization code/S256, challenge/path/root
and OAuth/OIDC discovery, issuer/resource mismatch, callback rejection/denial/
cancellation, durable DCR reuse, cached restart, rotation without replacement,
concurrent refresh, cross-process lock exclusion, rejected/uncertain refresh,
post-rotation storage failure, permissions/symlinks, logout/revocation and one
POST under 401/403 with exact schemas. Shared assembly checks operator dispatch
before runtime. Existing full/inline/headless, stdio/remote, history, Skills and
hook tests remain part of `make check`/`make race`.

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

Linear's [current documentation](https://linear.app/docs/mcp) describes the
read-only endpoint, consent/team scoping, separate workspace auth contexts and
a refresh window that may renew when refreshed. Those are provider claims, not
additional Ky trial evidence. Consent and account selection belong to the operator;
a pre-existing bearer API key is not native OAuth proof. Do not log authorization
links, codes, state, tokens or session IDs, revoke unrelated grants, or present
fixture revocation as Linear-side evidence.
