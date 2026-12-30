package server

import (
	"bufio"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strconv"
	"strings"

	"nixplore/internal/app"
	"nixplore/internal/catalog"
	"nixplore/internal/gen"
	"nixplore/internal/hosting"
	"nixplore/internal/known"
	"nixplore/internal/model"
	"nixplore/internal/store"
	"nixplore/internal/vet"
	"nixplore/internal/wizard"
)

func (s *Server) flakeRoutes(m *http.ServeMux) {
	const f = "/{owner}/{flake}"
	s.on(m, "GET "+f, s.overview)
	s.on(m, "GET "+f+"/{$}", func(w http.ResponseWriter, r *http.Request) error { return leave(w, r, "/"+ref(r)) })
	s.on(m, "GET "+f+"/code", s.code)
	s.on(m, "GET "+f+"/code/{path...}", s.code)
	s.on(m, "GET "+f+"/checks", s.checks)
	s.on(m, "GET "+f+"/releases", s.releasesPage)
	s.on(m, "GET "+f+"/releases/{number}", s.releasePage)
	s.on(m, "GET "+f+"/history", s.history)
	s.on(m, "GET "+f+"/settings", s.flakeSettings)
	s.on(m, "POST "+f+"/apply", s.apply)
	s.on(m, "POST "+f+"/do/{what}", s.act)
	s.onSized(m, "POST "+f+"/upload", "upload_file", s.upload)
	s.unitRoutes(m)
	s.deployRoutes(m)
	m.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		s.fail(w, r, &app.Problem{Code: app.NotFound, Message: "this page does not exist"})
	})
}

// flakePage is what the pages of a flake have in common.
type flakePage struct {
	*app.FlakeView
	Base     string // address of the flake
	Tab      string
	Findings []vet.Finding
	Errors   int
	Warnings int
	LoggedIn bool
	Local    bool
	Live     *live
}

// Of returns the findings about a unit.
func (f *flakePage) Of(unit string) []vet.Finding {
	var out []vet.Finding
	for _, x := range f.Findings {
		if x.Unit == unit {
			out = append(out, x)
		}
	}
	return out
}

// Describe returns the description of a unit.
func (f *flakePage) Describe(unit string) string {
	if u, _ := f.Doc.Find(unit); u != nil {
		return u.Description
	}
	return ""
}

func (s *Server) flake(r *http.Request, tab string) (*flakePage, error) {
	now := s.live(r, ref(r), tab == "checks") // first, so that no change is missed
	v, err := run[*app.FlakeView](s, r, "get_flake", app.FlakeRef{Flake: ref(r)})
	if err != nil {
		return nil, err
	}
	who := app.ActorFrom(r.Context())
	p := &flakePage{FlakeView: v, Base: "/" + ref(r), Tab: tab, LoggedIn: who.User != nil, Local: who.Local, Live: now}
	if v.Editable {
		res, err := run[*app.VetResult](s, r, "vet_flake", app.FlakeRef{Flake: ref(r)})
		if err != nil {
			return nil, err
		}
		p.Findings = res.Findings
		for _, f := range res.Findings {
			switch f.Severity {
			case vet.Error:
				p.Errors++
			case vet.Warning:
				p.Warnings++
			}
		}
	}
	return p, nil
}

func (s *Server) flakeView(w http.ResponseWriter, r *http.Request, page, title string, f *flakePage, d data) {
	if d == nil {
		d = data{}
	}
	d["F"] = f
	v := s.view(w, r, title, d)
	v.Wide, v.Live = page == "unit", f.Live
	s.page(w, http.StatusOK, page, v)
}

func (s *Server) overview(w http.ResponseWriter, r *http.Request) error {
	if to := strings.TrimSuffix(r.URL.Path, ".git"); to != r.URL.Path {
		return leave(w, r, to) // the address for git, opened in a browser
	}
	f, err := s.flake(r, "overview")
	if err != nil {
		return err
	}
	readme := f.Doc.Readme
	if readme == "" {
		readme = gen.Readme(f.Doc)
	}
	d := data{"Readme": readme, "Kinds": model.Kinds}
	if f.Editable {
		d["Groups"] = wizards("?flake="+url.QueryEscape(f.Ref()), nil)
		d["Archs"] = model.Systems
	}
	s.flakeView(w, r, "flake", f.Ref(), f, d)
	return nil
}

