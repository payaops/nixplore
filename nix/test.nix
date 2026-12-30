# Starts the service in a virtual machine and uses it from another one.
{
  name = "nixplore";

  nodes.server = { pkgs, ... }: {
    imports = [ ./module.nix ];
    virtualisation = {
      cores = 2;
      memorySize = 4096;
      diskSize = 4096;
    };
    # An address that is not private, like the one of a server on the internet.
    networking.interfaces.eth1.ipv4.addresses = [
      {
        address = "203.0.113.1";
        prefixLength = 24;
      }
    ];
    services.nixplore = {
      enable = true;
      listen = "0.0.0.0:7474";
      openFirewall = true;
      url = "http://server:7474";
      limits.storage = 500;
      admin = {
        name = "ada";
        passwordFile = "/etc/nixplore-password";
      };
      builds = {
        on = "vm";
        ownNetwork = true;
        memory = 1024;
        cores = 1;
        disk = 2;
      };
    };
    environment.systemPackages = [ pkgs.nftables ];
    environment.etc."nixplore-password".text = "correct horse battery";
    nix.settings.experimental-features = [
      "nix-command"
      "flakes"
    ];
  };

  nodes.client =
    { pkgs, ... }:
    {
      environment.systemPackages = [
        pkgs.git
        (pkgs.callPackage ./package.nix { })
      ];
      networking.interfaces.eth1.ipv4.addresses = [
        {
          address = "203.0.113.2";
          prefixLength = 24;
        }
      ];
      networking.firewall.allowedTCPPorts = [ 80 ];
      services.nginx = {
        enable = true;
        virtualHosts.default.locations."/".return = "200 hello";
      };
    };

  testScript = { nodes, ... }: ''
    import json

    start_all()
    server.wait_for_unit("nixplore.service")
    client.wait_for_unit("multi-user.target")
    client.wait_until_succeeds("curl -fsS http://server:7474/healthz", timeout=60)

    # Nobody gets in without the password.
    client.fail("curl -fsS -d name=ada -d password=wrong http://server:7474/login")

    with subtest("log in from the command line"):
        client.succeed("echo 'correct horse battery' | nixplore login http://server:7474 --user ada --name client")
        me = json.loads(client.succeed("nixplore --json account show"))
        assert me["name"] == "ada", me

    with subtest("make, publish and clone a flake"):
        client.succeed("nixplore wizard run devshell tools --create")
        client.succeed("nixplore add tools hello")
        assert "hello" in client.succeed("nixplore code tools shells/default/default.nix")
        client.succeed("nixplore share tools public")
        # Others see nothing before the first release.
        client.fail("curl -fsS http://server:7474/ada/tools")
        client.succeed("nixplore release create tools --until code")
        client.succeed("curl -fsS http://server:7474/ada/tools | grep tools >/dev/null")

    with subtest("use an uploaded file and a module of another flake"):
        client.succeed("head -c 5000 /dev/urandom > logo.png")
        client.succeed("nixplore file upload tools logo.png --path assets/logo.png")
        client.succeed("nixplore unit add tools module desk --target nixos")
        client.succeed("nixplore release create tools --until code")
        client.succeed("curl -fsS 'http://server:7474/ada/tools/code/assets/logo.png?raw=1' | cmp - logo.png")
        client.succeed("nixplore wizard run server web --create")
        client.succeed("nixplore module add web tools#desk")
        assert "inputs.tools.nixosModules.desk" in client.succeed("nixplore code web hosts/server/default.nix")

    with subtest("the network for builds leads to the internet only"):
        server.succeed("systemctl start nixplore-build-network.service")
        client.wait_for_open_port(80)
        private = "${nodes.client.networking.primaryIPAddress}"
        curl = "curl -fsS -o /dev/null --max-time 5 "
        inside = "ip netns exec nixplore-build " + curl
        server.succeed(inside + "http://203.0.113.2/")
        # Docker and some firewalls drop whatever they do not know.
        server.succeed("iptables -P FORWARD DROP")
        server.succeed(inside + "http://203.0.113.2/")
        for url in [
            f"http://{private}/",
            "http://203.0.113.1:7474/healthz",
            "http://127.0.0.1:7474/healthz",
        ]:
            server.succeed(curl + url)
            server.fail(inside + url)
        server.fail(inside + "http://10.231.77.1:7474/healthz")
        # The rules inside do not depend on those of the server.
        server.succeed("nft delete chain inet nixplore_build forward")
        server.succeed(inside + "http://203.0.113.2/")
        server.fail(inside + f"http://{private}/")
        server.succeed("systemctl restart nixplore-build-network.service")
        assert server.succeed("iptables -S FORWARD | grep -c nxb0").strip() == "2"
        server.succeed(inside + "http://203.0.113.2/")

    with subtest("a machine for a build starts and goes away"):
        server.succeed("install -d -o nixplore /tmp/k")
        server.succeed("runuser -u nixplore -- ssh-keygen -q -t ed25519 -N ''' -f /tmp/k/key")
        ssh = (
            "runuser -u nixplore -- ssh -i /tmp/k/key -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null "
            "-o 'ProxyCommand=nixplore build-machine --connect /run/nixplore-build.sock --key /tmp/k/key.pub' root@build-machine "
        )
        # It has the internet from the first moment.
        out = server.succeed(ssh + "'hostname && nix --version && curl -fsS --max-time 10 http://203.0.113.2/'", timeout=600)
        assert "build-machine" in out and "hello" in out, out
        server.wait_until_succeeds("test -z \"$(systemctl list-units --no-legend 'nixplore-build@*')\"", timeout=60)
        # Others cannot start one.
        server.fail("runuser -u nobody -- nixplore build-machine --connect /run/nixplore-build.sock --key /etc/hostname </dev/null")

    # The data of the service is private.
    server.succeed("test $(stat -c %a /var/lib/nixplore) = 700")
    print(server.succeed("systemd-analyze security nixplore.service | tail -n 1"))
  '';
}
