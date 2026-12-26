package server

import (
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"nixplore/internal/app"
	"nixplore/internal/gen"
	"nixplore/internal/model"
	"nixplore/internal/store"
	"nixplore/internal/wizard"
)

// browser is somebody who looks at the pages.
type browser struct {
	t    *testing.T
	site *site
	http http.Client
}

func (s *site) browser() *browser {
	jar, err := cookiejar.New(nil)
	if err != nil {
		s.t.Fatal(err)
	}
	return &browser{s.t, s, http.Client{Jar: jar}}
}

// key opens the link that logs the person at the computer in.
func (b *browser) key() *browser {
	b.t.Helper()
	link, err := LoginURL(b.site.app, b.site.url)
	if err != nil {
		b.t.Fatal(err)
	}
	b.get(strings.TrimPrefix(link, b.site.url))
	return b
}

// page is an answer.
type page struct {
	t      *testing.T
	Path   string // after redirects
	Status int
	Body   string
	Header http.Header
	Took   time.Duration
}

func (b *browser) send(method, path string, form url.Values, header ...string) *page {
	b.t.Helper()
	var body io.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	}
	r, err := http.NewRequest(method, b.site.url+path, body)
	if err != nil {
		b.t.Fatal(err)
	}
	r.Header.Set("Accept", "text/html,application/xhtml+xml")
	if form != nil {
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	for i := 0; i+1 < len(header); i += 2 {
		r.Header.Set(header[i], header[i+1])
	}
	begin := time.Now()
	res, err := b.http.Do(r)
	if err != nil {
		b.t.Fatal(err)
	}
	defer res.Body.Close()
	data, err := io.ReadAll(res.Body)
	if err != nil {
		b.t.Fatal(err)
	}
	p := &page{b.t, res.Request.URL.RequestURI(), res.StatusCode, string(data), res.Header, time.Since(begin)}
	if strings.HasPrefix(res.Header.Get("Content-Type"), "text/html") {
		p.sound(method+" "+path, !strings.Contains(p.Body, "<!doctype"))
	}
	return p
}

func (b *browser) get(path string) *page { b.t.Helper(); return b.send("GET", path, nil) }

// post sends a form the way a boosted form does.
func (b *browser) post(path string, pairs ...string) *page {
	b.t.Helper()
	form := url.Values{}
	for i := 0; i+1 < len(pairs); i += 2 {
		form.Add(pairs[i], pairs[i+1])
	}
	return b.send("POST", path, form, "HX-Request", "true", "HX-Boosted", "true")
}

// part sends a form that belongs to a part of a page.
func (b *browser) part(method, path string, pairs ...string) *page {
	b.t.Helper()
	form := url.Values{}
	for i := 0; i+1 < len(pairs); i += 2 {
		form.Add(pairs[i], pairs[i+1])
	}
	if method == "GET" {
		if len(form) > 0 {
			path += "?" + form.Encode()
		}
		form = nil
	}
	return b.send(method, path, form, "HX-Request", "true")
}

func (p *page) has(texts ...string) *page {
	p.t.Helper()
	for _, x := range texts {
		if !strings.Contains(p.Body, x) {
			p.t.Errorf("%s (%d) does not contain %q:\n%s", p.Path, p.Status, x, p.text())
		}
	}
	return p
}

func (p *page) hasNot(texts ...string) *page {
	p.t.Helper()
	for _, x := range texts {
		if strings.Contains(p.Body, x) {
			p.t.Errorf("%s contains %q", p.Path, x)
		}
	}
	return p
}

func (p *page) is(status int) *page {
	p.t.Helper()
	if p.Status != status {
		p.t.Errorf("%s: got %d, want %d:\n%s", p.Path, p.Status, status, p.text())
	}
	return p
}

