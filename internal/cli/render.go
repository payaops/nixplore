package cli

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"reflect"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"golang.org/x/term"

	"nixplore/internal/app"
	"nixplore/internal/catalog"
	"nixplore/internal/deploy"
	"nixplore/internal/nix"
	"nixplore/internal/store"
	"nixplore/internal/vet"
	"nixplore/internal/wizard"
)

// style colours text for terminals.
type style struct {
	on    bool
	width int // of the terminal, 0 when the output is not one
}

func newStyle(w io.Writer) style {
	if !isTerminal(w) {
		return style{}
	}
	s := style{on: os.Getenv("NO_COLOR") == "" && os.Getenv("TERM") != "dumb"}
	if f, ok := w.(*os.File); ok {
		if n, _, err := term.GetSize(int(f.Fd())); err == nil {
			s.width = n
		}
	}
	return s
}

func (s style) paint(code, text string) string {
	if !s.on || text == "" {
		return text
	}
	return "\x1b[" + code + "m" + text + "\x1b[0m"
}

func (s style) bold(t string) string   { return s.paint("1", t) }
func (s style) dim(t string) string    { return s.paint("2", t) }
func (s style) red(t string) string    { return s.paint("31", t) }
func (s style) green(t string) string  { return s.paint("32", t) }
func (s style) yellow(t string) string { return s.paint("33", t) }
func (s style) blue(t string) string   { return s.paint("34", t) }

// wrap breaks text into lines. Lines that are indented stay as they are.
func wrap(text string, width int) string {
	var out []string
	for _, l := range strings.Split(strings.TrimSpace(text), "\n") {
		if strings.HasPrefix(l, "  ") || utf8.RuneCountInString(l) <= width {
			out = append(out, l)
			continue
		}
		line := ""
		for _, w := range strings.Fields(l) {
			if line != "" && utf8.RuneCountInString(line)+1+utf8.RuneCountInString(w) > width {
				out = append(out, line)
				line = ""
			}
			line = strings.TrimPrefix(line+" "+w, " ")
		}
		out = append(out, line)
	}
	return strings.Join(out, "\n")
}

func indent(text, by string) string {
	return by + strings.ReplaceAll(text, "\n", "\n"+by)
}

// oneLine is the first sentence or line of a description.
func oneLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.Index(s, "\n\n"); i >= 0 {
		s = s[:i]
	}
	return strings.Join(strings.Fields(s), " ")
}

// table prints columns. The last one is cut off at the edge of a terminal.
func (c *cli) table(rows [][]string, paint ...func(string) string) {
	var widths []int
	for _, r := range rows {
		for i, x := range r {
			if i == len(widths) {
				widths = append(widths, 0)
			}
			widths[i] = max(widths[i], utf8.RuneCountInString(x))
		}
	}
	for _, r := range rows {
		var b strings.Builder
		used := 0
		for i, x := range r {
			n := utf8.RuneCountInString(x)
			last := i == len(r)-1
			if last && c.style.width > 0 && used+n > c.style.width {
				if room := c.style.width - used - 1; room > 10 {
					x = string([]rune(x)[:room]) + "…"
				}
			}
			shown := x
			if i < len(paint) && paint[i] != nil {
				shown = paint[i](x)
			}
			b.WriteString(shown)
			if !last {
				b.WriteString(strings.Repeat(" ", widths[i]-n+2))
				used += widths[i] + 2
			}
		}
		fmt.Fprintln(c.out, strings.TrimRight(b.String(), " "))
	}
}

func (c *cli) printf(format string, args ...any) { fmt.Fprintf(c.out, format, args...) }

func (c *cli) section(title string) { c.printf("\n%s\n", c.style.bold(title)) }

// pairs prints names and values, without the empty ones.
func (c *cli) pairs(list ...string) {
	width := 0
	for i := 0; i+1 < len(list); i += 2 {
		if list[i+1] != "" {
			width = max(width, len(list[i]))
		}
	}
	for i := 0; i+1 < len(list); i += 2 {
		if list[i+1] != "" {
			c.printf("%s  %s\n", c.style.dim(fmt.Sprintf("%-*s", width, list[i])), list[i+1])
		}
	}
}

