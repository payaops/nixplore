// Package vet finds mistakes in a flake without evaluating it: packages and
// options that do not exist, values of the wrong type, and settings that are
// valid on their own but do not work together.
package vet

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"regexp"
	"slices"
	"sort"
	"strings"

	"nixplore/internal/catalog"
	"nixplore/internal/gen"
	"nixplore/internal/known"
	"nixplore/internal/model"
	"nixplore/internal/nixexpr"
)

// Severity ranks a finding.
type Severity string

// Severities. An error will not build or not work, a warning probably is not
// what the user wants, and info is a suggestion.
const (
	Error   Severity = "error"
	Warning Severity = "warning"
	Info    Severity = "info"
)

// Finding is one problem.
type Finding struct {
	Severity Severity `json:"severity" jsonschema:"error, warning or info"`
	Code     string   `json:"code" jsonschema:"stable identifier of the check"`
	Unit     string   `json:"unit,omitempty"`
	Where    string   `json:"where,omitempty" jsonschema:"option, package, input or file concerned"`
	Message  string   `json:"message"`
	Fixes    []Fix    `json:"fixes,omitempty" jsonschema:"changes that resolve the finding, best first; apply them with edit_flake"`
}

// Fix is a change set that resolves a finding.
type Fix struct {
	Title   string         `json:"title"`
	Changes []model.Change `json:"changes"`
	// Clear fixes repair a slip and decide nothing for the person: no ports, no
	// terms, no boot loader, and nothing is removed.
	Clear bool `json:"clear,omitempty" jsonschema:"repairs a slip without deciding anything; fix_flake applies only these"`
}

// ClearFix returns the fix that needs no decision, or nil.
func (f Finding) ClearFix() *Fix {
	if f.Severity == Info {
		return nil
	}
	for i := range f.Fixes {
		if f.Fixes[i].Clear {
			return &f.Fixes[i]
		}
	}
	return nil
}

// Key tells findings of a flake apart.
func (f Finding) Key() string { return f.Code + "\x00" + f.Unit + "\x00" + f.Where }

// Errors counts the findings that prevent the flake from working.
func Errors(fs []Finding) int {
	n := 0
	for _, f := range fs {
		if f.Severity == Error {
			n++
		}
	}
	return n
}

type checker struct {
	ctx  context.Context
	cat  *catalog.Catalog
	f    *model.Flake
	out  []Finding
	seen map[string]bool
}

// Run checks a flake. The catalog may be nil or incomplete, in which case the
// checks that depend on it are left out.
func Run(ctx context.Context, cat *catalog.Catalog, f *model.Flake) []Finding {
	c := &checker{ctx: ctx, cat: cat, f: f, seen: map[string]bool{}}
	c.flake()
	for _, u := range f.Units {
		if own := f.OwnCode(u); own != nil {
			// The settings have no effect, but they are still part of the repository.
			c.secrets(u)
			c.add(Finding{Severity: Info, Code: "own-code", Unit: u.Ref(), Where: own.Path, Message: fmt.Sprintf("You write %s yourself, so the packages and options of this unit have no effect.", own.Path),
				Fixes: []Fix{change("Let nixplore write it again, from the settings", model.Change{Do: "delete_file", Unit: "flake", Path: own.Path})}})
			c.imported(u, own)
			continue
		}
		c.packages(u)
		if u.Kind.HasOptions() {
			c.files(u)
			c.options(u)
		}
		switch u.Kind {
		case model.NixOS:
			c.nixos(u)
		case model.Darwin:
			c.darwin(u)
		case model.Home:
			c.home(u)
		case model.Package:
			c.recipe(u)
		}
	}
	order := map[Severity]int{Error: 0, Warning: 1, Info: 2}
	sort.SliceStable(c.out, func(i, j int) bool { return order[c.out[i].Severity] < order[c.out[j].Severity] })
	return c.out
}

func (c *checker) add(f Finding) {
	key := f.Key()
	if !c.seen[key] {
		c.seen[key] = true
		c.out = append(c.out, f)
	}
}

func change(title string, changes ...model.Change) Fix { return Fix{Title: title, Changes: changes} }

// slip is a change that needs no decision, see Fix.Clear.
func slip(title string, changes ...model.Change) Fix {
	return Fix{Title: title, Changes: changes, Clear: true}
}

