{
  # Generated from contrib/binary-flake.nix.in on main by
  # contrib/promote-stable (stable, bin-vX.Y.Z; once per release) and
  # contrib/publish-unstable (unstable; once per build). Do not edit.
  description = "ky unstable v0.0.0-17-g7a6a9bf, prebuilt binaries";

  inputs.nixpkgs.url = "github:NixOS/nixpkgs/b7c2ada94fe99c15b0dbcf4d11fd7850b957a436";

  outputs = { self, nixpkgs }:
    let
      version = "0.0.0-17-g7a6a9bf";

      # Each release publishes these binaries and no others, so other
      # systems get no package here. To build from source, use the flake
      # on main or at a release tag instead of this branch.
      assets = {
        x86_64-linux = {
          ky = { name = "ky-linux-amd64"; hash = "sha256-Dsrzx77RiFla2jX3h2kLwLVNNTyi7r9ChwJcLf0SK0c="; };
          kyl = { name = "kyl-linux-amd64"; hash = "sha256-s4d2lmtndNzSddSUoftUuNPLCEItNEs537Js49WwGpI="; };
        };
        aarch64-darwin = {
          ky = { name = "ky-darwin-arm64"; hash = "sha256-CJia4LBstFtCxX8I8UZ4HmTbuZu3Z4j3nKIbnhW5RaE="; };
          kyl = { name = "kyl-darwin-arm64"; hash = "sha256-rw/RmTW5dnS/BYhApMJcemraeWfhAlrZFwrsrB71zRM="; };
        };
      };

      forEachSystem = nixpkgs.lib.genAttrs (builtins.attrNames assets);

      mkKy = system:
        let
          pkgs = nixpkgs.legacyPackages.${system};
          fetch = asset: pkgs.fetchurl {
            url = "https://github.com/kybernata/ky/releases/download/unstable-202612061425-7a6a9bf/${asset.name}";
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