// print shows the result of an operation.
func (c *cli) print(v any) error {
	if c.json {
		var b bytes.Buffer
		e := json.NewEncoder(&b)
		e.SetEscapeHTML(false)
		e.SetIndent("", "  ")
		if err := e.Encode(v); err != nil {
			return err
		}
		_, err := c.out.Write(b.Bytes())
		return err
	}
	s := c.style
	switch v := v.(type) {
	case app.Done:
		c.printf("%s\n", v.Done)
	case catalog.PackageResult:
		var rows [][]string
		for _, p := range v.Packages {
			rows = append(rows, []string{p.Attr, p.Version, p.Description})
		}
		if v.Similar {
			c.printf("Nothing has this name. These are similar:\n\n")
		}
		c.table(rows, s.bold, s.dim)
		c.more(len(v.Packages), v.Total, "packages", v.Release)
	case *app.PackageView:
		c.packageView(v)
	case catalog.OptionResult:
		var rows [][]string
		for _, o := range v.Options {
			rows = append(rows, []string{o.Path, o.Type, oneLine(o.Description)})
		}
		if v.Similar {
			c.printf("Nothing matches. These paths are similar:\n\n")
		}
		c.table(rows, s.bold, s.dim)
		c.more(len(v.Options), v.Total, "options", v.Source+" "+v.Release)
	case *app.OptionView:
		c.optionView(v)
	case app.HardwareResult:
		var rows [][]string
		for _, h := range v.Profiles {
			rows = append(rows, []string{h.Attr, h.Title})
		}
		c.table(rows, s.bold)
		if len(rows) > 0 {
			c.printf("\nUse one with: nixplore add FLAKE --module nixos-hardware#%s\n", v.Profiles[0].Attr)
		} else {
			c.printf("No hardware profile found.\n")
		}
	case *app.ModuleResult:
		var rows [][]string
		for _, m := range v.Modules {
			about := oneLine(m.Description)
			if m.Problem != "" {
				about = m.Problem
			}
			rows = append(rows, []string{m.From, string(m.Target), about})
		}
		c.table(rows, s.bold, s.dim)
		if len(rows) > 0 {
			c.printf("\nUse one with: nixplore module add FLAKE %s\n", v.Modules[0].From)
		} else {
			c.printf("Nothing found. Modules have to be in a release of one of your flakes, or of a public one.\n")
		}
	case app.FlakeResult:
		c.flakeResult(v)
	case app.Categories:
		for _, x := range []struct {
			title string
			list  []catalog.Category
		}{{"Packages", v.Packages}, {"Package sets", v.Collections}, {"Options", v.Options}} {
			c.section(x.title)
			var rows [][]string
			for _, k := range x.list {
				rows = append(rows, []string{k.ID, k.Title, fmt.Sprint(k.Count)})
			}
			c.table(rows, s.bold)
		}
		c.section("Flakes")
		c.printf("%s\n", strings.Join(v.Flakes, ", "))
	case map[string][]app.Value:
		for _, k := range sorted(v) {
			if len(v) > 1 {
				c.section(k)
			}
			var rows [][]string
			for _, x := range v[k] {
				rows = append(rows, []string{x.Value, x.Title, x.Note})
			}
			c.table(rows, s.bold)
		}
	case app.IndexState:
		var rows [][]string
		for _, x := range v.Sources {
			state := "updated " + ago(x.Synced)
			if x.Error != "" {
				state = x.Error
			}
			rows = append(rows, []string{x.ID, x.Release, fmt.Sprint(x.Count), state})
		}
		c.table(rows, s.bold)
		if v.Stale {
			c.printf("\nUpdate the index with: nixplore index sync\n")
		}
	case app.FlakeList:
		c.flakes(v.Flakes)
		if len(v.Flakes) == 0 {
			c.printf("There are no flakes yet. Make one with: nixplore new\n")
		} else if len(v.Flakes) < v.Total {
			c.more(len(v.Flakes), v.Total, "flakes", "")
		}
	case *app.FlakeView:
		c.flakeView(v)
	case *app.ImportResult:
		c.notes(v.Notes)
		c.flakeView(v.FlakeView)
	case *app.EditResult:
		for _, d := range v.Done {
			c.printf("%s %s\n", s.green("✓"), d)
		}
		if v.Unchanged {
			c.printf("Nothing to change, the flake was like this already.\n")
		}
		c.findings(v.New)
		c.problems(v.Flake, v.Problems, len(v.New))
	case *app.CodeResult:
		return c.print(v.EditResult)
	case *app.UploadResult:
		c.notes(v.Notes)
		return c.print(v.EditResult)
	case *app.VetResult:
		for _, f := range v.Fixed {
			c.printf("%s %s\n", s.green("✓"), f)
		}
		c.findings(v.Findings)
		if v.Index != "" {
			c.printf("%s\n", s.yellow(v.Index))
		}
		if len(v.Findings) == 0 {
			c.printf("%s\n", s.green("No problems found."))
		} else if slices.ContainsFunc(v.Findings, func(f vet.Finding) bool { return f.ClearFix() != nil }) {
			c.printf("\nRepair the slips that need no decision with: nixplore fix %s\n", v.Flake)
		}
	case *app.FilesResult:
		c.files(v)
	case *app.HistoryResult:
		var rows [][]string
		for _, x := range v.Changes {
			rows = append(rows, []string{fmt.Sprint(x.Rev), ago(x.Created), oneLine(x.Summary)})
		}
		c.table(rows, s.bold, s.dim)
	case *app.ShareResult:
		c.printf("%s is %s now.\n\n", s.bold(v.Flake), v.Visibility)
		c.access(v.Access)
	case *app.JobView:
		return c.job(v)
	case app.JobList:
		var rows [][]string
		for _, j := range v.Jobs {
			rows = append(rows, []string{fmt.Sprint(j.ID), string(j.Status), ago(j.Created), j.Flake, j.Title})
		}
		c.table(rows, s.bold, c.status, s.dim)
	case *app.WizardList:
		var groups []string
		for _, w := range v.Wizards {
			if !slices.Contains(groups, w.Group) {
				groups = append(groups, w.Group)
			}
		}
		for _, g := range groups {
			c.section(g)
			var rows [][]string
			for _, w := range v.Wizards {
				if w.Group == g {
					rows = append(rows, []string{w.ID, w.Summary})
				}
			}
			c.table(rows, s.bold)
		}
		c.printf("\nAnswer the questions with: nixplore new WIZARD\n")
	case *app.WizardView:
		c.wizardView(v)
	case *app.RunWizardResult:
		c.printf("%s Set up %s in %s.\n", s.green("✓"), s.bold(v.Unit), v.Flake)
		c.notes(v.Notes)
		c.findings(v.New)
		if len(v.Next) > 0 {
			c.section("What to do next")
			for i, n := range v.Next {
				c.printf("%d. %s\n", i+1, strings.TrimSpace(indent(wrap(plainText(n), 90), "   ")))
			}
		}
		c.problems(v.Flake, v.Problems, len(v.New))
	case *app.Plan:
		c.plan(v)
		c.asleep()
	case *deploy.Facts:
		c.facts(v)
	case *app.LinkView:
		c.printf("Run this on the machine:\n\n  %s\n\n", s.bold(v.Command))
		c.printf("The link works until %s. Follow the installation with: nixplore link list %s\n", v.Expires.Local().Format("Jan 2 15:04"), v.Flake)
		if v.Note != "" {
			c.printf("%s\n", s.yellow(wrap(v.Note, 90)))
		}
		c.asleep()
	case *app.LinkList:
		var rows [][]string
		for _, l := range v.Links {
			state := l.State
			if state == "new" && time.Now().After(l.Expires) {
				state = "expired"
			}
			rows = append(rows, []string{fmt.Sprint(l.ID), l.Unit, state, l.Machine, ago(l.Updated), l.Message})
		}
		c.table(rows, s.bold, nil, c.status, nil, s.dim)
	case *app.ReleaseList:
		var rows [][]string
		for _, r := range v.Releases {
			rows = append(rows, []string{r.Tag(), ago(r.Created), "checked: " + r.Level, oneLine(strings.TrimPrefix(r.Notes, "- "))})
		}
		c.table(rows, s.bold, s.dim, s.dim)
		if len(rows) == 0 {
			c.printf("There are no releases yet. Make one with: nixplore release create %s\n", v.Flake)
		}
	case *app.ReleaseView:
		c.release(v)
	case *app.MirrorList:
		for i := range v.Mirrors {
			c.mirror(&v.Mirrors[i])
		}
		if len(v.Mirrors) == 0 {
			c.printf("There are no mirrors. Add one with: nixplore mirror create FLAKE github, or for any address: nixplore mirror add FLAKE URL\n")
		}
	case *store.Mirror:
		c.mirror(v)
		if v.PublicKey != "" && v.Pushed.IsZero() {
			c.printf("\nAdd the key to the repository with write access. Then push with: nixplore mirror push FLAKE %d\n", v.ID)
		} else if v.Service != "" && v.Pushed.IsZero() {
			c.printf("\nPush the releases that exist already with: nixplore mirror push FLAKE %d\n", v.ID)
		}
	case *app.ConnectionList:
		var rows [][]string
		for _, x := range v.Connections {
			state := "not connected"
			switch {
			case x.Push:
				state = "nixplore may create mirrors"
			case x.Login != "":
				state = "only for logging in"
			case !x.Mirrors:
				state = "not connected, only for logging in"
			}
			rows = append(rows, []string{string(x.Service), x.Login, state})
		}
		c.table(rows, s.bold, nil, s.dim)
		c.printf("\nConnect one with: nixplore account connect SERVICE --token @FILE\n")
	case *app.Connection:
		c.printf("%s Connected %s at %s. Create a mirror with: nixplore mirror create FLAKE %s\n", s.green("✓"), s.bold(v.Login), v.Title, v.Service)
	case *app.CloudList:
		var rows [][]string
		for _, x := range v.Clouds {
			state := "not connected"
			if x.Connected {
				state = "connected"
			}
			rows = append(rows, []string{string(x.Provider), x.Title, state})
		}
		c.table(rows, s.bold, nil, s.dim)
		for _, x := range v.Clouds {
			if !x.Connected {
				c.printf("\n%s\n", wrap(fmt.Sprintf("Connect %s with: nixplore cloud connect %s --token @FILE", x.Title, x.Provider), 80))
				c.printf("%s\n", s.dim("Create the token with "+x.TokenRights+" at "+x.TokenPage))
			}
		}
	case *app.Cloud:
		c.printf("%s Connected %s. See what it offers with: nixplore cloud sizes %s\n", s.green("✓"), v.Title, v.Provider)
	case *app.SizeList:
		rows := [][]string{{"SIZE", "CORES", "MEMORY", "DISK", "PLATFORM", "PRICE", "LOCATIONS"}}
		for _, x := range v.Sizes {
			best, _ := x.Offer("")
			var places []string
			for _, o := range x.Offers {
				places = append(places, o.Location)
			}
			rows = append(rows, []string{x.ID, fmt.Sprint(x.Cores), fmt.Sprintf("%.0f GiB", float64(x.MemoryMiB)/1024), fmt.Sprintf("%d GB", x.DiskGB), x.System, "from " + best.Price(), strings.Join(places, " ")})
		}
		c.table(rows, s.bold)
		c.printf("\nCreate one with: nixplore cloud create FLAKE UNIT --provider %s --size SIZE\n", v.Provider)
	case *app.ServerList:
		if len(v.Servers) == 0 {
			c.printf("nixplore has created no servers for you.\n")
			return nil
		}
		var rows [][]string
		for _, x := range v.Servers {
			rows = append(rows, []string{x.Name, x.State, x.Address, strings.TrimSpace(x.Flake + " " + x.Unit), x.Provider + " " + x.Size + " " + x.Location, x.Price})
		}
		c.table(rows, s.bold)
	case *app.Usage:
		of := func(limit int, unit string) string {
			if limit <= 0 {
				return " " + unit + ", without a limit"
			}
			return fmt.Sprintf(" of %d %s", limit, unit)
		}
		count := func(n int) string {
			if n <= 0 {
				return ""
			}
			return fmt.Sprint(n)
		}
		most, keep := "", ""
		if v.JobMinutes > 0 {
			most = fmt.Sprintf("%d minutes at most", v.JobMinutes)
		}
		if v.KeepDays > 0 {
			keep = fmt.Sprintf("for %d days", v.KeepDays)
		}
		flakes := fmt.Sprint(v.Flakes)
		if v.MostFlakes > 0 {
			flakes += fmt.Sprintf(" of %d", v.MostFlakes)
		}
		c.pairs("used in 24 hours", fmt.Sprintf("%.0f", v.Used)+of(v.Minutes, "minutes"), "each job", most, "jobs at the same time", count(v.Jobs), "jobs that wait or run", count(v.Waiting),
			"storage", fmt.Sprintf("%.0f", v.Stored)+of(v.StorageMiB, "MiB"), "images are kept", keep, "flakes", flakes, "builds run on", v.On)
	case *app.Me:
		git := v.GitName
		if v.GitEmail != "" {
			git += " <" + v.GitEmail + ">"
		}
		n := v.Nix
		if n == "" && v.IsAdmin() { // others are not told
			n = "not installed"
		}
		c.pairs("account", v.Name, "email", v.Email, "role", string(v.Role), "scope", string(v.Scope), "commits as", git, "Nix", n, "builds run on", v.BuildsOn, "SSH key", v.SSHKey, "theme", themes(v.User), "nixplore", v.Version)
	case *app.TokenList:
		var rows [][]string
		for _, t := range v.Tokens {
			rows = append(rows, []string{fmt.Sprint(t.ID), t.Name, string(t.Scope), "used " + ago(t.Used)})
		}
		c.table(rows, s.bold)
	case *app.NewToken:
		c.printf("%s\n\nThis is the only time the token is shown. It may %s.\n", s.bold(v.Secret), v.Scope)
	case *app.UserList:
		var rows [][]string
		for _, u := range v.Users {
			minutes := ""
			if u.Minutes > 0 {
				minutes = fmt.Sprintf("%d minutes a day", u.Minutes)
			} else if u.Minutes < 0 {
				minutes = "no limit for minutes"
			}
			rows = append(rows, []string{u.Name, string(u.Role), "since " + u.Created.Local().Format("2006-01-02"), minutes})
		}
		c.table(rows, s.bold)
	case *app.UserResult:
		c.printf("%s is a %s now.\n", s.bold(v.Name), v.Role)
		if v.Password != "" {
			c.printf("Password: %s\n", v.Password)
		}
	case *store.User:
		c.pairs("account", v.Name, "role", string(v.Role), "commits as", strings.TrimSpace(v.GitName+" "+v.GitEmail), "theme", themes(v))
	case *nix.Explanation:
		c.explain(c.out, s, &app.Problem{Explanation: v})
	default:
		return c.generic(v)
	}
	return nil
}