// meant finds the name that somebody misspelt: the only one that differs in
// very few letters. It returns -1 when that is a guess.
func meant(name string, similar []string) int {
	best, at, tie := min(2, len(name)/4)+1, -1, false
	for i, s := range similar {
		switch d := distance(name, s); {
		case d < best:
			best, at, tie = d, i, false
		case d == best && at >= 0:
			tie = true
		}
	}
	if tie {
		return -1
	}
	return at
}

// distance counts the letters to insert, remove, replace or swap.
func distance(a, b string) int {
	x, y := []rune(a), []rune(b)
	d := make([][]int, len(x)+1)
	for i := range d {
		d[i] = make([]int, len(y)+1)
		d[i][0] = i
	}
	for j := range d[0] {
		d[0][j] = j
	}
	for i := 1; i <= len(x); i++ {
		for j := 1; j <= len(y); j++ {
			cost := 1
			if x[i-1] == y[j-1] {
				cost = 0
			}
			d[i][j] = min(d[i-1][j]+1, d[i][j-1]+1, d[i-1][j-1]+cost)
			if i > 1 && j > 1 && x[i-1] == y[j-2] && x[i-2] == y[j-1] {
				d[i][j] = min(d[i][j], d[i-2][j-2]+1)
			}
		}
	}
	return d[len(x)][len(y)]
}

func patch(do, unit string, fields map[string]any) model.Change {
	data, _ := json.Marshal(fields)
	return model.Change{Do: do, Unit: unit, Patch: data}
}

func set(u *model.Unit, path string, value any) model.Change {
	return model.SetOption(u.Ref(), path, value)
}

func (c *checker) flake() {
	f := c.f
	channel := f.Channel
	for _, ch := range known.Channels() {
		if ch.Name == channel && ch.Status == "deprecated" {
			c.add(Finding{Severity: Warning, Code: "channel-deprecated", Where: channel,
				Message: channel + " no longer receives security updates.",
				Fixes:   []Fix{change("Use "+known.DefaultChannel(), patch("patch_flake", "", map[string]any{"channel": known.DefaultChannel()}))}})
		}
	}
	for _, in := range f.Inputs {
		if strings.HasPrefix(in.URL, "path:") || strings.HasPrefix(in.URL, "/") || strings.HasPrefix(in.URL, "git+file:") {
			c.add(Finding{Severity: Warning, Code: "input-local", Where: in.Name,
				Message: fmt.Sprintf("Input %s points to a directory on this machine, so the flake does not work anywhere else.", in.Name)})
		}
		k, ok := known.Lookup(in.Name)
		if ok && k.Release != "" && strings.HasPrefix(in.URL, k.URL) && in.URL != k.URLFor(effectiveChannel(f)) {
			c.add(Finding{Severity: Warning, Code: "input-release", Where: in.Name,
				Message: fmt.Sprintf("Input %s does not match %s, which often leads to errors about missing options.", in.Name, effectiveChannel(f)),
				Fixes: []Fix{slip("Use "+k.URLFor(effectiveChannel(f)),
					model.Change{Do: "add_input", Name: in.Name, URL: k.URLFor(effectiveChannel(f)), Follows: k.Follows})}})
		}
	}
	for _, x := range f.Files {
		if !strings.HasSuffix(x.Path, ".nix") {
			continue
		}
		if err := nixexpr.CheckFile(x.Content); err != nil {
			c.add(Finding{Severity: Error, Code: "file-syntax", Where: x.Path, Message: fmt.Sprintf("%s is not valid Nix code: %v.", x.Path, err)})
		}
	}
	for _, u := range f.Units {
		for _, o := range u.Options {
			if err := nixexpr.IncompleteJSON(o.Value); err != nil {
				c.add(Finding{Severity: Error, Code: "option-syntax", Unit: u.Ref(), Where: o.Path, Message: fmt.Sprintf("The value of %s is not valid Nix code: %v.", o.Path, err)})
			}
		}
	}
	if own := f.Own("flake.nix"); own != nil {
		for _, u := range f.Units {
			embedded := u.Kind == model.Home && slices.ContainsFunc(f.Units, func(x *model.Unit) bool { return slices.Contains(x.Homes, u.Name) })
			if !embedded && !strings.Contains(own.Content, "./"+u.Dir()) {
				c.add(Finding{Severity: Warning, Code: "not-in-flake", Unit: u.Ref(), Where: own.Path,
					Message: fmt.Sprintf("You write flake.nix yourself, and it does not use ./%s. Without that, %s is not part of the flake.", u.Dir(), u.Ref())})
			}
		}
	}
	if len(f.Units) == 0 {
		c.add(Finding{Severity: Info, Code: "empty", Message: "This flake has no contents yet. Add a system, a shell or a package."})
	}
}

