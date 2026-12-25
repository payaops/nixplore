package forge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/BurntSushi/toml"

	"nixplore/internal/known"
	"nixplore/internal/model"
	"nixplore/internal/repo"
)

// Project is what a forge or registry knows about a piece of software, in
// terms of a package recipe.
type Project struct {
	Name        string             `json:"name"`
	Description string             `json:"description,omitempty"`
	Package     *model.PackageSpec `json:"package" jsonschema:"build recipe, ready to be used in a package unit"`
	Notes       []string           `json:"notes,omitempty" jsonschema:"things that need attention"`
}

func (p *Project) note(format string, args ...any) {
	p.Notes = append(p.Notes, fmt.Sprintf(format, args...))
}

// Client asks forges about projects. The zero value talks to the real ones.
type Client struct {
	HTTP *http.Client
	// Base replaces the scheme and host of an address, for tests.
	Base map[string]string
	// GitHub is a folder with repositories to use instead of github.com, for
	// tests.
	GitHub string
}

var (
	errNotFound = errors.New("not found")
	errNoAnswer = errors.New("the server did not answer in time")
	errLimit    = errors.New("GitHub answers no more questions for now")
)

func (c *Client) get(ctx context.Context, address string) ([]byte, error) {
	body, _, err := c.ask(ctx, http.MethodGet, address)
	return body, err
}

// final returns the address that an address leads to.
func (c *Client) final(ctx context.Context, address string) (*url.URL, error) {
	_, u, err := c.ask(ctx, http.MethodHead, address)
	return u, err
}

func (c *Client) ask(ctx context.Context, method, address string) ([]byte, *url.URL, error) {
	u, err := url.Parse(address)
	if err != nil {
		return nil, nil, err
	}
	token := ""
	if u.Host == "api.github.com" {
		token = os.Getenv("GITHUB_TOKEN")
	}
	if b := c.Base[u.Host]; b != "" {
		address = b + strings.TrimPrefix(address, u.Scheme+"://"+u.Host)
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, address, nil)
	if err != nil {
		return nil, nil, err
	}
	req.Header.Set("User-Agent", "nixplore")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	client := c.HTTP
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return nil, nil, fmt.Errorf("%w: %s", errNoAnswer, u.Host)
		}
		return nil, nil, fmt.Errorf("%s does not answer: %w", u.Host, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	switch {
	case resp.StatusCode == http.StatusNotFound:
		return nil, nil, errNotFound
	case u.Host == "api.github.com" && (resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusTooManyRequests):
		return nil, nil, errLimit
	case resp.StatusCode != http.StatusOK:
		return nil, nil, fmt.Errorf("%s answered %s", u.Host, resp.Status)
	}
	return body, resp.Request.URL, err
}

func (c *Client) json(ctx context.Context, address string, v any) error {
	data, err := c.get(ctx, address)
	if err != nil {
		return err
	}
	return json.Unmarshal(data, v)
}

// Inspect looks a project up and works out how to package it. Hashes are
// left empty, Nix reports them on the first build.
func (c *Client) Inspect(ctx context.Context, address string) (*Project, error) {
	src, name, err := Parse(address)
	if err != nil {
		return nil, err
	}
	p := &Project{Name: name, Package: &model.PackageSpec{Builder: "stdenv", Source: src}}
	switch src.Type {
	case "github":
		err = c.github(ctx, p)
	case "gitlab":
		err = c.gitlab(ctx, p)
	case "codeberg":
		err = c.codeberg(ctx, p)
	case "pypi":
		err = c.pypi(ctx, p)
	case "crates":
		err = c.crates(ctx, p)
	case "git":
		p.note("nixplore cannot look into this repository. Choose how it is built, and enter the version and the tag yourself.")
	default:
		if strings.HasPrefix(src.URL, "https://registry.npmjs.org/") {
			err = c.npm(ctx, p)
		} else {
			download(p)
		}
	}
	if errors.Is(err, errNotFound) {
		return nil, model.Invalid("%s does not exist, or it is private", address)
	}
	if err != nil {
		return nil, err
	}
	if p.Package.MainProgram == p.Name {
		p.Package.MainProgram = ""
	}
	return p, nil
}

