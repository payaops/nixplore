// Package known holds facts about the Nix ecosystem that do not come from an
// index: release channels, popular flakes and how to use them, NixOS image
// formats, and the lists behind pickers such as time zones.
package known

import (
	_ "embed"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync"
)

// Channel is a nixpkgs release branch.
type Channel struct {
	Name    string `json:"name"`
	Release string `json:"release" jsonschema:"NixOS release number, such as 26.11"`
	Status  string `json:"status" jsonschema:"rolling, stable, deprecated or unmaintained"`
}

// Stable reports whether the channel follows a numbered release.
func (c Channel) Stable() bool { return c.Status != "rolling" }

// Title describes the channel for humans.
func (c Channel) Title() string {
	switch c.Status {
	case "rolling":
		return c.Name + " – newest packages, rolling"
	case "stable":
		return c.Name + " – stable release"
	}
	return c.Name + " – " + c.Status
}

// DefaultChannels is used until the catalog has fetched the current list.
var DefaultChannels = []Channel{
	{"nixos-26.11", "26.11", "stable"},
	{"nixos-unstable", "27.05", "rolling"},
	{"nixos-26.05", "26.05", "deprecated"},
	{"nixpkgs-26.11", "26.11", "stable"},
	{"nixpkgs-unstable", "27.05", "rolling"},
}

var (
	channelsMu sync.RWMutex
	channels   = DefaultChannels
)

// SetChannels replaces the channel list with fresher data.
func SetChannels(cs []Channel) {
	if len(cs) == 0 {
		return
	}
	channelsMu.Lock()
	channels = slices.Clone(cs)
	channelsMu.Unlock()
}

// Channels lists the known channels, recommended ones first.
func Channels() []Channel {
	channelsMu.RLock()
	defer channelsMu.RUnlock()
	return slices.Clone(channels)
}

// DefaultChannel is the current stable NixOS release.
func DefaultChannel() string {
	for _, c := range Channels() {
		if c.Status == "stable" && strings.HasPrefix(c.Name, "nixos-") {
			return c.Name
		}
	}
	return "nixos-unstable"
}

var numbered = regexp.MustCompile(`[0-9]{2}\.[0-9]{2}`)

// Release returns the NixOS release number a channel corresponds to.
func Release(channel string) string {
	for _, c := range Channels() {
		if c.Name == channel {
			return c.Release
		}
	}
	if r := numbered.FindString(channel); r != "" {
		return r
	}
	for _, c := range Channels() {
		if c.Status == "rolling" {
			return c.Release
		}
	}
	return "26.11"
}

// IsRolling reports whether a channel tracks nixpkgs master.
func IsRolling(channel string) bool { return !numbered.MatchString(channel) }

// Flake is a well-known project that can be used as a flake input.
type Flake struct {
	Name     string `json:"name"` // input name
	Title    string `json:"title"`
	Summary  string `json:"summary"`
	Category string `json:"category"`
	URL      string `json:"url"`
	// Release is the branch that matches a numbered nixpkgs release, with %s
	// standing for the release. Empty when one branch supports them all.
	Release string `json:"release_branch,omitempty"`
	// Follows lists inputs that should reuse ours to avoid duplicates.
	Follows []string `json:"follows,omitempty"`
	// Modules maps a module system to the attribute of the default module.
	Modules map[string]string `json:"modules,omitempty"`
	// Options lists the option roots its modules declare.
	Options  []string `json:"options,omitempty"`
	Overlay  string   `json:"overlay,omitempty"`
	Package  string   `json:"package,omitempty"` // attribute below packages.<system>
	Homepage string   `json:"homepage"`
}

// URLFor returns the flake reference matching a nixpkgs channel.
func (f Flake) URLFor(channel string) string {
	if f.Release == "" || IsRolling(channel) {
		return f.URL
	}
	return f.URL + "/" + fmt.Sprintf(f.Release, Release(channel))
}

// Lookup finds a flake by input name.
func Lookup(name string) (Flake, bool) {
	for _, f := range Flakes {
		if f.Name == name {
			return f, true
		}
	}
	return Flake{}, false
}

// ModuleFor finds the flake that declares an option in a module system.
func ModuleFor(kind, option string) (Flake, bool) {
	for _, f := range Flakes {
		if f.Modules[kind] == "" {
			continue
		}
		for _, root := range f.Options {
			if option == root || strings.HasPrefix(option, root+".") {
				return f, true
			}
		}
	}
	return Flake{}, false
}

// Image is a NixOS image variant from system.build.images.
type Image struct {
	ID      string `json:"id"`
	Title   string `json:"title"`
	Summary string `json:"summary"`
	Group   string `json:"group"`
}

