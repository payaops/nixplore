// Package model defines what a user assembles in nixplore: a flake made of
// units (NixOS hosts, home configurations, dev shells, packages …). The model
// is stored as JSON, travels inside every generated repository as
// nixplore.json, and is turned into Nix code by package gen.
package model

import (
	"encoding/json"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"

	"nixplore/internal/nixexpr"
)

// Kind is the type of a unit.
type Kind string

// Unit kinds.
const (
	NixOS         Kind = "nixos"
	Home          Kind = "home"
	Darwin        Kind = "darwin"
	SystemManager Kind = "system-manager"
	Shell         Kind = "devshell"
	Package       Kind = "package"
	Module        Kind = "module"
)

// Kinds lists every unit kind in display order.
var Kinds = []Kind{NixOS, Home, Darwin, SystemManager, Shell, Package, Module}

// Title is the human-readable name of a kind.
func (k Kind) Title() string {
	switch k {
	case NixOS:
		return "NixOS system"
	case Home:
		return "Home Manager"
	case Darwin:
		return "macOS (nix-darwin)"
	case SystemManager:
		return "Linux system (system-manager)"
	case Shell:
		return "Development shell"
	case Package:
		return "Package"
	case Module:
		return "Reusable module"
	}
	return string(k)
}

// HasOptions reports whether units of this kind are module-system
// configurations that accept options, imports and files.
func (k Kind) HasOptions() bool {
	switch k {
	case NixOS, Home, Darwin, SystemManager, Module:
		return true
	}
	return false
}

// Flake is the root document.
type Flake struct {
	Name        string   `json:"name" jsonschema:"flake name: lowercase letters, digits, dots, dashes and underscores"`
	Description string   `json:"description,omitempty" jsonschema:"one-line summary"`
	Channel     string   `json:"channel,omitempty" jsonschema:"nixpkgs branch, for example nixos-unstable or nixos-26.11"`
	Systems     []string `json:"systems,omitempty" jsonschema:"platforms that dev shells and packages are built for"`
	AllowUnfree bool     `json:"allow_unfree,omitempty" jsonschema:"permit packages with a non-free license"`
	Insecure    []string `json:"insecure_packages,omitempty" jsonschema:"packages to allow despite known vulnerabilities, as name-version"`
	Inputs      []Input  `json:"inputs,omitempty" jsonschema:"extra flake inputs; inputs of well-known projects are added automatically"`
	Units       []*Unit  `json:"units,omitempty" jsonschema:"configurations, shells, packages and modules in this flake"`
	Files       []File   `json:"files,omitempty" jsonschema:"additional files committed to the repository verbatim"`
	Tags        []string `json:"tags,omitempty" jsonschema:"categories shown when the flake is published"`
	Readme      string   `json:"readme,omitempty" jsonschema:"replaces the generated README.md"`
}

// Input is a flake input.
type Input struct {
	Name    string            `json:"name" jsonschema:"input name used in the generated code"`
	URL     string            `json:"url" jsonschema:"flake reference such as github:owner/repo"`
	Follows map[string]string `json:"follows,omitempty" jsonschema:"inputs of this input that should follow one of ours"`
	NoFlake bool              `json:"no_flake,omitempty" jsonschema:"fetch as plain source, not as a flake"`
}

