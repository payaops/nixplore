package catalog

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/andybalholm/brotli"

	"nixplore/internal/known"
	"nixplore/internal/nixtest"
)

const packagesFixture = `{"version":2,"packages":{
 "firefox":{"pname":"firefox","version":"150.0","meta":{"description":"Web browser built from Firefox source tree","mainProgram":"firefox","license":{"free":true,"spdxId":"MPL-2.0"},"platforms":["x86_64-linux","aarch64-linux"],"position":"pkgs/applications/networking/browsers/firefox/wrapper.nix:12","homepage":["https://www.firefox.com"]}},
 "firefoxpwa":{"pname":"firefoxpwa","version":"2","meta":{"description":"Tool to install web apps in Firefox","mainProgram":"firefoxpwa","license":[{"free":true,"spdxId":"MPL-2.0"}]}},
 "hello":{"pname":"hello","version":"2.12","meta":{"description":"Program that produces a familiar, friendly greeting","mainProgram":"hello","license":{"free":true,"fullName":"GPL"}}},
 "steam":{"pname":"steam","version":"1","meta":{"description":"Digital distribution platform","license":{"free":false,"fullName":"Unfree"},"platforms":["x86_64-linux"]}},
 "ripgrep":{"pname":"ripgrep","version":"15","meta":{"description":"Utility that combines the usability of The Silver Searcher with the raw speed of grep","mainProgram":"rg"}},
 "nginx":{"pname":"nginx","version":"1.30","meta":{"description":"Reverse proxy and lightweight webserver","mainProgram":"nginx"}},
 "python3":{"pname":"python3","version":"3.14.1","meta":{"description":"High-level dynamically-typed programming language","mainProgram":"python3"}},
 "python313Packages.requests":{"pname":"requests","version":"1","meta":{"description":"HTTP library for Python"}},
 "python314Packages.requests":{"pname":"requests","version":"2","meta":{"description":"HTTP library for Python"}},
 "linuxPackages_zen.zfs":{"pname":"zfs","version":"1","meta":{}},
 "vimPlugins.telescope-nvim":{"pname":"telescope.nvim","version":"1","meta":{"description":"Find, filter, preview, pick"}}
}}`

const optionsFixture = `{
 "services.nginx.enable":{"type":"boolean","description":"Whether to enable Nginx Web Server.","default":{"_type":"literalExpression","text":"false"},"declarations":["nixos/modules/services/web-servers/nginx/default.nix"],"loc":["services","nginx","enable"],"readOnly":false},
 "services.nginx.virtualHosts":{"type":"attribute set of (submodule)","description":"Declarative vhost config","declarations":["nixos/modules/services/web-servers/nginx/default.nix"]},
 "services.nginx.virtualHosts.<name>.root":{"type":"null or absolute path","description":"The path of the web root directory.","declarations":["nixos/modules/services/web-servers/nginx/default.nix"]},
 "services.nginx.virtualHosts.<name>.locations.<name>.proxyPass":{"type":"null or string","description":"Adds proxy_pass directive.","declarations":["nixos/modules/services/web-servers/nginx/default.nix"]},
 "services.nginx.package":{"type":"package","description":"Nginx package to use.","declarations":["nixos/modules/services/web-servers/nginx/default.nix"]},
 "services.grafana.settings":{"type":"open submodule of attribute set of section of an INI file (attrsOf atom)","description":"Grafana settings.","declarations":["nixos/modules/services/monitoring/grafana.nix"]},
 "services.grafana.settings.server.http_port":{"type":"16 bit unsigned integer; between 0 and 65535 (both inclusive)","description":"Listening port.","declarations":["nixos/modules/services/monitoring/grafana.nix"]},
 "services.desktopManager.gnome.enable":{"type":"boolean","description":"Whether to enable GNOME.","declarations":["nixos/modules/services/desktop-managers/gnome.nix"]},
 "boot.kernel.sysctl":{"type":"attribute set of (sysctl option value)","description":"Runtime parameters of the Linux kernel.","declarations":["nixos/modules/config/sysctl.nix"]},
 "boot.kernel.sysctl.\"net.core.rmem_max\"":{"type":"null or unsigned integer, meaning >=0","description":"Maximum receive buffer.","declarations":["nixos/modules/config/sysctl.nix"]},
 "programs.firefox.enable":{"type":"boolean","description":"Whether to enable the Firefox web browser.","declarations":["nixos/modules/programs/firefox.nix"]},
 "system.build.toplevel":{"type":"package","readOnly":true,"declarations":[]}
}`

