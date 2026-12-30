package server

import (
	"encoding/json"
	"fmt"
	"html/template"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"nixplore/internal/app"
	"nixplore/internal/catalog"
	"nixplore/internal/gen"
	"nixplore/internal/known"
	"nixplore/internal/model"
	nx "nixplore/internal/nixexpr"
	"nixplore/internal/vet"
)

func (s *Server) unitRoutes(m *http.ServeMux) {
	for _, k := range model.Kinds {
		p := "/{owner}/{flake}/" + string(k) + "/{name}"
		s.on(m, "GET "+p, s.unitPage)
		s.on(m, "POST "+p, s.unitEdit)
		s.on(m, "GET "+p+"/side", s.unitSide)
		s.on(m, "GET "+p+"/find", s.findOptions)
		s.on(m, "GET "+p+"/json", s.unitJSON)
		s.on(m, "GET "+p+"/option", s.optionEditor)
		s.on(m, "GET "+p+"/packages", s.findPackages)
		s.on(m, "GET "+p+"/modules", s.findModules)
	}
}

// sections of the page of a unit, by its kind.
var kindSections = map[model.Kind][]string{
	model.NixOS:         {"packages", "options", "modules", "homes", "files", "disk", "hardware", "images", "general"},
	model.Home:          {"packages", "options", "modules", "files", "general"},
	model.Darwin:        {"packages", "options", "modules", "homes", "files", "general"},
	model.SystemManager: {"packages", "options", "modules", "files", "general"},
	model.Shell:         {"packages", "shell", "general"},
	model.Package:       {"recipe", "general"},
	model.Module:        {"module", "options", "packages", "modules", "files", "general"},
}

// setOption is an option of a unit as it is shown.
type setOption struct {
	model.Option
	Code string
	Bad  string // what is wrong with it
	Docs bool   // the documentation knows it
}

// moduleChoice is a module that a unit can import.
type moduleChoice struct {
	Ref, Title, Summary, Category string
}

type unitPage struct {
	*flakePage
	U        *model.Unit
	View     app.UnitView
	At       string // address of the page
	Source   string // module system of its options
	Sections []string
	Own      string // the file with the code of the unit, when the user writes it
	Options  []setOption
	Modules  []moduleChoice
	Profiles []string // hardware profiles among the imports
	Homes    []*model.Unit
	More     []cards // wizards that add to it
	Disks    []diskPlan
	Images   []imageGroup
	Systems  []string
	Builders []app.Value
	JSON     string
	CanBuild bool
	KeepDays int // until an image is deleted
}

// Head is what the title and the tabs need.
func (p *unitPage) Head() *flakePage { return p.flakePage }

type imageGroup struct {
	Title  string
	Images []known.Image
}

// diskPlan is the picture of a disk.
type diskPlan struct {
	Title string
	Parts []diskPart
}

type diskPart struct {
	gen.Partition
	Color, X, W int
}

func diskPlans(d *model.Disk) []diskPlan {
	var out []diskPlan
	for _, p := range gen.Partitions(d) {
		if len(out) == 0 || out[len(out)-1].Title != p.Disk {
			out = append(out, diskPlan{Title: p.Disk})
		}
		x := &out[len(out)-1]
		x.Parts = append(x.Parts, diskPart{Partition: p, Color: len(x.Parts) % 6})
	}
	for i := range out {
		total, at := 0, 0
		for _, p := range out[i].Parts {
			total += p.Weight
		}
		for j := range out[i].Parts {
			p := &out[i].Parts[j]
			p.X, p.W = at, p.Weight*1000/max(1, total)-4
			at += p.W + 4
		}
	}
	return out
}

// codeOf shows a JSON value as Nix code.
func codeOf(value json.RawMessage) string {
	e, err := nx.ParseJSON(value)
	if err != nil {
		return string(value)
	}
	return strings.TrimSpace(nx.Print(e))
}

