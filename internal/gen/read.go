package gen

import (
	"cmp"
	"encoding/json"
	"fmt"
	"path"
	"slices"
	"strings"

	"nixplore/internal/known"
	"nixplore/internal/model"
	nx "nixplore/internal/nixexpr"
	"nixplore/internal/strict"
)

// Unread is something in an edited file that has no place in the settings.
type Unread struct {
	Line    int    `json:"line,omitempty"`
	Text    string `json:"text"`
	Comment bool   `json:"comment,omitempty" jsonschema:"only a comment, the code means the same without it"`
}

func (u Unread) String() string {
	if u.Line == 0 {
		return u.Text
	}
	return fmt.Sprintf("line %d: %s", u.Line, u.Text)
}

// Reading is what became of an edited file.
type Reading struct {
	// Doc has the settings of the edited file. It is nil when the file says
	// something that settings cannot.
	Doc *model.Flake
	// Unread lists what is not part of Doc.
	Unread []Unread
	Done   []string // what changed, one line each
	// Plain is set for files that are kept word by word anyway, so there is no
	// reason to take them over.
	Plain bool

	listed map[string]bool // options that were read as a list of names
}

// Generated reports whether nixplore writes the file at a path, or would do so
// if the user had not taken it over.
func Generated(f *model.Flake, at string) bool {
	tree, err := Generate(without(f, at))
	if err != nil {
		return false
	}
	_, ok := tree.Get(at)
	return ok && !slices.ContainsFunc(f.Files, func(x model.File) bool { return x.Path == at && !x.Replaces })
}

func without(f *model.Flake, at string) *model.Flake {
	next := f.Clone()
	next.Files = slices.DeleteFunc(next.Files, func(x model.File) bool { return x.Path == at && x.Replaces })
	return next
}

// Read turns an edited version of a generated file back into settings. To be
// sure that nothing gets lost, it generates the file again and compares.
func Read(f *model.Flake, at, content string) (*Reading, error) {
	f = without(f, at)
	tree, err := Generate(f)
	if err != nil {
		return nil, err
	}
	base, ok := tree.Get(at)
	if own := slices.ContainsFunc(f.Files, func(x model.File) bool { return x.Path == at }); !ok || own && at != ".gitignore" && at != ".envrc" {
		return nil, model.Invalid("nixplore does not write a file %s", at)
	}
	content = strings.ReplaceAll(content, "\r\n", "\n")
	r := &Reading{Doc: f.Clone(), Plain: true, listed: map[string]bool{}}
	if base.Blob != "" {
		return nil, model.Invalid("%s is not a text file, upload a new version instead", at)
	}
	switch at {
	case Manifest:
		return readManifest(r, content)
	case "README.md":
		if r.Doc.Readme = content; strings.TrimSpace(content) == strings.TrimSpace(Readme(f)) {
			r.Doc.Readme = ""
		}
		r.Done = []string{"Changed README.md"}
		return r, nil
	case ".gitignore", ".envrc":
		r.Doc.Files = slices.DeleteFunc(r.Doc.Files, func(x model.File) bool { return x.Path == at })
		r.Doc.Files = append(r.Doc.Files, model.File{Path: at, Content: content})
		r.Done = []string{"Changed " + at}
		return r, nil
	}
	if strings.HasSuffix(at, ".nix") {
		if err := nx.CheckFile(content); err != nil {
			return nil, model.Invalid("%s is not valid Nix code: %v", at, err)
		}
	}
	if at == "flake.nix" {
		r.Plain = false
		return r, r.flake(f, base.Content, content)
	}
	for _, u := range r.Doc.Units {
		rest, ok := strings.CutPrefix(at, Dir(u)+"/")
		if !ok {
			continue
		}
		if rest == "hardware-configuration.nix" {
			if u.HardwareConfig = strings.TrimSpace(content) + "\n"; strings.TrimSpace(content) == strings.TrimSpace(hardwarePlaceholder(u.Disk != nil)) {
				u.HardwareConfig = ""
			}
			r.Done = []string{u.Ref() + ": changed the hardware configuration"}
			return r, nil
		}
		for i, p := range repoPaths(u) {
			if p == rest {
				u.Files[i].Content = content
				r.Done = []string{u.Ref() + ": changed file " + u.Files[i].Path}
				return r, nil
			}
		}
		r.Plain = false
		if rest == "disko.nix" && u.Disk != nil && u.Disk.Custom != "" {
			u.Disk.Custom = strings.TrimSpace(content)
			if _, err := Generate(r.Doc); err == nil {
				r.Done = []string{u.Ref() + ": changed the disk layout"}
				return r, nil
			}
		}
		if rest == "default.nix" && u.Kind.HasOptions() {
			return r, r.module(f, u, base.Content, content)
		}
		return r, r.whole(base.Content, content)
	}
	r.Plain = false
	return r, r.whole(base.Content, content)
}

