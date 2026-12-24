package vet

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"nixplore/internal/catalog"
	"nixplore/internal/gen"
	"nixplore/internal/known"
	"nixplore/internal/model"
	"nixplore/internal/nixexpr"
)

func hasPrefix(u *model.Unit, prefixes ...string) bool {
	return slices.ContainsFunc(u.Options, func(o model.Option) bool {
		return slices.ContainsFunc(prefixes, func(p string) bool {
			return o.Path == strings.TrimSuffix(p, ".") || strings.HasPrefix(o.Path, p)
		})
	})
}

func imports(u *model.Unit, input string) bool {
	return slices.ContainsFunc(u.Imports, func(r string) bool {
		ref := model.ParseRef(r)
		return ref.Input == input || ref.Input == "" && ref.Attr == input
	})
}

func text(u *model.Unit, path string) string {
	var s string
	if o := u.Option(path); o != nil {
		json.Unmarshal(o.Value, &s)
	}
	return s
}

func contains(u *model.Unit, path string, want any) bool {
	var l []any
	if o := u.Option(path); o != nil {
		json.Unmarshal(o.Value, &l)
	}
	return slices.ContainsFunc(l, func(x any) bool { return fmt.Sprint(x) == fmt.Sprint(want) })
}

func isFalse(u *model.Unit, path string) bool {
	o := u.Option(path)
	return o != nil && string(o.Value) == "false"
}

// Users returns the accounts a NixOS unit declares, sorted by appearance.
func Users(u *model.Unit) []string {
	var out []string
	for _, o := range u.Options {
		p := catalog.Segments(o.Path)
		if len(p) >= 3 && p[0] == "users" && p[1] == "users" && !slices.Contains(out, p[2]) {
			out = append(out, p[2])
		}
	}
	return out
}

func (c *checker) nixos(u *model.Unit) {
	ref := u.Ref()
	own := !slices.ContainsFunc(u.Imports, func(r string) bool { // files we cannot look into
		return strings.HasPrefix(r, "./") || strings.HasPrefix(r, "self#")
	})
	container := u.Enabled("boot.isContainer") || imports(u, "nixos-wsl") || imports(u, "microvm")

	if own && !container && u.Disk == nil && !u.DetectHardware && u.HardwareConfig == "" && !hasPrefix(u, "fileSystems.") && len(u.Images) == 0 {
		c.add(Finding{Severity: Error, Code: "no-filesystem", Unit: ref, Message: "Nothing says where / is stored. Choose a disk layout, or let the target machine report its hardware.",
			Fixes: []Fix{change("Detect the hardware on the target machine", patch("patch_unit", ref, map[string]any{"detect_hardware": true}))}})
	}
	if own && !container && u.Disk == nil && (u.DetectHardware || u.HardwareConfig != "") && !hasPrefix(u, "boot.loader.") && !imports(u, "lanzaboote") && !imports(u, "nixos-hardware") {
		c.add(Finding{Severity: Error, Code: "no-bootloader", Unit: ref, Message: "No boot loader is configured, so the machine would not start.",
			Fixes: []Fix{change("Use systemd-boot (UEFI)", set(u, "boot.loader.systemd-boot.enable", true), set(u, "boot.loader.efi.canTouchEfiVariables", true)),
				change("Use GRUB (legacy BIOS, /dev/sda)", set(u, "boot.loader.grub.enable", true), set(u, "boot.loader.grub.device", "/dev/sda"))}})
	}
	if u.HasRoot() {
		var keep, clash []string
		for _, id := range u.Images {
			if im, ok := known.ImageByID(id); ok && !im.KeepsDisks() {
				clash = append(clash, id)
			} else {
				keep = append(keep, id)
			}
		}
		if len(clash) > 0 {
			c.add(Finding{Severity: Error, Code: "image-disk", Unit: ref, Where: strings.Join(clash, ", "),
				Message: fmt.Sprintf("Images of this kind have their own partitions, which contradict the disks of this system. Build them when you need them instead, without the disks of the system: nixplore image %s %s", c.f.Name, clash[0]),
				Fixes:   []Fix{change("Remove the image", patch("patch_unit", ref, map[string]any{"images": append([]string{}, keep...)}))}})
		}
	}
	if u.Disk != nil && u.Disk.Custom == "" {
		for _, d := range u.Disk.Devices {
			if regexp.MustCompile(`^/dev/(sd[a-z]|nvme\d+n\d+)$`).MatchString(d) {
				c.add(Finding{Severity: Info, Code: "disk-name", Unit: ref, Where: d,
					Message: fmt.Sprintf("%s can mean another disk when some are added. A name below /dev/disk/by-id/ always means the same one. When you choose a disk during the installation, its permanent name is put here.", d)})
			}
		}
	}
	c.login(u)
	c.web(u)
	c.secrets(u)
	c.stateVersion(u, "system.stateVersion")
	c.combinations(u)
}