// imported looks for files that nixplore still writes for a unit, but that the
// user's own code does not use.
func (c *checker) imported(u *model.Unit, own *model.File) {
	missing := func(name, what, add string) {
		// Another file of the user may import it as well.
		if slices.ContainsFunc(c.f.Files, func(x model.File) bool { return strings.Contains(x.Content, name) }) {
			return
		}
		c.add(Finding{Severity: Warning, Code: "not-imported", Unit: u.Ref(), Where: own.Path,
			Message: fmt.Sprintf("You write %s yourself, and it does not import ./%s, so %s has no effect. Add %s to its imports.", own.Path, name, what, add)})
	}
	if u.Disk != nil {
		missing("disko.nix", "the disk layout", "./disko.nix and inputs.disko.nixosModules.disko")
	}
	if u.DetectHardware || u.HardwareConfig != "" {
		missing("hardware-configuration.nix", "the detected hardware", "./hardware-configuration.nix")
	}
}

func effectiveChannel(f *model.Flake) string {
	if f.Channel != "" {
		return f.Channel
	}
	return known.DefaultChannel()
}

// Release returns the catalog release that matches the flake's nixpkgs.
func Release(f *model.Flake) string {
	for _, in := range f.Inputs {
		if in.Name == "nixpkgs" {
			return catalog.ReleaseOf(in.URL[strings.LastIndexAny(in.URL, "/=")+1:])
		}
	}
	return catalog.ReleaseOf(effectiveChannel(f))
}

func (c *checker) input(u *model.Unit, name, where string) {
	if name == "" || name == "self" || name == "nixpkgs" {
		return
	}
	if _, ok := known.Lookup(name); ok || slices.ContainsFunc(c.f.Inputs, func(in model.Input) bool { return in.Name == name }) {
		return
	}
	c.add(Finding{Severity: Error, Code: "input-missing", Unit: u.Ref(), Where: where,
		Message: fmt.Sprintf("%s uses the input %q, which is not defined. Add it with its flake URL.", where, name)})
}

// needsModule lists programs that do not work when they are only installed,
// because they need drivers, services or permissions.
var needsModule = map[string]string{
	"steam": "programs.steam.enable", "docker": "virtualisation.docker.enable", "podman": "virtualisation.podman.enable",
	"virt-manager": "programs.virt-manager.enable", "virtualbox": "virtualisation.virtualbox.host.enable", "wireshark": "programs.wireshark.enable",
	"gamemode": "programs.gamemode.enable", "gamescope": "programs.gamescope.enable", "hyprland": "programs.hyprland.enable", "sway": "programs.sway.enable",
	"niri": "programs.niri.enable", "tailscale": "services.tailscale.enable", "flatpak": "services.flatpak.enable", "_1password-gui": "programs._1password-gui.enable",
	"hyprlock": "programs.hyprlock.enable", "swaylock": "security.pam.services.swaylock", "zsh": "programs.zsh.enable", "fish": "programs.fish.enable",
	"nginx": "services.nginx.enable", "postgresql": "services.postgresql.enable", "ollama": "services.ollama.enable", "syncthing": "services.syncthing.enable",
	"solaar": "hardware.logitech.wireless.enable", "openrgb": "services.hardware.openrgb.enable", "kdePackages.kdeconnect-kde": "programs.kdeconnect.enable",
	"droidcam": "programs.droidcam.enable", "corectrl": "programs.corectrl.enable", "lact": "services.lact.enable", "waydroid": "virtualisation.waydroid.enable",
}

