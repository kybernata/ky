# Public configuration and assets

Independent Go applications can import `github.com/kybernata/ky/asset`, `/assets`
and `/config` without importing the runtime, TUI or any `internal` package. These
are initial public APIs in Ky's existing module; pin a tested Ky revision.

These services can be used without launching an agent or calling a model.
The public [`app` boundary](application.md) now assembles the existing runtime/TUI,
applies this configuration in Ky's executable, and integrates per-run prompt
composition, provenance, private tools and change notices. It is a foreground
application entry point, not a public engine/store or headless control SDK.

## Assemble Xy defaults

Embed an application-owned directory containing any private assets. Pass a
filesystem rooted at that directory (use `fs.Sub` if needed):

```go
import (
    "embed"

    "github.com/kybernata/ky/asset"
    "github.com/kybernata/ky/assets"
    "github.com/kybernata/ky/config"
)

//go:embed config.default.yaml prompts company
var private embed.FS

func load() (*asset.Resolver, *config.Config, error) {
    resolver, err := asset.New(asset.Options{
        Name: "xy",
        Embedded: []asset.Layer{
            {Name: "xy", FS: private},
            {Name: "ky", FS: assets.FS},
        },
    })
    if err != nil {
        return nil, nil, err
    }
    settings, err := config.Load(resolver)
    return resolver, settings, err
}
```

An Xy `config.default.yaml` can contain:

```yaml
base_url: ""
model: ""
key_env: XY_API_KEY
max_output: 0
messaging_port: ""
system_prompt: prompts/system.md
company:
  policy: company/policy.md
```

The application can decode common settings with `cfg.Settings()` and its private
sections with `cfg.Decode(&applicationSettings)`. Unknown sections are retained;
Common scalar settings require strings, except `max_output`, a nonnegative integer;
`model_budgets` is a mapping described below.
Configuration names a credential variable; the service never reads its value.
An Xy application inheriting Ky's default file also inherits `KY_API_KEY`; provide
an Xy default file to select another variable.

## Per-file asset resolution

`resolver.Read("company/policy.md")` selects the first available file:

1. `$XDG_CONFIG_HOME/xy/company/policy.md`, falling back to
   `~/.config/xy/company/policy.md` on Linux when XDG configuration is unset.
2. Optional `Options.ShareDir`, an explicitly supplied installed asset root such
   as `/usr/share/xy/assets`. No executable-prefix guessing is performed.
3. The first embedded layer containing that file, in constructor order.

`Options.ConfigHome` overrides the config-home root, not the namespace directory.
Both explicit roots must be absolute. Other operating systems use
`os.UserConfigDir`. Namespaces are explicit single path components, not mutable
globals or derived from executable names. Xy never implicitly reads Ky's user or
share directories. Disk symlinks use ordinary filesystem semantics; the resolver
is not a sandbox or an access grant.

Every successful read returns `Asset{Bytes, Source, Path}`. Sources are `user`,
`share` or `embedded:<layer name>`. Names must be slash-relative paths without
`.`/`..` components or backslashes. Private filenames need no registration.
Only missing files fall through. Other read errors stop resolution and identify
the origin; malformed selected content is the consumer's error to report, not a
reason to silently switch sources. Nothing is installed or written on startup.

Overrides replace a **whole file**, not an entire tree. A private prompt can
override Ky's prompt while unrelated Ky defaults remain available. This also
means a private `config.default.yaml` replaces the entire public default file;
include the common defaults you intend to retain. `ReadDefault` bypasses user
files; `ReadOverride` reads only the user tree and reports an absent file with
`found == false` and no error. These enable other asset-consuming services too.

## Configuration merge and application precedence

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

### Integration configuration foundation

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

### Existing invocation precedence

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

