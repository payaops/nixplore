package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	"nixplore/internal/app"
	"nixplore/internal/gen"
	"nixplore/internal/known"
	"nixplore/internal/model"
	"nixplore/internal/secret"
	"nixplore/internal/store"
	"nixplore/internal/vet"
	"nixplore/internal/wizard"
)

func (s *Server) wizardRoutes(m *http.ServeMux) {
	s.on(m, "GET /wizards/{id}", s.wizardPage)
	s.on(m, "POST /wizards/{id}", s.wizardForm)
}

// draft is a wizard that somebody is filling in. The page carries it along;
// the server remembers it too, so that reloading and going back work.
type draft struct {
	ID        string         `json:"-"`
	Wizard    string         `json:"-"`
	User      int64          `json:"-"`
	Used      time.Time      `json:"-"`
	Answers   wizard.Answers `json:"answers"`
	Step      string         `json:"step"`
	Flake     string         `json:"flake,omitempty"` // with the unit that is extended, or the flake to add to
	Unit      string         `json:"unit,omitempty"`
	Advanced  bool           `json:"advanced,omitempty"`
	New       bool           `json:"new"` // make a new flake
	Name      string         `json:"name,omitempty"`
	Channel   string         `json:"channel,omitempty"`
	File      string         `json:"file,omitempty"`      // shown in the preview
	Inspected string         `json:"inspected,omitempty"` // address of a project that was looked at
	Notes     []string       `json:"notes,omitempty"`
}

type drafts struct {
	mu   sync.Mutex
	list map[string]draft
}

const maxDrafts = 500

func (d *drafts) put(x *draft) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.list == nil {
		d.list = map[string]draft{}
	}
	if _, ok := d.list[x.ID]; !ok && len(d.list) >= maxDrafts {
		oldest := ""
		for id, y := range d.list {
			if oldest == "" || y.Used.Before(d.list[oldest].Used) {
				oldest = id
			}
		}
		delete(d.list, oldest)
	}
	x.Used = time.Now()
	copied := *x
	copied.Answers = x.Answers.With(nil)
	d.list[x.ID] = copied
}

func (d *drafts) get(id, wizard string, user int64) *draft {
	d.mu.Lock()
	defer d.mu.Unlock()
	x, ok := d.list[id]
	if !ok || x.Wizard != wizard || x.User != user {
		return nil
	}
	x.Answers = x.Answers.With(nil)
	return &x
}

func (d *drafts) drop(id string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	delete(d.list, id)
}

const review = "review" // the last step

// fromTop shows another step from its beginning. The same step, drawn again
// after an answer, stays where it is.
const fromTop = "outerHTML show:window:top"

// field is a question on the page.
type field struct {
	wizard.Field
	Value   string
	Values  []string
	Problem string
	Items   []known.Item // for lists with labels
	Suggest []known.Item // for lists that also accept something else
	Set     bool         // a password that was entered before
	Groups  []choices
	Release string // for the search of packages
}

type choices struct {
	Title   string
	Choices []wizard.Choice
}

// Name is the name of the input.
func (f field) Name() string { return "a." + f.ID }

// Has reports whether a choice is selected.
func (f field) Has(v string) bool {
	if f.Type == wizard.Multi {
		return slices.Contains(f.Values, v)
	}
	return f.Value == v
}

// Compact reports whether the choices need no further explanation.
func (f field) Compact() bool {
	return !slices.ContainsFunc(f.Choices, func(c wizard.Choice) bool { return c.Help != "" })
}

type step struct {
	ID, Title, State string
	N                int
}

// preview is the code a wizard would write.
type preview struct {
	Files    []gen.File
	File     gen.File
	Note     string
	Findings []vet.Finding
}

type wizardPage struct {
	*app.WizardView
	Icon     string
	D        *draft
	State    string
	Steps    []step
	Step     *wizard.Step
	Fields   []field
	Shown    string // ids of the questions on this page
	Review   bool
	First    bool
	Preview  preview
	Flakes   []app.FlakeSummary
	Channels []known.Channel
	Summary  []line
	Failed   map[string]string // step to what is wrong with it
	Done     *app.RunWizardResult
	Use      data // how to use the result, for deploy-way
}

