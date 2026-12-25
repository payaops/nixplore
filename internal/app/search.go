package app

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"nixplore/internal/catalog"
	"nixplore/internal/jobs"
	"nixplore/internal/known"
	"nixplore/internal/model"
	"nixplore/internal/store"
)

func init() {
	register(Op{Name: "search_packages", Title: "Search packages", Group: "Search", Use: "search [QUERY...]", Idempotent: true,
		Description: "Finds packages in nixpkgs by name, command or description, best match first. Besides words it understands " + catalog.Operators + ". Use the attr of a result to add the package to a flake."}, (*App).SearchPackages)
	register(Op{Name: "get_package", Title: "Show a package", Group: "Search", Use: "package ATTR", Idempotent: true,
		Description: "Shows the details of a package, and the options that configure it. Enabling such an option is usually better than only installing the package."}, (*App).GetPackage)
	register(Op{Name: "search_options", Title: "Search options", Group: "Search", Use: "options [QUERY...]", Idempotent: true,
		Description: "Finds configuration options of NixOS, Home Manager, nix-darwin or system-manager by path or description. Besides words it understands " + catalog.Operators + ", where a name is a part of the path for = and the whole path for ^ and $."}, (*App).SearchOptions)
	register(Op{Name: "get_option", Title: "Show an option", Group: "Search", Use: "option [PATH]", Idempotent: true,
		Description: "Shows the documentation of an option, and what is below a path such as services.nginx. An empty path lists the top level."}, (*App).GetOption)
	register(Op{Name: "search_hardware", Title: "Search hardware profiles", Group: "Search", Use: "hardware [QUERY...]", Idempotent: true,
		Description: "Finds tuned settings for a computer model in nixos-hardware. Import one with the change add_imports and the name nixos-hardware#ATTR."}, (*App).SearchHardware)
	register(Op{Name: "search_flakes", Title: "Search flakes", Group: "Search", Use: "flakes [QUERY...]", Idempotent: true,
		Description: "Finds well-known flakes that can be used as inputs, such as disko or stylix, and flakes that people published on this server."}, (*App).SearchFlakes)
	register(Op{Name: "list_categories", Title: "List categories", Group: "Search", Use: "categories", Idempotent: true,
		Description: "Lists the categories of packages, options and flakes, with the number of entries."}, (*App).ListCategories)
	register(Op{Name: "get_reference", Title: "Look up valid values", Group: "Search", Use: "reference [TOPIC]", Idempotent: true,
		Description: "Lists valid values: nixpkgs channels, platforms, image formats, package builders, file systems, licenses, time zones, locales and keyboard layouts."}, (*App).GetReference)
	register(Op{Name: "index_status", Title: "Show the state of the search index", Group: "Search", Use: "index status", Idempotent: true,
		Description: "Shows which releases of packages and options can be searched, and how old the data is."}, (*App).IndexStatus)
	register(Op{Name: "sync_index", Title: "Refresh the search index", Group: "Search", Use: "index sync", Scope: store.AdminScope, Idempotent: true, Open: true,
		Description: "Downloads the current packages and options. Returns a job; the first run takes a few minutes."}, (*App).SyncIndex)
}

// indexOf turns channels into the releases of the search index.
func indexOf(s string) string {
	if s == "" || strings.HasPrefix(s, "nix") || s == catalog.Unstable {
		return catalog.ReleaseOf(s)
	}
	return s
}

// SearchPackages finds packages.
func (a *App) SearchPackages(ctx context.Context, q catalog.PackageQuery) (catalog.PackageResult, error) {
	q.Release = a.Catalog.Resolve(ctx, "packages", indexOf(q.Release))
	r, err := a.Catalog.SearchPackages(ctx, q)
	if errors.Is(err, catalog.ErrQuery) {
		return r, problem(Invalid, "%s, leave some out", err)
	}
	if err == nil && r.Total == 0 && !a.Catalog.Has(ctx, "packages", q.Release) {
		return r, problem(Unavailable, "the search index is empty, fill it with: nixplore index sync")
	}
	return r, err
}

