package app

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"nixplore/internal/gen"
	"nixplore/internal/jobs"
	"nixplore/internal/model"
	"nixplore/internal/nix"
	"nixplore/internal/repo"
	"nixplore/internal/runner"
	"nixplore/internal/store"
	"nixplore/internal/vet"
)

func init() {
	register(Op{Name: "vet_flake", Title: "Look for mistakes", Group: "Checks", Use: "vet FLAKE", Idempotent: true,
		Description: "Finds mistakes in a second, without running Nix: unknown packages and options, wrong types, settings that do not work together, " +
			"missing passwords, open firewalls. Many findings come with a fix that edit_flake can apply."}, (*App).VetFlake)
	register(Op{Name: "fix_flake", Title: "Fix mistakes", Group: "Checks", Use: "fix FLAKE", Scope: store.WriteScope,
		Description: "Applies the first suggested fix of every error and warning that vet_flake finds. Can be undone with restore_flake."}, (*App).FixFlake)
	register(Op{Name: "check_flake", Title: "Validate, build or verify", Group: "Checks", Use: "check FLAKE", Scope: store.WriteScope, Open: true,
		Description: "Checks a flake with Nix, up to a level. vet: look for mistakes. code: generate and parse the code. lock: complete flake.lock. " +
			"eval: evaluate every unit completely, which finds almost all errors without building anything. build: build everything. " +
			"verify: also check the store paths, start systems in a virtual machine and rebuild packages. Unknown hashes of packages are filled in. Returns a job, see get_job."}, (*App).CheckFlake)
	register(Op{Name: "update_lock", Title: "Update the inputs", Group: "Checks", Use: "update FLAKE [INPUTS...]", Scope: store.BuildScope, Open: true,
		Description: "Moves nixpkgs and the other inputs to their latest commits by updating flake.lock. Returns a job."}, (*App).UpdateLock)
	register(Op{Name: "explain_error", Title: "Explain an error", Group: "Checks", Use: "explain [OUTPUT]", Idempotent: true,
		Description: "Says what an error message of Nix means and what to do about it."}, (*App).ExplainError)
}

// Level is how thoroughly a flake is checked. Every level includes the ones
// before it.
type Level string

// Levels.
const (
	LevelVet    Level = "vet"
	LevelCode   Level = "code"
	LevelLock   Level = "lock"
	LevelEval   Level = "eval"
	LevelBuild  Level = "build"
	LevelVerify Level = "verify"
)

// Levels in ascending order.
var Levels = []Level{LevelVet, LevelCode, LevelLock, LevelEval, LevelBuild, LevelVerify}

func levelNames() []any {
	out := make([]any, len(Levels))
	for i, l := range Levels {
		out[i] = string(l)
	}
	return out
}

func (l Level) includes(x Level) bool { return slices.Index(Levels, l) >= slices.Index(Levels, x) }

// VetResult lists what was found.
type VetResult struct {
	Flake    string        `json:"flake"`
	Rev      int           `json:"rev"`
	Errors   int           `json:"errors"`
	Fixed    []string      `json:"fixed,omitempty"`
	Findings []vet.Finding `json:"findings"`
	Index    string        `json:"index,omitempty" jsonschema:"set when packages and options could not be checked"`
}

// findings remembers what was found in the latest documents. Pages and edits
// ask for the same ones again and again.
type findings struct {
	sync.Mutex
	known map[[sha256.Size]byte][]vet.Finding
}

// Findings looks for mistakes in a document.
func (a *App) Findings(ctx context.Context, doc *model.Flake) []vet.Finding {
	text, err := json.Marshal(doc)
	stamp := a.Catalog.Stamp(ctx)
	if err != nil || stamp == "" {
		return vet.Run(ctx, a.Catalog, doc)
	}
	key := sha256.Sum256(append(text, stamp...))
	a.found.Lock()
	out, ok := a.found.known[key]
	a.found.Unlock()
	if !ok {
		out = vet.Run(ctx, a.Catalog, doc)
		if ctx.Err() != nil {
			return out // perhaps incomplete
		}
		a.found.Lock()
		if a.found.known == nil || len(a.found.known) >= 100 {
			a.found.known = map[[sha256.Size]byte][]vet.Finding{}
		}
		a.found.known[key] = out
		a.found.Unlock()
	}
	return slices.Clone(out)
}