// line is an answer in the summary.
type line struct{ Step, StepTitle, Label, Value string }

func (s *Server) wizardPage(w http.ResponseWriter, r *http.Request) error {
	if err := needUser(r); err != nil {
		return err
	}
	id := r.PathValue("id")
	if _, err := run[*app.WizardView](s, r, "get_wizard", data{"wizard": id}); err != nil {
		return err
	}
	user := app.ActorFrom(r.Context()).User.ID
	d := s.drafts.get(r.FormValue("d"), id, user)
	if d == nil {
		d = &draft{ID: secret.Token("")[:12], Wizard: id, User: user, Answers: wizard.Answers{}, Flake: r.FormValue("flake"), Unit: r.FormValue("unit"), Channel: known.DefaultChannel()}
		d.New = d.Flake == ""
		s.drafts.put(d)
		q := url.Values{"d": {d.ID}}
		http.Redirect(w, r, "/wizards/"+id+"?"+q.Encode(), http.StatusSeeOther)
		return nil
	}
	if to := r.FormValue("step"); to != "" {
		d.Step = to
	}
	p, err := s.wizard(r, d, nil)
	if err != nil {
		return err
	}
	v := s.view(w, r, p.Title, p)
	v.Wide, v.Nav = true, "new"
	s.page(w, http.StatusOK, "wizard", v)
	return nil
}

// wizard prepares the page for a draft. problems says what was wrong with
// the answers that were just given.
func (s *Server) wizard(r *http.Request, d *draft, problems map[string]string) (*wizardPage, error) {
	in := app.WizardRequest{Wizard: d.Wizard, Answers: d.Answers, Advanced: d.Advanced}
	if d.Unit != "" {
		in.Flake, in.Unit = d.Flake, d.Unit
	}
	v, err := run[*app.WizardView](s, r, "get_wizard", in)
	if err != nil {
		return nil, err
	}
	w, err := wizard.Get(d.Wizard)
	if err != nil {
		return nil, err
	}
	p := &wizardPage{WizardView: v, Icon: w.Icon, D: d, Channels: known.Channels(), Failed: map[string]string{}}
	at := slices.IndexFunc(v.Steps, func(x wizard.Step) bool { return x.ID == d.Step })
	if d.Step == review {
		at = len(v.Steps)
	} else if at < 0 {
		at, d.Step = 0, v.Steps[0].ID
	}
	p.First, p.Review = at == 0, d.Step == review
	for i, x := range v.Steps {
		st := step{ID: x.ID, Title: x.Title, N: i + 1}
		switch {
		case i == at:
			st.State = "now"
		case i < at:
			st.State = "past"
		}
		for _, f := range x.Fields {
			if why := v.Problems[f.ID]; why != "" && i < at {
				p.Failed[x.ID] = why
				st.State = "bad"
			}
			if p.Review {
				if text := shown(f, v.Answers); text != "" {
					p.Summary = append(p.Summary, line{x.ID, x.Title, f.Label, text})
				}
			}
		}
		p.Steps = append(p.Steps, st)
	}
	last := step{ID: review, Title: "Review", N: len(v.Steps) + 1}
	if p.Review {
		last.State = "now"
	} else {
		x := v.Steps[at]
		p.Step = &x
		var ids []string
		for _, f := range x.Fields {
			g := newField(f, v.Answers)
			g.Release = d.Channel
			if g.Problem = problems[f.ID]; g.Problem == "" && d.Answers.Str(f.ID) != "" {
				g.Problem = v.Problems[f.ID] // a wrong answer, but not one that is still missing
			}
			p.Fields, ids = append(p.Fields, g), append(ids, f.ID)
		}
		p.Shown = strings.Join(ids, ",")
	}
	p.Steps = append(p.Steps, last)
	if d.Unit == "" {
		l, err := run[app.FlakeList](s, r, "list_flakes", data{"limit": 200})
		if err != nil {
			return nil, err
		}
		p.Flakes = l.Flakes
		if p.Review && d.Name == "" {
			d.Name = freeName(d, v.Answers, l.Flakes)
		}
	}
	p.Preview = s.preview(r, d, v)
	state, err := json.Marshal(d)
	if err != nil {
		return nil, err
	}
	p.State = string(state)
	return p, nil
}