// PackageRef names a package.
type PackageRef struct {
	Attr    string `json:"attr" jsonschema:"attribute path, such as firefox or python3Packages.requests"`
	Release string `json:"release,omitempty" jsonschema:"release number or channel, defaults to the current stable release"`
}

// PackageView is everything known about a package.
type PackageView struct {
	catalog.Package
	Release string            `json:"release"`
	Source  string            `json:"source_url,omitempty"`
	Modules []catalog.Option  `json:"modules,omitempty" jsonschema:"options that set this package up; prefer them to only installing it"`
	Related []catalog.Related `json:"related,omitempty" jsonschema:"other builds of this program, and packages with the same purpose"`
	Try     string            `json:"try" jsonschema:"command that runs the package without installing it"`
}

// GetPackage shows a package.
func (a *App) GetPackage(ctx context.Context, in PackageRef) (*PackageView, error) {
	rel := a.Catalog.Resolve(ctx, "packages", indexOf(in.Release))
	p, err := a.Catalog.Package(ctx, rel, strings.TrimPrefix(in.Attr, "pkgs."))
	if errors.Is(err, catalog.ErrNotFound) {
		msg := fmt.Sprintf("there is no package %q in release %s", in.Attr, rel)
		if s := a.Catalog.SimilarPackages(ctx, rel, in.Attr, 5); len(s) > 0 {
			msg += "; similar: " + strings.Join(s, ", ")
		}
		return nil, problem(NotFound, "%s", msg)
	}
	if err != nil {
		return nil, err
	}
	v := &PackageView{Package: p, Release: rel, Source: p.SourceURL(rel), Try: "nix run nixpkgs#" + p.Attr}
	if p.Program == "" {
		v.Try = "nix shell nixpkgs#" + p.Attr
	}
	for _, s := range []string{"nixos", "home", "darwin"} {
		if m, err := a.Catalog.ModulesFor(ctx, s, a.Catalog.Resolve(ctx, s, rel), p, false); err == nil {
			v.Modules = append(v.Modules, m...)
		}
	}
	if v.Related, err = a.Catalog.Related(ctx, rel, p, 9); err != nil {
		return nil, err
	}
	return v, nil
}

// SearchOptions finds options.
func (a *App) SearchOptions(ctx context.Context, q catalog.OptionQuery) (catalog.OptionResult, error) {
	if q.Source == "" {
		q.Source = "nixos"
	}
	if !slices.Contains(catalog.OptionSources, q.Source) {
		return catalog.OptionResult{}, problem(Invalid, "unknown source %q, expected one of: %s", q.Source, strings.Join(catalog.OptionSources, ", "))
	}
	q.Release = a.Catalog.Resolve(ctx, q.Source, indexOf(q.Release))
	r, err := a.Catalog.SearchOptions(ctx, q)
	if errors.Is(err, catalog.ErrQuery) {
		return r, problem(Invalid, "%s, leave some out", err)
	}
	if err == nil && r.Total == 0 && !a.Catalog.Has(ctx, q.Source, q.Release) {
		return r, problem(Unavailable, "the options of %s are not indexed yet, fetch them with: nixplore index sync", catalog.SourceTitle(q.Source))
	}
	return r, err
}

// OptionRef names an option.
type OptionRef struct {
	Path    string `json:"path,omitempty" jsonschema:"option path or the beginning of one, such as services.nginx.enable or services"`
	Source  string `json:"source,omitempty" jsonschema:"module system: nixos (default), home, darwin or system-manager"`
	Release string `json:"release,omitempty" jsonschema:"release number or channel, defaults to the current stable release"`
}