// entry is a line of the list of files.
type entry struct {
	Name, Path string
	Depth      int
	Folder     bool
}

// entries lists folders before files. A folder with nothing but another folder
// in it shares a line with that one.
func entries(tree gen.Tree) []entry {
	var out []entry
	var walk func(prefix string, files []string, depth int)
	walk = func(prefix string, files []string, depth int) {
		var folders, here []string
		inside := map[string][]string{}
		for _, f := range files {
			dir, rest, ok := strings.Cut(f, "/")
			if !ok {
				here = append(here, f)
				continue
			}
			if inside[dir] == nil {
				folders = append(folders, dir)
			}
			inside[dir] = append(inside[dir], rest)
		}
		slices.Sort(folders)
		slices.Sort(here)
		for _, name := range folders {
			list := inside[name]
			for {
				dir, _, ok := strings.Cut(list[0], "/")
				if !ok || slices.ContainsFunc(list, func(f string) bool { return !strings.HasPrefix(f, dir+"/") }) {
					break
				}
				name += "/" + dir
				for i := range list {
					list[i] = list[i][len(dir)+1:]
				}
			}
			out = append(out, entry{name, prefix + name, depth, true})
			walk(prefix+name+"/", list, min(depth+1, 6))
		}
		for _, name := range here {
			out = append(out, entry{name, prefix + name, depth, false})
		}
	}
	files := make([]string, len(tree))
	for i, f := range tree {
		files[i] = f.Path
	}
	walk("", files, 0)
	return out
}

func (s *Server) code(w http.ResponseWriter, r *http.Request) error {
	f, err := s.flake(r, "code")
	if err != nil {
		return err
	}
	release := r.FormValue("release")
	if release == "draft" {
		release = ""
	}
	files, err := run[*app.FilesResult](s, r, "get_files", app.FilesRequest{Flake: ref(r), Release: release})
	if err != nil {
		return err
	}
	var releases []string
	for i := f.Releases; i > 0; i-- {
		releases = append(releases, fmt.Sprintf("v%d", i))
	}
	current := f.Editable && release == ""
	d := data{"Files": files, "Entries": entries(files.Files), "Release": r.FormValue("release"), "Releases": releases, "Current": current}
	if current && r.FormValue("new") != "" {
		var targets []*model.Unit
		for _, u := range f.Doc.Units {
			if u.Kind.HasOptions() {
				targets = append(targets, u)
			}
		}
		d["Editing"], d["New"], d["Was"], d["Targets"] = true, true, newFile, targets
		d["File"] = gen.File{Content: "{ config, lib, pkgs, ... }:\n\n{\n  \n}\n"}
		s.flakeView(w, r, "code", "New file · "+f.Ref(), f, d)
		return nil
	}
	if current && r.FormValue("upload") != "" {
		d["Upload"], d["MaxFile"], d["File"] = true, app.MaxFile>>20, gen.File{}
		s.flakeView(w, r, "code", "Upload · "+f.Ref(), f, d)
		return nil
	}
	want := r.PathValue("path")
	if want == "" {
		want = "flake.nix"
	}
	file, ok := files.Files.Get(want)
	if !ok {
		// A folder opens with its most important file.
		for _, x := range files.Files {
			if rest, inside := strings.CutPrefix(x.Path, strings.TrimSuffix(want, "/")+"/"); inside && (!ok || rest == "default.nix") {
				file, ok = x, true
			}
		}
		want = file.Path
	}
	if !ok {
		want = r.PathValue("path")
		return &app.Problem{Code: app.NotFound, Message: "there is no file " + want + " in this version"}
	}
	if file.Blob != "" && r.FormValue("raw") != "" {
		one, err := run[*app.FilesResult](s, r, "get_files", app.FilesRequest{Flake: ref(r), Release: release, Path: file.Path, Binary: true})
		if err != nil {
			return err
		}
		sendBinary(w, file.Path, one.Data[file.Path])
		return nil
	}
	if r.FormValue("raw") != "" {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		fmt.Fprint(w, file.Content)
		return nil
	}
	var numbers strings.Builder
	for i := range strings.Count(strings.TrimSuffix(file.Content, "\n"), "\n") + 1 {
		fmt.Fprintln(&numbers, i+1)
	}
	d["File"], d["Numbers"] = file, numbers.String()
	d["Picture"] = file.Blob != "" && pictures[strings.ToLower(path.Ext(file.Path))] != ""
	if dir := path.Dir(want); dir != "." && !slices.ContainsFunc(files.Files, func(x gen.File) bool {
		_, own := ownFile(f.Doc, x.Path)
		return !own && strings.HasPrefix(x.Path, dir+"/")
	}) {
		d["Folder"] = dir
	}
	if current {
		own, ok := ownFile(f.Doc, want)
		if !ok {
			d["Source"] = source(f, want)
		}
		can := file.Blob == "" && want != "flake.lock" // Nix writes that one
		d["Own"], d["Taken"], d["CanEdit"] = ok, own.Replaces, can
		d["Editing"], d["Was"] = r.FormValue("edit") != "" && can, fingerprint(model.File(file))
	}
	s.flakeView(w, r, "code", path.Base(want)+" · "+f.Ref(), f, d)
	return nil
}

