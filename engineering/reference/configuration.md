# Configuration keys

**Date**: 2026-12-23

---

## Configuration Files

| File | Purpose | Location |
|------|---------|----------|
| `config.default.yaml` | Embedded defaults; an application can ship its own, which replaces the whole file | non-user asset tiers only |
| `config.d/*.yaml` | Operator-owned fragments, read in lexical filename order | `$XDG_CONFIG_HOME/ky/config.d/` (normally `~/.config/ky/config.d/`) |
| `config.yaml` | The main user file; wins over every fragment | `$XDG_CONFIG_HOME/ky/config.yaml` |
| `models.yaml` | Optional provider/model catalog, resolved as one asset file | user, share, then embedded |

A branded application reads its own namespace (`~/.config/<name>/`). How the
files merge is in [Configuration](../specs/configuration.md); the catalog
format is in [Provider-owned models and budgets](../specs/provider-models.md).

**Precedence** (highest to lowest):
1. Command-line flags
2. Supported nonempty environment variables
3. `config.yaml`, then `config.d/*.yaml` fragments
4. Embedded defaults

---

## Configuration Schema

### Top-Level Structure

```yaml
provider: ""
base_url: ""
model: ""
key_env: KY_API_KEY
max_output: 0
messaging_port: ""
system_prompt: prompts/system.md
model_budgets: {}
mcp: {enabled: true, servers: {}}
extensions: {}
skills: {enabled: true, sources: {}, disabled: []}
```

The first seven keys are the embedded defaults. Each top-level value replaces
the earlier one; only `mcp.servers`, `extensions` and `skills.sources` compose
by named entry.

---

## Common settings

| Option | Type | Required | Default | Description |
|--------|------|----------|---------|-------------|
| `provider` | string | no | `""` | Provider key in `models.yaml`; empty selects a direct connection. Defaults new conversations only |
| `base_url` | string | no | `""` | API prefix of a direct connection |
| `model` | string | no | `""` | Model ID. Defaults new conversations only; resume keeps the saved pair |
| `key_env` | string | no | `KY_API_KEY` | Name of the environment variable that holds the API key; the value is never read from the file |
| `max_output` | integer ≥ 0 | no | `0` | Provider `max_tokens`; zero leaves the provider default |
| `messaging_port` | string | no | `""` | Generic messaging Unix socket; see [Messaging port](../specs/messaging-port.md) |
| `system_prompt` | string | no | `prompts/system.md` | System template asset name |
| `model_budgets` | mapping | no | `{}` | Per-model sizes for a direct connection; see [per-model budgets](../specs/provider-models.md#per-model-budgets) |

---

## `mcp`

| Option | Type | Required | Default | Description |
|--------|------|----------|---------|-------------|
| `mcp.enabled` | boolean | no | `true` | `false` disables all MCP activation |
| `mcp.servers.<id>.enabled` | boolean | no | `true` | `false` keeps the definition without starting it |
| `mcp.servers.<id>.connection` | connection | yes, when enabled | none | A complete `stdio` or `streamable_http` connection; replaces as a unit |

**Example**: see [Connect MCP servers](../../docs/guides/connect-mcp-servers.md).
The rules are in [MCP tools](../specs/mcp-tools.md) and [MCP OAuth](../specs/mcp-oauth.md).

---

## `extensions`

| Option | Type | Required | Default | Description |
|--------|------|----------|---------|-------------|
| `extensions.<id>.enabled` | boolean | no | `true` | `false` keeps the definition without starting it |
| `extensions.<id>.connection` | connection | yes, when enabled | none | A `stdio` connection only |
| `extensions.<id>.hooks.subscriptions` | list | no | none | `[execution.state]` |
| `extensions.<id>.hooks.interceptors.input.transform` | mapping | no | none | `order` (integer), `timeout_ms` (positive integer, default 5000), `on_error` (`reject_submission`) |
| `extensions.<id>.options` | mapping | no | none | Passed only to that executable at initialization |

The protocol is in [Executable extensions](../specs/executable-extensions.md).

---

## `skills`

| Option | Type | Required | Default | Description |
|--------|------|----------|---------|-------------|
| `skills.enabled` | boolean | no | `true` | `false` disables skill discovery |
| `skills.sources.<id>.path` | string | yes, when enabled | none | A skill directory or a directory of skill directories |
| `skills.sources.<id>.enabled` | boolean | no | `true` | `false` disables that source |
| `skills.disabled` | list of names | no | `[]` | Skills not to offer; the list replaces as a unit |

**Example**: see [Add Agent Skills](../../docs/guides/add-agent-skills.md).
The rules are in [Agent Skills](../specs/agent-skills.md).

---

## Type Reference

### Custom Types

#### `connection`

**Valid values**:
- `transport: stdio` with `command`, optional `args` and optional `env`.
- `transport: streamable_http` with `url` and `auth` (`{type: none}`,
  `{type: bearer, token: {from_env: VAR}}` or `{type: oauth, registration: …}`).

Each `env` entry holds exactly one of `value` (a literal string) or `from_env`
(an environment variable name).

---

## Environment Variable Mapping

| Config Path | Environment Variable |
|-------------|----------------------|
| `provider` | `KY_PROVIDER` |
| `base_url` | `KY_BASE_URL` |
| `model` | `KY_MODEL` |
| `messaging_port` | `KY_MESSAGING_PORT` |

---

## Validation Rules

- Each file holds one top-level mapping with unique keys; YAML merge keys are
  not supported at the top level.
- `max_output` and every budget size are nonnegative integers.
- The typed `mcp`, `extensions` and `skills` sections reject nulls, aliases,
  merge keys, non-string keys and unknown fields.
- [`config/schema.json`](../../config/schema.json) is the editor schema for main
  files and drop-ins; [`config/complete.schema.json`](../../config/complete.schema.json)
  checks the assembled active records.

---

## See Also

- [CLI reference](cli.md), including `--explain-config`
- [Configuration](../specs/configuration.md)
- [Asset resolution](../specs/asset-resolution.md)
