# ky

A small standalone foreground coding harness. Early local PoC: pre-1.0 releases are available, but this is not a complete Kybernata integration. [The vision](engineering/product/vision.md) lists the selected defaults and what ky does not do.

## Install

Released binaries (`ky` and `kyl`) are built for Linux amd64 and macOS arm64. With Nix:

```sh
nix profile install github:kybernata/ky/stable
```

`stable` names the latest release. To pin a release, use its `bin-` tag:

```sh
nix profile install github:kybernata/ky/bin-vX.Y.Z
```

For the latest `main` build instead of a release, use `github:kybernata/ky/unstable` (built daily on a schedule, plus manual runs; not a release, and only the newest 10 builds stay downloadable, so pin `stable` or a `bin-` tag when you need a pin to last). [Tooling](engineering/reference/releases.md#unstable-track) has the details.

Or with the installer, which verifies both binaries against the release's `SHA256SUMS` and installs them to `~/.local/bin` (set `KY_INSTALL_DIR` to change it, and `KY_VERSION=vX.Y.Z` to pin a release):

```sh
curl -fsSL https://github.com/kybernata/ky/releases/latest/download/ky-install.sh | sh
```

On any other platform, build from source: the Develop section below, or Go 1.26 or newer with `go build -o .amp/bin/ ./cmd/ky ./cmd/kyl` (without `-o`, Go discards the output of a multi-package build; `.amp/` is ignored). [Tooling](engineering/reference/releases.md) describes how releases are made.

## Develop

Install Nix with flakes enabled, then:

```sh
nix develop
make hooks
make check
make race
```

`.envrc` offers the same shell through direnv. [Development and build](engineering/reference/development.md) documents pins, hooks, CI and attribution. `make build` produces `.amp/bin/ky` (the unchanged full TUI) and `.amp/bin/kyl` (inline/headless, without Bubble Tea or other Charm packages). `ky version` and `kyl version` (or `--version`, as the only argument) print one line, `<name> <version> (commit <commit> <date>)`, without opening history, configuration or a terminal; extra arguments are an error. A plain `make build` stamps `dev` unless HEAD is described by a `vX.Y.Z` tag. Go 1.26 or newer can also build `./cmd/ky` or `./cmd/kyl` directly; Nix is development convenience, not a runtime dependency. The build checks the lightweight command's dependency graph so it cannot silently acquire the full interface.

## Run

Set `KY_BASE_URL` to the intended API prefix (including `/v1` when applicable), `KY_MODEL` to the gateway model ID and `KY_API_KEY` in your shell or secret manager. Do not put credentials on the command line or in tracked files. ky does not load `.env` automatically. Another credential variable can be selected with `--key-env LITELLM_API_KEY`; `--key-env ''` is available for a deliberately keyless local server. No key is saved in history.

Optional `$XDG_CONFIG_HOME/ky/config.yaml` (normally `~/.config/ky/config.yaml` on Linux) and `config.d/*.yaml` fragments can hold the same settings, MCP servers, executable extensions and Agent Skills sources; see [Configuration keys](engineering/reference/configuration.md). `ky --explain-config` shows the effective file values offline.

Start `ky` (full terminal interface) or `kyl` (inline transcript; `kyl --headless` for a native owner with no terminal) from the directory you want the agent to work in. Tools run with your OS-account access: **this is not a sandbox or a workspace permission boundary**. [Run ky against an office LiteLLM gateway](docs/getting-started/office-litellm.md) walks through a first run, and the [CLI reference](engineering/reference/cli.md) lists every flag and subcommand.

## Documentation

- [User documentation](docs/): getting started and how-to guides, such as [connecting MCP servers](docs/guides/connect-mcp-servers.md), [adding Agent Skills](docs/guides/add-agent-skills.md) and [showing ky in the Herdr sidebar](docs/guides/show-ky-in-herdr.md).
- [Engineering documentation](engineering/): decisions, architecture, specs and reference. Start with the [architecture overview](engineering/architecture/overview.md).
- Terminal use, keys, history and resume: [Terminal frontends](engineering/specs/terminal-frontends.md).
- Model selection and the F7 switch: [Model selection and switching](engineering/specs/model-selection.md); catalogs and budgets: [Provider-owned models and budgets](engineering/specs/provider-models.md).
- Compaction: [Compaction](engineering/specs/compaction.md).
- Native integration (local socket, v1 controls, v2 messaging): [Native local interface](engineering/specs/native-local-interface.md) and [Native messages v2](engineering/specs/native-messages-v2.md).
- Branded applications and public packages: [Application composition](engineering/specs/application-composition.md) and the [reference Xy client](examples/xy/main.go).
- Releases and platform support: [Releases](engineering/reference/releases.md).

## License

ky is licensed under the [MIT License](LICENSE), copyright 2026 Beau Simensen. The existing [Toolsmith notice](docs/third-party/toolsmith.LICENSE) is retained for reused tooling.