// themes says how the website looks for somebody.
func themes(u *store.User) string {
	text := fmt.Sprintf("%s, %s mode", u.Theme, u.Mode)
	if u.HighContrast {
		text += ", high contrast"
	}
	return text
}

// generic prints results without a layout of their own.
func (c *cli) generic(v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	var m map[string]json.RawMessage
	if json.Unmarshal(data, &m) != nil {
		c.printf("%s\n", data)
		return nil
	}
	var list []string
	for _, f := range fields(reflect.TypeOf(v)) {
		raw, ok := m[f.name]
		if !ok {
			continue
		}
		var text string
		if json.Unmarshal(raw, &text) != nil {
			text = string(raw)
		}
		list = append(list, strings.ReplaceAll(f.name, "_", " "), text)
	}
	c.pairs(list...)
	return nil
}

func sorted[V any](m map[string]V) []string {
	var keys []string
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

func ago(t time.Time) string {
	if t.IsZero() {
		return "never"
	}
	switch d := time.Since(t); {
	case d < time.Minute:
		return "just now"
	case d < 2*time.Hour:
		return fmt.Sprintf("%d min ago", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%d h ago", int(d.Hours()))
	case d < 60*24*time.Hour:
		return fmt.Sprintf("%d days ago", int(d.Hours()/24))
	}
	return "on " + t.Local().Format("2006-01-02")
}

func (c *cli) more(shown, total int, what, where string) {
	if where != "" {
		where = " in " + where
	}
	switch {
	case total == 0:
		c.printf("No %s found%s.\n", what, where)
	case shown < total:
		c.printf("%s\n", c.style.dim(fmt.Sprintf("%d of %d %s%s. Show more with --limit and --offset.", shown, total, what, where)))
	}
}

func (c *cli) status(s string) string {
	switch strings.TrimSpace(s) {
	case "succeeded":
		return c.style.green(s)
	case "failed":
		return c.style.red(s)
	case "running", "queued":
		return c.style.yellow(s)
	}
	return c.style.dim(s)
}

func (c *cli) packageView(v *app.PackageView) {
	s := c.style
	c.printf("%s %s\n", s.bold(v.Attr), v.Version)
	c.printf("%s\n\n", v.Description)
	license := strings.Join(v.Licenses, ", ")
	if !v.Free {
		license += " (non-free, set allow_unfree in the flake)"
	}
	c.pairs("command", v.Program, "homepage", v.Homepage, "license", license, "platforms", strings.Join(v.Platforms, ", "),
		"maintainers", strings.Join(v.Maintainers, ", "), "release", v.Release, "source", v.Source, "try it", v.Try)
	if v.Broken {
		c.printf("%s\n", s.red("This package is marked as broken."))
	}
	for _, p := range v.PackageInfo.Problems {
		c.printf("%s %s\n", s.red("vulnerable:"), p)
	}
	if t := strings.TrimSpace(v.Long); t != "" {
		c.printf("\n%s\n", wrap(plainText(t), 90))
	}
	if len(v.Modules) > 0 {
		c.section("Options that set it up")
		var rows [][]string
		for _, o := range v.Modules {
			rows = append(rows, []string{o.Source, o.Path, oneLine(o.Description)})
		}
		c.table(rows, s.dim, s.bold)
	}
	for _, variant := range []bool{true, false} {
		var rows [][]string
		for _, x := range v.Related {
			if x.Variant == variant {
				rows = append(rows, []string{x.Attr, x.Version, oneLine(x.Description)})
			}
		}
		if len(rows) == 0 {
			continue
		}
		if variant {
			c.section("Other builds and releases")
		} else {
			c.section("Similar packages")
		}
		c.table(rows, s.bold, s.dim)
	}
}

func (c *cli) optionView(v *app.OptionView) {
	s := c.style
	if o := v.Option; o != nil {
		c.printf("%s\n", s.bold(o.Path))
		if o.Path != v.Path {
			c.printf("%s\n", s.dim("for "+v.Path))
		}
		c.printf("%s\n\n", wrap(plainText(o.Description), 90))
		c.pairs("type", o.Type, "source", v.Source+" "+v.Release, "declared in", v.URL)
		for _, x := range [][2]string{{"default", o.Default}, {"example", o.Example}} {
			if x[1] == "" {
				continue
			}
			if strings.Contains(x[1], "\n") {
				c.printf("%s\n%s\n", s.dim(x[0]), indent(x[1], "  "))
			} else {
				c.pairs(x[0], x[1])
			}
		}
	}
	if len(v.Children) > 0 {
		if v.Option != nil {
			c.section("Below it")
		}
		var rows [][]string
		for _, n := range v.Children {
			text := fmt.Sprintf("%d options", n.Options)
			if n.Option != nil {
				text = n.Option.Type + "  " + oneLine(n.Option.Description)
			}
			rows = append(rows, []string{n.Path, text})
		}
		c.table(rows, s.bold)
	}
}

func (c *cli) flakes(list []app.FlakeSummary) {
	var rows [][]string
	for _, f := range list {
		release := "no release"
		if f.Release > 0 {
			release = fmt.Sprintf("v%d", f.Release)
		}
		text := f.Description
		if text == "" {
			text = strings.Join(f.Units, ", ")
		}
		rows = append(rows, []string{f.Flake, string(f.Visibility), release, ago(f.Updated), text})
	}
	c.table(rows, c.style.bold, nil, nil, c.style.dim)
}

func (c *cli) flakeResult(v app.FlakeResult) {
	s := c.style
	var rows [][]string
	for _, k := range v.Known {
		rows = append(rows, []string{k.Name, k.Category, k.Summary})
	}
	c.table(rows, s.bold, s.dim)
	if len(v.Published) > 0 {
		c.section("Published on this server")
		c.flakes(v.Published)
	}
	if len(v.Known)+len(v.Published) == 0 {
		c.printf("No flakes found.\n")
	}
}

func (c *cli) access(a app.Access) {
	c.pairs("web", a.Web, "git", a.Git, "flake", a.Flake, "pinned", a.Pinned, "download", a.Archive)
	if a.Note != "" {
		c.printf("%s\n", c.style.yellow(wrap(a.Note, 90)))
	}
	c.asleep()
}

// asleep tells that the addresses of this computer only work while the server
// is running.
func (c *cli) asleep() {
	b, ok := c.backend.(*localBackend)
	if !ok {
		return
	}
	web := http.Client{Timeout: time.Second}
	if res, err := web.Get(b.app.URL + "/healthz"); err == nil {
		res.Body.Close()
		return
	}
	fmt.Fprintln(c.err, newStyle(c.err).yellow("The server is not running, so addresses that start with "+b.app.URL+" do not work yet. Start it with: nixplore serve"))
}

func (c *cli) flakeView(v *app.FlakeView) {
	s := c.style
	c.printf("%s", s.bold(v.Owner+"/"+v.Doc.Name))
	if v.Doc.Description != "" {
		c.printf("  %s", v.Doc.Description)
	}
	c.printf("\n\n")
	release := v.LatestTag
	switch {
	case release == "":
		release = "none yet"
	case v.Unsaved:
		release += ", changed since then"
	}
	unfree := ""
	if v.Doc.AllowUnfree {
		unfree = "allowed"
	}
	c.pairs("nixpkgs", v.Doc.Channel, "release", release, "visibility", string(v.Visibility), "version", fmt.Sprintf("%d, changed %s", v.Rev, ago(v.Updated)),
		"non-free", unfree, "tags", strings.Join(v.Doc.Tags, ", "), "copied from", v.ForkedFrom)
	if len(v.Units) == 0 {
		c.printf("\nThe flake is empty. Add something with: nixplore new, or: nixplore unit add %s KIND NAME\n", v.Doc.Name)
		return
	}
	c.section("Units")
	for i, u := range v.Units {
		doc := v.Doc.Units[i]
		text := doc.Description
		var counts []string
		for _, x := range []struct {
			n    int
			word string
		}{{len(doc.Options), "options"}, {len(doc.Packages), "packages"}, {len(doc.Imports), "imports"}, {len(doc.Files), "files"}} {
			if x.n > 0 {
				counts = append(counts, fmt.Sprintf("%d %s", x.n, x.word))
			}
		}
		if text != "" {
			text += "  "
		}
		c.printf("  %s  %s\n", s.bold(u.Ref), text+s.dim(strings.Join(counts, ", ")))
	}
	if v.Releases > 0 {
		c.section("Addresses")
		c.access(v.Access)
	}
	c.problems(v.Doc.Name, v.Problems, 0)
}

// problems points to vet when there are more errors than were shown.
func (c *cli) problems(flake string, n, shown int) {
	if n > shown {
		what := "1 error"
		if n > 1 {
			what = fmt.Sprintf("%d errors", n)
		}
		c.printf("\n%s See: nixplore vet %s\n", c.style.red("The flake has "+what+"."), flake)
	}
}

func (c *cli) notes(list []string) {
	for _, n := range list {
		c.printf("%s\n", c.style.yellow(wrap(plainText(n), 90)))
	}
}

func (c *cli) findings(list []vet.Finding) {
	s := c.style
	for _, f := range list {
		label := s.dim("info")
		switch f.Severity {
		case vet.Error:
			label = s.red("error")
		case vet.Warning:
			label = s.yellow("warning")
		}
		unit := f.Unit
		if unit != "" {
			unit += ": "
		}
		c.printf("%s %s%s %s\n", label, unit, strings.ReplaceAll(wrap(plainText(f.Message), 100), "\n", "\n  "), s.dim("["+f.Code+"]"))
		for _, x := range f.Fixes {
			c.printf("  %s %s\n", s.dim("fix:"), x.Title)
		}
	}
}

func (c *cli) files(v *app.FilesResult) {
	for i, f := range v.Files {
		if f.Blob != "" {
			v.Files[i].Content = fmt.Sprintf("(%.1f KB, not text; nixplore export writes it to a folder)", float64(f.Size)/1024)
		}
	}
	if len(v.Files) == 1 {
		c.printf("%s", v.Files[0].Content)
		if !strings.HasSuffix(v.Files[0].Content, "\n") {
			c.printf("\n")
		}
		return
	}
	for i, f := range v.Files {
		if f.Path == "nixplore.json" || f.Path == "flake.lock" {
			c.printf("%s\n\n", c.style.dim("── "+f.Path+" (left out, name it to see it)"))
			continue
		}
		c.printf("%s\n%s", c.style.bold("── "+f.Path), f.Content)
		if f.Blob != "" {
			c.printf("\n")
		}
		if i < len(v.Files)-1 {
			c.printf("\n")
		}
	}
}

// job prints a job as it is right now.
func (c *cli) job(v *app.JobView) error {
	s := c.style
	c.printf("%s  %s\n", s.bold(fmt.Sprintf("Job %d: %s", v.ID, v.Title)), c.status(string(v.Status)))
	if v.Queue != nil {
		c.printf("%s\n", v.Queue)
	}
	for _, st := range v.Steps {
		c.printf("  %-10s %s  %s\n", c.status(string(st.Status)), st.Title, s.dim(st.Note))
	}
	if len(v.Log) > 0 {
		c.printf("\n")
		for _, l := range v.Log {
			c.printf("%s\n", s.dim("│ ")+l.Text)
		}
	}
	if v.Status == store.Failed {
		var p app.Problem
		if json.Unmarshal(v.Error, &p) == nil {
			c.printf("\n%s %s\n", s.red("error:"), p.Message)
			c.explain(c.out, s, &p)
		}
	}
	if v.Status == store.Succeeded {
		return c.jobResult(v)
	}
	return nil
}

// jobResult prints what a finished job made.
func (c *cli) jobResult(v *app.JobView) error {
	if len(v.Result) == 0 || string(v.Result) == "null" {
		return nil
	}
	s := c.style
	switch v.Kind {
	case "check":
		var r app.CheckResult
		if err := json.Unmarshal(v.Result, &r); err != nil {
			return err
		}
		for _, u := range r.Units {
			if u.Out != "" {
				c.printf("%s  %s\n", s.bold(u.Unit), u.Out)
			}
			for _, w := range u.Warnings {
				c.printf("%s %s: %s\n", s.yellow("warning"), u.Unit, oneLine(w))
			}
		}
	case "release":
		var r app.ReleaseView
		if err := json.Unmarshal(v.Result, &r); err != nil {
			return err
		}
		c.release(&r)
	case "image":
		var r app.ImageResult
		if err := json.Unmarshal(v.Result, &r); err != nil {
			return err
		}
		for _, f := range r.Files {
			c.printf("%s  %s\n", s.bold(f.Path), s.dim(fmt.Sprintf("%.0f MiB", f.MiB)))
		}
		if r.Deleted {
			c.printf("The image was deleted. Build it again to use it.\n")
		} else if !r.Expires.IsZero() {
			c.printf("The image is deleted on %s.\n", r.Expires.Local().Format("Jan 2, 2006 15:04"))
		}
	case "deploy":
		var r app.Deployment
		if err := json.Unmarshal(v.Result, &r); err != nil {
			return err
		}
		if r.Note != "" {
			c.printf("%s\n", r.Note)
		}
	}
	return nil
}

func (c *cli) release(v *app.ReleaseView) {
	s := c.style
	c.printf("%s %s  %s\n", s.bold(v.Flake), s.bold(v.Tag), s.dim(ago(v.Created)+", checked: "+v.Level))
	if v.Notes != "" {
		c.printf("\n%s\n", wrap(v.Notes, 90))
	}
	for _, i := range v.Inputs {
		from := i.From
		if from == "" {
			from = "new"
		}
		c.printf("%s\n", s.dim(fmt.Sprintf("input %s: %s → %s", i.Name, from, i.To)))
	}
	c.section("Use it")
	for _, x := range v.Commands {
		c.printf("%s\n  %s\n", x.Unit, x.Command)
	}
	unit := ""
	if len(v.Commands) > 1 {
		unit = " UNIT"
	}
	c.printf("\nAll ways to deploy: nixplore deploy plan %s%s\n", v.Flake, unit)
	c.asleep()
	if v.Diff != "" {
		c.section("Changes")
		c.printf("%s", c.diff(v.Diff))
	}
}

func (c *cli) diff(text string) string {
	if !c.style.on {
		return text
	}
	lines := strings.Split(text, "\n")
	for i, l := range lines {
		switch {
		case strings.HasPrefix(l, "diff ") || strings.HasPrefix(l, "+++") || strings.HasPrefix(l, "---") || strings.HasPrefix(l, "index "):
			lines[i] = c.style.bold(l)
		case strings.HasPrefix(l, "+"):
			lines[i] = c.style.green(l)
		case strings.HasPrefix(l, "-"):
			lines[i] = c.style.red(l)
		case strings.HasPrefix(l, "@@"):
			lines[i] = c.style.blue(l)
		}
	}
	return strings.Join(lines, "\n")
}

func (c *cli) mirror(m *store.Mirror) {
	s := c.style
	state := "never pushed"
	if m.Release > 0 {
		state = fmt.Sprintf("v%d pushed %s", m.Release, ago(m.Pushed))
	}
	when := "after every release"
	if !m.Auto {
		when = "on request"
	}
	c.printf("%s  %s\n", s.bold(fmt.Sprintf("%d %s", m.ID, m.URL)), s.dim(when+", "+state))
	if m.Error != "" {
		c.printf("  %s %s\n", s.red("error:"), m.Error)
	}
	if m.PublicKey != "" {
		c.printf("  key: %s\n", m.PublicKey)
	}
}

func btoi(b bool) int {
	if b {
		return 1
	}
	return 0
}

func (c *cli) plan(v *app.Plan) {
	s := c.style
	c.printf("%s %s\n", s.bold(v.Unit), s.dim(v.Release+" of "+v.Flake))
	c.notes(v.Notes)
	if v.Why != "" {
		c.printf("%s %s\n", s.green("Easiest for you:"), s.bold(v.Recommended().Title))
		c.printf("%s\n", wrap(v.Why, 90))
		if v.Save {
			c.printf("%s\n  %s\n", s.yellow("Save the changes as a release first:"), s.blue("nixplore release create "+v.Flake))
		}
	}
	ways := slices.Clone(v.Ways)
	slices.SortStableFunc(ways, func(a, b app.Way) int { // the easiest one first
		return cmp.Compare(btoi(b.ID == v.Best), btoi(a.ID == v.Best))
	})
	for _, w := range ways {
		title := w.Title
		if w.Erases {
			title += "  " + s.red("(deletes data)")
		}
		c.section(title)
		c.printf("%s\n", s.dim(wrap(w.When, 90)))
		if w.Blocked != "" {
			c.printf("%s\n", s.yellow(w.Blocked))
			continue
		}
		for _, x := range w.Steps {
			c.printf("%s\n", wrap(x.Text, 90))
			if x.Command != "" {
				c.printf("  %s\n", s.blue(x.Command))
			}
		}
		if len(w.Changes) > 0 {
			data, _ := json.Marshal(w.Changes)
			c.printf("  %s\n", s.blue("nixplore edit "+v.Flake+" --changes "+deploy.Quote(string(data))))
		}
		if w.Method != "" {
			command := "nixplore deploy run " + v.Flake + " " + v.Unit
			switch w.Method {
			case app.OverSSH:
				command += " --host USER@HOST"
			case app.Erase:
				command += " --method erase --host root@HOST"
			default:
				command += " --method " + string(w.Method)
			}
			c.printf("Or let nixplore do it:\n  %s\n", s.blue(command))
		}
	}
}

func (c *cli) facts(f *deploy.Facts) {
	memory := ""
	if f.MemoryMiB > 0 {
		memory = fmt.Sprintf("%.1f GiB", float64(f.MemoryMiB)/1024)
	}
	n := f.NixVersion
	if n == "" {
		n = "not installed"
	}
	rights := map[deploy.Sudo]string{deploy.IsRoot: "is root", deploy.Free: "may use sudo without a password", deploy.WithPassword: "may use sudo with a password", deploy.NoSudo: "has no administrator rights"}[f.Sudo]
	c.pairs("name", f.Host, "system", f.Name, "platform", f.System(), "memory", memory, "firmware", strings.ToUpper(f.Firmware), "Nix", n, "account", f.User+" "+rights)
	if len(f.Disks) > 0 {
		c.section("Disks")
		var rows [][]string
		for _, d := range f.Disks {
			link := ""
			if len(d.Links) > 0 {
				link = d.Links[0]
			}
			rows = append(rows, []string{d.Path, fmt.Sprintf("%.0f GB", float64(d.Bytes)/1e9), d.Model, link})
		}
		c.table(rows, c.style.bold)
	}
}

func (c *cli) wizardView(v *app.WizardView) {
	s := c.style
	c.printf("%s  %s\n", s.bold(v.Title), v.Summary)
	for _, st := range v.Steps {
		c.section(st.Title)
		for _, f := range st.Fields {
			c.question(f, v.Answers, true)
			if e := v.Problems[f.ID]; e != "" {
				c.printf("    %s\n", s.red(e))
			}
		}
	}
	if v.Hidden > 0 {
		c.printf("\n%s\n", s.dim(fmt.Sprintf("%d more questions have sensible answers already, see them with --advanced.", v.Hidden)))
	}
	c.printf("\nSome questions only appear after others were answered. Run it with:\n  nixplore wizard run %s FLAKE --create --answer ID=VALUE …\n", v.ID)
}

// question describes a field of a wizard.
func (c *cli) question(f wizard.Field, answers wizard.Answers, withID bool) {
	s := c.style
	if withID {
		value := fmt.Sprint(answers[f.ID])
		if answers[f.ID] == nil || value == "" || value == "[]" {
			value = "?"
			if !f.Required {
				value = "none"
			}
		}
		c.printf("  %s = %s  %s\n", s.bold(f.ID), value, s.dim(f.Label))
	} else {
		c.printf("\n%s\n", s.bold(f.Label))
	}
	if f.Help != "" {
		c.printf("%s\n", s.dim(indent(wrap(plainText(f.Help), 86), "    ")))
	}
	if f.List != "" {
		c.printf("    %s\n", s.dim("values: nixplore reference "+f.List))
	}
	for i, x := range f.Choices {
		text := x.Label
		if x.Help != "" {
			text += ": " + x.Help
		}
		if withID {
			c.printf("    %-16s %s\n", x.Value, s.dim(text))
		} else {
			c.printf("  %2d  %s\n", i+1, text)
		}
	}
}

// explain adds what is known about a problem.
func (c *cli) explain(w io.Writer, s style, p *app.Problem) {
	for _, k := range sorted(p.Fields) {
		if v := p.Fields[k]; v != "required" && !strings.Contains(p.Message, v) {
			fmt.Fprintf(w, "  %s: %s\n", flagName(k), v)
		}
	}
	if x := p.Explanation; x != nil {
		if x.Title != "" && x.Title != p.Message {
			fmt.Fprintf(w, "%s\n", s.bold(x.Title))
		}
		where := x.File
		if x.Line > 0 {
			where += fmt.Sprintf(":%d", x.Line)
		}
		if where != "" {
			fmt.Fprintf(w, "%s\n", s.dim("in "+where))
		}
		if x.Advice != "" {
			fmt.Fprintf(w, "%s\n", wrap(plainText(x.Advice), 90))
		}
		if x.Got != "" {
			fmt.Fprintf(w, "The right hash is %s\n", x.Got)
		}
		if x.Detail != "" {
			fmt.Fprintf(w, "%s\n", s.dim(indent(strings.TrimSpace(x.Detail), "  ")))
		}
	}
}

// plainText removes the markdown that descriptions contain.
func plainText(s string) string {
	s = strings.NewReplacer("{option}", "", "{file}", "", "{command}", "", "{var}", "", "{env}", "", "{manpage}", "", "`", "", "**", "").Replace(s)
	return s
}