// repository is what the forges have in common.
type repository struct {
	files  []string // names in the top folder
	read   func(file string) ([]byte, error)
	latest string // tag
	commit string // of the default branch, used when there is no tag
	date   string // of that commit
}

// github asks the API of GitHub, which knows the most. It answers only a few
// questions an hour; after that git has to do.
func (c *Client) github(ctx context.Context, p *Project) error {
	src := p.Package.Source
	err := c.githubAPI(ctx, p)
	if !errors.Is(err, errLimit) {
		return err
	}
	*p = Project{Name: p.Name, Package: &model.PackageSpec{Builder: p.Package.Builder, Source: src}}
	return c.githubGit(ctx, p)
}

// githubGit looks at a project without the API.
func (c *Client) githubGit(ctx context.Context, p *Project) error {
	s := &p.Package.Source
	r := repository{latest: s.Rev}
	// The address of the latest release leads to its tag. It also follows
	// renames, and does not exist when the project does not.
	at, err := c.final(ctx, "https://github.com/"+url.PathEscape(s.Owner)+"/"+url.PathEscape(s.Repo)+"/releases/latest")
	if err != nil {
		return err
	}
	parts := strings.SplitN(strings.TrimPrefix(at.Path, "/"), "/", 5) // owner/repo/releases/tag/TAG
	if len(parts) > 2 && parts[2] == "releases" {
		s.Owner, s.Repo = parts[0], parts[1]
	}
	if r.latest == "" && len(parts) == 5 && parts[3] == "tag" {
		r.latest = parts[4]
	}
	if r.latest == "" {
		tags, err := repo.HubTags(ctx, c.GitHub, s.Owner, s.Repo)
		if err != nil {
			return unreadable(err)
		}
		slices.Sort(tags)
		for _, t := range tags {
			r.latest = newer(r.latest, t)
		}
	}
	look, err := repo.LookAt(ctx, c.GitHub, s.Owner, s.Repo, r.latest)
	if err != nil {
		return unreadable(err)
	}
	p.about("", "", "https://github.com/"+s.Owner+"/"+s.Repo, "")
	p.Notes = []string{"GitHub answers only a few questions an hour, and they are used up. The description and the license are missing, look for them in the project."}
	r.files = look.Files
	if r.latest == "" {
		r.commit, r.date = look.Commit, look.Date.UTC().Format(time.DateOnly)
	}
	c.raw(ctx, s, &r)
	return p.detect(r)
}

func unreadable(err error) error {
	return model.Invalid("GitHub cannot be read right now. Try again later, or fill in the form yourself (%v)", err)
}

// raw reads the files of a repository on GitHub, which does not count as a
// question to its API.
func (c *Client) raw(ctx context.Context, s *model.Source, r *repository) {
	base := "https://raw.githubusercontent.com/" + url.PathEscape(s.Owner) + "/" + url.PathEscape(s.Repo) + "/" + url.PathEscape(r.latest+r.commit) + "/"
	r.read = func(file string) ([]byte, error) { return c.get(ctx, base+file) }
}