// Unit is one output of the flake.
type Unit struct {
	Kind        Kind     `json:"kind" jsonschema:"nixos, home, darwin, system-manager, devshell, package or module"`
	Name        string   `json:"name" jsonschema:"attribute name: the host name for systems, the user name for home configurations"`
	Description string   `json:"description,omitempty"`
	Notes       string   `json:"notes,omitempty" jsonschema:"markdown shown in the README, such as what to do after installing"`
	System      string   `json:"system,omitempty" jsonschema:"platform, for example x86_64-linux"`
	Packages    []string `json:"packages,omitempty" jsonschema:"packages: attribute paths in nixpkgs, input#name for flake inputs, or self#name"`
	Options     []Option `json:"options,omitempty"`
	Imports     []string `json:"imports,omitempty" jsonschema:"modules: input#name, self#name or ./path"`
	Overlays    []string `json:"overlays,omitempty" jsonschema:"overlays from inputs, as input#name"`
	Files       []File   `json:"files,omitempty" jsonschema:"files to install; path is the target, e.g. /etc/motd or ~/.config/app.toml"`

	Username string   `json:"username,omitempty" jsonschema:"home: account name if it differs from the unit name"`
	Homes    []string `json:"homes,omitempty" jsonschema:"nixos and darwin: home units to activate together with the system"`

	Disk           *Disk    `json:"disk,omitempty" jsonschema:"nixos: declarative disk layout"`
	DetectHardware bool     `json:"detect_hardware,omitempty" jsonschema:"nixos: import hardware-configuration.nix, which is filled in on the target machine"`
	HardwareConfig string   `json:"hardware_config,omitempty" jsonschema:"nixos: contents of hardware-configuration.nix"`
	Images         []string `json:"images,omitempty" jsonschema:"nixos: image formats to expose as packages, e.g. iso"`

	Shell   *ShellSpec   `json:"shell,omitempty" jsonschema:"devshell settings"`
	Package *PackageSpec `json:"package,omitempty" jsonschema:"package build recipe"`
	Module  *ModuleSpec  `json:"module,omitempty" jsonschema:"reusable module settings"`
}

// Option assigns a value to a module option.
type Option struct {
	Path     string          `json:"path" jsonschema:"option path; quote names with special characters"`
	Value    json.RawMessage `json:"value" jsonschema:"JSON value, or an object with the single key $nix holding a Nix expression"`
	Priority string          `json:"priority,omitempty" jsonschema:"empty, default (mkDefault) or force (mkForce)"`
	Comment  string          `json:"comment,omitempty" jsonschema:"comment placed above the assignment"`
}

// File is a file with literal contents.
type File struct {
	Path       string `json:"path"`
	Content    string `json:"content"`
	Executable bool   `json:"executable,omitempty"`
	// Blob names contents that are kept outside of the document, because they
	// are not text or too large.
	Blob string `json:"blob,omitempty" jsonschema:"SHA-256 of contents that were uploaded; content is empty then"`
	Size int64  `json:"size,omitempty" jsonschema:"size of uploaded contents in bytes"`
	// Replaces is set for a file in the repository that takes the place of the
	// one nixplore would write there.
	Replaces bool `json:"replaces,omitempty" jsonschema:"file in the repository that takes the place of the one nixplore generates"`
}

// Blobs calls visit for every file whose contents were uploaded. visit may
// change the file.
func (f *Flake) Blobs(visit func(*File) error) error {
	all := func(files []File) error {
		for i := range files {
			if files[i].Blob != "" {
				if err := visit(&files[i]); err != nil {
					return err
				}
			}
		}
		return nil
	}
	if err := all(f.Files); err != nil {
		return err
	}
	for _, u := range f.Units {
		if err := all(u.Files); err != nil {
			return err
		}
	}
	return nil
}

// ShellSpec configures a development shell.
type ShellSpec struct {
	Env     map[string]string `json:"env,omitempty" jsonschema:"environment variables"`
	Hook    string            `json:"hook,omitempty" jsonschema:"bash run when the shell starts"`
	Scripts []File            `json:"scripts,omitempty" jsonschema:"helper commands: path is the command name, content the bash body"`
	Libs    []string          `json:"libraries,omitempty" jsonschema:"packages added to LD_LIBRARY_PATH for prebuilt binaries"`
}

// ModuleSpec configures a reusable module.
type ModuleSpec struct {
	Target Kind   `json:"target" jsonschema:"nixos, home, darwin or system-manager"`
	Enable string `json:"enable_option,omitempty" jsonschema:"wrap the settings behind this enable option, e.g. services.myapp"`
}

