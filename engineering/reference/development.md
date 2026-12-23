# Development and build

**Date**: 2026-12-03

## Development shell

`flake.nix` pins nixpkgs to `b7c2ada94fe99c15b0dbcf4d11fd7850b957a436`, matching the inspected Kybernata tooling baseline. The lock selects Go 1.26.5, gofumpt, golangci-lint, GNU make, shellcheck, pre-commit, git-cliff, curl, jq and gh (the last three are for release scripts). The development shell includes a C compiler for the Go race detector; the application build separately uses `CGO_ENABLED=0`. Linux and macOS shell definitions are provided; a definition is not runtime validation on that platform.

## Make targets and build outputs

- `make fmt`: format Go source.
- `make check`: formatting, shellcheck, explicit golangci lint set, unit/contract tests and cgo-free build.
- `make race`: Go race detector; sets `CGO_ENABLED=1` and needs the compiler from the development shell.
- `make update-vendor-hash`: rewrite the flake's `vendorHash` after `go.mod` or `go.sum` change (needed for `nix build .#ky`).
- Flake outputs: `packages.<system>.{default,ky,kyl}` build both binaries with `buildGoModule` (`nix build .#ky`; `nix run .#kyl` runs `kyl`), stamped `dev` with a fixed date and the flake revision (`-dirty` for a dirty tree). `overlays.default` adds `ky` and `kyl` to a package set.
- `ky version` / `kyl version`: print the build identity line; `make build` and `make cross-compile` stamp it from git, with a `-dirty` commit suffix for a dirty tree.
- `make hooks`: install pre-commit and conventional commit-message hooks locally.
- `make changelog`: derive an ignored candidate changelog at `.amp/dist/CHANGELOG.md` using git-cliff; no release is published.
- `make cross-compile`: build `ky` and `kyl` for linux/amd64 and darwin/arm64 into `.amp/dist` (override with `DIST=`), running the `kyl` dependency guard for each target.
- `make release-notes TAG=vX.Y.Z`: write the release body for that tag to `.amp/dist/RELEASE_NOTES.md`.

## Continuous integration

CI uses SHA-pinned checkout and Nix installer actions with read-only repository permissions (`release.yml` alone holds `contents: write`). The `check` job runs hooks, checks and race detection; `nix-build` builds `.#ky` and runs both binaries with `--version`; `cross-compile` runs `make cross-compile`. The separate `release.yml` workflow publishes releases (see [Releases](releases.md)); `ci.yml` has no publishing job. Before the first commit, untracked files must be added to Git's index for Nix's Git-source filter to see them (`git add -N .` is sufficient during development). The first upstream CI run still requires an authorized push.

## Orb setup

`.agents/setup` warms the pinned shell/modules, installs local hooks and adds an idempotent repository-scoped login-shell hook. It requires an existing Nix flakes installation and performs no model calls, authentication or service launches. Run it twice to check the warm path. It does not change global Go tools or install direnv; `.envrc` is optional. Setup becomes available to future project orbs only after delivery/configuration selects this repository and these files.

## Tooling provenance and licenses

The hygiene follows `kybernata/kybernata` tooling commit `f2e823cef0c346dc3be711b1970db900a307712a` (Beau Simensen), including the Nix pin, explicit lint set, hook layout, commit-message check and git-cliff configuration. This was inspected as an implementation reference, not fetched as an up-to-date product contract. The check scripts and git-cliff configuration were adapted from that repository's Toolsmith-derived tooling. The original Toolsmith MIT notice is preserved in [third-party/toolsmith.LICENSE](../../docs/third-party/toolsmith.LICENSE) for that reused material. ky as a whole is separately licensed under the root [MIT License](../../LICENSE).
