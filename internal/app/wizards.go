package app

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"strings"

	"nixplore/internal/forge"
	"nixplore/internal/model"
	"nixplore/internal/store"
	"nixplore/internal/vet"
	"nixplore/internal/wizard"
)

func init() {
	register(Op{Name: "list_wizards", Title: "List wizards", Group: "Wizards", Use: "wizard list", Idempotent: true,
		Description: "Lists the wizards. Each turns a few answers into a working configuration: desktops and window managers, servers, web applications with " +
			"a database behind a web server, images, development shells, packages, Home Manager, macOS and other Linux distributions."}, (*App).ListWizards)
	register(Op{Name: "get_wizard", Title: "Show the questions of a wizard", Group: "Wizards", Use: "wizard show WIZARD", Idempotent: true,
		Description: "Lists the questions of a wizard with their choices and defaults. Pass answers to see only the questions that apply to them."}, (*App).GetWizard)
	register(Op{Name: "run_wizard", Title: "Run a wizard", Group: "Wizards", Use: "wizard run WIZARD FLAKE", Scope: store.WriteScope, Open: true,
		Description: "Creates a configuration from answers and adds it to a flake. Questions without an answer keep their default. With unit it extends an existing " +
			"configuration, for example by one more web application on the same server. Passwords are stored as a hash."}, (*App).RunWizard)
	register(Op{Name: "inspect_source", Title: "Find out how to package a project", Group: "Wizards", Use: "inspect ADDRESS", Idempotent: true, Open: true,
		Description: "Looks at a project on GitHub, GitLab, Codeberg, PyPI, crates.io or npm, or at a download, and works out a package recipe. " +
			"run_wizard with the package wizard and only the url does the same and adds the package."}, (*App).InspectSource)
}

// WizardSummary is an entry of the list of wizards.
type WizardSummary struct {
	ID      string     `json:"id"`
	Title   string     `json:"title"`
	Summary string     `json:"summary"`
	Group   string     `json:"group"`
	Kind    model.Kind `json:"kind" jsonschema:"kind of unit it creates"`
	Extends bool       `json:"extends" jsonschema:"whether it can add to an existing unit"`
}

// WizardList lists wizards.
type WizardList struct {
	Wizards []WizardSummary `json:"wizards"`
}

// ListWizards lists the wizards.
func (a *App) ListWizards(context.Context, none) (*WizardList, error) {
	out := &WizardList{}
	for _, w := range wizard.All() {
		out.Wizards = append(out.Wizards, WizardSummary{w.ID, w.Title, w.Summary, w.Group, w.Kind, w.Extends})
	}
	return out, nil
}

// WizardRequest names a wizard.
type WizardRequest struct {
	Wizard   string         `json:"wizard" jsonschema:"id of the wizard, see list_wizards"`
	Answers  wizard.Answers `json:"answers,omitempty" jsonschema:"answers so far, by the id of the question"`
	Flake    string         `json:"flake,omitempty" jsonschema:"flake with the unit to extend"`
	Unit     string         `json:"unit,omitempty" jsonschema:"existing unit to extend; its web server, address for certificates and account are not asked again"`
	Advanced bool           `json:"advanced,omitempty" jsonschema:"also list questions that most people leave at their default"`
}

// WizardView shows the questions that apply.
type WizardView struct {
	WizardSummary
	Steps    []wizard.Step      `json:"steps"`
	Answers  wizard.Answers     `json:"answers" jsonschema:"your answers, completed with the defaults"`
	Problems wizard.FieldErrors `json:"problems,omitempty" jsonschema:"answers that are missing or wrong"`
	Hidden   int                `json:"advanced_questions,omitempty" jsonschema:"number of questions that are only shown with advanced"`
}

func findWizard(id string) (*wizard.Wizard, error) {
	w, err := wizard.Get(id)
	if err != nil {
		var ids []string
		for _, w := range wizard.All() {
			ids = append(ids, w.ID)
		}
		return nil, problem(NotFound, "there is no wizard %q, expected one of: %s", id, strings.Join(ids, ", "))
	}
	return w, nil
}

// GetWizard shows the questions of a wizard.
func (a *App) GetWizard(ctx context.Context, in WizardRequest) (*WizardView, error) {
	w, err := findWizard(in.Wizard)
	if err != nil {
		return nil, err
	}
	if bad := w.Unknown(in.Answers); len(bad) > 0 {
		return nil, problem(Invalid, "the %s wizard does not ask for %s", w.ID, strings.Join(bad, ", "))
	}
	start := wizard.Answers{}
	if in.Unit != "" {
		f, err := a.own(ctx, in.Flake)
		if err != nil {
			return nil, err
		}
		if start, err = w.Start(f.Doc, in.Unit); err != nil {
			return nil, err
		}
	}
	v := &WizardView{WizardSummary: WizardSummary{w.ID, w.Title, w.Summary, w.Group, w.Kind, w.Extends}, Answers: w.Fill(start.With(in.Answers)), Steps: []wizard.Step{}}
	v.Problems = w.Check(v.Answers, "")
	for _, s := range w.Steps {
		if !s.Visible(v.Answers) {
			continue
		}
		step := s
		step.Fields = nil
		for _, f := range s.Fields {
			if !f.Visible(v.Answers) {
				continue
			}
			if f.Advanced && !in.Advanced && in.Answers[f.ID] == nil {
				v.Hidden++
				continue
			}
			f.Choices, f.Default, f.Presets = f.Available(v.Answers), f.Preset(v.Answers), nil
			f.Required, f.RequiredIf = f.Needed(v.Answers), nil
			step.Fields = append(step.Fields, f)
		}
		if len(step.Fields) > 0 {
			v.Steps = append(v.Steps, step)
		}
	}
	return v, nil
}