// OptionView is the documentation of an option and its surroundings.
type OptionView struct {
	Path     string          `json:"path"`
	Source   string          `json:"source"`
	Release  string          `json:"release"`
	Option   *catalog.Option `json:"option,omitempty"`
	Type     *catalog.Type   `json:"parsed_type,omitempty"`
	URL      string          `json:"source_url,omitempty"`
	Children []catalog.Node  `json:"children,omitempty" jsonschema:"what is below this path"`
}

// GetOption shows an option or a part of the option tree.
func (a *App) GetOption(ctx context.Context, in OptionRef) (*OptionView, error) {
	if in.Source == "" {
		in.Source = "nixos"
	}
	v := &OptionView{Path: in.Path, Source: in.Source, Release: a.Catalog.Resolve(ctx, in.Source, indexOf(in.Release))}
	if in.Path != "" {
		o, err := a.Catalog.Option(ctx, in.Source, v.Release, in.Path)
		if err == nil {
			t := catalog.ParseType(o.Type)
			v.Option, v.Type, v.URL = &o, &t, o.DeclaredURL(v.Release)
		} else if !errors.Is(err, catalog.ErrNotFound) {
			return nil, err
		}
	}
	path := in.Path
	if x, err := a.Catalog.Index(ctx, in.Source, v.Release); err == nil && path != "" {
		path = x.Documented(ctx, path)
	}
	children, err := a.Catalog.Children(ctx, in.Source, v.Release, path)
	if err != nil && !errors.Is(err, catalog.ErrNotFound) {
		return nil, err
	}
	for _, c := range children {
		if c.Path != path {
			c.Path = in.Path + strings.TrimPrefix(c.Path, path) // with the names of the question
			v.Children = append(v.Children, c)
		}
	}
	if v.Option == nil && len(v.Children) == 0 {
		msg := fmt.Sprintf("%s has no option %s", catalog.SourceTitle(in.Source), in.Path)
		if x, err := a.Catalog.Index(ctx, in.Source, v.Release); err == nil {
			if s := x.SimilarOptions(ctx, in.Path, 5); len(s) > 0 {
				msg += "; similar: " + strings.Join(s, ", ")
			}
		} else {
			return nil, problem(Unavailable, "the options of %s are not indexed yet, fetch them with: nixplore index sync", catalog.SourceTitle(in.Source))
		}
		return nil, problem(NotFound, "%s", msg)
	}
	return v, nil
}

// HardwareQuery selects hardware profiles.
type HardwareQuery struct {
	Query string `json:"query,omitempty" jsonschema:"model or vendor, such as thinkpad x1 carbon"`
	Limit int    `json:"limit,omitempty" jsonschema:"at most this many results, 20 by default"`
}

// HardwareResult lists hardware profiles.
type HardwareResult struct {
	Profiles []catalog.Hardware `json:"profiles"`
}

// SearchHardware finds hardware profiles.
func (a *App) SearchHardware(ctx context.Context, q HardwareQuery) (HardwareResult, error) {
	if q.Limit <= 0 {
		q.Limit = 20
	}
	h, err := a.Catalog.Hardware(ctx, q.Query, min(q.Limit, 500))
	return HardwareResult{h}, err
}

// FlakeQuery selects flakes.
type FlakeQuery struct {
	Query    string `json:"query,omitempty" jsonschema:"words to look for"`
	Category string `json:"category,omitempty" jsonschema:"category, see list_categories"`
}

// KnownFlake is a well-known flake and how it is used here.
type KnownFlake struct {
	Name     string            `json:"name" jsonschema:"name of the input"`
	Title    string            `json:"title"`
	Summary  string            `json:"summary"`
	Category string            `json:"category"`
	URL      string            `json:"url"`
	Modules  map[string]string `json:"modules,omitempty" jsonschema:"kinds of units that can import it, with the name of the module"`
	Overlay  string            `json:"overlay,omitempty"`
	Package  string            `json:"package,omitempty"`
	Homepage string            `json:"homepage,omitempty"`
}