func (c *checker) stateVersion(u *model.Unit, path string) {
	v := text(u, path)
	if release := known.Release(effectiveChannel(c.f)); v != "" && v > release {
		c.add(Finding{Severity: Error, Code: "state-version", Unit: u.Ref(), Where: path,
			Message: fmt.Sprintf("%s is %s, but %s is only at %s.", path, v, effectiveChannel(c.f), release),
			Fixes:   []Fix{change("Use "+release, set(u, path, release))}})
	}
}

func (c *checker) login(u *model.Unit) {
	ref := u.Ref()
	users := Users(u)
	secret := func(user string) bool {
		base := "users.users." + nixexpr.AttrName(user) + "."
		return hasPrefix(u, base+"hashedPassword", base+"initialPassword", base+"password", base+"initialHashedPassword", base+"openssh")
	}
	canLogin := slices.ContainsFunc(users, secret) || hasPrefix(u, "services.getty.autologinUser", "services.displayManager.autoLogin.user", "wsl.defaultUser")
	if !canLogin && len(u.Imports) == 0 {
		message := "No account has a password or SSH key. That is fine when you set passwords with the NixOS installer, but after a remote install nobody could log in."
		if gen.ImageOnly(u) {
			message = "No account has a password or SSH key, so nobody can log in to the image."
			canLogin = !slices.ContainsFunc(u.Images, func(id string) bool { im, _ := known.ImageByID(id); return !im.LogsIn() })
		}
		if !canLogin {
			c.add(Finding{Severity: Warning, Code: "no-login", Unit: ref, Message: message})
		}
	}
	for _, name := range users {
		base := "users.users." + nixexpr.AttrName(name)
		for _, p := range []string{".password", ".initialPassword"} {
			if text(u, base+p) != "" {
				c.add(Finding{Severity: Warning, Code: "password-plain", Unit: ref, Where: base + p,
					Message: "This password is stored in clear text, in the repository and in the world-readable Nix store. Use hashedPassword with the output of mkpasswd instead."})
			}
		}
		if name != "root" && !hasPrefix(u, base+".isNormalUser", base+".isSystemUser") && !slices.ContainsFunc(u.Homes, func(h string) bool {
			home := c.f.Unit(model.Home, h)
			return home != nil && home.User() == name
		}) && u.Option(base) == nil && !u.Enabled("services."+nixexpr.AttrName(name)+".enable") { // modules create their own accounts
			c.add(Finding{Severity: Error, Code: "user-kind", Unit: ref, Where: base,
				Message: fmt.Sprintf("NixOS needs to know whether %s is a person or a service account.", name),
				Fixes:   []Fix{change("A person", set(u, base+".isNormalUser", true)), change("A service", set(u, base+".isSystemUser", true), set(u, base+".group", name), set(u, "users.groups."+nixexpr.AttrName(name), map[string]any{}))}})
		}
	}
	if u.Enabled("services.openssh.enable") && !isFalse(u, "services.openssh.settings.PasswordAuthentication") {
		keys := slices.ContainsFunc(users, func(n string) bool {
			return hasPrefix(u, "users.users."+nixexpr.AttrName(n)+".openssh.authorizedKeys.keys")
		})
		if keys {
			c.add(Finding{Severity: Info, Code: "ssh-passwords", Unit: ref, Where: "services.openssh.settings.PasswordAuthentication",
				Message: "SSH accepts passwords although you have added keys. Turning passwords off stops guessing attacks.",
				Fixes:   []Fix{change("Only allow keys", set(u, "services.openssh.settings.PasswordAuthentication", false))}})
		}
	}
}