// pictures are the formats that browsers show. An SVG file can contain
// scripts, so it is not one of them.
var pictures = map[string]string{".png": "image/png", ".jpg": "image/jpeg", ".jpeg": "image/jpeg", ".gif": "image/gif", ".webp": "image/webp", ".avif": "image/avif", ".ico": "image/x-icon", ".bmp": "image/bmp"}

// sendBinary sends an uploaded file. Whatever somebody uploaded must not run
// as a part of this site.
func sendBinary(w http.ResponseWriter, name string, data []byte) {
	h := w.Header()
	t, how := pictures[strings.ToLower(path.Ext(name))], "inline"
	if t == "" {
		t, how = "application/octet-stream", "attachment"
	}
	h.Set("Content-Type", t)
	h.Set("Content-Disposition", mime.FormatMediaType(how, map[string]string{"filename": path.Base(name)}))
	h.Set("Content-Security-Policy", "default-src 'none'; sandbox")
	h.Set("Content-Length", strconv.Itoa(len(data)))
	h.Set("Cache-Control", "private, no-cache")
	w.Write(data)
}

// upload adds a file from a form, to the repository, to a unit or as the value
// of an option.
func (s *Server) upload(w http.ResponseWriter, r *http.Request) error {
	file, head, err := r.FormFile("file")
	if err != nil {
		return &app.Problem{Code: app.Invalid, Message: "choose a file first"}
	}
	defer file.Close()
	content, err := io.ReadAll(file)
	if err != nil {
		return err
	}
	res, err := run[*app.UploadResult](s, r, "upload_file", app.UploadRequest{Flake: ref(r), File: content, Name: head.Filename, Path: strings.TrimSpace(r.FormValue("path")), Unit: r.FormValue("unit"),
		Option: r.FormValue("option"), Unpack: r.FormValue("unpack") != "", Executable: r.FormValue("executable") != ""})
	if err != nil {
		return err
	}
	res.Done = append(res.Done, res.Notes...)
	sayResult(w, res.EditResult)
	to := "/" + ref(r) + "/code/" + res.Path
	if unit := r.FormValue("unit"); unit != "" {
		to = "/" + ref(r) + "/" + unit
	}
	return leave(w, r, back(r, (&url.URL{Path: to}).String()))
}

// newFile is sent instead of a fingerprint for a file that must not exist yet.
const newFile = "new"

// fingerprint tells whether a file is still the one that somebody began to edit.
func fingerprint(f model.File) string {
	return fmt.Sprintf("%x", sha256.Sum256(fmt.Appendf(nil, "%t\n%s%s", f.Executable, f.Blob, f.Content)))
}

// ownFile finds a file that the user wrote, in contrast to the generated ones.
func ownFile(f *model.Flake, at string) (model.File, bool) {
	i := slices.IndexFunc(f.Files, func(x model.File) bool { return x.Path == at })
	if i < 0 {
		return model.File{}, false
	}
	return f.Files[i], true
}