// FlakeResult lists flakes from two places.
type FlakeResult struct {
	Known     []KnownFlake   `json:"known" jsonschema:"projects to use as inputs; adding their module with add_imports also adds the input"`
	Published []FlakeSummary `json:"published" jsonschema:"flakes published on this server; copy one with fork_flake"`
}

// SearchFlakes finds flakes to use as inputs or to copy.
func (a *App) SearchFlakes(ctx context.Context, q FlakeQuery) (FlakeResult, error) {
	out := FlakeResult{Known: []KnownFlake{}, Published: []FlakeSummary{}}
	for _, k := range catalog.SearchFlakes(q.Query, q.Category) {
		out.Known = append(out.Known, KnownFlake{k.Name, k.Title, k.Summary, k.Category, k.URL, k.Modules, k.Overlay, k.Package, k.Homepage})
	}
	published, _, err := a.Store.Flakes(ctx, store.FlakeFilter{Query: q.Query, Tag: q.Category, Limit: 50})
	for _, f := range published {
		out.Published = append(out.Published, summarize(f))
	}
	return out, err
}

// CategoryQuery selects lists of categories.
type CategoryQuery struct {
	Source  string `json:"source,omitempty" jsonschema:"module system for the option categories: nixos (default), home, darwin or system-manager"`
	Release string `json:"release,omitempty" jsonschema:"release number or channel, defaults to the current stable release"`
}

// Categories are the ways to browse.
type Categories struct {
	Packages    []catalog.Category `json:"packages"`
	Collections []catalog.Category `json:"collections" jsonschema:"package sets, such as python3Packages"`
	Options     []catalog.Category `json:"options"`
	Flakes      []string           `json:"flakes" jsonschema:"also used as tags of published flakes"`
}

// ListCategories lists all categories.
func (a *App) ListCategories(ctx context.Context, in CategoryQuery) (out Categories, err error) {
	if in.Source == "" {
		in.Source = "nixos"
	}
	rel := a.Catalog.Resolve(ctx, "packages", indexOf(in.Release))
	if out.Packages, err = a.Catalog.PackageCategoryCounts(ctx, rel); err != nil {
		return out, err
	}
	if out.Collections, err = a.Catalog.Collections(ctx, rel); err != nil {
		return out, err
	}
	out.Options, err = a.Catalog.OptionCategoryCounts(ctx, in.Source, a.Catalog.Resolve(ctx, in.Source, indexOf(in.Release)))
	out.Flakes = known.FlakeCategories
	return out, err
}

// TopicRef names a list of values.
type TopicRef struct {
	Topic string `json:"topic,omitempty" jsonschema:"channels, systems, images, builders, filesystems, licenses, timezones, locales or keyboards; empty for the short ones"`
}

// Value is an entry of a reference list.
type Value struct {
	Value string `json:"value"`
	Title string `json:"title,omitempty"`
	Note  string `json:"note,omitempty"`
}

// Builders explains the ways to build a package.
var Builders = []Value{
	{"stdenv", "Make or Autotools", "./configure, make and make install"},
	{"cmake", "CMake", ""}, {"meson", "Meson", ""},
	{"go", "Go", "buildGoModule, needs deps_hash"}, {"rust", "Rust", "buildRustPackage, needs deps_hash"},
	{"python", "Python", "buildPythonApplication"}, {"node", "Node.js", "buildNpmPackage, needs package-lock.json and deps_hash"},
	{"script", "Shell script", "writeShellApplication, checked with ShellCheck"},
	{"binary", "Prebuilt program", "a downloaded program or archive, patched to run on NixOS"}, {"appimage", "AppImage", ""},
}

