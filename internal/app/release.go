package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"nixplore/internal/gen"
	"nixplore/internal/jobs"
	"nixplore/internal/known"
	"nixplore/internal/model"
	"nixplore/internal/nixexpr"
	"nixplore/internal/repo"
	"nixplore/internal/store"
)

func init() {
	register(Op{Name: "create_release", Title: "Create a release", Group: "Releases", Use: "release create FLAKE", Scope: store.WriteScope, Open: true,
		Description: "Saves the generated code and flake.lock as a numbered release, after checking the flake. Releases never change; they can be built, " +
			"downloaded, deployed and fetched with git. Returns a job, its result is the release."}, (*App).CreateRelease)
	register(Op{Name: "list_releases", Title: "List releases", Group: "Releases", Use: "release list FLAKE", Idempotent: true,
		Description: "Lists the releases of a flake, the latest first."}, (*App).ListReleases)
	register(Op{Name: "get_release", Title: "Show a release", Group: "Releases", Use: "release show FLAKE [RELEASE]", Idempotent: true,
		Description: "Shows what changed in a release, how it was checked, and the commands that use it."}, (*App).GetRelease)
	register(Op{Name: "build_image", Title: "Build an image", Group: "Releases", Use: "image FLAKE FORMAT [UNIT]", Scope: store.BuildScope, Open: true,
		Description: "Builds a NixOS system as an image, such as an ISO for a USB stick, a disk for a virtual machine or a cloud provider. " +
			"All formats except iso and iso-installer have their own partitions, so they leave out the disk layout and the hardware of the system. " +
			"Returns a job, its result lists the files. See get_reference with the topic images for the formats."}, (*App).BuildImage)
}

func quoteAttr(s string) string { return nixexpr.AttrName(s) }

func (a *App) repoDir(f *store.Flake) string {
	return filepath.Join(a.Dir, "repos", fmt.Sprintf("%d.git", f.ID))
}

// Repo returns the git repository with the releases of a flake.
func (a *App) Repo(ctx context.Context, f *store.Flake) (*repo.Repo, error) {
	return repo.Open(ctx, a.repoDir(f))
}

func (a *App) removeRepo(ctx context.Context, f *store.Flake) error {
	return errors.Join(os.RemoveAll(a.repoDir(f)), a.deleteResults(ctx, f))
}

// release finds a release by its tag; "latest" and an empty name mean the
// latest one.
func (a *App) release(ctx context.Context, f *store.Flake, name string) (store.Release, error) {
	n := 0
	if name != "" && name != "latest" {
		var err error
		if n, err = strconv.Atoi(strings.TrimPrefix(name, "v")); err != nil || n < 1 {
			return store.Release{}, problem(Invalid, "%q is not a release, expected something like v3 or latest", name)
		}
	}
	r, err := a.Store.Release(ctx, f.ID, n)
	if errors.Is(err, store.ErrNotFound) {
		if f.Releases == 0 {
			return r, problem(NotFound, "%s has no releases yet, make one with create_release", f.Ref())
		}
		return r, problem(NotFound, "%s has no release v%d, the latest is v%d", f.Ref(), n, f.Releases)
	}
	return r, err
}

func (a *App) releaseFiles(ctx context.Context, f *store.Flake, r store.Release) (gen.Tree, error) {
	g, err := a.Repo(ctx, f)
	if err != nil {
		return nil, err
	}
	return g.Files(ctx, r.Commit)
}

// released returns a flake as it was released.
func (a *App) released(ctx context.Context, f *store.Flake, r store.Release) (*model.Flake, error) {
	g, err := a.Repo(ctx, f)
	if err != nil {
		return nil, err
	}
	m, err := g.File(ctx, r.Commit, gen.Manifest)
	if err != nil {
		return nil, err
	}
	return gen.ParseManifest([]byte(m))
}

// ReleaseRequest describes a new release.
type ReleaseRequest struct {
	Flake string `json:"flake" jsonschema:"name of the flake"`
	Notes string `json:"notes,omitempty" jsonschema:"what is new, in markdown; by default the list of changes"`
	Until Level  `json:"until,omitempty" jsonschema:"check up to this level first; eval by default, code when Nix is not available"`
	Force bool   `json:"force,omitempty" jsonschema:"release even when nothing changed"`
}

