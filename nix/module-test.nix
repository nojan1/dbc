# Evaluation test for the NixOS module: checks which dbc files end up in the
# system profile for different option combinations, and the warnings.
{ nixpkgs, module }:
let
  inherit (nixpkgs) lib;
  pkgs = nixpkgs.legacyPackages.x86_64-linux;

  eval =
    extra:
    (lib.nixosSystem {
      system = "x86_64-linux";
      modules = [
        module
        {
          boot.loader.grub.enable = false;
          fileSystems."/" = {
            device = "none";
            fsType = "tmpfs";
          };
          system.stateVersion = "25.11";
          programs.dbc.enable = true;
        }
        extra
      ];
    }).config;

  dbcPkgs = cfg: lib.filter (lib.hasPrefix "dbc-") (map (p: p.name) cfg.environment.systemPackages);

  expect =
    name: got: want:
    if got == want then
      true
    else
      throw "nixos-module test '${name}': got ${builtins.toJSON got}, want ${builtins.toJSON want}";

  defaults = eval { };
  noBash = eval { programs.dbc.enableBashIntegration = false; };
  allOff = eval {
    programs.dbc = {
      enableBashIntegration = false;
      enableZshIntegration = false;
      enableFishIntegration = false;
    };
  };
  bashCompletionOff = eval { programs.bash.completion.enable = false; };

  results = [
    (expect "defaults" (dbcPkgs defaults) [
      "dbc-bin"
      "dbc-bash-completion"
      "dbc-zsh-completion"
      "dbc-fish-completion"
    ])
    (expect "bash off" (dbcPkgs noBash) [
      "dbc-bin"
      "dbc-zsh-completion"
      "dbc-fish-completion"
    ])
    (expect "all off" (dbcPkgs allOff) [ "dbc-bin" ])
    (expect "no warnings by default" defaults.warnings [ ])
    (expect "warning without bash-completion" (lib.length bashCompletionOff.warnings) 1)
  ];
in
assert lib.all (x: x) results;
pkgs.runCommand "dbc-nixos-module-test" { } ''
  # Also check that the picked files really exist in the package.
  ${lib.concatMapStringsSep "\n" (p: "test -e ${p}") (
    lib.filter (p: lib.hasPrefix "dbc-" p.name) defaults.environment.systemPackages
  )}
  touch $out
''