func fixture(t *testing.T) (*Catalog, *int) {
	t.Helper()
	hits := 0
	pack := func(s string) []byte {
		var b bytes.Buffer
		w := brotli.NewWriter(&b)
		w.Write([]byte(s))
		w.Close()
		return b.Bytes()
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/nixos-26.11/{file}", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/nixos/26.11/nixos-26.11.100.abcdef/"+r.PathValue("file"), http.StatusFound)
	})
	mux.HandleFunc("/nixos/26.11/nixos-26.11.100.abcdef/packages.json.br", func(w http.ResponseWriter, _ *http.Request) { hits++; w.Write(pack(packagesFixture)) })
	mux.HandleFunc("/nixos/26.11/nixos-26.11.100.abcdef/options.json.br", func(w http.ResponseWriter, _ *http.Request) { w.Write(pack(optionsFixture)) })
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	c, err := Open(filepath.Join(t.TempDir(), "catalog.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	c.Mirror = srv.URL
	if err := c.Sync(t.Context(), SyncOptions{Sources: []string{"packages", "nixos"}, Release: "26.11"}); err != nil {
		t.Fatal(err)
	}
	return c, &hits
}

func attrs(ps []Package) (out []string) {
	for _, p := range ps {
		out = append(out, p.Attr)
	}
	return out
}

func TestPackages(t *testing.T) {
	c, _ := fixture(t)
	ctx := t.Context()
	search := func(q PackageQuery) []string {
		t.Helper()
		r, err := c.SearchPackages(ctx, q)
		if err != nil {
			t.Fatal(err)
		}
		if r.Total != len(r.Packages) {
			t.Errorf("%+v: total %d but %d results", q, r.Total, len(r.Packages))
		}
		return attrs(r.Packages)
	}
	if got := search(PackageQuery{Query: "firefox"}); !slices.Equal(got, []string{"firefox", "firefoxpwa"}) {
		t.Errorf("firefox: %v", got)
	}
	if got := search(PackageQuery{Query: "rg"}); len(got) == 0 || got[0] != "ripgrep" {
		t.Errorf("command name: %v", got)
	}
	if got := search(PackageQuery{Query: "fox"}); len(got) != 2 {
		t.Errorf("substring: %v", got)
	}
	if got := search(PackageQuery{Query: "requests"}); !slices.Equal(got, []string{"python3Packages.requests"}) {
		t.Errorf("one Python set should remain: %v", got)
	}
	if got := search(PackageQuery{Query: "steam", FreeOnly: true}); len(got) != 0 {
		t.Errorf("free only: %v", got)
	}
	if got := search(PackageQuery{Query: "firefox", System: "aarch64-darwin"}); !slices.Equal(got, []string{"firefoxpwa"}) {
		t.Errorf("by system: %v", got)
	}
	if got := search(PackageQuery{Category: "browsers"}); !slices.Equal(got, []string{"firefox"}) {
		t.Errorf("by category: %v", got)
	}
	if got := search(PackageQuery{Collection: "vimPlugins"}); !slices.Equal(got, []string{"vimPlugins.telescope-nvim"}) {
		t.Errorf("by collection: %v", got)
	}
	for _, q := range []string{`"`, `*`, `a"b OR c`, `NEAR(`, "%", "'; DROP TABLE packages; --", "über"} {
		search(PackageQuery{Query: q}) // must not fail
	}
	p, err := c.Package(ctx, "nixos-26.11", "pkgs.firefox")
	if err != nil || p.Homepage != "https://www.firefox.com" || !p.Free || p.Licenses[0] != "MPL-2.0" || len(p.Platforms) != 2 {
		t.Errorf("Package: %+v, %v", p, err)
	}
	if p, err := c.Package(ctx, "", "python314Packages.requests"); err != nil || p.Version != "2" {
		t.Errorf("Python alias: %+v, %v", p, err)
	}
	if _, err := c.Package(ctx, "", "linuxPackages_zen.zfs"); !errors.Is(err, ErrNotFound) {
		t.Errorf("duplicate sets should be skipped: %v", err)
	}
	if got := c.SimilarPackages(ctx, "", "fierfox", 3); len(got) == 0 || got[0] != "firefox" {
		t.Errorf("similar: %v", got)
	}
	mods, err := c.ModulesFor(ctx, "nixos", "", p, true)
	if err != nil || len(mods) != 1 || mods[0].Path != "programs.firefox.enable" {
		t.Errorf("modules: %+v, %v", mods, err)
	}
	// Packages with the name of another one: the module installs that one.
	for attr, want := range map[string][2]int{"firefox-bin": {1, 0}, "emacsPackages.firefox": {0, 0}, "otherPackages.firefox-esr": {0, 0}} {
		for i, exact := range []bool{false, true} {
			if m, err := c.ModulesFor(ctx, "nixos", "", Package{Attr: attr, Name: "firefox"}, exact); err != nil || len(m) != want[i] {
				t.Errorf("modules of %s (exact: %v): %+v, %v", attr, exact, m, err)
			}
		}
	}
	cats, err := c.PackageCategoryCounts(ctx, "")
	if err != nil || len(cats) == 0 || cats[0].ID != "browsers" || cats[0].Count != 1 {
		t.Errorf("categories: %+v, %v", cats, err)
	}
}

func TestOptions(t *testing.T) {
	c, _ := fixture(t)
	ctx := t.Context()
	r, err := c.SearchOptions(ctx, OptionQuery{Query: "nginx"})
	if err != nil || len(r.Options) == 0 || r.Options[0].Path != "services.nginx.enable" {
		t.Errorf("nginx: %+v, %v", r, err)
	}
	if r, _ := c.SearchOptions(ctx, OptionQuery{Query: "virtual hosts"}); len(r.Options) == 0 {
		t.Error("camelCase words are not searchable")
	}
	if r, _ := c.SearchOptions(ctx, OptionQuery{Modules: true, Category: "desktop"}); r.Total != 1 {
		t.Errorf("modules by category: %+v", r)
	}
	if r, _ := c.SearchOptions(ctx, OptionQuery{Prefix: "services.nginx"}); r.Total != 5 {
		t.Errorf("prefix: %d", r.Total)
	}
	x, err := c.Index(ctx, "nixos", "")
	if err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]string{
		"services.nginx.enable":                                             "services.nginx.enable",
		`services.nginx.virtualHosts."example.org".root`:                    "services.nginx.virtualHosts.<name>.root",
		`services.nginx.virtualHosts."example.org".locations."/".proxyPass`: "services.nginx.virtualHosts.<name>.locations.<name>.proxyPass",
		"services.grafana.settings.server.http_port":                        "services.grafana.settings.server.http_port",
		"services.grafana.settings.smtp.host":                               "services.grafana.settings",
		`boot.kernel.sysctl."net.core.rmem_max"`:                            `boot.kernel.sysctl."net.core.rmem_max"`,
		`boot.kernel.sysctl."net.ipv4.ip_forward"`:                          "boot.kernel.sysctl",
	} {
		if m, err := x.Find(ctx, path); err != nil || m.Option.Path != want {
			t.Errorf("Find(%s) = %q, %v, want %q", path, m.Option.Path, err, want)
		}
	}
	if m, err := x.Find(ctx, `services.nginx.virtualHosts."a.b"`); err != nil || m.Option.Path != "services.nginx.virtualHosts" || !m.Group {
		t.Errorf("a named entry should be recognised: %+v, %v", m, err)
	}
	if m, err := x.Find(ctx, "services.nginx"); err != nil || !m.Group {
		t.Errorf("a group should be recognised: %+v, %v", m, err)
	}
	for _, path := range []string{"services.nginx.enabel", `services.nginx.virtualHosts."a.b".rot`, "services.nginx.enable.foo", "nope", "system.build.toplevel"} {
		if _, err := x.Find(ctx, path); !errors.Is(err, ErrNotFound) {
			t.Errorf("Find(%s) should fail, got %v", path, err)
		}
	}
	if got := x.SimilarOptions(ctx, "services.nginx.enabel", 3); len(got) == 0 || got[0] != "services.nginx.enable" {
		t.Errorf("typo: %v", got)
	}
	if got := x.SimilarOptions(ctx, "services.xserver.desktopManager.gnome.enable", 3); len(got) == 0 || got[0] != "services.desktopManager.gnome.enable" {
		t.Errorf("moved: %v", got)
	}
	nodes, err := c.Children(ctx, "nixos", "", "services.nginx")
	if err != nil || len(nodes) != 3 || nodes[2].Name != "virtualHosts" || nodes[2].Options != 3 || nodes[2].Option == nil {
		t.Errorf("children: %+v, %v", nodes, err)
	}
	if roots, _ := c.Children(ctx, "nixos", "", ""); len(roots) != 3 {
		t.Errorf("roots: %+v", roots)
	}
}

