# Provider-owned models and budgets

**Date**: 2026-12-06

**Status**: implemented

---

## Overview

Optional `models.yaml` uses ordinary **per-file** asset resolution: user, share,
then embedded file. Missing means no definitions; an empty file means an empty
catalog. There is no `models.default.yaml`, entry merge, alias or preset layer.
`config.LoadModels(resolver)` returns typed definitions and file origin;
`Resolve(provider, model)` checks an exact pair and supported connection without
reading keys. Xy can embed its own file and use the loader independently.
A direct connection with no named provider takes its sizes from
[per-model budgets](#per-model-budgets) instead.

**Related Documents**:

- [Model selection and switching](model-selection.md)
- [ADR-0003: Re-derive budgets on switch and keep CLI overrides launch-scoped](../decisions/0003-re-derive-budgets-on-switch-keep-cli-overrides-launch-scoped.md)
- [Public configuration and assets](asset-resolution.md)
- [Configuration merge and application precedence](configuration.md)
- [Public application composition](application-composition.md)
- [Compaction, raw history and prepared input](compaction.md)

---

## Provider-owned models

### Starting catalog example

`--print-models-example` writes a commented starting catalog to stdout. It resolves the
asset name `examples/models.yaml` through the installed and embedded layers only: a
brand's own annotated file outranks Ky's, a share drop-in outranks both, and a file in
someone's configuration tree cannot change what is printed, because the example is
documentation rather than something they configure. Its bytes are never loaded as
definitions, and nothing is installed on anyone's behalf: the catalog above still has
no merge, alias or preset layer, and an example that quietly defined models would be
precisely the fallback this design declines.

### Catalog format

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

### Limits and request defaults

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

### Provider and model resolution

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

### Listing models

`--list-models` returns sorted provider/model pairs with their display names,
protocol, support status, declared limits, request defaults and file origin. The
IDs stay the identifiers; each entry also carries `provider_display_name` and
`model_display_name`, already resolved to the IDs where no label was declared. It does not read credentials,
contact providers, load `config.yaml`, initialize extensions/listeners or create
a history store. Saved history commands bypass model definitions entirely.

### Execution capture

An execution captures connection/model settings through work, tools and summaries.
An owner can switch the pair inside a running execution; the switch applies at
the next model boundary, as described in
[model selection and switching](model-selection.md).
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

## Revision History

| Version | Date | Changes |
| --- | --- | --- |
| 1 | 2026-12-06 | Initial version |