// whole is for files that nixplore only writes and cannot read.
func (r *Reading) whole(base, content string) error {
	if nx.Same(nx.Raw(base), true) != nx.Same(nx.Raw(content), true) {
		r.fail(nx.Differs(content, base)+1, "nixplore writes this file from its forms and cannot read it")
	}
	return nil
}

func (r *Reading) fail(line int, format string, args ...any) {
	r.Doc = nil
	r.Unread = append(r.Unread, Unread{Line: line, Text: fmt.Sprintf(format, args...)})
}

func (r *Reading) lose(line int, comment string) {
	first, _, _ := strings.Cut(strings.TrimSpace(comment), "\n")
	if first == "" {
		return
	}
	r.Unread = append(r.Unread, Unread{line, "the comment “" + first + "” has no place in the settings", true})
}

// unreadable notes why the structure of a file is not understood.
func (r *Reading) unreadable(err error) error {
	if x, ok := err.(*nx.Unreadable); ok {
		r.fail(x.Line, "%s", x.Text)
		return nil
	}
	return model.Invalid("%v", err)
}

func readManifest(r *Reading, content string) (*Reading, error) {
	var m manifest
	if err := strict.Decode([]byte(content), &m); err != nil {
		return nil, model.Invalid("%s: %v", Manifest, err)
	}
	if m.Schema != ManifestSchema || m.Flake == nil {
		return nil, model.Invalid("%s has to have the schema %d and a flake", Manifest, ManifestSchema)
	}
	if err := m.Flake.Validate(); err != nil {
		return nil, err
	}
	r.Doc, r.Done = m.Flake, []string{"Changed the settings in " + Manifest}
	return r, nil
}

// code is the readable part of a file with a module.
type code struct {
	header  string
	args    []string
	set     []nx.Assignment // without the imports
	imports []nx.Assignment
	strange *nx.Assignment // imports that are not a plain list
	fixed   []nx.Assignment
	loose   []nx.Loose
}

func readCode(src string, enable bool) (*code, error) {
	file, err := nx.ReadFile(src)
	if err != nil {
		return nil, err
	}
	out := &code{header: file.Header, args: file.Args, loose: file.Loose, fixed: file.Let}
	split := func(list []nx.Assignment) (rest []nx.Assignment) {
		for i, x := range list {
			if len(x.Path) != 1 || x.Path[0] != "imports" {
				rest = append(rest, x)
				continue
			}
			l, ok := nx.ReadList(x.Source, x.Line)
			if !ok || l.Scope != "" {
				out.strange = &list[i]
				continue
			}
			if x.Comment != "" {
				out.loose = append(out.loose, nx.Loose{Line: x.Line, Text: x.Comment})
			}
			out.imports = append(out.imports, l.Items...)
			if l.Comments {
				out.loose = append(out.loose, nx.Loose{Line: x.Line, Text: "in the list of imports"})
			}
		}
		return rest
	}
	out.set = split(file.Set)
	if !enable {
		return out, nil
	}
	// The settings are inside of config = lib.mkIf cfg.enable { … }.
	outer := out.set
	out.set = nil
	for _, x := range outer {
		inner, ok := strings.CutPrefix(x.Source, "lib.mkIf cfg.enable ")
		if len(x.Path) != 1 || x.Path[0] != "config" || !ok {
			out.fixed = append(out.fixed, x)
			continue
		}
		set, loose, err := nx.ReadSet(inner, x.Line)
		if err != nil {
			return nil, err
		}
		if x.Comment != "" {
			loose = append(loose, nx.Loose{Line: x.Line, Text: x.Comment})
		}
		out.set, out.loose = append(out.set, set...), append(out.loose, loose...)
	}
	return out, nil
}

