package server

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"nixplore/internal/app"
	"nixplore/internal/catalog"
	"nixplore/internal/catalog/catalogtest"
	"nixplore/internal/nix"
	"nixplore/internal/nixtest"
	"nixplore/internal/store"
)

// site is a running server with an account.
type site struct {
	t   *testing.T
	app *app.App
	url string
	ctx context.Context // of the person at the computer, or an administrator
}

func start(t *testing.T, accounts bool) *site {
	t.Helper()
	a, err := app.Open(app.Config{Dir: t.TempDir(), Accounts: accounts})
	if err != nil {
		t.Fatal(err)
	}
	a.Catalog.Close()
	a.Catalog = catalogtest.Open(t)
	a.Nix = &nix.Nix{}
	who, err := a.LocalActor(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	s, err := New(a, Config{})
	if err != nil {
		t.Fatal(err)
	}
	web := httptest.NewServer(s)
	s.url, a.URL = web.URL, web.URL
	t.Cleanup(func() { web.Close(); a.Jobs.Close(); a.Store.Close() })
	return &site{t, a, web.URL, app.WithActor(context.Background(), who)}
}

func (s *site) token(scope store.Scope) string {
	s.t.Helper()
	k, err := s.app.CreateToken(s.ctx, app.TokenRequest{Name: "test", Scope: scope})
	if err != nil {
		s.t.Fatal(err)
	}
	return k.Secret
}

// do sends a request and returns the status and the body.
func (s *site) do(method, path, token, body string, header ...string) (int, string, http.Header) {
	s.t.Helper()
	r, err := http.NewRequest(method, s.url+path, strings.NewReader(body))
	if err != nil {
		s.t.Fatal(err)
	}
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	if body != "" {
		r.Header.Set("Content-Type", "application/json")
	}
	for i := 0; i+1 < len(header); i += 2 {
		r.Header.Set(header[i], header[i+1])
	}
	client := http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := client.Do(r)
	if err != nil {
		s.t.Fatal(err)
	}
	defer res.Body.Close()
	b, err := io.ReadAll(res.Body)
	if err != nil {
		s.t.Fatal(err)
	}
	return res.StatusCode, string(b), res.Header
}

// expect sends a request and complains when the answer is another one.
func (s *site) expect(code int, text, method, path, token, body string, header ...string) string {
	s.t.Helper()
	got, out, _ := s.do(method, path, token, body, header...)
	if got != code || !strings.Contains(out, text) {
		s.t.Errorf("%s %s: got %d, want %d with %q:\n%.600s", method, path, got, code, text, out)
	}
	return out
}

// release creates a flake with a shell and releases it.
func (s *site) release(name string) {
	s.t.Helper()
	if _, err := s.app.Call(s.ctx, "run_wizard", json.RawMessage(`{"wizard":"devshell","flake":"`+name+`","create":true}`)); err != nil {
		s.t.Fatal(app.Describe(err))
	}
	j, err := s.app.CreateRelease(s.ctx, app.ReleaseRequest{Flake: name})
	if err != nil {
		s.t.Fatal(err)
	}
	if v, err := s.app.GetJob(s.ctx, app.JobRequest{ID: j.ID, Wait: 60}); err != nil || v.Status != store.Succeeded {
		s.t.Fatalf("release: %v %+v", err, v)
	}
}

func (s *site) share(name string, v store.Visibility) *app.ShareResult {
	s.t.Helper()
	r, err := s.app.ShareFlake(s.ctx, app.ShareRequest{Flake: name, Visibility: v})
	if err != nil {
		s.t.Fatal(err)
	}
	return r
}

// The operations for administrators are only explained to administrators.
func TestAdminDocs(t *testing.T) {
	s := start(t, true)
	pages := []string{"/help", "/api/v1", "/api/v1/openapi.json"}
	admin := []string{"list_users", "create_user", "update_user", "delete_user", "sync_index"}
	s.user("kim", "")
	kim, boss := s.browser(), s.browser()
	kim.post("/login", "name", "kim", "password", "correct horse battery").is(200)
	if _, err := s.app.CreateUser(s.ctx, app.UserRequest{Name: "boss", Password: "correct horse battery", Role: store.Admin}); err != nil {
		t.Fatal(err)
	}
	boss.post("/login", "name", "boss", "password", "correct horse battery").is(200)
	for _, x := range pages {
		s.browser().get(x).is(200).has("create_flake", "create_token").hasNot(admin...)
		kim.get(x).is(200).has("create_flake", "create_token").hasNot(admin...)
		boss.get(x).is(200).has(admin...)
	}
}

// Details about the server are only for administrators.
func TestServerDetails(t *testing.T) {
	s := start(t, true)
	s.app.Catalog.Nix = ""
	if err := s.app.Catalog.Sync(s.ctx, catalog.SyncOptions{Sources: []string{"darwin"}, Release: "unstable", Force: true}); err == nil {
		t.Fatal("the index was refreshed without Nix")
	}
	s.user("kim", "")
	kim, boss := s.browser(), s.browser()
	kim.post("/login", "name", "kim", "password", "correct horse battery").is(200)
	s.browser().get("/setup").is(403).has("on the server with: nixplore open")
	if _, err := s.app.CreateUser(s.ctx, app.UserRequest{Name: "boss", Password: "correct horse battery", Role: store.Admin}); err != nil {
		t.Fatal(err)
	}
	boss.post("/login", "name", "boss", "password", "correct horse battery").is(200)

	s.browser().get("/api/v1/index_status").is(200).has("the last update failed").hasNot("needs nix")
	kim.get("/api/v1/index_status").is(200).has("the last update failed").hasNot("needs nix")
	boss.get("/api/v1/index_status").is(200).has("needs nix")
	kim.get("/settings").is(200).has("Search index", "Whole account").hasNot(`id="server"`, "#server", "needs nix", "Refresh now")
	boss.get("/settings").is(200).has(`id="server"`, "needs nix", "Refresh now")
	s.browser().get("/setup").is(403).has("Log in with your account").hasNot("nixplore open")
	s.expect(401, "log in first", "GET", "/api/v1/create_user", "", "")
	kim.get("/api/v1/create_user").is(403).has("only administrators")
}

func TestAPI(t *testing.T) {
	s := start(t, false)
	read, write, all := s.token(store.ReadScope), s.token(store.WriteScope), s.token(store.AdminScope)

	s.expect(200, `"search_packages"`, "GET", "/api/v1", "", "")
	doc := s.expect(200, `"openapi"`, "GET", "/api/v1/openapi.json", "", "")
	if !json.Valid([]byte(doc)) {
		t.Error("the description of the API is not valid JSON")
	}
	// Searching works without an account.
	s.expect(200, `"attr":"firefox"`, "GET", "/api/v1/search_packages?query=firefox&limit=3", "", "")
	s.expect(200, `"attr":"firefox"`, "POST", "/api/v1/search_packages", "", `{"query":"firefox","limit":3}`)
	s.expect(400, `did you mean`, "POST", "/api/v1/edit_flake", all, `{"flake":"x","changes":[{"do":"add_packages","name_s":["a"]}]}`)
	s.expect(404, `"not_found"`, "GET", "/api/v1/nothing", "", "")
	s.expect(404, `"not_found"`, "GET", "/api/nothing", "", "")
	s.expect(405, `use POST`, "GET", "/api/v1/create_flake?name=x", all, "")

	s.expect(401, `"unauthorized"`, "POST", "/api/v1/create_flake", "", `{"name":"one"}`)
	s.expect(401, `"unauthorized"`, "POST", "/api/v1/create_flake", "nxp_wrong", `{"name":"one"}`)
	s.expect(401, `access token`, "POST", "/api/v1/create_flake", "password", `{"name":"one"}`)
	s.expect(403, `"forbidden"`, "POST", "/api/v1/create_flake", read, `{"name":"one"}`)
	s.expect(200, `"rev":1`, "POST", "/api/v1/create_flake", write, `{"name":"one"}`)
	s.expect(409, `"conflict"`, "POST", "/api/v1/create_flake", write, `{"name":"one"}`)
	s.expect(400, `application/json`, "POST", "/api/v1/create_flake", write, `{"name":"two"}`, "Content-Type", "text/plain")
	s.expect(200, `/one"`, "GET", "/api/v1/list_flakes", read, "")
	s.expect(401, "", "GET", "/api/v1/list_flakes", "", "")
	s.expect(403, `"forbidden"`, "POST", "/api/v1/create_user", write, `{"name":"x"}`)

	// Requests from other sites are refused, whatever they carry.
	s.expect(403, "another site", "POST", "/api/v1/create_flake", write, `{"name":"evil"}`, "Origin", "https://evil.example")
	s.expect(403, "another site", "POST", "/api/v1/create_flake", write, `{"name":"evil"}`, "Sec-Fetch-Site", "cross-site")
	s.expect(200, "", "POST", "/api/v1/create_flake", write, `{"name":"good"}`, "Sec-Fetch-Site", "same-origin")

	_, _, h := s.do("GET", "/healthz", "", "")
	if h.Get("Content-Security-Policy") == "" || h.Get("X-Content-Type-Options") != "nosniff" {
		t.Errorf("headers are missing: %v", h)
	}
}

func git(t *testing.T, args ...string) (string, error) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null")
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func TestGit(t *testing.T) {
	s := start(t, false)
	s.release("tools")
	me := app.ActorFrom(s.ctx).User.Name
	address := s.url + "/" + me + "/tools.git"

	// Private: only with a token.
	if out, err := git(t, "clone", address, t.TempDir()); err == nil {
		t.Errorf("a private flake was cloned without a login: %s", out)
	}
	with := strings.Replace(address, "http://", "http://"+me+":"+s.token(store.ReadScope)+"@", 1)
	dir := t.TempDir()
	if out, err := git(t, "clone", with, dir); err != nil {
		t.Fatalf("clone: %v\n%s", err, out)
	}
	if _, err := os.Stat(filepath.Join(dir, "flake.nix")); err != nil {
		t.Error("the clone has no flake.nix")
	}
	if tags, _ := git(t, "-C", dir, "tag"); strings.TrimSpace(tags) != "v1" {
		t.Errorf("tags: %q", tags)
	}
	if out, err := git(t, "-C", dir, "push", "origin", "HEAD:other"); err == nil || !strings.Contains(out, "403") {
		t.Errorf("a push has to be refused: %v %s", err, out)
	}

	// Unlisted: with the secret address, but not by name.
	key := s.share("tools", store.Unlisted).Access.Git
	if out, err := git(t, "clone", key, t.TempDir()); err != nil {
		t.Errorf("clone by secret address: %v\n%s", err, out)
	}
	if _, err := git(t, "clone", address, t.TempDir()); err == nil {
		t.Error("an unlisted flake was cloned by its name")
	}

	// Public: for everybody, with and without .git.
	s.share("tools", store.Public)
	for _, a := range []string{address, strings.TrimSuffix(address, ".git")} {
		if out, err := git(t, "clone", a, t.TempDir()); err != nil {
			t.Errorf("clone %s: %v\n%s", a, err, out)
		}
	}
}

func untar(t *testing.T, data string) []string {
	t.Helper()
	z, err := gzip.NewReader(strings.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for r := tar.NewReader(z); ; {
		h, err := r.Next()
		if err == io.EOF {
			return names
		}
		if err != nil {
			t.Fatal(err)
		}
		names = append(names, h.Name)
	}
}

func TestArchive(t *testing.T) {
	s := start(t, false)
	s.release("tools")
	path := "/" + app.ActorFrom(s.ctx).User.Name + "/tools/archive/"
	s.expect(401, "access token", "GET", path+"v1.tar.gz", "", "")
	s.share("tools", store.Public)
	code, body, h := s.do("GET", path+"main.tar.gz", "", "")
	if code != 200 || !slices.Contains(untar(t, body), "tools/flake.nix") {
		t.Errorf("archive: %d %v", code, untar(t, body))
	}
	link := h.Get("Link")
	if !strings.Contains(link, `rel="immutable"`) || !strings.HasPrefix(link, "<"+s.url+path) {
		t.Errorf("Nix cannot lock the archive: %q", link)
	}
	fixed := strings.TrimPrefix(link[1:strings.Index(link, ">")], s.url)
	if _, again, h := s.do("GET", fixed, "", ""); again != body || !strings.Contains(h.Get("Cache-Control"), "immutable") {
		t.Error("the locked address has other contents")
	}
	if code, _, _ := s.do("GET", path+"main.tar.gz", "", "", "If-None-Match", h.Get("ETag")); code != 304 {
		t.Errorf("an unchanged archive is sent again: %d", code)
	}
	s.expect(404, "no version v9", "GET", path+"v9.tar.gz", "", "")
	s.expect(404, "", "GET", path+"v1.rar", "", "")
	s.expect(200, "PK", "GET", path+"v1.zip", "", "")
	s.expect(404, "", "GET", "/nobody/nothing", "", "")
}

func TestNixFetches(t *testing.T) {
	nixtest.Require(t)
	s := start(t, false)
	s.release("tools")
	access := s.share("tools", store.Public).Access
	for _, ref := range []string{access.Flake, access.Pinned, "git+" + access.Git} {
		out, errs, err := nixtest.Run(t, "flake", "metadata", "--json", "--refresh", "--no-write-lock-file", ref)
		if err != nil {
			t.Errorf("%s: %v\n%s", ref, err, errs)
			continue
		}
		var m struct{ Locked map[string]any }
		json.Unmarshal([]byte(out), &m)
		if m.Locked["narHash"] == nil {
			t.Errorf("%s: %s", ref, out)
		}
	}
}

// The page of a new token has commands that let Nix download private flakes.
func TestPrivateArchive(t *testing.T) {
	s := start(t, false)
	s.call("create_flake", `{"name":"empty"}`)
	s.release("tools")
	me := app.ActorFrom(s.ctx).User.Name
	page := s.browser().key().post("/settings/token", "name", "nix", "scope", "read").is(200)
	page.has("netrc-file = $HOME/.config/nix/netrc", "machine 127.0.0.1 login "+me+" password "+app.TokenPrefix)
	token := s.token(store.ReadScope)
	s.expect(401, s.url+"/settings#tokens", "GET", "/"+me+"/tools/archive/main.tar.gz", "", "")
	s.expect(200, "", "GET", "/"+me+"/tools/archive/main.tar.gz", token, "")
	s.expect(404, "has no releases yet", "GET", "/"+me+"/empty/archive/main.tar.gz", token, "")

	nixtest.Require(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	for _, name := range []string{"XDG_CONFIG_HOME", "XDG_CACHE_HOME", "NIX_USER_CONF_FILES"} {
		t.Setenv(name, "") // restores it after the test
		os.Unsetenv(name)  // Nix takes an empty value for a folder
	}
	ref := s.url + "/" + me + "/tools/archive/main.tar.gz"
	if _, errs, err := nixtest.Run(t, "flake", "metadata", "--refresh", "--no-write-lock-file", ref); err == nil || !strings.Contains(errs, "401") {
		t.Errorf("without a token: %v %s", err, errs)
	}
	if out, err := exec.Command("sh", "-c", netrc(s.url, me, token)).CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	if _, errs, err := nixtest.Run(t, "flake", "metadata", "--refresh", "--no-write-lock-file", ref); err != nil {
		t.Errorf("with a token: %v %s", err, errs)
	}
}

func TestInstallLink(t *testing.T) {
	s := start(t, false)
	s.release("tools")
	l, err := s.app.CreateLink(s.ctx, app.LinkRequest{Flake: "tools", Unit: "devshell/default"})
	if err != nil {
		t.Fatal(err)
	}
	path := strings.TrimPrefix(l.URL, s.url)
	text := s.expect(200, "flake='"+l.URL+"/flake.tar.gz'", "GET", path, "", "")
	if !strings.HasPrefix(text, "#!/bin/sh") || !strings.Contains(text, "unit='devshell/default'") {
		t.Error("this is not the install script")
	}
	if out, err := exec.Command("sh", "-n", "-c", text).CombinedOutput(); err != nil {
		t.Errorf("the script is not valid: %s", out)
	}
	_, body, _ := s.do("GET", path+"/flake.tar.gz", "", "")
	if !slices.Contains(untar(t, body), "tools/flake.nix") {
		t.Error("the archive of the link has no flake")
	}
	s.expect(200, "", "POST", path+"/status?state=running", "", "Installing Nix")
	s.expect(400, "", "POST", path+"/status?state=odd", "", "x")
	s.expect(404, "expired", "GET", "/i/aaaa-bbbb-cccc", "", "")
	list, err := s.app.ListLinks(s.ctx, app.FlakeRef{Flake: "tools"})
	if err != nil || len(list.Links) != 1 || list.Links[0].State != "running" || list.Links[0].Message != "Installing Nix" {
		t.Errorf("progress: %v %+v", err, list)
	}
	// The script of a public flake does not need a link.
	me := app.ActorFrom(s.ctx).User.Name
	s.expect(401, "", "GET", "/"+me+"/tools/install/devshell/default", "", "")
	s.share("tools", store.Public)
	s.expect(200, "/tools/archive/main.tar.gz'", "GET", "/"+me+"/tools/install/devshell/default", "", "")
	s.expect(200, "--only-nix", "GET", "/install.sh", "", "")
	// Guessing codes ends quickly.
	for range maxFails {
		s.do("GET", "/i/aaaa-bbbb-cccc", "", "")
	}
	s.expect(429, "too many", "GET", "/i/aaaa-bbbb-cccc", "", "")
}

type bearer string

func (b bearer) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+string(b))
	return http.DefaultTransport.RoundTrip(r)
}

func TestMCP(t *testing.T) {
	s := start(t, false)
	s.expect(401, "access token", "POST", "/mcp", "", `{}`)
	connect := func(scope store.Scope) *mcp.ClientSession {
		c := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil)
		x, err := c.Connect(context.Background(), &mcp.StreamableClientTransport{Endpoint: s.url + "/mcp", HTTPClient: &http.Client{Transport: bearer(s.token(scope))}}, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { x.Close() })
		return x
	}
	names := func(x *mcp.ClientSession) (out []string) {
		l, err := x.ListTools(context.Background(), nil)
		if err != nil {
			t.Fatal(err)
		}
		for _, tool := range l.Tools {
			out = append(out, tool.Name)
			if tool.Description == "" || tool.InputSchema == nil || tool.Annotations == nil {
				t.Errorf("%s is incomplete", tool.Name)
			}
		}
		return out
	}
	call := func(x *mcp.ClientSession, name string, args any) (string, bool) {
		r, err := x.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: args})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		return r.Content[0].(*mcp.TextContent).Text, r.IsError
	}
	x := connect(store.WriteScope)
	if !strings.Contains(x.InitializeResult().Instructions, "nixplore for agents") {
		t.Error("the instructions are missing")
	}
	tools := names(x)
	if len(tools) < 35 || slices.Contains(tools, "create_token") || slices.Contains(tools, "deploy") {
		t.Errorf("tools: %v", tools)
	}
	if l := names(connect(store.ReadScope)); slices.Contains(l, "edit_flake") || !slices.Contains(l, "search_packages") {
		t.Errorf("tools of a token that may only read: %v", l)
	}
	if out, bad := call(x, "run_wizard", map[string]any{"wizard": "devshell", "flake": "tools", "create": true}); bad || !strings.Contains(out, `"unit":"devshell/default"`) {
		t.Errorf("run_wizard: %s", out)
	}
	if out, bad := call(x, "get_flake", map[string]any{"flake": "nope"}); !bad || !strings.Contains(out, `"not_found"`) || !strings.Contains(out, "you have: tools") {
		t.Errorf("get_flake: %s", out)
	}
	// Tools wait for the job they start.
	if out, bad := call(x, "create_release", map[string]any{"flake": "tools"}); bad || !strings.Contains(out, `"status":"succeeded"`) || !strings.Contains(out, `"release":"v1"`) {
		t.Errorf("create_release: %s", out)
	}
}

