# The virtual machine that builds for one job of nixplore. It runs from memory
# and an empty disk, gets the key that may log in from the host, and talks SSH
# over a serial port. Nothing of the host is visible in it.
{
  config,
  lib,
  modulesPath,
  pkgs,
  ...
}:

{
  imports = [ (modulesPath + "/profiles/minimal.nix") ];

  boot = {
    loader.grub.enable = false;
    initrd.availableKernelModules = [
      "virtio_pci"
      "virtio_blk"
      "squashfs"
      "overlay"
    ];
    initrd.kernelModules = [
      "overlay"
      "virtio_blk"
    ];
    kernelModules = [
      "virtio_console"
      "qemu_fw_cfg"
    ]
    ++ lib.optionals pkgs.stdenv.hostPlatform.isx86_64 [
      "kvm-intel"
      "kvm-amd"
    ];
    kernelParams = [ "quiet" ];
    # Tells Nix which paths the machine came with.
    postBootCommands = ''
      ${config.nix.package.out}/bin/nix-store --load-db </nix/store/nix-path-registration
      touch /etc/NIXOS
    '';
  };

  fileSystems = {
    "/" = {
      device = "/dev/disk/by-id/virtio-disk";
      fsType = "ext4";
      autoFormat = true;
    };
    "/nix/.ro-store" = {
      device = "/dev/disk/by-id/virtio-store";
      fsType = "squashfs";
      neededForBoot = true;
    };
    "/nix/store" = {
      overlay = {
        lowerdir = [ "/nix/.ro-store" ];
        upperdir = "/nix/.rw-store/store";
        workdir = "/nix/.rw-store/work";
      };
      neededForBoot = true;
    };
  };

  networking = {
    hostName = "build-machine";
    useDHCP = true;
    # The machine may not reach the network of the host, where its name
    # servers often are.
    dhcpcd.extraConfig = "nohook resolv.conf";
    # IPv6 is often ready first, but may lead nowhere. A job that starts before
    # there is an IPv4 address cannot download anything.
    dhcpcd.wait = "ipv4";
    nameservers = [
      "9.9.9.9"
      "1.1.1.1"
    ];
    firewall.enable = false;
  };

  # The only way in is the serial port, so sshd does not listen.
  services.openssh = {
    enable = true;
    startWhenNeeded = true;
    openFirewall = false;
    settings.MaxSessions = 100;
  };
  systemd.sockets.sshd.enable = false;
  systemd.services.nixplore-port = {
    description = "SSH over the serial port";
    wantedBy = [ "multi-user.target" ];
    after = [ "network-online.target" ];
    wants = [ "network-online.target" ];
    path = [ pkgs.coreutils ];
    preStart = ''
      mkdir -p /root/.ssh /run/sshd
      chmod 700 /root/.ssh
      cat /sys/firmware/qemu_fw_cfg/by_name/opt/nixplore/key/raw >/root/.ssh/authorized_keys
      chmod 600 /root/.ssh/authorized_keys
      [ -e /etc/ssh/ssh_host_ed25519_key ] ||
        ${config.services.openssh.package}/bin/ssh-keygen -q -t ed25519 -N "" -f /etc/ssh/ssh_host_ed25519_key
    '';
    serviceConfig = {
      ExecStart = "${pkgs.socat}/bin/socat OPEN:/dev/virtio-ports/nixplore EXEC:'${config.services.openssh.package}/bin/sshd -i -f /etc/ssh/sshd_config'";
      Restart = "always";
      RestartSec = 1;
      KillMode = "process";
    };
    unitConfig.StartLimitIntervalSec = 0;
  };

  nix = {
    settings = {
      experimental-features = [
        "nix-command"
        "flakes"
      ];
      system-features = [
        "nixos-test"
        "benchmark"
        "big-parallel"
        "kvm"
      ];
    };
    channel.enable = false;
  };

  environment.systemPackages = [
    pkgs.gnutar
    pkgs.gzip
    pkgs.git
  ];
  security.sudo.enable = false;
  services.getty.autologinUser = lib.mkForce null;
  system.stateVersion = config.system.nixos.release;

  system.build.buildMachine =
    let
      top = config.system.build.toplevel;
      store = pkgs.callPackage (modulesPath + "/../lib/make-squashfs.nix") {
        storeContents = [ top ];
        comp = "zstd -Xcompression-level 6";
      };
    in
    pkgs.runCommand "nixplore-build-machine" { } ''
      mkdir $out
      ln -s ${config.system.build.kernel}/${config.system.boot.loader.kernelFile} $out/kernel
      ln -s ${config.system.build.initialRamdisk}/${config.system.boot.loader.initrdFile} $out/initrd
      ln -s ${store} $out/store
      echo "init=${top}/init ${toString config.boot.kernelParams}" >$out/cmdline
    '';
}
