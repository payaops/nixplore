// Package wizard turns a few answers into a working configuration. Wizards
// are data: the web interface, the command line and the MCP server all render
// the same steps and validate the same way.
package wizard

import (
	"encoding/json"
	"fmt"
	"net/mail"
	"net/netip"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"nixplore/internal/known"
	"nixplore/internal/model"
	"nixplore/internal/nixexpr"
	"nixplore/internal/secret"
)

// Wizard asks questions and builds a configuration from the answers.
type Wizard struct {
	ID      string `json:"id"`
	Title   string `json:"title"`
	Summary string `json:"summary"`
	Icon    string `json:"-"`
	Group   string `json:"group"`
	// Kind is what the wizard creates. When it also extends existing units,
	// they have to be of the same kind.
	Kind    model.Kind `json:"kind" jsonschema:"kind of unit the wizard creates"`
	Extends bool       `json:"extends" jsonschema:"whether it can also be applied to an existing unit of that kind"`
	Steps   []Step     `json:"steps"`
	build   func(b *build) error
}

// Step is one page of questions.
type Step struct {
	ID     string  `json:"id"`
	Title  string  `json:"title"`
	Help   string  `json:"help,omitempty"`
	ShowIf []Cond  `json:"show_if,omitempty" jsonschema:"conditions that all have to hold"`
	Fields []Field `json:"fields"`
}

// Cond compares an earlier answer. A list answer matches when it contains one
// of the values.
type Cond struct {
	Field string   `json:"field"`
	Is    []string `json:"is,omitempty"`
	Not   []string `json:"not,omitempty"`
}

// FieldType is the kind of input a field expects.
type FieldType string

// Field types.
const (
	Text     FieldType = "text"
	Password FieldType = "password"
	Long     FieldType = "textarea"
	Lines    FieldType = "lines"
	Number   FieldType = "number"
	Bool     FieldType = "bool"
	Select   FieldType = "select"
	Multi    FieldType = "multi"
	Packages FieldType = "packages"
	Hardware FieldType = "hardware"
)

// Field is one question.
type Field struct {
	ID          string    `json:"id"`
	Label       string    `json:"label"`
	Help        string    `json:"help,omitempty"`
	Type        FieldType `json:"type"`
	Default     any       `json:"default,omitempty"`
	Placeholder string    `json:"placeholder,omitempty"`
	Required    bool      `json:"required,omitempty"`
	RequiredIf  []Cond    `json:"-"` // also required when these hold; GetWizard turns it into Required
	Advanced    bool      `json:"advanced,omitempty" jsonschema:"has a sensible default that most people keep"`
	Check       string    `json:"check,omitempty" jsonschema:"format: host, user, flake, domain, email, port, url, sshkey, device, package, env, image, path, cidr or ip"`
	List        string    `json:"list,omitempty" jsonschema:"timezones, keyboards, locales, licenses or channels: the value must come from this list"`
	Choices     []Choice  `json:"choices,omitempty"`
	ShowIf      []Cond    `json:"show_if,omitempty" jsonschema:"conditions that all have to hold"`
	Presets     []Preset  `json:"presets,omitempty" jsonschema:"defaults that depend on earlier answers; the first match replaces default"`
}

// Preset is a default for particular answers.
type Preset struct {
	If    []Cond `json:"if"`
	Value any    `json:"value"`
}

// Choice is one option of a select or multi field.
type Choice struct {
	Value  string `json:"value"`
	Label  string `json:"label"`
	Help   string `json:"help,omitempty"`
	Icon   string `json:"-"`
	Group  string `json:"group,omitempty"`
	ShowIf []Cond `json:"show_if,omitempty" jsonschema:"conditions that all have to hold for this choice"`
}

// Answers maps field ids to values.
type Answers map[string]any

// Result describes what a wizard did besides changing the flake.
type Result struct {
	Unit  string   `json:"unit" jsonschema:"the unit that was created or changed"`
	Next  []string `json:"next,omitempty" jsonschema:"what to do next"`
	Added []string `json:"added,omitempty" jsonschema:"units that were created"`
}

var all []*Wizard

func register(w *Wizard) { all = append(all, w) }