func (c *Client) githubAPI(ctx context.Context, p *Project) error {
	s := &p.Package.Source
	api := "https://api.github.com/repos/" + url.PathEscape(s.Owner) + "/" + url.PathEscape(s.Repo)
	var info struct {
		Description, Homepage, Name string
		HTML                        string `json:"html_url"`
		Owner                       struct{ Login string }
		License                     struct {
			SPDX string `json:"spdx_id"`
		}
		Archived bool
	}
	if err := c.json(ctx, api, &info); err != nil {
		return err
	}
	s.Owner, s.Repo = info.Owner.Login, info.Name // follow renames
	p.about(info.Description, info.Homepage, info.HTML, info.License.SPDX)
	if info.Archived {
		p.note("The project is archived, nobody maintains it any more.")
	}
	r := repository{latest: s.Rev}
	if r.latest == "" {
		var release struct {
			Tag string `json:"tag_name"`
		}
		if err := c.json(ctx, api+"/releases/latest", &release); err == nil {
			r.latest = release.Tag
		} else if !errors.Is(err, errNotFound) {
			return err
		} else {
			var tags []struct{ Name string }
			if err := c.json(ctx, api+"/tags?per_page=50", &tags); err != nil {
				return err
			}
			for _, t := range tags {
				r.latest = newer(r.latest, t.Name)
			}
		}
	}
	if r.latest == "" {
		var commits []struct {
			SHA    string
			Commit struct{ Committer struct{ Date string } }
		}
		if err := c.json(ctx, api+"/commits?per_page=1", &commits); err != nil || len(commits) == 0 {
			return errors.Join(err, model.Invalid("%s is empty", info.HTML))
		}
		r.commit, r.date = commits[0].SHA, commits[0].Commit.Committer.Date
	}
	var files []struct{ Name string }
	if err := c.json(ctx, api+"/contents?ref="+url.QueryEscape(r.latest+r.commit), &files); err != nil {
		return err
	}
	for _, f := range files {
		r.files = append(r.files, f.Name)
	}
	c.raw(ctx, s, &r)
	return p.detect(r)
}

func (c *Client) gitlab(ctx context.Context, p *Project) error {
	s := &p.Package.Source
	api := "https://gitlab.com/api/v4/projects/" + url.PathEscape(s.Owner+"/"+s.Repo)
	var info struct {
		Description string
		Web         string `json:"web_url"`
		License     struct{ Key string }
		Archived    bool
	}
	if err := c.json(ctx, api+"?license=true", &info); err != nil {
		return err
	}
	p.about(info.Description, "", info.Web, info.License.Key)
	r := repository{latest: s.Rev}
	if r.latest == "" {
		var tags []struct{ Name string }
		if err := c.json(ctx, api+"/repository/tags?per_page=50", &tags); err != nil {
			return err
		}
		for _, t := range tags {
			r.latest = newer(r.latest, t.Name)
		}
	}
	if r.latest == "" {
		var commits []struct {
			ID   string
			Date string `json:"committed_date"`
		}
		if err := c.json(ctx, api+"/repository/commits?per_page=1", &commits); err != nil || len(commits) == 0 {
			return errors.Join(err, model.Invalid("%s is empty", info.Web))
		}
		r.commit, r.date = commits[0].ID, commits[0].Date
	}
	ref := url.QueryEscape(r.latest + r.commit)
	var files []struct{ Name string }
	if err := c.json(ctx, api+"/repository/tree?per_page=100&ref="+ref, &files); err != nil {
		return err
	}
	for _, f := range files {
		r.files = append(r.files, f.Name)
	}
	r.read = func(file string) ([]byte, error) {
		return c.get(ctx, api+"/repository/files/"+url.PathEscape(file)+"/raw?ref="+ref)
	}
	return p.detect(r)
}

func (c *Client) codeberg(ctx context.Context, p *Project) error {
	s := &p.Package.Source
	api := "https://codeberg.org/api/v1/repos/" + url.PathEscape(s.Owner) + "/" + url.PathEscape(s.Repo)
	var info struct {
		Description, Website string
		HTML                 string   `json:"html_url"`
		Branch               string   `json:"default_branch"`
		Licenses             []string `json:"licenses"`
	}
	if err := c.json(ctx, api, &info); err != nil {
		return err
	}
	p.about(info.Description, info.Website, info.HTML, strings.Join(info.Licenses, " and "))
	r := repository{latest: s.Rev}
	if r.latest == "" {
		var tags []struct{ Name string }
		if err := c.json(ctx, api+"/tags?limit=50", &tags); err != nil {
			return err
		}
		for _, t := range tags {
			r.latest = newer(r.latest, t.Name)
		}
	}
	if r.latest == "" {
		var branch struct {
			Commit struct{ ID, Timestamp string }
		}
		if err := c.json(ctx, api+"/branches/"+url.PathEscape(info.Branch), &branch); err != nil {
			return err
		}
		r.commit, r.date = branch.Commit.ID, branch.Commit.Timestamp
	}
	ref := url.QueryEscape(r.latest + r.commit)
	// The contents endpoint looks up the last change of every file, which
	// takes very long in large repositories.
	var tree struct{ Tree []struct{ Path string } }
	if err := c.json(ctx, api+"/git/trees/"+url.PathEscape(r.latest+r.commit)+"?per_page=1000", &tree); err != nil {
		return err
	}
	for _, f := range tree.Tree {
		r.files = append(r.files, f.Path)
	}
	r.read = func(file string) ([]byte, error) { return c.get(ctx, api+"/raw/"+file+"?ref="+ref) }
	return p.detect(r)
}