func TestReachable(t *testing.T) {
	for in, want := range map[string]string{"127.0.0.1:7474": "http://localhost:7474", "[::1]:80": "http://localhost", "192.0.2.4:80": "http://192.0.2.4", "192.0.2.4:8080": "http://192.0.2.4:8080"} {
		if got := reachable(in); got != want {
			t.Errorf("%s: %s", in, got)
		}
	}
	if got := reachable("[::]:7474"); !strings.HasPrefix(got, "http://") || strings.Contains(got, "[::]") {
		t.Errorf("all interfaces: %s", got)
	}
}

func TestRun(t *testing.T) {
	a, err := app.Open(app.Config{Dir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	ctx, stop := context.WithCancel(context.Background())
	ready := make(chan [2]string, 1)
	done := make(chan error, 1)
	const public = "https://nix.example.org"
	go func() {
		done <- Run(ctx, a, Config{Listen: "127.0.0.1:0", URL: public, NoSync: true, Ready: func(local, public string) { ready <- [2]string{local, public} }})
	}()
	got := <-ready
	if got[1] != public {
		t.Errorf("the address for others is %s", got[1])
	}
	address := got[0]
	res, err := http.Get(address + "/healthz")
	if err != nil || res.StatusCode != 200 {
		t.Fatalf("%v %v", res, err)
	}
	res.Body.Close()
	stop()
	if err := <-done; err != nil {
		t.Error(err)
	}
	// Links made on the command line use the address of the server.
	b, err := app.Open(app.Config{Dir: a.Dir})
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	if b.URL != public || b.Local != address {
		t.Errorf("the command line uses %s and %s instead of %s and %s", b.URL, b.Local, public, address)
	}
}

func TestClient(t *testing.T) {
	for _, x := range []struct {
		from, forwarded, to string
		want                string
		here                bool
	}{
		{"127.0.0.1:1", "", "127.0.0.1:7474", "127.0.0.1", true},
		{"[::1]:1", "", "[::1]:7474", "::1", true},
		{"192.0.2.1:1", "", "192.0.2.9:7474", "192.0.2.1", false},
		{"192.0.2.9:1", "", "192.0.2.9:7474", "192.0.2.9", true},
		// A proxy on this computer
		{"127.0.0.1:1", "203.0.113.7", "127.0.0.1:7474", "203.0.113.7", false},
		{"127.0.0.1:1", "127.0.0.1, 203.0.113.7", "127.0.0.1:7474", "203.0.113.7", false},
		{"127.0.0.1:1", "127.0.0.1", "127.0.0.1:7474", "127.0.0.1", true},
		{"127.0.0.1:1", "localhost", "127.0.0.1:7474", "unknown", false},
		// Others cannot pretend anything.
		{"192.0.2.1:1", "127.0.0.1", "192.0.2.9:7474", "192.0.2.1", false},
	} {
		to, err := net.ResolveTCPAddr("tcp", x.to)
		if err != nil {
			t.Fatal(err)
		}
		r := httptest.NewRequest("GET", "/", nil)
		r = r.WithContext(context.WithValue(r.Context(), http.LocalAddrContextKey, net.Addr(to)))
		r.RemoteAddr = x.from
		if x.forwarded != "" {
			r.Header.Set("X-Forwarded-For", x.forwarded)
		}
		if got := client(r); got != x.want || here(r) != x.here {
			t.Errorf("%+v: %s, here: %v", x, got, here(r))
		}
	}
}