func (a *App) vet(ctx context.Context, f *store.Flake) *VetResult {
	r := &VetResult{Flake: f.Ref(), Rev: f.Rev, Findings: append(a.Findings(ctx, f.Doc), sharedSecrets(ctx, f)...)}
	r.Errors = vet.Errors(r.Findings)
	if r.Findings == nil {
		r.Findings = []vet.Finding{}
	}
	if !a.Catalog.Has(ctx, "packages", vet.Release(f.Doc)) {
		r.Index = "Release " + vet.Release(f.Doc) + " is not in the search index, so the names of packages and options were not checked. Run: nixplore index sync"
	}
	return r
}

// VetFlake looks for mistakes.
func (a *App) VetFlake(ctx context.Context, in FlakeRef) (*VetResult, error) {
	f, err := a.Find(ctx, in.Flake)
	if err != nil {
		return nil, err
	}
	return a.vet(ctx, f), nil
}

// FixFlake applies the fixes that need no decision. It leaves everything alone
// that was not found before the first of them, so that it only does what the
// person could see.
func (a *App) FixFlake(ctx context.Context, in FlakeRef) (*VetResult, error) {
	f, err := a.own(ctx, in.Flake)
	if err != nil {
		return nil, err
	}
	next := f.Doc
	var fixed []string
	open := map[string]bool{}
	for _, x := range a.Findings(ctx, next) {
		open[x.Key()] = x.ClearFix() != nil
	}
	for {
		found := a.Findings(ctx, next)
		i := slices.IndexFunc(found, func(x vet.Finding) bool { return open[x.Key()] && x.ClearFix() != nil })
		if i < 0 {
			break
		}
		x := found[i]
		open[x.Key()] = false
		fix := x.ClearFix()
		if n, _, err := next.Apply(fix.Changes); err == nil {
			next = n
			fixed = append(fixed, strings.TrimSpace(x.Unit+" "+x.Where)+": "+fix.Title)
		}
	}
	if len(fixed) > 0 {
		if _, err := a.save(ctx, f, next, "Fixed: "+strings.Join(fixed, "; "), false); err != nil {
			return nil, err
		}
		if f, err = a.own(ctx, in.Flake); err != nil {
			return nil, err
		}
	}
	r := a.vet(ctx, f)
	r.Fixed = fixed
	return r, nil
}

// ErrorOutput is text to explain.
type ErrorOutput struct {
	Output string `json:"output" jsonschema:"what Nix printed"`
}

// ExplainError interprets the output of Nix.
func (a *App) ExplainError(_ context.Context, in ErrorOutput) (*nix.Explanation, error) {
	if x := nix.Explain(in.Output); x != nil {
		return x, nil
	}
	return nil, problem(Invalid, "there is no error message of Nix in this text")
}

// CheckRequest says what to check.
type CheckRequest struct {
	Flake   string   `json:"flake" jsonschema:"name of the flake"`
	Until   Level    `json:"until,omitempty" jsonschema:"level to check up to, eval by default"`
	Units   []string `json:"units,omitempty" jsonschema:"only these units, as kind/name; all by default"`
	Release string   `json:"release,omitempty" jsonschema:"check a release such as v3 instead of the current state"`
}

// CheckResult is the result of a check job.
type CheckResult struct {
	Flake   string             `json:"flake"`
	Release string             `json:"release,omitempty"`
	Level   Level              `json:"level"`
	Units   []store.UnitResult `json:"units"`
	Rev     int                `json:"rev"`
}

// CheckFlake starts a check.
func (a *App) CheckFlake(ctx context.Context, in CheckRequest) (*JobView, error) {
	f, err := a.own(ctx, in.Flake)
	if err != nil {
		return nil, err
	}
	p, err := a.pipeline(ctx, f, in.Until, in.Units)
	if err != nil {
		return nil, err
	}
	if in.Release != "" {
		r, err := a.release(ctx, f, in.Release)
		if err != nil {
			return nil, err
		}
		if err := p.useRelease(ctx, r); err != nil {
			return nil, err
		}
	}
	title := map[Level]string{LevelVet: "Look for mistakes", LevelCode: "Generate the code", LevelLock: "Lock the inputs", LevelEval: "Validate", LevelBuild: "Build", LevelVerify: "Verify"}[p.level]
	if len(in.Units) > 0 {
		title += " " + strings.Join(in.Units, ", ")
	}
	if p.release != nil {
		title += " " + p.release.Tag()
	}
	return a.start(ctx, jobs.Spec{Flake: f.ID, Builds: p.level.includes(LevelLock), Kind: "check", Title: title, Steps: p.steps()}, func(ctx context.Context, r *jobs.Run) (any, error) {
		defer p.close()
		err := p.do(ctx, r)
		if p.release != nil && err == nil && len(in.Units) == 0 && p.level.includes(Level(p.release.Level)) {
			a.Store.UpdateRelease(ctx, f.ID, p.release.Number, string(p.level), p.list())
		}
		res := &CheckResult{Flake: f.Ref(), Level: p.level, Units: p.list(), Rev: p.f.Rev}
		if p.release != nil {
			res.Release = p.release.Tag()
		}
		return res, err
	})
}

