package forge

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"nixplore/internal/gen"
	"nixplore/internal/model"
	"nixplore/internal/repo"
)

// answers imitates the parts of the APIs that Inspect reads.
var answers = map[string]string{
	"api.github.com/repos/old/tool":                         `{"name":"tool","owner":{"login":"acme"},"html_url":"https://github.com/acme/tool","description":"A  tool.","homepage":"","license":{"spdx_id":"Apache-2.0"}}`,
	"api.github.com/repos/old/tool/releases/latest":         `{"tag_name":"v1.4.0"}`,
	"api.github.com/repos/old/tool/contents?ref=v1.4.0":     `[{"name":"Cargo.toml"},{"name":"Cargo.lock"},{"name":"README.md"}]`,
	"raw.githubusercontent.com/acme/tool/v1.4.0/Cargo.toml": "[package]\nname = \"tool-cli\"\n[[bin]]\nname = \"tl\"\n",
	"raw.githubusercontent.com/acme/tool/v1.4.0/Cargo.lock": "[[package]]\nname = \"openssl-sys\"\n",

	"api.github.com/repos/acme/tags":                            `{"name":"tags","owner":{"login":"acme"},"html_url":"https://github.com/acme/tags","license":{"spdx_id":"NOASSERTION"},"archived":true}`,
	"api.github.com/repos/acme/tags/tags?per_page=50":           `[{"name":"1.10.0"},{"name":"1.9.0"},{"name":"2.0.0-rc1"}]`,
	"api.github.com/repos/acme/tags/contents?ref=1.10.0":        `[{"name":"go.mod"},{"name":"go.sum"}]`,
	"api.github.com/repos/acme/new":                             `{"name":"new","owner":{"login":"acme"},"html_url":"https://github.com/acme/new","license":{"spdx_id":"MIT"}}`,
	"api.github.com/repos/acme/new/tags?per_page=50":            `[]`,
	"api.github.com/repos/acme/new/commits?per_page=1":          `[{"sha":"0123abc","commit":{"committer":{"date":"2026-11-05T10:00:00Z"}}}]`,
	"api.github.com/repos/acme/new/contents?ref=0123abc":        `[{"name":"pyproject.toml"}]`,
	"raw.githubusercontent.com/acme/new/0123abc/pyproject.toml": "[build-system]\nrequires = [\"hatchling>=1\"]\n[project]\nname = \"new\"\ndependencies = [\"Requests[socks]>=2\", \"tomli; python_version < '3.11'\", \"ruamel.yaml\"]\nscripts = { other = \"a:b\", new = \"a:c\" }\n",

	"gitlab.com/api/v4/projects/group%2Fsub%2Ftool?license=true":                                 `{"description":"X","web_url":"https://gitlab.com/group/sub/tool","license":{"key":"gpl-3.0"}}`,
	"gitlab.com/api/v4/projects/group%2Fsub%2Ftool/repository/tags?per_page=50":                  `[{"name":"release-2.1"}]`,
	"gitlab.com/api/v4/projects/group%2Fsub%2Ftool/repository/tree?per_page=100&ref=release-2.1": `[{"name":"meson.build"}]`,

	"codeberg.org/api/v1/repos/a/b":                              `{"description":"Y","html_url":"https://codeberg.org/a/b","default_branch":"main","licenses":["EUPL-1.2"]}`,
	"codeberg.org/api/v1/repos/a/b/tags?limit=50":                `[{"name":"v0.3"}]`,
	"codeberg.org/api/v1/repos/a/b/git/trees/v0.3?per_page=1000": `{"tree":[{"path":"package.json"},{"path":"pnpm-lock.yaml"}]}`,
	"pypi.org/pypi/my-tool/json":                                 `{"info":{"name":"My-Tool","version":"3.1","summary":"Z","license_expression":"BSD-3-Clause","requires_dist":["click>=8","pytest; extra == 'test'"]},"urls":[{"packagetype":"sdist","filename":"my_tool-3.1.tar.gz"}]}`,
	"crates.io/api/v1/crates/thing":                              `{"crate":{"description":"W","max_stable_version":"0.9.1","repository":"https://example.org/thing"},"versions":[{"num":"0.9.1","license":"MIT OR Apache-2.0","bin_names":["thing"]}]}`,
	"registry.npmjs.org/@scope%2Ftool/latest":                    `{"version":"5.0.0","description":"V","license":"ISC","bin":{"tool":"x.js"}}`,
}

func fake(t *testing.T) *Client {
	c := &Client{Base: map[string]string{}}
	for a := range answers {
		host, _, _ := strings.Cut(a, "/")
		if c.Base[host] != "" {
			continue
		}
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if a, ok := answers[host+r.URL.RequestURI()]; ok {
				w.Write([]byte(a))
				return
			}
			http.NotFound(w, r)
		}))
		t.Cleanup(srv.Close)
		c.Base[host] = srv.URL
	}
	return c
}