// text is what a person would read.
func (p *page) text() string {
	s := p.Body
	if i := strings.Index(s, `<div id="flash"`); i >= 0 {
		s = s[i:]
	}
	s = regexp.MustCompile(`(?s)<svg.*?</svg>|<[^>]*>`).ReplaceAllString(s, " ")
	s = strings.Join(strings.Fields(s), " ")
	return s[:min(len(s), 1200)]
}

var (
	tag       = regexp.MustCompile(`<(/?)([a-zA-Z][a-zA-Z0-9-]*)((?:[^>"']|"[^"]*"|'[^']*')*)>`)
	attribute = regexp.MustCompile(`([a-zA-Z:-]+)(?:=(?:"([^"]*)"|'([^']*)'|([^\s"'>]+)))?`)
	void      = []string{"area", "br", "col", "hr", "img", "input", "link", "meta", "source", "wbr", "!doctype"}
)

func attributes(text string) map[string]string {
	out := map[string]string{}
	for _, m := range attribute.FindAllStringSubmatch(text, -1) {
		v := m[2] + m[3] + m[4]
		out[strings.ToLower(m[1])] = strings.NewReplacer("&amp;", "&", "&#34;", `"`, "&#39;", "'", "&lt;", "<", "&gt;", ">", "&#43;", "+").Replace(v)
	}
	return out
}

// sound complains about HTML that browsers would have to repair, and about
// marks that mistakes in templates leave behind.
func (p *page) sound(what string, part bool) {
	p.t.Helper()
	for _, bad := range []string{"ZgotmplZ", "<no value>", "&lt;no value&gt;", "%!", "&lt;nil&gt;", "could not be drawn"} {
		if strings.Contains(p.Body, bad) {
			i := strings.Index(p.Body, bad)
			p.t.Errorf("%s contains %s: …%s…", what, bad, p.Body[max(0, i-200):min(len(p.Body), i+100)])
		}
	}
	body := regexp.MustCompile(`(?s)<!--.*?-->|<script.*?</script>`).ReplaceAllString(p.Body, "")
	var open []string
	ids, labels, targets := map[string]bool{}, []string{}, []string{}
	for _, m := range tag.FindAllStringSubmatch(body, -1) {
		name, at := strings.ToLower(m[2]), attributes(m[3])
		if m[1] == "/" {
			if len(open) == 0 || open[len(open)-1] != name {
				p.t.Errorf("%s: </%s> closes %q", what, name, open)
				return
			}
			open = open[:len(open)-1]
			continue
		}
		if name == "form" && slices.Contains(open, "form") {
			p.t.Errorf("%s: a form inside of a form: %s", what, m[0])
		}
		if name == "button" && slices.Contains(open, "button") || name == "a" && slices.Contains(open, "a") || name == "p" && slices.Contains(open, "p") {
			p.t.Errorf("%s: <%s> inside of <%s>: %s", what, name, name, m[0])
		}
		if slices.Contains([]string{"div", "p", "ul", "ol", "table", "form", "section", "h1", "h2", "h3", "pre", "dl"}, name) && slices.Contains(open, "p") {
			p.t.Errorf("%s: <%s> inside of <p>: %s", what, name, m[0])
		}
		if id := at["id"]; id != "" {
			if ids[id] {
				p.t.Errorf("%s: the id %s is used twice", what, id)
			}
			ids[id] = true
		}
		if name == "label" && at["for"] != "" {
			labels = append(labels, at["for"])
		}
		for _, k := range []string{"hx-target", "data-open", "data-list", "data-fill", "data-copy", "list"} {
			if v := at[k]; v != "" && !strings.ContainsAny(v, " ") && v != "this" && v != "body" {
				targets = append(targets, k+" "+strings.TrimPrefix(v, "#"))
			}
		}
		if !slices.Contains(void, name) && !strings.HasSuffix(strings.TrimSpace(m[3]), "/") {
			open = append(open, name)
		}
	}
	if len(open) > 0 {
		p.t.Errorf("%s: never closed: %q", what, open)
	}
	for _, l := range labels {
		if !ids[l] {
			p.t.Errorf("%s: a label belongs to #%s, which does not exist", what, l)
		}
	}
	if part {
		return
	}
	for _, x := range targets {
		if _, id, _ := strings.Cut(x, " "); !ids[id] {
			p.t.Errorf("%s: %s does not exist", what, x)
		}
	}
}