// pipeline checks a flake step by step in a folder of its own.
type pipeline struct {
	a       *App
	f       *store.Flake
	level   Level
	units   []*model.Unit
	images  map[string]string // formats of units that should be built as an image
	attrs   map[string]string // outputs of units that should be built as something else
	release *store.Release    // set when the files come from a release and cannot change
	files   gen.Tree          // of the release
	dir     string
	secrets string          // folder for files that must not end up in the Nix store
	machine *runner.Machine // runs Nix, when that is not this machine
	rented  bool            // the target only knows the key that nixplore made for the account
	// platform is what shells and packages are built for, by default the one
	// of this machine.
	platform string

	mu      sync.Mutex
	results map[string]*store.UnitResult
}

func (a *App) pipeline(ctx context.Context, f *store.Flake, level Level, refs []string) (*pipeline, error) {
	if level == "" {
		level = LevelEval
	}
	if !slices.Contains(Levels, level) {
		return nil, problem(Invalid, "unknown level %q, expected vet, code, lock, eval, build or verify", level)
	}
	if level.includes(LevelLock) {
		if err := ActorFrom(ctx).require(store.BuildScope); err != nil {
			return nil, err
		}
		if !a.canNix() {
			return nil, nix.ErrMissing
		}
	}
	p := &pipeline{a: a, f: f, level: level, results: map[string]*store.UnitResult{}, images: map[string]string{}, attrs: map[string]string{}}
	for _, r := range refs {
		u, err := f.Doc.Find(r)
		if err != nil {
			return nil, problem(NotFound, "%s", err.Error())
		}
		if !slices.Contains(p.units, u) {
			p.units = append(p.units, u)
		}
	}
	if len(refs) == 0 {
		p.units = f.Doc.Units
	}
	return p, nil
}

func (p *pipeline) useRelease(ctx context.Context, r store.Release) error {
	files, err := p.a.releaseFiles(ctx, p.f, r)
	if err != nil {
		return err
	}
	doc, err := p.a.released(ctx, p.f, r)
	if err != nil {
		return err
	}
	units := []*model.Unit{}
	for _, u := range p.units {
		if x := doc.Unit(u.Kind, u.Name); x != nil {
			units = append(units, x)
		} else {
			return problem(NotFound, "%s has no unit %s", r.Tag(), u.Ref())
		}
	}
	p.release, p.files, p.units = &r, files, units
	f := *p.f
	f.Doc = doc
	if l, ok := files.Get("flake.lock"); ok {
		f.Lock = l.Content
	}
	p.f = &f
	return nil
}

// hidden units have no output of their own.
func (p *pipeline) hidden(u *model.Unit) bool {
	return u.Kind == model.Home && slices.ContainsFunc(p.f.Doc.Units, func(x *model.Unit) bool { return slices.Contains(x.Homes, u.Name) })
}

func unknownHash(u *model.Unit) bool {
	k := u.Package
	if u.Kind != model.Package || k == nil || k.Builder == "script" || k.Source.Type == "local" || k.Source.Type == "" {
		return false
	}
	needsDeps := slices.Contains([]string{"go", "rust", "node"}, k.Builder) && !k.NoDeps
	return k.Source.Hash == "" || needsDeps && k.DepsHash == ""
}

func (p *pipeline) steps() []store.Step {
	steps := []store.Step{{ID: "vet", Title: "Look for mistakes"}}
	if p.remote() {
		steps = append(steps, store.Step{ID: "machine", Title: "Get " + p.a.Builds.Title()})
	}
	if p.level.includes(LevelCode) {
		steps = append(steps, store.Step{ID: "code", Title: "Generate the code"})
	}
	if p.level.includes(LevelLock) {
		steps = append(steps, store.Step{ID: "lock", Title: "Lock the inputs"})
		for _, u := range p.unhashed() {
			steps = append(steps, store.Step{ID: "hash:" + u.Ref(), Title: "Find the hashes of " + u.Name})
		}
	}
	for _, l := range []struct {
		level     Level
		id, title string
	}{{LevelEval, "eval:", "Evaluate "}, {LevelBuild, "build:", "Build "}, {LevelVerify, "verify:", "Verify "}} {
		if !p.level.includes(l.level) {
			continue
		}
		for _, u := range p.units {
			if p.hidden(u) || l.level != LevelEval && gen.BuildAttr(p.f.Doc, u) == "" {
				continue
			}
			title := l.title + u.Ref()
			if f := p.images[u.Ref()]; f != "" {
				title += " as " + f
			}
			steps = append(steps, store.Step{ID: l.id + u.Ref(), Title: title})
		}
	}
	return steps
}

