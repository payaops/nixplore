package vet

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"nixplore/internal/catalog"
	"nixplore/internal/catalog/catalogtest"
	"nixplore/internal/model"
	nx "nixplore/internal/nixexpr"
)

// host returns a system without findings.
func host() *model.Unit {
	u := &model.Unit{Kind: model.NixOS, Name: "laptop", DetectHardware: true}
	u.Set("boot.loader.systemd-boot.enable", true)
	u.Set("users.users.sam.isNormalUser", true)
	u.Set("users.users.sam.hashedPassword", "$y$j9T$x")
	return u
}

func flake(units ...*model.Unit) *model.Flake {
	return &model.Flake{Name: "demo", Channel: "nixos-26.11", Units: units}
}

func codes(fs []Finding) []string {
	out := []string{}
	for _, f := range fs {
		out = append(out, f.Code)
	}
	slices.Sort(out)
	return out
}

func TestCleanConfiguration(t *testing.T) {
	cat := catalogtest.Open(t)
	u := host()
	u.Packages = []string{"git", "ripgrep", "vimPlugins.telescope-nvim"}
	u.Imports = []string{"nixos-hardware#framework-13-7040-amd"}
	u.Set("services.nginx.enable", true)
	u.Set("networking.firewall.allowedTCPPorts", []int{80, 443})
	u.Set(`services.nginx.virtualHosts."example.org"`, map[string]any{"root": "/srv", "locations": map[string]any{"/": map[string]any{"proxyPass": "http://localhost:1"}}})
	u.Set("boot.kernelPackages", nx.Raw("pkgs.linuxPackages_latest"))
	u.Set(`boot.kernel.sysctl."net.ipv4.ip_forward"`, 1)
	u.Set("services.grafana.settings.smtp.host", "localhost")
	home := &model.Unit{Kind: model.Home, Name: "sam"}
	home.Set("programs.git.enable", true)
	home.Set("programs.git.settings.user.name", "Sam")
	home.Set("xdg.configFile.\"x/y\".text", "z")
	mac := &model.Unit{Kind: model.Darwin, Name: "mac"}
	mac.Set("homebrew.casks", []string{"firefox"})
	mac.Set("system.primaryUser", "sam")
	vps := &model.Unit{Kind: model.SystemManager, Name: "vps", Packages: []string{"htop"}}
	vps.Set("services.nginx.enable", true)
	if fs := Run(t.Context(), cat, flake(u, home, mac, vps)); len(fs) != 0 {
		b, _ := json.MarshalIndent(fs, "", " ")
		t.Errorf("unexpected findings: %s", b)
	}
}

