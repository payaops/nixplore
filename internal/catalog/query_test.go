package catalog

import (
	"errors"
	"slices"
	"strings"
	"testing"
)

func TestParseQuery(t *testing.T) {
	show := func(groups [][]term) string {
		var or []string
		for _, g := range groups {
			var and []string
			for _, x := range g {
				s := ""
				if x.not {
					s = "not "
				}
				if x.op != 0 {
					s += string(x.op) + " "
				}
				and = append(and, s+x.text)
			}
			or = append(or, strings.Join(and, ", "))
		}
		return strings.Join(or, " | ")
	}
	for q, want := range map[string]string{
		"=firefox":                       "= firefox",
		"Browser !=firefox !^lib":        "browser, not = firefox, not ^ lib",
		"^nix fox$":                      "^ nix, $ fox",
		"^services.nginx.enable$":        "w services.nginx.enable",
		"a|b c| |":                       "a | b, c",
		`"web server" !"mail server"`:    `" web server, not " mail server`,
		`="hello world"`:                 "= hello world",
		`"open`:                          `" open`,
		"~fierfox":                       "~ fierfox",
		"!x$":                            "not $ x",
		"vim -!- %":                      "", // nothing special
		"c++":                            "",
		"~/.config $HOME = ^ ! ~ a != b": "",
		`services.nginx.virtualHosts."example.org"`: "",
		"|":  "",
		"$":  "",
		`""`: "",
	} {
		groups, err := parseQuery(q)
		if err != nil || show(groups) != want {
			t.Errorf("%s: got %q %v, want %q", q, show(groups), err, want)
		}
	}
	if _, err := parseQuery(strings.Repeat("!x ", 25)); !errors.Is(err, ErrQuery) {
		t.Errorf("got %v", err)
	}
}

func TestOperators(t *testing.T) {
	c, _ := fixture(t)
	for q, want := range map[string]string{
		"=firefox":             "firefox",
		"=requests":            "python3Packages.requests",
		"=rg":                  "ripgrep",
		"^fire":                "firefox firefoxpwa",
		"fox$":                 "firefox",
		"firefox !=firefox":    "firefoxpwa",
		"firefox !pwa":         "firefox",
		"=nginx | =hello":      "hello nginx",
		`"silver searcher"`:    "ripgrep",
		`"searcher silver"`:    "",
		"~fierfox":             "firefox",
		"~fierfox !tool":       "firefox",
		`!web !^p !^v !=steam`: "hello ripgrep",
		"fierfox":              "firefox",
		"firefox brwser":       "",
		"fierfox browser":      "firefox",
		"helo greeting":        "hello",
		"xx":                   "",
		"rippgrep":             "ripgrep",
		`=x" OR 1=1 --`:        "",
		`="%"`:                 "",
		"^python3packages.req": "python3Packages.requests",
	} {
		r, err := c.SearchPackages(t.Context(), PackageQuery{Query: q})
		if err != nil {
			t.Fatal(err)
		}
		got := attrs(r.Packages)
		slices.Sort(got)
		if strings.Join(got, " ") != want || r.Total != len(got) {
			t.Errorf("%s: got %v of %d, want %s", q, got, r.Total, want)
		}
		if similar := !strings.ContainsAny(q, "~=^!") && want != "" && !strings.HasSuffix(q, "$") && q[0] != '"'; r.Similar != similar {
			t.Errorf("%s: similar is %v", q, r.Similar)
		}
	}
	for q, want := range map[string]string{
		"=nginx enable$":                  "services.nginx.enable",
		"=http_port":                      "services.grafana.settings.server.http_port",
		"^services.nginx !virtualhosts":   "services.nginx.enable services.nginx.package",
		"^services.nginx.enable$":         "services.nginx.enable",
		"~ngnix.enable | =firefox":        "programs.firefox.enable",
		"~ngnix enable$":                  "services.nginx.enable",
		"ngnix enable":                    "services.nginx.enable",
		"nginx !root !proxypass =package": "services.nginx.package",
	} {
		r, err := c.SearchOptions(t.Context(), OptionQuery{Query: q})
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, o := range r.Options {
			got = append(got, o.Path)
		}
		slices.Sort(got)
		if strings.Join(got, " ") != want || r.Total != len(got) {
			t.Errorf("%s: got %v of %d, want %s", q, got, r.Total, want)
		}
	}
	// The next page of results that are counted on the way.
	if r, err := c.SearchPackages(t.Context(), PackageQuery{Query: "^fire", Limit: 1, Offset: 1}); err != nil || r.Total != 2 || len(r.Packages) != 1 {
		t.Errorf("got %+v %v", r, err)
	}
}

func TestRelated(t *testing.T) {
	c, _ := fixture(t)
	index := `{"packages":{
 "firefox":{"pname":"firefox","version":"1","meta":{"description":"Web browser built from Firefox source tree","homepage":"https://firefox.example/","position":"pkgs/applications/networking/browsers/firefox/wrapper.nix:12",
  "maintainers":[{"name":"Ada","github":"ada","matrix":"@ada:example.org","email":"ada@example.org"},{"name":"Bob"},{"name":"Eve","github":"../x","matrix":"javascript:alert(1)"}]}},
 "firefox-bin":{"pname":"firefox-bin","version":"1","meta":{"description":"Prebuilt","homepage":"https://firefox.example"}},
 "firefox_2":{"pname":"firefox","version":"2","meta":{"description":"Web browser built from Firefox source tree"}},
 "firefox-themes":{"pname":"firefox-themes","version":"2","meta":{"description":"Colors","homepage":"https://elsewhere.example"}},
 "falkon":{"pname":"falkon","version":"1","meta":{"description":"Web browser for the desktop","position":"pkgs/applications/networking/browsers/falkon/default.nix:12"}},
 "proxy":{"pname":"proxy","version":"1","meta":{"description":"Web proxy that no browser needs","position":"pkgs/servers/http/proxy/default.nix:12"}}}}`
	if _, err := c.LoadPackages(t.Context(), "26.11", "x", strings.NewReader(index)); err != nil {
		t.Fatal(err)
	}
	p, err := c.Package(t.Context(), "", "firefox")
	if err != nil {
		t.Fatal(err)
	}
	if want := []Person{{"Ada", "ada", "@ada:example.org"}, {Name: "Bob"}, {Name: "Eve"}}; !slices.Equal(p.People, want) || len(p.Maintainers) != 3 {
		t.Errorf("got %+v", p.People)
	}
	r, err := c.Related(t.Context(), "", p, 9)
	var got []string
	for _, x := range r {
		s := x.Attr
		if x.Variant {
			s += "*"
		}
		got = append(got, s)
	}
	slices.Sort(got)
	if want := "falkon firefox-bin* firefox_2*"; err != nil || strings.Join(got, " ") != want {
		t.Errorf("got %v %v, want %s", got, err, want)
	}
}
