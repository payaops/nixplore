package server

import (
	"fmt"
	"net/http"
	"slices"
	"strings"

	"nixplore/internal/app"
	"nixplore/internal/catalog"
	"nixplore/internal/known"
	"nixplore/internal/model"
)

func (s *Server) searchRoutes(m *http.ServeMux) {
	s.on(m, "GET /packages", s.packages)
	s.on(m, "GET /packages/{attr}", s.packagePage)
	s.on(m, "GET /options", s.options)
	s.on(m, "GET /options/{source}", s.optionPage)
	s.on(m, "GET /options/{source}/{path...}", s.optionPage)
	s.on(m, "GET /hardware", s.hardware)
	s.on(m, "GET /flakes", s.flakes)
	s.on(m, "POST /add", s.add)
	s.on(m, "GET /ui/packages", s.pickPackages)
	s.on(m, "GET /ui/hardware", s.pickHardware)
}

// sources are the module systems in the order of the tabs.
var sources = []string{"nixos", "home", "darwin", "system-manager"}

// pager moves through long lists.
type pager struct {
	Total, Limit, Offset int
	Prev, Next           string
}

func (p pager) Last() int { return min(p.Offset+p.Limit, p.Total) }

func newPager(r *http.Request, total, limit, offset int) pager {
	link := func(offset int) string {
		q := r.URL.Query()
		q.Del("offset")
		if offset > 0 {
			q.Set("offset", fmt.Sprint(offset))
		}
		return r.URL.Path + "?" + q.Encode()
	}
	return pager{total, limit, offset, link(max(0, offset-limit)), link(offset + limit)}
}

// target is a unit that something can be added to.
type target struct {
	Flake, Unit string
}

// targets lists the units of the person that have one of the kinds.
func (s *Server) targets(r *http.Request, kinds ...model.Kind) []target {
	if app.ActorFrom(r.Context()).User == nil {
		return nil
	}
	l, err := run[app.FlakeList](s, r, "list_flakes", data{"limit": 200})
	if err != nil {
		return nil
	}
	var out []target
	for _, f := range l.Flakes {
		for _, u := range f.Units {
			kind, _, _ := strings.Cut(u, "/")
			if slices.Contains(kinds, model.Kind(kind)) {
				out = append(out, target{f.Flake, u})
			}
		}
	}
	return out
}

// withPackages are the kinds that have a list of packages.
var withPackages = []model.Kind{model.NixOS, model.Home, model.Darwin, model.SystemManager, model.Shell}

// releases lists the releases that are indexed for a source.
func (s *Server) releases(r *http.Request, source string) []string {
	st, err := run[app.IndexState](s, r, "index_status", data{})
	if err != nil {
		return nil
	}
	var out []string
	for _, x := range st.Sources {
		if x.ID == source && x.Count > 0 {
			out = append(out, x.Release)
		}
	}
	return out
}

func (s *Server) packages(w http.ResponseWriter, r *http.Request) error {
	q := catalog.PackageQuery{Query: strings.TrimSpace(r.FormValue("q")), Release: r.FormValue("release"), Category: r.FormValue("category"), Collection: r.FormValue("collection"),
		System: r.FormValue("system"), FreeOnly: r.FormValue("free") != "", Limit: 30, Offset: max(0, number(r, "offset"))}
	out := data{"Q": q, "Sources": sources, "Systems": model.Systems, "Releases": s.releases(r, "packages")}
	res, err := run[catalog.PackageResult](s, r, "search_packages", q)
	if err != nil {
		p := app.Describe(err)
		if p.Code != app.Unavailable {
			return err
		}
		out["Missing"] = p.Message
	}
	cats, err := run[app.Categories](s, r, "list_categories", data{"release": q.Release})
	if err == nil {
		out["Categories"], out["Collections"] = cats.Packages, cats.Collections
	}
	if q.Query != "" && q.Offset == 0 {
		// Modules that do the whole job are easier than a package.
		var modules []catalog.Option
		for _, src := range []string{"nixos", "home"} {
			if m, err := run[catalog.OptionResult](s, r, "search_options", data{"query": q.Query, "source": src, "release": q.Release, "modules": true, "limit": 2}); err == nil && m.Similar == res.Similar {
				modules = append(modules, m.Options...)
			}
		}
		out["Modules"] = modules
	}
	out["R"], out["Pager"] = res, newPager(r, res.Total, q.Limit, q.Offset)
	v := s.view(w, r, "Packages", out)
	v.Nav, v.Query = "packages", q.Query
	s.page(w, http.StatusOK, "packages", v)
	return nil
}