func hasPath(x nx.Assignment, prefix []string) bool {
	return len(x.Path) >= len(prefix) && slices.Equal(x.Path[:len(prefix)], prefix)
}

func below(list []nx.Assignment, prefix []string) (out []nx.Assignment) {
	for _, x := range list {
		if hasPath(x, prefix) {
			out = append(out, x)
		}
	}
	return out
}

// form is an assignment in a form that can be compared.
func form(x nx.Assignment) string { return nx.Same(x.Value, true) + "#" + comment(x.Comment) }

func comment(s string) string { return strings.Join(strings.Fields(s), " ") }

func index(list []nx.Assignment) map[string]nx.Assignment {
	out := map[string]nx.Assignment{}
	for _, x := range list {
		out[nx.AttrPath(x.Path)] = x
	}
	return out
}

func equal(a, b []nx.Assignment) bool {
	x, y := index(a), index(b)
	if len(x) != len(y) || len(a) != len(b) {
		return false
	}
	for p, v := range x {
		if w, ok := y[p]; !ok || form(v) != form(w) {
			return false
		}
	}
	return true
}

// notSettings are names in a module that mean something else than an option.
var notSettings = []string{"options", "config", "disabledModules", "freeformType", "key", "meta", "_class", "_file", "_module"}

// module reads the settings of a unit from its file. It starts from the
// settings that are there and changes what differs, so that everything keeps
// its form and its place.
func (r *Reading) module(f *model.Flake, u *model.Unit, base, content string) error {
	enable := u.Kind == model.Module && u.Module.Enable != ""
	was, err := readCode(base, enable)
	if err != nil {
		return fmt.Errorf("the generated code cannot be read: %w", err)
	}
	now, err := readCode(content, enable)
	if err != nil {
		return r.unreadable(err)
	}
	if len(now.fixed) > len(was.fixed) && !enable {
		r.fail(now.fixed[0].Line, "`let … in` defines names, which the settings do not have")
	}
	if now.strange != nil {
		r.fail(now.strange.Line, "the imports are more than a plain list")
	}
	var foreign []string
	for _, a := range now.args {
		used := func(x nx.Assignment) bool { return nx.FreeNames(x.Source, a)[a] }
		if !slices.Contains([]string{"config", "inputs", "lib", "modulesPath", "pkgs"}, a) && slices.ContainsFunc(slices.Concat(now.set, now.imports, now.fixed), used) {
			foreign = append(foreign, a)
		}
	}
	if len(foreign) > 0 {
		r.fail(0, "the code uses the argument %s; settings can only use config, inputs, lib, modulesPath and pkgs", strings.Join(foreign, ", "))
	}
	seen := map[string]bool{}
	for _, x := range now.set {
		p := nx.AttrPath(x.Path)
		if slices.Contains(notSettings, x.Path[0]) {
			r.fail(x.Line, "`%s` is not an option", x.Path[0])
		} else if seen[p] {
			return model.Invalid("line %d: %s is set twice", x.Line, p)
		}
		seen[p] = true
	}
	if r.Doc == nil {
		return nil
	}

	g := &generator{Flake: r.Doc, files: map[string]File{}, used: map[string]bool{}, embedded: map[string]bool{}}
	for _, x := range f.Units {
		for _, h := range x.Homes {
			g.embedded[h] = true
		}
	}
	e := &editor{Reading: r, g: g, u: u, was: was, now: now, done: map[string]bool{}}
	if comment(now.header) != comment(was.header) {
		u.Description = strings.TrimSpace(now.header)
		e.log("changed the description")
	} else if s := titleOf(now); s != titleOf(was) {
		u.Description = s
		e.log("changed the description")
	}
	e.imports()
	e.lists()
	e.files()
	e.roots()
	e.others()
	if r.Doc == nil {
		return nil
	}

	// The proof: the settings give the same code.
	var made *code
	for range 3 {
		tree, err := Generate(r.Doc)
		if err != nil {
			r.fail(0, "%v", err)
			return nil
		}
		again, _ := tree.Get(u.Main())
		if made, err = readCode(again.Content, enable); err != nil {
			return fmt.Errorf("the generated code cannot be read: %w", err)
		}
		if !e.missing(made) {
			break
		}
	}
	r.compare(now, made, append(g.defaults(u), g.homeDefaults(u)...))
	return nil
}

