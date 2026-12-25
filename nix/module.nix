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
    // lib.optionalAttrs (atProvider && cfg.builds.tokenFile != null) {
      build-token-file = cfg.builds.tokenFile;
    }
    // lib.mapAttrs' (name: c: lib.nameValuePair "${name}-client-secret-file" c.secretFile) clients;
  home = "/var/lib/nixplore";
  atProvider = lib.elem cfg.builds.on [
    "hetzner"
    "digitalocean"
  ];
  socket = "/run/nixplore-build.sock";
  ownNetwork = cfg.builds.on == "vm" && cfg.builds.ownNetwork;
  # Options of the command that are only given when they are set.
  limits = lib.filterAttrs (_: v: v != null) {
    limit-minutes = cfg.limits.minutes;
    limit-all-minutes = cfg.limits.allMinutes;
    limit-job-minutes = cfg.limits.jobMinutes;
    limit-jobs = cfg.limits.jobs;
    limit-waiting = cfg.limits.waiting;
    limit-storage = cfg.limits.storage;
    keep-days = cfg.limits.keepDays;
    limit-flakes = cfg.limits.flakes;
  };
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

    contact = lib.mkOption {
      type = lib.types.nullOr lib.types.str;
      default = null;
      example = "Jane Doe <jane@example.org>";
      description = ''
        Who runs the website, for its privacy policy and its terms of use: an
        email address, also with a name in front of it, or the address of a page.
        Everybody can read it.
      '';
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
        Whether everybody can create an account, by email or with
        GitHub, Google or Microsoft. Otherwise an administrator creates the accounts.
      '';
    };

    signUpRole = lib.mkOption {
      type = lib.types.enum [
        "member"
        "builder"
      ];
      default = "member";
      description = ''
        Role of the accounts that people create with signUp. A builder also runs
        Nix, and with it the code of their flakes. That needs a machine of its
        own for each job, see {option}`services.nixplore.builds.on`, and gets
        limits, see {option}`services.nixplore.limits`.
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

    clients = lib.genAttrs [ "github" "gitlab" "codeberg" "google" "microsoft" ] (
      name:
      lib.mkOption {
        default = null;
        description = ''
          OAuth application at ${name}, with the callback address
          `''${url}/login/${name}/callback`. People ${
            {
              github = "connect their account with it to create mirrors, and log in with it";
              google = "log in with it";
              microsoft = "log in with it";
            }
            .${name} or "connect their account with it to create mirrors"
          }.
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

    builds = {
      on = lib.mkOption {
        type = lib.types.enum [
          "here"
          "vm"
          "hetzner"
          "digitalocean"
        ];
        default = "here";
        description = ''
          Where Nix runs for the accounts. The code of a flake can read whatever
          the service can read, so `here` is only for people you trust. With
          `vm` each job gets a new virtual machine on this server, which needs
          {file}`/dev/kvm`. With `hetzner` or `digitalocean` it gets a new server
          there, which you pay by the hour. The machines are deleted afterwards.
        '';
      };

      tokenFile = lib.mkOption {
        type = lib.types.nullOr lib.types.path;
        default = null;
        example = "/run/secrets/nixplore-hetzner";
        description = ''
          File with an API token of the cloud provider. Use a project or an
          account that has nothing else in it.
        '';
      };

      size = lib.mkOption {
        type = lib.types.nullOr lib.types.str;
        default = null;
        example = "cx33";
        description = "Size of the servers at the cloud provider. By default the cheapest with 4 cores and 8 GiB of memory.";
      };

      location = lib.mkOption {
        type = lib.types.nullOr lib.types.str;
        default = null;
        example = "fsn1";
        description = "Location of the servers at the cloud provider. By default the cheapest.";
      };

      memory = lib.mkOption {
        type = lib.types.ints.positive;
        default = 8192;
        description = "Memory of a virtual machine in MiB. {option}`services.nixplore.jobs` of them run at the same time.";
      };

      cores = lib.mkOption {
        type = lib.types.ints.positive;
        default = 4;
        description = "Processor cores of a virtual machine.";
      };

      disk = lib.mkOption {
        type = lib.types.ints.positive;
        default = 60;
        description = "Size of the disk of a virtual machine in GiB. Only what is written takes space, in {file}`/var/tmp`.";
      };

      ownNetwork = lib.mkOption {
        type = lib.types.bool;
        default = config.boot.isContainer;
        defaultText = lib.literalExpression "config.boot.isContainer";
        description = ''
          Give the virtual machines a network namespace with its own firewall,
          instead of relying on the address filter of systemd alone. That filter
          has no effect in many containers, and no machine starts without a
          working one. The machines then only use IPv4, cannot send mail over
          port 25, and this server forwards IPv4 packets.
        '';
      };

      image = lib.mkOption {
        type = lib.types.package;
        default = (pkgs.nixos [ ./machine.nix ]).config.system.build.buildMachine;
        defaultText = lib.literalMD "a small NixOS system";
        description = "System of the virtual machines.";
      };
    };

    limits =
      lib.mapAttrs
        (
          _:
          { what, public }:
          lib.mkOption {
            type = lib.types.nullOr lib.types.ints.unsigned;
            default = null;
            description = "${what} Administrators have no limits. 0 means no limit, which is the default${
              lib.optionalString (public != 0) " unless signUpRole is `builder`: then it is ${toString public}"
            }.";
          }
        )
        {
          minutes = {
            what = "Minutes of builds that each account has in 24 hours. An administrator can change it for single accounts.";
            public = 120;
          };
          allMinutes = {
            what = "Minutes of builds that all accounts together have in 24 hours. It limits what a cloud provider can cost.";
            public = 0;
          };
          jobMinutes = {
            what = "Minutes until a job is stopped.";
            public = 60;
          };
          jobs = {
            what = "Jobs of an account that run at the same time.";
            public = 1;
          };
          waiting = {
            what = "Jobs of an account that wait or run.";
            public = 5;
          };
          storage = {
            what = "MiB of flakes, uploads and images that each account can keep.";
            public = 10240;
          };
          keepDays = {
            what = "Days until images are deleted, also those of administrators.";
            public = 7;
          };
          flakes = {
            what = "Flakes that each account can have.";
            public = 100;
          };
        };

    jobs = lib.mkOption {
      type = lib.types.ints.positive;
      default = 2;
      description = "Number of jobs that run Nix at the same time. Others wait for their turn, the oldest first. Quick jobs, such as pushing to a mirror, do not wait for builds.";
    };
  };

  config = lib.mkIf cfg.enable {
    assertions = [
      {
        assertion = cfg.mail.server != null -> cfg.url != null && cfg.mail.from != "";
        message = "services.nixplore.mail.server needs services.nixplore.url and services.nixplore.mail.from.";
      }
      {
        assertion =
          cfg.signUp
          ->
            cfg.mail.server != null
            || cfg.clients.github != null
            || cfg.clients.google != null
            || cfg.clients.microsoft != null;
        message = "services.nixplore.signUp needs services.nixplore.mail.server, or services.nixplore.clients for github, google or microsoft.";
      }
      {
        assertion = cfg.signUp && cfg.signUpRole == "builder" -> cfg.builds.on != "here";
        message = ''services.nixplore.signUpRole = "builder" lets everybody on the internet run programs, which could read the accounts and keys of nixplore on this machine. Set services.nixplore.builds.on to "vm", "hetzner" or "digitalocean", so that each job gets a machine of its own.'';
      }
      {
        assertion = atProvider -> cfg.builds.tokenFile != null;
        message = "services.nixplore.builds.on = \"${cfg.builds.on}\" needs services.nixplore.builds.tokenFile.";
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
            ++ lib.optionals (cfg.contact != null) [
              "--contact"
              cfg.contact
            ]
            ++ lib.optionals (cfg.admin.passwordFile != null) [
              "--admin"
              cfg.admin.name
            ]
            ++ lib.optionals cfg.signUp [
              "--sign-up"
              "--sign-up-role"
              cfg.signUpRole
            ]
            ++ lib.optionals (cfg.mail.server != null) [
              "--mail-server"
              cfg.mail.server
              "--mail-from"
              cfg.mail.from
            ]
            ++ [
              "--build-on"
              cfg.builds.on
            ]
            ++ lib.optionals (cfg.builds.on == "vm") [
              "--build-socket"
              socket
            ]
            ++ lib.optionals (atProvider && cfg.builds.size != null) [
              "--build-size"
              cfg.builds.size
            ]
            ++ lib.optionals (atProvider && cfg.builds.location != null) [
              "--build-location"
              cfg.builds.location
            ]
            ++ lib.concatLists (
              lib.mapAttrsToList (option: value: [
                "--${option}"
                value
              ]) limits
            )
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

    # A connection to this socket starts a virtual machine for one job. It runs
    # apart from nixplore: a program that breaks out of the machine finds an
    # account without any files, and no way into the network of this server.
    systemd.sockets.nixplore-build = lib.mkIf (cfg.builds.on == "vm") {
      description = "Virtual machines for builds";
      wantedBy = [ "sockets.target" ];
      before = [ "nixplore.service" ];
      socketConfig = {
        ListenStream = socket;
        SocketUser = "nixplore";
        SocketMode = "0600";
        Accept = true;
        MaxConnections = cfg.jobs + 1;
      };
    };

    systemd.services.nixplore-build-network = lib.mkIf ownNetwork {
      description = "Network of the virtual machines for builds";
      # A firewall that starts again may remove all rules.
      after = [ "nftables.service" ];
      partOf = [ "nftables.service" ];
      path = [
        pkgs.iproute2
        pkgs.iptables
        pkgs.nftables
      ];
      serviceConfig = {
        Type = "oneshot";
        RemainAfterExit = true;
        ExecStart = "${pkgs.runtimeShell} ${./build-network.sh} up";
        ExecStop = "${pkgs.runtimeShell} ${./build-network.sh} down";
      };
    };
    networking.dhcpcd.denyInterfaces = lib.mkIf ownNetwork [ "nxb0" ];
    networking.networkmanager.unmanaged = lib.mkIf ownNetwork [ "interface-name:nxb0" ];

    systemd.services."nixplore-build@" = lib.mkIf (cfg.builds.on == "vm") {
      description = "Virtual machine for a build";
      requires = lib.mkIf ownNetwork [ "nixplore-build-network.service" ];
      after = lib.mkIf ownNetwork [ "nixplore-build-network.service" ];
      path = [ pkgs.qemu_kvm ];
      environment.TMPDIR = "/var/tmp";
      serviceConfig = {
        ExecStart = utils.escapeSystemdExecArgs [
          (lib.getExe cfg.package)
          "build-machine"
          "--image"
          cfg.builds.image
          "--memory"
          cfg.builds.memory
          "--cores"
          cfg.builds.cores
          "--disk"
          cfg.builds.disk
        ];
        NetworkNamespacePath = lib.mkIf ownNetwork "/run/netns/nixplore-build";
        StandardInput = "socket";
        StandardOutput = "socket";
        StandardError = "journal";
        DynamicUser = true;
        SupplementaryGroups = [ "kvm" ];
        CPUQuota = "${toString (cfg.builds.cores * 100)}%";
        MemoryMax = "${toString (cfg.builds.memory + 1024)}M";
        TasksMax = 256;

        IPAddressDeny = [
          "localhost"
          "link-local"
          "multicast"
          "0.0.0.0/8"
          "10.0.0.0/8"
          "100.64.0.0/10"
          "172.16.0.0/12"
          "192.168.0.0/16"
          "fc00::/7"
        ];
        # The other addresses of this server are reached over it as well. The
        # program refuses to start a machine when these settings have no effect.
        RestrictNetworkInterfaces = "~lo";

        CapabilityBoundingSet = "";
        DeviceAllow = [ "/dev/kvm rw" ];
        DevicePolicy = "closed";
        InaccessiblePaths = [
          "-/nix/var/nix/daemon-socket"
          "-${home}"
        ];
        LockPersonality = true;
        NoNewPrivileges = true;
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
        UMask = "0077";
      };
    };
  };
}