func (s *Server) unit(r *http.Request) (*unitPage, error) {
	f, err := s.flake(r, "overview")
	if err != nil {
		return nil, err
	}
	kind, _, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"+r.PathValue("owner")+"/"+r.PathValue("flake")+"/"), "/")
	name := kind + "/" + r.PathValue("name")
	u, err := f.Doc.Find(name)
	if err != nil {
		return nil, &app.Problem{Code: app.NotFound, Message: "there is no " + name + " in this flake"}
	}
	p := &unitPage{flakePage: f, U: u, At: f.Base + "/" + u.Ref(), Source: string(u.OptionKind()), Sections: kindSections[u.Kind], Systems: model.Systems,
		CanBuild: app.ActorFrom(r.Context()).Allowed("build")}
	if own := f.Doc.OwnCode(u); own != nil {
		p.Own = own.Path
		// The other forms change nothing but that file.
		p.Sections = slices.DeleteFunc(slices.Clone(p.Sections), func(id string) bool { return !slices.Contains([]string{"disk", "hardware", "images", "general"}, id) })
	}
	for _, v := range f.Units {
		if v.Ref == u.Ref() {
			p.View = v
		}
	}
	index, err := s.app.Catalog.Index(r.Context(), p.Source, s.app.Catalog.Resolve(r.Context(), p.Source, vet.Release(f.Doc)))
	if err != nil {
		index = nil // not downloaded yet
	}
	for _, o := range u.Options {
		x := setOption{Option: o, Code: codeOf(o.Value)}
		if index != nil {
			_, err := index.Find(r.Context(), o.Path)
			x.Docs = err == nil
		}
		for _, b := range f.Of(u.Ref()) {
			if b.Where == o.Path && b.Severity != vet.Info {
				x.Bad = b.Message
			}
		}
		p.Options = append(p.Options, x)
	}
	for _, i := range u.Imports {
		if rest, ok := strings.CutPrefix(i, "nixos-hardware#"); ok {
			p.Profiles = append(p.Profiles, rest)
		}
	}
	add := func(m moduleChoice) {
		if !slices.Contains(u.Imports, m.Ref) {
			p.Modules = append(p.Modules, m)
		}
	}
	for _, x := range f.Doc.Units {
		if x.Kind == model.Module && x != u && x.Module != nil && x.Module.Target == u.OptionKind() {
			add(moduleChoice{"self#" + x.Name, x.Name, x.Description, "This flake"})
		}
		if x.Kind == model.Home {
			p.Homes = append(p.Homes, x)
		}
	}
	for _, in := range f.Doc.Inputs {
		// Who uses something by its name does not look for the default module.
		named := func(x string) bool { return strings.HasPrefix(x, in.Name+"#") }
		if slices.ContainsFunc(f.Doc.Units, func(u *model.Unit) bool {
			return slices.ContainsFunc(u.Imports, named) || slices.ContainsFunc(u.Packages, named)
		}) {
			continue
		}
		if _, ok := known.Lookup(in.Name); !ok && !in.NoFlake {
			add(moduleChoice{in.Name, in.Name, in.URL, "Your inputs"})
		}
	}
	for _, k := range known.Flakes {
		if k.Modules[string(u.OptionKind())] != "" && k.Name != "nixos-hardware" && k.Name != "home-manager" {
			add(moduleChoice{k.Name, k.Title, k.Summary, k.Category})
		}
	}
	if f.Editable && p.Own == "" {
		p.More = extends(f.Ref(), u)
	}
	p.Disks, p.KeepDays = diskPlans(u.Disk), s.app.Limits.KeepDays
	for _, im := range known.Images {
		if len(p.Images) == 0 || p.Images[len(p.Images)-1].Title != im.Group {
			p.Images = append(p.Images, imageGroup{Title: im.Group})
		}
		g := &p.Images[len(p.Images)-1]
		g.Images = append(g.Images, im)
	}
	p.Builders = app.Builders
	doc, _ := json.MarshalIndent(u, "", "  ")
	p.JSON = string(doc)
	return p, nil
}

// Titles of the sections in the menu.
func (p *unitPage) Menu() []step {
	title := map[string]string{"packages": "Packages", "options": "Options", "modules": "Modules", "homes": "Homes", "files": "Files", "disk": "Disks", "hardware": "Hardware",
		"images": "Images", "shell": "Environment", "recipe": "Recipe", "module": "Module", "general": "General"}
	icons := map[string]string{"packages": "package", "options": "sliders", "modules": "plug", "homes": "home", "files": "file", "disk": "database", "hardware": "cpu",
		"images": "archive", "shell": "terminal", "recipe": "tools", "module": "plug", "general": "gear"}
	count := map[string]int{"packages": len(p.U.Packages), "options": len(p.U.Options), "modules": len(p.U.Imports), "homes": len(p.U.Homes), "files": len(p.U.Files), "images": len(p.U.Images)}
	var out []step
	for _, id := range p.Sections {
		out = append(out, step{ID: id, Title: title[id], State: icons[id], N: count[id]})
	}
	return out
}

