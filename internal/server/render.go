package server

import (
	"bytes"
	"embed"
	"encoding/json"
	"fmt"
	"html/template"
	"io/fs"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/alecthomas/chroma/v2"
	htmlformat "github.com/alecthomas/chroma/v2/formatters/html"
	"github.com/alecthomas/chroma/v2/lexers"
	"github.com/alecthomas/chroma/v2/styles"
	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/extension"

	"nixplore/internal/app"
	"nixplore/internal/catalog"
	"nixplore/internal/gen"
	"nixplore/internal/model"
	"nixplore/internal/secret"
	"nixplore/internal/store"
	"nixplore/internal/strict"
	"nixplore/internal/vet"
)

//go:embed ui
var ui embed.FS

// pages holds the parsed templates, one set for each page.
type pages struct {
	parts    *template.Template // pieces that are also sent on their own
	pages    map[string]*template.Template
	previews []byte // all themes, for pictures of them
	stamp    string // changes with the static files
}

func loadPages() (*pages, error) {
	p := &pages{pages: map[string]*template.Template{}}
	base, err := template.New("").Funcs(helpers).ParseFS(ui, "ui/templates/layout.html", "ui/templates/parts*.html")
	if err != nil {
		return nil, err
	}
	names, err := fs.Glob(ui, "ui/templates/*.html")
	if err != nil {
		return nil, err
	}
	for _, n := range names {
		id := strings.TrimSuffix(path.Base(n), ".html")
		if id == "layout" || strings.HasPrefix(id, "parts") {
			continue
		}
		t, err := base.Clone()
		if err != nil {
			return nil, err
		}
		if p.pages[id], err = t.ParseFS(ui, n); err != nil {
			return nil, err
		}
	}
	if p.parts, err = base.Clone(); err != nil {
		return nil, err
	}
	for _, mode := range []store.Mode{store.Light, store.Dark} {
		for _, t := range store.Themes {
			for _, contrast := range []bool{false, true} {
				css, err := ui.ReadFile("ui/static/theme-" + t.Sheet(mode, contrast) + ".css")
				if err != nil {
					return nil, err
				}
				at := ".picture-" + string(mode) + "-" + string(t)
				if contrast {
					at = ".themes:has([name=contrast]:checked) " + at
				}
				p.previews = append(p.previews, bytes.Replace(css, []byte(":root"), []byte(at), 1)...)
			}
		}
	}
	var all strings.Builder
	fs.WalkDir(ui, "ui/static", func(n string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			b, _ := ui.ReadFile(n)
			all.Write(b)
		}
		return err
	})
	p.stamp = secret.Digest(all.String())[:12]
	return p, nil
}

// static serves styles, scripts and the logo.
func (s *Server) static(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("file")
	data, err := ui.ReadFile("ui/static/" + name)
	if name == "previews.css" {
		data, err = s.pages.previews, nil
	}
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if r.URL.Query().Get("v") == s.pages.stamp {
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	} else {
		w.Header().Set("Cache-Control", "no-cache")
	}
	w.Header().Set("ETag", `"`+s.pages.stamp+`"`)
	http.ServeContent(w, r, name, time.Time{}, bytes.NewReader(data))
}

// view is what every page gets.
type view struct {
	Title    string
	Nav      string // entry of the main menu
	Wide     bool
	Narrow   bool
	Me       *store.User
	Accounts bool // people log in
	Stamp    string
	Colors   colors
	Query    string // of the search field
	Flash    []flash
	Path     string
	Live     *live // notices changes made elsewhere
	Data     any

	who app.Actor
}

// colors are the stylesheets with the theme of somebody.
type colors struct {
	Day, Night string // for the light and the dark mode of the computer
	Scheme     string // before the stylesheet is there
}

func (s *Server) colors(u *store.User) colors {
	var a store.Appearance // visitors follow the system
	if u != nil {
		a = u.Appearance
	}
	day, night := a.Sheets()
	address := func(sheet string) string { return "/static/theme-" + sheet + ".css?v=" + s.pages.stamp }
	c := colors{Day: address(day), Night: address(night), Scheme: "light dark"}
	if a.Mode == store.Light || a.Mode == store.Dark {
		c.Scheme = string(a.Mode)
	}
	return c
}

// Can reports whether the login may do something.
func (v *view) Can(scope string) bool { return v.who.Allowed(store.Scope(scope)) }

type flash struct {
	Kind string // success, warn, error or empty
	Text string // markdown
}

const flashCookie = "nixplore_flash"

// say shows a message on the next page.
func say(w http.ResponseWriter, kind, format string, args ...any) {
	data, _ := json.Marshal(flash{kind, fmt.Sprintf(format, args...)})
	http.SetCookie(w, &http.Cookie{Name: flashCookie, Value: url.QueryEscape(string(data)), Path: "/", MaxAge: 60, HttpOnly: true, SameSite: http.SameSiteLaxMode})
}

