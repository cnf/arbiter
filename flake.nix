{
  description = "Arbiter — LLM proxy/gateway with transparent routing decisions";

  inputs.nixpkgs.url = "github:NixOS/nixpkgs/nixpkgs-unstable";

  outputs =
    { self, nixpkgs }:
    let
      systems = [
        "x86_64-linux"
        "aarch64-linux"
        "x86_64-darwin"
        "aarch64-darwin"
      ];
      forAllSystems = f: nixpkgs.lib.genAttrs systems (system: f nixpkgs.legacyPackages.${system});
      version = "0-unstable-${builtins.substring 0 8 (self.lastModifiedDate or "19700101")}-${
        self.shortRev or self.dirtyShortRev or "dirty"
      }";
    in
    {
      packages = forAllSystems (pkgs: {
        arbiter = pkgs.callPackage ./nix/package.nix { inherit version; };
        default = self.packages.${pkgs.stdenv.hostPlatform.system}.arbiter;
      });

      overlays.default = final: _prev: {
        arbiter = final.callPackage ./nix/package.nix { inherit version; };
      };

      homeManagerModules.default = import ./nix/hm-module.nix self;
      homeModules.default = self.homeManagerModules.default;

      formatter = forAllSystems (pkgs: pkgs.nixfmt);
    };
}