func TestSyncIsIncremental(t *testing.T) {
	c, hits := fixture(t)
	var log []string
	o := SyncOptions{Sources: []string{"packages"}, Release: "26.11", Log: func(f string, a ...any) { log = append(log, f) }}
	if err := c.Sync(t.Context(), o); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(log, "\n"), "up to date") {
		t.Errorf("unchanged data was indexed again: %v", log)
	}
	if *hits != 2 {
		t.Errorf("%d downloads", *hits)
	}
	c.Mirror = "http://127.0.0.1:1"
	if err := c.Sync(t.Context(), o); err == nil {
		t.Error("an unreachable mirror should be reported")
	}
	if r, _ := c.SearchPackages(t.Context(), PackageQuery{Query: "firefox"}); r.Total != 2 {
		t.Error("a failed sync must keep the old index")
	}
	st, err := c.Status(t.Context())
	if err != nil || !slices.ContainsFunc(st, func(s Source) bool { return s.ID == "packages" && s.Error != "" && s.Count > 0 }) {
		t.Errorf("status: %+v, %v", st, err)
	}
}

func TestMatchPlatform(t *testing.T) {
	for in, want := range map[string]string{
		`{"cpu":{"bits":64},"kernel":{"execFormat":{"name":"elf"},"families":{},"name":"linux"}}`: "x86_64-linux aarch64-linux",
		`{"cpu":{"bits":64,"family":"x86"},"kernel":{"families":{},"name":"linux"}}`:              "x86_64-linux",
		`{"cpu":{"bits":64},"kernel":{"families":{"darwin":{"name":"darwin"}}}}`:                  "aarch64-darwin",
		`{"cpu":{"bits":64},"kernel":{"families":{"bsd":{"name":"bsd"}}}}`:                        "",
		`{"cpu":{"bits":32}}`: "",
	} {
		if got := strings.Join(matchPlatform(json.RawMessage(in)), " "); got != want {
			t.Errorf("%s: %q, want %q", in, got, want)
		}
	}
}