func (p *Project) about(description, homepage, page, license string) {
	p.Description = strings.TrimRight(strings.Join(strings.Fields(description), " "), ".")
	p.Package.Homepage = page
	if strings.HasPrefix(homepage, "http") {
		p.Package.Homepage = homepage
	}
	p.Package.License = known.License(license)
	if license == "NOASSERTION" || p.Package.License == "" {
		p.note("The license could not be recognised, look for it in the project.")
	}
}

// newer compares two tags by the numbers in them. Pre-releases do not count.
func newer(a, b string) string {
	va, _ := SplitTag(a)
	vb, _ := SplitTag(b)
	if vb == "" || regexp.MustCompile(`(?i)(alpha|beta|rc|pre|dev)`).MatchString(b) {
		return a
	}
	if va == "" {
		return b
	}
	x, y := strings.Split(va, "."), strings.Split(vb, ".")
	for i := range min(len(x), len(y)) {
		if len(x[i]) != len(y[i]) {
			if len(y[i]) > len(x[i]) {
				return b
			}
			return a
		}
		if x[i] != y[i] {
			if y[i] > x[i] {
				return b
			}
			return a
		}
	}
	if len(y) > len(x) {
		return b
	}
	return a
}

// detect recognises the build system by the files of a repository.
func (p *Project) detect(r repository) error {
	k := p.Package
	if r.latest != "" {
		k.Version, k.Source.Rev = SplitTag(r.latest)
		if k.Version == "" {
			k.Version, k.Source.Rev = r.latest, r.latest
		}
		if k.Source.Rev == "v${version}" {
			k.Source.Rev = "" // the default
		}
	} else {
		k.Source.Rev = r.commit
		k.Version = "0-unstable-" + r.date[:min(10, len(r.date))]
		p.note("The project has no releases, so the recipe uses its latest commit.")
	}
	has := func(names ...string) bool {
		return slices.ContainsFunc(names, func(n string) bool { return slices.Contains(r.files, n) })
	}
	switch {
	case has("go.mod"):
		k.Builder = "go"
		k.NoDeps = has("vendor") || !has("go.sum")
	case has("Cargo.toml"):
		k.Builder = "rust"
		if !has("Cargo.lock") {
			p.note("The repository has no Cargo.lock, which Nix needs to download the dependencies. Look for a release that includes it.")
		}
		p.cargo(r)
	case has("CMakeLists.txt"):
		k.Builder = "cmake"
	case has("meson.build"):
		k.Builder = "meson"
	case has("pyproject.toml", "setup.py"):
		k.Builder = "python"
		p.python(r)
	case has("package.json"):
		k.Builder = "node"
		if !has("package-lock.json", "npm-shrinkwrap.json") {
			p.note("The project does not use npm: there is no package-lock.json. The recipe only works after you add one, or with a builder for pnpm or Yarn.")
		}
	case has("configure", "Makefile", "makefile", "GNUmakefile"):
		k.Builder = "stdenv"
	case has("configure.ac", "configure.in"):
		k.Builder = "stdenv"
		k.NativeInputs = []string{"autoreconfHook"}
	default:
		p.note("nixplore does not recognise how the project is built. Choose a builder, and describe the installation if it needs special steps.")
	}
	return nil
}