// Groups of wizards, in the order of the start page.
const (
	whole    = "A whole system with NixOS"
	existing = "The system you have already"
	develop  = "Projects and programs"
)

// All lists the wizards in display order.
func All() []*Wizard {
	out := slices.Clone(all)
	order := []string{"desktop", "server", "webapp", "image", "devshell", "package", "home", "darwin", "system-manager"}
	slices.SortStableFunc(out, func(a, b *Wizard) int { return slices.Index(order, a.ID) - slices.Index(order, b.ID) })
	return out
}

// Get finds a wizard.
func Get(id string) (*Wizard, error) {
	var ids []string
	for _, w := range All() {
		if w.ID == id {
			return w, nil
		}
		ids = append(ids, w.ID)
	}
	return nil, model.Invalid("unknown wizard %q, expected one of %s", id, strings.Join(ids, ", "))
}

func text(v any) string {
	switch v := v.(type) {
	case nil:
		return ""
	case string:
		return v
	case bool:
		return strconv.FormatBool(v)
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64)
	case json.Number:
		return v.String()
	case int:
		return strconv.Itoa(v)
	}
	return ""
}

// Str returns an answer as text.
func (a Answers) Str(id string) string { return strings.TrimSpace(text(a[id])) }

// Bool returns a yes/no answer.
func (a Answers) Bool(id string) bool {
	switch strings.ToLower(a.Str(id)) {
	case "true", "yes", "on", "1":
		return true
	}
	return false
}

// Int returns a numeric answer.
func (a Answers) Int(id string) int {
	n, _ := strconv.Atoi(a.Str(id))
	return n
}