// slowest names the pages that took longest.
func slowest(seen map[string]*page) string {
	type entry struct {
		at   string
		took time.Duration
	}
	var all []entry
	for at, p := range seen {
		all = append(all, entry{at, p.Took})
	}
	slices.SortFunc(all, func(a, b entry) int { return int(b.took - a.took) })
	var out []string
	for _, e := range all[:min(8, len(all))] {
		out = append(out, fmt.Sprintf("%s %s", e.took.Round(time.Millisecond), e.at))
	}
	return strings.Join(out, "\n\t")
}

// addresses are the pages that a page leads to.
func (p *page) addresses() []string {
	var out []string
	for _, m := range tag.FindAllStringSubmatch(p.Body, -1) {
		at := attributes(m[3])
		for _, k := range []string{"href", "hx-get", "src"} {
			if v := at[k]; strings.HasPrefix(v, "/") {
				v, _, _ = strings.Cut(v, "#")
				out = append(out, v)
			}
		}
	}
	return out
}

// everything is a flake with every kind of unit and most of what they can have.
const everything = `{"name":"all","description":"Everything at once","tags":["examples"],"units":[
	{"kind":"nixos","name":"box","description":"A desktop","detect_hardware":true,"packages":["htop","git"],"homes":["kim"],"imports":["nixos-hardware#framework-13-7040-amd","self#base"],
		"disk":{"devices":["/dev/sda","/dev/sdb"],"filesystem":"btrfs","mirror":true,"encrypt":true,"swap_gib":4},"images":["iso"],
		"options":[{"path":"services.nginx.enable","value":true},{"path":"networking.firewall.allowedTCPPorts","value":[80,443]},
			{"path":"services.nginx.virtualHosts.\"example.org\".root","value":"/var/www"},{"path":"services.nginx.enble","value":true}],
		"files":[{"path":"/etc/motd","content":"Hello\n"}]},
	{"kind":"home","name":"kim","packages":["ripgrep"],"options":[{"path":"programs.git.enable","value":true}]},
	{"kind":"home","name":"alone","username":"sam"},
	{"kind":"darwin","name":"mac"},{"kind":"system-manager","name":"ubuntu","packages":["htop"]},
	{"kind":"devshell","name":"default","packages":["nodejs"],"shell":{"env":{"A":"1"},"scripts":[{"path":"hey","content":"echo hey"}],"hook":"echo hi"}},
	{"kind":"package","name":"tool","package":{"builder":"script","script":"echo hi","inputs":["curl"]}},
	{"kind":"module","name":"base","module":{"target":"nixos","enable_option":"my.base.enable"},"options":[{"path":"time.timeZone","value":"UTC"}]}]}`

func (s *site) call(op, in string) any {
	s.t.Helper()
	v, err := s.app.Call(s.ctx, op, []byte(in))
	if err != nil {
		s.t.Fatalf("%s: %+v", op, app.Describe(err))
	}
	return v
}