func TestInspect(t *testing.T) {
	c := fake(t)
	for address, want := range map[string]struct {
		name  string
		pkg   model.PackageSpec
		notes []string
	}{
		"github.com/old/tool": {"tool", model.PackageSpec{Builder: "rust", Version: "1.4.0", Source: model.Source{Type: "github", Owner: "acme", Repo: "tool"},
			Homepage: "https://github.com/acme/tool", License: "asl20", MainProgram: "tl", Inputs: []string{"openssl"}, NativeInputs: []string{"pkg-config"}}, nil},
		"github.com/acme/tags": {"tags", model.PackageSpec{Builder: "go", Version: "1.10.0", Source: model.Source{Type: "github", Owner: "acme", Repo: "tags", Rev: "${version}"},
			Homepage: "https://github.com/acme/tags"}, []string{"license", "archived"}},
		"github.com/acme/new": {"new", model.PackageSpec{Builder: "python", Version: "0-unstable-2026-11-05", Source: model.Source{Type: "github", Owner: "acme", Repo: "new", Rev: "0123abc"},
			Homepage: "https://github.com/acme/new", License: "mit", BuildSystem: []string{"hatchling"}, PythonDeps: []string{"requests", "ruamel-yaml"}}, []string{"no releases"}},
		"gitlab.com/group/sub/tool": {"tool", model.PackageSpec{Builder: "meson", Version: "2.1", Source: model.Source{Type: "gitlab", Owner: "group/sub", Repo: "tool", Rev: "release-${version}"},
			Homepage: "https://gitlab.com/group/sub/tool", License: "gpl3Only"}, nil},
		"codeberg.org/a/b": {"b", model.PackageSpec{Builder: "node", Version: "0.3", Source: model.Source{Type: "codeberg", Owner: "a", Repo: "b"},
			Homepage: "https://codeberg.org/a/b", License: "eupl12"}, []string{"does not use npm"}},
		"pypi.org/project/my-tool": {"my-tool", model.PackageSpec{Builder: "python", Version: "3.1", Source: model.Source{Type: "pypi", Repo: "my_tool"},
			Homepage: "https://pypi.org/project/My-Tool/", License: "bsd3", PythonDeps: []string{"click"}}, []string{"build backend"}},
		"crates.io/crates/thing": {"thing", model.PackageSpec{Builder: "rust", Version: "0.9.1", Source: model.Source{Type: "crates", Repo: "thing"},
			Homepage: "https://example.org/thing", License: "mit"}, nil},
		"npmjs.com/package/@scope/tool": {"tool", model.PackageSpec{Builder: "node", Version: "5.0.0", Source: model.Source{Type: "url", URL: "https://registry.npmjs.org/@scope/tool/-/tool-${version}.tgz"},
			Homepage: "https://www.npmjs.com/package/@scope/tool", License: "isc"}, []string{"package-lock.json"}},
		"https://example.org/tool-2.1.0-linux-amd64.tar.gz": {"tool", model.PackageSpec{Builder: "binary", Version: "2.1.0", Source: model.Source{Type: "url", URL: "https://example.org/tool-${version}-linux-amd64.tar.gz"}}, nil},
		"https://example.org/tool-2.1.0.tar.xz":             {"tool", model.PackageSpec{Builder: "stdenv", Version: "2.1.0", Source: model.Source{Type: "url", URL: "https://example.org/tool-${version}.tar.xz"}}, []string{"assumes"}},
	} {
		p, err := c.Inspect(context.Background(), address)
		if err != nil {
			t.Errorf("%s: %v", address, err)
			continue
		}
		got, _ := json.Marshal(p.Package)
		expected, _ := json.Marshal(want.pkg)
		if p.Name != want.name || string(got) != string(expected) {
			t.Errorf("%s: %s\n got %s\nwant %s", address, p.Name, got, expected)
		}
		if len(p.Notes) != len(want.notes) {
			t.Errorf("%s: notes %q", address, p.Notes)
			continue
		}
		for i, n := range want.notes {
			if !slices.ContainsFunc(p.Notes, func(s string) bool { return strings.Contains(s, n) }) {
				t.Errorf("%s: note %d %q is not in %q", address, i, n, p.Notes)
			}
		}
	}
	if _, err := c.Inspect(context.Background(), "github.com/acme/missing"); err == nil || !strings.Contains(err.Error(), "does not exist") {
		t.Errorf("missing project: %v", err)
	}
}

