{
  # Generated from contrib/binary-flake.nix.in on main by
  # contrib/promote-stable (stable, bin-vX.Y.Z; once per release) and
  # contrib/publish-unstable (unstable; once per build). Do not edit.
  description = "ky unstable v0.0.0-9-gd9f5166, prebuilt binaries";

  inputs.nixpkgs.url = "github:NixOS/nixpkgs/b7c2ada94fe99c15b0dbcf4d11fd7850b957a436";

  outputs = { self, nixpkgs }:
    let
      version = "0.0.0-9-gd9f5166";

      # Each release publishes these binaries and no others, so other
      # systems get no package here. To build from source, use the flake
      # on main or at a release tag instead of this branch.
      assets = {
        x86_64-linux = {
          ky = { name = "ky-linux-amd64"; hash = "sha256-V+OCKcPYHMhZ17PgyOUk8uKyu1G19kZKk7EgGFD/m58="; };
          kyl = { name = "kyl-linux-amd64"; hash = "sha256-14YJ7uzWcd3aqK410GA53qgAP20wWz2EFR2Pak9nsS4="; };
        };
        aarch64-darwin = {
          ky = { name = "ky-darwin-arm64"; hash = "sha256-wDBpFwpP0C3JfMyYghohk/xKkrRTGJfuejEPhHp0XZw="; };
          kyl = { name = "kyl-darwin-arm64"; hash = "sha256-LdfpQCDWS5Xln4GfH6RBXsef14Daw7M1G4IlEtUADm8="; };
        };
      };

      forEachSystem = nixpkgs.lib.genAttrs (builtins.attrNames assets);

      mkKy = system:
        let
          pkgs = nixpkgs.legacyPackages.${system};
          fetch = asset: pkgs.fetchurl {
            url = "https://github.com/kybernata/ky/releases/download/unstable-202612032309-d9f5166/${asset.name}";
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