// compare notes what the code that nixplore generates lacks, and what it has
// in addition.
func (r *Reading) compare(now, made *code, own []Derived) {
	var gone []Unread
	check := func(now, made []nx.Assignment, what string) {
		x, y := index(now), index(made)
		for _, a := range now {
			p := nx.AttrPath(a.Path)
			b, ok := y[p]
			switch {
			case r.listed[p]:
				if a.Comment != "" {
					gone = append(gone, Unread{Line: a.Line, Text: a.Comment})
				}
			case !ok:
				r.fail(a.Line, "%s does not fit in with the other settings", p)
			case nx.Same(a.Value, false) != nx.Same(b.Value, false):
				if yields(a, b, own) || title(a) != "" && title(b) != "" {
					continue
				}
				if what != "" {
					r.fail(a.Line, "%s is changed %s", p, what)
				} else {
					r.fail(a.Line, "nixplore sets %s itself, to %s", p, short(b.Source))
				}
			case nx.Same(a.Value, true) != nx.Same(b.Value, true):
				r.lose(a.Line, "in the value of "+p)
			case comment(a.Comment) != comment(b.Comment) && a.Comment != "":
				gone = append(gone, Unread{Line: a.Line, Text: a.Comment})
			}
		}
		for _, b := range made {
			p := nx.AttrPath(b.Path)
			if _, ok := x[p]; ok {
				continue
			}
			why := ""
			for _, d := range own {
				if path, _ := nx.SplitPath(d.Path); hasPath(b, path) {
					why = ": " + d.Why
				}
			}
			r.fail(0, "%s is missing, but nixplore always sets it%s. You can give it another value", p, why)
		}
	}
	check(now.set, made.set, "")
	check(now.fixed, made.fixed, "on the page of the module, with its enable option")

	forms := func(list []nx.Assignment) map[string]bool {
		out := map[string]bool{}
		for _, x := range list {
			out[nx.Same(x.Value, false)] = true
		}
		return out
	}
	x, y := forms(now.imports), forms(made.imports)
	for _, a := range now.imports {
		if !y[nx.Same(a.Value, false)] {
			r.fail(a.Line, "the import %s cannot be a setting. Put it into a file of your own and import that one", short(a.Source))
		}
	}
	for _, b := range made.imports {
		if !x[nx.Same(b.Value, false)] {
			r.fail(0, "the import %s is missing, but the other settings of the unit need it", short(b.Source))
		}
	}
	for _, l := range gone {
		r.lose(l.Line, l.Text)
	}
	for _, l := range now.loose {
		r.lose(l.Line, l.Text)
	}
}

// yields reports whether two values differ only in lib.mkDefault, which
// nixplore puts around its own values when a unit imports files of the user.
func yields(a, b nx.Assignment, own []Derived) bool {
	plain := func(x nx.Assignment) string {
		if c, ok := x.Value.(nx.Call); ok && c.Fn == "lib.mkDefault" {
			return nx.Same(c.Args[0], false)
		}
		return nx.Same(x.Value, false)
	}
	return plain(a) == plain(b) && slices.ContainsFunc(own, func(d Derived) bool {
		path, _ := nx.SplitPath(d.Path)
		return hasPath(b, path)
	})
}

// title is the text of an enable option, which is the description of a module.
func title(x nx.Assignment) string {
	code, ok := strings.CutPrefix(x.Source, "lib.mkEnableOption ")
	if !ok {
		return ""
	}
	l, ok := nx.ReadList("["+code+"]", x.Line)
	if !ok || len(l.Items) != 1 {
		return ""
	}
	s, _ := l.Items[0].Value.(nx.Str)
	return string(s)
}

func titleOf(c *code) string {
	for _, x := range c.fixed {
		if s := title(x); s != "" {
			return s
		}
	}
	return ""
}

func short(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > 60 {
		return string(r[:60]) + "…"
	}
	return s
}

// editor changes the settings of a unit.
type editor struct {
	*Reading
	g        *generator
	u        *model.Unit
	was, now *code
	done     map[string]bool // assignments that are part of the settings already
}

func (e *editor) log(format string, args ...any) {
	e.Done = append(e.Done, e.u.Ref()+": "+fmt.Sprintf(format, args...))
}

