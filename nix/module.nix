{
  config,
  lib,
  pkgs,
  utils,
  ...
}:

let
  cfg = config.services.nixplore;
  home = "/var/lib/nixplore";
in
{
  options.services.nixplore = {
    enable = lib.mkEnableOption "nixplore, a website to make Nix configurations, for several people with accounts";

    package = lib.mkOption {
      type = lib.types.package;
      default = pkgs.callPackage ./package.nix { };
      defaultText = lib.literalExpression "pkgs.callPackage ./package.nix { }";
      description = "The nixplore package to use.";
    };

    listen = lib.mkOption {
      type = lib.types.str;
      default = "127.0.0.1:7474";
      example = "[::]:7474";
      description = ''
        Address and port to listen on. Passwords are sent to it, so use a web
        server with HTTPS in front of it when other people log in.
      '';
    };

    url = lib.mkOption {
      type = lib.types.nullOr lib.types.str;
      default = null;
      example = "https://nix.example.org";
      description = "Address of the website for other people. It is used in links.";
    };

    openFirewall = lib.mkEnableOption "access to the port from the network";

    admin = {
      name = lib.mkOption {
        type = lib.types.str;
        default = "admin";
        description = "Name of the first administrator. The account is created when it does not exist.";
      };

      passwordFile = lib.mkOption {
        type = lib.types.nullOr lib.types.path;
        default = null;
        example = "/run/secrets/nixplore";
        description = ''
          File with the password of the first administrator, of at least 10
          characters. Without it, the log of the service has a link to create
          the account: {command}`journalctl -u nixplore`
        '';
      };
    };

    jobs = lib.mkOption {
      type = lib.types.ints.positive;
      default = 2;
      description = "Number of builds and other jobs that run at the same time.";
    };
  };

  config = lib.mkIf cfg.enable {
    networking.firewall.allowedTCPPorts = lib.mkIf cfg.openFirewall [
      (lib.toInt (lib.last (lib.splitString ":" cfg.listen)))
    ];

    # Also for the administrator of the server: nixplore --server URL
    environment.systemPackages = [ cfg.package ];

    users.groups.nixplore = { };
    users.users.nixplore = {
      isSystemUser = true;
      group = "nixplore";
      inherit home;
      description = "nixplore";
    };

    systemd.services.nixplore = {
      description = "Website to make Nix configurations";
      wantedBy = [ "multi-user.target" ];
      wants = [ "network-online.target" ];
      after = [
        "network-online.target"
        "nix-daemon.socket"
      ];
      path = [ config.nix.package ];
      environment = {
        HOME = home;
        XDG_CACHE_HOME = "/var/cache/nixplore";
        NIX_REMOTE = "daemon";
      };
      serviceConfig = {
        ExecStart =
          utils.escapeSystemdExecArgs (
            [
              (lib.getExe cfg.package)
              "serve"
              "--accounts"
              "--listen"
              cfg.listen
              "--jobs"
              cfg.jobs
            ]
            ++ lib.optionals (cfg.url != null) [
              "--url"
              cfg.url
            ]
            ++ lib.optionals (cfg.admin.passwordFile != null) [
              "--admin"
              cfg.admin.name
            ]
          )
          + lib.optionalString (cfg.admin.passwordFile != null) " --admin-password-file %d/password";
        LoadCredential = lib.mkIf (cfg.admin.passwordFile != null) "password:${cfg.admin.passwordFile}";
        User = "nixplore";
        Group = "nixplore";
        StateDirectory = "nixplore";
        StateDirectoryMode = "0700";
        CacheDirectory = "nixplore";
        CacheDirectoryMode = "0700";
        WorkingDirectory = home;
        Restart = "on-failure";
        RestartSec = 5;

        CapabilityBoundingSet = "";
        LockPersonality = true;
        NoNewPrivileges = true;
        PrivateDevices = true;
        PrivateTmp = true;
        ProtectClock = true;
        ProtectControlGroups = true;
        ProtectHome = true;
        ProtectHostname = true;
        ProtectKernelLogs = true;
        ProtectKernelModules = true;
        ProtectKernelTunables = true;
        ProtectProc = "invisible";
        ProtectSystem = "strict";
        RestrictAddressFamilies = [
          "AF_INET"
          "AF_INET6"
          "AF_UNIX"
          "AF_NETLINK"
        ];
        RestrictNamespaces = true;
        RestrictRealtime = true;
        RestrictSUIDSGID = true;
        SystemCallArchitectures = "native";
        SystemCallFilter = [
          "@system-service"
          "~@privileged"
        ];
        UMask = "0077";
      };
    };
  };
}
