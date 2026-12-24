{
  config,
  lib,
  pkgs,
  utils,
  ...
}:

let
  cfg = config.services.nixplore;
  clients = lib.filterAttrs (_: c: c != null) cfg.clients;
  # Files with secrets, by the option of the command that reads them.
  secrets =
    lib.optionalAttrs (cfg.admin.passwordFile != null) {
      admin-password-file = cfg.admin.passwordFile;
    }
    // lib.optionalAttrs (cfg.mail.server != null && cfg.mail.passwordFile != null) {
      mail-password-file = cfg.mail.passwordFile;
    }
    // lib.mapAttrs' (name: c: lib.nameValuePair "${name}-client-secret-file" c.secretFile) clients;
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

    keyFile = lib.mkOption {
      type = lib.types.nullOr lib.types.path;
      default = null;
      example = "/run/secrets/nixplore-key";
      description = ''
        File with at least 32 random characters, which encrypt the tokens and
        keys in the database. Without it, nixplore makes
        {file}`/var/lib/nixplore/secret.key`. When the key changes, connected
        accounts and mirrors have to be connected again.
      '';
    };

    signUp = lib.mkEnableOption "" // {
      description = ''
        Whether everybody can create an account with the role member, by email
        or with GitHub. Otherwise an administrator creates the accounts.
      '';
    };

    mail = {
      server = lib.mkOption {
        type = lib.types.nullOr lib.types.str;
        default = null;
        example = "smtp://user@mail.example.org:587";
        description = ''
          Mail server that sends links to log in with. Use `smtps://` for TLS
          from the start, and write `%40` for an @ in the user name.
        '';
      };

      from = lib.mkOption {
        type = lib.types.str;
        default = "";
        example = "nixplore@example.org";
        description = "Sender of the messages.";
      };

      passwordFile = lib.mkOption {
        type = lib.types.nullOr lib.types.path;
        default = null;
        example = "/run/secrets/nixplore-mail";
        description = "File with the password for the user of the mail server.";
      };
    };

    clients = lib.genAttrs [ "github" "gitlab" "codeberg" ] (
      name:
      lib.mkOption {
        default = null;
        description = ''
          OAuth application at ${name}, with the callback address
          `''${url}/login/${name}/callback`. People connect their account with it
          to create mirrors${lib.optionalString (name == "github") ", and log in with it"}.
        '';
        type = lib.types.nullOr (
          lib.types.submodule {
            options = {
              id = lib.mkOption {
                type = lib.types.str;
                description = "Client ID.";
              };
              secretFile = lib.mkOption {
                type = lib.types.path;
                example = "/run/secrets/nixplore-${name}";
                description = "File with the client secret.";
              };
            };
          }
        );
      }
    );

    jobs = lib.mkOption {
      type = lib.types.ints.positive;
      default = 2;
      description = "Number of builds and other jobs that run at the same time.";
    };
  };

  config = lib.mkIf cfg.enable {
    assertions = [
      {
        assertion = cfg.mail.server != null -> cfg.url != null && cfg.mail.from != "";
        message = "services.nixplore.mail.server needs services.nixplore.url and services.nixplore.mail.from.";
      }
      {
        assertion = cfg.signUp -> cfg.mail.server != null || cfg.clients.github != null;
        message = "services.nixplore.signUp needs services.nixplore.mail.server or services.nixplore.clients.github.";
      }
    ];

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
      }
      // lib.optionalAttrs (cfg.keyFile != null) {
        NIXPLORE_KEY_FILE = "%d/key";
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
            ++ lib.optional cfg.signUp "--sign-up"
            ++ lib.optionals (cfg.mail.server != null) [
              "--mail-server"
              cfg.mail.server
              "--mail-from"
              cfg.mail.from
            ]
            ++ lib.concatLists (
              lib.mapAttrsToList (name: c: [
                "--${name}-client-id"
                c.id
              ]) clients
            )
          )
          + lib.concatMapStrings (option: " --${option} %d/${option}") (lib.attrNames secrets);
        LoadCredential =
          lib.mapAttrsToList (option: file: "${option}:${file}") secrets
          ++ lib.optional (cfg.keyFile != null) "key:${cfg.keyFile}";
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