// freeName suggests a name for a new flake.
func freeName(d *draft, a wizard.Answers, mine []app.FlakeSummary) string {
	name := ""
	for _, id := range []string{"name", "host", "user"} {
		if name = model.Slug(a.Str(id)); name != "" {
			break
		}
	}
	if d.Wizard == "home" {
		name = "home"
	}
	if name == "" || name == "default" || !model.ValidName(name) {
		name = d.Wizard
	}
	free := func(n string) bool {
		return !slices.ContainsFunc(mine, func(f app.FlakeSummary) bool { return strings.HasSuffix(f.Flake, "/"+n) })
	}
	for i := 1; ; i++ {
		n := name
		if i > 1 {
			n = fmt.Sprintf("%s-%d", name, i)
		}
		if free(n) {
			return n
		}
	}
}

func newField(f wizard.Field, a wizard.Answers) field {
	g := field{Field: f, Value: a.Str(f.ID)}
	switch f.Type {
	case wizard.Multi, wizard.Packages:
		g.Values = a.List(f.ID)
	case wizard.Lines:
		g.Value = strings.Join(a.List(f.ID), "\n")
	case wizard.Password:
		g.Set, g.Value = g.Value != "", ""
	case wizard.Bool:
		// The template ticks the box for any text, so "false" must not get there.
		if g.Value = ""; a.Bool(f.ID) {
			g.Value = "true"
		}
	}
	switch f.List {
	case "locales", "licenses", "channels":
		g.Items = wizard.Items(f.List)
	case "timezones", "keyboards":
		g.Suggest = wizard.Items(f.List)
	}
	for _, c := range f.Choices {
		if len(g.Groups) == 0 || g.Groups[len(g.Groups)-1].Title != c.Group {
			g.Groups = append(g.Groups, choices{Title: c.Group})
		}
		x := &g.Groups[len(g.Groups)-1]
		x.Choices = append(x.Choices, c)
	}
	return g
}

// shown is how an answer looks in the summary.
func shown(f wizard.Field, a wizard.Answers) string {
	label := func(v string) string {
		for _, c := range f.Choices {
			if c.Value == v {
				return c.Label
			}
		}
		return v
	}
	switch f.Type {
	case wizard.Password:
		if a.Str(f.ID) == "" {
			return ""
		}
		return "set"
	case wizard.Bool:
		if a.Bool(f.ID) {
			return "yes"
		}
		return "no"
	case wizard.Multi, wizard.Packages, wizard.Lines:
		var out []string
		for _, v := range a.List(f.ID) {
			if len(v) > 60 {
				v = v[:60] + "…"
			}
			out = append(out, label(v))
		}
		return strings.Join(out, ", ")
	case wizard.Long:
		text, _, more := strings.Cut(strings.TrimSpace(a.Str(f.ID)), "\n")
		if more {
			text += " …"
		}
		return text
	}
	return label(a.Str(f.ID))
}

// examples stand in for answers that are still missing, so that the preview
// shows complete code from the start.
var examples = map[string]any{
	"host": "my-computer", "user": "sam", "domain": "app.example.org", "email": "you@example.org", "script": "echo hello", "formats": []string{"iso"}, "name": "example",
	"password": "$y$j9T$PreviewPreviewPreview..$aTPSVlGrXYbyRTd0xzPREVIEWPREVIEWPREVIEWpre.",
	"port":     "3000", "image": "docker.io/library/nginx:1.29", "command": "server", "source": "github:owner/project",
	"directory": "/srv/app", "package": "hello", "disk_device": "/dev/nvme0n1",
}