// source is the place where a generated file is changed.
func source(f *flakePage, at string) struct{ At, Text string } {
	for _, u := range f.Doc.Units {
		if strings.HasPrefix(at, gen.Dir(u)+"/") {
			return struct{ At, Text string }{f.Base + "/" + u.Ref(), "Change it on the page of " + u.Ref()}
		}
	}
	switch at {
	case "README.md":
		return struct{ At, Text string }{f.Base, "Edit the README on the overview"}
	case "flake.lock":
		return struct{ At, Text string }{f.Base + "/checks", "Update the inputs on the page Checks"}
	}
	return struct{ At, Text string }{f.Base + "/settings", "Change it in the settings"}
}

// writeFile saves a file from the code editor. Changes that others made to the
// rest of the flake in the meantime do not matter, changes to this file do.
func (s *Server) writeFile(w http.ResponseWriter, r *http.Request) error {
	at, err := model.CleanPath(r.FormValue("path"))
	if err != nil {
		return &app.Problem{Code: app.Invalid, Message: err.Error()}
	}
	f, err := run[*app.FlakeView](s, r, "get_flake", app.FlakeRef{Flake: ref(r)})
	if err != nil {
		return err
	}
	if gen.Generated(f.Doc, at) {
		return s.writeCode(w, r, f, at)
	}
	now, exists := ownFile(f.Doc, at)
	switch was := r.FormValue("was"); {
	case was == newFile && exists:
		return &app.Problem{Code: app.Conflict, Message: "there is a file " + at + " already. Choose another path, or open that file to change it"}
	case was != "" && was != newFile && !exists:
		return &app.Problem{Code: app.Conflict, Message: "somebody removed " + at + " while you were editing it. Copy your text and add it as a new file"}
	case was != "" && was != newFile && was != fingerprint(now):
		return &app.Problem{Code: app.Conflict, Message: "somebody else changed " + at + " while you were editing it. Copy your text, open the file again and add your changes to the new version"}
	}
	changes := []model.Change{{Do: "write_file", Unit: "flake", Path: at, Content: strings.ReplaceAll(r.FormValue("content"), "\r\n", "\n"), Executable: r.FormValue("executable") != ""}}
	if unit := r.FormValue("import"); unit != "" {
		if !strings.HasSuffix(at, ".nix") {
			return &app.Problem{Code: app.Invalid, Message: "only a Nix file can be used as a module, so the path has to end with .nix"}
		}
		changes = append(changes, model.Change{Do: "add_imports", Unit: unit, Names: []string{"./" + at}})
	}
	res, err := run[*app.EditResult](s, r, "edit_flake", app.EditRequest{Flake: ref(r), Changes: changes, Rev: f.Rev})
	if err != nil {
		return err
	}
	sayResult(w, res)
	to := url.URL{Path: "/" + ref(r) + "/code/" + at}
	if slices.ContainsFunc(res.New, func(x vet.Finding) bool { return x.Where == at }) {
		to.RawQuery = "edit=1" // there is a mistake in it
	}
	return leave(w, r, to.String())
}

// writeCode saves a file that nixplore generates, or that the user has taken
// over from it.
func (s *Server) writeCode(w http.ResponseWriter, r *http.Request, f *app.FlakeView, at string) error {
	files, err := run[*app.FilesResult](s, r, "get_files", app.FilesRequest{Flake: ref(r), Path: at})
	if err != nil {
		return err
	}
	switch was := r.FormValue("was"); {
	case was == newFile:
		return &app.Problem{Code: app.Conflict, Message: "nixplore writes a file " + at + " already. Choose another path, or open that file to change it"}
	case was != "" && was != fingerprint(model.File(files.Files[0])):
		return &app.Problem{Code: app.Conflict, Message: "somebody else changed " + at + " or its settings while you were editing it. Copy your text, open the file again and add your changes to the new version"}
	}
	res, err := run[*app.CodeResult](s, r, "edit_file", app.CodeRequest{Flake: ref(r), Path: at, Content: text(r, "content"), As: r.FormValue("as"), Rev: f.Rev})
	if p := new(app.Problem); errors.As(err, &p) && len(p.Unread) > 0 {
		x := *p // the page has buttons for what the message explains
		x.Message = "the settings cannot hold everything in this file. Nothing was saved yet"
		return &x
	}
	if err != nil {
		return err
	}
	sayResult(w, res.EditResult)
	to := url.URL{Path: "/" + res.Flake + "/code/" + at} // nixplore.json can change the name
	if slices.ContainsFunc(res.New, func(x vet.Finding) bool { return x.Where == at && x.Severity == vet.Error }) {
		to.RawQuery = "edit=1"
	} else if files, err := run[*app.FilesResult](s, r, "get_files", app.FilesRequest{Flake: res.Flake, Path: at}); err != nil || len(files.Files) == 0 {
		to.Path = "/" + res.Flake + "/code" // the change removed or renamed it
	}
	return leave(w, r, to.String())
}