// crawl follows all links and returns what it saw.
func (b *browser) crawl(t *testing.T, limit int, skip func(string) bool, from ...string) map[string]*page {
	queue, seen, shapes := from, map[string]*page{}, map[string]int{}
	digits := regexp.MustCompile(`[0-9]+`)
	for len(queue) > 0 {
		at := queue[0]
		queue = queue[1:]
		if _, ok := seen[at]; ok || skip != nil && skip(at) {
			continue
		}
		// A few pages of every shape are enough.
		u, _ := url.Parse(at)
		shape := u.Path
		if parts := strings.Split(u.Path, "/"); len(parts) > 2 && slices.Contains([]string{"packages", "options", "wizards"}, parts[1]) {
			shape = strings.Join(parts[:2], "/")
		}
		for _, k := range slices.Sorted(func(yield func(string) bool) {
			for k := range u.Query() {
				if !yield(k) {
					return
				}
			}
		}) {
			shape += "&" + k
		}
		shape = digits.ReplaceAllString(shape, "0")
		if shapes[shape]++; shapes[shape] > limit {
			continue
		}
		p := b.get(at)
		seen[at] = p
		if p.Status != http.StatusOK {
			t.Errorf("%s answers with %d: %s", at, p.Status, p.text())
			continue
		}
		if strings.HasPrefix(p.Header.Get("Content-Type"), "text/html") {
			queue = append(queue, p.addresses()...)
		}
	}
	return seen
}

func TestPages(t *testing.T) {
	s := start(t, false)
	s.call("create_flake", everything)
	s.release("tools")
	s.share("tools", store.Public)
	me := app.ActorFrom(s.ctx).User.Name

	owner := s.browser().key()
	owner.get("/").is(200).has("tools", "all")
	begin := time.Now()
	seen := owner.crawl(t, 6, nil, "/", "/"+me+"/all", "/"+me+"/tools", "/settings", "/jobs/1", "/nowhere-to-be-found-is-skipped"[:1])
	t.Logf("the owner saw %d pages in %s, the slowest:\n\t%s", len(seen), time.Since(begin).Round(time.Millisecond), slowest(seen))
	for _, x := range []string{"/new", "/packages", "/options", "/hardware", "/flakes", "/help", "/docs/install", "/settings", "/jobs", "/" + me + "/all/code", "/" + me + "/all/checks", "/" + me + "/all/history",
		"/" + me + "/all/settings", "/" + me + "/all/releases", "/" + me + "/all/nixos/box", "/" + me + "/all/module/base", "/" + me + "/all/deploy/nixos/box", "/" + me + "/tools/releases/1", "/wizards/devshell"} {
		if seen[x] == nil {
			t.Errorf("no link leads to %s", x)
		}
	}

	// Visitors see what is public, and nothing leads them to a login page.
	visitor := s.browser()
	visitor.get("/").is(200).has("tools").hasNot(me + "/all")
	begin = time.Now()
	seen = visitor.crawl(t, 4, func(at string) bool { return strings.HasPrefix(at, "/login") || at == "/new" }, "/", "/"+me+"/tools")
	t.Logf("a visitor saw %d pages in %s", len(seen), time.Since(begin).Round(time.Millisecond))
	for at, p := range seen {
		if strings.HasPrefix(p.Path, "/login") {
			t.Errorf("%s leads to the login", at)
		}
	}
	if p := visitor.get("/" + me + "/all"); !strings.HasPrefix(p.Path, "/login?next=") && p.Status != 404 {
		t.Errorf("a private flake: %d %s", p.Status, p.Path)
	}
	for _, x := range []string{"/settings", "/jobs", "/new"} {
		if p := visitor.get(x); !strings.HasPrefix(p.Path, "/login?next=") {
			t.Errorf("%s: %d %s", x, p.Status, p.Path)
		}
	}
	owner.get("/" + me + "/all/nothing").is(404).has("Not found")
	owner.get("/packages/not-a-package").is(404)
	owner.get("/wizards/nothing").is(404)
	owner.get("/jobs/99999").is(404)
}

