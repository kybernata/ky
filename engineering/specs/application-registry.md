# Application registry

**Date**: 2026-12-08

**Status**: implemented

---

## Overview

Each Ky-based application records one lasting entry for its namespace, so a
tool can find variants that are not running (for example, to write a
`config.d` fragment). The registry is a documented JSON contract. Consumers
read the files directly and do not import the Ky module.

**Related Documents**:

- [Public application composition](application-composition.md)
- [Public configuration and assets](asset-resolution.md)
- [Configuration merge and application precedence](configuration.md)

---

## Registry location

Find the registry folder from the environment:
`$XDG_STATE_HOME/ky-applications/`, or `~/.local/state/ky-applications/` when
`XDG_STATE_HOME` is empty. This is the same state base as the default history
store, but not a namespace store; `ky-applications` is a reserved namespace
name. Each namespace has one entry, `<name>.json`. Read only `*.json` files;
the lock (`<name>.lock`) and the temporary files (`.<name>.json.tmp-*`) never
end in `.json`, so every `*.json` file is a complete entry. The folder has mode
0700 and entries have mode 0600.

## Data Schema

```json
{
  "schema": 1,
  "application": "xy",
  "config_dir": "/home/u/.config/xy",
  "config_d": "/home/u/.config/xy/config.d",
  "state_dir": "/home/u/.local/state/xy",
  "ky_version": "v0.5.0",
  "capabilities": ["config.d", "mcp.servers", "skills.sources"],
  "binaries": [
    {"path": "/home/u/.local/bin/xy", "frontend": "full"},
    {"path": "/home/u/.local/bin/xyl", "frontend": "lean"}
  ]
}
```

- `schema`: integer contract version, now 1. A new field does not change it; a
  changed meaning or a removed field does. Ignore fields you do not know.
- `application`: the namespace (`Assets.Name`), which is also the file name.
  The full and lean frontends of one application share one entry.
- `config_dir`: the absolute user configuration folder that the asset resolver
  reads for this namespace, including a non-default `ConfigHome`.
- `config_d`: the absolute `config.d` folder that configuration loading reads.
  The folder may not exist yet.
- `state_dir`: the absolute default history folder,
  `$XDG_STATE_HOME/<name>`. A per-run `--store` does not change it.
- `ky_version`: the Ky Go module version from the binary's build information:
  the main module version for Ky, the `github.com/kybernata/ky` dependency
  version for a variant. It is `(devel)` for an unversioned build of Ky itself
  or for a variant that replaces Ky with a local folder, and empty when the
  build information is unavailable.
- `capabilities`: names of the facilities this build supports. Check for each
  name you need; never infer one from `ky_version`. Names in schema 1:
  `config.d` (lexical `config.d/*.yaml` fragments), `mcp.servers`
  (`mcp.servers` configuration) and `skills.sources` (`skills.sources`
  configuration).
- `binaries`: one `{path, frontend}` object for each executable that recorded
  this entry, sorted by `path`. `path` is the invoked executable path made
  absolute, not the resolved symlink target. `frontend` is `full` (`app.Run`)
  or `lean` (`lean.Run`).

## Writing the entry

An application writes its entry on a normal run, after asset resolution and
configuration loading succeed. `--help`, `--list`, `--history`,
`--list-models`, `--print-models-example`, `--explain-config`,
`debug-recent-errors`, `cleanup-runtime`, `retained-history`, `mcp …` and
`paths` never write it. A writer holds the lock, merges its own binary into `binaries`,
drops listed binaries whose path no longer exists, and replaces the file with
a rename. It rewrites the file only when the content changes, so the entry has
no "last seen" time. The other fields come from the most recent writer. A
writer leaves an entry with a higher `schema` unchanged. A registry failure
never stops the application: it prints one diagnostic and continues.

## Trust

Every field is self-reported. Treat an entry as a suggestion, not as an
identity proof or an access grant. An entry can outlive its application; check
that a listed binary still exists before you rely on it.

## Self-description before the first run

A binary can describe itself before it has a registry entry:
`<binary> paths --json` (for example `ky paths --json` or `xyl paths --json`)
prints one JSON document with the same `schema` and fields as the registry
entry, except that one `executable` object (`{path, frontend}`) for the binary
that answered replaces the `binaries` list. The command is offline and
side-effect free: it opens no history store, registry, native discovery
directory, provider or MCP connection. It resolves paths from the asset options
only and does not load configuration, so a broken `config.yaml` changes neither
its output nor its exit status. `--json` is required; it is the only output
format.

## Revision History

| Version | Date | Changes |
| --- | --- | --- |
| 1 | 2026-12-08 | Initial version |
