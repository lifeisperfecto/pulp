{
  description = "Pulp OPDS server";
  inputs.nixpkgs.url = "github:NixOS/nixpkgs/nixpkgs-unstable";
  outputs =
    { self, nixpkgs }:
    let
      systems = [
        "aarch64-darwin"
        "aarch64-linux"
        "x86_64-linux"
      ];
    in
    {
      packages = nixpkgs.lib.genAttrs systems (system: rec {
        pulpd = nixpkgs.legacyPackages.${system}.callPackage ./nix/package.nix { };
        default = pulpd;
      });
      formatter = nixpkgs.lib.genAttrs systems (system: nixpkgs.legacyPackages.${system}.nixfmt);

      nixosModules = rec {
        pulp = import ./nix/module.nix self.packages;
        default = pulp;
      };
    };
}