func (s *Server) unitPage(w http.ResponseWriter, r *http.Request) error {
	p, err := s.unit(r)
	if err != nil {
		return err
	}
	d := data{"U": p}
	if path := r.FormValue("option"); path != "" && p.Editable {
		if e, err := s.option(r, p, path, false); err == nil {
			d["Editor"] = e
		}
	}
	code, err := s.side(r, p, "")
	if err != nil {
		return err
	}
	d["Side"] = code
	if p.U.Kind == model.Module || p.U.Kind == model.Package {
		kinds := withPackages
		if p.U.Module != nil {
			kinds = []model.Kind{p.U.Module.Target}
		}
		d["Targets"] = s.targets(r, kinds...)
	}
	s.flakeView(w, r, "unit", p.U.Name+" · "+p.Ref(), p.flakePage, d)
	return nil
}

// side is the code of a unit and what is wrong with it.
func (s *Server) side(r *http.Request, p *unitPage, file string) (data, error) {
	tree, err := gen.Generate(p.Doc)
	if err != nil {
		return nil, err
	}
	files, now := unitFiles(tree, p.Doc, p.U, file)
	return data{"P": p, "Preview": preview{Files: files, File: now}, "Findings": p.Of(p.U.Ref())}, nil
}

func (s *Server) unitSide(w http.ResponseWriter, r *http.Request) error {
	p, err := s.unit(r)
	if err != nil {
		return err
	}
	d, err := s.side(r, p, r.FormValue("file"))
	if err != nil {
		return err
	}
	s.piece(w, d, "unit-side")
	return nil
}

// unitJSON is the form that shows a unit as JSON, as it is right now.
func (s *Server) unitJSON(w http.ResponseWriter, r *http.Request) error {
	p, err := s.unit(r)
	if err != nil {
		return err
	}
	s.piece(w, p, "unit-json")
	return nil
}

// draw renders a part of a page.
func (s *Server) draw(name string, d any) (string, error) {
	var b strings.Builder
	err := s.pages.parts.ExecuteTemplate(&b, name, d)
	return b.String(), err
}

var numbered = regexp.MustCompile(`^change \d+ \(\w+\): (patch: )?`)

// unitEdit changes a unit. The answer contains the section with the form, and
// all other sections that look different now.
func (s *Server) unitEdit(w http.ResponseWriter, r *http.Request) error {
	before, err := s.unit(r)
	if err != nil {
		return err
	}
	if !before.Editable {
		return &app.Problem{Code: app.Forbidden, Message: "only the owner can change this flake, copy it to make changes"}
	}
	if from := r.FormValue("from"); from != "" {
		res, err := run[*app.EditResult](s, r, "add_module", app.AddModuleRequest{Flake: ref(r), Unit: before.U.Ref(), From: from})
		if err != nil {
			return err
		}
		sayResult(w, res)
		section := "modules"
		if strings.Contains(from, "#package/") {
			section = "packages"
		}
		return leave(w, r, before.At+"#"+section)
	}
	changes, section, err := s.unitChanges(r, before)
	if err != nil {
		return err
	}
	res, err := run[*app.EditResult](s, r, "edit_flake", app.EditRequest{Flake: ref(r), Changes: changes})
	if err != nil {
		// The form is one action for the reader, however many changes it takes.
		p := app.Describe(err)
		p.Message = numbered.ReplaceAllString(p.Message, "")
		return p
	}
	last := changes[len(changes)-1]
	if last.Do == "remove_unit" {
		sayResult(w, res)
		return leave(w, r, before.Base)
	}
	if last.Do == "rename_unit" {
		sayResult(w, res)
		return leave(w, r, before.Base+"/"+string(before.U.Kind)+"/"+last.Name)
	}
	if r.Header.Get("HX-Request") == "" || r.Header.Get("HX-Boosted") != "" {
		sayResult(w, res)
		return leave(w, r, before.At+"#"+section)
	}
	after, err := s.unit(r)
	if err != nil {
		return err
	}
	var out strings.Builder
	for _, id := range append([]string{"head", "menu"}, after.Sections...) {
		now, err := s.draw("unit-"+id, after)
		if err != nil {
			return err
		}
		if id == section {
			out.WriteString(now)
			continue
		}
		old, err := s.draw("unit-"+id, before)
		if err != nil {
			return err
		}
		if old != now {
			out.WriteString(strings.Replace(now, "<section ", `<section hx-swap-oob="true" `, 1))
		}
	}
	// The page knows its own change. If it does not know the one before that, it
	// has to find out about both.
	if seen := r.Header.Get("X-Seen"); after.Live != nil && (seen == "" || before.Live != nil && seen == before.Live.Seen) {
		after.Live.Swap = true
		now, err := s.draw("live", after.Live)
		if err != nil {
			return err
		}
		out.WriteString(now)
	}
	w.Header().Set("HX-Trigger", "edited")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	fmt.Fprint(w, out.String())
	return nil
}

