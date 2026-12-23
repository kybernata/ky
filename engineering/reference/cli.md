# ky and kyl CLI

**Date**: 2026-12-23

---

## Synopsis

```text
ky  [flags]
kyl [flags] [--headless] [--plain]
ky  version | --version
ky  debug-recent-errors [--store DIR] [--session ID] [--limit N] [--context N]
ky  cleanup-runtime --directory <absolute-dir> [--after <next>]
ky  retained-history --store <absolute-dir> [--conversation <id>] [--summaries]
ky  mcp status [server] | mcp login <server> | mcp logout <server>
ky  paths --json
```

`ky` runs the full terminal interface. `kyl` runs the inline transcript, or the
native API alone with `--headless`. Both binaries accept every flag and
subcommand on this page; `--headless` and `--plain` exist only in `kyl`. A
branded application built on the same assembly takes the same flags under its
own name and environment prefix (see
[Application composition](../specs/application-composition.md)).

---

## Global Options

Flags take one or two dashes. An explicit flag wins over its environment
variable, which wins over the configuration files, which win over the embedded
defaults (see [Configuration](../specs/configuration.md)).

| Option | Description | Default |
|--------|-------------|---------|
| `--provider` | Provider key in `models.yaml`; empty selects a direct connection | `$KY_PROVIDER`, then configuration |
| `--model` | Model ID, such as a gateway alias; never drops the selected provider | `$KY_MODEL`, then configuration |
| `--base-url` | OpenAI-compatible API prefix, for example `https://host/v1` | `$KY_BASE_URL`, then configuration |
| `--key-env` | Name of the API-key environment variable; empty permits keyless local inference | `key_env` setting, `KY_API_KEY` in the embedded defaults |
| `--max-output` | Provider `max_tokens`; zero uses the provider default | `0` |
| `--messaging-port` | Optional generic messaging Unix socket; empty keeps native Ky peers | `$KY_MESSAGING_PORT`, then configuration |
| `--system-prompt` | System template asset name | `system_prompt` setting, `prompts/system.md` |
| `--context-window` | The selected model's context window in tokens; zero means unknown, so automatic sizing is unavailable | `0` |
| `--auto-compact` | Compact older model input automatically when a context window is known; `false` also disables the estimated input-budget check, and manual compaction stays available | `true` |
| `--compact-reserve` | Reply headroom in tokens; zero reserves 20% of a known window, at least `--max-output` | `0` |
| `--compact-recent` | Recent input target in estimated tokens; zero targets 25% of a known window, otherwise 20,000 estimated tokens | `0` |
| `--compact-output` | Summary response `max_tokens`; zero uses 8,192, reduced to 10% of a smaller known window | `0` |
| `--store` | History directory | `$XDG_STATE_HOME/ky`, or `~/.local/state/ky` |
| `--ephemeral` | Keep history and receipts only in memory | `false` |
| `--resume` | Reopen a saved conversation by ID; does not submit | none |
| `--list` | List saved conversations as JSON; no model call | `false` |
| `--history` | Print a saved conversation's records as JSON; no model call | none |
| `--list-models` | List configured provider/model definitions as JSON; offline, no history store | `false` |
| `--print-models-example` | Print a commented `models.yaml` starting catalog and exit; offline | `false` |
| `--explain-config` | Print the redacted effective file configuration with its provenance; offline, no history store | `false` |
| `--terminal-status` | Emit OSC 7501 program status on foreground terminal output; `false` disables it. Never emitted headless or to redirected output | `true` |
| `--herdr` | Legacy Herdr switch; presence is automatic inside Herdr, and `false` disables the bundled plugin | `true` |
| `--headless` | `kyl` only: serve the native API without reading stdin or opening a terminal | `false` |
| `--plain` | `kyl` only: disable inline color and animated progress | `false` |
| `--help`, `-h` | Print usage and exit | - |

`--max-output 0`, `--key-env ''` and `--messaging-port ''` are explicit
overrides, not "unset". A CLI size override applies to the launch only; an
in-session model switch does not reapply it (see
[ADR-0003](../decisions/0003-re-derive-budgets-on-switch-keep-cli-overrides-launch-scoped.md)).
The compaction controls are described in [Compaction](../specs/compaction.md).

---

## Commands

### `version`

Prints one line, `<name> <version> (commit <commit> <date>)`, without opening
history, configuration or a terminal. `--version` as the only argument does the
same. Extra arguments are an error. How the version is stamped is in
[Development and build](development.md).

**Usage**:

```sh
ky version
```

---

### `debug-recent-errors`

Exports the newest error records of an existing history store as one JSON
document on stdout, read-only and offline. The export rules are in
[Provider diagnostics](../specs/provider-diagnostics.md).

**Usage**:

```sh
ky debug-recent-errors [--store DIR] [--session ID] [--limit N] [--context N]
```

**Options**:

