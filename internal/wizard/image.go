package wizard

import (
	"slices"

	"nixplore/internal/known"
	"nixplore/internal/model"
)

// purposes maps what an image is for to the formats that make sense.
var purposes = map[string][]string{
	"server": {"qemu-efi", "qemu", "virtualbox", "vagrant-virtualbox", "vmware", "hyperv", "proxmox", "kubevirt", "lxc", "lxc-metadata", "proxmox-lxc",
		"amazon", "azure", "google-compute", "digital-ocean", "linode", "oci", "openstack", "openstack-zfs", "cloudstack", "raw-efi", "raw"},
	"desktop":   {"iso", "raw-efi", "qemu-efi", "virtualbox", "vmware", "hyperv"},
	"installer": {"iso-installer", "kexec"},
	"board":     {"sd-card"},
}

func imageChoices() []Choice {
	var out []Choice
	for _, im := range known.Images {
		var fits []string
		for _, p := range []string{"server", "desktop", "installer", "board"} {
			if slices.Contains(purposes[p], im.ID) {
				fits = append(fits, p)
			}
		}
		out = append(out, Choice{Value: im.ID, Label: im.Title, Help: im.Summary, Group: im.Group, ShowIf: when("purpose", fits...)})
	}
	return out
}

func completeDesktops() []Choice {
	var out []Choice
	for _, d := range desktops {
		if d.Group == full {
			c := d.Choice
			c.Group = ""
			out = append(out, c)
		}
	}
	return out
}

// toolkits are packages that help when a computer is in trouble.
var toolkits = []struct {
	Choice
	packages []string
}{
	{Choice{Value: "disks", Label: "Disks", Help: "Partitioning, file systems and the health of drives"},
		[]string{"parted", "gptfdisk", "smartmontools", "nvme-cli", "hdparm", "btrfs-progs", "xfsprogs", "f2fs-tools", "exfatprogs", "ntfs3g", "cryptsetup"}},
	{Choice{Value: "recovery", Label: "Data recovery", Help: "TestDisk, PhotoRec, ddrescue, partclone and Windows passwords"},
		[]string{"testdisk", "ddrescue", "partclone", "chntpw"}},
	{Choice{Value: "network", Label: "Network", Help: "Scanning, tracing and measuring"},
		[]string{"nmap", "tcpdump", "iperf3", "mtr", "dnsutils", "ethtool"}},
	{Choice{Value: "hardware", Label: "Hardware", Help: "Lists and stress-tests components"},
		[]string{"pciutils", "usbutils", "lshw", "dmidecode", "stress-ng", "fio", "lm_sensors"}},
	{Choice{Value: "files", Label: "Files and backups", Help: "rsync, rclone, restic and archives"},
		[]string{"rsync", "rclone", "restic", "sshfs", "file", "tree", "ncdu", "p7zip", "unzip", "tmux"}},
}

func init() {
	var tools []Choice
	for _, t := range toolkits {
		tools = append(tools, t.Choice)
	}
	account := userStep(true)
	account.ShowIf = unless("purpose", "installer")
	for i := range account.Fields {
		if account.Fields[i].ID == "user" {
			account.Fields[i].Presets = []Preset{{If: when("purpose", "desktop"), Value: "live"}}
		}
	}
	region := regionStep()
	region.ShowIf = nil
	server := when("purpose", "server", "board")
	register(&Wizard{
		ID: "image", Title: "Image", Icon: "archive", Group: whole, Kind: model.NixOS,
		Summary: "A NixOS image to boot: virtual machines, cloud servers, live USB sticks, installers and SD cards.",
		Steps: []Step{
			{ID: "image", Title: "Image", Fields: []Field{
				{ID: "purpose", Label: "What is it for?", Type: Select, Default: "server", Choices: []Choice{
					{Value: "server", Label: "Virtual machine or cloud server", Help: "A server that is ready as soon as it starts", Icon: "cloud"},
					{Value: "desktop", Label: "Live desktop", Help: "Starts from a USB stick and leaves the computer untouched", Icon: "device-desktop"},
					{Value: "installer", Label: "Installer and rescue stick", Help: "Installs NixOS or repairs other systems, also over SSH", Icon: "tools"},
					{Value: "board", Label: "Raspberry Pi and other ARM boards", Help: "Starts from an SD card", Icon: "cpu"},
				}},
				{ID: "formats", Label: "Formats", Type: Multi, Required: true, Choices: imageChoices(), Help: "All of them are built from the same configuration.",
					Default: []string{"qemu-efi"}, Presets: []Preset{
						{If: when("purpose", "desktop"), Value: []string{"iso"}},
						{If: when("purpose", "installer"), Value: []string{"iso-installer"}},
						{If: when("purpose", "board"), Value: []string{"sd-card"}},
					}},
				{ID: "host", Label: "Computer name", Type: Text, Check: "host", Required: true, Default: "nixos",
					Help: "The name of the image, and of the computers that run it."},
				func() Field { f := archField; f.ShowIf = unless("purpose", "board"); return f }(),
			}},
			{ID: "contents", Title: "Contents", Fields: []Field{
				{ID: "desktop", Label: "Desktop", Type: Select, Default: "gnome", Choices: completeDesktops(), ShowIf: when("purpose", "desktop")},
				{ID: "apps", Label: "Applications", Type: Multi, Default: []string{"firefox"}, Choices: appChoices(), ShowIf: when("purpose", "desktop")},
				{ID: "services", Label: "What should it run?", Type: Multi, Choices: serviceChoices(), ShowIf: server, Help: "Choose nothing for a minimal server."},
				{ID: "tools", Label: "Tools", Type: Multi, Default: []string{"disks", "recovery", "network"}, Choices: tools, ShowIf: when("purpose", "installer")},
				{ID: "root_keys", Label: "SSH keys that may log in as root", Type: Lines, Check: "sshkey", ShowIf: when("purpose", "installer"), Placeholder: "ssh-ed25519 AAAA… you@laptop",
					Help: "One per line. With a key you can install NixOS on the computer from here."},
				{ID: "packages", Label: "More packages", Type: Packages, Help: "Anything from nixpkgs."},
			}},
			account,
			region,
		},
		build: buildImage,
	})
}