func (p *pipeline) close() {
	if p.machine != nil {
		p.machine.Close()
	}
	for _, d := range []string{p.dir, p.secrets} {
		if d != "" {
			os.RemoveAll(d)
		}
	}
}

func (p *pipeline) list() []store.UnitResult {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := []store.UnitResult{}
	for _, u := range p.units {
		if r := p.results[u.Ref()]; r != nil {
			out = append(out, *r)
		}
	}
	return out
}

func (p *pipeline) set(u *model.Unit, change func(*store.UnitResult)) {
	p.mu.Lock()
	defer p.mu.Unlock()
	r := p.results[u.Ref()]
	if r == nil {
		r = &store.UnitResult{Unit: u.Ref()}
		p.results[u.Ref()] = r
	}
	change(r)
}

// folder makes a temporary folder next to the data.
func (p *pipeline) folder() (string, error) {
	base := filepath.Join(p.a.Dir, "work")
	if err := os.MkdirAll(base, 0o700); err != nil {
		return "", err
	}
	return os.MkdirTemp(base, "")
}

// workspace writes the files of the flake to a fresh folder.
func (p *pipeline) workspace(ctx context.Context, tree gen.Tree) error {
	if p.dir == "" {
		var err error
		if p.dir, err = p.folder(); err != nil {
			return err
		}
	}
	if err := WriteTree(p.dir, tree); err != nil {
		return err
	}
	return p.push(ctx, p.dir)
}

// WriteTree writes files below a folder.
func WriteTree(dir string, tree gen.Tree) error {
	for _, f := range tree {
		path := filepath.Join(dir, filepath.FromSlash(f.Path))
		if !strings.HasPrefix(path, filepath.Clean(dir)+string(filepath.Separator)) {
			return problem(Invalid, "%q is not a path inside the flake", f.Path)
		}
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return err
		}
		mode := os.FileMode(0o644)
		if f.Executable {
			mode = 0o755
		}
		if err := os.WriteFile(path, []byte(f.Content), mode); err != nil {
			return err
		}
		if err := os.Chmod(path, mode); err != nil {
			return err
		}
	}
	return nil
}

// do runs all steps. It continues with other units when one fails, so that a
// single run reports everything.
func (p *pipeline) do(ctx context.Context, r *jobs.Run) error {
	found := 0
	err := r.Do(ctx, "vet", func(log func(string)) (string, error) {
		v := p.a.vet(ctx, p.f)
		for _, x := range v.Findings {
			log(fmt.Sprintf("%s: %s", x.Severity, strings.TrimPrefix(x.Unit+": "+x.Message, ": ")))
			for _, f := range x.Fixes {
				log("  fix: " + f.Title)
			}
		}
		if v.Index != "" {
			log(v.Index)
		}
		found = v.Errors
		note := plural(v.Errors, "error")
		if n := len(v.Findings) - v.Errors; n > 0 {
			note += ", " + plural(n, "remark")
		}
		// Without an evaluation this is the last word.
		if found > 0 && !p.level.includes(LevelEval) {
			return note, &Problem{Code: Rejected, Message: "The flake has " + plural(found, "error") + ". Fix them first, or let Nix check the flake."}
		}
		return note, nil
	})
	if err != nil || p.level == LevelVet {
		return err
	}
	if err := p.start(ctx, r); err != nil {
		return err
	}
	if err := r.Do(ctx, "code", func(log func(string)) (string, error) { return p.code(ctx, log) }); err != nil {
		return err
	}
	if p.level == LevelCode {
		return nil
	}
	if err := r.Do(ctx, "lock", func(log func(string)) (string, error) { return p.lock(ctx, log, nil) }); err != nil {
		return err
	}
	var failed error
	broken := map[string]bool{}
	for _, u := range p.unhashed() {
		if err := r.Do(ctx, "hash:"+u.Ref(), func(log func(string)) (string, error) { return p.hashes(ctx, u.Name, log) }); err != nil {
			failed = first(failed, u, err)
			broken[u.Ref()] = true
		}
	}
	if !p.level.includes(LevelEval) {
		return failed
	}
	failed = p.each(ctx, evaluations(), broken, failed, func(u *model.Unit) error {
		return r.Do(ctx, "eval:"+u.Ref(), func(log func(string)) (string, error) { return p.eval(ctx, u, log) })
	})
	if failed != nil || !p.level.includes(LevelBuild) {
		return failed
	}
	platforms := p.nix().Platforms(ctx)
	builds := func(id string, work func(context.Context, *model.Unit, func(string)) (string, error)) func(*model.Unit) error {
		return func(u *model.Unit) error {
			if gen.BuildAttr(p.f.Doc, u) == "" {
				return nil
			}
			if s := gen.System(p.f.Doc, u); !platforms[s] {
				r.Set(id+u.Ref(), store.Skipped, "no machine here can build for "+s)
				if len(p.units) == 1 {
					return problem(Unavailable, "no machine here can build for %s", s)
				}
				return nil
			}
			return r.Do(ctx, id+u.Ref(), func(log func(string)) (string, error) { return work(ctx, u, log) })
		}
	}
	if failed = p.each(ctx, 1, broken, nil, builds("build:", p.build)); failed != nil || !p.level.includes(LevelVerify) {
		return failed
	}
	return p.each(ctx, 1, broken, nil, builds("verify:", p.verify))
}