func (s *Server) checks(w http.ResponseWriter, r *http.Request) error {
	f, err := s.flake(r, "checks")
	if err != nil {
		return err
	}
	jobs, err := run[app.JobList](s, r, "list_jobs", data{"flake": ref(r), "limit": 30})
	if err != nil {
		return err
	}
	var shown []*store.Job
	for _, j := range jobs.Jobs {
		if slices.Contains([]string{"check", "update", "release"}, j.Kind) && len(shown) < 8 {
			shown = append(shown, j)
		}
	}
	s.flakeView(w, r, "checks", "Checks · "+f.Ref(), f, data{"Jobs": shown})
	return nil
}

func (s *Server) releasesPage(w http.ResponseWriter, r *http.Request) error {
	f, err := s.flake(r, "releases")
	if err != nil {
		return err
	}
	l, err := run[*app.ReleaseList](s, r, "list_releases", app.FlakeRef{Flake: ref(r)})
	if err != nil {
		return err
	}
	s.flakeView(w, r, "releases", "Releases · "+f.Ref(), f, data{"Releases": l.Releases})
	return nil
}

// diffLine is a line of a change with its colour.
type diffLine struct{ Kind, Text string }

func diffLines(diff string) []diffLine {
	var out []diffLine
	sc := bufio.NewScanner(strings.NewReader(diff))
	sc.Buffer(nil, 1<<20)
	for sc.Scan() {
		t := sc.Text()
		switch {
		case strings.HasPrefix(t, "diff --git "):
			_, name, _ := strings.Cut(t, " b/")
			out = append(out, diffLine{"file", name})
		case strings.HasPrefix(t, "@@"):
			out = append(out, diffLine{"hunk", t})
		case strings.HasPrefix(t, "+++"), strings.HasPrefix(t, "---"), strings.HasPrefix(t, "index "), strings.HasPrefix(t, "new file"), strings.HasPrefix(t, "deleted file"),
			strings.HasPrefix(t, "similarity"), strings.HasPrefix(t, "rename "), strings.HasPrefix(t, "\\ No newline"):
		case strings.HasPrefix(t, "+"):
			out = append(out, diffLine{"add", t})
		case strings.HasPrefix(t, "-"):
			out = append(out, diffLine{"del", t})
		default:
			out = append(out, diffLine{"", t})
		}
		if len(out) > 3000 {
			return append(out, diffLine{"hunk", "The rest is not shown. The command git log -p shows everything."})
		}
	}
	return out
}

func (s *Server) releasePage(w http.ResponseWriter, r *http.Request) error {
	f, err := s.flake(r, "releases")
	if err != nil {
		return err
	}
	x, err := run[*app.ReleaseView](s, r, "get_release", app.ReleaseRef{Flake: ref(r), Release: "v" + strings.TrimPrefix(r.PathValue("number"), "v")})
	if err != nil {
		return err
	}
	var systems []string // that images can be built of
	for _, u := range f.Doc.Units {
		if u.Kind == model.NixOS {
			systems = append(systems, u.Ref())
		}
	}
	s.flakeView(w, r, "release", x.Tag+" · "+f.Ref(), f, data{"R": x, "Diff": diffLines(x.Diff), "Systems": systems, "Images": known.Images})
	return nil
}

func (s *Server) history(w http.ResponseWriter, r *http.Request) error {
	f, err := s.flake(r, "history")
	if err != nil {
		return err
	}
	h, err := run[*app.HistoryResult](s, r, "list_history", app.HistoryRequest{Flake: ref(r), Limit: 200})
	if err != nil {
		return err
	}
	s.flakeView(w, r, "history", "History · "+f.Ref(), f, data{"H": h})
	return nil
}

