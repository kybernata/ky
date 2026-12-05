{
  description = "ky: a small foreground coding harness";

  inputs.nixpkgs.url = "github:NixOS/nixpkgs/b7c2ada94fe99c15b0dbcf4d11fd7850b957a436";

  outputs = { self, nixpkgs, ... }:
    let
      systems = [ "x86_64-linux" "aarch64-linux" "x86_64-darwin" "aarch64-darwin" ];

      # 7-character short form, as the Makefile's `git rev-parse --short=7`.
      commit =
        if self ? rev then builtins.substring 0 7 self.rev
        else self.dirtyShortRev or "unknown";

      mkKy = pkgs: pkgs.buildGoModule {
        pname = "ky";
        # A flake sees revs, never tags, so a source build is an untagged
        # build and stamps main.version=dev. This only names the store path.
        version = self.shortRev or self.dirtyShortRev or "dev";
        src = ./.;
        # Hash of the fixed-output module fetch. contrib/update-vendor-hash
        # rewrites this line; keep it on one line in this exact form.
        vendorHash = "sha256-FbqZas9wBpzo40F1mhwS0dMq+ppRWn+QBaLaA+RXYKo=";
        subPackages = [ "cmd/ky" "cmd/kyl" ];
        # scripts/publish_unstable_test.go runs git against local repositories.
        nativeCheckInputs = [ pkgs.git ];
        env.CGO_ENABLED = 0;

        ldflags = [
          "-s" "-w"
          "-X main.version=dev"
          "-X main.commit=${commit}"
          # A fixed epoch keeps the build reproducible; commit carries the
          # provenance a date would supply.
          "-X main.date=1970-01-01T00:00:00Z"
        ];

        # The default check phase tests only subPackages; ky's tests live in
        # the other packages, so run them all. HOME points at a scratch
        # directory, and the one real loopback listener is skipped because
        # sandboxes (notably Darwin's) may refuse to bind a socket.
        checkPhase = ''
          runHook preCheck
          export HOME=$TMPDIR
          export KY_SKIP_LOOPBACK=1
          go test ./...
          runHook postCheck
        '';

        doInstallCheck = true;
        installCheckPhase = ''
          runHook preInstallCheck
          for b in ky kyl; do
            want="$b dev (commit ${commit} 1970-01-01T00:00:00Z)"
            for arg in version --version; do
              # Capture first: a pipe into head/grep can SIGPIPE the binary.
              v=$($out/bin/$b $arg)
              [[ $v == "$want" ]] \
                || { echo "$b $arg printed '$v', want '$want'" >&2; exit 1; }
            done
          done
          runHook postInstallCheck
        '';

        meta = {
          description = "ky, a small foreground coding harness: full TUI (ky) and lean (kyl) executables";
          mainProgram = "ky";
        };
      };

      # `//` (not overrideAttrs) keeps the same store path: this nixpkgs puts
      # mainProgram into the derivation env, so overrideAttrs would rebuild.
      mkKyl = ky: ky // { meta = ky.meta // { mainProgram = "kyl"; }; };
    in {
      devShells = nixpkgs.lib.genAttrs systems (system:
        let pkgs = nixpkgs.legacyPackages.${system};
        in {
          default = pkgs.mkShell {
            packages = [ pkgs.go pkgs.gnumake pkgs.gofumpt
              pkgs.golangci-lint pkgs.shellcheck pkgs.pre-commit pkgs.git-cliff
              # curl, jq and gh: release and publishing scripts.
              pkgs.curl pkgs.jq pkgs.gh ];
          };
        });

      # One derivation under three names; kyl differs only in mainProgram, so
      # `nix run .#kyl` runs kyl.
      packages = nixpkgs.lib.genAttrs systems (system:
        let ky = mkKy nixpkgs.legacyPackages.${system};
        in { default = ky; inherit ky; kyl = mkKyl ky; });

      overlays.default = final: prev:
        let ky = mkKy final;
        in { inherit ky; kyl = mkKyl ky; };
    };
}