func TestParseType(t *testing.T) {
	cases := []struct{ typ, value, want string }{
		{"boolean", `true`, ""},
		{"boolean", `"yes"`, "must be true or false"},
		{"null or boolean", `null`, ""},
		{"16 bit unsigned integer; between 0 and 65535 (both inclusive)", `70000`, "must be at most 65535"},
		{"signed integer", `1.5`, "must be a whole number"},
		{"list of string", `["a", 1]`, "every item must be text"},
		{"list of (string or package)", `["a", 1]`, ""},
		{"attribute set of string", `{"a": 1}`, "a must be text"},
		{`one of "a", "b"`, `"c"`, "must be one of: a, b"},
		{`null or one of "a", "b"`, `null`, ""},
		{"package", `"hello"`, "must be a package expression, such as pkgs.hello"},
		{"package", `{"$nix": "pkgs.hello"}`, ""},
		{"absolute path", `"etc/x"`, "must be an absolute path"},
		{"something nobody has heard of", `[1]`, ""},
		{"string", `null`, "cannot be null"},
		{"non-empty string", `""`, "cannot be empty"},
	}
	for _, c := range cases {
		if got := ParseType(c.typ).Check(json.RawMessage(c.value)); got != c.want {
			t.Errorf("%s with %s: %q, want %q", c.typ, c.value, got, c.want)
		}
	}
}