func (s *Server) flakeSettings(w http.ResponseWriter, r *http.Request) error {
	f, err := s.flake(r, "settings")
	if err != nil {
		return err
	}
	if !f.Editable {
		return &app.Problem{Code: app.Forbidden, Message: "only the owner can change this flake"}
	}
	mirrors, err := run[*app.MirrorList](s, r, "list_mirrors", app.FlakeRef{Flake: ref(r)})
	if err != nil {
		return err
	}
	connections, err := run[*app.ConnectionList](s, r, "list_connections", data{})
	if err != nil {
		return err
	}
	var connected, connectable []app.Connection
	for _, c := range connections.Connections {
		if c.Push {
			connected = append(connected, c)
		} else if c.Mirrors {
			connectable = append(connectable, c)
		}
	}
	var others []known.Flake // that are not an input yet
	for _, k := range catalog.SearchFlakes("", "") {
		if !slices.ContainsFunc(f.Doc.Inputs, func(in model.Input) bool { return in.Name == k.Name }) {
			others = append(others, k)
		}
	}
	var exposed []string
	if f.Visibility != store.Public { // it can still become visible to more people
		if exposed, err = s.app.Exposed(r.Context(), f.Flake); err != nil {
			return err
		}
	}
	doc, _ := json.MarshalIndent(f.Doc, "", "  ")
	s.flakeView(w, r, "flake-settings", "Settings · "+f.Ref(), f, data{"Mirrors": mirrors.Mirrors, "Connected": connected, "Connectable": connectable, "Channels": known.Channels(), "Systems": model.Systems,
		"Categories": known.FlakeCategories, "Known": others, "JSON": string(doc), "Exposed": exposed, "File": r.FormValue("file")})
	return nil
}

// back is where to go after an action on a flake.
func back(r *http.Request, otherwise string) string {
	to := r.FormValue("back")
	if base := "/" + ref(r); to == base || strings.HasPrefix(to, base+"/") || strings.HasPrefix(to, base+"?") {
		return to
	}
	return otherwise
}

// apply performs changes that the page brought along, such as fixes.
func (s *Server) apply(w http.ResponseWriter, r *http.Request) error {
	var changes []model.Change
	if err := decode(r.FormValue("changes"), &changes); err != nil {
		return err
	}
	res, err := run[*app.EditResult](s, r, "edit_flake", app.EditRequest{Flake: ref(r), Changes: changes})
	if err != nil {
		return err
	}
	sayResult(w, res)
	return leave(w, r, back(r, "/"+ref(r)))
}

func patch(v any) json.RawMessage {
	b, _ := json.Marshal(v)
	return b
}

