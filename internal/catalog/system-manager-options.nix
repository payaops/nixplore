# Lists the options of System Manager in the format of nixosOptionsDoc.
flake:
let
  nixpkgs = flake.inputs.nixpkgs;
  # Some descriptions still use a function that nixpkgs has removed.
  lib = nixpkgs.lib.extend (_: prev: { mdDoc = prev.mdDoc or (text: text); });
  pkgs = nixpkgs.legacyPackages.x86_64-linux;
  # Mirrors the module arguments of system-manager.lib.makeSystemConfig.
  eval = lib.evalModules {
    specialArgs.nixosModulesPath = "${nixpkgs}/nixos/modules";
    modules = [
      "${flake}/nix/modules"
      (
        { config, ... }:
        {
          _module.args = {
            inherit pkgs;
            utils = import "${nixpkgs}/nixos/lib/utils.nix" { inherit lib config pkgs; };
            system-manager = pkgs.hello;
            userborn = pkgs.hello;
          };
          nixpkgs.hostPlatform = "x86_64-linux";
        }
      )
    ];
  };
  strip = file: lib.removePrefix "${nixpkgs}/" (lib.removePrefix "${flake}/" (toString file));
  render =
    value:
    if value ? _type && value ? text then
      { inherit (value) text; }
    else
      let
        shown = builtins.tryEval (lib.generators.toPretty { } value);
      in
      if shown.success then { text = shown.value; } else null;
in
lib.listToAttrs (
  map (o: {
    inherit (o) name;
    value = {
      inherit (o) loc type;
      declarations = map strip o.declarations;
      readOnly = o.readOnly;
      description =
        if o ? description && lib.isString o.description then o.description else o.description.text or "";
      default = if o ? default then render o.default else null;
      example = if o ? example then render o.example else null;
    };
  }) (lib.filter (o: o.visible && !o.internal) (lib.optionAttrSetToDocList eval.options))
)