// CreateRelease checks a flake and saves it as a release.
func (a *App) CreateRelease(ctx context.Context, in ReleaseRequest) (*JobView, error) {
	f, err := a.own(ctx, in.Flake)
	if err != nil {
		return nil, err
	}
	if len(f.Doc.Units) == 0 {
		return nil, problem(Rejected, "the flake is empty, add a unit first")
	}
	if in.Until == "" {
		in.Until = LevelCode
		if a.canNix() && ActorFrom(ctx).Allowed(store.BuildScope) {
			in.Until = LevelEval
		}
	}
	p, err := a.pipeline(ctx, f, in.Until, nil)
	if err != nil {
		return nil, err
	}
	if in.Until == LevelVet {
		p.level = LevelCode // a release needs files
	}
	if err := a.room(ctx, documentSize(f.Doc)); err != nil {
		return nil, err
	}
	mirrors, err := a.Store.Mirrors(ctx, f.ID)
	if err != nil {
		return nil, err
	}
	mirrors = slices.DeleteFunc(mirrors, func(m store.Mirror) bool { return !m.Auto })
	steps := append(p.steps(), store.Step{ID: "release", Title: "Save the release"})
	for _, m := range mirrors {
		steps = append(steps, store.Step{ID: fmt.Sprintf("mirror:%d", m.ID), Title: "Push to " + m.URL})
	}
	return a.start(ctx, jobs.Spec{Flake: f.ID, Builds: p.level.includes(LevelLock), Kind: "release", Title: fmt.Sprintf("Release v%d", f.Releases+1), Steps: steps}, func(ctx context.Context, r *jobs.Run) (any, error) {
		defer p.close()
		if err := p.do(ctx, r); err != nil {
			return nil, err
		}
		var rel store.Release
		if err := r.Do(ctx, "release", func(log func(string)) (string, error) {
			var err error
			if rel, err = a.commit(ctx, p, in); err != nil {
				return "", err
			}
			return rel.Tag(), nil
		}); err != nil {
			return nil, err
		}
		for _, m := range mirrors {
			// The release exists, a mirror that is down does not change that.
			r.Do(ctx, fmt.Sprintf("mirror:%d", m.ID), func(log func(string)) (string, error) {
				err := a.push(ctx, p.f, m, rel.Number, false)
				if err != nil {
					log(err.Error())
				}
				return "", err
			})
		}
		return a.releaseView(ctx, p.f, rel), nil
	})
}

// commit stores the files of a checked flake as the next release.
func (a *App) commit(ctx context.Context, p *pipeline, in ReleaseRequest) (store.Release, error) {
	x := ActorFrom(ctx)
	g, err := a.Repo(ctx, p.f)
	if err != nil {
		return store.Release{}, err
	}
	tree, err := a.draft(p.f)
	if err != nil {
		return store.Release{}, err
	}
	last, err := a.Store.Release(ctx, p.f.ID, 0)
	if err == nil && !in.Force {
		if old, err := g.Files(ctx, last.Commit); err == nil && slices.Equal(old, tree) {
			return store.Release{}, problem(Rejected, "nothing has changed since %s", last.Tag())
		}
	}
	notes := strings.TrimSpace(in.Notes)
	if notes == "" {
		if notes, err = a.changesSince(ctx, p.f, last.Rev); err != nil {
			return store.Release{}, err
		}
	}
	author := repo.Person{Name: x.User.GitName, Email: x.User.GitEmail}
	if author.Name == "" {
		author.Name = x.User.Name
	}
	if author.Email == "" {
		author.Email = x.User.Name + "@nixplore.invalid"
	}
	return a.Store.CreateRelease(ctx, p.f.ID, store.Release{Rev: p.f.Rev, Notes: notes, Level: string(p.level), Results: p.list()}, func(n int) (string, error) {
		message := fmt.Sprintf("Release v%d", n)
		if notes != "" {
			message += "\n\n" + notes
		}
		return g.Commit(ctx, repo.Commit{Tree: tree, Message: message + "\n", Author: author, Tag: fmt.Sprintf("v%d", n), When: time.Now()})
	})
}