| Option | Description | Default |
|--------|-------------|---------|
| `--store` | Existing history directory, opened read-only | the application's default store |
| `--session` | Restrict to one conversation ID | all conversations |
| `--limit` | Maximum error records, newest first (not distinct incidents) | `10` |
| `--context` | Records before and after each error, plus input and attempt evidence | `2` |

**Examples**:

```sh
umask 077
ky debug-recent-errors > recent-errors.json
ky debug-recent-errors --store /path/to/history --session CONVERSATION_ID --limit 5 --context 2 > recent-errors.json
```

---

### `cleanup-runtime`

Removes provably dead discovery entries from a native discovery directory,
offline. The rules are in
[Native local interface](../specs/native-local-interface.md#discovery-and-qualification).

**Usage**:

```sh
ky cleanup-runtime --directory <absolute-dir> [--after <next>]
```

**Options**:

| Option | Description | Default |
|--------|-------------|---------|
| `--directory` | Absolute native discovery directory; never created | required |
| `--after` | Opaque `next` value from an earlier capped pass | none |

---

### `retained-history`

Reads saved conversation metadata and original records from an existing store,
read-only, before any configuration or owner startup. The protocols are in
[Retained history](../specs/retained-history.md).

**Usage**:

```sh
ky retained-history --store <absolute-dir> [--conversation <id>] [--summaries]
```

**Options**:

| Option | Description | Default |
|--------|-------------|---------|
| `--store` | Absolute existing history directory; never created or migrated | required |
| `--conversation` | Native conversation ID; omitted lists saved metadata | none |
| `--summaries` | Read qualified conversation targets as JSON from stdin and return discovery summaries | `false` |

---

### `mcp status`, `mcp login`, `mcp logout`

Manage the OAuth credentials of configured remote MCP servers. `status` is
offline JSON Lines. `login` prints a private browser URL; the callback runs on
the Ky host. Reopen or restart after a login. The lifecycle is in
[MCP OAuth](../specs/mcp-oauth.md).

**Usage**:

```sh
ky mcp status [server]
ky mcp login <server>
ky mcp logout <server>
```

---

### `paths`

Prints the application's self-description (configuration, state and version)
as one JSON document, offline and without side effects. `--json` is required.
The document is described in
[Application registry](../specs/application-registry.md#self-description-before-the-first-run).

**Usage**:

```sh
ky paths --json
```

---

## Environment Variables

The `KY_` prefix is the uppercase application name; a branded application such
as Xy reads `XY_…` instead.

| Variable | Description | Default | Equivalent Option |
|----------|-------------|---------|-------------------|
| `KY_PROVIDER` | Provider key, when nonempty | none | `--provider` |
| `KY_BASE_URL` | API prefix, including `/v1` when applicable; ky appends `/chat/completions` | none | `--base-url` |
| `KY_MODEL` | Model ID | none | `--model` |
| `KY_MESSAGING_PORT` | Generic messaging Unix socket | none | `--messaging-port` |
| `KY_API_KEY` | API key, read because the embedded defaults set `key_env: KY_API_KEY` | none | `--key-env` names another variable |
| `XDG_CONFIG_HOME` | Root of the user configuration tree (`ky/config.yaml`, `ky/config.d/`, assets) | `~/.config` | none |
| `XDG_STATE_HOME` | Root of the default history store and the application registry | `~/.local/state` | `--store` |
| `XDG_DATA_HOME` | Root of the MCP OAuth credential store (`ky/mcp-auth/`) | `~/.local/share` | none |
| `XDG_RUNTIME_DIR` | Native discovery directory root (`ky/`) | `$TMPDIR/ky-UID` | none |
| `NO_COLOR`, `TERM=dumb` | Disable color and animation in `kyl` | none | `--plain` |
| `HERDR_ENV`, `HERDR_BIN_PATH`, `HERDR_SOCKET_PATH`, `HERDR_PANE_ID` | Select the inherited Herdr pane for agent presence | none | `--herdr=false` disables |

ky does not load `.env` files, and the repository's `.envrc` only activates the
development shell; it loads no credentials. Do not put credentials on the
command line or in tracked files. No key is saved in history. Environment
variables are inherited by tools running as the operator's account: this is
trusted local execution, not secret isolation from the `bash` tool.

---

## Exit Codes

| Code | Meaning |
|------|---------|
| `0` | Success, including `--help` and an orderly stop on SIGINT, SIGTERM or SIGHUP |
| `1` | Any error, including invalid flags, configuration errors and a failed headless start |

---

## See Also

- [Configuration](../specs/configuration.md)
- [Provider-owned models and budgets](../specs/provider-models.md)
- [Terminal frontends](../specs/terminal-frontends.md)
- [Development and build](development.md)

---

## Notes

The one provider protocol is OpenAI-compatible streaming Chat Completions. HTTPS
uses normal system certificate verification: install a private CA in the
system trust store rather than disabling verification. There is no automatic
provider or account fallback.