func (s *Server) preview(r *http.Request, d *draft, v *app.WizardView) preview {
	in := app.RunWizardRequest{Wizard: d.Wizard, Answers: v.Answers.With(nil), DryRun: true, Create: true, Unit: d.Unit, Channel: d.Channel, Flake: d.Flake}
	if d.New {
		in.Flake = "preview-" + d.ID
		if model.ValidName(d.Name) && d.Step == review {
			in.Flake = d.Name
		}
	}
	// What other questions depend on is not an answer.
	if w, err := wizard.Get(d.Wizard); err == nil {
		known := map[string]bool{}
		for _, st := range w.Steps {
			for _, f := range st.Fields {
				known[f.ID] = true
			}
		}
		for id := range in.Answers {
			if !known[id] {
				delete(in.Answers, id)
			}
		}
	}
	var missing []string
	for id := range v.Problems {
		missing = append(missing, id)
		if x, ok := examples[id]; ok {
			in.Answers[id] = x
		} else {
			delete(in.Answers, id)
		}
	}
	res, err := run[*app.RunWizardResult](s, r, "run_wizard", in)
	if p := app.Describe(err); err != nil {
		if len(missing) > 0 && p.Fields != nil {
			return preview{Note: "The code appears here as soon as the questions are answered."}
		}
		return preview{Note: strings.ToUpper(p.Message[:1]) + p.Message[1:]}
	}
	tree, err := gen.Generate(res.Doc)
	if err != nil {
		return preview{Note: err.Error()}
	}
	u, err := res.Doc.Find(res.Unit)
	if err != nil {
		return preview{Note: err.Error()}
	}
	out := preview{}
	if len(missing) > 0 {
		out.Note = "Some values are examples until you answer the questions."
	}
	out.Files, out.File = unitFiles(tree, res.Doc, u, d.File)
	for _, f := range s.app.Findings(r.Context(), res.Doc) {
		if f.Unit == res.Unit && len(missing) == 0 {
			out.Findings = append(out.Findings, f)
		}
	}
	return out
}

// unitFiles returns the files that belong to a unit, its own first, and the
// one to show.
func unitFiles(tree gen.Tree, doc *model.Flake, u *model.Unit, want string) ([]gen.File, gen.File) {
	var out []gen.File
	add := func(keep func(string) bool) {
		for _, f := range tree {
			if keep(f.Path) && !slices.ContainsFunc(out, func(x gen.File) bool { return x.Path == f.Path }) {
				out = append(out, f)
			}
		}
	}
	dir := gen.Dir(u)
	add(func(p string) bool {
		return strings.HasPrefix(p, dir+"/") && (strings.HasSuffix(p, "/default.nix") || strings.HasSuffix(p, "/package.nix"))
	})
	add(func(p string) bool { return p == dir+".nix" || strings.HasPrefix(p, dir+"/") })
	for _, h := range u.Homes {
		if x := doc.Unit(model.Home, h); x != nil {
			add(func(p string) bool { return p == gen.Dir(x)+".nix" || strings.HasPrefix(p, gen.Dir(x)+"/") })
		}
	}
	add(func(p string) bool { return p == "flake.nix" })
	if len(out) == 0 {
		return nil, gen.File{}
	}
	for _, f := range out {
		if f.Path == want {
			return out, f
		}
	}
	return out, out[0]
}

