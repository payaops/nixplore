package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"nixplore/internal/gen"
	"nixplore/internal/known"
	"nixplore/internal/model"
	"nixplore/internal/repo"
	"nixplore/internal/secret"
	"nixplore/internal/store"
	"nixplore/internal/vet"
)

func init() {
	register(Op{Name: "list_flakes", Title: "List flakes", Group: "Flakes", Use: "list", Idempotent: true,
		Description: "Lists your flakes, or the public flakes of everybody."}, (*App).ListFlakes)
	register(Op{Name: "create_flake", Title: "Create a flake", Group: "Flakes", Use: "create NAME", Scope: store.WriteScope,
		Description: "Creates an empty flake, or one with the given units. To start from a recipe use run_wizard with create instead."}, (*App).CreateFlake)
	register(Op{Name: "get_flake", Title: "Show a flake", Group: "Flakes", Use: "show FLAKE", Idempotent: true,
		Description: "Shows the units of a flake with all settings, the commands that use them, and the addresses others can fetch it from."}, (*App).GetFlake)
	register(Op{Name: "edit_flake", Title: "Edit a flake", Group: "Flakes", Use: "edit FLAKE", Scope: store.WriteScope,
		Description: "Applies a list of changes at once: options, packages, imports, files, units and inputs. Either all changes are made or none. " +
			"The result lists the problems the changes cause. Every edit can be undone with restore_flake."}, (*App).EditFlake)
	register(Op{Name: "delete_flake", Title: "Delete a flake", Group: "Flakes", Use: "delete FLAKE", Scope: store.WriteScope, Destructive: true,
		Description: "Deletes a flake with its history and all releases. Machines that use it keep running, but cannot update any more."}, (*App).DeleteFlake)
	register(Op{Name: "fork_flake", Title: "Copy a flake", Group: "Flakes", Use: "fork FLAKE [NAME]", Scope: store.WriteScope,
		Description: "Copies a flake of yours or of somebody else to your account."}, (*App).ForkFlake)
	register(Op{Name: "import_flake", Title: "Import a flake", Group: "Flakes", Use: "import [ADDRESS]", Scope: store.WriteScope, Open: true,
		Description: "Imports a repository made by nixplore, or wraps an existing configuration.nix, home.nix or flake-parts-free set of modules into a flake. " +
			"Give the address of a git repository, or the files themselves."}, (*App).ImportFlake)
	register(Op{Name: "get_files", Title: "Show the generated code", Group: "Flakes", Use: "code FLAKE [PATH]", Idempotent: true,
		Description: "Returns the Nix code of a flake, as it is now or as it was released."}, (*App).GetFiles)
	register(Op{Name: "list_history", Title: "Show the history", Group: "Flakes", Use: "history FLAKE", Idempotent: true,
		Description: "Lists the changes of a flake, the latest first."}, (*App).ListHistory)
	register(Op{Name: "restore_flake", Title: "Go back to an earlier version", Group: "Flakes", Use: "restore FLAKE REV", Scope: store.WriteScope,
		Description: "Makes an earlier version from the history the current one. The restored version is a new change, so this can be undone too."}, (*App).RestoreFlake)
	register(Op{Name: "share_flake", Title: "Share a flake", Group: "Sharing", Use: "share FLAKE VISIBILITY", Scope: store.WriteScope, Idempotent: true,
		Description: "Makes a flake public, reachable by a secret link, or private. Returns the addresses for git, Nix and the browser. Others see the latest release, not unfinished changes."}, (*App).ShareFlake)
}

// FlakeRef names a flake.
type FlakeRef struct {
	Flake string `json:"flake" jsonschema:"name of one of your flakes, or owner/name"`
}

// FlakeSummary is an entry of a list of flakes.
type FlakeSummary struct {
	Flake       string           `json:"flake"`
	Description string           `json:"description,omitempty"`
	Channel     string           `json:"channel,omitempty"`
	Tags        []string         `json:"tags,omitempty"`
	Units       []string         `json:"units,omitempty"`
	Visibility  store.Visibility `json:"visibility"`
	Release     int              `json:"release,omitempty" jsonschema:"number of the latest release"`
	ForkedFrom  string           `json:"forked_from,omitempty"`
	Updated     time.Time        `json:"updated"`
}

func summarize(f *store.Flake) FlakeSummary {
	return FlakeSummary{Flake: f.Ref(), Description: f.Doc.Description, Channel: f.Doc.Channel, Tags: f.Doc.Tags, Units: f.Doc.Refs(),
		Visibility: f.Visibility, Release: f.Releases, ForkedFrom: f.ForkedFrom, Updated: f.Updated}
}

