# Development hygiene

`flake.nix` pins nixpkgs to `b7c2ada94fe99c15b0dbcf4d11fd7850b957a436`, matching the inspected Kybernata tooling baseline. The lock selects Go 1.26.5, gofumpt, golangci-lint, GNU make, shellcheck, pre-commit, git-cliff, curl, jq and gh (the last three are for release scripts). The development shell includes a C compiler for the Go race detector; the application build separately uses `CGO_ENABLED=0`. Linux and macOS shell definitions are provided; a definition is not runtime validation on that platform.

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

CI uses SHA-pinned checkout and Nix installer actions with read-only repository permissions (`release.yml` alone holds `contents: write`). The `check` job runs hooks, checks and race detection; `nix-build` builds `.#ky` and runs both binaries with `--version`; `cross-compile` runs `make cross-compile`. The separate `release.yml` workflow publishes releases (see [Releases](#releases)); `ci.yml` has no publishing job. Before the first commit, untracked files must be added to Git's index for Nix's Git-source filter to see them (`git add -N .` is sufficient during development). The first upstream CI run still requires an authorized push.

`.agents/setup` warms the pinned shell/modules, installs local hooks and adds an idempotent repository-scoped login-shell hook. It requires an existing Nix flakes installation and performs no model calls, authentication or service launches. Run it twice to check the warm path. It does not change global Go tools or install direnv; `.envrc` is optional. Setup becomes available to future project orbs only after delivery/configuration selects this repository and these files.

The hygiene follows `kybernata/kybernata` tooling commit `f2e823cef0c346dc3be711b1970db900a307712a` (Beau Simensen), including the Nix pin, explicit lint set, hook layout, commit-message check and git-cliff configuration. This was inspected as an implementation reference, not fetched as an up-to-date product contract. The check scripts and git-cliff configuration were adapted from that repository's Toolsmith-derived tooling. The original Toolsmith MIT notice is preserved in [third-party/toolsmith.LICENSE](third-party/toolsmith.LICENSE) for that reused material. ky as a whole is separately licensed under the root [MIT License](../LICENSE).

## Releases

A release is a `vX.Y.Z` tag on GitHub, a GitHub Release with its assets, and then a binary-only nix flake for that release (the [stable track](#stable-track)).

1. A maintainer runs `contrib/release vX.Y.Z` (or `--major`, `--minor`, `--patch`, which bump the newest release tag). The first release must name its tag: `contrib/release v0.0.0`. The script refuses a dirty tree, an existing tag, and a tree with no commits since the latest release. It also refuses a branch that is behind or diverged from its origin counterpart, and deletes the local tag if either push fails. It runs `make check` and `make race`, writes the git-cliff notes for the tag to `.amp/dist/RELEASE_NOTES.md`, creates an annotated tag whose message is those notes, and pushes the branch and then the tag.
2. The tag push starts `.github/workflows/release.yml`. Its trigger is the exact pattern `v[0-9]+.[0-9]+.[0-9]+`, so `bin-v*` tags and `unstable-*` tags never start it. It runs `pre-commit run --all-files`, `make check`, `make race`, `make cross-compile`, copies `scripts/install.sh` to `ky-install.sh`, writes `CHANGELOG.md` and the release notes, writes `SHA256SUMS` over the four binaries, and runs `gh release create --verify-tag` with the assets named one by one: `ky-linux-amd64`, `kyl-linux-amd64`, `ky-darwin-arm64`, `kyl-darwin-arm64`, `ky-install.sh`, `SHA256SUMS`, `CHANGELOG.md`. The installer is not listed in `SHA256SUMS`. The workflow never pushes a branch or tag.
3. For a release from `main`, `contrib/release` then runs `contrib/promote-stable --wait 1800 vX.Y.Z` on the maintainer's machine. It polls until the assets download, then proceeds as in the stable track. A release from another branch does not move `stable`; run `contrib/promote-stable --tag-only vX.Y.Z` to give it a `bin-` tag alone. If the wait runs out or is interrupted, nothing is pushed; run `contrib/promote-stable vX.Y.Z` once the release has finished.

The version stamp comes from `git describe` over tags matching `vX.Y.Z` only; `bin-v*` tags and tags with a suffix are invisible to it and to git-cliff.

Dry runs, which push nothing:

- `make cross-compile VERSION=v0.0.0` builds the four binaries into `.amp/dist` with a chosen version stamp.
- `make release-notes TAG=vX.Y.Z` writes the notes for a tag that does not exist yet.
- `contrib/promote-stable --dry-run vX.Y.Z` does everything but push, for a tag that is already released.
- `contrib/promote-stable --dry-run --assets-dir .amp/dist vX.Y.Z` tests the binary flake before any release exists. Put the four binaries and a `SHA256SUMS` (as the workflow writes it: `cd .amp/dist && sha256sum ky-darwin-arm64 ky-linux-amd64 kyl-darwin-arm64 kyl-linux-amd64 > SHA256SUMS`) in the directory. It skips the origin, tag and `stable` checks, reads the nixpkgs pin from HEAD's `flake.lock`, renders and builds the flake, checks that `ky` and `kyl` each report `vX.Y.Z`, and prints the rendered flake's directory. It is valid only with `--dry-run`.

The project-specific names (`ky`, `kyl`, `kybernata/ky`, the asset names) are kept in a few variables at the top of `contrib/release`, `contrib/promote-stable` and `contrib/lib/binary-flake.sh`, and in `contrib/binary-flake.nix.in`, so the files can be reused.

## Stable track

`contrib/promote-stable` gives a published release a nix flake that installs the release binaries and compiles nothing. A release tag's own flake builds from source: a flake that fetches a binary must carry that binary's hash, the binaries exist only after the workflow builds them from the pushed tag, and each binary embeds its commit. So the binary flake is a generated commit beside the release: `flake.nix` (rendered from `contrib/binary-flake.nix.in`), its `flake.lock` and a README.

The script downloads `SHA256SUMS` and all four binaries from `https://github.com/kybernata/ky/releases/download/vX.Y.Z`, checks each binary against `SHA256SUMS`, renders the flake with the hashes and the nixpkgs revision locked in the release's `flake.lock`, builds it, and checks that `ky` and `kyl` each print `vX.Y.Z` as their identity line. Then it pushes atomically, in one `git push --atomic`:

- the tag `bin-vX.Y.Z`, always, on the generated commit; and
- the branch `stable`, as a child of its previous tip, so it is always a fast-forward and the script never forces.

The forge is taken from the origin URL: `github.com` is GitHub, and a `gitlab.*`, `*.gitlab.*` or `gitlab-*` host is GitLab. Any other host (for example an ssh alias) stops the script, unless `KY_FORGE=github|gitlab` is set, with `KY_FORGE_HOST` and `KY_REPO_PATH` to replace an aliased host or path. It refuses a tag that is not on `origin/main`, a tag not newer than the version `stable` names, and a `bin-` tag that already exists. `--tag-only` writes only the `bin-` tag (and reuses `stable`'s tip when that already installs the release). CI never pushes `stable` or `bin-v*`.

Packages are `packages.<system>.{default,ky,kyl}` for `x86_64-linux` and `aarch64-darwin`, one derivation under three names (so one store path; `kyl` has its own `meta.mainProgram`), and `overlays.default`. Other systems get no package from this flake and must build from source.

```sh
nix profile install github:kybernata/ky/stable          # the latest release
nix profile install github:kybernata/ky/bin-vX.Y.Z     # one release
```

## Unstable track

The unstable track installs prebuilt binaries of `main` without waiting for a release:

```sh
nix profile install github:kybernata/ky/unstable
nix profile upgrade --all    # or name the profile entry
```

`.github/workflows/unstable.yml` runs `contrib/publish-unstable` daily (05:17 UTC) and on demand, only on `main`. The script resolves HEAD and fetches `origin/unstable`. When that branch's `SOURCE` file already records HEAD, it prints `Unchanged since <release>` and stops, so a day without commits builds nothing. Otherwise it runs `make check`, `make race` and `make cross-compile`, writes `SHA256SUMS`, and creates a GitHub prerelease named `unstable-<yyyymmddHHMM>-<sha7>` (UTC) with `gh release create --prerelease --latest=false --target <sha>`. The prerelease holds the four binaries and `SHA256SUMS`. The script then downloads and checks every asset anonymously, renders `contrib/binary-flake.nix.in`, builds the flake, and pushes a commit to `unstable` as a child of its previous tip, so the push is always a fast-forward and the script never forces. If that push fails, the script deletes the prerelease it just created. After a good push it deletes the `unstable-` prereleases beyond the newest 10 (`KY_UNSTABLE_KEEP`), together with their tags. A failed prune only prints a warning. It never touches releases that are not prereleases, or other tags.

The version stamp is `git describe --tags --match 'v[0-9]*.[0-9]*.[0-9]*' --exclude 'v*[!0-9.]*'`, for example `v0.0.0-3-gabc1234` (`dev` before the first release tag); both binaries print it as their identity line. When `main` is exactly at a release tag, the stamp equals that tag (`v0.0.0`) and the unstable binaries differ from the release only in the commit field. The `unstable` branch holds `flake.nix`, `flake.lock`, `README.md` and `SOURCE`. `SOURCE` has three lines: `ky <full sha>`, `version <stamp>` and `release <tag>`. The change gate reads the `ky` line. A branch without `SOURCE` is an error, not a branch to overwrite.

The unstable track is not a release. The prerelease is never Latest, so `releases/latest` and the installer stay on the stable track. There is no `v` tag and no changelog, and the `unstable-` prefix keeps these tags out of `git describe`, git-cliff and `release.yml`. Only the newest 10 builds stay downloadable: an older `unstable` flake no longer installs. To keep a pin working, pin `stable` or a `bin-vX.Y.Z` tag.

Manual runs:

- `contrib/release --unstable` runs `gh workflow run unstable.yml --ref main`, and `contrib/release --force-unstable` adds `-f force=true` to build even when `unstable` has HEAD. It tags and pushes nothing, warns when local `main` is ahead of `origin/main` (CI builds `origin/main`), and prints the Actions URL.
- `gh workflow run unstable.yml --ref main [-f force=true]`, or the Actions tab, Unstable, Run workflow (with the `force` box).
- `contrib/publish-unstable --dry-run [--force]` runs outside CI. It builds into `.amp/dist`, uses `file://` asset URLs (each asset is added to the nix store first, so `fetchurl` resolves), builds the rendered flake, checks that `ky` and `kyl` report the stamp, and copies the flake to `.amp/dist/unstable-flake`. It creates, pushes and prunes nothing. Outside a dry run the script refuses to run unless `GITHUB_ACTIONS=true`, `GITHUB_REF` is `refs/heads/$KY_DEFAULT_BRANCH`, `GH_TOKEN` is set and the tracked tree is clean.

GitHub disables scheduled workflows in a repository that has had no activity for 60 days. When that happens, the daily build stops silently: re-enable the workflow in the Actions tab. `workflow_dispatch` runs are not affected.

The names (`ky`, `unstable`, `unstable-`, `kybernata/ky`, `.amp/dist`) are variables at the top of `contrib/publish-unstable`; it shares `contrib/lib/binary-flake.sh` and the flake template with `contrib/promote-stable`. `scripts/publish_unstable_test.go` covers the change gate with local bare repositories and fake tools, and binds no socket.

## Repository setup

A maintainer sets these up on GitHub once, before the first release. They are settings, not files, so nothing in the repository enforces them.

- The repository must stay public. The generated flake fetches the release assets anonymously, so a private repository breaks `nix profile install` for everyone but its collaborators.
- Settings, Actions, General, Workflow permissions: `release.yml` and `unstable.yml` declare `permissions: contents: write` themselves, which is enough when the setting allows it. If the first release fails to create the GitHub Release with a permission error, set the default to read and write permissions.
- Rulesets:
  - `stable` branch: block force pushes and block deletion. Do not restrict updates: `contrib/promote-stable` pushes to it with an ordinary fast-forward.
  - `v*` tags: block updates and deletion, so a published release tag never moves.
  - `bin-v*` tags: block updates and deletion, for the same reason.
  - `unstable` branch: block force pushes and block deletion, and nothing else. The workflow pushes with `GITHUB_TOKEN`, which must still be able to fast-forward the branch, so do not restrict updates, require a pull request or require status checks.
  - `unstable-*` tags must stay unprotected: the unstable track deletes old ones with `gh release delete --cleanup-tag`.
  - Do not add a ruleset that blocks tag creation for the maintainer who runs `contrib/release`, or that requires a pull request on `stable`.