func (c *checker) packages(u *model.Unit) {
	for _, r := range append(slices.Clone(u.Overlays), u.Imports...) {
		if ref := model.ParseRef(r); ref.Path == "" {
			name := ref.Input
			if name == "" {
				name = ref.Attr
			}
			c.input(u, name, r)
			if name == "self" && !slices.ContainsFunc(c.f.Units, func(x *model.Unit) bool { return x.Kind == model.Module && x.Name == ref.Attr }) {
				c.add(Finding{Severity: Error, Code: "module-missing", Unit: u.Ref(), Where: r, Message: fmt.Sprintf("This flake has no module %q.", ref.Attr),
					Fixes: []Fix{change("Remove the import", model.Change{Do: "remove_imports", Unit: u.Ref(), Names: []string{r}})}})
			}
			if name == "nixos-hardware" {
				c.hardware(u, r, ref.Attr)
			}
		} else if p, err := model.CleanPath(ref.Path); err == nil && !slices.ContainsFunc(c.f.Files, func(f model.File) bool { return f.Path == p || strings.HasPrefix(f.Path, p+"/") }) {
			c.add(Finding{Severity: Error, Code: "file-missing", Unit: u.Ref(), Where: r, Message: fmt.Sprintf("%s imports %s, but the flake has no such file.", u.Name, p),
				Fixes: []Fix{change("Remove the import", model.Change{Do: "remove_imports", Unit: u.Ref(), Names: []string{r}})}})
		}
	}

	list := slices.Clone(u.Packages)
	if u.Shell != nil {
		list = append(list, u.Shell.Libs...)
	}
	if u.Package != nil {
		list = slices.Concat(list, u.Package.Inputs, u.Package.NativeInputs)
	}
	if len(list) == 0 {
		return
	}
	release := Release(c.f)
	indexed := c.cat != nil && c.cat.Has(c.ctx, "packages", release)
	system := gen.System(c.f, u)
	unfree := c.f.AllowUnfree || u.Enabled("nixpkgs.config.allowUnfree") || u.Option("nixpkgs.config.allowUnfreePredicate") != nil
	var blocked []string
	absent := map[string][]string{} // packages that are missing on a platform
	for _, name := range list {
		ref := model.ParseRef(name)
		if ref.Input != "" {
			c.input(u, ref.Input, name)
			if ref.Input == "self" && c.f.Unit(model.Package, ref.Attr) == nil {
				c.add(Finding{Severity: Error, Code: "package-missing", Unit: u.Ref(), Where: name, Message: fmt.Sprintf("This flake has no package %q.", ref.Attr)})
			}
			continue
		}
		if !indexed {
			continue
		}
		p, err := c.cat.Package(c.ctx, release, ref.Attr)
		if errors.Is(err, catalog.ErrNotFound) {
			if !c.partOfPackage(release, ref.Attr) {
				c.unknownPackage(u, name, release)
			}
			continue
		} else if err != nil {
			continue
		}
		if !p.Free && !unfree {
			blocked = append(blocked, name)
		}
		if p.Broken {
			c.add(Finding{Severity: Error, Code: "package-broken", Unit: u.Ref(), Where: name, Message: name + " is marked as broken in nixpkgs and does not build."})
		}
		if p.Insecure || len(p.Problems) > 0 {
			id := p.Name + "-" + p.Version
			if !slices.Contains(c.f.Insecure, id) {
				why := ""
				if len(p.Problems) > 0 {
					why = " Reason: " + p.Problems[0]
				}
				c.add(Finding{Severity: Error, Code: "package-insecure", Unit: u.Ref(), Where: name,
					Message: name + " has known security problems, so nixpkgs refuses to install it." + why,
					Fixes: []Fix{change("Remove it", model.Change{Do: "remove_packages", Unit: u.Ref(), Names: []string{name}}),
						change("Allow it anyway", patch("patch_flake", "", map[string]any{"insecure_packages": append(slices.Clone(c.f.Insecure), id)}))}})
			}
		}
		if u.Kind != model.Shell && u.Kind != model.Package && len(p.Platforms) > 0 && !slices.Contains(p.Platforms, system) {
			c.add(Finding{Severity: Error, Code: "package-platform", Unit: u.Ref(), Where: name,
				Message: fmt.Sprintf("%s is not available for %s, only for %s.", name, system, strings.Join(p.Platforms, ", ")),
				Fixes:   []Fix{change("Remove it", model.Change{Do: "remove_packages", Unit: u.Ref(), Names: []string{name}})}})
		}
		if (u.Kind == model.Shell || u.Kind == model.Package) && len(p.Platforms) > 0 {
			for _, s := range gen.Platforms(c.f) {
				if !slices.Contains(p.Platforms, s) {
					absent[s] = append(absent[s], name)
				}
			}
		}
		if module := needsModule[name]; module != "" && u.Kind == model.NixOS && u.Option(module) == nil {
			value := any(true)
			if !strings.HasSuffix(module, ".enable") {
				value = map[string]any{}
			}
			c.add(Finding{Severity: Info, Code: "package-module", Unit: u.Ref(), Where: name,
				Message: fmt.Sprintf("Installing %s alone leaves out services or permissions it needs. NixOS sets them up with %s.", name, module),
				Fixes:   []Fix{change("Use "+module, set(u, module, value), model.Change{Do: "remove_packages", Unit: u.Ref(), Names: []string{name}})}})
		}
	}
	c.platforms(u, absent)
	if len(blocked) > 0 {
		c.add(Finding{Severity: Error, Code: "package-unfree", Unit: u.Ref(), Where: strings.Join(blocked, ", "),
			Message: fmt.Sprintf("Non-free license: %s. Nix refuses to install such packages until you allow them.", strings.Join(blocked, ", ")),
			Fixes:   []Fix{change("Allow non-free packages", patch("patch_flake", "", map[string]any{"allow_unfree": true}))}})
	}
}