func buildImage(b *build) error {
	purpose := b.Str("purpose")
	u := b.add(model.NixOS, b.Str("host"))
	b.u = u
	u.Images = b.List("formats")
	if arch := b.Str("arch"); arch != "" && arch != "x86_64-linux" {
		u.System = arch
	}
	b.region()
	b.account()

	switch purpose {
	case "desktop":
		u.Description = "Live system with a desktop"
		for _, d := range desktops {
			if d.Value == b.Str("desktop") {
				d.enable(b)
			}
		}
		b.graphics()
		b.sound()
		b.fonts()
		on(u, "networking.networkmanager.enable", "hardware.enableRedistributableFirmware")
		b.groups("networkmanager", "video")
		on(u, "services.displayManager.autoLogin.enable")
		u.Set("services.displayManager.autoLogin.user", b.Str("user"))
		if b.Str("password") == "" { // nothing to type for sudo
			u.Set("security.sudo.wheelNeedsPassword", false).Comment = "The account of the live system has no password"
		}
		if slices.Contains(u.Images, "iso") {
			u.Set("image.modules.iso.isoImage", map[string]any{"makeEfiBootable": true, "makeUsbBootable": true, "appendToMenuLabel": " Live"})
			on(u, "image.modules.iso.hardware.enableAllHardware")
		}
		b.install(b.List("apps"))
	case "installer":
		u.Description = "Installer and rescue system"
		if keys := b.List("root_keys"); len(keys) > 0 {
			u.Set("users.users.root.openssh.authorizedKeys.keys", keys)
		}
		for _, t := range toolkits {
			if b.Has("tools", t.Value) {
				u.AddPackages(t.packages...)
			}
		}
		note(u, "The live system logs in as `nixos` without a password. `sudo` does not ask for one either.")
	default:
		u.Description = "Server image"
		b.sshd()
		if o := u.Option("services.openssh.settings.PermitRootLogin"); b.Str("password") != "" || len(b.List("ssh_keys")) > 0 {
			o.Priority = "force"
			o.Comment = "Cloud images allow root to log in with the key of the provider, there is an account for that"
		} else {
			u.Unset("services.openssh.settings.PermitRootLogin") // the key of the provider is the only way in
		}
		b.maintenance()
		u.AddPackages("git", "htop")
		if b.Str("password") == "" {
			u.Set("security.sudo.wheelNeedsPassword", false).Comment = "The administrator logs in with an SSH key and has no password"
			if len(b.List("ssh_keys")) == 0 {
				b.res.Next = append(b.res.Next, "Nobody can log in yet. Add an SSH key or a password to the account "+b.Str("user")+".")
			}
		}
		if slices.ContainsFunc(u.Images, func(im string) bool { return im == "qemu" || im == "qemu-efi" || im == "proxmox" }) {
			on(u, "services.qemuGuest.enable")
		}
		for _, s := range services {
			if b.Has("services", s.Value) {
				s.enable(b)
			}
		}
	}
	if purpose == "board" {
		u.Description = "NixOS for an ARM board"
		u.System = "aarch64-linux"
		// The same layout as on the card, so that the running board can be
		// updated with nixos-rebuild.
		u.Set(`fileSystems."/"`, map[string]any{"device": "/dev/disk/by-label/NIXOS_SD", "fsType": "ext4"})
		u.Set("boot.loader.grub.enable", false)
		on(u, "boot.loader.generic-extlinux-compatible.enable")
		b.res.Next = append(b.res.Next, "Building for ARM needs an ARM computer, or `boot.binfmt.emulatedSystems = [ \"aarch64-linux\" ];` on a NixOS machine.")
	}
	u.AddPackages(b.List("packages")...)
	return nil
}
