package app

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"

	"nixplore/internal/catalog"
	"nixplore/internal/gen"
	"nixplore/internal/known"
	"nixplore/internal/model"
	"nixplore/internal/store"
)

func init() {
	register(Op{Name: "search_modules", Title: "Search modules of other flakes", Group: "Search", Use: "module search [QUERY...]", Idempotent: true,
		Description: "Finds modules and packages in your own flakes and in the public flakes of this server. Use one with add_module."}, (*App).SearchModules)
	register(Op{Name: "add_module", Title: "Use a module of another flake", Group: "Flakes", Use: "module add FLAKE FROM", Scope: store.WriteScope,
		Description: "Adds a module or a package of another flake on this server to a unit: it adds the flake as an input, imports the module, and switches it on if it has an option for that."}, (*App).AddModule)
}

// ModuleQuery selects modules and packages of flakes.
type ModuleQuery struct {
	Query  string     `json:"query,omitempty" jsonschema:"words in the name or description, or the name of a flake"`
	Kind   model.Kind `json:"kind,omitempty" jsonschema:"module (default) or package"`
	Target model.Kind `json:"target,omitempty" jsonschema:"only modules for nixos, home, darwin or system-manager"`
	Limit  int        `json:"limit,omitempty" jsonschema:"at most this many results, 20 by default"`
}

// Offer is a module or package that other flakes can use.
type Offer struct {
	From        string     `json:"from" jsonschema:"what add_module needs to use it"`
	Flake       string     `json:"flake"`
	Name        string     `json:"name"`
	Kind        model.Kind `json:"kind"`
	Target      model.Kind `json:"target,omitempty" jsonschema:"what a module is for"`
	Description string     `json:"description,omitempty"`
	Enable      string     `json:"enable_option,omitempty" jsonschema:"option that switches the module on"`
	Mine        bool       `json:"mine,omitempty"`
	Problem     string     `json:"problem,omitempty" jsonschema:"why it cannot be used yet"`
}

// ModuleResult lists offers, your own first.
type ModuleResult struct {
	Modules []Offer `json:"modules"`
}

// offered returns what others get from a flake, and why they cannot use it.
func (a *App) offered(ctx context.Context, f *store.Flake) (doc *model.Flake, why string, err error) {
	switch {
	case f.Releases == 0:
		return f.Doc, f.Ref() + " has no release yet. Make one, then other flakes can use it", nil
	case f.Visibility == store.Private:
		why = f.Ref() + " is private, so Nix cannot download it. Publish it or share its secret link, then other flakes can use it"
	}
	r, err := a.Store.Release(ctx, f.ID, 0)
	if err != nil {
		return nil, "", err
	}
	doc, err = a.releases.get(r.Commit, func() (*model.Flake, error) { return a.released(ctx, f, r) })
	return doc, why, err
}

// releaseCache keeps flakes as they were released, which never changes. Nobody
// may change what it returns.
type releaseCache struct {
	sync.Mutex
	docs map[string]*model.Flake // by commit
}

func (c *releaseCache) get(commit string, read func() (*model.Flake, error)) (*model.Flake, error) {
	c.Lock()
	doc := c.docs[commit]
	c.Unlock()
	if doc != nil {
		return doc, nil
	}
	doc, err := read()
	if err != nil {
		return nil, err
	}
	c.Lock()
	defer c.Unlock()
	if c.docs == nil || len(c.docs) >= 1000 {
		c.docs = map[string]*model.Flake{}
	}
	c.docs[commit] = doc
	return doc, nil
}

