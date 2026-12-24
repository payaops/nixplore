package gen

import (
	"fmt"
	"strings"

	"nixplore/internal/known"
	"nixplore/internal/model"
)

// Command returns the shortest command that puts a unit to use, given a flake
// reference such as "." or a URL. Units that only exist to be imported return
// an empty string.
func Command(f *model.Flake, u *model.Unit, ref string) string {
	target := quoteShell(ref + "#" + u.Name)
	switch u.Kind {
	case model.NixOS:
		if ImageOnly(u) {
			return "nix build " + quoteShell(ref+"#"+u.Name+"-"+u.Images[0])
		}
		return "sudo nixos-rebuild switch --flake " + target
	case model.Darwin:
		return "sudo nix run " + flakeFor(f, "nix-darwin") + "#darwin-rebuild -- switch --flake " + target
	case model.SystemManager:
		return "nix run " + flakeFor(f, "system-manager") + " -- switch --sudo --flake " + target
	case model.Home:
		for _, x := range f.Units {
			for _, h := range x.Homes {
				if h == u.Name {
					return "" // activated together with its system
				}
			}
		}
		return "nix run " + flakeFor(f, "home-manager") + " -- switch -b backup --flake " + target
	case model.Shell:
		if u.Name == "default" {
			return "nix develop " + quoteShell(ref)
		}
		return "nix develop " + target
	case model.Package:
		return "nix run " + target
	}
	return ""
}

// install returns the command that replaces the system of another machine.
func install(u *model.Unit) string {
	cmd := "nix run nixpkgs#nixos-anywhere -- --flake " + quoteShell(".#"+u.Name)
	if u.DetectHardware && u.HardwareConfig == "" {
		cmd += " \\\n  --generate-hardware-config nixos-generate-config " + quoteShell("./"+Dir(u)+"/hardware-configuration.nix")
	}
	if u.Disk.Encrypt || strings.Contains(u.Disk.Custom, KeyFile) {
		cmd += " \\\n  --disk-encryption-keys " + KeyFile + " PASSPHRASE_FILE"
	}
	return cmd + " \\\n  root@ADDRESS"
}

func flakeFor(f *model.Flake, name string) string {
	for _, in := range f.Inputs {
		if in.Name == name {
			return quoteShell(in.URL)
		}
	}
	k, _ := known.Lookup(name)
	channel := f.Channel
	if channel == "" {
		channel = known.DefaultChannel()
	}
	return k.URLFor(channel)
}

// quoteShell quotes s for a POSIX shell when it contains special characters.
func quoteShell(s string) string {
	if s != "" && strings.Trim(s, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789._-/:#@+=,%") == "" && !strings.HasPrefix(s, "#") {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// Readme renders the default README of a flake.
func Readme(f *model.Flake) string {
	var b strings.Builder
	p := func(format string, args ...any) { fmt.Fprintf(&b, format, args...) }
	p("# %s\n\n", f.Name)
	if f.Description != "" {
		p("%s\n\n", f.Description)
	}
	if len(f.Units) == 0 {
		p("This flake is empty so far.\n")
		return b.String()
	}
	p("## Contents\n\n| Name | Type | Files |\n| --- | --- | --- |\n")
	for _, u := range f.Units {
		p("| %s | %s | [`%s`](%s) |\n", u.Name, u.Kind.Title(), Dir(u), Dir(u))
	}
	p("\n## Usage\n")
	for _, u := range f.Units {
		cmd := Command(f, u, ".")
		if cmd == "" && u.Notes == "" && u.Kind != model.Module {
			continue
		}
		p("\n### %s\n\n", u.Name)
		if u.Description != "" {
			p("%s\n\n", u.Description)
		}
		if u.Kind == model.Module {
			p("Import `inputs.%s.%s` in your configuration", f.Name, OutputAttr(u))
			if u.Module.Enable != "" {
				p(" and set `%s.enable = true;`", strings.TrimSuffix(u.Module.Enable, ".enable"))
			}
			p(".\n")
		}
		if cmd != "" {
			p("```sh\n%s\n```\n", cmd)
		}
		if u.Kind == model.NixOS {
			p("\nTry it in a virtual machine first:\n\n```sh\nnixos-rebuild build-vm --flake %s\n```\n", quoteShell(".#"+u.Name))
			if u.Disk != nil {
				p("\nInstall it on another machine over SSH. This deletes the system and all files there:\n\n```sh\n%s\n```\n", install(u))
			}
			images := u.Images
			if ImageOnly(u) { // the first one is the command above
				images = images[1:]
			}
			for _, im := range images {
				title := im
				if k, ok := known.ImageByID(im); ok {
					title = k.Title
				}
				p("\nBuild the %s image:\n\n```sh\nnix build %s\n```\n", title, quoteShell(".#"+u.Name+"-"+im))
			}
		}
		if u.Notes != "" {
			p("\n%s\n", strings.TrimSpace(u.Notes))
		}
	}
	p("\n## Updating\n\n```sh\nnix flake update\n```\n\nThis refreshes `flake.lock`. Apply the configuration again afterwards.\n")
	return b.String()
}
