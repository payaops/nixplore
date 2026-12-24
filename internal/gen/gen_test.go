package gen

import (
	"flag"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"nixplore/internal/model"
	nx "nixplore/internal/nixexpr"
)

var update = flag.Bool("update", false, "rewrite golden files")

func full() *model.Flake {
	host := &model.Unit{Kind: model.NixOS, Name: "laptop", System: "x86_64-linux", Description: "Daily driver",
		Packages: []string{"git", "python3Packages.requests", "zen-browser#default"},
		Imports:  []string{"nixos-hardware#framework-13-7040-amd", "stylix", "self#base", "./extra.nix"},
		Overlays: []string{"rust-overlay"},
		Files: []model.File{{Path: "/etc/motd", Content: "hello"}, {Path: "/etc/a b", Content: "x"},
			{Path: "/var/lib/x.conf", Content: "y"}, {Path: "/etc/run.sh", Content: "#!/bin/sh\n", Executable: true}},
		Homes: []string{"kim"}, Images: []string{"iso", "qemu"},
		Disk: &model.Disk{Devices: []string{"/dev/disk/by-id/nvme-x"}, Filesystem: "btrfs", Encrypt: true, SwapGiB: 8},
	}
	host.Set("services.nginx.enable", true)
	host.Set(`services.nginx.virtualHosts."example.org".root`, "/srv/www")
	host.Set("networking.firewall.allowedTCPPorts", []int{80, 443})
	host.Set("services.openssh", nx.Raw("lib.mkIf config.services.nginx.enable { enable = true; }"))
	host.Set("services.openssh.settings.PasswordAuthentication", false).Priority = "force"
	host.Set("time.timeZone", "Europe/Berlin").Comment = "Where the machine lives"

	home := &model.Unit{Kind: model.Home, Name: "kim", Packages: []string{"ripgrep"},
		Files: []model.File{{Path: "~/.config/app/config.toml", Content: "a = 1\n"}, {Path: "bin/hi", Content: "echo hi", Executable: true}}}
	home.Set("programs.git.enable", true)
	other := &model.Unit{Kind: model.Home, Name: "kim@work", System: "aarch64-darwin"}

	base := &model.Unit{Kind: model.Module, Name: "base", Module: &model.ModuleSpec{Target: model.NixOS, Enable: "my.base"}, Packages: []string{"vim", "htop"}}
	base.Set("programs.zsh.enable", true)
	withInputs := &model.Unit{Kind: model.Module, Name: "themed", Module: &model.ModuleSpec{Target: model.Home}, Imports: []string{"catppuccin"}}
	withInputs.Set("catppuccin.enable", true)

	return &model.Flake{
		Name: "demo", Description: "Everything at once", Channel: "nixos-unstable", AllowUnfree: true, Insecure: []string{"olm-3.2.16"},
		Units: []*model.Unit{host, home, other,
			{Kind: model.Darwin, Name: "mac", Homes: nil, Packages: []string{"jq"}},
			{Kind: model.SystemManager, Name: "vps", Packages: []string{"htop"}, Files: []model.File{{Path: "/etc/x", Content: "1"}}},
			{Kind: model.Shell, Name: "default", Packages: []string{"go", "gopls"}, Shell: &model.ShellSpec{
				Env: map[string]string{"FOO": "b${a}r"}, Hook: "echo hi", Libs: []string{"zlib"},
				Scripts: []model.File{{Path: "db", Content: "echo ${X}"}}}},
			{Kind: model.Package, Name: "tool", Description: "A tool", Package: &model.PackageSpec{Builder: "go", Version: "1.0.0",
				Source: model.Source{Type: "github", Owner: "o", Repo: "r"}, License: "mit", Homepage: "https://example.org"}},
			{Kind: model.Package, Name: "hey", Package: &model.PackageSpec{Builder: "script", Script: "#!/bin/bash\necho \"$1\"", Inputs: []string{"jq"}}},
			base, withInputs,
		},
		Files: []model.File{{Path: "extra.nix", Content: "{\n  services.fwupd.enable = true;\n}\n"}},
	}
}