// SearchModules finds modules and packages in flakes.
func (a *App) SearchModules(ctx context.Context, q ModuleQuery) (*ModuleResult, error) {
	q.Kind = cmp.Or(q.Kind, model.Module)
	if q.Kind != model.Module && q.Kind != model.Package {
		return nil, problem(Invalid, "the kind has to be module or package")
	}
	if targets := []model.Kind{"", model.NixOS, model.Home, model.Darwin, model.SystemManager}; !slices.Contains(targets, q.Target) {
		return nil, problem(Invalid, "the target has to be nixos, home, darwin or system-manager")
	}
	if q.Limit <= 0 {
		q.Limit = 20
	}
	q.Limit = min(q.Limit, 200)
	out := &ModuleResult{Modules: []Offer{}}
	words := strings.Fields(strings.ToLower(q.Query))
	look := func(filter store.FlakeFilter, mine bool) error {
		filter.Kind, filter.Limit = q.Kind, 1000
		l, _, err := a.Store.Flakes(ctx, filter)
		if err != nil {
			return err
		}
		for _, f := range l {
			if len(out.Modules) >= q.Limit {
				return nil
			}
			if ActorFrom(ctx).owns(f) != mine || !mine && f.Releases == 0 {
				continue
			}
			doc, why, err := a.offered(ctx, f)
			if err != nil {
				return err
			}
			for _, u := range doc.Units {
				if u.Kind != q.Kind || q.Target != "" && (u.Module == nil || u.Module.Target != q.Target) || len(out.Modules) >= q.Limit {
					continue
				}
				text := strings.ToLower(strings.Join(append([]string{f.Ref(), doc.Description, u.Name, u.Description}, doc.Tags...), " "))
				if slices.ContainsFunc(words, func(w string) bool { return !strings.Contains(text, w) }) {
					continue
				}
				o := Offer{From: f.Ref() + "#" + u.Ref(), Flake: f.Ref(), Name: u.Name, Kind: u.Kind, Description: cmp.Or(u.Description, doc.Description), Mine: mine, Problem: why}
				if u.Module != nil {
					o.Target, o.Enable = u.Module.Target, u.Module.Enable
				}
				out.Modules = append(out.Modules, o)
			}
		}
		return nil
	}
	if u := ActorFrom(ctx).User; u != nil {
		if err := look(store.FlakeFilter{Owner: u.ID, All: true}, true); err != nil {
			return nil, err
		}
	}
	return out, look(store.FlakeFilter{}, false)
}

// AddModuleRequest names a module and where it goes.
type AddModuleRequest struct {
	Flake  string `json:"flake" jsonschema:"name of the flake that gets it"`
	From   string `json:"from" jsonschema:"flake and module, such as kim/tools#desktop or kim/tools#package/hello, see search_modules"`
	Unit   string `json:"unit,omitempty" jsonschema:"unit that gets it as kind/name; may be left out when the flake has a single unit"`
	Rev    int    `json:"rev,omitempty" jsonschema:"version the change is based on; it fails when somebody else changed the flake since"`
	DryRun bool   `json:"dry_run,omitempty" jsonschema:"only check the change, do not save it"`
}

// AddModule uses a module or package of another flake.
func (a *App) AddModule(ctx context.Context, in AddModuleRequest) (*EditResult, error) {
	to, err := a.own(ctx, in.Flake)
	if err != nil {
		return nil, err
	}
	u, err := to.Doc.Find(in.Unit)
	if err != nil {
		return nil, problem(Invalid, "%s", err)
	}
	ref, name, _ := strings.Cut(strings.TrimSpace(in.From), "#")
	from, err := a.Find(ctx, ref)
	if err != nil {
		return nil, err
	}
	self := from.ID == to.ID
	doc := to.Doc
	if !self {
		why := ""
		if doc, why, err = a.offered(ctx, from); err != nil {
			return nil, err
		}
		if why != "" {
			return nil, problem(Rejected, "%s", why)
		}
	}
	x, err := pickOffer(from.Ref(), doc, name, to.Doc, u)
	if err != nil {
		return nil, err
	}

	input := "self"
	var changes []model.Change
	var notes []string
	if !self {
		if x := ActorFrom(ctx); strings.HasPrefix(x.URL, "http://") {
			x.URL = "" // the address of the server is the same for everybody
			ctx = WithActor(ctx, x)
		}
		access := a.access(ctx, from)
		url := access.Flake
		if key, ok := strings.CutPrefix(strings.Trim(ref, "/"), "s/"); ok {
			url = a.base(ctx) + "/s/" + key + "/archive/main.tar.gz"
		}
		if from.Visibility == store.Unlisted {
			notes = append(notes, fmt.Sprintf("The address contains the secret link of %s. Whoever can see %s can read both", from.Ref(), to.Ref()))
		}
		if strings.Contains(access.Note, "Only this computer") {
			notes = append(notes, "Only this computer can reach the address "+url)
		}
		var exists bool
		if input, exists = inputFor(to.Doc, from, url); !exists {
			c := model.Change{Do: "add_input", Name: input, URL: url}
			if x.Kind == model.Module {
				c.Follows = []string{"nixpkgs"} // a module uses our packages anyway
			}
			changes = append(changes, c)
		}
	}
	if x.Kind == model.Package {
		changes = append(changes, model.Change{Do: "add_packages", Unit: u.Ref(), Names: []string{input + "#" + x.Name}})
	} else {
		changes = append(changes, model.Change{Do: "add_imports", Unit: u.Ref(), Names: []string{input + "#" + x.Name}})
		if e := x.Module.Enable; e != "" && u.Option(e) == nil {
			changes = append(changes, model.SetOption(u.Ref(), e, true))
		}
	}
	res, err := a.EditFlake(ctx, EditRequest{Flake: to.Ref(), Changes: changes, Rev: in.Rev, DryRun: in.DryRun})
	if res != nil {
		res.Done = append(res.Done, notes...)
	}
	return res, err
}