// Find returns a flake the actor may see. Others get the released version of
// a flake, unfinished changes are only visible to its owner.
func (a *App) Find(ctx context.Context, ref string) (*store.Flake, error) {
	x := ActorFrom(ctx)
	ref = strings.Trim(strings.TrimSpace(ref), "/")
	owner, name, ok := strings.Cut(ref, "/")
	if !ok {
		if x.User == nil {
			return nil, problem(Invalid, "name the flake as owner/name")
		}
		owner, name = x.User.Name, ref
	}
	var f *store.Flake
	var err error
	secretLink := owner == "s"
	if secretLink {
		f, err = a.Store.FlakeByKey(ctx, name)
	} else {
		f, err = a.Store.Flake(ctx, owner, name)
	}
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return nil, err
	}
	mine := f != nil && x.owns(f)
	if err != nil || !mine && !secretLink && f.Visibility != store.Public {
		msg := fmt.Sprintf("there is no flake %q", ref)
		if x.User != nil {
			if l, _, err := a.Store.Flakes(ctx, store.FlakeFilter{Owner: x.User.ID, All: true, Limit: 20}); err == nil && len(l) > 0 {
				names := make([]string, len(l))
				for i, f := range l {
					names[i] = f.Doc.Name
				}
				msg += "; you have: " + strings.Join(names, ", ")
			}
		}
		return nil, problem(NotFound, "%s", msg)
	}
	if !mine {
		if f.Releases == 0 {
			return nil, problem(NotFound, "%s has no release yet. Others can see it after its owner has created the first one", ref)
		}
		if err := a.asReleased(ctx, f); err != nil {
			return nil, err
		}
	}
	return f, nil
}

// asReleased replaces what is being worked on by the latest release.
func (a *App) asReleased(ctx context.Context, f *store.Flake) error {
	if f.Rev == f.ReleaseRev {
		return nil
	}
	r, err := a.Store.Release(ctx, f.ID, 0)
	if err != nil {
		return err
	}
	f.Doc, err = a.released(ctx, f, r)
	return err
}

// published prepares public flakes for a list that others see.
func (a *App) published(ctx context.Context, l []*store.Flake) ([]FlakeSummary, error) {
	out := []FlakeSummary{}
	for _, f := range l {
		if !ActorFrom(ctx).owns(f) {
			if err := a.asReleased(ctx, f); err != nil {
				return nil, err
			}
		}
		out = append(out, summarize(f))
	}
	return out, nil
}

func (x Actor) owns(f *store.Flake) bool { return x.User != nil && x.User.ID == f.OwnerID }

// CanEdit reports whether the actor may change a flake.
func (x Actor) CanEdit(f *store.Flake) bool { return x.owns(f) && x.Allowed(store.WriteScope) }

// own returns a flake the actor may change.
func (a *App) own(ctx context.Context, ref string) (*store.Flake, error) {
	f, err := a.Find(ctx, ref)
	if err != nil {
		return nil, err
	}
	if !ActorFrom(ctx).owns(f) {
		return nil, problem(Forbidden, "%s belongs to %s; copy it with fork_flake to change it", f.Ref(), f.Owner)
	}
	return f, nil
}

// ListRequest selects flakes.
type ListRequest struct {
	Public bool       `json:"public,omitempty" jsonschema:"list the public flakes of everybody instead of your own"`
	Query  string     `json:"query,omitempty" jsonschema:"words in the name, description, tags or units"`
	Tag    string     `json:"tag,omitempty" jsonschema:"only flakes with this category"`
	Kind   model.Kind `json:"kind,omitempty" jsonschema:"only flakes with a unit of this kind"`
	Limit  int        `json:"limit,omitempty" jsonschema:"at most this many results, 50 by default"`
	Offset int        `json:"offset,omitempty"`
}

// FlakeList is a page of flakes.
type FlakeList struct {
	Total  int            `json:"total"`
	Flakes []FlakeSummary `json:"flakes"`
}

// ListFlakes lists flakes.
func (a *App) ListFlakes(ctx context.Context, in ListRequest) (FlakeList, error) {
	x := ActorFrom(ctx)
	q := store.FlakeFilter{Query: in.Query, Tag: in.Tag, Kind: in.Kind, Limit: min(in.Limit, 200), Offset: in.Offset}
	if !in.Public {
		if x.User == nil {
			return FlakeList{}, problem(Unauthorized, "log in to see your flakes, or list the public ones")
		}
		q.Owner, q.All = x.User.ID, true
	}
	l, n, err := a.Store.Flakes(ctx, q)
	if err != nil {
		return FlakeList{Flakes: []FlakeSummary{}}, err
	}
	out := FlakeList{Total: n}
	out.Flakes, err = a.published(ctx, l)
	return out, err
}

