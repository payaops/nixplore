package wizard

import (
	"strings"

	"nixplore/internal/model"
	nx "nixplore/internal/nixexpr"
)

// newMachine hides questions when the wizard extends an existing system.
var newMachine = Cond{Field: targetUnit, Is: []string{""}}

func also(cs []Cond, more ...Cond) []Cond { return append(append([]Cond{}, cs...), more...) }

var shells = []Choice{
	{Value: "bash", Label: "Bash", Help: "The standard shell"},
	{Value: "zsh", Label: "Zsh", Help: "With suggestions and syntax highlighting"},
	{Value: "fish", Label: "Fish", Help: "Friendly, works well without configuration"},
}

func hostField(def string) Field {
	return Field{ID: "host", Label: "Computer name", Type: Text, Check: "host", Required: true, Default: def,
		Help: "Shown on your network. You also use it to install and update this system."}
}

var archField = Field{ID: "arch", Label: "Processor", Type: Select, Default: "x86_64-linux", Advanced: true, Choices: []Choice{
	{Value: "x86_64-linux", Label: "Intel or AMD (x86-64)"},
	{Value: "aarch64-linux", Label: "ARM (aarch64)", Help: "Raspberry Pi, Ampere, Graviton"},
}}

func regionStep() Step {
	return Step{ID: "region", Title: "Region", ShowIf: []Cond{newMachine}, Fields: []Field{
		{ID: "timezone", Label: "Time zone", Type: Text, List: "timezones", Default: "UTC", Required: true},
		{ID: "locale", Label: "Language and formats", Type: Text, List: "locales", Default: "en_US.UTF-8", Required: true},
		{ID: "keyboard", Label: "Keyboard layout", Type: Text, List: "keyboards", Default: "us", Required: true,
			Help: "Add a variant after a colon, for example us:intl."},
	}}
}

func userStep(server bool) Step {
	s := Step{ID: "user", Title: "Your account", ShowIf: []Cond{newMachine}, Fields: []Field{
		{ID: "user", Label: "User name", Type: Text, Check: "user", Required: true, Placeholder: "sam", Default: map[bool]string{true: "admin"}[server]},
		{ID: "fullname", Label: "Full name", Type: Text, Advanced: server},
		{ID: "password", Label: "Password", Type: Password, Required: !server,
			Help: "Only a yescrypt hash of it is stored."},
		{ID: "ssh_keys", Label: "SSH public keys", Type: Lines, Check: "sshkey", Advanced: !server, Placeholder: "ssh-ed25519 AAAA… you@laptop",
			Help: "One per line. Needed to log in over the network."},
		{ID: "shell", Label: "Shell", Type: Select, Default: "bash", Choices: shells, Advanced: server},
	}}
	if server {
		s.Help = "The administrator account. Give it an SSH key, a password, or both."
	}
	return s
}

// diskStep asks where NixOS goes.
func diskStep(server bool) Step {
	erase := when("disk", "erase")
	firmware := "uefi"
	if server {
		firmware = "hybrid" // many rented servers still start with a BIOS
	}
	return Step{ID: "disk", Title: "Disk", ShowIf: []Cond{newMachine}, Fields: []Field{
		{ID: "disk", Label: "Where should NixOS go?", Type: Select, Default: "erase", Choices: []Choice{
			{Value: "erase", Label: "Erase a disk and use all of it", Help: "nixplore partitions and formats it during the installation", Icon: "alert"},
			{Value: "keep", Label: "Partitions that exist already", Help: "NixOS is already installed, or you partition the disk yourself", Icon: "server"},
		}},
		{ID: "disk_device", Label: "Disk", Type: Text, Check: "device", Default: "/dev/sda", Required: true, ShowIf: erase,
			Help: "Everything on it will be deleted. NVMe drives are usually /dev/nvme0n1, virtual machines often have /dev/vda. The installer lists the disks and lets you choose another one."},
		{ID: "disk_fs", Label: "File system", Type: Select, Default: "ext4", ShowIf: erase, Choices: []Choice{
			{Value: "ext4", Label: "ext4", Help: "Simple and dependable"},
			{Value: "btrfs", Label: "Btrfs", Help: "Snapshots and compression"},
			{Value: "xfs", Label: "XFS", Help: "Fast with large files"},
			{Value: "f2fs", Label: "F2FS", Help: "Made for flash storage"},
			{Value: "zfs", Label: "ZFS", Help: "Snapshots, checksums, self-healing"},
		}},
		{ID: "disk_encrypt", Label: "Encrypt the disk", Type: Bool, Default: false, ShowIf: erase,
			Help: "Asks for a passphrase on every start. On a server you need access to its console for that."},
		{ID: "disk_swap", Label: "Swap in GiB", Type: Number, Default: 0, ShowIf: erase, Advanced: true,
			Help: "0 for none, compressed swap in memory is used either way. Hibernation needs as much as you have memory."},
		{ID: "disk_firmware", Label: "Firmware", Type: Select, Default: firmware, ShowIf: erase, Advanced: true, Choices: []Choice{
			{Value: "uefi", Label: "UEFI", Help: "Computers made after 2012"},
			{Value: "bios", Label: "Legacy BIOS", Help: "Older computers and some cloud servers"},
			{Value: "hybrid", Label: "Both", Help: "When you do not know which one the machine has"},
		}},
		{ID: "disk_mirror", Label: "Mirror to a second disk", Type: Bool, Default: false, ShowIf: erase, Advanced: true,
			Help: "Keeps working when one of the disks fails. Starting without it takes a few minutes."},
		{ID: "disk_device2", Label: "Second disk", Type: Text, Check: "device", Default: "/dev/sdb", Required: true, ShowIf: also(erase, when("disk_mirror", "true")...), Advanced: true},
		{ID: "disk_ephemeral", Label: "Start with an empty / on every boot", Type: Bool, Default: false, ShowIf: erase, Advanced: true,
			Help: "Keeps only /home, /nix and a list of paths. Everything else has to be configured or it is gone after a restart."},
		{ID: "bootloader", Label: "Boot loader", Type: Select, Default: "systemd-boot", ShowIf: when("disk", "keep"), Choices: []Choice{
			{Value: "systemd-boot", Label: "systemd-boot", Help: "Computers with UEFI"},
			{Value: "grub", Label: "GRUB on a disk", Help: "Computers with legacy BIOS"},
		}},
		{ID: "grub_device", Label: "Disk to start from", Type: Text, Check: "device", Default: "/dev/sda", Required: true, ShowIf: also(when("disk", "keep"), when("bootloader", "grub")...)},
	}}
}