// Images lists the image formats nixpkgs can build.
var Images = []Image{
	{"iso", "Live ISO", "Boots from USB or CD without touching the disks", "Boot media"},
	{"iso-installer", "Installer ISO", "Live system with the NixOS installation tools", "Boot media"},
	{"sd-card", "SD card", "Raw image for Raspberry Pi and other ARM boards", "Boot media"},
	{"kexec", "kexec bundle", "Boots NixOS from another running Linux", "Boot media"},
	{"raw-efi", "Raw disk (UEFI)", "Write directly to a disk with dd", "Disk images"},
	{"raw", "Raw disk (BIOS)", "Write directly to a disk with dd", "Disk images"},
	{"qemu-efi", "QEMU qcow2 (UEFI)", "For libvirt, virt-manager and Proxmox", "Virtual machines"},
	{"qemu", "QEMU qcow2 (BIOS)", "For libvirt, virt-manager and Proxmox", "Virtual machines"},
	{"virtualbox", "VirtualBox OVA", "Import as an appliance", "Virtual machines"},
	{"vagrant-virtualbox", "Vagrant box", "For Vagrant with VirtualBox", "Virtual machines"},
	{"vmware", "VMware VMDK", "For Workstation, Fusion and ESXi", "Virtual machines"},
	{"hyperv", "Hyper-V VHDX", "For Windows Hyper-V", "Virtual machines"},
	{"proxmox", "Proxmox VMA", "Restore as a Proxmox VM backup", "Virtual machines"},
	{"kubevirt", "KubeVirt", "Virtual machines on Kubernetes", "Virtual machines"},
	{"lxc", "LXC / Incus root", "Root file system for containers", "Containers"},
	{"lxc-metadata", "LXC / Incus metadata", "Accompanies the LXC root image", "Containers"},
	{"proxmox-lxc", "Proxmox LXC", "Container template for Proxmox", "Containers"},
	{"amazon", "Amazon EC2", "AMI disk image", "Cloud"},
	{"azure", "Microsoft Azure", "VHD image", "Cloud"},
	{"google-compute", "Google Cloud", "Compute Engine image", "Cloud"},
	{"digital-ocean", "DigitalOcean", "Custom droplet image", "Cloud"},
	{"linode", "Linode / Akamai", "Custom image", "Cloud"},
	{"oci", "Oracle Cloud", "Compute image", "Cloud"},
	{"openstack", "OpenStack", "Glance image", "Cloud"},
	{"openstack-zfs", "OpenStack (ZFS)", "Glance image with a ZFS root", "Cloud"},
	{"cloudstack", "Apache CloudStack", "Template image", "Cloud"},
}

// KeepsDisks reports whether the image can be built for a system that says
// where its files are. The other formats bring their own partitions and boot
// loader, which contradict it.
func (i Image) KeepsDisks() bool { return i.ID == "iso" || i.ID == "iso-installer" }

// NeedsVirtio reports whether nixpkgs leaves out the drivers for the disks of
// virtual machines, although the image is likely to run in one.
func (i Image) NeedsVirtio() bool {
	return i.ID == "qemu" || i.ID == "qemu-efi" || i.ID == "raw" || i.ID == "raw-efi"
}

// LogsIn reports whether the image has an account that anybody at the machine
// can use, like the installation media of NixOS.
func (i Image) LogsIn() bool { return i.ID == "iso-installer" || i.ID == "kexec" }

// ImageByID finds an image format.
func ImageByID(id string) (Image, bool) {
	for _, i := range Images {
		if i.ID == id {
			return i, true
		}
	}
	return Image{}, false
}

// Item is one entry of a picker list.
type Item struct {
	Value string `json:"value"`
	Label string `json:"label"`
}

//go:embed data/timezones.txt
var timezones string

//go:embed data/keyboards.tsv
var keyboards string

//go:embed data/locales.txt
var locales string

//go:embed data/licenses.tsv
var licenses string

func lines(data string) []Item {
	var out []Item
	for _, l := range strings.Split(strings.TrimSpace(data), "\n") {
		v, label, ok := strings.Cut(l, "\t")
		if !ok {
			label = v
		}
		label, _, _ = strings.Cut(label, "\t")
		out = append(out, Item{v, label})
	}
	return out
}

// Picker lists, parsed once.
var (
	Timezones = sync.OnceValue(func() []Item { return lines(timezones) })
	Keyboards = sync.OnceValue(func() []Item { return lines(keyboards) })
	Locales   = sync.OnceValue(func() []Item { return lines(locales) })
	Licenses  = sync.OnceValue(func() []Item { return lines(licenses) })
)

// spdx maps lower-case SPDX identifiers to attributes of lib.licenses.
var spdx = sync.OnceValue(func() map[string]string {
	m := map[string]string{}
	for _, l := range strings.Split(strings.TrimSpace(licenses), "\n") {
		if c := strings.Split(l, "\t"); len(c) > 2 && m[strings.ToLower(c[2])] == "" {
			m[strings.ToLower(c[2])] = c[0]
		}
	}
	return m
})

// License finds the attribute of lib.licenses for an SPDX identifier. Of an
// expression such as "MIT OR Apache-2.0" it takes the first license.
func License(id string) string {
	id = strings.ToLower(strings.TrimSpace(id))
	for _, sep := range []string{" or ", " and ", " with ", "/"} {
		id, _, _ = strings.Cut(id, sep)
	}
	id = strings.Trim(id, "() ")
	// GitHub does not say whether later versions apply.
	for _, suffix := range []string{"", "-only"} {
		if a := spdx()[id+suffix]; a != "" {
			return a
		}
	}
	return ""
}

// Has reports whether a picker list contains value.
func Has(items []Item, value string) bool {
	return slices.ContainsFunc(items, func(i Item) bool { return i.Value == value })
}