func number0(r *http.Request, name string) int { return max(0, number(r, name)) }

func text(r *http.Request, name string) string {
	return strings.ReplaceAll(r.FormValue(name), "\r\n", "\n")
}

// unitChanges turns a form into changes. section is where the form is.
func (s *Server) unitChanges(r *http.Request, p *unitPage) (changes []model.Change, section string, err error) {
	u := p.U
	do := func(c ...model.Change) []model.Change {
		for i := range c {
			if c[i].Unit == "" {
				c[i].Unit = u.Ref()
			}
		}
		return c
	}
	fields := func(m map[string]any) []model.Change {
		return do(model.Change{Do: "patch_unit", Patch: patch(m)})
	}
	list := func(name string) []string { return append([]string{}, r.Form[name]...) }
	bad := func(message string) ([]model.Change, string, error) {
		return nil, "", &app.Problem{Code: app.Invalid, Message: message}
	}
	names := list("name")
	// A button such as Remove comes after the usual action of its form.
	var what string
	if do := r.Form["do"]; len(do) > 0 {
		what = do[len(do)-1]
	}
	switch what {
	case "package-add":
		return do(model.Change{Do: "add_packages", Names: append(names, lines(r.FormValue("names"))...)}), "packages", nil
	case "package-remove":
		return do(model.Change{Do: "remove_packages", Names: names}), "packages", nil
	case "module-on": // instead of the package
		return do(model.SetOption(u.Ref(), r.FormValue("path"), true)), "packages", nil

	case "option":
		c, err := s.optionChange(r, p)
		return do(c), "options", err
	case "option-remove":
		return do(model.Change{Do: "unset_option", Path: r.FormValue("path")}), "options", nil

	case "import-add":
		return do(model.Change{Do: "add_imports", Names: lines(strings.Join(names, "\n"))}), "modules", nil
	case "import-remove":
		return do(model.Change{Do: "remove_imports", Names: names}), "modules", nil
	case "overlay-add":
		return do(model.Change{Do: "add_overlays", Names: lines(strings.Join(names, "\n"))}), "modules", nil
	case "overlay-remove":
		return do(model.Change{Do: "remove_overlays", Names: names}), "modules", nil

	case "file":
		c := do(model.Change{Do: "write_file", Path: strings.TrimSpace(r.FormValue("path")), Content: text(r, "content"), Blob: r.FormValue("blob"), Executable: r.FormValue("executable") != ""})
		if old := r.FormValue("old"); old != "" && old != c[0].Path {
			c = append(do(model.Change{Do: "delete_file", Path: old}), c...)
		}
		return c, "files", nil
	case "file-remove":
		return do(model.Change{Do: "delete_file", Path: r.FormValue("path")}), "files", nil

	case "homes":
		return fields(map[string]any{"homes": list("home")}), "homes", nil

	case "disk":
		if code := strings.TrimSpace(text(r, "custom")); r.FormValue("how") == "custom" {
			if code == "" {
				return bad("write the value of disko.devices")
			}
			return fields(map[string]any{"disk": map[string]any{"custom": code}}), "disk", nil
		}
		return fields(map[string]any{"disk": map[string]any{"custom": nil, "devices": lines(r.FormValue("devices")), "filesystem": r.FormValue("filesystem"), "firmware": r.FormValue("firmware"),
			"encrypt": r.FormValue("encrypt") != "", "mirror": r.FormValue("mirror") != "", "ephemeral_root": r.FormValue("ephemeral") != "", "swap_gib": number0(r, "swap"), "root_gib": number0(r, "root")}}), "disk", nil
	case "disk-remove":
		return fields(map[string]any{"disk": nil}), "disk", nil

	case "hardware":
		config := strings.TrimSpace(text(r, "config"))
		if config != "" {
			config += "\n"
		}
		return fields(map[string]any{"detect_hardware": r.FormValue("detect") != "", "hardware_config": config}), "hardware", nil
	case "profile-add":
		if r.FormValue("profile") == "" {
			return bad("search a profile and choose it from the list")
		}
		return do(model.Change{Do: "add_imports", Names: []string{"nixos-hardware#" + r.FormValue("profile")}}), "hardware", nil
	case "profile-remove":
		return do(model.Change{Do: "remove_imports", Names: []string{"nixos-hardware#" + r.FormValue("profile")}}), "hardware", nil

	case "images":
		return fields(map[string]any{"images": list("image")}), "images", nil

	case "shell":
		env := map[string]any{}
		if u.Shell != nil {
			for k := range u.Shell.Env {
				env[k] = nil // removed, unless it is in the form
			}
		}
		for _, l := range strings.Split(text(r, "env"), "\n") {
			if l = strings.TrimSpace(l); l == "" {
				continue
			}
			k, v, ok := strings.Cut(l, "=")
			if !ok {
				return bad("write the variables as NAME=value, one per line")
			}
			env[strings.TrimSpace(k)] = v
		}
		return fields(map[string]any{"shell": map[string]any{"env": env, "hook": strings.TrimRight(text(r, "hook"), "\n"), "libraries": list("library")}}), "shell", nil
	case "script", "script-remove":
		var scripts []model.File
		if u.Shell != nil {
			scripts = slices.Clone(u.Shell.Scripts)
		}
		name := strings.TrimSpace(r.FormValue("path"))
		old := r.FormValue("old")
		if what == "script-remove" {
			old = name
		}
		scripts = slices.DeleteFunc(scripts, func(f model.File) bool { return f.Path == old || f.Path == name })
		if what == "script" {
			scripts = append(scripts, model.File{Path: name, Content: strings.TrimRight(text(r, "content"), "\n") + "\n"})
		}
		return fields(map[string]any{"shell": map[string]any{"scripts": scripts}}), "shell", nil

	case "recipe":
		c, err := recipe(r, u)
		if err != nil {
			return nil, "", err
		}
		return fields(map[string]any{"package": c}), "recipe", nil

	case "module":
		return fields(map[string]any{"module": map[string]any{"target": r.FormValue("target"), "enable_option": strings.TrimSpace(r.FormValue("enable"))}}), "module", nil

	case "general":
		m := map[string]any{"description": strings.TrimSpace(r.FormValue("description")), "notes": strings.TrimSpace(text(r, "notes"))}
		if u.Kind != model.Module {
			m["system"] = r.FormValue("system")
		}
		if u.Kind == model.Home {
			m["username"] = strings.TrimSpace(r.FormValue("username"))
		}
		return fields(m), "general", nil
	case "rename":
		return do(model.Change{Do: "rename_unit", Name: strings.TrimSpace(r.FormValue("name"))}), "general", nil
	case "json":
		var doc map[string]json.RawMessage
		if err := decode(r.FormValue("json"), &doc); err != nil {
			return nil, "", err
		}
		now, _ := json.Marshal(u)
		var old map[string]json.RawMessage
		json.Unmarshal(now, &old)
		delete(doc, "kind")
		for k := range old {
			if _, ok := doc[k]; !ok && k != "kind" && k != "name" {
				doc[k] = json.RawMessage("null")
			}
		}
		delete(doc, "name")
		// Nested objects are merged, so they are removed first.
		clear := map[string]any{}
		for _, k := range []string{"disk", "shell", "package", "module"} {
			if _, ok := old[k]; ok && k != "package" && k != "module" {
				clear[k] = nil
			}
		}
		c := []model.Change{}
		if len(clear) > 0 {
			c = fields(clear)
		}
		return append(c, do(model.Change{Do: "patch_unit", Patch: patch(doc)})...), "general", nil
	case "remove":
		return do(model.Change{Do: "remove_unit"}), "general", nil
	default:
		return bad("there is no change " + strconv.Quote(what))
	}
}