func (s *Server) packagePage(w http.ResponseWriter, r *http.Request) error {
	p, err := run[*app.PackageView](s, r, "get_package", data{"attr": r.PathValue("attr"), "release": r.FormValue("release")})
	if err != nil {
		return err
	}
	v := s.view(w, r, p.Attr, data{"P": p, "Kinds": []bool{true, false}, "Release": r.FormValue("release"), "Targets": s.targets(r, withPackages...), "Releases": s.releases(r, "packages")})
	v.Nav = "packages"
	s.page(w, http.StatusOK, "package", v)
	return nil
}

func (s *Server) options(w http.ResponseWriter, r *http.Request) error {
	q := catalog.OptionQuery{Query: strings.TrimSpace(r.FormValue("q")), Source: r.FormValue("source"), Release: r.FormValue("release"), Category: r.FormValue("category"),
		Prefix: r.FormValue("prefix"), Modules: r.FormValue("modules") != "", Limit: 30, Offset: max(0, number(r, "offset"))}
	if q.Source == "" {
		q.Source = "nixos"
	}
	out := data{"Q": q, "Sources": sources, "Releases": s.releases(r, q.Source), "Now": s.app.Catalog.Resolve(r.Context(), q.Source, catalog.ReleaseOf(q.Release))}
	if q.Query == "" && q.Category == "" && q.Prefix == "" && !q.Modules {
		tree, err := run[*app.OptionView](s, r, "get_option", data{"source": q.Source, "release": q.Release})
		if p := app.Describe(err); err != nil && p.Code != app.Unavailable {
			return err
		} else if err != nil {
			out["Missing"] = p.Message
		} else {
			out["Tree"] = tree
		}
	} else {
		res, err := run[catalog.OptionResult](s, r, "search_options", q)
		if p := app.Describe(err); err != nil && p.Code != app.Unavailable {
			return err
		} else if err != nil {
			out["Missing"] = p.Message
		}
		out["R"], out["Pager"] = res, newPager(r, res.Total, q.Limit, q.Offset)
	}
	if cats, err := run[app.Categories](s, r, "list_categories", data{"source": q.Source, "release": q.Release}); err == nil {
		out["Categories"] = cats.Options
	}
	v := s.view(w, r, catalog.SourceTitle(q.Source)+" options", out)
	v.Nav, v.Query = "options", q.Query
	s.page(w, http.StatusOK, "options", v)
	return nil
}

// crumb is a part of an option path that has a page of its own.
type crumb struct{ Name, Path string }

func crumbs(path string) []crumb {
	var out []crumb
	begin, quoted := 0, false
	for i := 0; i <= len(path); i++ {
		if i < len(path) && path[i] == '"' {
			quoted = !quoted
		}
		if i == len(path) || path[i] == '.' && !quoted {
			out = append(out, crumb{path[begin:i], path[:i]})
			begin = i + 1
		}
	}
	return out
}

func (s *Server) optionPage(w http.ResponseWriter, r *http.Request) error {
	source, path := r.PathValue("source"), r.PathValue("path")
	if !slices.Contains(sources, source) {
		return &app.Problem{Code: app.NotFound, Message: "there are no options of " + source + ", choose " + strings.Join(sources, ", ")}
	}
	if path == "" {
		http.Redirect(w, r, "/options?source="+source, http.StatusSeeOther)
		return nil
	}
	o, err := run[*app.OptionView](s, r, "get_option", data{"path": path, "source": source, "release": r.FormValue("release")})
	if err != nil {
		return err
	}
	v := s.view(w, r, path, data{"O": o, "Crumbs": crumbs(path), "Targets": s.targets(r, model.Kind(source))})
	v.Nav = "options"
	s.page(w, http.StatusOK, "option", v)
	return nil
}

func (s *Server) hardware(w http.ResponseWriter, r *http.Request) error {
	q := strings.TrimSpace(r.FormValue("q"))
	res, err := run[app.HardwareResult](s, r, "search_hardware", data{"query": q, "limit": 500})
	missing := ""
	if err != nil {
		p := app.Describe(err)
		if p.Code != app.Unavailable {
			return err
		}
		missing = p.Message
	}
	type vendor struct {
		Name     string
		Profiles []catalog.Hardware
	}
	var vendors []*vendor
	byName := map[string]*vendor{}
	for _, p := range res.Profiles {
		x := byName[p.Vendor]
		if x == nil {
			x = &vendor{Name: p.Vendor}
			byName[p.Vendor] = x
			vendors = append(vendors, x)
		}
		x.Profiles = append(x.Profiles, p)
	}
	v := s.view(w, r, "Hardware profiles", data{"Filter": q, "Vendors": vendors, "Count": len(res.Profiles), "Targets": s.targets(r, model.NixOS), "Missing": missing})
	v.Nav = "hardware"
	s.page(w, http.StatusOK, "hardware", v)
	return nil
}