// CreateRequest describes a new flake.
type CreateRequest struct {
	Name        string        `json:"name" jsonschema:"lowercase letters, digits, dots, dashes and underscores"`
	Description string        `json:"description,omitempty" jsonschema:"one line"`
	Channel     string        `json:"channel,omitempty" jsonschema:"nixpkgs branch; the current stable release by default"`
	AllowUnfree bool          `json:"allow_unfree,omitempty" jsonschema:"permit packages with a non-free license"`
	Tags        []string      `json:"tags,omitempty" jsonschema:"categories to find it by when it is public, see list_categories"`
	Units       []*model.Unit `json:"units,omitempty" jsonschema:"units to start with"`
}

// CreateFlake creates a flake.
func (a *App) CreateFlake(ctx context.Context, in CreateRequest) (*FlakeView, error) {
	doc := &model.Flake{Name: in.Name, Description: in.Description, Channel: in.Channel, AllowUnfree: in.AllowUnfree, Tags: in.Tags, Units: in.Units}
	f, err := a.create(ctx, doc, "", "", "Created")
	if err != nil {
		return nil, err
	}
	return a.view(ctx, f), nil
}

func (a *App) create(ctx context.Context, doc *model.Flake, lock, from, summary string) (*store.Flake, error) {
	x := ActorFrom(ctx)
	if x.User == nil {
		return nil, problem(Unauthorized, "log in first")
	}
	if doc.Channel == "" {
		doc.Channel = known.DefaultChannel()
	}
	if err := a.accept(ctx, doc); err != nil {
		return nil, err
	}
	if most := a.limits(x).Flakes; most > 0 {
		n, err := a.countFlakes(ctx, x.User.ID)
		if err != nil {
			return nil, err
		}
		if n >= most {
			return nil, problem(Limited, "you have %d flakes, and %d is the most you can have. Delete one that you do not need any more", n, most)
		}
	}
	if err := a.room(ctx, documentSize(doc)); err != nil {
		return nil, err
	}
	f, err := a.Store.CreateFlake(ctx, x.User.ID, doc, lock, store.Private, secret.Token(""), from, summary)
	if errors.Is(err, store.ErrExists) {
		return nil, &Problem{Code: Conflict, Message: fmt.Sprintf("you already have a flake named %s", doc.Name), Fields: map[string]string{"name": "taken"}}
	}
	return f, err
}

func (a *App) countFlakes(ctx context.Context, user int64) (int, error) {
	_, n, err := a.Store.Flakes(ctx, store.FlakeFilter{Owner: user, All: true, Limit: 1})
	return n, err
}

// maxDoc limits the size of a flake, text files included.
const maxDoc = 8 << 20

// accept checks a document before it is stored.
func (a *App) accept(ctx context.Context, doc *model.Flake) error {
	if err := doc.Validate(); err != nil {
		return err
	}
	if err := a.checkBlobs(ctx, doc); err != nil {
		return err
	}
	if data, _ := json.Marshal(doc); len(data) > maxDoc {
		return problem(Invalid, "the text of the flake is larger than %d MB; upload big files with upload_file, or keep them somewhere else and fetch them", maxDoc>>20)
	}
	if _, err := gen.Generate(doc); err != nil {
		return err
	}
	if ActorFrom(ctx).Local {
		return nil
	}
	for _, in := range doc.Inputs {
		if a.ownArchive(in.URL) {
			continue
		}
		scheme, _, _ := strings.Cut(in.URL, ":")
		if !slices.Contains([]string{"github", "gitlab", "sourcehut", "https", "git+https", "tarball+https", "git+ssh", "flake", "indirect"}, scheme) && strings.Contains(in.URL, ":") || strings.HasPrefix(in.URL, "/") || strings.HasPrefix(in.URL, ".") {
			return problem(Invalid, "input %s: %s refers to a file of the server or an address without https, use the https address of a repository", in.Name, in.URL)
		}
	}
	return nil
}