// TestLimit packages projects after GitHub stopped answering questions.
func TestLimit(t *testing.T) {
	c := fake(t)
	c.GitHub = t.TempDir()
	busy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/repos/acme/half" { // the last answer
			w.Write([]byte(`{"name":"half","owner":{"login":"acme"},"html_url":"https://github.com/acme/half","description":"Half","license":{"spdx_id":"MIT"}}`))
			return
		}
		http.Error(w, `{"message":"API rate limit exceeded"}`, http.StatusForbidden)
	}))
	t.Cleanup(busy.Close)
	web := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		to := map[string]string{
			"/old/tool/releases/latest": "/acme/tool/releases/latest", "/acme/tool/releases/latest": "/acme/tool/releases/tag/v1.4.0",
			"/acme/tags/releases/latest": "/acme/tags/releases", "/acme/new/releases/latest": "/acme/new/releases", "/acme/half/releases/latest": "/acme/half/releases",
			"/acme/closed/releases/latest": "/acme/closed/releases",
		}[r.URL.Path]
		switch {
		case to != "":
			http.Redirect(w, r, to, http.StatusFound)
		case strings.Contains(r.URL.Path, "/releases") && !strings.Contains(r.URL.Path, "missing"):
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(web.Close)
	c.Base["api.github.com"], c.Base["github.com"] = busy.URL, web.URL
	commit := func(name, tag string, files ...string) string {
		t.Helper()
		r, err := repo.Open(context.Background(), filepath.Join(c.GitHub, "acme", name))
		if err != nil {
			t.Fatal(err)
		}
		var tree gen.Tree
		for _, f := range files {
			tree = append(tree, gen.File{Path: f, Content: tag})
		}
		id, err := r.Commit(context.Background(), repo.Commit{Tree: tree, Message: "x", Author: repo.Person{Name: "a", Email: "a@example.org"}, Tag: tag, When: time.Date(2026, 11, 5, 23, 0, 0, 0, time.UTC)})
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	commit("tool", "v1.4.0", "Cargo.toml", "Cargo.lock", "src/main.rs")
	commit("tool", "", "go.mod")
	commit("tags", "1.10.0", "go.mod", "go.sum")
	commit("tags", "1.9.0", "meson.build")
	commit("tags", "2.0.0-rc1", "meson.build")
	id := commit("new", "", "CMakeLists.txt")
	commit("half", "v2", "meson.build")
	for address, want := range map[string]model.PackageSpec{
		"github.com/old/tool": {Builder: "rust", Version: "1.4.0", Source: model.Source{Type: "github", Owner: "acme", Repo: "tool"},
			Homepage: "https://github.com/acme/tool", MainProgram: "tl", Inputs: []string{"openssl"}, NativeInputs: []string{"pkg-config"}},
		"github.com/acme/tags":                    {Builder: "go", Version: "1.10.0", Source: model.Source{Type: "github", Owner: "acme", Repo: "tags", Rev: "${version}"}, Homepage: "https://github.com/acme/tags"},
		"github.com/acme/tags/releases/tag/1.9.0": {Builder: "meson", Version: "1.9.0", Source: model.Source{Type: "github", Owner: "acme", Repo: "tags", Rev: "${version}"}, Homepage: "https://github.com/acme/tags"},
		"github.com/acme/new":                     {Builder: "cmake", Version: "0-unstable-2026-11-05", Source: model.Source{Type: "github", Owner: "acme", Repo: "new", Rev: id}, Homepage: "https://github.com/acme/new"},
		"github.com/acme/half":                    {Builder: "meson", Version: "2", Source: model.Source{Type: "github", Owner: "acme", Repo: "half"}, Homepage: "https://github.com/acme/half"},
	} {
		p, err := c.Inspect(context.Background(), address)
		if err != nil {
			t.Errorf("%s: %v", address, err)
			continue
		}
		got, _ := json.Marshal(p.Package)
		expected, _ := json.Marshal(want)
		if string(got) != string(expected) || p.Description != "" {
			t.Errorf("%s: %s\n got %s\nwant %s", address, p.Description, got, expected)
		}
		if len(p.Notes) == 0 || !strings.Contains(p.Notes[0], "license are missing") || strings.Contains(strings.Join(p.Notes[1:], " "), "license") {
			t.Errorf("%s: notes %q", address, p.Notes)
		}
	}
	for address, want := range map[string]string{"github.com/acme/missing": "does not exist", "github.com/acme/closed": "fill in the form yourself"} {
		if _, err := c.Inspect(context.Background(), address); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", address, err)
		}
	}
}

// TestInspectLive asks the real services.
func TestInspectLive(t *testing.T) {
	if os.Getenv("NIXPLORE_LIVE_TESTS") == "" {
		t.Skip("set NIXPLORE_LIVE_TESTS=1 to use the network")
	}
	var c Client
	for address, builder := range map[string]string{
		"github.com/sharkdp/hexyl":                          "rust",
		"https://github.com/charmbracelet/glow":             "go",
		"https://gitlab.com/gitlab-org/cli":                 "go",
		"https://codeberg.org/forgejo/forgejo":              "go",
		"https://pypi.org/project/httpie/":                  "python",
		"https://crates.io/crates/hexyl":                    "rust",
		"https://www.npmjs.com/package/cowsay":              "node",
		"https://ftp.gnu.org/gnu/hello/hello-2.12.1.tar.gz": "stdenv",
	} {
		t.Run(address, func(t *testing.T) {
			t.Parallel()
			p, err := c.Inspect(context.Background(), address)
			if errors.Is(err, errNoAnswer) {
				t.Skip(err)
			}
			if err != nil {
				t.Fatal(err)
			}
			data, _ := json.Marshal(p)
			t.Logf("%s", data)
			if p.Package.Builder != builder || p.Package.Version == "" {
				t.Errorf("builder %s, version %q", p.Package.Builder, p.Package.Version)
			}
		})
	}
}
