# Configuration merge and application precedence

`config.Load` resolves `config.default.yaml` from non-user tiers, then reads the
application's user `config.d/*.yaml` in lexical filename order, and finally
`config.yaml`. The main file wins regardless of fragment names. Only direct
`.yaml` children are read, not `.yml`, nested directories, installed fragments or
project files. The resolver creates no files/directories. A selected broken or
unreadable file/directory is an error, not permission to fall back.

For existing common and arbitrary private settings, each top-level value still
replaces the corresponding earlier value, rather than deep-merging it. An empty
file changes nothing. YAML must contain one top-level mapping with unique keys;
top-level YAML merge keys are not supported. Invalid selected files report their
source rather than falling back. Null is not an empty string or zero for common
settings or budget sizes, but a null where a mapping belongs
(`model_budgets: ~`, `Roc: ~`) declares the empty mapping there, exactly as
`models.yaml` does.

## Integration configuration foundation

Only `mcp.servers`, `extensions` and `skills.sources` compose by named entry.
Distinct IDs accumulate. Within one entry, explicit fields replace earlier
fields, and omitted fields inherit. `connection`, `hooks`, `options` and every
list replace **as units**; a new connection must be complete. Global
`mcp.enabled`/`skills.enabled` overlay independently of their registries.
An empty registry contributes nothing; it does not clear inherited definitions.
`skills.disabled: []` clears that list, while `options: {}` clears those options.
Null, aliases, merge keys, non-string keys and unknown fields are rejected in
the new typed sections. Private top-level sections retain their previous
contract; values inside extension `options` belong to their owner and may
include owner-defined nulls.

The implementation adopts the issue's **proposed default-enabled policy**:
`mcp.enabled`, `skills.enabled` and each configured server/extension/source
default to true **after composition**, never overwriting explicit false.
An entry's false retains its definition. A global false suppresses its subsystem
without rewriting the entries. No default skill paths or registrations exist.
Active entries require a connection (server/extension) or nonblank path (skill
source); disabled entries may be override-only placeholders. Removing a fragment
can therefore reveal a dangling active override as an attributable error.

This configuration service itself never launches, authenticates or contacts
anything. The shared runtime consumes its startup/reopen snapshot for
[standalone MCP tools](../README.md#local-mcp-tools); offline inspection
does not activate them. Skills and executable hooks are separate consumers,
not protocol work performed by configuration loading. No watcher, installer,
secret store or project executable discovery is added.

```yaml
# ~/.config/ky/config.d/search.yaml (or the application's own namespace)
mcp:
  servers:
    search:
      connection:
        transport: stdio
        command: /opt/search/bin/server
        args: []
        env:
          API_KEY: {from_env: SEARCH_API_KEY}
skills:
  sources:
    research: {path: /opt/search/skills}
```

A main-file `mcp: {servers: {search: {enabled: false}}}` keeps that connection
but disables the entry. A second fragment defining another server retains both.
Connections discriminate local `stdio` processes from `streamable_http` endpoints
with `url` and explicit `auth: {type: none}` or
`auth: {type: bearer, token: {from_env: VARIABLE}}`. Each variant rejects the
other's fields; executable extensions require stdio. A connection still replaces
atomically, including all authentication fields, with the same contributor chain.
Both the overlay schema and composed schema validate these complete variants.
URLs require absolute HTTP(S) without userinfo/fragment; nonsecret queries remain
supported. Effective inspection conservatively redacts the URL and never resolves
environment references. Native `auth.type: oauth` requires an atomic registration
record (`type: dynamic`, or issuer-bound `type: preregistered` with `client_id`),
and an exact `redirect_uri`: the loopback example is
`http://127.0.0.1:<port>/<path>`; opt-in HTTPS callbacks are documented in
[MCP OAuth](mcp-oauth.md#headless-and-remote-browser-arrangements).
OAuth endpoints require HTTPS except loopback HTTP. Credentials remain outside
configuration; loading and explaining OAuth never logs in, refreshes or contacts
an endpoint. See [MCP OAuth](mcp-oauth.md) for the shared operator lifecycle and
private-file boundary. These definitions are included in both schema views.
See [remote tools](../README.md#remote-streamable-http-tools) for tested protocol
versions, transport security, cancellation and no-replay boundaries.
The old flat/alias spellings
are not interpreted as registrations (arbitrary private top-level keys remain valid).
`env` entries contain exactly one string `value` (including an explicit empty
string) or nonempty `from_env`. Loading never reads those environment variables
and does no shell interpolation. Missing executables, skill directories or
referenced credentials are not offline parsing failures.

`hooks` accepts `subscriptions: [execution.state]` and an `interceptors` mapping
with `input.transform` (`order` integer, optional positive `timeout_ms`, optional
`on_error: reject_submission`). It replaces as a unit. The shared runtime now
implements the [execution.state subscription and input.transform interceptor](executable-extensions.md).
The interceptor defaults to a five-second deadline and `reject_submission`:
failure excludes only the affected submission, records the failure and requires
deliberate new-key submission rather than retry or silent bypass. The deadline
includes waiting for negotiation/write, not only child computation.
Arbitrary extension settings go under `options`.

Paths remain literal in the public snapshot. Future consumers expand `~/` using
the account home, resolve relative skill paths against the saved conversation
workspace, and resolve relative executable paths containing a separator against
the defining connection file's directory. Bare commands use PATH. Embedded
process definitions should use absolute paths or bare commands, since their
origin is not a disk directory. This loader performs none of that runtime work.

`cfg.Integrations()` returns an independent typed snapshot.
`cfg.Contributors("mcp", "servers", "search", "connection")` returns the ordered
origin chain; atomic descendants use the same chain. Entry/registry chains track
explicit contributors; defaulted fields have separate `schema` origins.
`cfg.Explain(writer)` and **`ky --explain-config` / `kyl --explain-config`** print
annotated effective **file** configuration, not CLI/environment overrides.
Origins appear immediately above each entry/field, mixed entries are composed,
and overridden sources are ordered oldest first. Connection attribution covers
its subtree. Private sections, options, arguments, literal environment values,
aliases and `base_url` are conservatively redacted; variable names remain
inspectable. This diagnostic is not a round-trip config export.

Inspection runs before opening a store, initializing compiled extensions or
creating an execution. Help and saved-history paths bypass configuration, so
broken integrations do not prevent history recovery.
[schema.json](../config/schema.json) is the integration editor schema for both
main files and partial drop-ins; [complete.schema.json](../config/complete.schema.json)
reuses its field definitions to check assembled active records. Common/private
settings remain governed by their existing consumers, not a global unknown-key
ban. Runtime validation additionally checks each supplied layer and reports its
filename/key path, including fields later overridden.

## Existing invocation precedence

`cfg.Origin(key)` distinguishes an absent key from an explicitly set empty/zero
value and identifies its source. The application, not this loader, applies flags
and environment. The intended order is explicit flags, supported environment,
user config, then defaults. The application preserves explicit empty flags
(`--key-env ''`, `--messaging-port ''`) and `--max-output 0`. Existing supported
nonempty Ky environment variables retain precedence over file configuration;
the service library itself does not apply them.

**File-configured models default new conversations only.** Resume must retain
the saved model unless an explicit CLI/environment override selects another.
Do not use the merged file model to overwrite a saved conversation's selection.
History controls and state paths remain invocation concerns. Model budget defaults
are read from current configuration for each invocation, not saved into a session.