// platforms tells where a shell or package does not work because something it
// needs is missing there.
func (c *checker) platforms(u *model.Unit, absent map[string][]string) {
	var left, lost, names []string
	for _, s := range gen.Platforms(c.f) {
		if absent[s] == nil {
			left = append(left, s)
			continue
		}
		lost = append(lost, s)
		for _, n := range absent[s] {
			if !slices.Contains(names, n) {
				names = append(names, n)
			}
		}
	}
	if len(lost) == 0 {
		return
	}
	f := Finding{Severity: Info, Code: "package-platform", Unit: u.Ref(), Where: strings.Join(names, ", "),
		Message: fmt.Sprintf("Not available for %s: %s. %s does not work there.", strings.Join(lost, ", "), strings.Join(names, ", "), u.Ref())}
	if !slices.ContainsFunc(names, func(n string) bool { return !slices.Contains(u.Packages, n) }) {
		f.Fixes = []Fix{change("Remove what is missing", model.Change{Do: "remove_packages", Unit: u.Ref(), Names: names})}
	}
	if len(left) == 0 {
		f.Severity, f.Message = Error, fmt.Sprintf("Not available for the platforms of the flake (%s): %s.", strings.Join(lost, ", "), strings.Join(names, ", "))
	} else {
		f.Fixes = append([]Fix{change("Support only "+strings.Join(left, ", "), patch("patch_flake", "", map[string]any{"systems": left}))}, f.Fixes...)
	}
	c.add(f)
}

// partOfPackage recognises single outputs such as openssl.dev, and the
// compiler, which the index does not list.
func (c *checker) partOfPackage(release, attr string) bool {
	if strings.HasPrefix(attr, "stdenv.") {
		return true
	}
	i := strings.LastIndex(attr, ".")
	if i < 0 || !slices.Contains([]string{"out", "dev", "lib", "bin", "man", "doc", "data", "static", "debug"}, attr[i+1:]) {
		return false
	}
	_, err := c.cat.Package(c.ctx, release, attr[:i])
	return err == nil
}

func (c *checker) unknownPackage(u *model.Unit, name, release string) {
	f := Finding{Severity: Error, Code: "package-unknown", Unit: u.Ref(), Where: name, Message: fmt.Sprintf("There is no package %s in %s.", name, label(release))}
	if strings.Contains(name, ".") {
		// The index leaves out repeated sets such as linuxPackages_zen.
		f.Severity, f.Message = Warning, fmt.Sprintf("%s is not in the package index of %s.", name, label(release))
	}
	remove := model.Change{Do: "remove_packages", Unit: u.Ref(), Names: []string{name}}
	similar := c.cat.SimilarPackages(c.ctx, release, name, 3)
	sure := meant(name, similar)
	for i, s := range similar {
		fix := change("Replace with "+s, remove, model.Change{Do: "add_packages", Unit: u.Ref(), Names: []string{s}})
		fix.Clear = i == sure
		f.Fixes = append(f.Fixes, fix)
	}
	if !slices.Contains(u.Packages, name) {
		f.Fixes = nil // listed elsewhere, such as the libraries of a shell
	} else {
		f.Fixes = append(f.Fixes, change("Remove it", remove))
	}
	c.add(f)
}

func label(release string) string {
	if release == catalog.Unstable {
		return "nixos-unstable"
	}
	return "nixos-" + release
}