var archivePath = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*/[A-Za-z0-9][A-Za-z0-9._-]*/archive/[A-Za-z0-9][A-Za-z0-9._-]*\.tar\.gz$`)

// ownArchive reports whether an address is a flake of this server, which may be
// reached without https. It goes by the address the server was started with: the
// one in a request can be made up, to reach other machines in its network.
func (a *App) ownArchive(address string) bool {
	rest, ok := strings.CutPrefix(address, a.URL+"/")
	return ok && archivePath.MatchString(rest)
}

// FlakeView is a flake with everything a client needs to use it.
type FlakeView struct {
	*store.Flake
	Units     []UnitView  `json:"units"`
	Access    Access      `json:"access"`
	Editable  bool        `json:"editable"`
	Unsaved   bool        `json:"unreleased_changes" jsonschema:"whether the flake was changed since the latest release"`
	HasLock   bool        `json:"locked" jsonschema:"whether there is a lock file"`
	Inputs    []InputView `json:"inputs,omitempty" jsonschema:"inputs in the lock file"`
	Problems  int         `json:"problems" jsonschema:"number of errors that vet_flake reports"`
	LatestTag string      `json:"latest_release,omitempty"`
}

// InputView is an input with the version that the lock file pins.
type InputView struct {
	Name   string `json:"name"`
	URL    string `json:"url"`
	Locked string `json:"locked" jsonschema:"commit and its date"`
}

// UnitView says how a unit is used.
type UnitView struct {
	Ref     string   `json:"unit"`
	Title   string   `json:"title"`
	Dir     string   `json:"dir" jsonschema:"folder with its code"`
	Output  string   `json:"output" jsonschema:"flake output"`
	Command string   `json:"command,omitempty" jsonschema:"command that puts it to use, run in a copy of the repository"`
	Images  []string `json:"images,omitempty"`
	System  string   `json:"system,omitempty"`
}

// Access lists the addresses of a flake.
type Access struct {
	Web     string `json:"web"`
	Git     string `json:"git" jsonschema:"address for git clone"`
	Flake   string `json:"flake" jsonschema:"flake reference that follows the latest release"`
	Pinned  string `json:"pinned,omitempty" jsonschema:"flake reference of the latest release"`
	Archive string `json:"archive,omitempty" jsonschema:"download of the latest release"`
	Note    string `json:"note,omitempty"`
}

func (a *App) access(ctx context.Context, f *store.Flake) Access {
	base := a.base(ctx)
	path := base + "/" + url.PathEscape(f.Owner) + "/" + url.PathEscape(f.Doc.Name)
	out := Access{Web: path}
	if f.Visibility == store.Unlisted && ActorFrom(ctx).owns(f) {
		path = base + "/s/" + f.ShareKey
		out.Web = path
	}
	out.Git = path + ".git"
	out.Flake = path + "/archive/main.tar.gz"
	if f.Releases > 0 {
		out.Pinned = fmt.Sprintf("%s/archive/v%d.tar.gz", path, f.Releases)
		out.Archive = fmt.Sprintf("%s/archive/v%d.zip", path, f.Releases)
	} else {
		out.Note = "The addresses work after the first release."
	}
	if f.Visibility == store.Private {
		out.Note = strings.TrimSpace(out.Note + " The flake is private: git asks for your user name and an access token. For Nix, add them to its netrc file; the page of a new token has the commands.")
	}
	if u, err := url.Parse(base); err == nil && slices.Contains([]string{"localhost", "127.0.0.1", "::1"}, u.Hostname()) {
		out.Note = strings.TrimSpace(out.Note + " Only this computer can reach the server. Use a mirror, or let the server listen on the network, to share it.")
	}
	return out
}

func (a *App) view(ctx context.Context, f *store.Flake) *FlakeView {
	v := &FlakeView{Flake: f, Access: a.access(ctx, f), Editable: ActorFrom(ctx).CanEdit(f), Unsaved: f.Releases > 0 && f.Rev != f.ReleaseRev, HasLock: f.Lock != "", Units: []UnitView{}}
	if f.Releases > 0 {
		v.LatestTag = fmt.Sprintf("v%d", f.Releases)
	}
	locked := lockNodes(f.Lock)
	for _, name := range sortedKeys(locked) {
		v.Inputs = append(v.Inputs, InputView{name, inputURL(f.Doc, name), locked[name]})
	}
	for _, u := range f.Doc.Units {
		x := UnitView{Ref: u.Ref(), Title: u.Kind.Title(), Dir: gen.Dir(u), Output: gen.OutputAttr(u), Command: gen.Command(f.Doc, u, "."), Images: u.Images}
		if u.Kind != model.Module {
			x.System = gen.System(f.Doc, u)
		}
		v.Units = append(v.Units, x)
	}
	v.Problems = vet.Errors(a.Findings(ctx, f.Doc))
	return v
}

// GetFlake shows a flake.
func (a *App) GetFlake(ctx context.Context, in FlakeRef) (*FlakeView, error) {
	f, err := a.Find(ctx, in.Flake)
	if err != nil {
		return nil, err
	}
	return a.view(ctx, f), nil
}

// EditRequest changes a flake.
type EditRequest struct {
	Flake   string         `json:"flake" jsonschema:"name of the flake"`
	Changes []model.Change `json:"changes" jsonschema:"changes to make, in order"`
	Rev     int            `json:"rev,omitempty" jsonschema:"version the changes are based on; the edit fails when somebody else changed the flake since"`
	DryRun  bool           `json:"dry_run,omitempty" jsonschema:"only check the changes, do not save them"`
}

// EditResult reports what an edit did.
type EditResult struct {
	Flake    string        `json:"flake"`
	Rev      int           `json:"rev"`
	Done     []string      `json:"done"`
	New      []vet.Finding `json:"new_problems,omitempty" jsonschema:"problems that were not there before the edit"`
	Problems int           `json:"problems" jsonschema:"number of errors in the whole flake, see vet_flake"`
	// Unchanged is set when the flake was like this already.
	Unchanged bool `json:"unchanged,omitempty" jsonschema:"the flake was like this already, no new version was saved"`
}

// EditFlake applies changes.
func (a *App) EditFlake(ctx context.Context, in EditRequest) (*EditResult, error) {
	f, err := a.own(ctx, in.Flake)
	if err != nil {
		return nil, err
	}
	if len(in.Changes) == 0 {
		return nil, problem(Invalid, "changes is empty")
	}
	if in.Rev != 0 && in.Rev != f.Rev {
		return nil, store.ErrConflict
	}
	for i, c := range in.Changes { // well-known inputs do not need a URL
		if k, ok := known.Lookup(c.Name); ok && c.Do == "add_input" && c.URL == "" {
			in.Changes[i].URL, in.Changes[i].Follows = k.URLFor(f.Doc.Channel), append(c.Follows, k.Follows...)
		}
	}
	a.convert(ctx, f.Doc, in.Changes)
	next, done, err := f.Doc.Apply(in.Changes)
	if err != nil {
		return nil, err
	}
	out, err := a.save(ctx, f, next, strings.Join(done, "; "), in.DryRun)
	if out != nil {
		out.Done = append(done, idle(next, in.Changes)...)
	}
	return out, err
}

// convert corrects values whose type does not fit the option when it is clear
// what was meant, such as "yes" for a boolean or 24.05 for text.
func (a *App) convert(ctx context.Context, f *model.Flake, changes []model.Change) {
	for i, c := range changes {
		if c.Do != "set_option" || len(c.Value) == 0 {
			continue
		}
		u, err := f.Find(c.Unit)
		if err != nil {
			continue // Apply explains what is wrong
		}
		x, err := a.Catalog.Index(ctx, string(u.OptionKind()), vet.Release(f))
		if err != nil {
			continue
		}
		t, ok := x.TypeOf(ctx, c.Path)
		if !ok || t.Check(c.Value) == "" {
			continue
		}
		if v, ok := t.Convert(c.Value); ok {
			changes[i].Value = v
		}
	}
}

func same(a, b *model.Flake) bool {
	x, err := json.Marshal(a)
	if err != nil {
		return false
	}
	y, err := json.Marshal(b)
	return err == nil && bytes.Equal(x, y)
}

// save stores a new version and reports the problems it introduces.
func (a *App) save(ctx context.Context, f *store.Flake, next *model.Flake, summary string, dry bool) (*EditResult, error) {
	if err := a.accept(ctx, next); err != nil {
		return nil, err
	}
	before := map[string]bool{}
	for _, x := range a.Findings(ctx, f.Doc) {
		before[x.Code+x.Unit+x.Where] = true
	}
	after := a.Findings(ctx, next)
	out := &EditResult{Flake: f.Ref(), Rev: f.Rev, Problems: vet.Errors(after)}
	for _, x := range after {
		if !before[x.Code+x.Unit+x.Where] {
			out.New = append(out.New, x)
		}
	}
	if same(f.Doc, next) {
		out.Unchanged = true
		return out, nil
	}
	if dry {
		return out, nil
	}
	if r := []rune(summary); len(r) > 300 {
		summary = string(r[:300]) + "…"
	}
	if n := documentSize(next); n >= documentSize(f.Doc) { // making it smaller is always fine
		if err := a.room(ctx, n); err != nil {
			return nil, err
		}
	}
	saved, err := a.Store.SaveFlake(ctx, f.ID, f.Rev, next, summary)
	if errors.Is(err, store.ErrExists) {
		return nil, &Problem{Code: Conflict, Message: fmt.Sprintf("you already have a flake named %s", next.Name), Fields: map[string]string{"name": "taken"}}
	}
	if err != nil {
		return nil, err
	}
	out.Flake, out.Rev = saved.Ref(), saved.Rev
	return out, nil
}

// Done confirms an operation without a result of its own.
type Done struct {
	Done string `json:"done"`
}

// DeleteFlake deletes a flake.
func (a *App) DeleteFlake(ctx context.Context, in FlakeRef) (Done, error) {
	f, err := a.own(ctx, in.Flake)
	if err != nil {
		return Done{}, err
	}
	if err := a.Store.DeleteFlake(ctx, f.ID); err != nil {
		return Done{}, err
	}
	return Done{"Deleted " + f.Ref()}, errors.Join(a.removeRepo(ctx, f), a.cleanBlobs(ctx, f.OwnerID))
}

// ForkRequest copies a flake.
type ForkRequest struct {
	Flake string `json:"flake" jsonschema:"flake to copy, as owner/name"`
	Name  string `json:"name,omitempty" jsonschema:"name of the copy, the same as the original by default"`
}

// ForkFlake copies a flake.
func (a *App) ForkFlake(ctx context.Context, in ForkRequest) (*FlakeView, error) {
	f, err := a.Find(ctx, in.Flake)
	if err != nil {
		return nil, err
	}
	doc := f.Doc.Clone()
	if in.Name != "" {
		doc.Name = in.Name
	}
	if err := a.adoptFork(ctx, f, doc); err != nil {
		return nil, err
	}
	from := f.Ref()
	if f.Visibility == store.Unlisted {
		from = "" // do not give the name away
	}
	c, err := a.create(ctx, doc, f.Lock, from, "Copied from "+f.Ref())
	if err != nil {
		return nil, err
	}
	return a.view(ctx, c), nil
}

// adoptFork makes the uploaded files of a flake available to whoever copies it.
func (a *App) adoptFork(ctx context.Context, f *store.Flake, doc *model.Flake) error {
	any := false
	doc.Blobs(func(*model.File) error { any = true; return nil })
	if !any {
		return nil
	}
	var tree gen.Tree // the owner may have deleted a file since the release
	if f.Releases > 0 {
		r, err := a.Store.Release(ctx, f.ID, 0)
		if err != nil {
			return err
		}
		if tree, err = a.releaseFiles(ctx, f, r); err != nil {
			return err
		}
	}
	_, err := a.adopt(ctx, doc, tree, true)
	return err
}

// ImportFile is a file of a folder that is imported.
type ImportFile struct {
	model.File
	Data []byte `json:"data,omitempty" jsonschema:"contents that are not text, encoded as base64, instead of content"`
}

// ImportRequest says what to import.
type ImportRequest struct {
	Address string       `json:"address,omitempty" jsonschema:"git repository or flake reference, such as github:owner/repo or https://host/owner/repo.git"`
	Files   []ImportFile `json:"files,omitempty" jsonschema:"files of a directory, instead of an address"`
	Name    string       `json:"name,omitempty" jsonschema:"name of the new flake"`
	Host    string       `json:"host,omitempty" jsonschema:"computer name, when a configuration.nix does not set networking.hostName"`
}

// ImportResult is a new flake with remarks.
type ImportResult struct {
	*FlakeView
	Notes []string `json:"notes,omitempty"`
}

var hostSetting = regexp.MustCompile(`networking\.hostName\s*=\s*(?:lib\.mk[A-Za-z]+\s+)?"([^"$]+)"`)