// Names in templates are only checked when a page is drawn, so look for
// mistakes in all of them.
func TestTemplates(t *testing.T) {
	all := icons()
	check := func(name, where string) {
		if _, ok := all[name]; !ok {
			t.Errorf("%s uses the icon %q, which does not exist", where, name)
		}
	}
	p, err := loadPages()
	if err != nil {
		t.Fatal(err)
	}
	files, _ := fs.Glob(ui, "ui/templates/*.html")
	for _, f := range files {
		data, _ := ui.ReadFile(f)
		text := string(data)
		for _, m := range regexp.MustCompile(`[^.]icon "([^"]+)"`).FindAllStringSubmatch(text, -1) {
			check(m[1], f)
		}
		for _, m := range regexp.MustCompile(`dict "icon" "([^"]+)"`).FindAllStringSubmatch(text, -1) {
			check(m[1], f)
		}
		set := p.parts
		if x := p.pages[strings.TrimSuffix(strings.TrimPrefix(f, "ui/templates/"), ".html")]; x != nil {
			set = x
		}
		for _, m := range regexp.MustCompile(`{{template "([^"]+)"`).FindAllStringSubmatch(text, -1) {
			if set.Lookup(m[1]) == nil && m[1] != "main" {
				t.Errorf("%s uses the template %q, which does not exist", f, m[1])
			}
		}
		if strings.Contains(text, "style=") || strings.Contains(text, "onclick") {
			t.Errorf("%s has a style or script that the content security policy forbids", f)
		}
	}
	for _, k := range model.Kinds {
		check(iconOf(k), "the kind "+string(k))
	}
	for _, w := range wizard.All() {
		check(w.Icon, "the wizard "+w.ID)
		for _, st := range w.Steps {
			for _, x := range st.Fields {
				for _, c := range x.Choices {
					if c.Icon != "" {
						check(c.Icon, w.ID+"."+x.ID)
					}
				}
			}
		}
	}
	// Classes without a style are usually typos.
	css, _ := ui.ReadFile("ui/static/app.css")
	script, _ := ui.ReadFile("ui/static/app.js")
	for _, f := range files { // fields that the editor takes a file name from
		data, _ := ui.ReadFile(f)
		for _, m := range regexp.MustCompile(`data-code="#([^"]+)"`).FindAllStringSubmatch(string(data), -1) {
			if !strings.Contains(string(data), `id="`+m[1]+`"`) {
				t.Errorf("%s has no field %s", f, m[1])
			}
		}
	}
	missing := map[string]string{}
	for _, f := range files {
		data, _ := ui.ReadFile(f)
		for _, m := range regexp.MustCompile(`class="([^"{]*)`).FindAllStringSubmatch(string(data), -1) {
			for _, c := range strings.Fields(m[1]) {
				if !regexp.MustCompile(`\.`+regexp.QuoteMeta(c)+`\b`).Match(css) && !strings.Contains(string(script), "."+c) && c != "chroma" {
					missing[c] = f
				}
			}
		}
	}
	if len(missing) > 0 {
		t.Errorf("classes without a style: %v", missing)
	}
}

// Every theme has all the colors that the pages use, and no others.
func TestThemeColors(t *testing.T) {
	css, _ := ui.ReadFile("ui/static/app.css")
	names := func(pattern string, text []byte) map[string]bool {
		out := map[string]bool{}
		for _, m := range regexp.MustCompile(pattern).FindAllSubmatch(text, -1) {
			out[string(m[1])] = true
		}
		return out
	}
	used, own := names(`var\(--([\w-]+)\)`, css), names(`(?m)^  --([\w-]+):`, css)
	files, _ := fs.Glob(ui, "ui/static/theme-*.css")
	unused, colors := map[string]bool{}, map[string]string{}
	for _, f := range files {
		unused[f] = true
	}
	for _, x := range store.Themes {
		if x.Title() == "" || x.Note() == "" {
			t.Errorf("%s has no title or no note", x)
		}
		for _, mode := range []store.Mode{store.Light, store.Dark} {
			for _, contrast := range []bool{false, true} {
				f := "ui/static/theme-" + x.Sheet(mode, contrast) + ".css"
				file, err := ui.ReadFile(f)
				if err != nil {
					t.Fatal(err)
				}
				delete(unused, f)
				if !strings.Contains(string(file), "color-scheme: "+string(mode)+";") {
					t.Errorf("%s is not for the %s mode", f, mode)
				}
				has := names(`(?m)^  --([\w-]+):`, file)
				for n := range used {
					if !has[n] && !own[n] {
						t.Errorf("%s has no color %s", f, n)
					}
				}
				for n := range has {
					if !used[n] {
						t.Errorf("nothing uses the color %s of %s", n, f)
					}
				}
				_, text, _ := strings.Cut(string(file), "{")
				if other := colors[text]; other != "" && other != f {
					t.Errorf("%s is the same as %s", f, other)
				}
				colors[text] = f
			}
		}
	}
	if len(unused) > 0 {
		t.Errorf("no theme uses %v", unused)
	}
}