// recipe reads the form of a package.
func recipe(r *http.Request, u *model.Unit) (map[string]any, error) {
	v := func(name string) string { return strings.TrimSpace(r.FormValue(name)) }
	list := func(name string) []string { return append([]string{}, r.Form[name]...) }
	m := map[string]any{"builder": v("builder"), "main_program": v("main_program"), "homepage": v("homepage"), "license": v("license")}
	if v("builder") == "script" {
		m["script"], m["inputs"] = text(r, "script"), list("inputs")
		return m, nil
	}
	phases := map[string]any{}
	for _, name := range []string{"postPatch", "configurePhase", "buildPhase", "installPhase", "postInstall"} {
		if code := strings.TrimSpace(text(r, "phase."+name)); code != "" {
			phases[name] = code
		} else {
			phases[name] = nil
		}
	}
	attributes := map[string]any{}
	if u.Package != nil {
		for k := range u.Package.Attributes {
			attributes[k] = nil
		}
	}
	if code := v("attributes"); code != "" {
		var given map[string]json.RawMessage
		if err := decode(code, &given); err != nil {
			return nil, err
		}
		for k, x := range given {
			attributes[k] = x
		}
	}
	if v("source") != "" {
		m["source"] = map[string]any{"type": v("source"), "owner": v("owner"), "repo": v("repo"), "rev": v("rev"), "url": v("url"), "path": v("path"), "hash": v("hash")}
		m["version"], m["deps_hash"], m["no_deps"] = v("version"), v("deps_hash"), v("no_deps") != ""
		m["native_inputs"], m["inputs"] = list("native_inputs"), list("inputs")
		m["python_deps"], m["build_system"] = lines(r.FormValue("python_deps")), lines(r.FormValue("build_system"))
		m["phases"], m["attributes"], m["skip_tests"] = phases, attributes, v("skip_tests") != ""
	} else if u.Package == nil || u.Package.Source.Type == "" {
		m["source"] = map[string]any{"type": "local"} // the builder needs one
	}
	return m, nil
}

