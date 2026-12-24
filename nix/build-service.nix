# The systemd units that start the virtual machines for builds, for a server
# that has Nix but does not run NixOS. They come from the NixOS module, with a
# network of their own because such a server is often a container.
{
  lib,
  nixos,
  symlinkJoin,
}:

let
  inherit
    (nixos {
      imports = [ ./module.nix ];
      services.nixplore = {
        enable = true;
        builds.on = "vm";
        builds.ownNetwork = true;
      };
    })
    config
    ;
in
symlinkJoin {
  name = "nixplore-build-service";
  paths = map (name: config.systemd.units.${name}.unit) [
    "nixplore-build-network.service"
    "nixplore-build.socket"
    "nixplore-build@.service"
  ];
  meta.platforms = lib.platforms.linux;
}
