package model

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"nixplore/internal/nixexpr"
)

// ErrInvalid marks problems with user input, as opposed to internal failures.
var ErrInvalid = errors.New("invalid")

type invalid struct{ msg string }

func (e invalid) Error() string        { return e.msg }
func (e invalid) Is(target error) bool { return target == ErrInvalid }

// Invalid builds a user-facing input error that matches ErrInvalid.
func Invalid(format string, args ...any) error { return invalid{fmt.Sprintf(format, args...)} }

// Validate checks the structure of the document. It guarantees that the
// generator can produce syntactically valid Nix; whether the configuration
// makes sense is the job of package vet.
func (f *Flake) Validate() error {
	if !flakeName.MatchString(f.Name) {
		return Invalid("flake name %q must use lowercase letters, digits, dots, dashes and underscores", f.Name)
	}
	if strings.ContainsAny(f.Description, "\n\r") {
		return Invalid("the description must be a single line")
	}
	if f.Channel != "" && !channelName.MatchString(f.Channel) {
		return Invalid("channel %q is not a nixpkgs branch such as nixos-unstable or nixos-26.11", f.Channel)
	}
	for _, s := range f.Systems {
		if !slices.Contains(Systems, s) {
			return Invalid("unsupported system %q, expected one of %s", s, strings.Join(Systems, ", "))
		}
	}
	for _, p := range f.Insecure {
		if !insecure.MatchString(p) {
			return Invalid("insecure package %q must look like name-version", p)
		}
	}
	inputs := map[string]bool{"self": true, "nixpkgs": true}
	for _, in := range f.Inputs {
		if !inputName.MatchString(in.Name) || in.Name == "self" {
			return Invalid("input name %q must be a plain identifier", in.Name)
		}
		if inputs[in.Name] && in.Name != "nixpkgs" {
			return Invalid("input %q is defined twice", in.Name)
		}
		inputs[in.Name] = true
		if strings.TrimSpace(in.URL) == "" || strings.ContainsAny(in.URL, " \t\n\"") {
			return Invalid("input %s needs a flake URL such as github:owner/repo", in.Name)
		}
		for k, v := range in.Follows {
			for _, p := range append(strings.Split(k, "/"), strings.Split(v, "/")...) {
				if p != "" && !inputName.MatchString(p) {
					return Invalid("input %s: invalid follows %q = %q", in.Name, k, v)
				}
			}
		}
	}
	files := map[string]bool{}
	for i, file := range f.Files {
		p, err := CleanPath(file.Path)
		if err != nil {
			return Invalid("%v", err)
		}
		if files[p] {
			return Invalid("file %s is defined twice", p)
		}
		files[p] = true
		f.Files[i].Path = p
		if err := checkBlob(file); err != nil {
			return Invalid("%v", err)
		}
	}
	seen := map[string]bool{}
	for _, u := range f.Units {
		if err := u.validate(); err != nil {
			return Invalid("%s: %v", u.Ref(), err)
		}
		key := u.Ref()
		if u.Kind == Module && u.Module != nil {
			key = string(u.Module.Target) + "-" + key
		}
		if seen[key] {
			return Invalid("there is already a unit %s", u.Ref())
		}
		seen[key] = true
	}
	for _, u := range f.Units {
		for _, h := range u.Homes {
			if f.Unit(Home, h) == nil {
				return Invalid("%s: home configuration %q does not exist", u.Ref(), h)
			}
		}
	}
	return nil
}