// writeTree stores a generated tree on disk for external tools.
func writeTree(t *testing.T, tree Tree) string {
	t.Helper()
	dir := t.TempDir()
	for _, f := range tree {
		p := filepath.Join(dir, f.Path)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(f.Content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func dump(tree Tree) string {
	var b strings.Builder
	for _, f := range tree {
		if f.Path == Manifest {
			continue
		}
		b.WriteString("==> " + f.Path + " <==\n" + f.Content + "\n")
	}
	return b.String()
}

func TestGolden(t *testing.T) {
	tree, err := Generate(full())
	if err != nil {
		t.Fatal(err)
	}
	got, golden := dump(tree), "testdata/full.golden"
	if *update {
		os.MkdirAll("testdata", 0o755)
		if err := os.WriteFile(golden, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(golden)
	if err != nil {
		t.Fatal(err)
	}
	if got != string(want) {
		t.Errorf("output changed; inspect it and run go test ./internal/gen -update\n%s", got)
	}
}

func TestManifestRoundTrip(t *testing.T) {
	tree, err := Generate(full())
	if err != nil {
		t.Fatal(err)
	}
	m, _ := tree.Get(Manifest)
	back, err := ParseManifest([]byte(m.Content))
	if err != nil {
		t.Fatal(err)
	}
	again, err := Generate(back)
	if err != nil {
		t.Fatal(err)
	}
	if dump(again) != dump(tree) {
		t.Error("regenerating from the manifest gives different code")
	}
}

// disks enumerates every combination the disk form can produce.
func disks() map[string]*model.Disk {
	out := map[string]*model.Disk{}
	for _, fs := range model.Filesystems {
		for _, fw := range []string{"uefi", "bios", "hybrid"} {
			for bits := 0; bits < 32; bits++ {
				d := &model.Disk{Filesystem: fs, Firmware: fw, Devices: []string{"/dev/vda"}}
				name := fs + "-" + fw
				if bits&1 != 0 {
					d.Encrypt, name = true, name+"-encrypted"
				}
				if bits&2 != 0 {
					d.Mirror, name = true, name+"-mirrored"
					d.Devices = append(d.Devices, "/dev/vdb")
				}
				if bits&4 != 0 {
					d.SwapGiB, name = 4, name+"-swap"
				}
				if bits&8 != 0 {
					d.Ephemeral, name = true, name+"-ephemeral"
				}
				if bits&16 != 0 {
					if fs == "btrfs" || fs == "zfs" || d.Ephemeral {
						continue
					}
					d.RootGiB, name = 20, name+"-home"
				}
				out[name] = d
			}
		}
	}
	return out
}

func TestGeneratedCodeIsClean(t *testing.T) {
	dirs := []string{}
	tree, err := Generate(full())
	if err != nil {
		t.Fatal(err)
	}
	dirs = append(dirs, writeTree(t, tree))
	all := &model.Flake{Name: "disks", Channel: "nixos-unstable"}
	for name, d := range disks() {
		if len(name) > 60 {
			t.Fatalf("host name %s is too long", name)
		}
		all.Units = append(all.Units, &model.Unit{Kind: model.NixOS, Name: name, Disk: d, DetectHardware: true})
	}
	if tree, err = Generate(all); err != nil {
		t.Fatal(err)
	}
	dirs = append(dirs, writeTree(t, tree))
	for _, dir := range dirs {
		for _, c := range [][]string{
			{"nixfmt", "--check"},
			{"nix-instantiate", "--parse"},
			{"deadnix", "--fail"},
			{"statix", "check"},
		} {
			bin, err := exec.LookPath(c[0])
			if err != nil {
				t.Logf("%s not installed, skipping", c[0])
				continue
			}
			args := c[1:]
			if c[0] == "statix" || c[0] == "deadnix" {
				args = append(args, dir)
			} else {
				filepath.WalkDir(dir, func(p string, _ os.DirEntry, _ error) error {
					if strings.HasSuffix(p, ".nix") {
						args = append(args, p)
					}
					return nil
				})
			}
			cmd := exec.Command(bin, args...)
			out, err := cmd.CombinedOutput()
			if err != nil {
				if len(out) > 4000 {
					out = out[len(out)-4000:]
				}
				t.Errorf("%s: %v\n%s", c[0], err, out)
			}
		}
	}
}

func TestInvalidModels(t *testing.T) {
	bad := map[string]func(*model.Flake){
		"flake name":       func(f *model.Flake) { f.Name = "Bad Name" },
		"multi-line title": func(f *model.Flake) { f.Description = "a\nb" },
		"placeholder":      func(f *model.Flake) { f.Units[0].Set("users.users.<name>.home", "x") },
		"escaping code":    func(f *model.Flake) { f.Units[0].Set("a.b", nx.Raw("1; c = 2")) },
		"package code":     func(f *model.Flake) { f.Units[0].Packages = []string{"git ]; x = ["} },
		"import code":      func(f *model.Flake) { f.Units[0].Imports = []string{"a b"} },
		"path escape":      func(f *model.Flake) { f.Files = []model.File{{Path: "../x"}} },
		"git internals":    func(f *model.Flake) { f.Files = []model.File{{Path: ".git/config"}} },
		"generated file":   func(f *model.Flake) { f.Files = []model.File{{Path: "flake.nix"}} },
		"file target":      func(f *model.Flake) { f.Units[0].Files = []model.File{{Path: `/etc/${x}`}} },
		"unknown input":    func(f *model.Flake) { f.Units[0].Imports = []string{"nope#x"} },
		"device":           func(f *model.Flake) { f.Units[0].Disk.Devices = []string{"/dev/../etc/passwd"} },
		"missing home":     func(f *model.Flake) { f.Units[0].Homes = []string{"ghost"} },
		"duplicate unit":   func(f *model.Flake) { f.Units = append(f.Units, f.Units[0]) },
		"mac host":         func(f *model.Flake) { f.Units[0].System = "aarch64-darwin" },
		"input url":        func(f *model.Flake) { f.Inputs = []model.Input{{Name: "x", URL: `a"; b = "`}} },
	}
	for name, mutate := range bad {
		f := full()
		mutate(f)
		if _, err := Generate(f); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
}