// each works on units in parallel and returns the first error.
func (p *pipeline) each(ctx context.Context, parallel int, broken map[string]bool, failed error, work func(*model.Unit) error) error {
	var wg sync.WaitGroup
	var mu sync.Mutex
	slots := make(chan struct{}, parallel)
	for _, u := range p.units {
		if p.hidden(u) || broken[u.Ref()] {
			continue
		}
		slots <- struct{}{}
		if ctx.Err() != nil {
			<-slots
			break
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() { <-slots }()
			if err := work(u); err != nil {
				mu.Lock()
				defer mu.Unlock()
				failed = first(failed, u, err)
			}
		}()
	}
	wg.Wait()
	if ctx.Err() != nil {
		return context.Cause(ctx)
	}
	return failed
}

// first keeps the first error and notes which unit it belongs to.
func first(old error, u *model.Unit, err error) error {
	if old != nil {
		return old
	}
	d := Describe(err)
	d.Unit = u.Ref()
	return d
}

func plural(n int, word string) string {
	switch n {
	case 0:
		return "no " + word + "s"
	case 1:
		return "1 " + word
	}
	return fmt.Sprintf("%d %ss", n, word)
}

func (p *pipeline) code(ctx context.Context, log func(string)) (string, error) {
	tree := p.files
	if p.release == nil {
		var err error
		if tree, err = p.a.draft(p.f); err != nil {
			return "", err
		}
	}
	if err := p.workspace(ctx, tree); err != nil {
		return "", err
	}
	var files []string
	for _, f := range tree {
		if strings.HasSuffix(f.Path, ".nix") {
			files = append(files, f.Path)
		}
		log(f.Path)
	}
	note := plural(len(tree), "file")
	if p.a.Builds != nil && p.machine == nil || ActorFrom(ctx).require(store.BuildScope) != nil {
		return note, nil
	}
	if !p.nix().Available() {
		return note + ", not parsed because Nix is not installed", nil
	}
	_, err := p.nix().Run(ctx, nix.Command{Name: "nix-instantiate", Args: append([]string{"--parse", "--quiet", "--"}, prefixed("./", files)...), Dir: p.dir})
	return note, err
}

func prefixed(prefix string, list []string) []string {
	out := make([]string, len(list))
	for i, s := range list {
		out[i] = prefix + s
	}
	return out
}

// lock completes flake.lock, or updates inputs, and keeps the result. An empty
// list that is not nil updates all of them.
func (p *pipeline) lock(ctx context.Context, log func(string), update []string) (string, error) {
	pins, rest, err := p.pins(ctx, update)
	if err != nil {
		return "", err
	}
	if update == nil || len(pins) > 0 {
		if err := p.nix().Lock(ctx, p.dir, pins, log); err != nil {
			return "", err
		}
	}
	if len(rest) > 0 {
		if err := p.nix().Update(ctx, p.dir, rest, log); err != nil {
			return "", err
		}
	}
	if err := p.pull(ctx, filepath.Join(p.dir, "flake.lock")); err != nil {
		return "", err
	}
	data, err := os.ReadFile(filepath.Join(p.dir, "flake.lock"))
	if errors.Is(err, os.ErrNotExist) {
		return "no inputs", nil
	}
	if err != nil {
		return "", err
	}
	before, after := lockNodes(p.f.Lock), lockNodes(string(data))
	var changed []string
	for _, n := range slices.Sorted(maps.Keys(after)) {
		if before[n] != after[n] {
			changed = append(changed, n)
		}
	}
	if string(data) == p.f.Lock {
		return "nothing new", nil
	}
	p.f.Lock = string(data)
	if p.release == nil {
		if err := p.a.Store.SetLock(ctx, p.f.ID, p.f.Lock); err != nil {
			return "", err
		}
	}
	if len(changed) == 0 {
		return "nothing new", nil
	}
	return strings.Join(changed, ", "), nil
}