func TestParseInput(t *testing.T) {
	cases := []struct{ typ, in, want string }{
		{"boolean", "yes", `true`},
		{"null or boolean", "null", `null`},
		{"signed integer", " 42 ", `42`},
		{"string", "hello world", `"hello world"`},
		{"string", `"quoted"`, `"quoted"`},
		{"strings concatenated with \"\\n\"", "a\r\nb", `"a\nb\n"`},
		{"list of string", "a, b", `["a","b"]`},
		{"list of string", "one line\nanother, with comma", `["one line","another, with comma"]`},
		{"list of string", `["a"]`, `["a"]`},
		{"list of package", "git vim", `[{"$nix":"pkgs.git"},{"$nix":"pkgs.vim"}]`},
		{"list of package", "[ pkgs.git ]", `{"$nix":"[ pkgs.git ]"}`},
		{"list of 16 bit unsigned integer; between 0 and 65535 (both inclusive)", "80 443", `[80,443]`},
		{"package", "hello", `{"$nix":"pkgs.hello"}`},
		{`one of "a", 5`, "5", `5`},
		{"boolean", "config.services.nginx.enable", `{"$nix":"config.services.nginx.enable"}`},
		{"attribute set of string", `{"a": "b"}`, `{"a": "b"}`},
		{"attribute set of string", `{ a = "b"; }`, `{"$nix":"{ a = \"b\"; }"}`},
		{"absolute path", "/srv", `"/srv"`},
	}
	for _, c := range cases {
		got, err := ParseType(c.typ).ParseInput(c.in)
		if err != nil || string(got) != c.want {
			t.Errorf("%s: %q gives %s, %v, want %s", c.typ, c.in, got, err, c.want)
		}
	}
	for _, c := range [][2]string{{"boolean", "maybe"}, {"signed integer", "ten"}, {`one of "a"`, "b"}, {"attribute set", "{ a = "}, {"signed integer", ""}, {"package", "hello; }"}} {
		if got, err := ParseType(c[0]).ParseInput(c[1]); err == nil {
			t.Errorf("%s should reject %q, got %s", c[0], c[1], got)
		}
	}
}

// TestRealIndex loads the published index files from NIXPLORE_INDEX_DIR and
// checks that common questions get the expected answer.
func TestRealIndex(t *testing.T) {
	dir := os.Getenv("NIXPLORE_INDEX_DIR")
	if dir == "" {
		t.Skip("set NIXPLORE_INDEX_DIR to a directory with packages.json.br and options.json.br")
	}
	srv := httptest.NewServer(http.StripPrefix("/nixos-unstable", http.FileServer(http.Dir(dir))))
	defer srv.Close()
	path := os.Getenv("NIXPLORE_INDEX_DB")
	if path == "" {
		path = filepath.Join(t.TempDir(), "catalog.db")
	}
	c, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.Mirror = srv.URL
	ctx := context.Background()
	if err := c.Sync(ctx, SyncOptions{Sources: []string{"packages", "nixos"}, Release: Unstable, Log: t.Logf}); err != nil {
		t.Fatal(err)
	}
	for q, want := range map[string]string{
		"firefox": "firefox", "chrome": "google-chrome", "vscode": "vscode", "vs code": "vscode", "rg": "ripgrep", "ripgrep": "ripgrep",
		"node": "nodejs", "nodejs": "nodejs", "postgres": "postgresql", "docker": "docker", "python": "python3", "discord": "discord",
		"steam": "steam", "neovim": "neovim", "nvim": "neovim", "libreoffice": "libreoffice", "gimp": "gimp", "vlc": "vlc", "git": "git", "htop": "htop",
		"requests": "python3Packages.requests", "telescope": "vimPlugins.telescope-nvim", "jetbrains mono": "jetbrains-mono", "obs": "obs-studio",
	} {
		r, err := c.SearchPackages(ctx, PackageQuery{Query: q, Release: Unstable, Limit: 5})
		if err != nil {
			t.Fatal(err)
		}
		if got := attrs(r.Packages); !slices.Contains(got, want) {
			t.Errorf("%q: %v, want %s", q, got, want)
		}
	}
	for q, want := range map[string]string{
		"nginx": "services.nginx.enable", "gnome": "services.desktopManager.gnome.enable", "openssh": "services.openssh.enable",
		"firewall ports": "networking.firewall.allowedTCPPorts", "time zone": "time.timeZone", "hostname": "networking.hostName",
		"virtual hosts": "services.nginx.virtualHosts", "steam": "programs.steam.enable", "docker": "virtualisation.docker.enable",
		"postgresql": "services.postgresql.enable", "services.postgresql.ensure": "services.postgresql.ensureUsers",
	} {
		r, err := c.SearchOptions(ctx, OptionQuery{Query: q, Release: Unstable, Limit: 8})
		if err != nil {
			t.Fatal(err)
		}
		if !slices.ContainsFunc(r.Options, func(o Option) bool { return o.Path == want }) {
			var got []string
			for _, o := range r.Options {
				got = append(got, o.Path)
			}
			t.Errorf("%q: %v, want %s", q, got, want)
		}
	}
	// How much of the documentation does the type parser understand?
	rows, err := c.db.Query("SELECT type, count(*) FROM options GROUP BY 1 ORDER BY 2 DESC")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	total, unknown := 0, 0
	for rows.Next() {
		var typ string
		var n int
		rows.Scan(&typ, &n)
		total += n
		if ParseType(typ).Kind == TAny {
			if unknown += n; n >= 40 {
				t.Logf("not understood: %5d %s", n, typ)
			}
		}
	}
	t.Logf("%d of %d option types understood", total-unknown, total)
	if unknown*6 > total {
		t.Errorf("%d of %d option types are not understood", unknown, total)
	}
}