// TestFindings checks each rule and that its first fix resolves the finding.
func TestFindings(t *testing.T) {
	cat := catalogtest.Open(t)
	cases := []struct {
		name, code string
		noFix      bool
		edit       func(f *model.Flake, u *model.Unit)
	}{
		{"unknown package", "package-unknown", false, func(_ *model.Flake, u *model.Unit) { u.Packages = []string{"fierfox"} }},
		{"unfree", "package-unfree", false, func(_ *model.Flake, u *model.Unit) { u.Packages = []string{"discord"} }},
		{"needs a module", "package-module", false, func(f *model.Flake, u *model.Unit) { f.AllowUnfree = true; u.Packages = []string{"steam"} }},
		{"wrong platform", "package-platform", false, func(f *model.Flake, u *model.Unit) {
			f.AllowUnfree, u.System, u.Packages = true, "aarch64-linux", []string{"davinci-resolve"}
		}},
		{"shell for some platforms", "package-platform", false, func(f *model.Flake, _ *model.Unit) {
			f.AllowUnfree = true
			f.Units = []*model.Unit{{Kind: model.Shell, Name: "default", Packages: []string{"davinci-resolve", "ripgrep"}}}
		}},
		{"shell for no platform", "package-platform", false, func(f *model.Flake, _ *model.Unit) {
			f.AllowUnfree, f.Systems = true, []string{"aarch64-darwin"}
			f.Units = []*model.Unit{{Kind: model.Shell, Name: "default", Packages: []string{"davinci-resolve"}}}
		}},
		{"missing input", "input-missing", true, func(_ *model.Flake, u *model.Unit) { u.Packages = []string{"nope#default"} }},
		{"missing file", "file-missing", false, func(_ *model.Flake, u *model.Unit) { u.Imports = []string{"./extra.nix"} }},
		{"missing file of an option", "file-missing", false, func(f *model.Flake, u *model.Unit) {
			f.Files = []model.File{{Path: "assets/here.png", Content: "x"}}
			u.Set("environment.etc.a.source", map[string]string{"$nix": "../../assets/here.png"})
			u.Set("environment.etc.b.source", map[string]string{"$nix": "../../assets/gone.png"})
		}},
		{"broken file", "file-syntax", true, func(f *model.Flake, _ *model.Unit) {
			f.Files = []model.File{{Path: "notes.txt", Content: "}"}, {Path: "mine.nix", Content: "{ a = 1;"}}
		}},
		{"missing module", "module-missing", false, func(_ *model.Flake, u *model.Unit) { u.Imports = []string{"self#base"} }},
		{"hardware profile", "hardware-unknown", false, func(_ *model.Flake, u *model.Unit) { u.Imports = []string{"nixos-hardware#framework-13-7040"} }},
		{"misspelt option", "option-unknown", false, func(_ *model.Flake, u *model.Unit) { u.Set("services.nginx.enabel", true) }},
		{"misspelt nested option", "option-unknown", false, func(_ *model.Flake, u *model.Unit) { u.Set(`services.nginx.virtualHosts."a.b".rooot`, "/x") }},
		{"misspelt inside a value", "option-unknown", true, func(_ *model.Flake, u *model.Unit) {
			u.Set("services.nginx.virtualHosts", map[string]any{"a.b": map[string]any{"rooot": "/x"}})
		}},
		{"moved option", "option-unknown", false, func(_ *model.Flake, u *model.Unit) { u.Set("services.xserver.desktopManager.gnome.enable", true) }},
		{"option group", "option-group", false, func(_ *model.Flake, u *model.Unit) { u.Set("services.nginx", true) }},
		{"option group with a value", "option-group", true, func(_ *model.Flake, u *model.Unit) { u.Set("services.nginx", "x") }},
		{"text for a boolean", "option-type", false, func(_ *model.Flake, u *model.Unit) { u.Set("services.nginx.enable", "yes") }},
		{"a name for a list", "option-type", false, func(_ *model.Flake, u *model.Unit) { u.Set("users.users.sam.extraGroups", "wheel") }},
		{"wrong type inside a value", "option-type", false, func(_ *model.Flake, u *model.Unit) {
			u.Set("services.nginx.virtualHosts", map[string]any{"a.b": map[string]any{"forceSSL": "yes"}})
		}},
		{"hopeless type", "option-type", true, func(_ *model.Flake, u *model.Unit) { u.Set("services.nginx.enable", "maybe") }},
		{"module not imported", "option-module", false, func(_ *model.Flake, u *model.Unit) { u.Set("stylix.enable", true) }},
		{"no file system", "no-filesystem", false, func(_ *model.Flake, u *model.Unit) { u.DetectHardware = false }},
		{"no boot loader", "no-bootloader", false, func(_ *model.Flake, u *model.Unit) { u.Unset("boot.loader.systemd-boot.enable") }},
		{"image of a system with disks", "image-disk", false, func(_ *model.Flake, u *model.Unit) {
			u.Disk, u.Images = &model.Disk{Devices: []string{"/dev/disk/by-id/x"}}, []string{"iso", "qemu-efi"}
		}},
		{"image nobody can log in to", "no-login", true, func(_ *model.Flake, u *model.Unit) {
			u.Unset("users.users.sam.hashedPassword")
			u.DetectHardware, u.Images = false, []string{"iso", "iso-installer"}
		}},
		{"unstable disk name", "disk-name", true, func(_ *model.Flake, u *model.Unit) { u.Disk = &model.Disk{Devices: []string{"/dev/sda"}} }},
		{"nobody can log in", "no-login", true, func(_ *model.Flake, u *model.Unit) { u.Unset("users.users.sam.hashedPassword") }},
		{"clear text password", "password-plain", true, func(_ *model.Flake, u *model.Unit) { u.Set("users.users.sam.initialPassword", "x") }},
		{"user kind", "user-kind", false, func(_ *model.Flake, u *model.Unit) { u.Unset("users.users.sam.isNormalUser") }},
		{"ssh passwords", "ssh-passwords", false, func(_ *model.Flake, u *model.Unit) {
			u.Set("services.openssh.enable", true)
			u.Set("users.users.sam.openssh.authorizedKeys.keys", []string{"ssh-ed25519 AAAA"})
		}},
		{"closed web ports", "firewall-web", false, func(_ *model.Flake, u *model.Unit) {
			u.Set("services.caddy.enable", true)
			u.Set("networking.firewall.allowedTCPPorts", []int{22})
		}},
		{"acme terms", "acme-terms", false, func(_ *model.Flake, u *model.Unit) {
			u.Set("security.acme.defaults.email", "a@example.org")
			u.Set(`services.nginx.virtualHosts."a.b".enableACME`, true)
		}},
		{"acme email", "acme-email", true, func(_ *model.Flake, u *model.Unit) {
			u.Set("security.acme.acceptTerms", true)
			u.Set(`services.nginx.virtualHosts."a.b".enableACME`, true)
		}},
		{"secret", "secret-plain", true, func(_ *model.Flake, u *model.Unit) {
			u.Set("services.grafana.settings.security.admin_password", "hunter2")
		}},
		{"two wifi managers", "wifi-twice", false, func(_ *model.Flake, u *model.Unit) {
			u.Set("networking.networkmanager.enable", true)
			u.Set("users.users.sam.extraGroups", []string{"networkmanager"})
			u.Set("networking.wireless.enable", true)
		}},
		{"tlp on gnome", "power-twice", false, func(_ *model.Flake, u *model.Unit) {
			u.Set("services.desktopManager.gnome.enable", true)
			u.Set("services.tlp.enable", true)
		}},
		{"two desktops", "desktop-twice", false, func(_ *model.Flake, u *model.Unit) {
			u.Set("services.desktopManager.gnome.enable", true)
			u.Set("services.desktopManager.plasma6.enable", true)
		}},
		{"groups", "user-groups", false, func(_ *model.Flake, u *model.Unit) { u.Set("networking.networkmanager.enable", true) }},
		{"state version", "state-version", false, func(_ *model.Flake, u *model.Unit) { u.Set("system.stateVersion", "27.05") }},
		{"old channel", "channel-deprecated", false, func(f *model.Flake, _ *model.Unit) { f.Channel = "nixos-26.05" }},
		{"release mismatch", "input-release", false, func(f *model.Flake, _ *model.Unit) {
			f.Inputs = []model.Input{{Name: "home-manager", URL: "github:nix-community/home-manager"}}
		}},
		{"local input", "input-local", true, func(f *model.Flake, _ *model.Unit) { f.Inputs = []model.Input{{Name: "x", URL: "path:/x"}} }},
		{"darwin user", "darwin-primary-user", false, func(f *model.Flake, _ *model.Unit) {
			mac := &model.Unit{Kind: model.Darwin, Name: "mac", Homes: []string{"sam"}}
			mac.Set("homebrew.enable", true)
			f.Units = append(f.Units, mac, &model.Unit{Kind: model.Home, Name: "sam"})
		}},
		{"embedded home", "home-nixpkgs", true, func(f *model.Flake, u *model.Unit) {
			home := &model.Unit{Kind: model.Home, Name: "sam"}
			home.Set("nixpkgs.config.allowUnfree", true)
			u.Homes = []string{"sam"}
			f.Units = append(f.Units, home)
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := flake(host())
			c.edit(f, f.Units[0])
			if err := f.Validate(); err != nil {
				t.Fatal(err)
			}
			fs := Run(t.Context(), cat, f)
			if !slices.Equal(codes(fs), []string{c.code}) {
				t.Fatalf("got %+v, want only %s", fs, c.code)
			}
			if c.noFix {
				return
			}
			if len(fs[0].Fixes) == 0 {
				t.Fatalf("no fix for %+v", fs[0])
			}
			for _, fix := range fs[0].Fixes {
				fixed, _, err := f.Apply(fix.Changes)
				if err != nil {
					t.Fatalf("%s: %v", fix.Title, err)
				}
				if slices.Contains(codes(Run(t.Context(), cat, fixed)), c.code) {
					t.Errorf("%q does not resolve %s", fix.Title, c.code)
				}
			}
		})
	}
}

func TestWithoutIndex(t *testing.T) {
	u := host()
	u.Packages = []string{"whatever"}
	u.Set("some.option", 1)
	empty, err := catalog.Open(t.TempDir() + "/c.db")
	if err != nil {
		t.Fatal(err)
	}
	defer empty.Close()
	for _, cat := range []*catalog.Catalog{nil, empty} {
		if fs := Run(context.Background(), cat, flake(u)); len(fs) != 0 {
			t.Errorf("without an index nothing can be said: %+v", fs)
		}
	}
}

func TestForeignModules(t *testing.T) {
	cat := catalogtest.Open(t)
	u := host()
	u.Imports = []string{"foo#bar"}
	u.Set("services.foo.enable", true)
	u.Set("services.nginx.enabel", true)
	f := flake(u)
	f.Inputs = []model.Input{{Name: "foo", URL: "github:a/b"}}
	fs := Run(t.Context(), cat, f)
	if len(fs) != 1 || !strings.Contains(fs[0].Message, "services.nginx.enabel") {
		t.Errorf("only options of modules we know can be judged: %+v", fs)
	}
}
