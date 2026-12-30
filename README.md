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
  colours and line numbers that points out mistakes when you save. Upload
  pictures, archives and other files that are not text.
- **Edit the generated code** as well: nixplore reads your changes back into the
  settings, so forms and code stay in step. What settings cannot express stays
  as you wrote it, in a file that nixplore does not touch any more.
- **Reuse** modules and packages of your other flakes, and of public ones on the
  same server, with one click.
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
nixplore search 'browser !firefox'  # also =name, ^start, end$, ~similar and |
nixplore add laptop ripgrep
nixplore set laptop services.openssh.enable true
nixplore check laptop
nixplore release create laptop
nixplore deploy plan laptop        # all ways to use it, with commands
nixplore watch laptop              # edits, releases and jobs as they happen
```

Open pages follow along: when an agent, a command or another window changes a
flake, its pages show it by themselves, and the output of a job appears while it
is written. A page never replaces something you are typing; it shows a message
with a button instead.

The website follows the light or dark mode of your computer. Under *Appearance* in
the settings you can choose one of them for all the time, other colors, among them
some for color blindness, and high contrast. The command line does it with
`nixplore account update --color-mode dark --theme dimmed --high-contrast`.

## Put a configuration on a machine

| | |
| --- | --- |
| **One command** | `nixplore link create laptop` prints a command for the other machine. It installs Nix when that is missing, asks before it changes something and reports back. Started from the NixOS live system it installs NixOS on the disks. |
| **SSH** | `nixplore deploy run laptop --host root@192.0.2.10` builds here or there and switches the machine. When it cannot be reached afterwards, it goes back to the old configuration on its own. |
| **New installation** | `nixplore deploy run laptop --method erase --host root@192.0.2.10` replaces whatever Linux runs there. |
| **Image** | `nixplore image laptop iso` builds an installer, or a disk for virtual machines and clouds. |
| **By hand** | Every flake has a README with the usual commands, such as `nixos-rebuild switch --flake`. |

The script behind the links also works alone, for any flake: `nixplore script`
prints it, and a running server has it at `/install.sh` and explains it at
`/docs/install`.

### A new server in the cloud

nixplore can rent the server as well, in your own account at Hetzner Cloud or
DigitalOcean:

```sh
nixplore cloud connect hetzner --token @token.txt
nixplore cloud sizes hetzner
nixplore cloud create NAME nixos/web --provider hetzner
```

The last command says what the server costs and asks before it rents anything. It
checks the configuration first, and deletes the server again when the installation
fails. `nixplore cloud servers` lists your servers and `nixplore cloud delete NAME`
deletes one. Changes are deployed over SSH, as to any other machine.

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
`member` edits and shares flakes. The role `builder` also runs Nix, for checks,
builds, releases and deployments. That runs the code of the flake, which can read
whatever the service can read. So give the role to people you trust, or let every
job run on a machine of its own.

The website has a privacy policy and terms of use, at `/docs/privacy` and
`/docs/terms`. Say in `services.nixplore.contact` who runs it, for example
`"Jane Doe <jane@example.org>"`. They only describe the program.
Read them before you let others in: they do not know what else happens on your server,
such as logs of the web server and backups, or what the law asks of you.

### Logging in with email, GitHub, Google and Microsoft

People can log in without a password, and connect their accounts for mirrors with
one click:

```nix
services.nixplore = {
  signUp = true; # everybody can create an account
  signUpRole = "member"; # or "builder", see the next section
  mail = {
    server = "smtp://nixplore%40example.org@mail.example.org:587";
    from = "nixplore@example.org";
    passwordFile = "/run/secrets/nixplore-mail";
  };
  clients.github = {
    id = "Ov23li…";
    secretFile = "/run/secrets/nixplore-github";
  };
  # The same for clients.google, clients.microsoft, clients.gitlab and clients.codeberg.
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

Google and Microsoft are only ways to log in. Make a client of the type web
application in the [Google Cloud console](https://console.cloud.google.com/apis/credentials),
and an app registration for accounts in any organizational directory and personal
accounts in [Microsoft Entra](https://entra.microsoft.com). The callback address
ends with `/login/google/callback` and `/login/microsoft/callback`.

Without `signUp` an administrator creates the accounts. With an email address,
`nixplore user create NAME --email ADDRESS`, people log in with a link or with the
GitHub or Google account that has this address. Google only counts for addresses
that it manages itself, at gmail.com or in a Google Workspace. Microsoft lets
others enter any address, so it never opens an existing account: people log in
another way first and connect Microsoft in the settings.

### Builds for everybody

With `signUpRole = "builder"` everybody with an account can check, build and
deploy. A server like this only starts when each job gets a machine of its
own, which is deleted when the job is over:

```nix
services.nixplore = {
  signUp = true;
  signUpRole = "builder";
  builds.on = "vm"; # or "hetzner" or "digitalocean"
  limits.minutes = 120; # of builds in 24 hours, for each account
};
```

- `vm` starts a virtual machine on the server, with 8 GiB of memory and 4 cores
  (`builds.memory`, `builds.cores`), for as many jobs at the same time as
  `services.nixplore.jobs` says. The server needs `/dev/kvm`: a rented server
  often has none, and a container needs the device passed through. Without it a
  machine is emulated, which is many times slower. No machine
  starts where the firewall of systemd does not work, as in many containers;
  `builds.ownNetwork` replaces it there, see below.
- `hetzner` and `digitalocean` rent a server for each job, which you pay by the
  hour. Put an API token into `builds.tokenFile`, best of a project that has
  nothing else in it, and set `limits.allMinutes`, so that you know what it costs
  at most. The servers are deleted, also those that were left over when nixplore
  was stopped. Look at the bill now and then all the same.

The machines reach the internet, but not the server and its network. When a flake uses
others of the same website, they get the archives of flakes through nixplore, and
nothing else of it.

These limits are the default with `signUpRole = "builder"`, and 0 switches one off:

| `limits.` | | |
| --- | --- | --- |
| `minutes` | 120 | minutes of builds in 24 hours for each account |
| `allMinutes` | 0 | the same for all accounts together |
| `jobMinutes` | 60 | minutes until a job is stopped |
| `jobs` | 1 | jobs of an account at the same time |
| `waiting` | 5 | jobs of an account that wait or run |
| `storage` | 10240 | MiB of flakes, uploads and images for each account |
| `keepDays` | 7 | days until images are deleted |
| `flakes` | 100 | flakes of each account |

Flakes and their releases never expire. Nix and quick jobs, such as pushing to a
mirror, have places of their own, and the oldest job that may run starts first. The
page of a job says how many go before it. When the service restarts, checks, builds,
releases and pushes that waited or ran start again; deployments do not.

GitHub answers only 60 questions an hour to a server that is not logged in. nixplore
finds the newest commits of inputs with git instead, which has no such limit, so
many people can check and update flakes without a token. Only the description and
the license of a project that somebody packages may be missing when it is reached.

`nixplore job usage` and the settings show what is left. An administrator can give
one account more with `nixplore user update NAME --minutes-per-day 600`, and has no
limits. `nixplore results delete FLAKE --history` makes room.

#### In a container

A container, such as one of Proxmox, needs two things for `builds.on = "vm"`:

- The device `/dev/kvm`. On Proxmox: `pct set ID --dev0 /dev/kvm,mode=0666`, and
  allow nesting.
- A network of its own for the machines, because the address filter of systemd has
  no effect in most containers. `builds.ownNetwork = true` makes one, and is the
  default when `boot.isContainer` is set. The machines then use IPv4 only and
  cannot send mail over port 25.

#### Without NixOS

The options of `nixplore serve` do the same as those of the module, see
`nixplore serve --help`. For `--build-on vm` the flake builds the systemd units that
start the machines, with a network of their own. They need Nix, a user and a group
`nixplore`, and a group `kvm`:

```sh
nix build .#build-service --out-link /nix/var/nix/gcroots/nixplore-build-service
cp /nix/var/nix/gcroots/nixplore-build-service/* /etc/systemd/system/
systemctl daemon-reload
systemctl enable --now nixplore-build.socket
nixplore serve --build-on vm --build-socket /run/nixplore-build.sock …
```

Repeat the first three commands after an update of nixplore.

### Secrets

Passwords are stored as hashes. Tokens of connected accounts and cloud providers,
and tokens and SSH keys of mirrors, are encrypted in the database. The key is made
on the first start: `secret.key` in the data folder. Do not put it into the same backup as the
database, or keep it in another place: `services.nixplore.keyFile` on NixOS, or
the variable `NIXPLORE_KEY_FILE`, name a file with at least 32 random characters.
Without the key these accounts and mirrors have to be connected again; everything
else keeps working.

## Development

`nix develop` has all tools. `go run ./cmd/nixplore serve --data /tmp/nixplore`
starts a server with its own data, and `go test ./...` runs the tests.
[AGENTS.md](AGENTS.md) describes how the code is organised.

## License

nixplore is free software under the [MIT License](LICENSE).

It is an independent project, not affiliated with or endorsed by the NixOS Foundation
or the Nix and NixOS projects.