func (u *Unit) validate() error {
	if !slices.Contains(Kinds, u.Kind) {
		kinds := make([]string, len(Kinds))
		for i, k := range Kinds {
			kinds[i] = string(k)
		}
		return fmt.Errorf("unknown kind %q, expected one of: %s", u.Kind, strings.Join(kinds, ", "))
	}
	if !unitName.MatchString(u.Name) {
		return fmt.Errorf("name %q must start with a letter or digit and use only letters, digits, dots, dashes and underscores", u.Name)
	}
	if u.Kind == NixOS && !hostName.MatchString(u.Name) {
		return fmt.Errorf("%q is not a valid host name", u.Name)
	}
	if u.System != "" && !slices.Contains(Systems, u.System) {
		return fmt.Errorf("unsupported system %q, expected one of %s", u.System, strings.Join(Systems, ", "))
	}
	if u.System != "" {
		mac := strings.HasSuffix(u.System, "-darwin")
		if u.Kind == Darwin && !mac {
			return fmt.Errorf("nix-darwin needs a macOS system, not %s", u.System)
		}
		if (u.Kind == NixOS || u.Kind == SystemManager) && mac {
			return fmt.Errorf("%s needs a Linux system, not %s", u.Kind, u.System)
		}
	}
	if u.Kind == Home && !userName.MatchString(u.User()) {
		return fmt.Errorf("%q is not a valid user name", u.User())
	}
	for _, p := range u.Packages {
		if err := checkPackage(p); err != nil {
			return err
		}
	}
	for _, r := range u.Overlays {
		if !refPattern.MatchString(r) {
			return fmt.Errorf("overlay %q must look like input#name", r)
		}
	}
	for _, r := range u.Imports {
		if strings.HasPrefix(r, "./") {
			if _, err := CleanPath(r); err != nil {
				return err
			}
		} else if !refPattern.MatchString(r) {
			return fmt.Errorf("import %q must look like input#module, self#module or ./file.nix", r)
		}
	}
	if !u.Kind.HasOptions() && (len(u.Options) > 0 || len(u.Imports) > 0) {
		return fmt.Errorf("a %s has no options or imports", u.Kind)
	}
	for i, o := range u.Options {
		if _, err := nixexpr.SplitPath(o.Path); err != nil {
			return err
		}
		if strings.ContainsAny(o.Path, "<>*") {
			return fmt.Errorf("option %s: replace the <name> placeholder with a real name", o.Path)
		}
		if len(o.Value) == 0 {
			return fmt.Errorf("option %s has no value", o.Path)
		}
		if _, err := nixexpr.ParseJSON(o.Value); err != nil {
			return fmt.Errorf("option %s: %w", o.Path, err)
		}
		switch o.Priority {
		case "", "default", "force":
		default:
			return fmt.Errorf("option %s: priority must be empty, default or force", o.Path)
		}
		u.Options[i].Path = canonical(o.Path)
	}
	targets := map[string]bool{}
	for _, file := range u.Files {
		if err := checkTarget(u.OptionKind(), file.Path); err != nil {
			return err
		}
		if targets[file.Path] {
			return fmt.Errorf("file %s is defined twice", file.Path)
		}
		targets[file.Path] = true
		if err := checkBlob(file); err != nil {
			return err
		}
	}
	if u.Shell != nil {
		for _, s := range u.Shell.Scripts {
			if s.Blob != "" {
				return fmt.Errorf("the script %s has to be text", s.Path)
			}
		}
	}
	for _, im := range u.Images {
		if u.Kind != NixOS || !image.MatchString(im) {
			return fmt.Errorf("image format %q is not valid here", im)
		}
	}
	if len(u.Homes) > 0 && u.Kind != NixOS && u.Kind != Darwin {
		return fmt.Errorf("only NixOS and nix-darwin can embed home configurations")
	}
	if u.Disk != nil {
		if u.Kind != NixOS {
			return fmt.Errorf("only NixOS systems have disk layouts")
		}
		if err := u.Disk.validate(); err != nil {
			return err
		}
	}
	if u.Shell != nil {
		for k := range u.Shell.Env {
			if !envName.MatchString(k) {
				return fmt.Errorf("%q is not a valid environment variable name", k)
			}
		}
		for _, s := range u.Shell.Scripts {
			if !command.MatchString(s.Path) {
				return fmt.Errorf("%q is not a valid command name", s.Path)
			}
		}
		for _, p := range u.Shell.Libs {
			if err := checkPackage(p); err != nil {
				return err
			}
		}
	}
	switch u.Kind {
	case Module:
		if u.Module == nil || !u.Module.Target.HasOptions() || u.Module.Target == Module {
			return fmt.Errorf("a module needs a target: nixos, home, darwin or system-manager")
		}
		if u.Module.Enable != "" {
			if _, err := nixexpr.SplitPath(u.Module.Enable); err != nil {
				return err
			}
		}
	case Package:
		if u.Package == nil {
			return fmt.Errorf("a package needs a build recipe")
		}
		return u.Package.validate()
	}
	return nil
}

func checkPackage(p string) error {
	if in, attr, ok := strings.Cut(p, "#"); ok {
		if !inputName.MatchString(in) || !pkgAttr.MatchString(attr) {
			return fmt.Errorf("package %q must look like input#name", p)
		}
		return nil
	}
	if !pkgAttr.MatchString(p) {
		return fmt.Errorf("%q is not a package attribute", p)
	}
	return nil
}

var blobName = regexp.MustCompile(`^[0-9a-f]{64}$`)

func checkBlob(f File) error {
	if f.Blob == "" {
		if f.Size != 0 {
			return fmt.Errorf("file %s: size is only for uploaded contents", f.Path)
		}
		return nil
	}
	if !blobName.MatchString(f.Blob) || f.Content != "" || f.Size < 0 {
		return fmt.Errorf("file %s: blob is the SHA-256 of uploaded contents, and content has to be empty then", f.Path)
	}
	return nil
}