func (e *editor) finish(list []nx.Assignment) {
	for _, x := range list {
		e.done[nx.AttrPath(x.Path)] = true
	}
}

func (e *editor) imports() {
	target, dir := e.u.OptionKind(), Dir(e.u)
	same := func(s string) string { return nx.Same(e.g.moduleRef(target, dir, s), false) }
	old := map[string]string{} // code -> setting
	for _, s := range e.u.Imports {
		old[same(s)] = s
	}
	there := map[string]bool{}
	for _, x := range e.was.imports {
		there[nx.Same(x.Value, false)] = true
	}
	var next []string
	add := func(s string) {
		if !slices.Contains(next, s) {
			next = append(next, s)
		}
	}
	kept := map[string]bool{}
	for _, x := range e.now.imports {
		code := nx.Same(x.Value, false)
		kept[code] = true
		if s, ok := old[code]; ok {
			add(s)
		} else if there[code] {
			continue // comes from another setting, such as the disk layout
		} else if s, ok := e.moduleName(x, same); ok {
			add(s)
			e.log("added import %s", s)
		} else {
			e.fail(x.Line, "the import %s cannot be a setting. Put it into a file of your own and import that one", short(x.Source))
		}
	}
	for _, s := range e.u.Imports {
		if code := same(s); !kept[code] {
			if there[code] {
				e.log("removed import %s", s)
			} else {
				add(s)
			}
		}
	}
	e.u.Imports = next
}

// moduleName is the opposite of moduleRef.
func (e *editor) moduleName(x nx.Assignment, same func(string) string) (string, bool) {
	code := nx.Same(x.Value, false)
	src := strings.TrimSpace(x.Source)
	if strings.HasPrefix(src, "./") || strings.HasPrefix(src, "../") {
		p := path.Join(Dir(e.u), src)
		if _, err := model.CleanPath(p); err != nil || same("./"+p) != code {
			return "", false
		}
		return "./" + p, true
	}
	parts, err := nx.SplitPath(src)
	if err != nil || len(parts) < 3 || parts[0] != "inputs" {
		return "", false
	}
	for _, s := range []string{parts[1], parts[1] + "#" + nx.AttrPath(parts[3:]), parts[1] + "#" + nx.AttrPath(parts[2:])} {
		if !strings.HasSuffix(s, "#") && model.ValidImport(s) && same(s) == code {
			return s, true
		}
	}
	return "", false
}

// lists reads the packages and overlays, which have lists of their own.
func (e *editor) lists() {
	read := func(option string, list *[]string, what string, name func(scope, src string) (string, bool), also []string) {
		path, _ := nx.SplitPath(option)
		if e.u.Option(option) != nil {
			return // an option like any other
		}
		was, now := below(e.was.set, path), below(e.now.set, path)
		if equal(was, now) {
			e.finish(now)
			return
		}
		if len(now) == 0 {
			for _, n := range *list {
				e.log("removed %s %s", what, n)
			}
			*list = nil
			return
		}
		if len(now) != 1 || len(now[0].Path) != len(path) {
			return
		}
		var next []string
		l, ok := nx.ReadList(now[0].Source, now[0].Line)
		if ok = ok && !l.Comments; ok {
			for _, x := range l.Items {
				var n string
				if n, ok = name(l.Scope, x.Source); !ok {
					break
				}
				if !slices.Contains(next, n) && !slices.Contains(also, n) {
					next = append(next, n)
				}
			}
		}
		if !ok {
			// Code that is no plain list of names stays as it is.
			*list = nil
			e.log("kept the list of %ss as code, in the option %s", what, option)
			return
		}
		for _, n := range next {
			if !slices.Contains(*list, n) {
				e.log("added %s %s", what, n)
			}
		}
		for _, n := range *list {
			if !slices.Contains(next, n) && !slices.Contains(also, n) {
				e.log("removed %s %s", what, n)
			}
		}
		*list = next
		e.finish(now)
		e.listed[option] = true
	}

	option := "environment.systemPackages"
	if e.u.OptionKind() == model.Home {
		option = "home.packages"
	}
	read(option, &e.u.Packages, "package", func(scope, src string) (string, bool) {
		if scope != "" && scope != "pkgs" {
			return "", false
		}
		src = strings.TrimSpace(src)
		if rest, ok := strings.CutPrefix(src, "pkgs."); ok {
			return rest, model.ValidPackage(rest)
		}
		if rest, ok := strings.CutPrefix(src, "inputs."); ok {
			for _, mid := range []string{".packages.${pkgs.stdenv.hostPlatform.system}.", ".packages.${pkgs.system}."} {
				if in, attr, ok := strings.Cut(rest, mid); ok {
					n := strings.Trim(in, `"`) + "#" + attr
					return n, model.ValidPackage(n)
				}
			}
			return "", false
		}
		return src, scope == "pkgs" && model.ValidPackage(src)
	}, nil)

	if e.u.Kind == model.Module || e.u.Kind == model.Home {
		return
	}
	var also []string // overlays of the homes in this system
	for _, h := range e.u.Homes {
		if home := e.g.Unit(model.Home, h); home != nil {
			for _, o := range home.Overlays {
				if !slices.Contains(e.u.Overlays, o) {
					also = append(also, o)
				}
			}
		}
	}
	read("nixpkgs.overlays", &e.u.Overlays, "overlay", func(scope, src string) (string, bool) {
		parts, err := nx.SplitPath(strings.TrimSpace(src))
		if err != nil || len(parts) != 4 || parts[0] != "inputs" || parts[2] != "overlays" {
			return "", false
		}
		for _, n := range slices.Concat(e.u.Overlays, also, []string{parts[1], parts[1] + "#" + parts[3]}) {
			if nx.Same(e.g.overlays([]string{n}), false) == nx.Same(nx.List{nx.Raw(src)}, false) {
				return n, true
			}
		}
		return "", false
	}, also)
}