// act performs the other actions of the pages.
func (s *Server) act(w http.ResponseWriter, r *http.Request) error {
	name, base := ref(r), "/"+ref(r)
	id, _ := strconv.ParseInt(r.FormValue("id"), 10, 64)
	job := func(j *app.JobView, err error) error {
		if err != nil {
			return err
		}
		return leave(w, r, fmt.Sprintf("/jobs/%d", j.ID))
	}
	edit := func(to string, changes ...model.Change) error {
		res, err := run[*app.EditResult](s, r, "edit_flake", app.EditRequest{Flake: name, Changes: changes})
		if err != nil {
			return err
		}
		sayResult(w, res)
		return leave(w, r, to)
	}
	switch what := r.PathValue("what"); what {
	case "check":
		return job(run[*app.JobView](s, r, "check_flake", app.CheckRequest{Flake: name, Until: app.Level(r.FormValue("until")), Units: r.Form["unit"], Release: r.FormValue("release")}))
	case "fix":
		res, err := run[*app.VetResult](s, r, "fix_flake", app.FlakeRef{Flake: name})
		if err != nil {
			return err
		}
		if len(res.Fixed) == 0 {
			say(w, "", "Nothing could be fixed without your decision.")
		} else {
			say(w, "success", "Fixed:\n\n- %s\n\nThe [history](%s/history) goes back to how it was.", strings.Join(res.Fixed[:min(12, len(res.Fixed))], "\n- "), base)
		}
		return leave(w, r, back(r, base+"/checks"))
	case "update":
		return job(run[*app.JobView](s, r, "update_lock", app.LockRequest{Flake: name, Inputs: r.Form["input"], Until: app.Level(r.FormValue("until"))}))
	case "release":
		return job(run[*app.JobView](s, r, "create_release", app.ReleaseRequest{Flake: name, Notes: strings.TrimSpace(r.FormValue("notes")), Until: app.Level(r.FormValue("until")), Force: r.FormValue("force") != ""}))
	case "image":
		return job(run[*app.JobView](s, r, "build_image", app.ImageRequest{Flake: name, Unit: r.FormValue("unit"), Format: r.FormValue("format"), Release: r.FormValue("release")}))
	case "fork":
		f, err := run[*app.FlakeView](s, r, "fork_flake", app.ForkRequest{Flake: name, Name: strings.TrimSpace(r.FormValue("name"))})
		if err != nil {
			return err
		}
		say(w, "success", "This is your own copy of %s. Change what you like.", name)
		return leave(w, r, "/"+f.Ref())
	case "restore":
		res, err := run[*app.EditResult](s, r, "restore_flake", app.RestoreRequest{Flake: name, Rev: number(r, "rev")})
		if err != nil {
			return err
		}
		sayResult(w, res)
		return leave(w, r, base+"/history")
	case "share":
		if _, err := run[*app.ShareResult](s, r, "share_flake", app.ShareRequest{Flake: name, Visibility: store.Visibility(r.FormValue("visibility")), NewLink: r.FormValue("new_link") != "", Passwords: r.FormValue("accept_passwords") != ""}); err != nil {
			return err
		}
		say(w, "success", "%s", map[string]string{"public": "Everybody who reaches this server can see the flake now. They get its latest release.", "unlisted": "Whoever has the secret link can see the flake now. They get its latest release.",
			"private": "Only you can see the flake now."}[r.FormValue("visibility")])
		return leave(w, r, base+"/settings#sharing")
	case "mirror":
		m, err := run[*store.Mirror](s, r, "add_mirror", app.MirrorRequest{Flake: name, URL: strings.TrimSpace(r.FormValue("url")), Username: strings.TrimSpace(r.FormValue("username")),
			Token: strings.TrimSpace(r.FormValue("token")), Manual: r.FormValue("auto") == "", OwnLogin: r.FormValue("own_login") != ""})
		if err != nil {
			return err
		}
		if m.PublicKey != "" {
			say(w, "warn", "Added the mirror. Add this key to the repository as a deploy key with write access:\n\n`%s`", m.PublicKey)
		} else {
			say(w, "success", "Added the mirror %s.", m.URL)
		}
		return leave(w, r, base+"/settings#mirrors")
	case "mirror-create":
		m, err := run[*store.Mirror](s, r, "create_mirror", app.NewMirror{Flake: name, Service: hosting.ID(r.FormValue("service")), Repository: strings.TrimSpace(r.FormValue("repository")),
			Public: r.FormValue("public") != "", Manual: r.FormValue("auto") == ""})
		if err != nil {
			return err
		}
		say(w, "success", "Created the repository %s.", m.URL)
		if f, err := run[*app.FlakeView](s, r, "get_flake", app.FlakeRef{Flake: name}); err != nil {
			return err
		} else if f.Releases == 0 {
			return leave(w, r, base+"/settings#mirrors")
		}
		return job(run[*app.JobView](s, r, "push_mirror", app.PushRequest{Flake: name, ID: m.ID}))
	case "mirror-push":
		return job(run[*app.JobView](s, r, "push_mirror", app.PushRequest{Flake: name, ID: id, Force: r.FormValue("force") != ""}))
	case "mirror-remove":
		if _, err := run[app.Done](s, r, "remove_mirror", app.MirrorRef{Flake: name, ID: id}); err != nil {
			return err
		}
		say(w, "success", "Removed the mirror. The repository itself is untouched.")
		return leave(w, r, base+"/settings#mirrors")
	case "free":
		d, err := run[app.Done](s, r, "delete_results", app.ResultsRequest{Flake: name, History: r.FormValue("history") != ""})
		if err != nil {
			return err
		}
		say(w, "success", "%s.", d.Done)
		return leave(w, r, base+"/settings")
	case "delete":
		_, short, _ := strings.Cut(name, "/")
		if r.FormValue("confirm") != short {
			return &app.Problem{Code: app.Invalid, Message: "type " + short + " to confirm that the flake will be deleted"}
		}
		if _, err := run[app.Done](s, r, "delete_flake", app.FlakeRef{Flake: name}); err != nil {
			return err
		}
		say(w, "success", "Deleted %s.", name)
		return leave(w, r, "/")
	case "general":
		p := map[string]any{"description": strings.TrimSpace(r.FormValue("description")), "channel": r.FormValue("channel"), "allow_unfree": r.FormValue("allow_unfree") != "",
			"systems": append([]string{}, r.Form["system"]...), "tags": append([]string{}, r.Form["tag"]...), "insecure_packages": append([]string{}, lines(r.FormValue("insecure"))...)}
		to := base
		if n := strings.TrimSpace(r.FormValue("name")); n != "" {
			p["name"] = n
			owner, _, _ := strings.Cut(name, "/")
			to = "/" + owner + "/" + n
		}
		return edit(to+"/settings", model.Change{Do: "patch_flake", Patch: patch(p)})
	case "readme":
		text := strings.ReplaceAll(r.FormValue("readme"), "\r\n", "\n")
		if strings.TrimSpace(text) == "" {
			return edit(base, model.Change{Do: "patch_flake", Patch: patch(map[string]any{"readme": nil})})
		}
		return edit(base, model.Change{Do: "patch_flake", Patch: patch(map[string]any{"readme": text})})
	case "json":
		var doc map[string]json.RawMessage
		if err := decode(r.FormValue("json"), &doc); err != nil {
			return err
		}
		return s.replace(w, r, doc)
	case "input":
		return edit(base+"/settings#inputs", model.Change{Do: "add_input", Name: strings.TrimSpace(r.FormValue("name")), URL: strings.TrimSpace(r.FormValue("url")), Follows: lines(r.FormValue("follows"))})
	case "input-remove":
		return edit(base+"/settings#inputs", model.Change{Do: "remove_input", Name: r.FormValue("name")})
	case "file":
		return s.writeFile(w, r)
	case "file-remove":
		return edit(back(r, base+"/code"), model.Change{Do: "delete_file", Unit: "flake", Path: r.FormValue("path")})
	case "unit":
		u := model.NewUnit(model.Kind(r.FormValue("kind")), strings.TrimSpace(r.FormValue("name")), model.Kind(r.FormValue("target")))
		return edit(base+"/"+u.Ref(), model.Change{Do: "add_unit", New: u})
	case "unit-remove":
		return edit(base, model.Change{Do: "remove_unit", Unit: r.FormValue("unit")})
	default:
		return &app.Problem{Code: app.NotFound, Message: "there is no action " + what}
	}
}