func (s *Server) view(w http.ResponseWriter, r *http.Request, title string, data any) *view {
	who := app.ActorFrom(r.Context())
	v := &view{Title: title, Me: who.User, Accounts: s.app.Accounts, Stamp: s.pages.stamp, Colors: s.colors(who.User), Path: r.URL.Path, Data: data, who: who}
	if c, err := r.Cookie(flashCookie); err == nil {
		var f flash
		if text, err := url.QueryUnescape(c.Value); err == nil && json.Unmarshal([]byte(text), &f) == nil && f.Text != "" {
			v.Flash = append(v.Flash, f)
		}
		http.SetCookie(w, &http.Cookie{Name: flashCookie, Path: "/", MaxAge: -1})
	}
	return v
}

// page sends a complete page.
func (s *Server) page(w http.ResponseWriter, code int, name string, v *view) {
	t := s.pages.pages[name]
	var b bytes.Buffer
	if err := t.ExecuteTemplate(&b, "layout", v); err != nil {
		s.log.Error("a page could not be drawn", "page", name, "error", err)
		http.Error(w, "this page could not be drawn, the log of the server has the details", http.StatusInternalServerError)
		return
	}
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	h.Set("Vary", "HX-Request")
	w.WriteHeader(code)
	b.WriteTo(w)
}