// pins finds the commits for the inputs that Nix would otherwise look up at
// GitHub, which answers only a few questions an hour. Without an update these
// are the inputs that flake.lock does not have yet. Rest are the inputs to
// update that Nix has to look up.
func (p *pipeline) pins(ctx context.Context, update []string) (pins map[string]string, rest []string, err error) {
	inputs, err := gen.Inputs(p.f.Doc)
	if err != nil {
		return nil, nil, err
	}
	locked := lockSources(p.f.Lock)
	refs := map[string]string{}
	for _, in := range inputs {
		if update == nil {
			hub, ok := repo.ParseHub(in.URL)
			if old, have := locked[in.Name]; !ok || have && old.Same(hub) {
				continue
			}
		} else if len(update) > 0 && !slices.Contains(update, in.Name) {
			continue
		} else {
			rest = append(rest, in.Name)
		}
		refs[in.Name] = in.URL
	}
	for _, name := range update { // Nix explains what is wrong with a name
		if !slices.Contains(rest, name) {
			rest = append(rest, name)
		}
	}
	if !p.nix().Available() {
		return nil, rest, nil
	}
	pins = p.a.Pins.All(ctx, refs)
	return pins, slices.DeleteFunc(rest, func(name string) bool { return pins[name] != "" }), nil
}

// hashes lets Nix calculate the unknown hashes of a package and saves them.
// Only the sources are downloaded, nothing is compiled.
func (p *pipeline) hashes(ctx context.Context, name string, log func(string)) (string, error) {
	var found []string
	for range 4 {
		u := p.f.Doc.Unit(model.Package, name)
		if u == nil || p.f.Doc.OwnCode(u) != nil || !unknownHash(u) {
			break
		}
		set := "packages." + p.system(ctx, u) + "." + u.Name
		attr, field := set+".src", "source"
		if u.Package.Source.Hash != "" {
			field = "deps_hash"
			attr = set + "." + map[string]string{"go": "goModules", "rust": "cargoDeps", "node": "npmDeps"}[u.Package.Builder]
		}
		_, err := p.nix().Build(ctx, p.dir, []string{attr}, log)
		var e *nix.Error
		if err == nil {
			return "", problem(Failed, "Nix accepted the unknown hash of %s", attr)
		}
		if !errors.As(err, &e) {
			return "", err
		}
		x := nix.Explain(e.Output)
		if x == nil || x.Got == "" {
			return "", err
		}
		patch := `{"package":{"source":{"hash":"` + x.Got + `"}}}`
		what := "source code"
		if field == "deps_hash" {
			patch, what = `{"package":{"deps_hash":"`+x.Got+`"}}`, "dependencies"
		}
		if err := p.change(ctx, model.Change{Do: "patch_unit", Unit: u.Ref(), Patch: []byte(patch)}, "Added the hash of the "+what+" of "+u.Name); err != nil {
			return "", err
		}
		found = append(found, x.Got)
	}
	if u := p.f.Doc.Unit(model.Package, name); u != nil && p.f.Doc.OwnCode(u) == nil && unknownHash(u) {
		return "", problem(Failed, "the hashes of %s keep changing: %s", name, strings.Join(found, ", "))
	}
	return strings.Join(found, ", "), nil
}

// change edits the stored flake and the copy that is being checked.
func (p *pipeline) change(ctx context.Context, c model.Change, summary string) error {
	stored, err := p.a.Store.FlakeByID(ctx, p.f.ID)
	if err != nil {
		return err
	}
	next, _, err := stored.Doc.Apply([]model.Change{c})
	if err != nil {
		return err
	}
	saved, err := p.a.Store.SaveFlake(ctx, stored.ID, stored.Rev, next, summary)
	if err != nil {
		return err
	}
	mine, _, err := p.f.Doc.Apply([]model.Change{c})
	if err != nil {
		return err
	}
	f := *p.f
	f.Doc = mine
	if stored.Rev == f.Rev {
		f.Rev = saved.Rev
	}
	p.f = &f
	for i, u := range p.units { // they belonged to the old document
		p.units[i] = mine.Unit(u.Kind, u.Name)
	}
	tree, err := p.a.draft(p.f)
	if err != nil {
		return err
	}
	return p.workspace(ctx, tree)
}

