<img src="assets/icon.svg" width="64" height="64" alt="">

# nixplore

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
- **Write** your own Nix modules and other files in the browser, in an editor with
  colours and line numbers that points out mistakes when you save.
- **Check** everything on several levels: mistakes that can be seen at once,
  evaluation with Nix, a real build, and a start in a virtual machine.
- **Release** the code with its lock file, then build, download or install it.
- **Deploy** with one command on the machine itself, over SSH, or as a new
  installation that replaces the system of a machine.
- **Share** flakes in the browser, over git and as archives, and push releases to
  GitHub, GitLab, Codeberg or any other git server.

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

## Mirrors

nixplore pushes releases to other git servers. It creates the repository itself
when you connect your account at GitHub, GitLab or Codeberg, in the settings of
the website or with an access token:

```sh
nixplore account connect github --token @token.txt
nixplore mirror create laptop github        # private, --public for everybody
nixplore mirror add laptop git@example.org:me/laptop.git   # any other server
```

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

### Logging in with email and GitHub

People can log in without a password, and connect their accounts for mirrors with
one click:

```nix
services.nixplore = {
  signUp = true; # everybody can create an account with the role member
  mail = {
    server = "smtp://nixplore%40example.org@mail.example.org:587";
    from = "nixplore@example.org";
    passwordFile = "/run/secrets/nixplore-mail";
  };
  clients.github = {
    id = "Ov23li…";
    secretFile = "/run/secrets/nixplore-github";
  };
  # The same for clients.gitlab and clients.codeberg.
};
```

Register an OAuth application at
[GitHub](https://github.com/settings/developers),
[GitLab](https://gitlab.com/-/user_settings/applications) (scopes `api` and
`read_user`) or [Codeberg](https://codeberg.org/user/settings/applications). The
callback address is `https://nix.example.org/login/github/callback`, and the same
with `gitlab` or `codeberg`. GitHub is also a way to log in; GitLab and Codeberg
are only used for mirrors. Codeberg cannot limit what an application may do, so a
connection gives nixplore access to the whole account there; an access token can
be limited.

Without `signUp` an administrator creates the accounts. With an email address,
`nixplore user create NAME --email ADDRESS`, people log in with a link or with the
GitHub account that has this address. 
### Secrets

Passwords are stored as hashes. Tokens of connected accounts, and tokens and SSH
keys of mirrors, are encrypted in the database. The key is made on the first
start: `secret.key` in the data folder. Do not put it into the same backup as the
database, or keep it in another place: `services.nixplore.keyFile` on NixOS, or
the variable `NIXPLORE_KEY_FILE`, name a file with at least 32 random characters.
Without the key these accounts and mirrors have to be connected again; everything
else keeps working.

## Development

`nix develop` has all tools. `go run ./cmd/nixplore serve --data /tmp/nixplore`
starts a server with its own data, and `go test ./...` runs the tests.
[AGENTS.md](AGENTS.md) describes how the code is organised.