// changesSince lists the edits after a version, for the notes of a release.
func (a *App) changesSince(ctx context.Context, f *store.Flake, rev int) (string, error) {
	h, err := a.Store.History(ctx, f.ID, 0)
	if err != nil {
		return "", err
	}
	var lines []string
	for _, c := range h {
		if c.Rev > rev && len(lines) < 40 {
			lines = append(lines, "- "+c.Summary)
		}
	}
	slices.Reverse(lines)
	return strings.Join(lines, "\n"), nil
}

// ReleaseList lists releases.
type ReleaseList struct {
	Flake    string          `json:"flake"`
	Releases []store.Release `json:"releases"`
}

// ListReleases lists releases.
func (a *App) ListReleases(ctx context.Context, in FlakeRef) (*ReleaseList, error) {
	f, err := a.Find(ctx, in.Flake)
	if err != nil {
		return nil, err
	}
	l, err := a.Store.Releases(ctx, f.ID)
	return &ReleaseList{f.Ref(), l}, err
}

// ReleaseRef names a release.
type ReleaseRef struct {
	Flake   string `json:"flake" jsonschema:"name of the flake, or owner/name"`
	Release string `json:"release,omitempty" jsonschema:"release such as v3; the latest by default"`
}

// ReleaseView is a release with instructions.
type ReleaseView struct {
	Flake string `json:"flake"`
	Tag   string `json:"release"`
	store.Release
	URL      string        `json:"flake_url" jsonschema:"flake reference of this release"`
	Archive  string        `json:"archive"`
	Commands []Instruction `json:"commands" jsonschema:"how to use each unit"`
	Inputs   []InputChange `json:"input_changes,omitempty"`
	Diff     string        `json:"diff,omitempty" jsonschema:"changes of the code since the release before"`
}

// Instruction is the command that puts a unit to use.
type Instruction struct {
	Unit    string `json:"unit"`
	Command string `json:"command"`
}

// InputChange is an input that moved to another commit.
type InputChange struct {
	Name string `json:"name"`
	From string `json:"from,omitempty"`
	To   string `json:"to,omitempty"`
}

func (a *App) releaseView(ctx context.Context, f *store.Flake, r store.Release) *ReleaseView {
	base := strings.TrimSuffix(a.access(ctx, f).Git, ".git")
	v := &ReleaseView{Flake: f.Ref(), Tag: r.Tag(), Release: r, URL: base + "/archive/" + r.Tag() + ".tar.gz", Archive: base + "/archive/" + r.Tag() + ".zip", Commands: []Instruction{}}
	doc, err := a.released(ctx, f, r)
	if err != nil {
		return v
	}
	for _, u := range doc.Units {
		if c := gen.Command(doc, u, v.URL); c != "" {
			v.Commands = append(v.Commands, Instruction{u.Ref(), c})
		}
	}
	return v
}

// GetRelease shows a release.
func (a *App) GetRelease(ctx context.Context, in ReleaseRef) (*ReleaseView, error) {
	f, err := a.Find(ctx, in.Flake)
	if err != nil {
		return nil, err
	}
	r, err := a.release(ctx, f, in.Release)
	if err != nil {
		return nil, err
	}
	v := a.releaseView(ctx, f, r)
	g, err := a.Repo(ctx, f)
	if err != nil {
		return nil, err
	}
	from, oldLock := "", ""
	if r.Number > 1 {
		if old, err := a.Store.Release(ctx, f.ID, r.Number-1); err == nil {
			from = old.Commit
			if files, err := g.Files(ctx, from); err == nil {
				l, _ := files.Get("flake.lock")
				oldLock = l.Content
			}
		}
	}
	files, err := g.Files(ctx, r.Commit)
	if err != nil {
		return nil, err
	}
	l, _ := files.Get("flake.lock")
	before, after := lockNodes(oldLock), lockNodes(l.Content)
	for _, n := range sortedKeys(after) {
		if before[n] != after[n] {
			v.Inputs = append(v.Inputs, InputChange{n, before[n], after[n]})
		}
	}
	diff, err := g.Diff(ctx, from, r.Commit)
	if err != nil {
		return nil, err
	}
	v.Diff = codeOnly(diff)
	return v, nil
}

