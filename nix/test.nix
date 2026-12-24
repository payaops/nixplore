# Starts the service in a virtual machine and uses it from another one.
{
  name = "nixplore";

  nodes.server = {
    imports = [ ./module.nix ];
    services.nixplore = {
      enable = true;
      listen = "0.0.0.0:7474";
      openFirewall = true;
      url = "http://server:7474";
      admin = {
        name = "ada";
        passwordFile = "/etc/nixplore-password";
      };
    };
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
    };

  testScript = ''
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
        client.succeed("curl -fsS http://server:7474/ada/tools | grep -q tools")

    # The data of the service is private.
    server.succeed("test $(stat -c %a /var/lib/nixplore) = 700")
    print(server.succeed("systemd-analyze security nixplore.service | tail -n 1"))
  '';
}