// PackageSpec describes how to build a package.
type PackageSpec struct {
	Builder      string            `json:"builder" jsonschema:"stdenv, cmake, meson, go, rust, python, node, script, binary (prebuilt program) or appimage"`
	Version      string            `json:"version,omitempty"`
	Source       Source            `json:"source,omitzero"`
	DepsHash     string            `json:"deps_hash,omitempty" jsonschema:"vendorHash, cargoHash or npmDepsHash; empty means unknown"`
	NoDeps       bool              `json:"no_deps,omitempty" jsonschema:"go: the project vendors or has no dependencies"`
	NativeInputs []string          `json:"native_inputs,omitempty" jsonschema:"build-time tools"`
	Inputs       []string          `json:"inputs,omitempty" jsonschema:"libraries to link against"`
	PythonDeps   []string          `json:"python_deps,omitempty"`
	BuildSystem  []string          `json:"build_system,omitempty" jsonschema:"python build backend, e.g. setuptools"`
	Script       string            `json:"script,omitempty" jsonschema:"script builder: bash source"`
	Phases       map[string]string `json:"phases,omitempty" jsonschema:"overridden phases, e.g. installPhase"`
	// Attributes are passed to the builder as they are.
	Attributes  map[string]json.RawMessage `json:"attributes,omitempty" jsonschema:"further arguments of the builder, e.g. cmakeFlags or ldflags: a JSON value, or an object with the single key $nix holding a Nix expression"`
	SkipTests   bool                       `json:"skip_tests,omitempty"`
	Homepage    string                     `json:"homepage,omitempty"`
	License     string                     `json:"license,omitempty" jsonschema:"attribute in lib.licenses, e.g. mit"`
	MainProgram string                     `json:"main_program,omitempty"`
}

// Source is where a package's code comes from.
type Source struct {
	Type string `json:"type,omitempty" jsonschema:"github, gitlab, codeberg, git, url, pypi, crates or local"`
	// Owner and Repo identify forge repositories; Repo doubles as the project
	// name for pypi and crates.
	Owner string `json:"owner,omitempty"`
	Repo  string `json:"repo,omitempty"`
	Rev   string `json:"rev,omitempty" jsonschema:"tag or commit; ${version} is substituted"`
	URL   string `json:"url,omitempty"`
	Path  string `json:"path,omitempty" jsonschema:"local: directory inside the flake"`
	Hash  string `json:"hash,omitempty" jsonschema:"SRI hash; empty means unknown"`
}

// Disk is a declarative disk layout, rendered through disko.
type Disk struct {
	Devices    []string `json:"devices" jsonschema:"target disks, ideally /dev/disk/by-id/ paths; two when mirrored"`
	Filesystem string   `json:"filesystem,omitempty" jsonschema:"ext4, btrfs, xfs, f2fs or zfs"`
	Firmware   string   `json:"firmware,omitempty" jsonschema:"uefi, bios or hybrid (boots on both)"`
	Encrypt    bool     `json:"encrypt,omitempty" jsonschema:"encrypt with LUKS (native encryption on zfs)"`
	Mirror     bool     `json:"mirror,omitempty" jsonschema:"keep a full copy on a second disk"`
	SwapGiB    int      `json:"swap_gib,omitempty" jsonschema:"swap size in GiB, 0 for none"`
	RootGiB    int      `json:"root_gib,omitempty" jsonschema:"give / this size and put /home on the rest"`
	Ephemeral  bool     `json:"ephemeral_root,omitempty" jsonschema:"keep / in memory and persist only selected paths"`
	Custom     string   `json:"custom,omitempty" jsonschema:"disko module source that replaces the generated layout"`
}

// Filesystems supported by the disk generator.
var Filesystems = []string{"ext4", "btrfs", "xfs", "f2fs", "zfs"}

// Systems nixplore generates for. x86_64-darwin was dropped from nixpkgs.
var Systems = []string{"x86_64-linux", "aarch64-linux", "aarch64-darwin"}