func (c *checker) hardware(u *model.Unit, ref, attr string) {
	if c.cat == nil {
		return
	}
	if exists, certain := c.cat.HasHardware(c.ctx, strings.Trim(attr, `"`)); certain && !exists {
		f := Finding{Severity: Error, Code: "hardware-unknown", Unit: u.Ref(), Where: ref, Message: fmt.Sprintf("nixos-hardware has no profile %q.", attr)}
		if hs, err := c.cat.Hardware(c.ctx, strings.ReplaceAll(attr, "-", " "), 3); err == nil {
			for _, h := range hs {
				f.Fixes = append(f.Fixes, change("Use "+h.Title, model.Change{Do: "remove_imports", Unit: u.Ref(), Names: []string{ref}},
					model.Change{Do: "add_imports", Unit: u.Ref(), Names: []string{"nixos-hardware#" + h.Attr}}))
			}
		}
		c.add(f)
	}
}

// foreign reports whether a unit imports modules whose options are not in the
// index, so that an unknown option may still be fine.
func foreign(u *model.Unit) bool {
	return slices.ContainsFunc(u.Imports, func(r string) bool {
		return !strings.HasPrefix(r, "nixos-hardware")
	})
}

// fileRef is Nix code that only names a file of the flake.
var fileRef = regexp.MustCompile(`^(?:"\$\{)?(\.\.?/[A-Za-z0-9._+/-]+)(?:\}")?$`)

// files looks for options with a file that somebody has removed. Files next to
// the code of units may be generated, so it leaves them out.
func (c *checker) files(u *model.Unit) {
	for _, o := range u.Options {
		var raw map[string]any
		if json.Unmarshal(o.Value, &raw) != nil {
			continue
		}
		code, _ := raw[nixexpr.RawKey].(string)
		m := fileRef.FindStringSubmatch(strings.TrimSpace(code))
		if m == nil {
			continue
		}
		at := path.Join(gen.Dir(u), m[1])
		if strings.HasPrefix(at, "../") || slices.ContainsFunc(c.f.Units, func(x *model.Unit) bool { return at == gen.Dir(x) || strings.HasPrefix(at, gen.Dir(x)+"/") }) ||
			slices.ContainsFunc(c.f.Files, func(f model.File) bool { return f.Path == at || strings.HasPrefix(f.Path, at+"/") }) {
			continue
		}
		c.add(Finding{Severity: Error, Code: "file-missing", Unit: u.Ref(), Where: o.Path, Message: fmt.Sprintf("%s uses the file %s, but the flake has no such file. Upload it again or change the option.", o.Path, at),
			Fixes: []Fix{change("Remove the option", model.Change{Do: "unset_option", Unit: u.Ref(), Path: o.Path})}})
	}
}

func (c *checker) options(u *model.Unit) {
	if c.cat == nil {
		return
	}
	x, err := c.cat.Index(c.ctx, string(u.OptionKind()), Release(c.f))
	if err != nil {
		return
	}
	for _, o := range u.Options {
		c.option(u, x, o.Path, o.Value, true)
	}
}

func (c *checker) option(u *model.Unit, x *catalog.Index, path string, value json.RawMessage, top bool) {
	fields := func() map[string]json.RawMessage {
		var m map[string]json.RawMessage
		if json.Unmarshal(value, &m) != nil || m[nixexpr.RawKey] != nil {
			return nil
		}
		return m
	}
	descend := func() {
		for k, v := range fields() {
			c.option(u, x, path+"."+nixexpr.AttrName(k), v, false)
		}
	}
	m, err := x.Find(c.ctx, path)
	if errors.Is(err, catalog.ErrNotFound) {
		c.unknownOption(u, x, path, value, top)
		return
	} else if err != nil {
		return
	}
	if m.Option.Path == "" { // a group of options
		if fields() == nil && !strings.Contains(string(value), nixexpr.RawKey) {
			f := Finding{Severity: Error, Code: "option-group", Unit: u.Ref(), Where: path,
				Message: fmt.Sprintf("%s is a group of options, not a setting. Set one of the options below it.", path)}
			enable := path + ".enable"
			if _, err := x.Find(c.ctx, enable); err == nil && top {
				if on, ok := (catalog.Type{Kind: catalog.TBool}).Convert(value); ok || string(value) == "true" || string(value) == "false" {
					if !ok {
						on = value
					}
					f.Fixes = []Fix{slip("Set "+enable, model.Change{Do: "unset_option", Unit: u.Ref(), Path: path},
						model.Change{Do: "set_option", Unit: u.Ref(), Path: enable, Value: on})}
				}
			}
			c.add(f)
			return
		}
		descend()
		return
	}
	t := m.Type()
	if why := t.Check(value); why != "" {
		f := Finding{Severity: Error, Code: "option-type", Unit: u.Ref(), Where: path,
			Message: fmt.Sprintf("%s %s. Type: %s.", path, why, m.Option.Type)}
		if better, ok := t.Convert(value); ok {
			f.Fixes = append(f.Fixes, slip("Use "+shown(better), model.Change{Do: "set_option", Unit: u.Ref(), Path: path, Value: better}))
		}
		c.add(f)
		return
	}
	if t.Kind == catalog.TAttrs && m.Group {
		descend()
	}
}