// unhashed lists packages with unknown hashes that the checked units are or
// contain.
func (p *pipeline) unhashed() []*model.Unit {
	var out []*model.Unit
	if p.release != nil {
		return nil // cannot change any more
	}
	for _, k := range p.f.Doc.Units {
		used := slices.Contains(p.units, k) || slices.ContainsFunc(p.units, func(u *model.Unit) bool {
			data, _ := json.Marshal(u)
			return strings.Contains(string(data), "self#"+k.Name) || strings.Contains(string(data), "."+k.Name)
		})
		if used && p.f.Doc.OwnCode(k) == nil && unknownHash(k) {
			out = append(out, k)
		}
	}
	return out
}

// system prefers the platform of this machine for shells and packages.
func (p *pipeline) system(ctx context.Context, u *model.Unit) string {
	here := p.platform
	if here == "" {
		here = p.nix().System(ctx)
	}
	if u.System == "" && (u.Kind == model.Package || u.Kind == model.Shell) && (len(p.f.Doc.Systems) == 0 || slices.Contains(p.f.Doc.Systems, here)) && slices.Contains(model.Systems, here) {
		return here
	}
	return gen.System(p.f.Doc, u)
}

// attr is the flake output that is built for a unit.
func (p *pipeline) attr(ctx context.Context, u *model.Unit) string {
	if a := p.attrs[u.Ref()]; a != "" {
		return a
	}
	if f := p.images[u.Ref()]; f != "" {
		return gen.ImageAttr(p.f.Doc, u, f)
	}
	if u.Kind == model.Package || u.Kind == model.Shell {
		return gen.OutputAttr(u) + "." + p.system(ctx, u) + "." + quoteAttr(u.Name)
	}
	return gen.BuildAttr(p.f.Doc, u)
}

func (p *pipeline) eval(ctx context.Context, u *model.Unit, log func(string)) (string, error) {
	started := time.Now()
	var output strings.Builder
	both := func(l string) { log(l); output.WriteString(l + "\n") }
	drv := ""
	var err error
	if u.Kind == model.Module {
		err = p.evalModule(ctx, u, both)
	} else {
		drv, err = p.nix().Drv(ctx, p.dir, p.attr(ctx, u), both)
	}
	if err != nil {
		return "", err
	}
	warnings := nix.Warnings(output.String())
	p.set(u, func(r *store.UnitResult) {
		r.Drv, r.Warnings, r.Seconds = drv, warnings, time.Since(started).Seconds()
	})
	if len(warnings) > 0 {
		return plural(len(warnings), "warning"), nil
	}
	return "", nil
}

// evalModule evaluates a module on its own, in an otherwise empty system.
func (p *pipeline) evalModule(ctx context.Context, u *model.Unit, log func(string)) error {
	set := "{ }"
	if e := u.Module.Enable; e != "" {
		set = "{ " + strings.TrimSuffix(e, ".enable") + ".enable = true; }"
	}
	module := "(flake." + gen.OutputAttr(u) + ")"
	args := "specialArgs.inputs = flake.inputs // { self = flake; };"
	var expr string
	switch u.Module.Target {
	case model.NixOS:
		expr = `(flake.inputs.nixpkgs.lib.nixosSystem { ` + args + ` modules = [ ` + module + ` ` + set + ` { boot.isContainer = true; nixpkgs.hostPlatform = "x86_64-linux"; system.stateVersion = flake.inputs.nixpkgs.lib.trivial.release; } ]; }).config.system.build.toplevel.drvPath`
	case model.Home:
		expr = `((input "home-manager").lib.homeManagerConfiguration { pkgs = flake.inputs.nixpkgs.legacyPackages.x86_64-linux; extraSpecialArgs.inputs = flake.inputs // { self = flake; }; modules = [ ` + module + ` ` + set + ` { home = { username = "x"; homeDirectory = "/home/x"; stateVersion = flake.inputs.nixpkgs.lib.trivial.release; }; } ]; }).activationPackage.drvPath`
	case model.Darwin:
		expr = `((input "nix-darwin").lib.darwinSystem { ` + args + ` modules = [ ` + module + ` ` + set + ` { nixpkgs.hostPlatform = "aarch64-darwin"; system.stateVersion = 6; } ]; }).config.system.build.toplevel.drvPath`
	default:
		expr = `((input "system-manager").lib.makeSystemConfig { ` + args + ` modules = [ ` + module + ` ` + set + ` { nixpkgs.hostPlatform = "x86_64-linux"; } ]; }).drvPath`
	}
	missing := inputURL(p.f.Doc, map[model.Kind]string{model.Home: "home-manager", model.Darwin: "nix-darwin", model.SystemManager: "system-manager"}[u.Module.Target])
	if u.Module.Target != model.NixOS {
		missing = cmp.Or(p.a.Pins.Pin(ctx, missing), missing)
	}
	expr = `let flake = builtins.getFlake "path:` + p.dir + `"; input = name: flake.inputs.${name} or (builtins.getFlake "` + missing + `"); in ` + expr
	_, err := p.nix().Run(ctx, nix.Command{Args: []string{"eval", "--impure", "--raw", "--expr", expr}, Log: log})
	return err
}