func (p *Project) cargo(r repository) {
	data, err := r.read("Cargo.toml")
	if err != nil {
		return
	}
	var doc struct {
		Package struct{ Name string }
		Bin     []struct{ Name string }
	}
	if toml.Unmarshal(data, &doc) != nil {
		return
	}
	if len(doc.Bin) > 0 && doc.Bin[0].Name != "" {
		p.Package.MainProgram = doc.Bin[0].Name
	} else if doc.Package.Name != "" {
		p.Package.MainProgram = doc.Package.Name
	}
	if doc.Package.Name == "" {
		p.note("The repository holds several crates. If the build does not find the right one, add buildAndTestSubdir to the recipe.")
	}
	var lock []byte
	if lock, err = r.read("Cargo.lock"); err == nil {
		for crate, input := range map[string]string{"openssl-sys": "openssl", "libsqlite3-sys": "sqlite", "alsa-sys": "alsa-lib", "libudev-sys": "udev", "dbus-crossroads": "dbus", "libdbus-sys": "dbus", "wayland-sys": "wayland"} {
			if strings.Contains(string(lock), `name = "`+crate+`"`) {
				p.Package.Inputs = append(p.Package.Inputs, input)
			}
		}
		slices.Sort(p.Package.Inputs)
		if len(p.Package.Inputs) > 0 {
			p.Package.NativeInputs = []string{"pkg-config"}
		}
	}
}

func (p *Project) python(r repository) {
	data, err := r.read("pyproject.toml")
	if err != nil {
		p.note("The project does not list its dependencies in pyproject.toml. Add them yourself.")
		return
	}
	var doc struct {
		Build struct {
			Requires []string
		} `toml:"build-system"`
		Project struct {
			Name         string
			Dependencies []string
			Scripts      map[string]string
		}
		Tool struct {
			Poetry struct {
				Dependencies map[string]any
				Scripts      map[string]any
			}
		}
	}
	if toml.Unmarshal(data, &doc) != nil {
		return
	}
	p.Package.BuildSystem = requirements(doc.Build.Requires)
	p.Package.PythonDeps = requirements(doc.Project.Dependencies)
	for d := range doc.Tool.Poetry.Dependencies {
		if d != "python" {
			p.Package.PythonDeps = append(p.Package.PythonDeps, requirements([]string{d})...)
		}
	}
	slices.Sort(p.Package.PythonDeps)
	p.Package.PythonDeps = slices.Compact(p.Package.PythonDeps)
	for s := range doc.Project.Scripts {
		if p.Package.MainProgram == "" || s == doc.Project.Name || s < p.Package.MainProgram && p.Package.MainProgram != doc.Project.Name {
			p.Package.MainProgram = s
		}
	}
}

// requirements turns Python requirement strings into names as nixpkgs spells
// them. Requirements for other platforms and extras are left out.
func requirements(reqs []string) []string {
	var out []string
	for _, r := range reqs {
		r, marker, _ := strings.Cut(r, ";")
		if strings.Contains(marker, "extra ==") || strings.Contains(marker, "win32") || strings.Contains(marker, "Windows") || regexp.MustCompile(`python_version\s*<=?`).MatchString(marker) {
			continue
		}
		m := regexp.MustCompile(`^\s*([A-Za-z0-9][A-Za-z0-9._-]*)`).FindStringSubmatch(r)
		if m == nil {
			continue
		}
		n := strings.ToLower(regexp.MustCompile(`[._-]+`).ReplaceAllString(m[1], "-"))
		if n != "wheel" && !slices.Contains(out, n) {
			out = append(out, n)
		}
	}
	return out
}