// foundPackage is a search result that can be added to a unit.
type foundPackage struct {
	catalog.Package
	Has    bool
	Module string // option of a module that sets the package up
}

func (s *Server) findPackages(w http.ResponseWriter, r *http.Request) error {
	p, err := s.unit(r)
	if err != nil {
		return err
	}
	q := strings.TrimSpace(r.FormValue("q"))
	var found []foundPackage
	if q != "" {
		res, err := run[catalog.PackageResult](s, r, "search_packages", catalog.PackageQuery{Query: q, Release: p.Doc.Channel, System: p.View.System, Limit: 12})
		if err != nil {
			return err
		}
		for _, x := range res.Packages {
			f := foundPackage{Package: x, Has: slices.Contains(p.U.Packages, x.Attr)}
			if p.U.OptionKind().HasOptions() {
				if m, err := s.app.Catalog.ModulesFor(r.Context(), p.Source, p.Doc.Channel, x, true); err == nil && len(m) > 0 {
					f.Module = m[0].Path
				}
			}
			found = append(found, f)
		}
	}
	var offers []app.Offer
	if q != "" {
		if offers, err = s.offers(r, p, app.ModuleQuery{Query: q, Kind: model.Package, Limit: 5}); err != nil {
			return err
		}
	}
	s.piece(w, data{"P": p, "Query": q, "Packages": found, "Offers": offers}, "found-packages")
	return nil
}

// offers finds what other flakes have for a unit.
func (s *Server) offers(r *http.Request, p *unitPage, q app.ModuleQuery) ([]app.Offer, error) {
	res, err := run[*app.ModuleResult](s, r, "search_modules", q)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(res.Modules, func(o app.Offer) bool {
		return o.Flake == p.Ref() && (q.Kind != model.Package || slices.Contains(p.U.Packages, "self#"+o.Name))
	}), nil
}

func (s *Server) findModules(w http.ResponseWriter, r *http.Request) error {
	p, err := s.unit(r)
	if err != nil {
		return err
	}
	q := strings.TrimSpace(r.FormValue("q"))
	offers, err := s.offers(r, p, app.ModuleQuery{Query: q, Target: p.U.OptionKind()})
	if err != nil {
		return err
	}
	s.piece(w, data{"P": p, "Query": q, "Offers": offers}, "found-modules")
	return nil
}

func (s *Server) findOptions(w http.ResponseWriter, r *http.Request) error {
	p, err := s.unit(r)
	if err != nil {
		return err
	}
	q := strings.TrimSpace(r.FormValue("q"))
	d := data{"P": p, "Query": q}
	if q != "" {
		res, err := run[catalog.OptionResult](s, r, "search_options", catalog.OptionQuery{Query: q, Source: p.Source, Release: p.Doc.Channel, Limit: 15})
		if err != nil {
			return err
		}
		d["Options"] = res.Options
		// A path with names of its own, such as virtualHosts."example.org".root.
		if strings.Contains(q, ".") && !slices.ContainsFunc(res.Options, func(o catalog.Option) bool { return o.Path == q }) {
			if o, err := run[*app.OptionView](s, r, "get_option", app.OptionRef{Path: q, Source: p.Source, Release: p.Doc.Channel}); err == nil && o.Option != nil {
				d["Exact"] = q
			} else if _, err := nx.SplitPath(q); err == nil {
				d["Unknown"] = q
			}
		}
	}
	s.piece(w, d, "found-options")
	return nil
}

