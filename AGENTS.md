# Working on nixplore

This file is for people and agents who change the code of nixplore. How to *use*
nixplore as an agent is explained by `nixplore guide`.

## Layout

One Go program without generated code and without a JavaScript build.

| | |
| --- | --- |
| `cmd/nixplore` | main function |
| `internal/model` | a flake as data: units, options, disks; changes and their validation |
| `internal/gen` | writes the Nix code, the README and the manifest of a flake; `read.go` turns edited code back into settings |
| `internal/nixexpr` | prints, formats, checks and reads Nix expressions |
| `internal/catalog` | search index: packages, options and hardware profiles, in SQLite |
| `internal/known` | hand-written knowledge: channels, inputs, images, builders |
| `internal/vet` | finds mistakes without Nix, with fixes |
| `internal/wizard` | the wizards and their recipes |
| `internal/forge` | reads projects on GitHub and others to propose a package |
| `internal/hosting` | logs in at GitHub, GitLab and Codeberg and creates repositories there |
| `internal/mail` | sends messages |
| `internal/nix` | runs Nix and explains its errors |
| `internal/deploy` | connects over SSH; `install.sh` runs on other machines |
| `internal/cloud` | rents servers at Hetzner Cloud and DigitalOcean |
| `internal/runner` | makes a machine for each job on public servers, and runs Nix there |
| `internal/repo` | git repositories with the releases, mirrors |
| `internal/store`, `internal/jobs` | accounts, flakes and jobs in SQLite; job queue |
| `internal/app` | **every operation**, with permissions and descriptions |
| `internal/server` | website (htmx, templates in `ui/`), REST API, git, MCP |
| `internal/cli` | command line |
| `internal/agent` | texts for agents |
| `nix/`, `flake.nix` | package, NixOS module and its test, system and network of the virtual machines for builds |

## Rules

- A new feature is an operation in `internal/app` (see `op.go`). The website, the
  API, the command line and the MCP server call it from there. A test makes sure
  that each operation has a command and a tool.
- Messages say what is wrong and what to do about it, in simple words. An error is
  an `app.Problem` with one of the codes.
- The website works without JavaScript code in templates: htmx attributes, and
  `ui/static/app.js` for the few things htmx cannot do. It has to work on a phone
  and with a keyboard. `ui/static/editor.js` turns a `<textarea data-code="NAME">`
  into a code editor; it needs no library and no build.
- Pages follow changes made elsewhere: `s.live()` in `internal/server/web_live.go`
  notes what a page shows, before the page is loaded, and `app.js` draws it again.
  Requests that wait for news go through `a.hold()`, which limits them.
- Whatever the generator writes, `gen.Read` has to read back. It never guesses: it
  generates the file again and compares. `TestRecipesReadBack` does this for every
  recipe.
- The code of a flake is not trusted: whatever runs Nix on it goes through the
  pipeline, `p.nix()` in `internal/app`, and never through `a.Nix`.
- Nothing that costs money happens before the person confirmed the price.
- `install.sh` runs with any POSIX shell. Check it with `shellcheck -s sh`.
- Nothing may start `nixos-rebuild switch` or write outside of the data folder,
  except the operation `deploy`, which asks first.

## Tests

`go test ./...` needs no network. More tests run when a variable is set:

| | |
| --- | --- |
| `NIXPLORE_NIX_TESTS=1` | evaluates generated flakes with the Nix of this machine |
| `NIXPLORE_LIVE_TESTS=1` | reads real projects from GitHub, PyPI and others |
| `NIXPLORE_VM_TESTS=1` | starts the web applications of the wizard in virtual machines |
| `NIXPLORE_BUILD_SOCKET=…` | uses the virtual machines for builds behind this socket, with `NIXPLORE_BIN` as nixplore; `build-machine --open-network` runs in a container |

`go test ./internal/gen -update` accepts new output of the generator; read the
difference first. `nix flake check` builds the package, runs the tests and starts
the NixOS module in virtual machines.