func TestThemes(t *testing.T) {
	s := start(t, false)
	visitor, b := s.browser(), s.browser().key()
	sheets := func(b *browser, light, dark string) {
		t.Helper()
		b.get("/").is(200).has(`<link rel="stylesheet" href="/static/theme-`+light+`.css?v=`, `<link rel="stylesheet" href="/static/theme-`+dark+`.css?v=`, `data-day="/static/theme-`+light+`.css?v=`)
	}
	sheets(b, "light", "dark")
	b.get("/settings").is(200).has("Dimmed", `value="system" checked`, `value="default" checked`, `name="contrast" value="1">`)
	b.part("POST", "/settings/theme", "mode", "dark", "theme", "dimmed", "contrast", "1").is(200).has(`id="colors"`, "theme-dark-dimmed-high-contrast.css", `data-scheme="dark"`).hasNot("<main")
	sheets(b, "dark-dimmed-high-contrast", "dark-dimmed-high-contrast")
	b.get("/settings").is(200).has(`value="dark" checked`, `value="dimmed" checked`, `name="contrast" value="1" checked>`)
	sheets(visitor, "light", "dark") // nobody else sees it
	if p := b.post("/settings/theme", "mode", "system", "theme", "tritanopia").is(200); p.Path != "/settings" {
		t.Errorf("after the form: %s", p.Path)
	}
	sheets(b, "light-tritanopia", "dark-tritanopia")
	b.part("POST", "/settings/theme", "theme", "pink").is(400).has("must be default")
	b.get("/static/previews.css").is(200).has("\n.picture-dark-dimmed {", ":checked) .picture-light-default {").hasNot(":root")
}

func TestEntries(t *testing.T) {
	var tree gen.Tree
	for _, p := range []string{"flake.nix", "home/kim/files/.config/hypr/hyprland.lua", "home/kim/default.nix", "hosts/a/default.nix", "hosts/b/default.nix", ".gitignore", "x/y/z"} {
		tree = append(tree, gen.File{Path: p})
	}
	var got []string
	for _, e := range entries(tree) {
		name := strings.Repeat(" ", e.Depth) + e.Name
		if e.Folder {
			name += "/"
		}
		got = append(got, name+" "+e.Path)
	}
	want := []string{"home/kim/ home/kim", " files/.config/hypr/ home/kim/files/.config/hypr", "  hyprland.lua home/kim/files/.config/hypr/hyprland.lua", " default.nix home/kim/default.nix",
		"hosts/ hosts", " a/ hosts/a", "  default.nix hosts/a/default.nix", " b/ hosts/b", "  default.nix hosts/b/default.nix",
		"x/y/ x/y", " z x/y/z", ".gitignore .gitignore", "flake.nix flake.nix"}
	if !slices.Equal(got, want) {
		t.Errorf("got\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// See the pages of a test with a browser: NIXPLORE_SHOW=127.0.0.1:7480 go test -run TestShow
func TestShow(t *testing.T) {
	at := os.Getenv("NIXPLORE_SHOW")
	if at == "" {
		t.Skip("set NIXPLORE_SHOW to an address")
	}
	s := start(t, false)
	s.call("create_flake", everything)
	s.release("tools")
	link, _ := LoginURL(s.app, "http://"+at)
	fmt.Println(link)
	h, _ := New(s.app, Config{})
	http.ListenAndServe(at, h)
}
