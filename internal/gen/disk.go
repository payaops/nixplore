package gen

import (
	"fmt"
	"strings"

	"nixplore/internal/model"
	nx "nixplore/internal/nixexpr"
)

func size(gib int) nx.Expr { return nx.Str(fmt.Sprintf("%dG", gib)) }

func attr(k string, v nx.Expr) nx.Binding { return nx.Bind(v, k) }

func mount(format, at string, opts ...string) nx.Attrs {
	a := nx.Set(attr("type", nx.Str("filesystem")), attr("format", nx.Str(format)), attr("mountpoint", nx.Str(at)))
	if len(opts) > 0 {
		a.Bindings = append(a.Bindings, attr("mountOptions", nx.Strings(opts)))
	}
	return a
}

// persistRoot is where state lives when / is kept in memory.
func persistRoot(d *model.Disk) string {
	if d.Filesystem == "btrfs" || d.Filesystem == "zfs" {
		return "/persist"
	}
	return "/nix/persist"
}

// layout composes a disk from independent layers, outermost first:
// partitions, RAID, LUKS, LVM, file system.
type layout struct {
	*model.Disk
	lvm bool
}

func newLayout(d *model.Disk) layout {
	plain := d.Filesystem != "btrfs" && d.Filesystem != "zfs"
	stacked := d.Encrypt || d.Mirror
	return layout{d, plain && stacked && (d.SwapGiB > 0 || d.RootGiB > 0)}
}

// KeyFile holds the passphrase of encrypted disks while they are formatted.
const KeyFile = "/tmp/secret.key"

// DiskName is the name of a disk in the generated layout.
func DiskName(d *model.Disk, i int) string {
	if d.Mirror {
		return fmt.Sprintf("disk%d", i+1)
	}
	return "main"
}

// diskConfig renders disko.nix.
func diskConfig(d *model.Disk) nx.Expr {
	if d.Custom != "" {
		return nx.Raw(d.Custom)
	}
	l := newLayout(d)
	disks := nx.Attrs{}
	for i, dev := range d.Devices {
		disks.Bindings = append(disks.Bindings, attr(DiskName(d, i), nx.Set(
			attr("type", nx.Str("disk")),
			attr("device", nx.Str(dev)),
			attr("content", nx.Set(
				attr("type", nx.Str("gpt")),
				attr("partitions", l.partitions(i)),
			)),
		)))
	}
	devices := nx.Set(attr("disk", disks))
	add := func(b nx.Binding) { devices.Bindings = append(devices.Bindings, b) }
	if d.Mirror && d.Filesystem != "zfs" {
		add(nx.Bind(nx.Set(
			attr("type", nx.Str("mdadm")),
			attr("level", nx.Int(1)),
			attr("content", l.sealed()),
		), "mdadm", "root"))
	}
	if l.lvm {
		add(nx.Bind(l.volumes(), "lvm_vg", "pool"))
	}
	if d.Filesystem == "zfs" {
		add(nx.Bind(l.zpool(), "zpool", "zroot"))
	}
	if d.Ephemeral {
		add(nx.Bind(nx.Set(
			attr("fsType", nx.Str("tmpfs")),
			attr("mountOptions", nx.Strings([]string{"defaults", "size=25%", "mode=755"})),
		), "nodev", "/"))
	}
	nx.Space(devices.Bindings)
	return nx.Set(nx.Bind(devices, "disko", "devices"))
}

