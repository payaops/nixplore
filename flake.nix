{
  description = "Make Nix configurations in the browser, on the command line and with AI agents";

  inputs.nixpkgs.url = "github:NixOS/nixpkgs/nixos-26.11";

  outputs =
    { self, nixpkgs }:
    let
      eachSystem =
        f:
        nixpkgs.lib.genAttrs [ "x86_64-linux" "aarch64-linux" "aarch64-darwin" ] (
          system: f nixpkgs.legacyPackages.${system}
        );
    in
    {
      packages = eachSystem (
        pkgs:
        rec {
          nixplore = pkgs.callPackage ./nix/package.nix { };
          default = nixplore;
        }
        // nixpkgs.lib.optionalAttrs pkgs.stdenv.hostPlatform.isLinux {
          # The virtual machine for builds, see services.nixplore.builds.
          build-machine = (pkgs.nixos [ ./nix/machine.nix ]).config.system.build.buildMachine;
          # The units that start it, for systems other than NixOS.
          build-service = pkgs.callPackage ./nix/build-service.nix { };
        }
      );

      overlays.default = final: _: { nixplore = final.callPackage ./nix/package.nix { }; };

      nixosModules.default = ./nix/module.nix;

      devShells = eachSystem (pkgs: {
        default = pkgs.mkShell {
          packages = with pkgs; [
            go
            gopls
            git
            nixfmt
            shellcheck
          ];
        };
      });

      checks = eachSystem (
        pkgs:
        {
          tests = self.packages.${pkgs.stdenv.hostPlatform.system}.default.overrideAttrs { doCheck = true; };
        }
        // nixpkgs.lib.optionalAttrs pkgs.stdenv.hostPlatform.isLinux {
          module = pkgs.testers.runNixOSTest ./nix/test.nix;
        }
      );

      formatter = eachSystem (pkgs: pkgs.nixfmt-tree);
    };
}