func (c *checker) web(u *model.Unit) {
	ref := u.Ref()
	server := ""
	for _, s := range []string{"services.nginx.enable", "services.caddy.enable", "services.httpd.enable", "services.traefik.enable"} {
		if u.Enabled(s) {
			server = s
		}
	}
	if server != "" && !isFalse(u, "networking.firewall.enable") && !strings.Contains(string(raw(u, "networking.firewall.allowedTCPPorts")), nixexpr.RawKey) {
		open := contains(u, "networking.firewall.allowedTCPPorts", 80) || contains(u, "networking.firewall.allowedTCPPorts", 443) ||
			hasPrefix(u, "networking.firewall.interfaces.", "networking.firewall.trustedInterfaces", "services.traefik.staticConfigOptions") ||
			u.Enabled("services.caddy.openFirewall") || u.Enabled("services.nginx.openFirewall")
		if !open {
			ports := []any{}
			if o := u.Option("networking.firewall.allowedTCPPorts"); o != nil {
				json.Unmarshal(o.Value, &ports)
			}
			c.add(Finding{Severity: Warning, Code: "firewall-web", Unit: ref, Where: "networking.firewall.allowedTCPPorts",
				Message: "The web server is running, but the firewall blocks HTTP and HTTPS from other machines.",
				Fixes:   []Fix{change("Open ports 80 and 443", set(u, "networking.firewall.allowedTCPPorts", append(ports, 80, 443)))}})
		}
	}
	acme := slices.ContainsFunc(u.Options, func(o model.Option) bool {
		return strings.HasSuffix(o.Path, ".enableACME") && string(o.Value) == "true" || strings.HasPrefix(o.Path, "security.acme.certs.")
	})
	if acme && !u.Enabled("security.acme.acceptTerms") {
		c.add(Finding{Severity: Error, Code: "acme-terms", Unit: ref, Where: "security.acme.acceptTerms",
			Message: "Let's Encrypt certificates need your agreement to its terms of service: https://letsencrypt.org/repository/",
			Fixes:   []Fix{change("I accept the terms", set(u, "security.acme.acceptTerms", true))}})
	}
	if acme && !hasPrefix(u, "security.acme.defaults.email", "security.acme.certs.") {
		c.add(Finding{Severity: Error, Code: "acme-email", Unit: ref, Where: "security.acme.defaults.email",
			Message: "Set security.acme.defaults.email to an address that receives certificate expiry notices."})
	}
}

func raw(u *model.Unit, path string) json.RawMessage {
	if o := u.Option(path); o != nil {
		return o.Value
	}
	return nil
}

var (
	secretName = regexp.MustCompile(`(?i)(password|passwd|secret|token|api_?key|private_?key|passphrase|credential)s?$`)
	notSecret  = regexp.MustCompile(`(?i)(file|path|dir|command|cmd|hash|hashed\w*|enable|allow\w*|require\w*|age|length|algorithm|url|type|authentication|resetToken|mode)$`)
)

// secrets warns about literal secrets, which end up readable for every
// account of the machine and in the repository.
func (c *checker) secrets(u *model.Unit) {
	for _, o := range u.Options {
		p := catalog.Segments(o.Path)
		last := p[len(p)-1]
		if p[0] == "users" || !secretName.MatchString(last) || notSecret.MatchString(last) {
			continue
		}
		if v := text(u, o.Path); v != "" && !strings.HasPrefix(v, "/") && !strings.Contains(v, "$") {
			c.add(Finding{Severity: Warning, Code: "secret-plain", Unit: u.Ref(), Where: o.Path,
				Message: fmt.Sprintf("%s holds a secret in clear text. Everyone who can read the repository or the Nix store can see it. Look for an option ending in File, or use sops-nix or agenix.", o.Path)})
		}
	}
}