// wizardForm takes the answers of a step.
func (s *Server) wizardForm(w http.ResponseWriter, r *http.Request) error {
	if err := needUser(r); err != nil {
		return err
	}
	id := r.PathValue("id")
	wiz, err := wizard.Get(id)
	if err != nil {
		return &app.Problem{Code: app.NotFound, Message: err.Error()}
	}
	d := &draft{}
	if err := decode(r.FormValue("state"), d); err != nil {
		return err
	}
	if d.Answers == nil {
		d.Answers = wizard.Answers{}
	}
	d.ID, d.Wizard, d.User = r.FormValue("d"), id, app.ActorFrom(r.Context()).User.ID
	if len(d.ID) != 12 {
		return &app.Problem{Code: app.Invalid, Message: "the form is not complete, start the wizard again"}
	}
	if err := s.takeAnswers(r, wiz, d); err != nil {
		return err
	}
	if v, ok := r.Form["file"]; ok {
		d.File = v[0]
	}
	if r.FormValue("target") != "" { // the review
		d.New = r.FormValue("target") == "new"
		if d.Name = strings.TrimSpace(r.FormValue("name")); !d.New {
			d.Flake = r.FormValue("flake")
		}
		if c := r.FormValue("channel"); c != "" {
			d.Channel = c
		}
	}

	before := d.Step
	problems := map[string]string{}
	do, arg, _ := strings.Cut(r.FormValue("go"), ":")
	switch do {
	case "advanced":
		d.Advanced = !d.Advanced
	case "step":
		d.Step = arg
	case "back", "next":
		if do == "next" {
			if err := s.inspect(r, d); err != nil {
				problems["url"] = app.Describe(err).Message
			}
		}
		v, err := s.wizard(r, d, nil)
		if err != nil {
			return err
		}
		at := slices.IndexFunc(v.Steps, func(x step) bool { return x.ID == d.Step })
		if do == "next" && v.Step != nil {
			for _, f := range v.Step.Fields {
				if why := v.Problems[f.ID]; why != "" {
					problems[f.ID] = why
				}
			}
		}
		if len(problems) == 0 {
			if do == "back" {
				at--
			} else {
				at++
			}
			d.Step = v.Steps[max(0, min(at, len(v.Steps)-1))].ID
		}
	case "finish":
		in := app.RunWizardRequest{Wizard: id, Flake: d.Flake, Unit: d.Unit, Answers: d.Answers, Channel: d.Channel}
		if d.New {
			in.Flake, in.Create = d.Name, true
			if d.Name == "" {
				return &app.Problem{Code: app.Invalid, Message: "enter a name for the flake"}
			}
			if _, err := run[*app.FlakeView](s, r, "get_flake", app.FlakeRef{Flake: d.Name}); err == nil {
				return &app.Problem{Code: app.Conflict, Message: "you already have a flake named " + d.Name + ". Choose another name, or add to that flake"}
			}
		}
		res, err := run[*app.RunWizardResult](s, r, "run_wizard", in)
		if err != nil {
			return s.wizardFailed(r, d, err)
		}
		s.drafts.drop(d.ID)
		p := &wizardPage{WizardView: &app.WizardView{WizardSummary: app.WizardSummary{ID: wiz.ID, Title: wiz.Title}}, Icon: wiz.Icon, D: d, Done: res}
		// The page Deploy shows the same advice, so a reload loses nothing.
		at := "/" + res.Flake + "/deploy/" + res.Unit + "?release=draft"
		if p.Use, err = s.howToUse(r, res); err != nil {
			return err
		}
		w.Header().Set("HX-Push-Url", at)
		w.Header().Set("HX-Reswap", fromTop)
		s.showWizard(w, r, p)
		return nil
	}
	s.drafts.put(d)
	p, err := s.wizard(r, d, problems)
	if err != nil {
		return err
	}
	if d.Step != before {
		w.Header().Set("HX-Push-Url", "/wizards/"+id+"?"+url.Values{"d": {d.ID}, "step": {d.Step}}.Encode())
		w.Header().Set("HX-Reswap", fromTop)
	}
	s.showWizard(w, r, p)
	return nil
}

// howToUse collects what the end of a wizard says about using the result.
func (s *Server) howToUse(r *http.Request, res *app.RunWizardResult) (data, error) {
	plan, err := run[*app.Plan](s, r, "plan_deployment", app.PlanRequest{Flake: res.Flake, Unit: res.Unit, Release: "draft"})
	if err != nil {
		return nil, err
	}
	who := app.ActorFrom(r.Context())
	f, err := run[*app.FlakeView](s, r, "get_flake", app.FlakeRef{Flake: res.Flake})
	if err != nil {
		return nil, err
	}
	kind, _, _ := strings.Cut(plan.Unit, "/")
	d := data{"P": plan, "At": "/" + res.Flake + "/deploy/" + plan.Unit, "Release": "draft", "Pinned": plan.Release, "Images": known.Images, "Open": plan.Best, "Kind": model.Kind(kind), "Apart": s.app.Builds != nil}
	return data{"D": d, "F": &flakePage{FlakeView: f, Base: "/" + res.Flake, LoggedIn: true, Local: who.Local}, "Way": plan.Recommended(), "Can": who.Allowed(store.BuildScope)}, nil
}