**An in-session switch updates the saved pair.** The TUI's F7 sheet is the
local switch surface; a headless owner's channel is the native
`POST /v2/model` endpoint described in [native.md](native.md#optional-native-model-selection).
The sheet lists catalog entries with the same fields `--list-models`
reports — display names beside the exact IDs, declared limits, request defaults,
support status and file origin — and filters across them as the owner types.
On the direct route its final row accepts a free-text model ID aimed at the
launch-resolved base URL and key environment, submitted through the same
selection path as a catalog row, so it inherits identical offline validation
and refusal; it is never confused with a catalog entry because the sheet says
so on the row. With no catalog configured the sheet states that rather than
inventing a list, and a catalog route offers no direct-ID row at all. The
selection resolves offline through the same asset layers as launch —
credentials are checked by
name, never spent — and a switch admitted while a run is engaged applies at the
next model boundary, never mid-run, so `run_start` and summary evidence keep
naming the pair that actually served each run. Application commits the new pair
and a `model_switch` journal record atomically; a pending admission is journaled
as intent, and closing the execution drops it unapplied. The offline rules are
launch resolution minus the command line: the selected definition's `max_output`
and compaction budgets re-derive (direct route: `model_budgets`), CLI overrides
are launch-scoped and not reapplied, and `--auto-compact` persists as an owner
preference. Over-limit `max_output`/`compact_output` refuses the switch rather
than clamping, and no fallback runs in any case. The v1/v2 state carries a
`pending_switch` pair while one is queued. There is deliberately no inline
(`kyl`) switch surface: inline lines remain verbatim human input and no
inline keys are spare, so switching a headless owner goes through the native
endpoint — the same offline validation, boundary application and
`model_switch` evidence, with `native_command` attribution on the records.

## Provider-owned models

Optional `models.yaml` uses ordinary **per-file** asset resolution: user, share,
then embedded file. Missing means no definitions; an empty file means an empty
catalog. There is no `models.default.yaml`, entry merge, alias or preset layer.
`config.LoadModels(resolver)` returns typed definitions and file origin;
`Resolve(provider, model)` checks an exact pair and supported connection without
reading keys. Xy can embed its own file and use the loader independently.

`--print-models-example` writes a commented starting catalog to stdout. It resolves the
asset name `examples/models.yaml` through the installed and embedded layers only: a
brand's own annotated file outranks Ky's, a share drop-in outranks both, and a file in
someone's configuration tree cannot change what is printed, because the example is
documentation rather than something they configure. Its bytes are never loaded as
definitions, and nothing is installed on anyone's behalf: the catalog above still has
no merge, alias or preset layer, and an example that quietly defined models would be
precisely the fallback this design declines.

```yaml
version: 1
providers:
  acme-openai:
    api: openai-chat-completions
    base_url: https://your-litellm.example/v1
    auth: {type: api_key, env: LITELLM_API_KEY}
    display_name: ACME Gateway
    models:
      Aboleth:
        display_name: Aboleth 1M
        limits: {context_window: 1048576, max_output: 131072}
        defaults: {compact_output: 8192}
      Roc:
        limits: {context_window: 1048576, max_output: 131072}
        defaults: {compact_output: 8192}
      Wyvern:
        limits: {context_window: 262144, max_output: 32768}
        defaults: {compact_output: 8192}
```

The host is illustrative; limits above come from the supplied Pi definitions,
not independent backend verification. Set the default pair in `config.yaml`:

```yaml
provider: acme-openai
model: Aboleth
```

Model keys are exact wire IDs, including slashes. API type and authentication
are independent of model identity. `display_name` on a provider or a model is a
label for listings and the TUI footer; it never replaces the key, which stays the
exact wire ID and the lookup name. An omitted or empty label resolves to the key,
so every definition carries a printable name. Currently only `openai-chat-completions`
with `api_key`/`env` or explicit `auth: {type: none}` is implemented. Unsupported
API/auth definitions can be listed, but selecting one fails without inference or
fallback. The schema does not import arbitrary Pi capabilities or options.
Only mapping, string and integer values are accepted, without YAML merge keys
or aliases. Unknown fields, duplicates, negative sizes and null scalars are
errors. A null where a mapping belongs, as in `Aboleth: ~`, `limits: ~` or
`defaults: ~`, declares the empty mapping there, so `Aboleth: ~` is the
shortest model entry: the exact ID alone, with its capacity left unknown.

`limits.context_window` feeds existing automatic sizing; omitted/zero is unknown.
`limits.max_output` is declared capacity, not a chosen `max_tokens` or reply
reserve. Ordinary `max_output` and resolved summary allowances above a known
output capacity are errors, not silently clamped. Set a smaller request default
or flag if needed. Work output zero continues to omit `max_tokens`; it does not
prove a server default fits. Existing reserve/recent policy is unchanged.

`defaults` accepts `max_output`, `compact_reserve`, `compact_recent` and
`compact_output`. CLI flags, including explicit zero, win; then model defaults;
then common ordinary `max_output` and engine compaction defaults. Named models
never inherit unqualified `model_budgets` by alias coincidence. Capacity
is metadata, not exact token counting or a conversation/tool-use quota.

Resolve provider and model separately: CLI, then nonempty `KY_PROVIDER`/`KY_MODEL`
(`XY_…` for Xy), then saved pair on resume, or file defaults for new conversations.
`--model Roc` never drops a provider. Named connection settings outrank ambient
direct-connection base/key settings; explicit `--base-url`/`--key-env` still
override them.
`--provider ''` explicitly selects direct routing: a connection described by base
URL and model ID alone. That saved empty provider stays direct on the next resume even
if file defaults name a provider.
A credential source that is named but unset is an error before the first request
when a definition or the CLI named it. When only a configuration file named it, the
direct route states that it is sending without a key and proceeds, which is how a
local endpoint or an unused packaged default stays workable. Missing definitions are
errors. No route, account, credential or billing fallback occurs in any case. A
direct connection whose endpoint and model match exactly one definition says so once at
startup and inherits nothing: the entry's limits, request defaults and credential
source stay behind its name, because naming it is an operator act rather than a
resemblance. The sentence is suppressed whenever the match is ambiguous, absent or not
usable on its own.

`--list-models` returns sorted provider/model pairs with their display names,
protocol, support status, declared limits, request defaults and file origin. The
IDs stay the identifiers; each entry also carries `provider_display_name` and
`model_display_name`, already resolved to the IDs where no label was declared. It does not read credentials,
contact providers, load `config.yaml`, initialize extensions/listeners or create
a history store. Saved history commands bypass model definitions entirely.

An execution captures connection/model settings through work, tools and summaries.
The next invocation reads current definitions, including intentional endpoint or
credential-source edits, without endpoint reconfirmation. The saved pair is
authoritative metadata, persisted under execution ownership with no raw-history
rewrite. Existing run/request/summary records add non-secret provider/API evidence.
Historical Chat reasoning is not translated: this establishes routing, not universal
cross-model/provider replay compatibility. Native Messages/Responses/Codex and
subscription login/refresh remain future work.

## Per-model budgets

For a direct connection with no named provider, `Settings.ModelBudgets` maps exact
provider model IDs to `config.ModelBudget`.
For a gateway, use the public alias Ky sends, not the upstream weight name.
In `~/.config/ky/config.yaml` (or the branded application's own namespace):

```yaml
model_budgets:
  Aboleth:
    context_window: 0 # Unknown until the serving configuration is confirmed.
    compact_output: 8192
  Roc:
    compact_output: 4096
```

Available fields are `context_window`, `max_output`, `compact_reserve`,
`compact_recent` and `compact_output`, all nonnegative integers. The application
selects a budget **after** resolving the actual model, including saved-model
selection on resume and explicit CLI/environment overrides. Explicit CLI flags
win, including zero. `max_output` falls back to the common setting only when
absent from the selected budget; explicit zero leaves the provider default.
Other omitted/zero sizes retain their existing automatic/default behavior:
unknown context window, 20% reserve, 25% recent target, and summary output 8,192
reduced to 10% of a smaller known window. Unknown windows retain the 20,000-token
recent target. The user `model_budgets` mapping replaces the entire default
mapping under the existing shallow merge contract, so `model_budgets: ~` clears
it. Invalid types, negative sizes and misspelled budget names are errors. A null
in a mapping position, the table itself or one entry as `Aboleth: ~`, declares the
empty mapping instead, as in `models.yaml`; a null scalar size stays an error.
Effective combinations must satisfy the existing compaction validation
(reserve/recent/output smaller than a known window).

These settings constrain individual requests and context maintenance, not tool
use, conversation lifetime or account spend. They are operator-supplied settings,
not discovered or verified backend capacity. Ky does not query provider metadata
or change gateway configuration.

### Publishing LiteLLM limits

LiteLLM can expose useful metadata when the deployment's `model_info` describes
the actual serving configuration. Add these fields to the existing model entry,
preserving its existing `litellm_params` and credentials:

```yaml
model_list:
  - model_name: Aboleth
    # Keep your existing litellm_params here unchanged.
    model_info:
      max_input_tokens: 131072 # EXAMPLE ONLY: replace with a verified input limit.
      max_output_tokens: 16384 # EXAMPLE ONLY: replace with a verified output limit.
```

Do not copy these example numbers as Qwen or Aboleth's limits. An input ceiling
is not necessarily a combined context window; input, reasoning and visible output
may share a separate total ceiling. Metadata alone does not reconfigure the
upstream server or prove that the limit is enforced. All deployments behind an
alias need consistent, honest metadata; group aggregation can hide narrower
deployments or routing differences.

Ordinary `/v1/models` limit enrichment was added in upstream
[PR #30272](https://github.com/BerriAI/litellm/pull/30272) (merged June 17, 2026).
The current [listing implementation](https://github.com/BerriAI/litellm/blob/main/litellm/proxy/utils.py)
publishes `max_input_tokens` and `max_output_tokens` when known. Verify the running
gateway version includes that behavior: setting YAML metadata does not guarantee
an older release will return those fields. Recheck `/v1/models` with the ordinary
client key after the operator's normal configuration rollout. No admin credential
is needed by the client when the catalog itself exposes the limits. The richer
`/model/info` endpoint is permission-dependent; do not grant broad administrative
access just for discovery. Codex's `client_version` catalog is a separate response
format, not a generic discovery switch Ky should impersonate.

## Prompt rendering belongs to the consumer

`assets.FS` includes `prompts/system.md`, a Go `text/template` using `AppName` and
`Directory`. Use `Option("missingkey=error")` and supply the intended conversation
directory, not the launch directory on resume. The resolver returns bytes; it
does not render templates, interpolate environment variables, or execute code.
An application may use the same service for non-template files.

The application integration resolves/renders current prompt assets at the
start of each work run, keeping the text fixed through tool continuations and
refreshing on the next run, including after resume. Reopening history performs no
inference. Old prompt captures remain evidence rather than extra system messages.
The [`app` contract](application.md) carries rendered text and source/path metadata
into append-only prompt captures; the asset resolver itself still only reads bytes.