// combinations lists settings that NixOS refuses to combine or that do not
// work well together.
func (c *checker) combinations(u *model.Unit) {
	ref := u.Ref()
	both := func(a, b, code, message string, fixes ...Fix) {
		if u.Enabled(a) && u.Enabled(b) {
			if fixes == nil {
				fixes = []Fix{change("Turn off "+strings.TrimSuffix(b, ".enable"), set(u, b, false))}
			}
			c.add(Finding{Severity: Error, Code: code, Unit: ref, Where: b, Message: message, Fixes: fixes})
		}
	}
	both("networking.networkmanager.enable", "networking.wireless.enable", "wifi-twice", "NetworkManager already manages Wi-Fi, it cannot run together with networking.wireless.")
	both("services.pipewire.enable", "services.pulseaudio.enable", "audio-twice", "PipeWire replaces PulseAudio, only one of them can run.")
	both("services.tlp.enable", "services.power-profiles-daemon.enable", "power-twice", "TLP and power-profiles-daemon both manage power saving, only one of them can run.")
	both("boot.loader.systemd-boot.enable", "boot.loader.grub.enable", "loader-twice", "Two boot loaders are enabled.")
	if isFalse(u, "services.power-profiles-daemon.enable") || !u.Enabled("services.tlp.enable") {
		// nothing to do
	} else if u.Enabled("services.desktopManager.gnome.enable") || u.Enabled("services.desktopManager.plasma6.enable") || u.Enabled("services.desktopManager.cosmic.enable") {
		c.add(Finding{Severity: Error, Code: "power-twice", Unit: ref, Where: "services.tlp.enable",
			Message: "The desktop turns on power-profiles-daemon, which cannot run together with TLP.",
			Fixes: []Fix{change("Keep TLP", set(u, "services.power-profiles-daemon.enable", false)),
				change("Keep power profiles", set(u, "services.tlp.enable", false))}})
	}
	if u.Enabled("services.desktopManager.gnome.enable") && u.Enabled("services.desktopManager.plasma6.enable") && u.Option("programs.ssh.askPassword") == nil {
		c.add(Finding{Severity: Error, Code: "desktop-twice", Unit: ref, Where: "programs.ssh.askPassword",
			Message: "GNOME and Plasma each bring their own SSH password dialog, choose one.",
			Fixes: []Fix{change("Use the GNOME dialog", set(u, "programs.ssh.askPassword", nixexpr.Raw(`"${pkgs.seahorse}/libexec/seahorse/ssh-askpass"`))),
				change("Use the Plasma dialog", set(u, "programs.ssh.askPassword", nixexpr.Raw("lib.getExe pkgs.kdePackages.ksshaskpass")))}})
	}
	managers := 0
	for _, m := range []string{"services.displayManager.gdm.enable", "services.displayManager.sddm.enable", "services.displayManager.ly.enable", "services.greetd.enable", "services.xserver.displayManager.lightdm.enable", "services.displayManager.cosmic-greeter.enable"} {
		if u.Enabled(m) {
			managers++
		}
	}
	if managers > 1 {
		c.add(Finding{Severity: Error, Code: "greeter-twice", Unit: ref, Message: "More than one login screen is enabled, keep only one of them."})
	}
	for _, name := range Users(u) {
		base := "users.users." + nixexpr.AttrName(name)
		if !u.Enabled(base + ".isNormalUser") {
			continue
		}
		var missing []string
		for option, group := range map[string]string{"networking.networkmanager.enable": "networkmanager", "virtualisation.libvirtd.enable": "libvirtd", "programs.wireshark.enable": "wireshark"} {
			if u.Enabled(option) && !contains(u, base+".extraGroups", group) && !contains(u, "users.groups."+group+".members", name) {
				missing = append(missing, group)
			}
		}
		slices.Sort(missing)
		if o := u.Option(base + ".extraGroups"); len(missing) > 0 && (o == nil || !strings.Contains(string(o.Value), nixexpr.RawKey)) {
			groups := []any{}
			if o != nil {
				json.Unmarshal(o.Value, &groups)
			}
			for _, g := range missing {
				groups = append(groups, g)
			}
			c.add(Finding{Severity: Info, Code: "user-groups", Unit: ref, Where: base + ".extraGroups",
				Message: fmt.Sprintf("%s is not in the group %s and cannot use what you enabled without sudo.", name, strings.Join(missing, ", ")),
				Fixes:   []Fix{change("Add "+strings.Join(missing, ", "), set(u, base+".extraGroups", groups))}})
		}
	}
}

func (c *checker) darwin(u *model.Unit) {
	c.secrets(u)
	if hasPrefix(u, "homebrew.", "system.defaults.") && u.Option("system.primaryUser") == nil {
		f := Finding{Severity: Error, Code: "darwin-primary-user", Unit: u.Ref(), Where: "system.primaryUser",
			Message: "Homebrew and macOS defaults belong to one account. Set system.primaryUser to its name."}
		if len(u.Homes) == 1 {
			if home := c.f.Unit(model.Home, u.Homes[0]); home != nil {
				f.Fixes = []Fix{change("Use "+home.User(), set(u, "system.primaryUser", home.User()))}
			}
		}
		c.add(f)
	}
}

func (c *checker) home(u *model.Unit) {
	c.secrets(u)
	c.stateVersion(u, "home.stateVersion")
	embedded := slices.ContainsFunc(c.f.Units, func(x *model.Unit) bool { return slices.Contains(x.Homes, u.Name) })
	if embedded && hasPrefix(u, "nixpkgs.") {
		c.add(Finding{Severity: Warning, Code: "home-nixpkgs", Unit: u.Ref(), Where: "nixpkgs",
			Message: "This home configuration uses the packages of its system, so nixpkgs settings have no effect here. Set them on the system instead."})
	}
}

func (c *checker) recipe(u *model.Unit) {
	p := u.Package
	if p == nil || p.Builder == "script" {
		return
	}
	if p.Source.Type != "local" && p.Source.Hash == "" {
		c.add(Finding{Severity: Info, Code: "package-hash", Unit: u.Ref(), Where: "source.hash",
			Message: "The hash of the source is not known yet. nixplore fills it in when you build the package."})
	}
	needsDeps := p.Builder == "rust" || p.Builder == "node" || p.Builder == "go" && !p.NoDeps
	if needsDeps && p.DepsHash == "" {
		c.add(Finding{Severity: Info, Code: "package-deps-hash", Unit: u.Ref(), Where: "deps_hash",
			Message: "The hash of the dependencies is not known yet. nixplore fills it in when you build the package."})
	}
	if u.Description == "" {
		c.add(Finding{Severity: Info, Code: "package-description", Unit: u.Ref(), Message: "Add a short description, so that others know what the package does."})
	}
	if p.License == "" {
		c.add(Finding{Severity: Info, Code: "package-license", Unit: u.Ref(), Message: "Add the license of the software, so that others know what they may do with it."})
	}
}