func (s *Server) showWizard(w http.ResponseWriter, r *http.Request, p *wizardPage) {
	if r.Header.Get("HX-Request") != "" && r.Header.Get("HX-Boosted") == "" {
		s.piece(w, p, "wizard")
		return
	}
	v := s.view(w, r, p.Title, p)
	v.Wide, v.Nav = true, "new"
	s.page(w, http.StatusOK, "wizard", v)
}

// wizardFailed names the question and its step instead of an id.
func (s *Server) wizardFailed(r *http.Request, d *draft, err error) error {
	p := app.Describe(err)
	if len(p.Fields) == 0 {
		return err
	}
	v, e := run[*app.WizardView](s, r, "get_wizard", app.WizardRequest{Wizard: d.Wizard, Answers: d.Answers, Advanced: true})
	if e != nil {
		return err
	}
	var out []string
	for _, st := range v.Steps {
		for _, f := range st.Fields {
			if why := p.Fields[f.ID]; why != "" {
				out = append(out, fmt.Sprintf("%s, %s: %s", st.Title, f.Label, why))
			}
		}
	}
	if len(out) == 0 {
		return err
	}
	return &app.Problem{Code: app.Invalid, Message: strings.Join(out, "; ")}
}

// takeAnswers reads the questions of the page into the draft. Answers that
// equal the default are left out, so that defaults still follow other
// answers.
func (s *Server) takeAnswers(r *http.Request, wiz *wizard.Wizard, d *draft) error {
	ids := lines(r.FormValue("shown"))
	filled := wiz.Fill(d.Answers)
	for _, st := range wiz.Steps {
		for _, f := range st.Fields {
			if !slices.Contains(ids, f.ID) {
				continue
			}
			given := r.Form["a."+f.ID]
			first := ""
			if len(given) > 0 {
				first = given[0]
			}
			var v any
			switch f.Type {
			case wizard.Bool:
				v = first != ""
			case wizard.Multi, wizard.Packages:
				v = append([]string{}, given...)
			case wizard.Lines, wizard.Long:
				v = strings.ReplaceAll(first, "\r\n", "\n")
			case wizard.Password:
				if r.FormValue("clear."+f.ID) != "" {
					delete(d.Answers, f.ID)
					continue
				}
				if first == "" {
					continue // keep the one from before
				}
				h, err := secret.HashPassword(first)
				if err != nil {
					return err
				}
				v = h
			default:
				v = strings.TrimSpace(first)
			}
			preset := f.Preset(filled)
			if same(f, v, preset) {
				delete(d.Answers, f.ID)
			} else {
				d.Answers[f.ID] = v
			}
		}
	}
	return nil
}

// same compares an answer from a form with a default.
func same(f wizard.Field, v, preset any) bool {
	a, b := wizard.Answers{"x": v}, wizard.Answers{"x": preset}
	switch f.Type {
	case wizard.Bool:
		return a.Bool("x") == b.Bool("x")
	case wizard.Multi, wizard.Packages, wizard.Lines:
		return reflect.DeepEqual(a.List("x"), b.List("x"))
	}
	return a.Str("x") == b.Str("x")
}

// inspect looks at a project to answer the questions about it.
func (s *Server) inspect(r *http.Request, d *draft) error {
	address := d.Answers.Str("url")
	if d.Wizard != "package" || address == "" || address == d.Inspected {
		return nil
	}
	res, err := run[*app.SourceResult](s, r, "inspect_source", app.SourceRequest{Address: address})
	if err != nil {
		if p := app.Describe(err); p.Code == app.NotFound || p.Code == app.Invalid {
			return err
		}
		d.Inspected, d.Notes = address, []string{"The project could not be looked at, so check the answers yourself: " + app.Describe(err).Message}
		return nil
	}
	d.Inspected, d.Notes = address, res.Notes
	for id, v := range res.Answers {
		d.Answers[id] = v
	}
	return nil
}