// RunWizardRequest is a filled in wizard.
type RunWizardRequest struct {
	Wizard  string         `json:"wizard" jsonschema:"id of the wizard, see list_wizards"`
	Flake   string         `json:"flake" jsonschema:"flake to add the result to"`
	Create  bool           `json:"create,omitempty" jsonschema:"create the flake when it does not exist"`
	Unit    string         `json:"unit,omitempty" jsonschema:"existing unit to extend, such as nixos/server"`
	Channel string         `json:"channel,omitempty" jsonschema:"nixpkgs branch of a new flake"`
	Answers wizard.Answers `json:"answers,omitempty" jsonschema:"answers by the id of the question; see get_wizard"`
	DryRun  bool           `json:"dry_run,omitempty" jsonschema:"only check the answers, do not save anything"`
}

// RunWizardResult is what a wizard did.
type RunWizardResult struct {
	Flake    string        `json:"flake"`
	Rev      int           `json:"rev"`
	Unit     string        `json:"unit" jsonschema:"unit that was created or changed"`
	Added    []string      `json:"added,omitempty" jsonschema:"units that were created"`
	Next     []string      `json:"next,omitempty" jsonschema:"what to do next, in markdown"`
	New      []vet.Finding `json:"new_problems,omitempty"`
	Problems int           `json:"problems" jsonschema:"number of errors in the whole flake"`
	Notes    []string      `json:"notes,omitempty"`
	Doc      *model.Flake  `json:"-"`
}

// RunWizard applies a wizard.
func (a *App) RunWizard(ctx context.Context, in RunWizardRequest) (*RunWizardResult, error) {
	w, err := findWizard(in.Wizard)
	if err != nil {
		return nil, err
	}
	answers := maps.Clone(in.Answers)
	if answers == nil {
		answers = wizard.Answers{}
	}
	var notes []string
	if url := answers.Str("url"); w.ID == "package" && url != "" && answers["builder"] == nil {
		p, err := a.Forge.Inspect(ctx, url)
		if err != nil {
			return nil, err
		}
		notes = p.Notes
		for id, v := range wizard.FromProject(p) {
			if answers[id] == nil {
				answers[id] = v
			}
		}
	}

	f, err := a.own(ctx, in.Flake)
	fresh := false
	if err != nil {
		var p *Problem
		if !in.Create || strings.Contains(in.Flake, "/") || !errors.As(err, &p) || p.Code != NotFound {
			return nil, err
		}
		fresh = true
		doc := &model.Flake{Name: in.Flake, Channel: in.Channel}
		if err := doc.Validate(); err != nil {
			return nil, err
		}
		f = &store.Flake{Owner: ActorFrom(ctx).User.Name, Doc: doc}
	}
	next, res, err := w.Run(f.Doc, in.Unit, answers)
	if err != nil {
		return nil, err
	}
	out := &RunWizardResult{Flake: f.Ref(), Rev: f.Rev, Unit: res.Unit, Added: res.Added, Next: res.Next, Notes: notes, Doc: next}
	summary := fmt.Sprintf("%s wizard: %s", w.Title, res.Unit)
	if fresh && !in.DryRun {
		if next.Description == "" {
			if u, _ := next.Find(res.Unit); u != nil {
				next.Description = u.Description
			}
		}
		f, err := a.create(ctx, next, "", "", summary)
		if err != nil {
			return nil, err
		}
		out.Rev, out.New = f.Rev, a.Findings(ctx, f.Doc)
		out.Problems = vet.Errors(out.New)
		return out, nil
	}
	if fresh && next.Channel == "" {
		next.Channel = f.Doc.Channel
	}
	saved, err := a.save(ctx, f, next, summary, in.DryRun)
	if err != nil {
		return nil, err
	}
	out.Rev, out.New, out.Problems = saved.Rev, saved.New, saved.Problems
	return out, nil
}

// SourceRequest names a project.
type SourceRequest struct {
	Address string `json:"address" jsonschema:"address of a project or a file, such as https://github.com/owner/project"`
}

// SourceResult is a recipe.
type SourceResult struct {
	*forge.Project
	Answers wizard.Answers `json:"answers" jsonschema:"answers for the package wizard, add the url to them"`
}

// InspectSource works out how to package a project.
func (a *App) InspectSource(ctx context.Context, in SourceRequest) (*SourceResult, error) {
	if ActorFrom(ctx).User == nil {
		return nil, problem(Unauthorized, "log in first")
	}
	p, err := a.Forge.Inspect(ctx, in.Address)
	if err != nil {
		return nil, err
	}
	return &SourceResult{p, wizard.FromProject(p)}, nil
}
