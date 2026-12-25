
## Command line

Every operation is a command. `nixplore --help` lists them, and
`nixplore COMMAND --help` explains the options.

- Add `--json` to every command. The result is one JSON document on standard
  output, an error is `{"error": {…}}` on standard error.
- Nothing asks questions when standard input is not a terminal. Commands that
  delete something need `--yes`.
- Exit codes: 0 fine, 1 failed, 2 wrong input, 3 not found, 4 not allowed,
  5 conflict, 6 the flake has errors, 7 something is missing on this machine,
  8 a limit is reached, 130 interrupted. A change of an option that ends with 6 is saved, but its
  value or name is wrong.
- Commands that start a job wait for it. On a server, `--detach` returns at
  once, `nixplore job show ID --wait 60` waits for the end, and
  `nixplore job follow ID` prints the output as it comes.
- `nixplore watch FLAKE` prints edits, releases and jobs as they happen, no
  matter who caused them. With `--json` it prints the state at once; pass its
  `seen` as `--seen` to wait for the next change.
- `@file` reads a value from a file and `@-` from standard input.
- `nixplore api` lists all operations with their JSON schema, and
  `nixplore api NAME '{…}'` calls one directly.

```sh
nixplore list --json
nixplore wizard show webapp --json
nixplore wizard run webapp web --create --answer app=nextcloud --answer domain=cloud.example.org --json
nixplore options nginx virtualHosts --json
nixplore option services.nginx.virtualHosts.<name>.root --json
nixplore set web services.openssh.enable true --json
nixplore add web htop ripgrep --unit nixos/web --json
nixplore edit web --changes @changes.json --json
nixplore search 'browser !firefox' --json
nixplore file upload web logo.png --unit nixos/web --option services.nextcloud.settings.logo --json
nixplore module search nextcloud --json
nixplore module add web sam/tools#backup --unit nixos/web --json
nixplore vet web --json
nixplore validate web --json
nixplore release create web --notes "Add Nextcloud" --json
nixplore deploy plan web nixos/web --json
nixplore deploy run web nixos/web --host root@192.0.2.10 --json
```

Without a server the command line works on the files of this account; start one
on your own computer with `nixplore serve`. With `--server URL` or
`nixplore login URL` it works on a server.