// TestLiveSync fetches the sources that need Nix or parse upstream files.
func TestLiveSync(t *testing.T) {
	nixtest.Require(t)
	path := os.Getenv("NIXPLORE_INDEX_DB")
	if path == "" {
		path = filepath.Join(t.TempDir(), "catalog.db")
	}
	c, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.Nix, _ = exec.LookPath("nix")
	ctx := t.Context()
	for _, release := range []string{Unstable, "26.11"} {
		err := c.Sync(ctx, SyncOptions{Sources: []string{"channels", "hardware", "home", "darwin", "system-manager"}, Release: release, Log: t.Logf})
		if err != nil {
			t.Error(err)
		}
		for source, paths := range map[string][]string{
			"home":           {"programs.git.enable", "home.file", "wayland.windowManager.hyprland.enable", "programs.git.settings.user.name"},
			"darwin":         {"homebrew.casks", "system.defaults.dock.autohide", "services.yabai.enable"},
			"system-manager": {"environment.systemPackages", "services.nginx.enable", "systemd.services", "environment.etc"},
		} {
			x, err := c.Index(ctx, source, release)
			if err != nil {
				t.Errorf("%s %s: %v", source, release, err)
				continue
			}
			for _, p := range paths {
				m, err := x.Find(ctx, p)
				if err != nil {
					t.Errorf("%s %s: %s: %v", source, release, p, err)
				} else if len(m.Option.Declared) == 0 || strings.HasPrefix(m.Option.Declared[0], "/nix") {
					t.Errorf("%s: declared in %q", p, m.Option.Declared)
				} else {
					t.Logf("%s %s: %s", source, p, m.Option.DeclaredURL(release))
				}
			}
		}
	}
	for query, want := range map[string]string{"x1 carbon": "lenovo-thinkpad-x1", "framework 13": "framework", "raspberry": "raspberry-pi-4", "dell xps": "dell-xps", "common gpu nvidia": "common-gpu-nvidia"} {
		hs, err := c.Hardware(ctx, query, 5)
		if err != nil || len(hs) == 0 {
			t.Errorf("hardware %q: %v, %v", query, hs, err)
		}
		t.Logf("%s (%s): %+v", query, want, hs)
	}
	t.Logf("channels: %+v", known.Channels())
}

func TestDocumented(t *testing.T) {
	ctx := context.Background()
	c, _ := fixture(t)
	x, err := c.Index(ctx, "nixos", "")
	if err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]string{
		`services.nginx.enable`:                                       `services.nginx.enable`,
		`services.nginx`:                                              `services.nginx`,
		`services.nginx.virtualHosts."example.org"`:                   `services.nginx.virtualHosts.<name>`,
		`services.nginx.virtualHosts."example.org".locations."/a.b"`:  `services.nginx.virtualHosts.<name>.locations.<name>`,
		`services.nginx.virtualHosts.<name>.locations`:                `services.nginx.virtualHosts.<name>.locations`,
		`services.nginx.virtualHosts."example.org".locations."/".foo`: `services.nginx.virtualHosts."example.org".locations."/".foo`,
	} {
		if got := x.Documented(ctx, path); got != want {
			t.Errorf("%s: got %s, want %s", path, got, want)
		}
	}
	if got := head(`a."b.c".d.e`, 3); got != `a."b.c".d` {
		t.Errorf("head: %s", got)
	}
}