// ImportFlake creates a flake from existing files.
func (a *App) ImportFlake(ctx context.Context, in ImportRequest) (*ImportResult, error) {
	var tree gen.Tree
	from := ""
	switch {
	case in.Address != "" && len(in.Files) > 0:
		return nil, problem(Invalid, "give either an address or files, not both")
	case in.Address != "":
		address, ref := repo.CloneURL(strings.TrimSpace(in.Address))
		if !strings.Contains(address, "://") && !strings.Contains(address, "@") && !filepath.IsAbs(address) {
			address = "https://" + address
		}
		local := ActorFrom(ctx).Local
		if !local {
			if err := repo.CheckPublic(ctx, address); err != nil {
				return nil, err
			}
		}
		var err error
		if tree, err = repo.Fetch(ctx, address, ref, local); err != nil {
			return nil, err
		}
		from = strings.TrimSuffix(address, ".git")
	default:
		for _, f := range in.Files {
			if f.Blob != "" {
				return nil, problem(Invalid, "send the contents of %s as data", f.Path)
			}
			if f.Data != nil {
				f.Content = string(f.Data)
			}
			tree = append(tree, gen.File{Path: f.Path, Content: f.Content, Executable: f.Executable})
		}
	}
	if len(tree) == 0 {
		return nil, problem(Invalid, "there is nothing to import")
	}
	if ActorFrom(ctx).User == nil {
		return nil, problem(Unauthorized, "log in first")
	}
	doc, lock, notes, err := readTree(tree, in)
	if err != nil {
		return nil, err
	}
	switch {
	case in.Name != "":
		doc.Name = in.Name
	case doc.Name == "":
		doc.Name = model.Slug(from[strings.LastIndex(from, "/")+1:])
		if doc.Name == "" {
			doc.Name = "imported"
		}
	}
	changed, err := a.adopt(ctx, doc, tree, false)
	if err != nil {
		return nil, err
	}
	notes = append(notes, changed...)
	for i, f := range doc.Files {
		if f.Blob != "" || len(f.Content) <= maxText && IsText([]byte(f.Content)) {
			continue
		}
		if doc.Files[i], err = a.pack(ctx, f, []byte(f.Content)); err != nil {
			return nil, err
		}
	}
	f, err := a.create(ctx, doc, lock, from, "Imported")
	if err != nil {
		return nil, err
	}
	return &ImportResult{a.view(ctx, f), notes}, nil
}

