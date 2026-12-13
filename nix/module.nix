# NixOS module for dbc.
#
#   imports = [ dbc.nixosModules.default ];
#   programs.dbc.enable = true;
#
# Shell completion is registered the NixOS way: each enabled integration
# adds a package holding just that shell's completion file, which the shell's
# own completion loader picks up from the system profile (bash-completion
# loads it lazily on first <Tab>, zsh's compinit finds it via fpath, fish via
# vendor_completions.d). The dbc binary itself is installed without
# completion files, so disabling an integration really disables it.
defaultPackage:
{
  config,
  lib,
  pkgs,
  ...
}:
let
  cfg = config.programs.dbc;

  # A package exposing only some files of cfg.package.
  pick =
    name: files:
    pkgs.runCommand "dbc-${name}" { preferLocalBuild = true; } (
      lib.concatMapStrings (f: ''
        if [ ! -e ${cfg.package}/${f} ]; then
          echo "dbc package lacks ${f}" >&2
          exit 1
        fi
        mkdir -p "$out/$(dirname ${f})"
        ln -s ${cfg.package}/${f} $out/${f}
      '') files
    );

  integrationOption =
    shell:
    lib.mkEnableOption "${shell} completion for dbc (commands, connection names, and SQL: tables, columns, keywords)"
    // {
      default = true;
      example = false;
    };
in
{
  options.programs.dbc = {
    enable = lib.mkEnableOption "dbc, a database CLI with persistent background connections";

    package = lib.mkOption {
      type = lib.types.package;
      default = defaultPackage pkgs;
      defaultText = lib.literalExpression "dbc.packages.\${pkgs.stdenv.hostPlatform.system}.default";
      description = "The dbc package to install.";
    };

    enableBashIntegration = integrationOption "Bash";
    enableZshIntegration = integrationOption "Zsh";
    enableFishIntegration = integrationOption "Fish";
  };

  config = lib.mkIf cfg.enable {
    environment.systemPackages = [
      (pick "bin" [ "bin/dbc" ])
    ]
    ++ lib.optional cfg.enableBashIntegration (
      pick "bash-completion" [ "share/bash-completion/completions/dbc.bash" ]
    )
    ++ lib.optional cfg.enableZshIntegration (pick "zsh-completion" [ "share/zsh/site-functions/_dbc" ])
    ++ lib.optional cfg.enableFishIntegration (
      pick "fish-completion" [ "share/fish/vendor_completions.d/dbc.fish" ]
    );

    warnings =
      lib.optional (cfg.enableBashIntegration && !config.programs.bash.completion.enable) ''
        programs.dbc.enableBashIntegration has no effect because
        programs.bash.completion.enable is false (dbc's bash completion needs bash-completion).
      ''
      ++ lib.optional
        (cfg.enableZshIntegration && config.programs.zsh.enable && !config.programs.zsh.enableCompletion)
        ''
          programs.dbc.enableZshIntegration has no effect because
          programs.zsh.enableCompletion is false.
        ''
      ++ lib.optional
        (cfg.enableFishIntegration && config.programs.fish.enable && !config.programs.fish.vendor.completions.enable)
        ''
          programs.dbc.enableFishIntegration has no effect because
          programs.fish.vendor.completions.enable is false.
        '';
  };
}