// machine creates or reuses the NixOS unit and applies the shared answers.
func (b *build) machine() *model.Unit {
	if b.existing {
		return b.u
	}
	u := b.add(model.NixOS, b.Str("host"))
	b.u = u
	if arch := b.Str("arch"); arch != "" && arch != "x86_64-linux" {
		u.System = arch
	}
	b.region()
	b.account()
	b.disk()
	return u
}

func (b *build) region() {
	if tz := b.Str("timezone"); tz != "" {
		b.u.Set("time.timeZone", tz)
	}
	if l := b.Str("locale"); l != "" {
		b.u.Set("i18n.defaultLocale", l)
	}
	if k := b.Str("keyboard"); k != "" && k != "us" {
		layout, variant, _ := strings.Cut(k, ":")
		b.u.Set("services.xserver.xkb.layout", layout)
		if variant != "" {
			b.u.Set("services.xserver.xkb.variant", variant)
		}
		b.u.Set("console.useXkbConfig", true).Comment = "Same layout on the text console"
	}
}

func (b *build) account() {
	name := b.Str("user")
	if name == "" {
		return
	}
	b.u.Set(userPath(name, "isNormalUser"), true)
	if n := b.Str("fullname"); n != "" {
		b.u.Set(userPath(name, "description"), n)
	}
	b.u.Set(userPath(name, "extraGroups"), []string{"wheel"})
	if h := b.Str("password"); h != "" {
		b.u.Set(userPath(name, "hashedPassword"), h)
	}
	if keys := b.List("ssh_keys"); len(keys) > 0 {
		b.u.Set(userPath(name, "openssh.authorizedKeys.keys"), keys)
	}
	b.loginShell(name)
}

func (b *build) loginShell(name string) {
	switch b.Str("shell") {
	case "zsh":
		on(b.u, "programs.zsh.enable", "programs.zsh.autosuggestions.enable", "programs.zsh.syntaxHighlighting.enable")
		b.u.Set(userPath(name, "shell"), pkg("zsh"))
	case "fish":
		on(b.u, "programs.fish.enable")
		b.u.Set(userPath(name, "shell"), pkg("fish"))
	}
}

func (b *build) disk() {
	b.u.DetectHardware = true
	if b.Str("disk") == "keep" {
		if b.Str("bootloader") == "grub" {
			on(b.u, "boot.loader.grub.enable")
			b.u.Set("boot.loader.grub.device", b.Str("grub_device"))
		} else {
			on(b.u, "boot.loader.systemd-boot.enable", "boot.loader.efi.canTouchEfiVariables")
			b.u.Set("boot.loader.systemd-boot.configurationLimit", 10)
		}
		return
	}
	d := &model.Disk{Devices: []string{b.Str("disk_device")}, Filesystem: b.Str("disk_fs"), Firmware: b.Str("disk_firmware"),
		Encrypt: b.Bool("disk_encrypt"), SwapGiB: b.Int("disk_swap"), Ephemeral: b.Bool("disk_ephemeral")}
	if b.Bool("disk_mirror") {
		d.Mirror = true
		d.Devices = append(d.Devices, b.Str("disk_device2"))
	}
	b.u.Disk = d
}

// maintenance keeps the machine tidy.
func (b *build) maintenance() {
	b.u.Set("nix.gc.automatic", true).Comment = "Delete old generations and unused packages every week"
	b.u.Set("nix.gc.dates", "weekly")
	b.u.Set("nix.gc.options", "--delete-older-than 30d")
	b.u.Set("nix.settings.auto-optimise-store", true)
	if !b.Has("features", "nozram") {
		b.u.Set("zramSwap.enable", true)
	}
}

// sshd enables remote access with sensible restrictions.
func (b *build) sshd() {
	on(b.u, "services.openssh.enable")
	b.u.Set("services.openssh.settings.PermitRootLogin", "no")
	if len(b.List("ssh_keys")) > 0 {
		b.u.Set("services.openssh.settings.PasswordAuthentication", false)
		b.u.Set("services.openssh.settings.KbdInteractiveAuthentication", false)
	}
}

func quoteNix(s string) string { return nx.Quote(s) }