var (
	flakeName   = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,62}$`)
	unitName    = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.@-]{0,62}$`)
	hostName    = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?$`)
	inputName   = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_-]{0,62}$`)
	channelName = regexp.MustCompile(`^(nixos|nixpkgs)-(unstable|unstable-small|[0-9]{2}\.[0-9]{2})(-small|-darwin)?$`)
	userName    = regexp.MustCompile(`^[a-z_][a-z0-9_-]{0,31}$`)
	pkgAttr     = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_'+-]*(\.("[^"\\$]+"|[A-Za-z0-9_][A-Za-z0-9_'+-]*))*$`)
	refPattern  = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_-]*(#[A-Za-z0-9_.'"-]+)?$`)
	envName     = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	programName = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._+-]*$`)
	command     = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]*$`)
	device      = regexp.MustCompile(`^/dev/[A-Za-z0-9_./:@+-]+$`)
	insecure    = regexp.MustCompile(`^[A-Za-z0-9_.+-]+$`)
	image       = regexp.MustCompile(`^[a-z0-9-]+$`)
)

// ValidName reports whether s can name a flake.
func ValidName(s string) bool { return flakeName.MatchString(s) }

// ValidUser reports whether s is a portable account name.
func ValidUser(s string) bool { return userName.MatchString(s) }

// ValidHost reports whether s is a valid host name.
func ValidHost(s string) bool { return hostName.MatchString(s) }

// Slug turns free text into a valid flake name.
func Slug(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	s = regexp.MustCompile(`[^a-z0-9._-]+`).ReplaceAllString(s, "-")
	s = strings.Trim(s, "-._")
	if len(s) > 60 {
		s = strings.TrimRight(s[:60], "-._")
	}
	return s
}

// Unit returns the unit of the given kind and name, or nil.
func (f *Flake) Unit(kind Kind, name string) *Unit {
	for _, u := range f.Units {
		if u.Kind == kind && u.Name == name {
			return u
		}
	}
	return nil
}

// Find resolves a unit reference. "nixos/laptop" is exact; a bare name works
// when it is unique; an empty reference means the only unit.
func (f *Flake) Find(ref string) (*Unit, error) {
	if ref == "" {
		if len(f.Units) == 1 {
			return f.Units[0], nil
		}
		return nil, fmt.Errorf("%s has %d units, name one of: %s", f.Name, len(f.Units), strings.Join(f.Refs(), ", "))
	}
	if kind, name, ok := strings.Cut(ref, "/"); ok {
		if u := f.Unit(Kind(kind), name); u != nil {
			return u, nil
		}
	} else {
		var found *Unit
		for _, u := range f.Units {
			if u.Name == ref {
				if found != nil {
					return nil, fmt.Errorf("%q is ambiguous, use %s or %s", ref, found.Ref(), u.Ref())
				}
				found = u
			}
		}
		if found != nil {
			return found, nil
		}
	}
	if len(f.Units) == 0 {
		return nil, fmt.Errorf("%s has no units yet", f.Name)
	}
	return nil, fmt.Errorf("no unit %q in %s, expected one of: %s", ref, f.Name, strings.Join(f.Refs(), ", "))
}

// Refs lists the references of all units.
func (f *Flake) Refs() []string {
	out := make([]string, len(f.Units))
	for i, u := range f.Units {
		out[i] = u.Ref()
	}
	return out
}

// HasRoot reports whether a system is tied to the disks of a machine, by a
// disk layout or by its hardware configuration.
func (u *Unit) HasRoot() bool {
	return u.Disk != nil || strings.Contains(u.HardwareConfig, `fileSystems."/"`)
}

// Own finds a file of the user that takes the place of a generated one.
func (f *Flake) Own(path string) *File {
	for i := range f.Files {
		if f.Files[i].Path == path && f.Files[i].Replaces {
			return &f.Files[i]
		}
	}
	return nil
}

// OwnCode finds the file with which the user replaced the settings of a unit.
func (f *Flake) OwnCode(u *Unit) *File { return f.Own(u.Main()) }

