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

      # No tags reach a flake (only rev/date), so the version is the commit:
      # git-<shortrev>[-dirty][-<YYYYMMDD>]. dirtyShortRev already ends in -dirty.
      shortRev = self.shortRev or self.dirtyShortRev or "unknown";
      d = self.lastModifiedDate or null;
      version = "git-${shortRev}" + nixpkgs.lib.optionalString (d != null) "-${builtins.substring 0 8 d}";

      # Stamped into the binary so it logs what it is at startup.
      vcs = {
        rev = nixpkgs.lib.removeSuffix "-dirty" (self.rev or self.dirtyRev or "");
        modified = !(self ? rev);
        time =
          if d == null then
            ""
          else
            let
              s = builtins.substring;
            in
            "${s 0 4 d}-${s 4 2 d}-${s 6 2 d}T${s 8 2 d}:${s 10 2 d}:${s 12 2 d}Z";
      };
    in
    {
      packages = forAllSystems (pkgs: {
        arbiter = pkgs.callPackage ./nix/package.nix { inherit version vcs; };
        default = self.packages.${pkgs.stdenv.hostPlatform.system}.arbiter;
      });

      overlays.default = final: _prev: {
        arbiter = final.callPackage ./nix/package.nix { inherit version vcs; };
      };

      nixosModules.default = import ./nix/nixos-module.nix self;

      homeManagerModules.default = import ./nix/hm-module.nix self;
      homeModules.default = self.homeManagerModules.default;

      formatter = forAllSystems (pkgs: pkgs.nixfmt);
    };
}