func (l layout) partitions(i int) nx.Attrs {
	var ps []nx.Binding
	boot := "/boot"
	if i > 0 {
		boot = "/boot-fallback"
	}
	// The system has to start when this disk is broken.
	vfat := []string{"umask=0077"}
	var ext4 []string
	if l.Mirror {
		vfat, ext4 = append(vfat, "nofail"), []string{"nofail"}
	}
	if l.Firmware != "uefi" {
		ps = append(ps, nx.Binding{Path: []string{"grub"}, Comment: "Holds GRUB when booting in legacy BIOS mode", Value: nx.Set(
			attr("size", nx.Str("1M")), attr("type", nx.Str("EF02")))})
	}
	if l.Firmware == "bios" {
		ps = append(ps, attr("boot", nx.Set(attr("size", nx.Str("1G")), attr("content", mount("ext4", boot, ext4...)))))
	} else {
		ps = append(ps, attr("ESP", nx.Set(attr("size", nx.Str("1G")), attr("type", nx.Str("EF00")),
			attr("content", mount("vfat", boot, vfat...)))))
	}
	if l.SwapGiB > 0 && !l.swapInside() {
		swap := nx.Set(attr("type", nx.Str("swap")))
		if l.Encrypt {
			swap.Bindings = append(swap.Bindings, attr("randomEncryption", nx.Bool(true)))
		} else {
			swap.Bindings = append(swap.Bindings, attr("discardPolicy", nx.Str("both")))
			if !l.Mirror {
				swap.Bindings = append(swap.Bindings, nx.Binding{Path: []string{"resumeDevice"}, Value: nx.Bool(true),
					Comment: "Allows hibernation"})
			}
		}
		if l.Mirror {
			swap.Bindings = append(swap.Bindings, attr("mountOptions", nx.Strings([]string{"nofail", "x-systemd.device-timeout=30s"})))
		}
		ps = append(ps, attr("swap", nx.Set(attr("size", size(l.SwapGiB)), attr("content", swap))))
	}

	rest := func(name string, content nx.Expr) {
		ps = append(ps, attr(name, nx.Set(attr("size", nx.Str("100%")), attr("content", content))))
	}
	switch {
	case l.Filesystem == "zfs":
		rest("zfs", nx.Set(attr("type", nx.Str("zfs")), attr("pool", nx.Str("zroot"))))
	case l.Mirror:
		// Btrfs has its own mirroring, but does not start without help when a
		// disk is missing. On top of Linux RAID it does.
		rest("raid", nx.Set(attr("type", nx.Str("mdraid")), attr("name", nx.Str("root"))))
	case l.Encrypt:
		rest("luks", l.sealed())
	case l.RootGiB > 0 && !l.Ephemeral:
		ps = append(ps, attr("root", nx.Set(attr("size", size(l.RootGiB)), attr("content", mount(l.Filesystem, "/")))))
		rest("home", mount(l.Filesystem, "/home"))
	default:
		rest("root", l.filesystem())
	}
	nx.Space(ps)
	return nx.Attrs{Bindings: ps}
}

// swapInside reports whether swap lives on the root volume rather than on its
// own partition. Swap files do not work on ZFS.
func (l layout) swapInside() bool {
	return l.lvm || l.Filesystem == "btrfs"
}

// sealed wraps the inner layers in LUKS when encryption is on.
func (l layout) sealed() nx.Expr {
	inner := l.filesystem()
	if l.lvm {
		inner = nx.Set(attr("type", nx.Str("lvm_pv")), attr("vg", nx.Str("pool")))
	}
	if !l.Encrypt {
		return inner
	}
	return nx.Set(
		attr("type", nx.Str("luks")),
		attr("name", nx.Str("cryptroot")),
		nx.Binding{Path: []string{"passwordFile"}, Value: nx.Str(KeyFile), Comment: "Read during the installation. Every start asks for the passphrase"},
		nx.Binding{Path: []string{"settings", "allowDiscards"}, Value: nx.Bool(true)},
		attr("content", inner),
	)
}

func (l layout) filesystem() nx.Attrs {
	if l.Filesystem == "btrfs" {
		return l.btrfs()
	}
	if l.Ephemeral {
		return mount(l.Filesystem, "/nix")
	}
	return mount(l.Filesystem, "/")
}