// files notices when a file of the unit is not installed any more.
func (e *editor) files() {
	target := e.u.OptionKind()
	e.u.Files = slices.DeleteFunc(e.u.Files, func(f model.File) bool {
		path, _ := nx.SplitPath(fileOption(target, f))
		was, now := below(e.was.set, path), below(e.now.set, path)
		if len(was) > 0 && len(now) == 0 {
			e.log("removed file %s", f.Path)
			return true
		}
		if equal(was, now) {
			e.finish(now)
		}
		return false
	})
}

// roots goes through everything that has a value already: the options of the
// user, and those that nixplore sets.
func (e *editor) roots() {
	type root struct {
		path   string
		option bool
	}
	var roots []root
	for _, o := range e.u.Options {
		roots = append(roots, root{o.Path, true})
	}
	for _, d := range append(e.g.defaults(e.u), e.g.homeDefaults(e.u)...) {
		roots = append(roots, root{d.Path, false})
	}
	for _, x := range roots {
		path, err := nx.SplitPath(x.path)
		if err != nil {
			continue
		}
		was, now := below(e.was.set, path), below(e.now.set, path)
		if equal(was, now) {
			e.finish(now)
			continue
		}
		if len(now) == 0 {
			if x.option && len(was) > 0 {
				e.drop(x.path)
				e.log("removed option %s", x.path)
			}
			continue // compare explains it for the others
		}
		if len(now) == 1 && len(now[0].Path) == len(path) {
			e.set(now[0])
			continue
		}
		// A set. With comments in it, each value becomes an option of its own.
		if x.option && slices.ContainsFunc(now, func(a nx.Assignment) bool { return a.Comment != "" }) {
			e.drop(x.path)
			continue
		}
		e.group(path, now)
	}
}

func (e *editor) drop(path string) {
	e.u.Options = slices.DeleteFunc(e.u.Options, func(o model.Option) bool { return o.Path == path })
}

// put stores an option without looking at the others: which ones belong
// together is known here.
func (e *editor) put(o model.Option) {
	for i := range e.u.Options {
		if e.u.Options[i].Path == o.Path {
			e.u.Options[i] = o
			return
		}
	}
	e.u.Options = append(e.u.Options, o)
}

// set turns an assignment into an option.
func (e *editor) set(a nx.Assignment) {
	o := model.Option{Path: nx.AttrPath(a.Path), Comment: a.Comment}
	v := a.Value
	if c, ok := v.(nx.Call); ok {
		o.Priority = map[string]string{"lib.mkForce": "force", "lib.mkDefault": "default"}[c.Fn]
		v = c.Args[0]
	}
	data, ok := nx.ToJSON(v)
	if !ok {
		data, _ = nx.ToJSON(nx.Raw(a.Source))
		o.Priority = ""
	}
	o.Value = data
	e.put(o)
	e.log("set %s", o.Path)
	e.finish([]nx.Assignment{a})
}