// codeOnly leaves machine-written files out of a diff.
func codeOnly(diff string) string {
	var out strings.Builder
	for _, part := range strings.SplitAfter("\n"+diff, "\ndiff --git ") {
		head, _, _ := strings.Cut(part, "\n")
		if strings.HasPrefix(head, "a/flake.lock ") || strings.HasPrefix(head, "a/"+gen.Manifest+" ") {
			// The separator at the end belongs to the next file.
			if !strings.HasSuffix(part, "\ndiff --git ") {
				s := strings.TrimSuffix(out.String(), "\ndiff --git ")
				out.Reset()
				out.WriteString(s + "\n")
			}
			continue
		}
		out.WriteString(part)
	}
	return strings.TrimLeft(out.String(), "\n")
}

// lockNodes returns the short commit of every direct input of a lock file.
func lockNodes(lock string) map[string]string {
	var doc struct {
		Root  string
		Nodes map[string]struct {
			Inputs map[string]any
			Locked struct {
				Rev, NarHash string
				LastModified int64
			}
		}
	}
	out := map[string]string{}
	if json.Unmarshal([]byte(lock), &doc) != nil {
		return out
	}
	for name, node := range doc.Nodes[doc.Root].Inputs {
		id, ok := node.(string)
		if !ok {
			continue // follows another input
		}
		l := doc.Nodes[id].Locked
		v := l.Rev
		if v == "" {
			v = strings.TrimPrefix(l.NarHash, "sha256-")
		}
		out[name] = v[:min(len(v), 10)]
		if l.LastModified > 0 {
			out[name] += " (" + time.Unix(l.LastModified, 0).UTC().Format("2006-01-02") + ")"
		}
	}
	return out
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

// lockSources returns the branches and tags on GitHub that the direct inputs of
// a lock file come from.
func lockSources(lock string) map[string]repo.Hub {
	var doc struct {
		Root  string
		Nodes map[string]struct {
			Inputs   map[string]any
			Original struct{ Type, Owner, Repo, Ref, Rev, Dir, Host string }
		}
	}
	out := map[string]repo.Hub{}
	if json.Unmarshal([]byte(lock), &doc) != nil {
		return out
	}
	for name, node := range doc.Nodes[doc.Root].Inputs {
		id, _ := node.(string)
		if o := doc.Nodes[id].Original; o.Type == "github" && o.Rev == "" && o.Host == "" {
			out[name] = repo.Hub{Owner: o.Owner, Repo: o.Repo, Ref: o.Ref, Dir: o.Dir}
		}
	}
	return out
}

// inputURL is the address of an input, also when the flake does not have it.
func inputURL(f *model.Flake, name string) string {
	for _, in := range f.Inputs {
		if in.Name == name {
			return in.URL
		}
	}
	if k, ok := known.Lookup(name); ok {
		return k.URLFor(f.Channel)
	}
	return name
}

// ImageRequest says which image to build.
type ImageRequest struct {
	Flake   string `json:"flake" jsonschema:"name of the flake"`
	Unit    string `json:"unit,omitempty" jsonschema:"NixOS system, such as nixos/laptop; may be left out when there is only one"`
	Format  string `json:"format" jsonschema:"image format, such as iso, qemu-efi or sd-card"`
	Release string `json:"release,omitempty" jsonschema:"build a release such as v3 instead of the current state"`
}

// ImageResult lists the files of an image.
type ImageResult struct {
	Flake   string      `json:"flake"`
	Unit    string      `json:"unit"`
	Format  string      `json:"format"`
	Out     string      `json:"out" jsonschema:"store path"`
	Files   []ImageFile `json:"files"`
	Expires time.Time   `json:"expires,omitzero" jsonschema:"when the files are deleted; missing when they stay"`
	Deleted bool        `json:"deleted,omitempty" jsonschema:"the files are not there any more, build the image again"`
}

// ImageFile is a file to download.
type ImageFile struct {
	Path string  `json:"path" jsonschema:"path on this machine"`
	URL  string  `json:"url" jsonschema:"address to download it from"`
	MiB  float64 `json:"mib"`
}

// imageOf returns a flake that offers the image, or nil when it does already.
func imageOf(f *model.Flake, u *model.Unit, im known.Image) *model.Flake {
	clash := u.HasRoot() && !im.KeepsDisks()
	if !clash && slices.Contains(u.Images, im.ID) {
		return nil
	}
	f = f.Clone()
	u = f.Unit(u.Kind, u.Name)
	u.Images = []string{im.ID}
	if clash {
		// The image has its own partitions, and starts on other hardware.
		u.Disk, u.HardwareConfig, u.DetectHardware = nil, "", false
	}
	return f
}

// BuildImage builds an image.
func (a *App) BuildImage(ctx context.Context, in ImageRequest) (*JobView, error) {
	f, err := a.own(ctx, in.Flake)
	if err != nil {
		return nil, err
	}
	im, ok := known.ImageByID(in.Format)
	if !ok {
		var ids []string
		for _, x := range known.Images {
			ids = append(ids, x.ID)
		}
		return nil, problem(Invalid, "unknown format %q, expected one of: %s", in.Format, strings.Join(ids, ", "))
	}
	u, err := pick(f.Doc, in.Unit, func(u *model.Unit) bool { return u.Kind == model.NixOS })
	if err != nil {
		return nil, err
	}
	p, err := a.pipeline(ctx, f, LevelBuild, []string{u.Ref()})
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
	u = p.units[0]
	if u.Kind != model.NixOS {
		return nil, problem(Invalid, "only NixOS systems can be built as an image, %s is something else", u.Ref())
	}
	if doc := imageOf(p.f.Doc, u, im); doc != nil {
		if p.release != nil {
			return nil, problem(Invalid, "%s does not offer %s as %s. Leave the release out to build the image from the current state", p.release.Tag(), u.Ref(), in.Format)
		}
		g := *p.f
		g.Doc = doc
		u = doc.Unit(u.Kind, u.Name)
		p.f, p.units = &g, []*model.Unit{u}
	}
	p.images[u.Ref()] = in.Format
	return a.start(ctx, jobs.Spec{Flake: f.ID, Builds: true, Kind: "image", Title: "Build " + u.Name + " as " + im.Title, Steps: p.steps()}, func(ctx context.Context, r *jobs.Run) (any, error) {
		defer p.close()
		if err := p.do(ctx, r); err != nil {
			return nil, err
		}
		res := &ImageResult{Flake: f.Ref(), Unit: u.Ref(), Format: in.Format, Out: p.results[u.Ref()].Out}
		return res, a.imageFiles(ctx, f, u, res)
	})
}

// imageFiles lists what a build of an image produced.
func (a *App) imageFiles(ctx context.Context, f *store.Flake, u *model.Unit, res *ImageResult) error {
	link := a.resultLink(f, u, res.Format)
	root, err := filepath.EvalSymlinks(link)
	if err != nil {
		return err
	}
	return filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		st, err := os.Stat(path) // images can be links into other store paths
		if err != nil || !st.Mode().IsRegular() || strings.Contains(path, "/nix-support/") {
			return nil
		}
		rel, _ := filepath.Rel(root, path)
		res.Files = append(res.Files, ImageFile{Path: path, MiB: float64(st.Size()) / (1 << 20),
			URL: a.base(ctx) + "/" + url.PathEscape(f.Owner) + "/" + url.PathEscape(f.Doc.Name) + "/results/" + url.PathEscape(filepath.Base(link)) + "/" + (&url.URL{Path: filepath.ToSlash(rel)}).EscapedPath()})
		return nil
	})
}

// ResultFile finds a file of a result that imageFiles listed.
func (a *App) ResultFile(f *store.Flake, link, path string) (string, error) {
	missing := problem(NotFound, "there is no such file, build it again")
	if link == "" || strings.ContainsAny(link, "/\\") || strings.HasPrefix(link, ".") {
		return "", missing
	}
	root, err := filepath.EvalSymlinks(filepath.Join(a.resultDir(f), link))
	if err != nil {
		return "", missing
	}
	file, err := filepath.EvalSymlinks(filepath.Join(root, filepath.FromSlash("/"+path)))
	if err != nil {
		return "", missing
	}
	// Either the store has it, or it was copied from the machine that built it.
	if own, err := filepath.EvalSymlinks(a.resultDir(f)); err != nil || !strings.HasPrefix(file, "/nix/store/") && !strings.HasPrefix(file, own+"/") {
		return "", missing
	}
	return file, nil
}