// piece sends parts of a page.
func (s *Server) piece(w http.ResponseWriter, data any, names ...string) {
	var b bytes.Buffer
	for _, n := range names {
		if err := s.pages.parts.ExecuteTemplate(&b, n, data); err != nil {
			s.log.Error("a part of a page could not be drawn", "part", n, "error", err)
			http.Error(w, "this could not be drawn, the log of the server has the details", http.StatusInternalServerError)
			return
		}
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	b.WriteTo(w)
}

// problemPage shows an error. Actions keep the page and show a message above
// it.
func (s *Server) problemPage(w http.ResponseWriter, r *http.Request, p *app.Problem, code int) {
	h := w.Header()
	if r.Header.Get("HX-Request") != "" && (r.Method != http.MethodGet || r.Header.Get("HX-Boosted") == "") {
		if app.ActorFrom(r.Context()).User == nil && (p.Code == app.Unauthorized || p.Code == app.NotFound && private(r)) {
			h.Set("HX-Redirect", "/login"+returnTo(r)) // the session has ended
			return
		}
		h.Set("HX-Retarget", "#flash")
		h.Set("HX-Reswap", "innerHTML show:none")
		h.Set("HX-Push-Url", "false")
		h.Set("X-Problem", string(p.Code))
		h.Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(code)
		s.pages.parts.ExecuteTemplate(w, "problem", p)
		return
	}
	if p.Code == app.Unauthorized && app.ActorFrom(r.Context()).User == nil && r.Method == http.MethodGet {
		http.Redirect(w, r, "/login?next="+url.QueryEscape(r.URL.RequestURI()), http.StatusSeeOther)
		return
	}
	if r.Header.Get("HX-Boosted") != "" {
		h.Set("HX-Retarget", "body")
		h.Set("HX-Reswap", "innerHTML show:window:top")
	}
	title := map[int]string{http.StatusNotFound: "Not found", http.StatusForbidden: "Not allowed", http.StatusUnauthorized: "Log in first"}[code]
	if title == "" {
		title = "Something went wrong"
	}
	s.page(w, code, "problem", s.view(w, r, title, p))
}

// private reports whether an address may exist for somebody who is logged in.
// Visitors only hear that there is nothing.
func private(r *http.Request) bool {
	return r.PathValue("flake") != "" || strings.HasPrefix(r.URL.Path, "/jobs/")
}

// returnTo makes the login return to the page that sent a request.
func returnTo(r *http.Request) string {
	u, err := url.Parse(r.Header.Get("HX-Current-URL"))
	if err != nil || u.Path == "" || u.Path == "/" {
		return ""
	}
	return "?next=" + url.QueryEscape(u.RequestURI())
}

func formatter(numbers bool) *htmlformat.Formatter {
	return htmlformat.New(htmlformat.WithClasses(true), htmlformat.WithLineNumbers(numbers), htmlformat.PreventSurroundingPre(true))
}

var plainLines = sync.OnceValue(func() *htmlformat.Formatter { return formatter(false) })

// highlight colours source code.
func highlight(name, text string) template.HTML {
	var lexer chroma.Lexer
	switch base := path.Base(name); {
	case base == "flake.lock":
		lexer = lexers.Get("json")
	case base == ".envrc" || strings.HasSuffix(base, ".sh"):
		lexer = lexers.Get("bash")
	default:
		if lexer = lexers.Get(name); lexer == nil {
			lexer = lexers.Match(base)
		}
	}
	if lexer == nil || len(text) > 300_000 {
		lexer = lexers.Fallback
	}
	it, err := chroma.Coalesce(lexer).Tokenise(nil, text)
	var b strings.Builder
	if err == nil {
		err = plainLines().Format(&b, styles.Get("github-dark"), it)
	}
	if err != nil {
		return template.HTML(template.HTMLEscapeString(text))
	}
	return template.HTML(b.String())
}

// Raw HTML in markdown is left out, which is the default of goldmark.
var markdown = goldmark.New(goldmark.WithExtensions(extension.GFM))

func md(text string) template.HTML {
	var b strings.Builder
	if markdown.Convert([]byte(text), &b) != nil {
		return template.HTML("<p>" + template.HTMLEscapeString(text) + "</p>")
	}
	return template.HTML(b.String())
}

// readme renders the README of a flake. Its links lead to the files.
func readme(base, text string) template.HTML {
	return template.HTML(relative.ReplaceAllStringFunc(string(md(text)), func(l string) string {
		to := l[len(`<a href="`):]
		if strings.HasPrefix(to, "/") || strings.HasPrefix(to, "#") || strings.HasPrefix(to, `"`) || strings.Contains(strings.SplitN(to, "/", 2)[0], ":") {
			return l
		}
		return `<a href="` + template.HTMLEscapeString(base) + "/code/" + strings.TrimPrefix(to, "./")
	}))
}

var relative = regexp.MustCompile(`<a href="[^"]*`)

var (
	role   = regexp.MustCompile("\\{(option|file|command|var|env|manpage|envvar|program)\\}`")
	fence  = regexp.MustCompile(`(?m)^:::+ *\{?\.?([a-z]*).*$`)
	notice = regexp.MustCompile(`\{\.([a-z]+)`)
	anchor = regexp.MustCompile(`\[\]\(#([^)]+)\)`)
)

// doc renders the descriptions of options, which use a dialect of markdown.
func doc(text string) template.HTML {
	text = role.ReplaceAllString(text, "`")
	text = fence.ReplaceAllStringFunc(text, func(l string) string {
		if m := notice.FindStringSubmatch(l); m != nil {
			return "**" + strings.ToUpper(m[1][:1]) + m[1][1:] + ":**"
		}
		return ""
	})
	text = anchor.ReplaceAllString(text, "`$1`")
	return md(text)
}

func ago(t time.Time) string {
	if t.IsZero() {
		return "never"
	}
	plural := func(n int, unit string) string {
		if n == 1 {
			return "1 " + unit + " ago"
		}
		return fmt.Sprintf("%d %ss ago", n, unit)
	}
	switch d := time.Since(t); {
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return plural(int(d.Minutes()), "minute")
	case d < 24*time.Hour:
		return plural(int(d.Hours()), "hour")
	case d < 30*24*time.Hour:
		return plural(int(d.Hours()/24), "day")
	}
	return "on " + t.Local().Format("Jan 2, 2006")
}

var kindIcons = map[model.Kind]string{model.NixOS: "device-desktop", model.Home: "home", model.Darwin: "devices", model.SystemManager: "server",
	model.Shell: "terminal", model.Package: "package", model.Module: "plug"}

func iconOf(kind any) string {
	switch k := kind.(type) {
	case model.Kind:
		return kindIcons[k]
	case string:
		name, _, _ := strings.Cut(k, "/")
		return kindIcons[model.Kind(name)]
	}
	return "file"
}

var icons = sync.OnceValue(func() map[string]string {
	out := map[string]string{}
	files, _ := fs.Glob(ui, "ui/icons/*.svg")
	for _, f := range files {
		b, _ := ui.ReadFile(f)
		text := string(b)
		out[strings.TrimSuffix(path.Base(f), ".svg")] = text[strings.Index(text, ">")+1 : strings.LastIndex(text, "</svg>")]
	}
	return out
})

// icon draws an icon. Further arguments are classes.
func icon(name string, classes ...string) template.HTML {
	body, ok := icons()[name]
	if !ok {
		body = icons()["dot-fill"]
	}
	return template.HTML(`<svg class="` + template.HTMLEscapeString(strings.Join(append([]string{"icon"}, classes...), " ")) + `" viewBox="0 0 16 16" aria-hidden="true">` + body + `</svg>`)
}

var counter atomic.Uint64 // for ids that copy buttons refer to

var helpers = template.FuncMap{
	"uid":  func() string { return fmt.Sprintf("u%d", counter.Add(1)) },
	"icon": icon, "iconOf": iconOf, "md": md, "doc": doc, "highlight": highlight, "ago": ago,
	"date": func(t time.Time) string { return t.Local().Format("Jan 2, 2006 15:04") },
	"dict": func(pairs ...any) (map[string]any, error) {
		m := map[string]any{}
		for i := 0; i+1 < len(pairs); i += 2 {
			k, ok := pairs[i].(string)
			if !ok {
				return nil, fmt.Errorf("dict: key %v is not text", pairs[i])
			}
			m[k] = pairs[i+1]
		}
		return m, nil
	},
	"list": func(x ...string) []string { return x },
	"json": func(v any) (string, error) { b, err := json.Marshal(v); return string(b), err },
	"join": func(l []string, sep string) string { return strings.Join(l, sep) },
	// slips lists what the automatic repair is going to do.
	"slips": func(l []vet.Finding) []string {
		var out []string
		for _, x := range l {
			if fix := x.ClearFix(); fix != nil {
				out = append(out, strings.TrimSpace(x.Unit+" "+x.Where)+": "+fix.Title)
			}
		}
		return out
	},
	"has": func(l []string, s string) bool { return slices.Contains(l, s) },
	"add": func(a, b int) int { return a + b },
	"one": func(s string) string { // the first sentence, without markup
		s = role.ReplaceAllString(strings.TrimSpace(s), "`")
		if i := strings.Index(s, "\n\n"); i >= 0 {
			s = s[:i]
		}
		return strings.ReplaceAll(strings.Join(strings.Fields(s), " "), "`", "")
	},
	"cut": func(n int, s string) string {
		if utf8.RuneCountInString(s) > n {
			return string([]rune(s)[:n]) + "…"
		}
		return s
	},
	"upper": app.Sentence,
	"commentsOnly": func(l []gen.Unread) bool {
		return !slices.ContainsFunc(l, func(u gen.Unread) bool { return !u.Comment })
	},
	"plural": func(n int, one, many string) string {
		if n == 1 {
			return "1 " + one
		}
		return fmt.Sprintf("%d %s", n, many)
	},
	"bytes": func(n int64) string {
		if n < 1<<20 {
			return fmt.Sprintf("%.1f KB", float64(n)/(1<<10))
		}
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	},
	"seconds": func(f float64) string {
		switch {
		case f <= 0:
			return ""
		case f < 10:
			return fmt.Sprintf("%.1f s", f)
		case f < 100:
			return fmt.Sprintf("%.0f s", f)
		}
		return fmt.Sprintf("%d min %d s", int(f)/60, int(f)%60)
	},
	"query": func(pairs ...any) string { // query string without empty values
		q := url.Values{}
		for i := 0; i+1 < len(pairs); i += 2 {
			if v := fmt.Sprint(pairs[i+1]); v != "" && v != "0" && v != "false" {
				q.Add(fmt.Sprint(pairs[i]), v)
			}
		}
		if len(q) == 0 {
			return ""
		}
		return "?" + q.Encode()
	},
	"split":     func(sep, s string) []string { return strings.Split(s, sep) },
	"hasPrefix": func(prefix, s string) bool { return strings.HasPrefix(s, prefix) },
	"gib":       func(mib int) string { return fmt.Sprintf("%.1f GiB", float64(mib)/1024) },
	"size": func(bytes int64) string {
		if bytes >= 1e12 {
			return fmt.Sprintf("%.1f TB", float64(bytes)/1e12)
		}
		return fmt.Sprintf("%.0f GB", float64(bytes)/1e9)
	},
	"sourceTitle": catalog.SourceTitle,
	"edit":        edit, "address": address,
	"levelName": func(l string) string {
		return map[string]string{"vet": "looked through", "code": "generated", "lock": "locked", "eval": "validated", "build": "built", "verify": "verified"}[l]
	},
	"base":   path.Base,
	"tab":    func(first, name string) string { return strings.TrimPrefix(name, path.Dir(first)+"/") },
	"short":  func(commit string) string { return commit[:min(10, len(commit))] },
	"readme": readme,
	"flakeName": func(ref string) string {
		_, name, _ := strings.Cut(ref, "/")
		return name
	},
	"until": func(t time.Time) string {
		switch d := time.Until(t); {
		case d <= 0:
			return "expired"
		case d < 2*time.Hour:
			return fmt.Sprintf("%.0f minutes left", d.Minutes())
		case d < 48*time.Hour:
			return fmt.Sprintf("%.0f hours left", d.Hours())
		default:
			return fmt.Sprintf("%.0f days left", d.Hours()/24)
		}
	},
}

// decode reads a JSON value of a form.
func decode(text string, v any) error {
	if err := strict.Decode([]byte(text), v); err != nil {
		return &app.Problem{Code: app.Invalid, Message: err.Error()}
	}
	return nil
}