// Dir is the directory that holds a unit's files.
func (u *Unit) Dir() string {
	name := SafePath(u.Name)
	switch u.Kind {
	case NixOS:
		return "hosts/" + name
	case Darwin:
		return "darwin/" + name
	case SystemManager:
		return "systems/" + name
	case Home:
		return "home/" + name
	case Shell:
		return "shells/" + name
	case Package:
		return "packages/" + name
	case Module:
		return "modules/" + string(u.OptionKind()) + "/" + name
	}
	return string(u.Kind) + "/" + name
}

// Main is the file with the code of a unit.
func (u *Unit) Main() string {
	if u.Kind == Package {
		return u.Dir() + "/package.nix"
	}
	return u.Dir() + "/default.nix"
}

// SafePath maps a name to characters that are legal in a Nix path literal.
func SafePath(s string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '.', r == '_', r == '-', r == '+', r == '/':
			return r
		case r == '@':
			return '-'
		}
		return '_'
	}, s)
}

// Ref is the unambiguous kind/name reference of a unit.
func (u *Unit) Ref() string { return string(u.Kind) + "/" + u.Name }

// User is the account a home unit belongs to.
func (u *Unit) User() string {
	if u.Username != "" {
		return u.Username
	}
	name, _, _ := strings.Cut(u.Name, "@")
	return name
}

// OptionKind is the module system whose options this unit accepts.
func (u *Unit) OptionKind() Kind {
	if u.Kind == Module && u.Module != nil {
		return u.Module.Target
	}
	return u.Kind
}

// Option returns the assignment for path, or nil.
func (u *Unit) Option(p string) *Option {
	want := canonical(p)
	for i := range u.Options {
		if canonical(u.Options[i].Path) == want {
			return &u.Options[i]
		}
	}
	return nil
}

// Set assigns an option, replacing an earlier assignment of the same path. The
// value may be plain Go data or a nixexpr.Raw.
func (u *Unit) Set(p string, value any) *Option {
	if raw, ok := value.(nixexpr.Raw); ok {
		value = map[string]any{nixexpr.RawKey: string(raw)}
	}
	data, err := json.Marshal(value)
	if err != nil {
		panic(fmt.Sprintf("option %s: %v", p, err)) // programmer error in a recipe
	}
	if o := u.Option(p); o != nil {
		o.Value = data
		u.dropShadowed(o)
		return u.Option(p)
	}
	if o := u.within(p, func(set map[string]json.RawMessage, key string) { set[key] = data }); o != nil {
		return o
	}
	u.Options = append(u.Options, Option{Path: canonical(p), Value: data})
	u.dropShadowed(&u.Options[len(u.Options)-1])
	return u.Option(p)
}

// within looks for an option that holds a set with a value for p, such as
// services.nginx = { enable = true; } for services.nginx.enable. Nix reports
// a conflict when both are assigned, so the change is made inside of the set.
func (u *Unit) within(p string, change func(set map[string]json.RawMessage, key string)) *Option {
	path, err := nixexpr.SplitPath(p)
	if err != nil {
		return nil
	}
	for i := range u.Options {
		o := &u.Options[i]
		outer, err := nixexpr.SplitPath(o.Path)
		if err != nil || len(outer) >= len(path) || !slices.Equal(outer, path[:len(outer)]) {
			continue
		}
		if data, ok := edit(o.Value, path[len(outer):], change); ok {
			o.Value = data
			return o
		}
	}
	return nil
}

// edit applies change to the set that holds the last key of path. It reports
// false when the value has nothing at that path.
func edit(value json.RawMessage, path []string, change func(map[string]json.RawMessage, string)) (json.RawMessage, bool) {
	var set map[string]json.RawMessage
	if json.Unmarshal(value, &set) != nil || set == nil {
		return nil, false
	}
	inner, ok := set[path[0]]
	if !ok {
		return nil, false
	}
	if len(path) == 1 {
		change(set, path[0])
	} else {
		if inner, ok = edit(inner, path[1:], change); !ok {
			return nil, false
		}
		set[path[0]] = inner
	}
	data, err := json.Marshal(set)
	return data, err == nil
}