func (s *Server) flakes(w http.ResponseWriter, r *http.Request) error {
	q, category := strings.TrimSpace(r.FormValue("q")), r.FormValue("category")
	res, err := run[app.FlakeResult](s, r, "search_flakes", data{"query": q, "category": category})
	if err != nil {
		return err
	}
	out := data{"Filter": q, "Category": category, "R": res, "Categories": known.FlakeCategories}
	if app.ActorFrom(r.Context()).User != nil {
		mine, err := run[app.FlakeList](s, r, "list_flakes", data{"limit": 200})
		if err != nil {
			return err
		}
		out["Mine"] = mine.Flakes
	}
	v := s.view(w, r, "Flakes", out)
	v.Nav = "flakes"
	s.page(w, http.StatusOK, "flakes", v)
	return nil
}

// add puts something that was found into a flake of the person.
func (s *Server) add(w http.ResponseWriter, r *http.Request) error {
	flake, unit, _ := strings.Cut(r.FormValue("to"), " ")
	if flake == "" {
		return &app.Problem{Code: app.Invalid, Message: "choose where to add it"}
	}
	to, name := "/"+flake, r.FormValue("name")
	var changes []model.Change
	switch r.FormValue("what") {
	case "from":
		res, err := run[*app.EditResult](s, r, "add_module", app.AddModuleRequest{Flake: flake, Unit: unit, From: name})
		if err != nil {
			return err
		}
		sayResult(w, res)
		return leave(w, r, to+"/"+unit)
	case "package":
		changes = []model.Change{{Do: "add_packages", Unit: unit, Names: []string{name}}}
		to += "/" + unit
	case "hardware":
		changes = []model.Change{{Do: "add_imports", Unit: unit, Names: []string{"nixos-hardware#" + name}}}
		to += "/" + unit
	case "module":
		changes = []model.Change{model.SetOption(unit, name, true)}
		to += "/" + unit
	case "input":
		changes = []model.Change{{Do: "add_input", Name: name}}
		to += "/settings#inputs"
	default:
		return &app.Problem{Code: app.Invalid, Message: "nothing to add"}
	}
	res, err := run[*app.EditResult](s, r, "edit_flake", app.EditRequest{Flake: flake, Changes: changes})
	if err != nil {
		return err
	}
	sayResult(w, res)
	return leave(w, r, to)
}

// sayResult tells what an edit did, and which mistakes it brought along.
func sayResult(w http.ResponseWriter, res *app.EditResult) {
	text, kind := strings.Join(res.Done, "  \n"), "success"
	for i, f := range res.New {
		if i == 3 {
			break
		}
		text, kind = text+"\n\n"+f.Message, "warn"
	}
	if len(text) > 1500 {
		text = text[:1500] + "…"
	}
	say(w, kind, "%s", text)
}

func (s *Server) pickPackages(w http.ResponseWriter, r *http.Request) error {
	q := strings.TrimSpace(r.FormValue("q"))
	res := catalog.PackageResult{}
	if q != "" {
		var err error
		if res, err = run[catalog.PackageResult](s, r, "search_packages", catalog.PackageQuery{Query: q, Release: r.FormValue("release"), Limit: 12}); err != nil {
			return err
		}
	}
	s.piece(w, data{"Query": q, "Packages": res.Packages, "List": r.FormValue("list"), "Fill": r.FormValue("fill")}, "pick-packages")
	return nil
}

func (s *Server) pickHardware(w http.ResponseWriter, r *http.Request) error {
	q := strings.TrimSpace(r.FormValue("q"))
	res := app.HardwareResult{}
	if q != "" {
		var err error
		if res, err = run[app.HardwareResult](s, r, "search_hardware", data{"query": q, "limit": 20}); err != nil {
			return err
		}
	}
	s.piece(w, data{"Query": q, "Profiles": res.Profiles, "List": r.FormValue("list")}, "pick-hardware")
	return nil
}