// readTree turns files into a flake.
func readTree(tree gen.Tree, in ImportRequest) (doc *model.Flake, lock string, notes []string, err error) {
	if l, ok := tree.Get("flake.lock"); ok {
		lock = l.Content
	}
	if m, ok := tree.Get(gen.Manifest); ok {
		if doc, err = gen.ParseManifest([]byte(m.Content)); err != nil {
			return nil, "", nil, err
		}
		ours, err := gen.Generate(doc)
		if err != nil {
			return nil, "", nil, err
		}
		for _, f := range tree {
			if x, ok := ours.Get(f.Path); f.Path != "flake.lock" && f.Path != "README.md" && (!ok || x.Blob == "" && x.Content != f.Content) {
				notes = append(notes, f.Path+" was changed outside of nixplore; the change is not part of the import")
			}
		}
		return doc, lock, notes, nil
	}
	doc = &model.Flake{}
	has := func(p string) bool { _, ok := tree.Get(p); return ok }
	var u *model.Unit
	switch {
	case has("flake.nix"):
		return nil, "", nil, problem(Invalid, "this flake was not made with nixplore, so its settings cannot be edited here. You can still use it: add it as an input to a flake of yours, and import its modules or packages")
	case has("configuration.nix"):
		main, _ := tree.Get("configuration.nix")
		host := in.Host
		if m := hostSetting.FindStringSubmatch(main.Content); m != nil && host == "" {
			host = m[1]
		}
		if host == "" {
			host = "nixos"
			notes = append(notes, "configuration.nix does not set networking.hostName, so the computer is called nixos; rename the unit if that is wrong")
		}
		u = &model.Unit{Kind: model.NixOS, Name: host, Imports: []string{"./configuration.nix"}}
		if !strings.Contains(main.Content, "hardware-configuration.nix") {
			if hw, ok := tree.Get("hardware-configuration.nix"); ok {
				u.HardwareConfig = hw.Content
				tree = slices.DeleteFunc(slices.Clone(tree), func(f gen.File) bool { return f.Path == "hardware-configuration.nix" })
			}
		}
	case has("home.nix"):
		main, _ := tree.Get("home.nix")
		name := in.Host
		if m := regexp.MustCompile(`home\.username\s*=\s*"([^"$]+)"`).FindStringSubmatch(main.Content); m != nil && name == "" {
			name = m[1]
		}
		if name == "" {
			return nil, "", nil, &Problem{Code: Invalid, Message: "home.nix does not set home.username, enter the name of the account", Fields: map[string]string{"host": "account name"}}
		}
		u = &model.Unit{Kind: model.Home, Name: name, Imports: []string{"./home.nix"}}
	default:
		return nil, "", nil, problem(Invalid, "there is no nixplore.json, configuration.nix or home.nix, so nixplore does not know what to do with the files")
	}
	doc.Units = []*model.Unit{u}
	for _, f := range tree {
		if f.Path == "README.md" {
			doc.Readme = f.Content
			continue
		}
		if f.Path != "flake.lock" {
			doc.Files = append(doc.Files, model.File(f))
		}
	}
	notes = append(notes, "Your files are kept as they are and imported by the generated code. Settings made in nixplore are merged with them.")
	return doc, "", notes, nil
}