func (l layout) volumes() nx.Attrs {
	var lvs []nx.Binding
	if l.SwapGiB > 0 {
		lvs = append(lvs, attr("swap", nx.Set(attr("size", size(l.SwapGiB)), attr("content", nx.Set(
			attr("type", nx.Str("swap")), attr("resumeDevice", nx.Bool(true)))))))
	}
	if l.RootGiB > 0 && !l.Ephemeral {
		lvs = append(lvs,
			attr("root", nx.Set(attr("size", size(l.RootGiB)), attr("content", mount(l.Filesystem, "/")))),
			attr("home", nx.Set(attr("size", nx.Str("100%FREE")), attr("content", mount(l.Filesystem, "/home")))))
	} else {
		lvs = append(lvs, attr("root", nx.Set(attr("size", nx.Str("100%FREE")), attr("content", l.filesystem()))))
	}
	return nx.Set(attr("type", nx.Str("lvm_vg")), attr("lvs", nx.Attrs{Bindings: lvs}))
}

type volume struct{ name, at string }

func (l layout) trees() []volume {
	if l.Ephemeral {
		return []volume{{"home", "/home"}, {"nix", "/nix"}, {"persist", "/persist"}}
	}
	return []volume{{"root", "/"}, {"home", "/home"}, {"nix", "/nix"}}
}

func (l layout) btrfs() nx.Attrs {
	subs := nx.Attrs{}
	for _, v := range l.trees() {
		subs.Bindings = append(subs.Bindings, attr("/"+v.name, nx.Set(
			attr("mountpoint", nx.Str(v.at)),
			attr("mountOptions", nx.Strings([]string{"compress=zstd", "noatime"})),
		)))
	}
	if l.SwapGiB > 0 {
		subs.Bindings = append(subs.Bindings, attr("/swap", nx.Set(
			attr("mountpoint", nx.Str("/.swapvol")),
			nx.Bind(size(l.SwapGiB), "swap", "swapfile", "size"),
		)))
	}
	return nx.Set(attr("type", nx.Str("btrfs")), attr("extraArgs", nx.Strings([]string{"-f"})), attr("subvolumes", subs))
}

func (l layout) zpool() nx.Attrs {
	opts := []nx.Binding{
		attr("acltype", nx.Str("posixacl")),
		attr("atime", nx.Str("off")),
		attr("compression", nx.Str("zstd")),
		attr("mountpoint", nx.Str("none")),
		attr("xattr", nx.Str("sa")),
	}
	if l.Encrypt {
		opts = append(opts,
			attr("encryption", nx.Str("aes-256-gcm")),
			attr("keyformat", nx.Str("passphrase")),
			nx.Binding{Path: []string{"keylocation"}, Value: nx.Str("file://" + KeyFile), Comment: "Read during the installation"})
	}
	sets := nx.Attrs{}
	for _, v := range l.trees() {
		sets.Bindings = append(sets.Bindings, attr(v.name, nx.Set(
			attr("type", nx.Str("zfs_fs")),
			attr("mountpoint", nx.Str(v.at)),
			nx.Bind(nx.Str("legacy"), "options", "mountpoint"),
		)))
	}
	pool := []nx.Binding{attr("type", nx.Str("zpool"))}
	if l.Mirror {
		pool = append(pool, attr("mode", nx.Str("mirror")))
	}
	pool = append(pool,
		nx.Bind(nx.Str("12"), "options", "ashift"),
		attr("rootFsOptions", nx.Attrs{Bindings: opts}))
	if l.Encrypt {
		pool = append(pool, nx.Binding{Path: []string{"postCreateHook"}, Value: nx.Str("zfs set keylocation=prompt zroot"), Comment: "Every start asks for the passphrase"})
	}
	pool = append(pool, attr("datasets", sets))
	return nx.Attrs{Bindings: pool}
}

