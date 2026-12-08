{
  # Generated from contrib/binary-flake.nix.in on main by
  # contrib/promote-stable (stable, bin-vX.Y.Z; once per release) and
  # contrib/publish-unstable (unstable; once per build). Do not edit.
  description = "ky unstable v0.0.0-23-gb1daf6f, prebuilt binaries";

  inputs.nixpkgs.url = "github:NixOS/nixpkgs/b7c2ada94fe99c15b0dbcf4d11fd7850b957a436";

  outputs = { self, nixpkgs }:
    let
      version = "0.0.0-23-gb1daf6f";

      # Each release publishes these binaries and no others, so other
      # systems get no package here. To build from source, use the flake
      # on main or at a release tag instead of this branch.
      assets = {
        x86_64-linux = {
          ky = { name = "ky-linux-amd64"; hash = "sha256-SbetIGLPEkf0ASJBRPhhrjWxIte0brVwZCwOSNn+q2c="; };
          kyl = { name = "kyl-linux-amd64"; hash = "sha256-fo9BadCB/kEgqkMdIRFE6uoiRMX1Bo4AAUWh+waPZY8="; };
        };
        aarch64-darwin = {
          ky = { name = "ky-darwin-arm64"; hash = "sha256-kui9xGSjWm88OSKpff9e/g6CkGHc3jQa7k1WPiB68dQ="; };
          kyl = { name = "kyl-darwin-arm64"; hash = "sha256-2HfNrvZmWZO/Sc4cA+5Pp7PcNmljfB3gD4yhTA/Ujys="; };
        };
      };

      forEachSystem = nixpkgs.lib.genAttrs (builtins.attrNames assets);

      mkKy = system:
        let
          pkgs = nixpkgs.legacyPackages.${system};
          fetch = asset: pkgs.fetchurl {
            url = "https://github.com/kybernata/ky/releases/download/unstable-202612081928-b1daf6f/${asset.name}";
            inherit (asset) hash;
          };
          ky = fetch assets.${system}.ky;
          kyl = fetch assets.${system}.kyl;
        in
        pkgs.stdenvNoCC.mkDerivation {
          pname = "ky";
          inherit version;
          dontUnpack = true;
          installPhase = ''
            runHook preInstall
            install -Dm755 ${ky} "$out/bin/ky"
            install -Dm755 ${kyl} "$out/bin/kyl"
            runHook postInstall
          '';
          meta = {
            description = "A small foreground coding harness (prebuilt)";
            license = nixpkgs.lib.licenses.mit;
            mainProgram = "ky";
            platforms = [ system ];
            sourceProvenance = [ nixpkgs.lib.sourceTypes.binaryNativeCode ];
          };
        };
    in
    {
      # One derivation under three names, so ky and kyl share a store path;
      # kyl differs only in its meta.mainProgram.
      packages = forEachSystem (system:
        let ky = mkKy system;
        in {
          default = ky;
          inherit ky;
          kyl = ky // { meta = ky.meta // { mainProgram = "kyl"; }; };
        });

      overlays.default = final: prev:
        let pkgs = self.packages.${prev.stdenv.hostPlatform.system};
        in { inherit (pkgs) ky kyl; };
    };
}