// replace puts a document in the place of the whole flake.
func (s *Server) replace(w http.ResponseWriter, r *http.Request, doc map[string]json.RawMessage) error {
	f, err := run[*app.FlakeView](s, r, "get_flake", app.FlakeRef{Flake: ref(r)})
	if err != nil {
		return err
	}
	var units []*model.Unit
	if err := decode(string(or(doc["units"], "[]")), &units); err != nil {
		return err
	}
	var changes []model.Change
	for _, u := range f.Doc.Units {
		changes = append(changes, model.Change{Do: "remove_unit", Unit: u.Ref()})
	}
	delete(doc, "units")
	// Fields that are missing in the document are removed.
	now, _ := json.Marshal(f.Doc)
	var old map[string]json.RawMessage
	json.Unmarshal(now, &old)
	for k := range old {
		if _, ok := doc[k]; !ok && k != "units" && k != "name" {
			doc[k] = json.RawMessage("null")
		}
	}
	changes = append(changes, model.Change{Do: "patch_flake", Patch: patch(doc)})
	for _, u := range units {
		changes = append(changes, model.Change{Do: "add_unit", New: u})
	}
	res, err := run[*app.EditResult](s, r, "edit_flake", app.EditRequest{Flake: ref(r), Changes: changes, Rev: number(r, "rev")})
	if err != nil {
		return err
	}
	res.Done = []string{"Replaced the document of the flake."}
	sayResult(w, res)
	return leave(w, r, "/"+res.Flake)
}

func or(v json.RawMessage, otherwise string) json.RawMessage {
	if len(v) == 0 {
		return json.RawMessage(otherwise)
	}
	return v
}

// extends lists the wizards that can add to a unit.
func extends(flake string, u *model.Unit) []cards {
	return wizards("?"+url.Values{"flake": {flake}, "unit": {u.Ref()}}.Encode(), func(w *wizard.Wizard) bool { return w.Extends && w.Kind == u.Kind })
}