// bootLoader returns the settings that match the layout's firmware mode.
func bootLoader(d *model.Disk) []Derived {
	if d.Firmware == "uefi" && !d.Mirror {
		return []Derived{
			{"boot.loader.systemd-boot.enable", nx.Bool(true), "the disk layout boots through UEFI"},
			{"boot.loader.systemd-boot.configurationLimit", nx.Int(10), "older ones would fill the boot partition"},
			{"boot.loader.efi.canTouchEfiVariables", nx.Bool(true), "lets the installer register a boot entry"},
		}
	}
	out := []Derived{
		{"boot.loader.grub.enable", nx.Bool(true), "the disk layout boots through GRUB"},
		{"boot.loader.grub.configurationLimit", nx.Int(10), "older ones would fill the boot partition"},
	}
	if d.Firmware != "bios" {
		out = append(out,
			Derived{"boot.loader.grub.efiSupport", nx.Bool(true), "the disk layout has an EFI partition"},
			Derived{"boot.loader.grub.efiInstallAsRemovable", nx.Bool(true), "boots without registering an entry in the firmware"})
	}
	if d.Mirror {
		var boots nx.List
		for i, dev := range d.Devices {
			target, at := nx.Str("nodev"), "/boot"
			if d.Firmware != "uefi" {
				target = nx.Str(dev)
			}
			if i > 0 {
				at = "/boot-fallback"
			}
			boots = append(boots, nx.Set(attr("devices", nx.List{target}), attr("path", nx.Str(at))))
		}
		out = append(out, Derived{"boot.loader.grub.mirroredBoots", boots, "either disk can boot on its own"})
	} else if d.Firmware == "uefi" {
		out = append(out, Derived{"boot.loader.grub.device", nx.Str("nodev"), "UEFI needs no boot sector"})
	}
	if d.Filesystem == "zfs" {
		out = append(out, Derived{"boot.loader.grub.zfsSupport", nx.Call{Fn: "lib.mkForce", Args: []nx.Expr{nx.Bool(false)}}, "/boot is not on ZFS, so GRUB does not have to be compiled"})
	}
	return out
}

// Partition is one segment of the preview shown next to the disk form.
type Partition struct {
	Disk   string `json:"disk"`
	Name   string `json:"name"`
	Size   string `json:"size"`
	Mount  string `json:"mount,omitempty"`
	Format string `json:"format"`
	Weight int    `json:"-"` // relative width in the preview
}

// Partitions summarises a layout for display.
func Partitions(d *model.Disk) []Partition {
	if d == nil || d.Custom != "" {
		return nil
	}
	l := newLayout(d)
	var out []Partition
	for i, dev := range d.Devices {
		add := func(name, size, at, format string, weight int) {
			out = append(out, Partition{Disk: dev, Name: name, Size: size, Mount: at, Format: format, Weight: weight})
		}
		boot := "/boot"
		if i > 0 {
			boot = "/boot-fallback"
		}
		if d.Firmware != "uefi" {
			add("GRUB", "1 MiB", "", "BIOS boot", 6)
		}
		if d.Firmware == "bios" {
			add("Boot", "1 GiB", boot, "ext4", 12)
		} else {
			add("EFI", "1 GiB", boot, "FAT32", 12)
		}
		if d.SwapGiB > 0 && !l.swapInside() {
			format := "swap"
			if d.Encrypt {
				format = "encrypted swap"
			}
			add("Swap", fmt.Sprintf("%d GiB", d.SwapGiB), "", format, 14)
		}
		format := d.Filesystem
		switch {
		case d.Filesystem == "zfs" && d.Encrypt:
			format = "encrypted ZFS"
		case d.Encrypt:
			format = "LUKS + " + d.Filesystem
		}
		if d.Mirror {
			format += " (mirrored)"
		}
		at := "/"
		if d.Ephemeral {
			at = "/nix"
		}
		if d.Filesystem == "btrfs" || d.Filesystem == "zfs" {
			var ats []string
			for _, v := range l.trees() {
				ats = append(ats, v.at)
			}
			at = strings.Join(ats, ", ")
		}
		if l.swapInside() && d.SwapGiB > 0 {
			format += fmt.Sprintf(" + %d GiB swap", d.SwapGiB)
		}
		if d.RootGiB > 0 && !d.Ephemeral {
			add("System", fmt.Sprintf("%d GiB", d.RootGiB), "/", format, 30)
			add("Home", "the rest", "/home", format, 40)
		} else {
			add("System", "the rest", at, format, 70)
		}
	}
	return out
}