// group makes one option of all assignments below a path.
func (e *editor) group(path []string, list []nx.Assignment) {
	inner := make([]nx.Assignment, len(list))
	for i, x := range list {
		x.Path = x.Path[len(path):]
		inner[i] = x
	}
	set, ok := nx.Nest(inner)
	var data json.RawMessage
	if ok {
		data, ok = nx.ToJSON(set)
	}
	if !ok {
		return // compare explains it
	}
	p := nx.AttrPath(path)
	comment := ""
	if o := e.u.Option(p); o != nil {
		comment = o.Comment
	}
	e.put(model.Option{Path: p, Value: data, Comment: cmp.Or(comment, list[0].Comment)})
	e.log("set %s", p)
	e.finish(list)
}

// others adds options for what is new.
func (e *editor) others() {
	was := index(e.was.set)
	for _, x := range e.now.set {
		p := nx.AttrPath(x.Path)
		if e.done[p] {
			continue
		}
		if old, ok := was[p]; ok && form(old) == form(x) && e.u.Option(p) == nil && !e.dropped(x) {
			continue
		}
		// Some names cannot be part of the path of an option.
		if i := slices.IndexFunc(x.Path, func(s string) bool { return strings.ContainsAny(s, "<>*") }); i > 0 {
			group := below(e.now.set, x.Path[:i])
			for _, y := range group {
				for n := len(y.Path); n >= i; n-- {
					e.drop(nx.AttrPath(y.Path[:n]))
				}
			}
			e.group(x.Path[:i], group)
			continue
		}
		e.set(x)
	}
}

// missing adds what nixplore did set, but does not any more next to the new
// options, such as the boot loader when some part of it is chosen by hand.
func (e *editor) missing(made *code) (changed bool) {
	was, there := index(e.was.set), index(made.set)
	for _, x := range e.now.set {
		p := nx.AttrPath(x.Path)
		if _, ok := there[p]; ok || e.listed[p] || e.u.Option(p) != nil {
			continue
		}
		if _, ok := was[p]; ok {
			e.set(x)
			changed = true
		}
	}
	return changed
}

// dropped reports whether the option that made an assignment is gone, because
// its values became options of their own.
func (e *editor) dropped(x nx.Assignment) bool {
	target := e.u.OptionKind()
	for _, f := range e.u.Files {
		if path, _ := nx.SplitPath(fileOption(target, f)); hasPath(x, path) {
			return false
		}
	}
	for _, d := range append(e.g.defaults(e.u), e.g.homeDefaults(e.u)...) {
		if path, _ := nx.SplitPath(d.Path); hasPath(x, path) {
			return false
		}
	}
	return true
}

// readInputs lists the inputs in the set of a flake.nix.
func readInputs(set []nx.Assignment) []model.Input {
	var out []model.Input
	for _, x := range below(set, []string{"inputs"}) {
		if len(x.Path) < 3 {
			continue
		}
		i := slices.IndexFunc(out, func(in model.Input) bool { return in.Name == x.Path[1] })
		if i < 0 {
			i, out = len(out), append(out, model.Input{Name: x.Path[1]})
		}
		in, rest := &out[i], x.Path[2:]
		text, isText := x.Value.(nx.Str)
		switch {
		case len(rest) == 1 && rest[0] == "url" && isText:
			in.URL = string(text)
		case len(rest) == 1 && rest[0] == "flake":
			in.NoFlake = x.Value == nx.Bool(false)
		case len(rest) >= 3 && rest[len(rest)-1] == "follows" && isText:
			var names []string
			for j := 1; j < len(rest); j += 2 {
				names = append(names, rest[j])
			}
			if in.Follows == nil {
				in.Follows = map[string]string{}
			}
			in.Follows[strings.Join(names, "/")] = string(text)
		}
	}
	return out
}

// inputNames finds the inputs that code uses, as in inputs.NAME.
func inputNames(src string) []string {
	toks, err := nx.Lex(src)
	if err != nil {
		return nil
	}
	var out []string
	for i := 2; i < len(toks); i++ {
		if toks[i-2].Text == "inputs" && toks[i-1].Text == "." && toks[i].Kind == nx.TokIdent && (i < 3 || toks[i-3].Text != ".") {
			out = append(out, toks[i].Text)
		}
	}
	return out
}

