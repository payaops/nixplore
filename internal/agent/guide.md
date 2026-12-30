# nixplore for agents

nixplore keeps Nix configurations as structured data and generates the Nix code
from it. You change the data; the code, the flake inputs and the lock file
follow. You can also edit the generated code with `edit_file`: it is read back
into the data. Files that you change anywhere else are overwritten.

## Terms

- A **flake** has a name and contains units.
- A **unit** is written as `kind/name`: `nixos/laptop`, `home/sam`,
  `darwin/macbook`, `system-manager/server`, `devshell/default`,
  `package/hello`, `module/web`.
- A **release** is a saved version with its lock file, tagged `v1`, `v2`, …
  Machines and other people use releases, not the current state.
- A **job** is work that takes longer: checks, builds, releases, deployments.

## How to work

1. **Look around.** List the flakes, and show the one you work on.
2. **Start from a wizard** when there is one for the task: desktops, servers,
   web applications with a database, images, shells, packages. Show the wizard
   to see its questions, then run it with only the answers that differ from the
   defaults. This gives better results than setting every option yourself.
3. **Look options up** before you set them. The names and types come from the
   real module systems, do not guess them. When a package has options, enable
   its module instead of only installing the package.
4. **Edit** with a list of changes. Either all of them are made or none. The
   result lists the problems that the edit introduced; most have a fix that you
   can apply as it is.
5. **Check** up to the level you need. `vet` takes no time, `eval` finds almost
   every mistake in about a minute, `build` and `verify` really build and test.
6. **Release**, then **plan the deployment**. The plan lists every way to put a
   unit to use, with commands. Install links and the addresses for git and Nix
   need a server that the other machine can reach; deployments over SSH and
   archives do not.

Ask the person before you deploy, before you rent a server, before you delete
something and before you make a flake public. Creating a server in the cloud costs
money every month: without `confirm` nothing is created and the error says the
price. Tell it to the person, and confirm only when they agree. Never put passwords or keys into options or files: the
Nix store is readable by everybody on the machine. The wizards store passwords
as a hash.

## Changes

An edit is a JSON list. `unit` may be left out when the flake has one unit.

```json
[
  {"do": "set_option", "unit": "nixos/web", "path": "services.nginx.enable", "value": true},
  {"do": "set_option", "unit": "nixos/web", "path": "boot.kernelPackages", "value": {"$nix": "pkgs.linuxPackages_latest"}},
  {"do": "unset_option", "unit": "nixos/web", "path": "services.nginx.enable"},
  {"do": "add_packages", "unit": "nixos/web", "names": ["ripgrep", "python3Packages.requests"]},
  {"do": "add_imports", "unit": "nixos/web", "names": ["nixos-hardware#framework-13-7040-amd"]},
  {"do": "write_file", "unit": "home/sam", "path": ".config/app/config.toml", "content": "theme = \"dark\"\n"},
  {"do": "write_file", "unit": "flake", "path": "docs/notes.md", "content": "…"},
  {"do": "patch_unit", "unit": "nixos/web", "patch": {"disk": {"devices": ["/dev/sda"], "filesystem": "btrfs", "encrypt": true}}},
  {"do": "add_input", "name": "nixvim"},
  {"do": "patch_flake", "patch": {"allow_unfree": true}}
]
```

- Values are JSON. For a Nix expression use `{"$nix": "code"}`; `pkgs`, `lib`,
  `config` and `inputs` are in scope.
- Names such as `disko#default` mean "from the input disko". Inputs of
  well-known projects are added on their own.
- Files that are not text, such as pictures, are uploaded with the operation
  `upload_file`: into the repository, to a path of a unit, or as the value of an
  option. It can also unpack .zip and .tar.gz archives.
- Modules and packages of other flakes on this server are found with
  `search_modules` and added with `add_module`, which also adds the input. The
  other flake needs a release, and has to be public or shared by its secret link.
- `priority` is `default` or `force`, for `lib.mkDefault` and `lib.mkForce`.
- There are also `remove_packages`, `remove_imports`, `add_overlays`,
  `remove_overlays`, `delete_file`, `add_unit`, `remove_unit`, `rename_unit` and
  `remove_input`.

## Editing code

`edit_file` saves the complete text of a file in the repository, for example
`hosts/web/default.nix` or `flake.nix`. In a generated file, options, packages,
imports, overlays, the description and the inputs become settings again. The
layout is not kept.

When the code says more than settings can, such as `let … in` or a computed
import, nothing is saved and `unread` in the error lists the lines. Prefer one of
these:

1. Put that code into a file of its own with `write_file` and the unit `flake`,
   and import it with `add_imports` and `./modules/name.nix`.
2. Save with `"as": "own"`. nixplore stops writing the file, and changes to the
   settings behind it have no effect. The change `delete_file` for the unit
   `flake` gives the file back. Ask the person before you do this.

When only comments have no place, `"as": "settings"` saves without them.

## Waiting

To follow a job, call `get_job` with `wait`, and with `next` and `seen` of its
last answer as `from` and `seen`. It returns as soon as there is new output or a
step changes. With `wait` alone it returns when the job is finished.
While a job is `queued`, `queue` says what it waits for. Images do not stay
forever: the result of the job has `expires`, and `deleted` afterwards.
`watch_changes` does the same for edits, releases and jobs of a flake. Use it
when a person works on the same flake.

## Searching

The searches of packages and options look for words, and suggest similar names
when nothing matches. They also understand `=name` (exactly), `^start`, `end$`,
`!without`, `~similar`, `"a phrase"` and `|` between alternatives, such as
`=git | =mercurial` or `^services.nginx !virtualHosts`.

## Errors

Every error has a code: `invalid`, `not_found`, `conflict`, `rejected` (the
flake has errors), `forbidden`, `unauthorized`, `limited` (a limit of the
account or the server is reached, trying again at once does not help),
`unavailable` (something is missing on this machine) or `failed`. When Nix fails, `explanation` says what
it means, where it happened and what to do. Misspelt names come with
suggestions.