// dropShadowed removes options that o assigns as well.
func (u *Unit) dropShadowed(o *Option) {
	outer, err := nixexpr.SplitPath(o.Path)
	if err != nil {
		return
	}
	value, self := o.Value, o.Path
	u.Options = slices.DeleteFunc(u.Options, func(x Option) bool {
		path, err := nixexpr.SplitPath(x.Path)
		if err != nil || x.Path == self || len(path) <= len(outer) || !slices.Equal(outer, path[:len(outer)]) {
			return false
		}
		_, taken := edit(value, path[len(outer):], func(map[string]json.RawMessage, string) {})
		return taken
	})
}

func (u *Unit) Unset(p string) bool {
	want := canonical(p)
	n := len(u.Options)
	u.Options = slices.DeleteFunc(u.Options, func(o Option) bool { return canonical(o.Path) == want })
	if len(u.Options) != n {
		return true
	}
	return u.within(p, func(set map[string]json.RawMessage, key string) { delete(set, key) }) != nil
}

// Enabled reports whether a boolean option is set to true.
func (u *Unit) Enabled(p string) bool {
	o := u.Option(p)
	return o != nil && string(o.Value) == "true"
}

// AddPackages appends packages that are not listed yet.
func (u *Unit) AddPackages(names ...string) (added []string) {
	for _, n := range names {
		if n = strings.TrimSpace(n); n != "" && !slices.Contains(u.Packages, n) {
			u.Packages = append(u.Packages, n)
			added = append(added, n)
		}
	}
	return added
}

// AddImport appends a module import once.
func (u *Unit) AddImport(ref string) bool {
	if slices.Contains(u.Imports, ref) {
		return false
	}
	u.Imports = append(u.Imports, ref)
	return true
}

func canonical(p string) string {
	parts, err := nixexpr.SplitPath(p)
	if err != nil {
		return strings.TrimSpace(p)
	}
	return nixexpr.AttrPath(parts)
}

// Clone returns a deep copy.
func (f *Flake) Clone() *Flake {
	data, err := json.Marshal(f)
	if err != nil {
		panic(err)
	}
	var c Flake
	if err := json.Unmarshal(data, &c); err != nil {
		panic(err)
	}
	return &c
}

// Ref is a parsed package, module or overlay reference.
type Ref struct {
	Input string // empty for nixpkgs attributes, "self" for this flake
	Attr  string
	Path  string // ./file
}

// ParseRef parses "attr.path", "input#name", "self#name" and "./path".
func ParseRef(s string) Ref {
	if strings.HasPrefix(s, "./") {
		return Ref{Path: s}
	}
	if in, attr, ok := strings.Cut(s, "#"); ok {
		return Ref{Input: in, Attr: attr}
	}
	return Ref{Attr: s}
}

// CleanPath validates a repository-relative path and returns it normalised.
func CleanPath(p string) (string, error) {
	c := path.Clean(strings.TrimPrefix(strings.TrimSpace(p), "./"))
	switch {
	case p == "" || c == "." || strings.HasPrefix(c, "/") || c == ".." || strings.HasPrefix(c, "../"):
		return "", fmt.Errorf("%q is not a path inside the flake", p)
	case c == ".git" || strings.HasPrefix(c, ".git/"):
		return "", fmt.Errorf("%q is reserved by git", p)
	case strings.ContainsAny(c, "\x00\n\r"):
		return "", fmt.Errorf("%q contains control characters", p)
	}
	return c, nil
}

// ValidPackage reports whether s names a package, as attribute or input#name.
func ValidPackage(s string) bool { return checkPackage(s) == nil }

// ValidImport reports whether s names a module of an input.
func ValidImport(s string) bool { return refPattern.MatchString(s) }
