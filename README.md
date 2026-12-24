<img src="assets/icon.svg" width="64" height="64" alt="">

# nixplore

Created in [T3 Code](https://t3.codes).

nixplore makes Nix configurations and packages: in the browser, on the command
line and with AI agents. You search packages and options, or answer the
questions of a wizard. nixplore keeps your choices as data and writes an ordinary
flake from them, which you can read, publish and use without nixplore.

- **Search** nixpkgs, the options of NixOS, Home Manager, nix-darwin and
  system-manager, and the hardware profiles of nixos-hardware.
- **Put together** NixOS systems, Home Manager configurations, Macs, other Linux
  distributions, development shells, packages, modules, disk layouts and images,
  as many as you like in one flake.
- **Wizards** for desktops and window managers, web applications with a web
  server and a database, servers, images, shells and packages.
- **Check** everything on several levels: mistakes that can be seen at once,
  evaluation with Nix, a real build, and a start in a virtual machine.
- **Release** the code with its lock file, then build, download or install it.
- **Deploy** with one command on the machine itself, over SSH, or as a new
  installation that replaces the system of a machine.
- **Share** flakes in the browser, over git and as archives, and push releases to
  GitHub, Codeberg or any other git server.

## Start

You need [Nix](https://nixos.org/download) with flakes. In a copy of this
repository:

```sh
nix run . -- serve
```

It opens the website and logs you in. The first start downloads the search index,
which takes a few minutes; wizards and editing work without it. Everything is
stored in `~/.local/share/nixplore`.

The command line does the same as the website, with the same data:

```sh
nixplore new                       # answer a few questions
nixplore search ripgrep
nixplore add laptop ripgrep
nixplore set laptop services.openssh.enable true
nixplore check laptop
nixplore release create laptop
nixplore deploy plan laptop        # all ways to use it, with commands
```

## Put a configuration on a machine

| | |
| --- | --- |
| **One command** | `nixplore link create laptop` prints a command for the other machine. It installs Nix when that is missing, asks before it changes something and reports back. Started from the NixOS live system it installs NixOS on the disks. |
| **SSH** | `nixplore deploy run laptop --host root@192.0.2.10` builds here or there and switches the machine. When it cannot be reached afterwards, it goes back to the old configuration on its own. |
| **New installation** | `nixplore deploy run laptop --method erase --host root@192.0.2.10` replaces whatever Linux runs there. |
| **Image** | `nixplore image laptop iso` builds an installer, or a disk for virtual machines and clouds. |
| **By hand** | Every flake has a README with the usual commands, such as `nixos-rebuild switch --flake`. |

The script behind the links also works alone, for any flake: `nixplore script`
prints it, and a running server has it at `/install.sh`.

## Agents

Agents use the command line like people do, or connect over the Model Context
Protocol:

```sh
claude mcp add nixplore -- nixplore mcp
```

`nixplore guide` explains to them how to work. All commands print JSON with
`--json`, never ask questions with `--no-input`, and `nixplore api` lists every
operation with its schema. The same operations are available over HTTP at
`/api/v1/`, and over MCP at `/mcp`.

## A server for several people

With accounts, everybody has their own flakes and access tokens. On NixOS:

```nix
{
  inputs.nixplore.url = "git+https://example.org/nixplore.git";

  outputs = { nixpkgs, nixplore, ... }: {
    nixosConfigurations.server = nixpkgs.lib.nixosSystem {
      modules = [
        nixplore.nixosModules.default
        {
          services.nixplore = {
            enable = true;
            url = "https://nix.example.org";
            admin.passwordFile = "/run/secrets/nixplore";
          };
          services.nginx = {
            enable = true;
            recommendedProxySettings = true;
            virtualHosts."nix.example.org" = {
              enableACME = true;
              forceSSL = true;
              locations."/".proxyPass = "http://127.0.0.1:7474";
            };
          };
        }
      ];
    };
  };
}
```

Accounts are created in the settings or with `nixplore user create NAME`. The role
`member` edits and shares flakes. The role `builder` also runs Nix on the server,
for checks, builds and releases; a build runs the code of the flake there, so give
it to people you trust.

## Development

`nix develop` has all tools. `go run ./cmd/nixplore serve --data /tmp/nixplore`
starts a server with its own data, and `go test ./...` runs the tests.
[AGENTS.md](AGENTS.md) describes how the code is organised.