// shown writes a value the way it appears in Nix code.
func shown(value json.RawMessage) string {
	x, err := nixexpr.ParseJSON(value)
	if err != nil {
		return string(value)
	}
	text := []rune(nixexpr.Inline(x))
	if len(text) > 60 {
		return string(text[:60]) + "…"
	}
	return string(text)
}

func (c *checker) unknownOption(u *model.Unit, x *catalog.Index, path string, value json.RawMessage, top bool) {
	kind := string(u.OptionKind())
	if k, ok := known.ModuleFor(kind, path); ok {
		imported := slices.ContainsFunc(u.Imports, func(r string) bool {
			ref := model.ParseRef(r)
			return ref.Input == k.Name || ref.Input == "" && ref.Attr == k.Name
		})
		builtin := k.Name == "home-manager" && len(u.Homes) > 0 || k.Name == "disko" && u.Disk != nil ||
			k.Name == "impermanence" && u.Disk != nil && u.Disk.Ephemeral
		if !imported && !builtin {
			c.add(Finding{Severity: Error, Code: "option-module", Unit: u.Ref(), Where: path,
				Message: fmt.Sprintf("%s comes from %s, which is not imported.", path, k.Title),
				Fixes:   []Fix{slip("Import "+k.Title, model.Change{Do: "add_imports", Unit: u.Ref(), Names: []string{k.Name}})}})
		}
		return
	}
	// Modules in this flake may declare options of their own.
	for _, m := range c.f.Units {
		if m.Kind == model.Module && m.Module != nil && m.Module.Enable != "" && strings.HasPrefix(path, strings.TrimSuffix(m.Module.Enable, ".enable")) {
			return
		}
	}
	segments := catalog.Segments(path)
	if strings.HasPrefix(path, "_module.") {
		return
	}
	if foreign(u) {
		parent := nixexpr.AttrName(segments[0])
		if len(segments) > 2 {
			parent += "." + nixexpr.AttrName(segments[1])
		}
		if m, err := x.Find(c.ctx, parent); err != nil || !m.Group || len(segments) <= 2 {
			return // probably declared by one of the imported modules
		}
	}
	f := Finding{Severity: Error, Code: "option-unknown", Unit: u.Ref(), Where: path,
		Message: fmt.Sprintf("%s has no option %s in %s.", catalog.SourceTitle(kind), path, label(x.Release()))}
	if top {
		unset := model.Change{Do: "unset_option", Unit: u.Ref(), Path: path}
		var similar []string
		for _, s := range x.SimilarOptions(c.ctx, path, 3) {
			if s = fillNames(s, segments); s != "" {
				similar = append(similar, s)
			}
		}
		sure := meant(path, similar)
		for i, s := range similar {
			fix := change("Use "+s, unset, model.Change{Do: "set_option", Unit: u.Ref(), Path: s, Value: value})
			fix.Clear = i == sure && u.Option(s) == nil // never overwrite what is set already
			f.Fixes = append(f.Fixes, fix)
		}
		f.Fixes = append(f.Fixes, change("Remove it", unset))
	}
	c.add(f)
}

// fillNames puts the user's names back into a documented path.
func fillNames(doc string, names []string) string {
	parts := catalog.Segments(doc)
	for i, p := range parts {
		if p == "*" || strings.HasPrefix(p, "<") {
			if len(parts) != len(names) {
				return ""
			}
			parts[i] = names[i]
		}
	}
	return nixexpr.AttrPath(parts)
}