func (p *pipeline) build(ctx context.Context, u *model.Unit, log func(string)) (string, error) {
	attr := p.attr(ctx, u)
	if plan, err := p.nix().DryRun(ctx, p.dir, []string{attr}); err == nil && !plan.Unnecessary {
		log(fmt.Sprintf("%s to build, %s to download (%.0f MiB)", plural(len(plan.Build), "derivation"), plural(plan.Fetch, "path"), plan.DownloadMiB))
	}
	started := time.Now()
	format := p.images[u.Ref()]
	if p.attrs[u.Ref()] != "" {
		format = "vm"
	}
	link := p.a.resultLink(p.f, u, format)
	if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
		return "", err
	}
	there := link
	if p.machine != nil {
		there = p.dir + "-result"
	}
	// The link keeps the result from being collected as garbage.
	out, err := p.nix().BuildLink(ctx, p.dir, attr, there, log)
	if err != nil {
		return "", err
	}
	if p.machine != nil && p.images[u.Ref()] != "" {
		if err := p.fetch(ctx, out, link, log); err != nil {
			return "", err
		}
	}
	size, _ := p.nix().ClosureSize(ctx, out)
	mib := float64(size) / (1 << 20)
	p.set(u, func(r *store.UnitResult) { r.Out, r.SizeMiB, r.Seconds = out, mib, time.Since(started).Seconds() })
	log(out)
	return fmt.Sprintf("%.0f MiB", mib), nil
}

// resultLink is where the result of a build is kept.
func (a *App) resultLink(f *store.Flake, u *model.Unit, format string) string {
	return filepath.Join(a.resultDir(f), resultName(u.Ref(), format))
}

func resultName(unit, format string) string {
	name := strings.ReplaceAll(unit, "/", "-")
	if format != "" {
		name += "-" + format
	}
	return name
}

func (a *App) resultDir(f *store.Flake) string {
	return filepath.Join(a.Dir, "results", fmt.Sprint(f.ID))
}

// LockRequest says what to update.
type LockRequest struct {
	Flake  string   `json:"flake" jsonschema:"name of the flake"`
	Inputs []string `json:"inputs,omitempty" jsonschema:"only these inputs; all by default"`
	Until  Level    `json:"until,omitempty" jsonschema:"check the flake with the new inputs up to this level; eval by default"`
}

// UpdateLock updates flake.lock. The old one stays when the flake does not
// evaluate with the new inputs.
func (a *App) UpdateLock(ctx context.Context, in LockRequest) (*JobView, error) {
	f, err := a.own(ctx, in.Flake)
	if err != nil {
		return nil, err
	}
	if in.Until == "" || !in.Until.includes(LevelLock) {
		in.Until = LevelEval
	}
	p, err := a.pipeline(ctx, f, in.Until, nil)
	if err != nil {
		return nil, err
	}
	steps := p.steps()
	at := slices.IndexFunc(steps, func(s store.Step) bool { return s.ID == "machine" }) // it has to come first
	first := []store.Step{}
	if at >= 0 {
		first = append(first, steps[at])
		steps = slices.Delete(steps, at, at+1)
	}
	steps = append(append(first, store.Step{ID: "update", Title: "Update the inputs"}), steps...)
	return a.start(ctx, jobs.Spec{Flake: f.ID, Builds: true, Kind: "update", Title: "Update " + strings.Join(append([]string{"inputs"}, in.Inputs...), " "), Steps: steps}, func(ctx context.Context, r *jobs.Run) (any, error) {
		defer p.close()
		old := f.Lock
		if err := p.start(ctx, r); err != nil {
			return nil, err
		}
		err := r.Do(ctx, "update", func(log func(string)) (string, error) {
			tree, err := p.a.draft(p.f)
			if err == nil {
				err = p.workspace(ctx, tree)
			}
			if err != nil {
				return "", err
			}
			return p.lock(ctx, log, append([]string{}, in.Inputs...))
		})
		if err == nil {
			err = p.do(ctx, r)
		}
		if err != nil && p.f.Lock != old && old != "" {
			r.Logf("update", "The update was taken back because the flake does not work with it.")
			a.Store.SetLock(context.WithoutCancel(ctx), f.ID, old)
		}
		return &CheckResult{Flake: f.Ref(), Level: p.level, Units: p.list(), Rev: p.f.Rev}, err
	})
}
