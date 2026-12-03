{
  # Generated from contrib/binary-flake.nix.in on main by
  # contrib/promote-stable, once per release (stable, bin-vX.Y.Z). Do not edit.
  description = "ky v0.0.0, prebuilt binaries";

  inputs.nixpkgs.url = "github:NixOS/nixpkgs/b7c2ada94fe99c15b0dbcf4d11fd7850b957a436";

  outputs = { self, nixpkgs }:
    let
      version = "0.0.0";

      # Each release publishes these binaries and no others, so other
      # systems get no package here. To build from source, use the flake
      # on main or at a release tag instead of this branch.
      assets = {
        x86_64-linux = {
          ky = { name = "ky-linux-amd64"; hash = "sha256-XBBbjRoDxriZ9BKgtoafFdmgRHN2JOJ5vDkqUNI7YGs="; };
          kyl = { name = "kyl-linux-amd64"; hash = "sha256-9dokplgtKxhVh+2imwTLAQagu5CtJ+7xXnPY7cIpdsg="; };
        };
        aarch64-darwin = {
          ky = { name = "ky-darwin-arm64"; hash = "sha256-1jdlDdd7CzH5N2DuGF/whv0LhrsGmskBHAivbRs2MH8="; };
          kyl = { name = "kyl-darwin-arm64"; hash = "sha256-yUD4pIPh2koVzlIrFt9abTC9gSUBGz4U9gZW7ytGNIk="; };
        };
      };

      forEachSystem = nixpkgs.lib.genAttrs (builtins.attrNames assets);

      mkKy = system:
        let
          pkgs = nixpkgs.legacyPackages.${system};
          fetch = asset: pkgs.fetchurl {
            url = "https://github.com/kybernata/ky/releases/download/v0.0.0/${asset.name}";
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
