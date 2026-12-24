package app

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"nixplore/internal/gen"
	"nixplore/internal/model"
	"nixplore/internal/nix"
	"nixplore/internal/store"
)

// verify checks the result of a build: the contents of the store, and whether
// it works.
func (p *pipeline) verify(ctx context.Context, u *model.Unit, log func(string)) (string, error) {
	p.mu.Lock()
	out := p.results[u.Ref()].Out
	p.mu.Unlock()
	log("Checking the store paths of " + out)
	if err := p.nix().Verify(ctx, out, log); err != nil {
		return "", err
	}
	note := "store paths are intact"
	var more string
	var err error
	switch u.Kind {
	case model.NixOS:
		if p.images[u.Ref()] == "" {
			more, err = p.boot(ctx, u, log)
		}
	case model.Package:
		more, err = p.rebuild(ctx, u, log)
	case model.Shell:
		more, err = p.enter(ctx, u, log)
	}
	if err != nil {
		return "", err
	}
	if more != "" {
		note += ", " + more
	}
	p.set(u, func(r *store.UnitResult) { r.Verified = true })
	return note, nil
}

// rebuild builds a package again and compares the results.
func (p *pipeline) rebuild(ctx context.Context, u *model.Unit, log func(string)) (string, error) {
	log("Building the package a second time")
	_, err := p.nix().Run(ctx, nix.Command{Args: []string{"build", "--rebuild", "--no-link", "path:" + p.dir + "#" + p.attr(ctx, u)}, Log: log})
	if err == nil {
		return "builds the same every time", nil
	}
	if ctx.Err() == nil && strings.Contains(err.Error(), "may not be deterministic") {
		return "does not build the same every time", nil // worth knowing, but it works
	}
	return "", err
}

// enter starts a development shell once.
func (p *pipeline) enter(ctx context.Context, u *model.Unit, log func(string)) (string, error) {
	home := filepath.Join(p.dir, ".home")
	if err := os.MkdirAll(home, 0o700); err != nil {
		return "", err
	}
	if err := p.push(ctx, p.dir); err != nil {
		return "", err
	}
	limited, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	log("Entering the shell")
	_, err := p.nix().Run(limited, nix.Command{Args: []string{"develop", "--ignore-environment", "--keep", "HOME", "path:" + p.dir + "#" + p.attr(ctx, u), "--command", "true"},
		Dir: home, Env: []string{"HOME=" + home}, Log: log})
	if err != nil && ctx.Err() == nil && limited.Err() != nil {
		return "", problem(Failed, "the shell does not start within two minutes, look at its start script")
	}
	return "the shell starts", err
}

// boot starts a system in a virtual machine and waits until it is up. Disks,
// boot loader and hardware are replaced by those of the virtual machine.
func (p *pipeline) boot(ctx context.Context, u *model.Unit, log func(string)) (string, error) {
	if s := gen.System(p.f.Doc, u); s != p.nix().System(ctx) {
		return "not started because it is made for " + s, nil
	}
	if !p.has(ctx, "/dev/kvm") {
		return "not started because this machine has no KVM", nil
	}
	log("Starting the system in a virtual machine")
	var report []string
	_, err := p.nix().Run(ctx, nix.Command{Args: []string{"build", "--impure", "--no-link", "--print-build-logs", "--expr", BootTest(p.dir, u)}, Log: func(l string) {
		log(l)
		if _, s, ok := strings.Cut(l, "nixplore: "); ok && !strings.Contains(l, "print(") {
			report = append(report, s)
		}
	}})
	if err != nil {
		return "", err
	}
	note := "starts in a virtual machine"
	if len(report) > 0 && report[0] != "" {
		note += ", but these services failed: " + report[0]
	}
	return note, nil
}

// BootTest is an expression that builds a test which starts a system.
func BootTest(dir string, u *model.Unit) string {
	extra := ""
	if u.Disk != nil && u.Disk.Ephemeral {
		// The disk with the persistent files does not exist here.
		extra = `virtualisation.fileSystems."/persist" = { device = "none"; fsType = "tmpfs"; neededForBoot = true; };`
	}
	return fmt.Sprintf(`let
  flake = builtins.getFlake "path:%s";
  system = builtins.currentSystem;
  pkgs = import flake.inputs.nixpkgs { inherit system; config.allowUnfree = true; };
in
pkgs.testers.runNixOSTest {
  name = "nixplore-%s";
  node.specialArgs.inputs = flake.inputs // { self = flake; };
  node.pkgsReadOnly = false;
  nodes.machine = { lib, ... }: {
    imports = [ (flake + "/%s") ];
    virtualisation = { memorySize = 3072; cores = 4; diskSize = 8192; };
    boot.loader = {
      systemd-boot.enable = lib.mkForce false;
      grub.enable = lib.mkForce false;
      generic-extlinux-compatible.enable = lib.mkForce false;
    };
    boot.zfs.extraPools = lib.mkForce [ ];
    %s
  };
  testScript = ''
    machine.start()
    machine.wait_for_unit("multi-user.target", timeout=600)
    machine.sleep(5)
    failed = machine.succeed("systemctl --failed --plain --no-legend | cut -d' ' -f1").split()
    print("nixplore: " + ", ".join(failed))
    if failed:
        print(machine.succeed("journalctl -b --no-pager -p warning -n 60"))
  '';
}`, dir, u.Name, gen.Dir(u), extra)
}