// editor is the form for the value of an option.
type editor struct {
	P            *unitPage
	Path         string
	Doc          *catalog.Option
	Kind         string // of the input field
	Value        string
	Values       []string // for lists of packages and choices
	Choices      []string
	Nullable     bool
	Null         bool
	Placeholders []string // parts of the path that need a name
	Children     []catalog.Node
	Existing     bool
	Priority     string
	Comment      string
	Unknown      bool // not in the documentation
	File         bool // it can be set to an uploaded file
}

func simple(t *catalog.Type) bool {
	if t == nil {
		return false
	}
	switch t.Kind {
	case catalog.TString, catalog.TInt, catalog.TFloat, catalog.TPath, catalog.TEnum, catalog.TPackage:
		return true
	}
	return false
}

// widget is the kind of input field for a type.
func widget(t *catalog.Type) string {
	if t == nil {
		return "nix"
	}
	switch t.Kind {
	case catalog.TBool, catalog.TEnum, catalog.TLines, catalog.TPackage:
		return string(t.Kind)
	case catalog.TInt, catalog.TFloat:
		return "number"
	case catalog.TString, catalog.TPath:
		return "text"
	case catalog.TList:
		if t.Elem != nil && t.Elem.Kind == catalog.TPackage {
			return "packages"
		}
		if t.Elem != nil && t.Elem.Kind == catalog.TEnum {
			return "multi"
		}
		if simple(t.Elem) {
			return "list"
		}
	}
	return "nix"
}

// typed converts a value into the text of an input field.
func typed(kind string, value json.RawMessage) (string, []string, bool) {
	var v any
	if json.Unmarshal(value, &v) != nil {
		return "", nil, false
	}
	scalar := func(v any) (string, bool) {
		switch x := v.(type) {
		case string:
			return x, true
		case bool:
			return strconv.FormatBool(x), true
		case float64:
			return strconv.FormatFloat(x, 'f', -1, 64), true
		case map[string]any:
			if code, ok := x[nx.RawKey].(string); ok && len(x) == 1 {
				name, found := strings.CutPrefix(strings.TrimSpace(code), "pkgs.")
				return name, found && !strings.ContainsAny(name, " \n(){}[];")
			}
		}
		return "", false
	}
	switch kind {
	case "list", "packages", "multi":
		l, ok := v.([]any)
		if !ok {
			return "", nil, false
		}
		var out []string
		for _, x := range l {
			t, ok := scalar(x)
			if _, isCode := x.(map[string]any); !ok || strings.Contains(t, "\n") || isCode != (kind == "packages") {
				return "", nil, false
			}
			out = append(out, t)
		}
		return strings.Join(out, "\n"), out, true
	case "package":
		t, ok := scalar(v)
		_, isCode := v.(map[string]any)
		return t, nil, ok && isCode
	case "nix":
		return "", nil, false
	}
	if _, isCode := v.(map[string]any); isCode {
		return "", nil, false
	}
	t, ok := scalar(v)
	return t, nil, ok
}

func placeholder(s string) bool {
	return s == "*" || strings.HasPrefix(s, "<") && strings.HasSuffix(s, ">")
}

func (s *Server) option(r *http.Request, p *unitPage, path string, nix bool) (*editor, error) {
	e := &editor{P: p, Path: path, Kind: "nix"}
	o, err := run[*app.OptionView](s, r, "get_option", app.OptionRef{Path: path, Source: p.Source, Release: p.Doc.Channel})
	if err != nil {
		pr := app.Describe(err)
		if pr.Code != app.NotFound && pr.Code != app.Unavailable {
			return nil, err
		}
		if _, err := nx.SplitPath(path); err != nil {
			return nil, &app.Problem{Code: app.Invalid, Message: "this is not the path of an option: " + err.Error()}
		}
		e.Unknown, e.File = true, true
	} else {
		e.Doc, e.Children = o.Option, o.Children
		if o.Option != nil {
			t := o.Type
			if x, err := s.app.Catalog.Index(r.Context(), p.Source, p.Doc.Channel); err == nil {
				if inner, ok := x.TypeOf(r.Context(), path); ok {
					t = &inner
				}
			}
			e.Kind, e.Nullable, e.File = widget(t), t.Nullable, t.TakesFile()
			enum := t.Enum
			if t.Kind == catalog.TList && t.Elem != nil {
				enum = t.Elem.Enum
			}
			for _, c := range enum {
				e.Choices = append(e.Choices, fmt.Sprint(c))
			}
		}
	}
	if nix {
		e.Kind = "nix"
	}
	for _, seg := range catalog.Segments(path) {
		if placeholder(seg) {
			e.Placeholders = append(e.Placeholders, seg)
			e.File = false // the path is not complete
		}
	}
	if now := p.U.Option(path); now != nil {
		e.Existing, e.Priority, e.Comment = true, now.Priority, now.Comment
		if string(now.Value) == "null" && e.Nullable && !nix {
			e.Null = true
		} else if t, l, ok := typed(e.Kind, now.Value); ok {
			e.Value, e.Values = t, l
		} else {
			e.Kind, e.Value = "nix", codeOf(now.Value)
		}
	}
	return e, nil
}