// GetReference lists valid values.
func (a *App) GetReference(_ context.Context, in TopicRef) (map[string][]Value, error) {
	items := func(list []known.Item) []Value {
		out := make([]Value, len(list))
		for i, x := range list {
			out[i] = Value{Value: x.Value, Title: x.Label}
		}
		return out
	}
	all := map[string]func() []Value{
		"channels": func() (out []Value) {
			for _, c := range known.Channels() {
				out = append(out, Value{Value: c.Name, Note: c.Status})
			}
			return out
		},
		"systems": func() (out []Value) {
			for _, s := range model.Systems {
				out = append(out, Value{Value: s})
			}
			return out
		},
		"images": func() (out []Value) {
			for _, i := range known.Images {
				out = append(out, Value{i.ID, i.Title, i.Summary})
			}
			return out
		},
		"filesystems": func() (out []Value) {
			for _, s := range model.Filesystems {
				out = append(out, Value{Value: s})
			}
			return out
		},
		"builders":  func() []Value { return Builders },
		"licenses":  func() []Value { return items(known.Licenses()) },
		"timezones": func() []Value { return items(known.Timezones()) },
		"locales":   func() []Value { return items(known.Locales()) },
		"keyboards": func() []Value { return items(known.Keyboards()) },
	}
	short := []string{"channels", "systems", "images", "builders", "filesystems"}
	if in.Topic != "" {
		if all[in.Topic] == nil {
			return nil, problem(NotFound, "unknown topic %q, expected channels, systems, images, builders, filesystems, licenses, timezones, locales or keyboards", in.Topic)
		}
		short = []string{in.Topic}
	}
	out := map[string][]Value{}
	for _, t := range short {
		out[t] = all[t]()
	}
	return out, nil
}

// IndexState describes the search index.
type IndexState struct {
	Sources []catalog.Source `json:"sources"`
	Stale   bool             `json:"stale" jsonschema:"whether it is time for sync_index"`
}

// IndexStatus shows how old the search index is. Error messages may contain
// details of the server, only administrators get them.
func (a *App) IndexStatus(ctx context.Context, _ none) (IndexState, error) {
	s, err := a.Catalog.Status(ctx)
	if !ActorFrom(ctx).User.IsAdmin() {
		for i := range s {
			if s[i].Error != "" {
				s[i].Error = "the last update failed"
			}
		}
	}
	st := IndexState{Sources: s, Stale: true}
	for _, x := range s {
		if x.ID == "packages" && time.Since(x.Synced) < 7*24*time.Hour {
			st.Stale = false
		}
	}
	return st, err
}

// SyncRequest selects what to download.
type SyncRequest struct {
	Releases []string `json:"releases,omitempty" jsonschema:"releases or channels; by default the current stable release and unstable"`
	Sources  []string `json:"sources,omitempty" jsonschema:"packages, nixos, home, darwin, system-manager or hardware; everything by default"`
	Force    bool     `json:"force,omitempty" jsonschema:"download even when nothing changed"`
}

// SyncIndex refreshes the search index in the background.
func (a *App) SyncIndex(ctx context.Context, in SyncRequest) (*JobView, error) {
	for _, s := range in.Sources {
		if !slices.Contains(catalog.SourceIDs, s) {
			return nil, problem(Invalid, "unknown source %q, expected one of: %s", s, strings.Join(catalog.SourceIDs, ", "))
		}
	}
	if len(in.Releases) == 0 {
		in.Releases = []string{known.DefaultChannel(), catalog.Unstable}
	}
	var steps []store.Step
	for _, r := range in.Releases {
		steps = append(steps, store.Step{ID: indexOf(r), Title: "Packages and options of " + indexOf(r)})
	}
	return a.start(ctx, jobs.Spec{Kind: "sync", Title: "Refresh the search index", Steps: steps}, func(ctx context.Context, r *jobs.Run) (any, error) {
		var failed error
		for _, rel := range in.Releases {
			rel := indexOf(rel)
			err := r.Do(ctx, rel, func(log func(string)) (string, error) {
				return "", a.Catalog.Sync(ctx, catalog.SyncOptions{Sources: in.Sources, Release: rel, Force: in.Force,
					Log: func(format string, args ...any) { log(fmt.Sprintf(format, args...)) }})
			})
			failed = errors.Join(failed, err)
		}
		return nil, failed
	})
}