// flake reads the description and the inputs. The rest of flake.nix follows
// from the units.
func (r *Reading) flake(f *model.Flake, base, content string) error {
	was, err := nx.ReadFile(base)
	if err != nil {
		return fmt.Errorf("the generated code cannot be read: %w", err)
	}
	now, err := nx.ReadFile(content)
	if err != nil {
		return r.unreadable(err)
	}
	if len(now.Args) > 0 || len(now.Let) > 0 {
		r.fail(1, "flake.nix has to be a plain set, Nix accepts nothing else")
		return nil
	}
	text := ""
	for _, x := range below(now.Set, []string{"description"}) {
		if s, ok := x.Value.(nx.Str); ok {
			text = string(s)
		}
	}
	if text != f.Description {
		r.Doc.Description = text
		r.Done = append(r.Done, "Changed the description")
	}
	old := map[string]model.Input{}
	for _, in := range readInputs(was.Set) {
		old[in.Name] = in
	}
	inputs := readInputs(now.Set)
	set := func(in model.Input) {
		if i := slices.IndexFunc(r.Doc.Inputs, func(x model.Input) bool { return x.Name == in.Name }); i >= 0 {
			r.Doc.Inputs[i] = in
		} else {
			r.Doc.Inputs = append(r.Doc.Inputs, in)
		}
	}
	for _, in := range inputs {
		before, there := old[in.Name]
		delete(old, in.Name)
		a, _ := json.Marshal(in)
		b, _ := json.Marshal(before)
		if there && string(a) == string(b) {
			continue
		}
		channel, isChannel := strings.CutPrefix(in.URL, "github:NixOS/nixpkgs/")
		if in.Name == "nixpkgs" && isChannel && len(in.Follows) == 0 && !in.NoFlake && slices.ContainsFunc(known.Channels(), func(c known.Channel) bool { return c.Name == channel }) {
			r.Doc.Channel = channel
			r.Doc.Inputs = slices.DeleteFunc(r.Doc.Inputs, func(x model.Input) bool { return x.Name == "nixpkgs" })
			r.Done = append(r.Done, "Changed the packages to "+channel)
			continue
		}
		set(in)
		r.Done = append(r.Done, map[bool]string{true: "Changed", false: "Added"}[there]+" input "+in.Name)
	}
	for name := range old {
		n := len(r.Doc.Inputs)
		if r.Doc.Inputs = slices.DeleteFunc(r.Doc.Inputs, func(x model.Input) bool { return x.Name == name }); len(r.Doc.Inputs) < n {
			r.Done = append(r.Done, "Removed input "+name)
		}
	}
	tree, err := Generate(r.Doc)
	if err != nil {
		r.fail(0, "%v", err)
		return nil
	}
	again, _ := tree.Get("flake.nix")
	made, err := nx.ReadFile(again.Content)
	if err != nil {
		return fmt.Errorf("the generated code cannot be read: %w", err)
	}
	x, y := index(now.Set), index(made.Set)
	for _, a := range now.Set {
		p := nx.AttrPath(a.Path)
		b, ok := y[p]
		switch {
		case ok && nx.Same(a.Value, false) == nx.Same(b.Value, false):
			if nx.Same(a.Value, true) != nx.Same(b.Value, true) {
				r.lose(a.Line, "in the value of "+p)
			}
			r.lose(a.Line, a.Comment)
		case p == "outputs" && ok:
			r.fail(a.Line+nx.Differs(a.Source, b.Source), "nixplore writes the outputs, from the units of the flake")
		case ok:
			r.fail(a.Line, "nixplore would set %s to %s, which fits the version of nixpkgs", p, short(b.Source))
		default:
			r.fail(a.Line, "%s has no place in the settings", p)
		}
	}
	for _, b := range made.Set {
		if p := nx.AttrPath(b.Path); x[p].Path == nil {
			r.fail(0, "%s is missing, but the units of the flake need it", p)
		}
	}
	r.lose(1, now.Header)
	for _, l := range now.Loose {
		r.lose(l.Line, l.Text)
	}
	return nil
}