func (s *Server) optionEditor(w http.ResponseWriter, r *http.Request) error {
	p, err := s.unit(r)
	if err != nil {
		return err
	}
	e, err := s.option(r, p, strings.TrimSpace(r.FormValue("path")), r.FormValue("nix") != "")
	if err != nil {
		return err
	}
	s.piece(w, e, "option-editor")
	return nil
}

// optionChange reads the form of the option editor.
func (s *Server) optionChange(r *http.Request, p *unitPage) (model.Change, error) {
	path, parts := r.FormValue("path"), r.Form["part"]
	if len(parts) > 0 {
		var out []string
		for _, seg := range catalog.Segments(path) {
			if placeholder(seg) && len(parts) > 0 {
				if seg, parts = strings.TrimSpace(parts[0]), parts[1:]; seg == "" {
					return model.Change{}, &app.Problem{Code: app.Invalid, Message: "enter a name for each part of the path"}
				}
			}
			out = append(out, seg)
		}
		path = nx.AttrPath(out)
	}
	c := model.Change{Do: "set_option", Path: path, Priority: r.FormValue("priority"), Comment: strings.TrimSpace(r.FormValue("comment"))}
	value, mode := text(r, "value"), r.FormValue("mode")
	fail := func(err error) (model.Change, error) {
		return c, &app.Problem{Code: app.Invalid, Message: path + ": " + err.Error()}
	}
	if r.FormValue("null") != "" {
		c.Value = json.RawMessage("null")
		return c, nil
	}
	if mode == "nix" {
		code := strings.TrimSpace(value)
		if code == "" {
			return fail(fmt.Errorf("enter a value"))
		}
		var plain any
		if json.Unmarshal([]byte(code), &plain) == nil {
			switch plain.(type) {
			case bool, float64, string:
				c.Value = json.RawMessage(code)
				return c, nil
			}
		}
		if err := nx.CheckExpr(code); err != nil {
			return fail(err)
		}
		c.Value = patch(map[string]string{nx.RawKey: code})
		return c, nil
	}
	t := catalog.Type{Kind: catalog.TAny}
	if x, err := s.app.Catalog.Index(r.Context(), p.Source, p.Doc.Channel); err == nil {
		if found, ok := x.TypeOf(r.Context(), path); ok {
			t = found
		}
	}
	switch mode {
	case "packages", "multi", "list":
		values := r.Form["value"]
		if mode == "list" {
			values = nil
			for _, l := range strings.Split(value, "\n") {
				if l = strings.TrimSpace(l); l != "" {
					values = append(values, l)
				}
			}
		}
		items := []json.RawMessage{}
		for _, v := range values {
			elem := t.Elem
			if elem == nil {
				elem = &catalog.Type{Kind: catalog.TString}
			}
			x, err := elem.ParseInput(v)
			if err != nil {
				return fail(err)
			}
			items = append(items, x)
		}
		c.Value = patch(items)
		return c, nil
	}
	x, err := t.ParseInput(value)
	if err != nil {
		return fail(err)
	}
	c.Value = x
	return c, nil
}

// edit returns the attributes of a form that changes a section of a unit.
func edit(at, section string) template.HTMLAttr {
	a := template.HTMLEscapeString(at)
	return template.HTMLAttr(`method="post" action="` + a + `" hx-post="` + a + `" hx-target="#` + section + `" hx-swap="outerHTML show:none"`)
}

// address escapes a value for the query of an address.
func address(at, page string, pairs ...string) string {
	q := url.Values{}
	for i := 0; i+1 < len(pairs); i += 2 {
		if pairs[i+1] != "" {
			q.Set(pairs[i], pairs[i+1])
		}
	}
	return at + "/" + page + "?" + q.Encode()
}