// FilesRequest selects generated files.
type FilesRequest struct {
	Flake   string `json:"flake" jsonschema:"name of the flake, or owner/name"`
	Path    string `json:"path,omitempty" jsonschema:"only this file or folder"`
	Release string `json:"release,omitempty" jsonschema:"release such as v3 or latest; the current state by default"`
	Binary  bool   `json:"binary,omitempty" jsonschema:"also return the contents of files that are not text, as base64 in data"`
}

// FilesResult holds generated files.
type FilesResult struct {
	Release string   `json:"release,omitempty"`
	Commit  string   `json:"commit,omitempty"`
	Files   gen.Tree `json:"files" jsonschema:"files with their content; those that are not text have the fields blob and size instead"`
	// Data has the contents of files that are not text, by path.
	Data map[string][]byte `json:"data,omitempty" jsonschema:"contents that are not text, by path, when binary was set"`
}

// GetFiles returns the generated code.
func (a *App) GetFiles(ctx context.Context, in FilesRequest) (*FilesResult, error) {
	f, err := a.Find(ctx, in.Flake)
	if err != nil {
		return nil, err
	}
	out := &FilesResult{Files: gen.Tree{}}
	var tree gen.Tree
	if in.Release != "" {
		r, err := a.release(ctx, f, in.Release)
		if err != nil {
			return nil, err
		}
		out.Release, out.Commit = r.Tag(), r.Commit
		if tree, err = a.releaseFiles(ctx, f, r); err != nil {
			return nil, err
		}
	} else if tree, err = Draft(f); err != nil {
		return nil, err
	}
	p := strings.Trim(strings.TrimPrefix(in.Path, "./"), "/")
	for _, x := range tree {
		if p == "" || x.Path == p || strings.HasPrefix(x.Path, p+"/") {
			out.Files = append(out.Files, x)
		}
	}
	full := out.Files
	out.Files = hollow(full)
	if in.Binary {
		if full, err = a.fill(full); err != nil {
			return nil, err
		}
		out.Data = map[string][]byte{}
		for i, x := range out.Files {
			if x.Blob != "" {
				out.Data[x.Path] = []byte(full[i].Content)
			}
		}
	}
	if len(out.Files) == 0 {
		names := make([]string, len(tree))
		for i, x := range tree {
			names[i] = x.Path
		}
		return nil, problem(NotFound, "there is no file %s; the files are: %s", in.Path, strings.Join(names, ", "))
	}
	return out, nil
}

