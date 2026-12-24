package gen

import (
	"strings"
	"testing"

	"nixplore/internal/model"
	"nixplore/internal/nixtest"
)

func nixFiles(tree Tree) []nixtest.File {
	out := make([]nixtest.File, len(tree))
	for i, f := range tree {
		out[i] = nixtest.File{Path: f.Path, Content: f.Content}
	}
	return out
}

// TestEveryOutputEvaluates checks each kind of unit on both release branches.
func TestEveryOutputEvaluates(t *testing.T) {
	nixtest.Require(t)
	for _, channel := range []string{"nixos-unstable", "nixos-26.11"} {
		t.Run(channel, func(t *testing.T) {
			t.Parallel()
			f := full()
			f.Channel = channel
			// The sample packages have fake sources; only scripts can build.
			tree, err := Generate(f)
			if err != nil {
				t.Fatal(err)
			}
			dir := nixtest.Write(t, nixFiles(tree))
			nixtest.Lock(t, dir)
			for _, attr := range []string{
				"nixosConfigurations.laptop.config.system.build.toplevel.drvPath",
				"packages.x86_64-linux.laptop-iso.drvPath",
				"darwinConfigurations.mac.config.system.build.toplevel.drvPath",
				"systemConfigs.vps.drvPath",
				`homeConfigurations."kim@work".activationPackage.drvPath`,
				"devShells.x86_64-linux.default.drvPath",
				"devShells.aarch64-darwin.default.drvPath",
				"packages.x86_64-linux.tool.drvPath",
				"packages.aarch64-darwin.hey.drvPath",
				"formatter.x86_64-linux.drvPath",
			} {
				t.Run(strings.SplitN(attr, ".", 2)[0]+"/"+attr, func(t *testing.T) {
					t.Parallel()
					nixtest.Eval(t, dir, attr)
				})
			}
		})
	}
}

// TestDiskLayoutsEvaluate builds the complete system closure for a sample of
// layouts that together cover every branch of the disk generator.
func TestDiskLayoutsEvaluate(t *testing.T) {
	nixtest.Require(t)
	f := &model.Flake{Name: "disks", Channel: "nixos-unstable"}
	all := disks()
	for _, name := range []string{
		"ext4-uefi", "ext4-bios", "ext4-hybrid-home", "ext4-uefi-encrypted-swap-home", "ext4-uefi-mirrored-swap", "ext4-uefi-encrypted-mirrored",
		"ext4-uefi-ephemeral", "xfs-uefi-swap", "f2fs-uefi", "btrfs-uefi-encrypted-swap", "btrfs-bios-mirrored", "btrfs-hybrid-mirrored-swap",
		"btrfs-uefi-encrypted-mirrored", "btrfs-uefi-ephemeral", "zfs-uefi", "zfs-uefi-encrypted-mirrored-swap", "zfs-hybrid-ephemeral",
	} {
		if all[name] == nil {
			t.Fatalf("no layout %s", name)
		}
		f.Units = append(f.Units, &model.Unit{Kind: model.NixOS, Name: name, Disk: all[name]})
	}
	tree, err := Generate(f)
	if err != nil {
		t.Fatal(err)
	}
	dir := nixtest.Write(t, nixFiles(tree))
	nixtest.Lock(t, dir)
	for _, u := range f.Units {
		t.Run(u.Name, func(t *testing.T) {
			t.Parallel()
			_, warn := nixtest.Eval(t, dir, "nixosConfigurations."+u.Name+".config.system.build.toplevel.drvPath")
			if strings.Contains(warn, "warning:") {
				t.Logf("%s", warn)
			}
			nixtest.Eval(t, dir, "nixosConfigurations."+u.Name+".config.system.build.diskoScript.drvPath")
		})
	}
}