// List returns an answer with several values. Text may hold one per line, a
// list with commas or a JSON list.
func (a Answers) List(id string) []string {
	var out []string
	add := func(s string) {
		if s = strings.TrimSpace(s); s != "" && !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	switch v := a[id].(type) {
	case []string:
		for _, s := range v {
			add(s)
		}
	case []any:
		for _, s := range v {
			add(text(s))
		}
	case string:
		var list []string
		if json.Unmarshal([]byte(v), &list) == nil {
			for _, s := range list {
				add(s)
			}
			return out
		}
		sep := ","
		if strings.Contains(v, "\n") {
			sep = "\n"
		}
		for _, s := range strings.Split(v, sep) {
			add(s)
		}
	}
	return out
}

// Has reports whether a multi-value answer contains x.
func (a Answers) Has(id, x string) bool { return slices.Contains(a.List(id), x) }

func (c Cond) holds(a Answers) bool {
	values := a.List(c.Field)
	if len(values) == 0 {
		values = []string{a.Str(c.Field)}
	}
	in := func(list []string) bool {
		return slices.ContainsFunc(values, func(v string) bool { return slices.Contains(list, v) })
	}
	return (len(c.Is) == 0 || in(c.Is)) && (len(c.Not) == 0 || !in(c.Not))
}

func holds(cs []Cond, a Answers) bool {
	return !slices.ContainsFunc(cs, func(c Cond) bool { return !c.holds(a) })
}

func when(field string, is ...string) []Cond    { return []Cond{{Field: field, Is: is}} }
func unless(field string, not ...string) []Cond { return []Cond{{Field: field, Not: not}} }

// Visible reports whether a question applies to the answers so far.
func (f Field) Visible(a Answers) bool { return holds(f.ShowIf, a) }

// Needed reports whether the question has to be answered, given the answers so
// far.
func (f Field) Needed(a Answers) bool {
	return f.Required || len(f.RequiredIf) > 0 && holds(f.RequiredIf, a)
}

// Preset is the default for the answers so far.
func (f Field) Preset(a Answers) any {
	for _, p := range f.Presets {
		if holds(p.If, a) {
			return p.Value
		}
	}
	return f.Default
}

// Visible reports whether a step has questions for the answers so far.
func (s Step) Visible(a Answers) bool {
	return holds(s.ShowIf, a) && slices.ContainsFunc(s.Fields, func(f Field) bool { return f.Visible(a) })
}

// Available lists the choices that apply to the answers so far.
func (f Field) Available(a Answers) []Choice {
	out := []Choice{}
	for _, c := range f.Choices {
		if holds(c.ShowIf, a) {
			out = append(out, c)
		}
	}
	return out
}

// Fill adds defaults for every visible question that has no answer, in order,
// so that later questions can depend on earlier defaults.
func (w *Wizard) Fill(in Answers) Answers {
	a := Answers{}
	for k, v := range in {
		a[k] = v
	}
	for _, s := range w.Steps {
		if !holds(s.ShowIf, a) {
			for _, f := range s.Fields {
				delete(a, f.ID)
			}
			continue
		}
		for _, f := range s.Fields {
			if !f.Visible(a) {
				delete(a, f.ID)
				continue
			}
			if v, ok := a[f.ID]; !ok || v == nil {
				a[f.ID] = f.Preset(a)
			}
			if f.Type == Select {
				// A default can become unavailable through another answer.
				if cs := f.Available(a); len(cs) > 0 && !slices.ContainsFunc(cs, func(c Choice) bool { return c.Value == a.Str(f.ID) }) {
					if _, given := in[f.ID]; !given || a.Str(f.ID) == "" {
						a[f.ID] = cs[0].Value
					}
				}
			}
		}
	}
	return a
}

// FieldErrors maps field ids to what is wrong with the answer.
type FieldErrors map[string]string

func (e FieldErrors) Error() string {
	keys := make([]string, 0, len(e))
	for k := range e {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for i, k := range keys {
		keys[i] = k + ": " + e[k]
	}
	return strings.Join(keys, "; ")
}

// Is makes field errors count as invalid input.
func (e FieldErrors) Is(target error) bool { return target == model.ErrInvalid }

// Check validates the answers of one step, or of all steps when step is
// empty. Answers must have been completed with Fill.
func (w *Wizard) Check(a Answers, step string) FieldErrors {
	errs := FieldErrors{}
	for _, s := range w.Steps {
		if step != "" && s.ID != step || !holds(s.ShowIf, a) {
			continue
		}
		for _, f := range s.Fields {
			if f.Visible(a) {
				if why := f.check(a); why != "" {
					errs[f.ID] = why
				}
			}
		}
	}
	if len(errs) == 0 {
		return nil
	}
	return errs
}

// Unknown lists answers that no question asks for.
func (w *Wizard) Unknown(a Answers) []string {
	known := map[string]bool{targetUnit: true, runningServer: true}
	for _, s := range w.Steps {
		for _, f := range s.Fields {
			known[f.ID] = true
		}
	}
	var out []string
	for k := range a {
		if !known[k] {
			out = append(out, k)
		}
	}
	slices.Sort(out)
	return out
}

var (
	domainName  = regexp.MustCompile(`^([a-zA-Z0-9]([a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?\.)*[a-zA-Z0-9]([a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?$`)
	sshKey      = regexp.MustCompile(`^((ssh-(ed25519|rsa)|ecdsa-sha2-nistp(256|384|521)|sk-(ssh-ed25519|ecdsa-sha2-nistp256)@openssh\.com) [A-Za-z0-9+/=]{40,})( [^\n]*)?$`)
	devicePath  = regexp.MustCompile(`^/dev/[A-Za-z0-9_./:@+-]+$`)
	packageAttr = regexp.MustCompile(`^([A-Za-z_][A-Za-z0-9_-]*#)?[A-Za-z_"][A-Za-z0-9_.'"+-]*$`)
	envLine     = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*=.*$`)
	webURL      = regexp.MustCompile(`^https?://[^\s"\\]+$`)
	containerIm = regexp.MustCompile(`^[a-z0-9.-]+(:[0-9]+)?(/[a-z0-9._-]+)+(:[A-Za-z0-9._-]+)?(@sha256:[0-9a-f]{64})?$`)
	absPath     = regexp.MustCompile(`^/[A-Za-z0-9_./@+-]*$`)
)

func checkFormat(kind, v string) string {
	ok, msg := true, ""
	switch kind {
	case "host":
		ok, msg = model.ValidHost(v), "use letters, digits and dashes, such as my-laptop"
	case "user":
		ok, msg = model.ValidUser(v), "use lowercase letters, digits and dashes, starting with a letter"
	case "flake":
		ok, msg = model.ValidName(v), "use lowercase letters, digits, dots, dashes and underscores"
	case "domain":
		ok, msg = domainName.MatchString(v) && len(v) < 254, "enter a domain such as cloud.example.org, without https://"
	case "email":
		m, err := mail.ParseAddress(v)
		ok, msg = err == nil && m.Address == v && strings.Contains(v, "."), "enter an address such as you@example.org"
	case "port":
		n, err := strconv.Atoi(v)
		ok, msg = err == nil && n > 0 && n < 65536, "enter a port between 1 and 65535"
	case "url":
		ok, msg = webURL.MatchString(v), "enter an address that starts with https://"
	case "sshkey":
		ok, msg = sshKey.MatchString(v), "paste a public key, such as the contents of ~/.ssh/id_ed25519.pub"
	case "device":
		ok, msg = devicePath.MatchString(v) && !strings.Contains(v, ".."), "enter a device such as /dev/disk/by-id/nvme-…"
	case "package":
		ok, msg = packageAttr.MatchString(v), "enter a package name such as git"
	case "env":
		ok, msg = envLine.MatchString(v), "write one NAME=value per line"
	case "image":
		ok, msg = containerIm.MatchString(v), "enter the full image name, such as docker.io/library/nginx:1.29"
	case "path":
		ok, msg = absPath.MatchString(v) && !strings.Contains(v, ".."), "enter an absolute path"
	case "cidr":
		_, err := netip.ParsePrefix(v)
		ok, msg = err == nil, "enter an address with its network size, such as 192.0.2.10/24"
	case "ip":
		_, err := netip.ParseAddr(v)
		ok, msg = err == nil, "enter an address such as 192.0.2.1"
	}
	if ok {
		return ""
	}
	return msg
}

// Items returns the values of a named list.
func Items(list string) []known.Item {
	switch list {
	case "timezones":
		return known.Timezones()
	case "keyboards":
		return known.Keyboards()
	case "locales":
		return known.Locales()
	case "licenses":
		return known.Licenses()
	case "channels":
		var out []known.Item
		for _, c := range known.Channels() {
			if strings.HasPrefix(c.Name, "nixos-") {
				out = append(out, known.Item{Value: c.Name, Label: c.Title()})
			}
		}
		return out
	}
	return nil
}

func (f Field) check(a Answers) string {
	switch f.Type {
	case Multi, Lines, Packages:
		values := a.List(f.ID)
		if f.Needed(a) && len(values) == 0 {
			return "choose at least one"
		}
		for _, v := range values {
			if f.Type == Multi && !slices.ContainsFunc(f.Available(a), func(c Choice) bool { return c.Value == v }) {
				return fmt.Sprintf("%q is not one of the choices: %s", v, strings.Join(f.values(a), ", "))
			}
			kind := f.Check
			if f.Type == Packages {
				kind = "package"
			}
			if why := checkFormat(kind, v); why != "" {
				return fmt.Sprintf("%q: %s", v, why)
			}
		}
		return ""
	}
	v := a.Str(f.ID)
	if v == "" {
		if f.Needed(a) {
			return "this is required"
		}
		return ""
	}
	switch f.Type {
	case Select:
		if !slices.Contains(f.values(a), v) {
			return fmt.Sprintf("%q is not one of the choices: %s", v, strings.Join(f.values(a), ", "))
		}
	case Number:
		if n, err := strconv.Atoi(v); err != nil || n < 0 {
			return "enter a whole number"
		}
	case Bool:
		switch strings.ToLower(v) {
		case "true", "false", "yes", "no", "on", "off", "1", "0":
		default:
			return "answer true or false"
		}
	case Text:
		if strings.ContainsAny(v, "\n\r") {
			return "must be a single line"
		}
	}
	if f.List != "" && !known.Has(Items(f.List), v) {
		if f.List == "keyboards" && regexp.MustCompile(`^[a-z]{2,8}(:[a-z0-9_-]+)?$`).MatchString(v) {
			return "" // layouts with a variant, such as us:intl
		}
		return fmt.Sprintf("%q is not in the list of %s", v, f.List)
	}
	return checkFormat(f.Check, v)
}

func (f Field) values(a Answers) []string {
	var out []string
	for _, c := range f.Available(a) {
		out = append(out, c.Value)
	}
	return out
}

// Hash replaces plain passwords with their hash, so that they are never
// stored.
func (w *Wizard) Hash(a Answers) error {
	for _, s := range w.Steps {
		for _, f := range s.Fields {
			if v := a.Str(f.ID); f.Type == Password && v != "" && !secret.IsHash(v) {
				h, err := secret.HashPassword(v)
				if err != nil {
					return err
				}
				a[f.ID] = h
			}
		}
	}
	return nil
}

// Run applies a wizard to a flake and returns the changed copy. When target
// names an existing unit the wizard extends it, otherwise it adds a new one.
func (w *Wizard) Run(f *model.Flake, target string, in Answers) (*model.Flake, Result, error) {
	if bad := w.Unknown(in); len(bad) > 0 {
		return nil, Result{}, model.Invalid("the %s wizard does not ask for %s", w.ID, strings.Join(bad, ", "))
	}
	start, err := w.Start(f, target)
	if err != nil {
		return nil, Result{}, err
	}
	a := w.Fill(start.With(in).With(Answers{targetUnit: start[targetUnit], runningServer: start[runningServer]}))
	if errs := w.Check(a, ""); errs != nil {
		return nil, Result{}, errs
	}
	if err := w.Hash(a); err != nil {
		return nil, Result{}, err
	}
	b := &build{Answers: a, f: f.Clone()}
	if target != "" {
		b.u, _ = b.f.Find(target)
		b.existing = true
		a["user"] = start["user"] // not asked again, but recipes add the account to groups
	}
	if err := w.build(b); err != nil {
		return nil, Result{}, err
	}
	b.finish()
	if err := b.f.Validate(); err != nil {
		return nil, Result{}, err
	}
	b.res.Unit = b.u.Ref()
	return b.f, b.res, nil
}

// Answers that no question asks for. They describe the unit that a wizard
// extends, and questions depend on them.
const (
	targetUnit    = "target"  // reference of the unit
	runningServer = "running" // its web server
)

// Start returns what an existing unit answers already, such as the web server
// that is running. An empty target means that the wizard creates a new unit.
func (w *Wizard) Start(f *model.Flake, target string) (Answers, error) {
	a := Answers{}
	if target == "" {
		return a, nil
	}
	u, err := f.Find(target)
	if err != nil {
		return nil, model.Invalid("%v", err)
	}
	if !w.Extends || u.Kind != w.Kind {
		return nil, model.Invalid("the %s wizard cannot change %s", w.ID, u.Ref())
	}
	a[targetUnit] = u.Ref()
	for _, o := range u.Options {
		p, err := nixexpr.SplitPath(o.Path)
		if err != nil || len(p) < 4 || p[0] != "users" || p[1] != "users" || p[3] != "isNormalUser" || a["user"] != nil {
			continue
		}
		a["user"] = p[2]
	}
	value := func(path string) string {
		var s string
		if o := u.Option(path); o != nil {
			json.Unmarshal(o.Value, &s)
		}
		return s
	}
	for server, module := range map[string]string{"nginx": "nginx", "caddy": "caddy", "apache": "httpd"} {
		if u.Enabled("services." + module + ".enable") {
			a[runningServer], a["webserver"] = server, server
		}
	}
	for _, path := range []string{"security.acme.defaults.email", "services.caddy.email", "services.httpd.adminAddr"} {
		if e := value(path); e != "" && a["email"] == nil {
			a["https"], a["email"] = "acme", e
		}
	}
	made := value(secretService+".script") + value("services.caddy.globalConfig")
	if a["email"] == nil && (strings.Contains(made, "openssl req -x509") || strings.Contains(made, "skip_install_trust")) {
		a["https"] = "self"
	}
	// Leave out what this wizard does not ask for.
	unknown := w.Unknown(a)
	for _, id := range unknown {
		delete(a, id)
	}
	return a, nil
}

// With returns a copy in which other answers win.
func (a Answers) With(more Answers) Answers {
	out := Answers{}
	for k, v := range a {
		out[k] = v
	}
	for k, v := range more {
		out[k] = v
	}
	return out
}
