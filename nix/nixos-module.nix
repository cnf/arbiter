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

  defaultConfigFile = "/etc/arbiter/arbiter.yaml";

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

  cat = cfg.catalog;

  # POST /admin/reload after a successful catalog run: Arbiter never watches
  # or fetches the catalog itself, so a regenerated file is inert until asked.
  reloadArgs = [
    (lib.getExe pkgs.curl)
    "-fsS"
    "-X"
    "POST"
  ]
  ++ lib.optionals (cat.forwardAuthHeader != null) [
    "-H"
    "${cat.forwardAuthHeader}: arbiter-catalog"
  ]
  ++ (
    if cfg.socket != null then
      [
        "--unix-socket"
        cfg.socket
        "http://localhost/admin/reload"
      ]
    else
      [ "http://${cfg.bind}:${toString cfg.port}/admin/reload" ]
  );
in
{
  options.services.arbiter = {
    enable = lib.mkEnableOption "Arbiter LLM gateway (system service)";

    package = lib.mkOption {
      type = lib.types.package;
      default = self.packages.${pkgs.stdenv.hostPlatform.system}.default;
      defaultText = lib.literalExpression "arbiter.packages.\${system}.default";
      description = "Arbiter package to run.";
    };

    settings = lib.mkOption {
      type = yaml.type;
      default = { };
      example = lib.literalExpression ''
        {
          providers.anthropic = { type = "anthropic"; key = "''${ANTHROPIC_API_KEY}"; };
          storage = { path = "arbiter.db"; capture_content = true; };
        }
      '';
      description = ''
        Contents of arbiter.yaml, written to ${defaultConfigFile} (ignored
        when `configFile` points elsewhere). `admin.forward_auth_header`
        defaults to `X-Webauth-User`, for use behind Caddy's forward_auth.
        The file is copied, not symlinked, so a rebuild replaces it in place
        and Arbiter hot-reloads it. Use `''${VAR}` references for secrets and
        supply them via `environmentFile`; values here end up in the Nix store.
      '';
    };

    configFile = lib.mkOption {
      type = lib.types.str;
      default = defaultConfigFile;
      description = ''
        Path to arbiter.yaml passed as `-config`. Point it elsewhere to manage
        the file by hand; `settings` is then not written. It must be readable
        by `user`, and its directory watchable (Arbiter watches the directory
        to hot-reload).
      '';
    };

    environmentFile = lib.mkOption {
      type = lib.types.nullOr lib.types.str;
      default = null;
      example = "/run/secrets/arbiter.env";
      description = "systemd EnvironmentFile with API keys referenced from the config.";
    };

    socket = lib.mkOption {
      type = lib.types.nullOr lib.types.str;
      default = "/run/arbiter/arbiter.sock";
      description = ''
        Unix socket to listen on; overrides bind/port. Created mode 0770,
        group `group`, so a reverse proxy in that group can connect
        (Caddy: `reverse_proxy unix//run/arbiter/arbiter.sock`). Set to null
        to listen on TCP instead.
      '';
    };

    bind = lib.mkOption {
      type = lib.types.str;
      default = "127.0.0.1";
      description = "Interface to bind for TCP (only when `socket` is null).";
    };

    port = lib.mkOption {
      type = lib.types.port;
      default = 8080;
      description = "TCP port to listen on (only when `socket` is null).";
    };

    user = lib.mkOption {
      type = lib.types.str;
      default = "arbiter";
      description = "User to run Arbiter as; created when left at the default.";
    };

    group = lib.mkOption {
      type = lib.types.str;
      default = "arbiter";
      description = "Group owning the socket; created when left at the default.";
    };

    caddyAccess = lib.mkOption {
      type = lib.types.bool;
      default = config.services.caddy.enable;
      defaultText = lib.literalExpression "config.services.caddy.enable";
      description = "Add Caddy's user to `group` so it can reach the socket.";
    };

    extraArgs = lib.mkOption {
      type = lib.types.listOf lib.types.str;
      default = [ ];
      description = "Extra command-line arguments.";
    };

    catalog = {
      enable = lib.mkEnableOption ''
        a scheduled `catalog-convert` run (#66): downloads the URL sources named
        in the mapping, regenerates the model catalog, and reloads Arbiter.
        Arbiter itself never fetches anything; this is a separate oneshot unit
        on a timer'';

      mappingSettings = lib.mkOption {
        type = lib.types.nullOr yaml.type;
        default = null;
        description = ''
          Contents of the mapping file, written to /etc/arbiter/mapping.yaml
          (ignored when `mapping` points elsewhere). Leave null to manage the
          mapping file by hand.
        '';
      };

      mapping = lib.mkOption {
        type = lib.types.str;
        default = "/etc/arbiter/mapping.yaml";
        description = "Mapping file passed as `-mapping`. Its `sources:` may list URLs as well as files.";
      };

      output = lib.mkOption {
        type = lib.types.str;
        default = "/var/lib/arbiter/catalog.yaml";
        description = ''
          Catalog file to write (`-out`). Point `model_catalog_file:` at it
          (absolute path) once a first run has produced it: Arbiter refuses a
          config whose catalog file is missing.
        '';
      };

      schedule = lib.mkOption {
        type = lib.types.str;
        default = "daily";
        example = "weekly";
        description = "systemd `OnCalendar=` expression for the refresh timer.";
      };

      reload = lib.mkOption {
        type = lib.types.bool;
        default = true;
        description = "POST /admin/reload to Arbiter after a successful run, so the new catalog takes effect.";
      };

      forwardAuthHeader = lib.mkOption {
        type = lib.types.nullOr lib.types.str;
        default = cfg.settings.admin.forward_auth_header or null;
        defaultText = lib.literalExpression "config.services.arbiter.settings.admin.forward_auth_header or null";
        description = "Header sent with the reload call, so the admin gate accepts it.";
      };
    };
  };

  config = lib.mkIf cfg.enable {
    services.arbiter.settings.admin.forward_auth_header = lib.mkDefault "X-Webauth-User";

    environment.systemPackages = [ cfg.package ];

    environment.etc."arbiter/arbiter.yaml" = lib.mkIf (cfg.configFile == defaultConfigFile) {
      source = yaml.generate "arbiter.yaml" cfg.settings;
      mode = "0440";
      inherit (cfg) user group;
    };

    users.users = lib.mkMerge [
      (lib.mkIf (cfg.user == "arbiter") {
        arbiter = {
          isSystemUser = true;
          inherit (cfg) group;
          home = "/var/lib/arbiter";
        };
      })
      (lib.mkIf cfg.caddyAccess {
        ${config.services.caddy.user}.extraGroups = [ cfg.group ];
      })
    ];

    users.groups = lib.mkIf (cfg.group == "arbiter") { arbiter = { }; };

    systemd.services.arbiter = {
      description = "Arbiter LLM gateway";
      after = [ "network-online.target" ];
      wants = [ "network-online.target" ];
      wantedBy = [ "multi-user.target" ];

      serviceConfig = {
        ExecStart = lib.escapeShellArgs (
          [
            (lib.getExe cfg.package)
            "-config"
            cfg.configFile
          ]
          ++ listenArgs
          ++ cfg.extraArgs
        );
        User = cfg.user;
        Group = cfg.group;
        # Relative storage.path (e.g. "arbiter.db") lands in /var/lib/arbiter.
        StateDirectory = "arbiter";
        WorkingDirectory = "/var/lib/arbiter";
        # Socket dir: group-traversable, and the socket itself 0770.
        RuntimeDirectory = "arbiter";
        RuntimeDirectoryMode = "0750";
        UMask = "0007";
        EnvironmentFile = lib.mkIf (cfg.environmentFile != null) cfg.environmentFile;
        Restart = "on-failure";
        RestartSec = 5;
      };
    };

    environment.etc."arbiter/mapping.yaml" =
      lib.mkIf (cat.enable && cat.mappingSettings != null && cat.mapping == "/etc/arbiter/mapping.yaml")
        {
          source = yaml.generate "mapping.yaml" cat.mappingSettings;
          mode = "0440";
          inherit (cfg) user group;
        };

    systemd.services.arbiter-catalog = lib.mkIf cat.enable {
      description = "Regenerate Arbiter's model catalog";
      after = [ "network-online.target" ];
      wants = [ "network-online.target" ];

      serviceConfig = {
        Type = "oneshot";
        ExecStart = lib.escapeShellArgs [
          (lib.getExe' cfg.package "catalog-convert")
          "-mapping"
          cat.mapping
          "-config"
          cfg.configFile
          "-out"
          cat.output
        ];
        # A failed run exits non-zero before writing, so the old catalog
        # stays and nothing is reloaded.
        ExecStartPost = lib.mkIf cat.reload (lib.escapeShellArgs reloadArgs);
        User = cfg.user;
        Group = cfg.group;
        StateDirectory = "arbiter";
        WorkingDirectory = "/var/lib/arbiter";
        UMask = "0007";
      };
    };

    systemd.timers.arbiter-catalog = lib.mkIf cat.enable {
      description = "Regenerate Arbiter's model catalog on a schedule";
      wantedBy = [ "timers.target" ];
      timerConfig = {
        OnCalendar = cat.schedule;
        Persistent = true;
        RandomizedDelaySec = "10m";
      };
    };
  };
}
