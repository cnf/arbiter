self:
{
  config,
  lib,
  pkgs,
  ...
}:

let
  cfg = config.services.arbiter;
  yaml = pkgs.formats.yaml { };

  listenArgs =
    if cfg.socket != null then
      [
        "-socket"
        cfg.socket
      ]
    else
      [
        "-bind"
        cfg.bind
        "-port"
        (toString cfg.port)
      ];

  ss = cfg.secretspec;
  secretspecArgs = lib.optionals ss.enable (
    [
      (lib.getExe ss.package)
      "run"
    ]
    ++ lib.optionals (ss.file != null) [
      "--file"
      ss.file
    ]
    ++ lib.optionals (ss.provider != null) [
      "--provider"
      ss.provider
    ]
    ++ lib.optionals (ss.profile != null) [
      "--profile"
      ss.profile
    ]
    ++ [ "--" ]
  );
in
{
  options.services.arbiter = {
    enable = lib.mkEnableOption "Arbiter LLM gateway (user service)";

    package = lib.mkOption {
      type = lib.types.package;
      default = self.packages.${pkgs.stdenv.hostPlatform.system}.default;
      defaultText = lib.literalExpression "arbiter.packages.\${system}.default";
      description = "Arbiter package to run.";
    };

    settings = lib.mkOption {
      type = lib.types.nullOr yaml.type;
      default = null;
      example = lib.literalExpression ''
        {
          providers.anthropic = { type = "anthropic"; key = "''${ANTHROPIC_API_KEY}"; };
          storage = { path = "arbiter.db"; capture_content = true; };
        }
      '';
      description = ''
        Contents of arbiter.yaml, written to `configFile`. Leave null to
        manage that file by hand. Arbiter watches the config directory and
        hot-reloads on change, so no restart is wired to config edits.
        Use `''${VAR}` references for secrets and supply them via
        `environmentFile`; values here end up in the Nix store.
      '';
    };

    configFile = lib.mkOption {
      type = lib.types.str;
      default = "${config.xdg.configHome}/arbiter/arbiter.yaml";
      defaultText = lib.literalExpression ''"''${config.xdg.configHome}/arbiter/arbiter.yaml"'';
      description = "Path to arbiter.yaml passed as `-config`.";
    };

    environmentFile = lib.mkOption {
      type = lib.types.nullOr lib.types.str;
      default = null;
      example = "%h/.config/arbiter/env";
      description = "systemd EnvironmentFile with API keys referenced from the config.";
    };

    bind = lib.mkOption {
      type = lib.types.str;
      default = "127.0.0.1";
      description = "Interface to bind for TCP.";
    };

    port = lib.mkOption {
      type = lib.types.port;
      default = 8080;
      description = "TCP port to listen on.";
    };

    socket = lib.mkOption {
      type = lib.types.nullOr lib.types.str;
      default = null;
      example = "%t/arbiter.sock";
      description = "Unix socket to listen on instead of TCP; overrides bind/port.";
    };

    extraArgs = lib.mkOption {
      type = lib.types.listOf lib.types.str;
      default = [ ];
      description = "Extra command-line arguments.";
    };

    secretspec = {
      enable = lib.mkEnableOption "wrapping Arbiter in `secretspec run`, injecting secrets as env vars for `\${VAR}` config references";

      package = lib.mkPackageOption pkgs "secretspec" { };

      file = lib.mkOption {
        type = lib.types.nullOr lib.types.str;
        default = "${builtins.dirOf cfg.configFile}/secretspec.toml";
        defaultText = lib.literalExpression ''"''${dirOf config.services.arbiter.configFile}/secretspec.toml"'';
        description = ''
          Path to secretspec.toml. Null lets secretspec auto-detect it by
          walking up from the service's working directory (the state dir).
        '';
      };

      provider = lib.mkOption {
        type = lib.types.nullOr lib.types.str;
        default = null;
        example = "keyring";
        description = "Provider backend (e.g. `keyring`, `dotenv://...`, `file://...`, `onepassword`). Null uses secretspec's own config.";
      };

      profile = lib.mkOption {
        type = lib.types.nullOr lib.types.str;
        default = null;
        example = "default";
        description = "secretspec profile to resolve. Null uses secretspec's default.";
      };
    };
  };

  config = lib.mkIf cfg.enable {
    home.packages = [ cfg.package ];

    xdg.configFile."arbiter/arbiter.yaml" = lib.mkIf (cfg.settings != null) {
      source = yaml.generate "arbiter.yaml" cfg.settings;
    };

    # Hand-managed config: seed an empty/missing config dir with writable
    # copies of the shipped examples. Never touches a dir that has content.
    home.activation.arbiterSeedConfig = lib.mkIf (cfg.settings == null) (
      lib.hm.dag.entryAfter [ "writeBoundary" ] ''
        arbiterDir=${lib.escapeShellArg (builtins.dirOf cfg.configFile)}
        if [ -z "$(ls -A "$arbiterDir" 2>/dev/null)" ]; then
          verboseEcho "Seeding $arbiterDir with Arbiter example files"
          run mkdir -p "$arbiterDir"
          run cp -r --no-preserve=mode,ownership ${cfg.package}/share/arbiter/. "$arbiterDir/"
        fi
      ''
    );

    # Pre-create the state dir. If it's missing while ~/.config/arbiter
    # exists, systemd's StateDirectory= legacy-migration path symlinks it to
    # the config dir instead, and arbiter.db would land among the config.
    home.activation.arbiterStateDir = lib.hm.dag.entryAfter [ "writeBoundary" ] ''
      run mkdir -p ${lib.escapeShellArg "${config.xdg.stateHome}/arbiter"}
    '';

    systemd.user.services.arbiter = {
      Unit = {
        Description = "Arbiter LLM gateway";
        After = [ "network-online.target" ];
        Wants = [ "network-online.target" ];
      };

      Service = {
        ExecStart = lib.escapeShellArgs (
          secretspecArgs
          ++ [
            (lib.getExe cfg.package)
            "-config"
            cfg.configFile
          ]
          ++ listenArgs
          ++ cfg.extraArgs
        );
        # Relative storage.path (e.g. "arbiter.db") lands in ~/.local/state/arbiter.
        StateDirectory = "arbiter";
        WorkingDirectory = "%S/arbiter";
        EnvironmentFile = lib.mkIf (cfg.environmentFile != null) cfg.environmentFile;
        Restart = "on-failure";
        RestartSec = 5;
      };

      Install.WantedBy = [ "default.target" ];
    };
  };
}