// pickOffer finds what a unit can use by its name, or the only thing there is.
func pickOffer(ref string, doc *model.Flake, name string, to *model.Flake, u *model.Unit) (*model.Unit, error) {
	var fits, others []string
	var found []*model.Unit
	for _, x := range doc.Units {
		if x == u || x.Kind != model.Module && x.Kind != model.Package {
			continue
		}
		if name != "" && name != x.Name && name != x.Ref() {
			others = append(others, x.Ref())
			continue
		}
		switch {
		case x.Kind == model.Module && !u.Kind.HasOptions():
			fits = append(fits, x.Ref()+" is a module, and a "+string(u.Kind)+" cannot import modules")
		case x.Kind == model.Module && x.Module.Target != u.OptionKind():
			fits = append(fits, fmt.Sprintf("%s is for %s, not for %s", x.Ref(), catalog.SourceTitle(string(x.Module.Target)), catalog.SourceTitle(string(u.OptionKind()))))
		case x.Kind == model.Package && u.Kind == model.Package:
			fits = append(fits, u.Ref()+" is a package itself, add others to its recipe")
		case x.Kind == model.Package && u.Kind != model.Module && !slices.Contains(gen.Platforms(doc), gen.System(to, u)):
			fits = append(fits, fmt.Sprintf("%s is only built for %s", x.Ref(), strings.Join(gen.Platforms(doc), ", ")))
		default:
			found = append(found, x)
		}
	}
	switch {
	case len(found) == 1:
		return found[0], nil
	case len(found) > 1:
		var names []string
		for _, x := range found {
			names = append(names, ref+"#"+x.Ref())
		}
		return nil, problem(Invalid, "%s has several, choose one of: %s", ref, strings.Join(names, ", "))
	case len(fits) > 0:
		return nil, problem(Invalid, "%s", strings.Join(fits, "; "))
	case name == "":
		return nil, problem(NotFound, "%s has no modules or packages that others can use", ref)
	case len(others) > 0:
		return nil, problem(NotFound, "%s has no module or package %q; it has: %s", ref, name, strings.Join(others, ", "))
	}
	return nil, problem(NotFound, "%s has no module or package %q", ref, name)
}

// inputFor finds the input for a flake, or makes up a name for a new one.
func inputFor(doc *model.Flake, from *store.Flake, url string) (name string, exists bool) {
	for _, i := range doc.Inputs {
		if i.URL == url && !i.NoFlake {
			return i.Name, true
		}
	}
	clean := func(s string) string {
		s = strings.Map(func(r rune) rune {
			if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' {
				return r
			}
			return '-'
		}, s)
		if s[0] >= '0' && s[0] <= '9' || s[0] == '-' {
			s = "flake-" + s
		}
		return s[:min(len(s), 50)]
	}
	free := func(n string) bool {
		_, wellKnown := known.Lookup(n)
		return !wellKnown && n != "self" && n != "nixpkgs" && !slices.ContainsFunc(doc.Inputs, func(i model.Input) bool { return i.Name == n })
	}
	name = clean(from.Doc.Name)
	if !free(name) {
		name = clean(from.Owner + "-" + from.Doc.Name)
	}
	for base, n := name, 2; !free(name); n++ {
		name = fmt.Sprintf("%s-%d", base, n)
	}
	return name, false
}