func checkTarget(kind Kind, target string) error {
	if strings.ContainsAny(target, "\n\r\x00\"$\\") || strings.Contains("/"+target+"/", "/../") {
		return fmt.Errorf("file target %q contains characters that are not allowed", target)
	}
	if kind == Home {
		rel := strings.TrimPrefix(target, "~/")
		if rel == "" || strings.HasPrefix(rel, "/") || strings.HasPrefix(rel, "~") {
			return fmt.Errorf("file target %q must be inside the home directory, such as ~/.config/app.toml", target)
		}
		return nil
	}
	if !strings.HasPrefix(target, "/") || strings.HasSuffix(target, "/") {
		return fmt.Errorf("file target %q must be an absolute path such as /etc/motd", target)
	}
	if kind != NixOS && !strings.HasPrefix(target, "/etc/") {
		return fmt.Errorf("file target %q must be below /etc", target)
	}
	return nil
}

var builders = []string{"stdenv", "cmake", "meson", "go", "rust", "python", "node", "script", "binary", "appimage"}

// Builders lists the supported package builders.
func Builders() []string { return slices.Clone(builders) }

func (p *PackageSpec) validate() error {
	if !slices.Contains(builders, p.Builder) {
		return fmt.Errorf("unknown builder %q, expected one of %s", p.Builder, strings.Join(builders, ", "))
	}
	if p.Builder == "script" {
		if strings.TrimSpace(p.Script) == "" {
			return fmt.Errorf("the script is empty")
		}
		return nil
	}
	if p.MainProgram != "" && !programName.MatchString(p.MainProgram) {
		return fmt.Errorf("%q is not the name of a program", p.MainProgram)
	}
	for k, v := range p.Attributes {
		if !envName.MatchString(k) || k == "pname" || k == "version" || k == "src" || k == "meta" {
			return fmt.Errorf("attribute %q cannot be set here", k)
		}
		if _, err := nixexpr.ParseJSON(v); err != nil {
			return fmt.Errorf("attribute %s: %w", k, err)
		}
	}
	s := p.Source
	need := func(ok bool, what string) error {
		if !ok {
			return fmt.Errorf("a %s source needs %s", s.Type, what)
		}
		return nil
	}
	switch s.Type {
	case "github", "gitlab", "codeberg":
		return need(s.Owner != "" && s.Repo != "", "an owner and a repository")
	case "git", "url":
		return need(s.URL != "", "a URL")
	case "pypi", "crates":
		return need(s.Repo != "", "a project name")
	case "local":
		if s.Path != "" && s.Path != "." {
			if _, err := CleanPath(s.Path); err != nil {
				return err
			}
		}
		return nil
	}
	return fmt.Errorf("unknown source type %q, expected github, gitlab, codeberg, git, url, pypi, crates or local", s.Type)
}

func (d *Disk) validate() error {
	if d.Custom != "" {
		return nixexpr.CheckExpr(d.Custom)
	}
	if len(d.Devices) == 0 {
		return fmt.Errorf("the disk layout needs a target device")
	}
	for i, dev := range d.Devices {
		if !device.MatchString(dev) || strings.Contains(dev, "..") {
			return fmt.Errorf("%q is not a device path such as /dev/disk/by-id/…", dev)
		}
		if slices.Contains(d.Devices[:i], dev) {
			return fmt.Errorf("device %s is listed twice", dev)
		}
	}
	if d.Filesystem == "" {
		d.Filesystem = "ext4"
	}
	if !slices.Contains(Filesystems, d.Filesystem) {
		return fmt.Errorf("unknown filesystem %q, expected one of %s", d.Filesystem, strings.Join(Filesystems, ", "))
	}
	switch d.Firmware {
	case "":
		d.Firmware = "uefi"
	case "uefi", "bios", "hybrid":
	default:
		return fmt.Errorf("firmware must be uefi, bios or hybrid")
	}
	if d.Mirror && len(d.Devices) != 2 {
		return fmt.Errorf("a mirrored layout needs exactly two devices, got %d", len(d.Devices))
	}
	if !d.Mirror && len(d.Devices) != 1 {
		return fmt.Errorf("list one device, or enable mirroring to use two")
	}
	if d.SwapGiB < 0 || d.SwapGiB > 1024 || d.RootGiB < 0 || d.RootGiB > 1<<20 {
		return fmt.Errorf("partition sizes are out of range")
	}
	if d.RootGiB > 0 && d.RootGiB < 20 {
		return fmt.Errorf("the root partition needs at least 20 GiB, the Nix store lives there")
	}
	if d.RootGiB > 0 && (d.Filesystem == "btrfs" || d.Filesystem == "zfs") {
		return fmt.Errorf("%s shares free space between / and /home, so a fixed root size is not needed", d.Filesystem)
	}
	return nil
}