// Draft generates the files of a flake as it is now, with its lock file.
func Draft(f *store.Flake) (gen.Tree, error) {
	tree, err := gen.Generate(f.Doc)
	if err != nil || f.Lock == "" {
		return tree, err
	}
	i, _ := slices.BinarySearchFunc(tree, "flake.lock", func(x gen.File, p string) int { return strings.Compare(x.Path, p) })
	return slices.Insert(tree, i, gen.File{Path: "flake.lock", Content: f.Lock}), nil
}

// HistoryRequest selects changes.
type HistoryRequest struct {
	Flake string `json:"flake" jsonschema:"name of the flake"`
	Limit int    `json:"limit,omitempty"`
}

// HistoryResult lists changes.
type HistoryResult struct {
	Rev     int              `json:"rev"`
	Changes []store.Revision `json:"changes"`
}

// ListHistory lists the changes of a flake.
func (a *App) ListHistory(ctx context.Context, in HistoryRequest) (*HistoryResult, error) {
	f, err := a.own(ctx, in.Flake)
	if err != nil {
		return nil, err
	}
	h, err := a.Store.History(ctx, f.ID, in.Limit)
	return &HistoryResult{f.Rev, h}, err
}

// RestoreRequest names an earlier version.
type RestoreRequest struct {
	Flake string `json:"flake" jsonschema:"name of the flake"`
	Rev   int    `json:"rev" jsonschema:"number of the change to go back to, from list_history"`
}

// RestoreFlake goes back to an earlier version.
func (a *App) RestoreFlake(ctx context.Context, in RestoreRequest) (*EditResult, error) {
	f, err := a.own(ctx, in.Flake)
	if err != nil {
		return nil, err
	}
	doc, err := a.Store.Revision(ctx, f.ID, in.Rev)
	if errors.Is(err, store.ErrNotFound) {
		return nil, problem(NotFound, "%s has no version %d", f.Ref(), in.Rev)
	}
	if err != nil {
		return nil, err
	}
	doc.Name = f.Doc.Name // others use the address
	summary := "Went back to version " + strconv.Itoa(in.Rev)
	out, err := a.save(ctx, f, doc, summary, false)
	if out != nil {
		out.Done = []string{summary}
	}
	return out, err
}

// ShareRequest changes who can see a flake.
type ShareRequest struct {
	Flake      string           `json:"flake" jsonschema:"name of the flake"`
	Visibility store.Visibility `json:"visibility" jsonschema:"private: only you; unlisted: everybody with the secret link; public: everybody"`
	NewLink    bool             `json:"new_link,omitempty" jsonschema:"replace the secret link, the old one stops working"`
	Passwords  bool             `json:"accept_passwords,omitempty" jsonschema:"share although others can then read passwords or their hashes; ask the person first"`
}

// ShareResult tells how others get the flake.
type ShareResult struct {
	Flake      string           `json:"flake"`
	Visibility store.Visibility `json:"visibility"`
	Access     Access           `json:"access"`
}

// ShareFlake publishes or hides a flake.
func (a *App) ShareFlake(ctx context.Context, in ShareRequest) (*ShareResult, error) {
	f, err := a.own(ctx, in.Flake)
	if err != nil {
		return nil, err
	}
	if !slices.Contains(store.Visibilities, in.Visibility) {
		return nil, problem(Invalid, "visibility must be private, unlisted or public")
	}
	if wider := slices.Index(store.Visibilities, in.Visibility) > slices.Index(store.Visibilities, f.Visibility); wider && !in.Passwords {
		l, err := a.Exposed(ctx, f)
		if err != nil {
			return nil, err
		}
		if len(l) > 0 {
			return nil, &Problem{Code: Invalid, Fields: map[string]string{"accept_passwords": "required"},
				Message: "others could read these passwords or their hashes: " + strings.Join(l, ", ") + ". Remove them first, or confirm that you want to share them (accept_passwords)"}
		}
	}
	key := f.ShareKey
	if in.NewLink {
		key = secret.Token("")
	}
	if err := a.Store.SetVisibility(ctx, f.ID, in.Visibility, key); err != nil {
		return nil, err
	}
	f.Visibility, f.ShareKey = in.Visibility, key
	return &ShareResult{f.Ref(), f.Visibility, a.access(ctx, f)}, nil
}