func (c *Client) pypi(ctx context.Context, p *Project) error {
	var doc struct {
		Info struct {
			Name, Version, Summary, License string
			Expression                      string            `json:"license_expression"`
			HomePage                        string            `json:"home_page"`
			Requires                        []string          `json:"requires_dist"`
			URLs                            map[string]string `json:"project_urls"`
			Classifiers                     []string
		}
		URLs []struct {
			Type     string `json:"packagetype"`
			Filename string
		}
	}
	if err := c.json(ctx, "https://pypi.org/pypi/"+url.PathEscape(p.Package.Source.Repo)+"/json", &doc); err != nil {
		return err
	}
	k := p.Package
	home := doc.Info.HomePage
	for _, key := range []string{"Homepage", "homepage", "Home", "Repository", "Source"} {
		if home == "" {
			home = doc.Info.URLs[key]
		}
	}
	license := doc.Info.Expression
	if license == "" {
		license = doc.Info.License
	}
	p.about(doc.Info.Summary, home, "https://pypi.org/project/"+doc.Info.Name+"/", license)
	k.Builder, k.Version = "python", doc.Info.Version
	k.PythonDeps = requirements(doc.Info.Requires)
	k.Source.Repo = doc.Info.Name
	source := false
	for _, u := range doc.URLs {
		if u.Type == "sdist" {
			source = true
			if base, _, ok := strings.Cut(u.Filename, "-"+doc.Info.Version); ok {
				k.Source.Repo = base // file names spell the project differently
			}
		}
	}
	if !source {
		p.note("The project publishes no source code on PyPI. Use its repository instead.")
	}
	p.note("PyPI does not say which build backend the project uses. If setuptools is wrong, look at build-system in its pyproject.toml.")
	return nil
}

func (c *Client) crates(ctx context.Context, p *Project) error {
	var doc struct {
		Crate struct {
			Description, Homepage, Repository string
			Stable                            string `json:"max_stable_version"`
			Max                               string `json:"max_version"`
		}
		Versions []struct {
			Num, License string
			Bins         []string `json:"bin_names"`
		}
	}
	if err := c.json(ctx, "https://crates.io/api/v1/crates/"+url.PathEscape(p.Package.Source.Repo), &doc); err != nil {
		return err
	}
	k := p.Package
	k.Builder, k.Version = "rust", doc.Crate.Stable
	if k.Version == "" {
		k.Version = doc.Crate.Max
	}
	license, bins := "", []string(nil)
	for _, v := range doc.Versions {
		if v.Num == k.Version {
			license, bins = v.License, v.Bins
		}
	}
	home := doc.Crate.Homepage
	if home == "" {
		home = doc.Crate.Repository
	}
	p.about(doc.Crate.Description, home, "https://crates.io/crates/"+k.Source.Repo, license)
	if len(bins) == 0 {
		p.note("This crate is a library without a program.")
	} else {
		k.MainProgram = bins[0]
	}
	return nil
}

func (c *Client) npm(ctx context.Context, p *Project) error {
	k := p.Package
	project, _, _ := strings.Cut(strings.TrimPrefix(k.Source.URL, "https://registry.npmjs.org/"), "/-/")
	var doc struct {
		Version, Description, License, Homepage string
		Bin                                     any
	}
	if err := c.json(ctx, "https://registry.npmjs.org/"+url.PathEscape(project)+"/latest", &doc); err != nil {
		return err
	}
	p.about(doc.Description, doc.Homepage, "https://www.npmjs.com/package/"+project, doc.License)
	k.Builder, k.Version = "node", doc.Version
	if bins, ok := doc.Bin.(map[string]any); ok {
		for b := range bins {
			if k.MainProgram == "" || b < k.MainProgram {
				k.MainProgram = b
			}
		}
	}
	p.note("Packages on npm come without package-lock.json, which Nix needs to download the dependencies. If the project has a repository, use that instead.")
	return nil
}

// download prepares a recipe for a file that is not a repository.
func download(p *Project) {
	k := p.Package
	file := path.Base(k.Source.URL)
	if v := regexp.MustCompile(`[0-9]+(\.[0-9]+)+`).FindString(file); v != "" {
		k.Version = v
	} else if v := regexp.MustCompile(`[0-9]+(\.[0-9]+)+`).FindString(k.Source.URL); v != "" {
		k.Version = v
	}
	if k.Version != "" {
		k.Source.URL = strings.ReplaceAll(k.Source.URL, k.Version, "${version}")
	}
	lower := strings.ToLower(file)
	switch {
	case strings.HasSuffix(lower, ".appimage"):
		k.Builder = "appimage"
	case Archive(file) && !regexp.MustCompile(`(linux|amd64|x86_64|x64|aarch64|arm64)`).MatchString(lower):
		k.Builder = "stdenv"
		p.note("nixplore assumes source code with a configure script or a Makefile. Choose another builder if that is wrong.")
	default:
		k.Builder = "binary"
	}
}
