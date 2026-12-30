package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"

	"nixplore/internal/app"
	"nixplore/internal/catalog/catalogtest"
	"nixplore/internal/hosting"
	"nixplore/internal/jobs"
	"nixplore/internal/runner"
	"nixplore/internal/server"
	"nixplore/internal/store"
)

// shell runs commands with a data folder of its own.
type shell struct {
	t    *testing.T
	args []string // added to every command
}

func newShell(t *testing.T) *shell {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("NIXPLORE_DIR", "")
	t.Setenv("NIXPLORE_SERVER", "")
	t.Setenv("NIXPLORE_TOKEN", "")
	catalogtest.Write(t, filepath.Join(dir, "catalog.db"))
	// Nothing listens there, also when this computer runs a server.
	if err := os.WriteFile(filepath.Join(dir, "url"), []byte("http://127.0.0.1:1 http://127.0.0.1:1"), 0o600); err != nil {
		t.Fatal(err)
	}
	return &shell{t, []string{"--data", dir}}
}

type result struct {
	t        *testing.T
	command  string
	out, err string
	code     int
}

func (s *shell) in(input string, args ...string) *result {
	s.t.Helper()
	var out, errs bytes.Buffer
	code := Main(append(slices.Clone(s.args), args...), strings.NewReader(input), &out, &errs)
	return &result{s.t, "nixplore " + strings.Join(args, " "), out.String(), errs.String(), code}
}

func (s *shell) run(args ...string) *result { s.t.Helper(); return s.in("", args...) }

// is checks the exit code.
func (r *result) is(code int) *result {
	r.t.Helper()
	if r.code != code {
		r.t.Fatalf("%s: exit code %d, want %d\nout: %s\nerr: %s", r.command, r.code, code, r.out, r.err)
	}
	return r
}

// has looks for texts in everything that was printed.
func (r *result) has(texts ...string) *result {
	r.t.Helper()
	for _, x := range texts {
		if !strings.Contains(r.out+r.err, x) {
			r.t.Errorf("%s: no %q in\n%s%s", r.command, x, r.out, r.err)
		}
	}
	return r
}

func (r *result) hasNot(texts ...string) *result {
	r.t.Helper()
	for _, x := range texts {
		if strings.Contains(r.out+r.err, x) {
			r.t.Errorf("%s: unexpected %q in\n%s%s", r.command, x, r.out, r.err)
		}
	}
	return r
}

// json reads the result.
func (r *result) json(v any) *result {
	r.t.Helper()
	if err := json.Unmarshal([]byte(r.out), v); err != nil {
		r.t.Fatalf("%s: %v in\n%s", r.command, err, r.out)
	}
	return r
}

func TestStory(t *testing.T) {
	s := newShell(t)
	s.run("list").is(0).has("no flakes yet")
	s.run("create", "web", "--description", "A small server").is(0).has("web")
	s.run("create", "web").is(exitConflict).has("web")
	s.run("create", "Not A Name").is(exitInvalid).has("lowercase")
	s.run("unit", "add", "web", "nixos", "server").is(0)
	s.run("unit", "add", "web", "nixes", "server").is(exitInvalid).has("nixos")
	s.run("add", "web", "htop", "ripgrep").is(0).has("htop")
	s.run("add", "web", "htopp").has("htop")
	s.run("remove", "web", "htopp").is(0)
	s.run("set", "web", "services.openssh.enable", "true").is(0)
	s.run("set", "web", "networking.hostName", "web").is(0)
	s.run("set", "web", "networking.firewall.allowedTCPPorts", "[80, 443]").is(0)
	s.run("set", "web", "boot.kernelPackages", "pkgs.linuxPackages_latest", "--nix").is(0)
	s.run("set", "web", "services.openssh.enable", "maybe").is(exitRejected).has("must be true or false")
	s.run("set", "web", "services.opensh.enable", "true", "--dry-run").has("services.openssh.enable")
	s.in("Hello\n", "file", "add", "web", "/etc/motd", "-").is(0)
	s.run("code", "web", "hosts/server/default.nix").is(0).has("services.openssh.enable", "80", "pkgs.linuxPackages_latest", "htop").hasNot("htopp")

	var v app.FlakeView
	s.run("show", "web", "--json").is(0).json(&v)
	if v.Doc.Name != "web" || len(v.Doc.Units) != 1 || len(v.Doc.Units[0].Packages) != 2 || len(v.Doc.Units[0].Files) != 1 {
		t.Errorf("show: %+v", v.Doc)
	}
	s.run("unset", "web", "networking.hostName").is(0)
	s.run("history", "web").is(0).has("motd", "htop")
	s.run("edit", "web", "--changes", `[{"do":"patch_flake","patch":{"name":"box"}}]`).is(0)
	s.run("restore", "box", "1").is(0)
	s.run("show", "box").is(0).hasNot("nixos/server") // the name stays
	s.run("edit", "box", "--changes", `[{"do":"patch_flake","patch":{"name":"web"}}]`).is(0)
	s.run("fork", "web", "copy").is(0)
	s.run("list").is(0).has("web", "copy")
	s.run("delete", "copy").is(exitInvalid).has("--yes")
	s.run("delete", "copy", "--yes").is(0)
	s.run("show", "copy").is(exitNotFound)
}

func TestSearch(t *testing.T) {
	s := newShell(t)
	s.run("search", "firefox").is(0).has("firefox")
	s.run("package", "firefox").is(0).has("programs.firefox.enable")
	s.run("package", "fierfox").is(exitNotFound).has("firefox")
	s.run("options", "nginx", "virtualHosts").is(0).has("services.nginx.virtualHosts")
	s.run("option", "services.openssh.enable").is(0).has("boolean")
	s.run("hardware", "framework", "13").is(0).has("nixos-hardware#")
	s.run("categories").is(0).has("browsers")
	s.run("reference", "images").is(0).has("iso")
	var found struct {
		Packages []struct {
			Attr string `json:"attr"`
		} `json:"packages"`
	}
	if s.run("search", "firefox", "--json").is(0).json(&found); len(found.Packages) == 0 || found.Packages[0].Attr != "firefox" {
		t.Errorf("search: %+v", found)
	}
}

func TestWizardAndPlan(t *testing.T) {
	s := newShell(t)
	s.run("wizard", "list").is(0).has("webapp", "desktop")
	s.run("wizard", "show", "webapp").is(0).has("nextcloud")
	s.run("new").is(exitInvalid).has("wizard run")
	s.run("wizard", "run", "webapp", "cloud", "--create", "--answer", "app=nextcloud", "--answer", "domain=cloud.example.org", "--answer", "email=kim@example.org").is(0).has("nixos/")
	s.run("wizard", "run", "webapp", "cloud", "--create", "--answer", "app=nextclod").is(exitInvalid).has("nextcloud")
	// There is one unit, so it needs no name.
	s.run("deploy", "plan", "cloud").is(0).has("nixos/", "The server is not running", "nixplore serve")
	s.run("deploy", "plan", "cloud", "--json").is(0).hasNot("not running")
	s.run("link", "create", "cloud").is(0).has("curl -fsSL http", "nixplore link list")
	s.run("link", "list", "cloud").is(0).has("nixos/")
	s.run("unit", "add", "cloud", "module", "base").is(0)
	s.run("deploy", "plan", "cloud").is(0) // modules are not deployed
	s.run("unit", "add", "cloud", "home", "sam").is(0)
	s.run("deploy", "plan", "cloud").is(exitInvalid).has("which unit", "home/sam")
	s.run("deploy", "plan", "cloud", "sam").is(0).has("home/sam")
	s.run("deploy", "plan", "cloud", "sma").is(exitNotFound).has("home/sam")
	s.run("image", "cloud", "floppy").is(exitInvalid).has("iso")
	s.run("vet", "cloud").is(0)

	dir := t.TempDir()
	s.run("export", "cloud", dir).is(0)
	if b, err := os.ReadFile(filepath.Join(dir, "flake.nix")); err != nil || !strings.Contains(string(b), "nixosConfigurations") {
		t.Errorf("export: %s, %v", b, err)
	}
	s.run("import", dir, "--name", "again").is(0).has("again")
}

func TestMistakes(t *testing.T) {
	s := newShell(t)
	s.run("plan", "web").is(exitInvalid).has(`unknown command "plan"`, "nixplore deploy plan")
	s.run("serch", "vim").is(exitInvalid).has("nixplore search")
	s.run("link", "make").is(exitInvalid)
	s.run("search", "vim", "--limitt", "3").is(exitInvalid).has("--limitt")
	s.run("show").is(exitInvalid).has("flake is missing", "nixplore show FLAKE")
	s.run("show", "a", "b").is(exitInvalid).has(`"b"`)
	s.run("api", "search_package").is(exitNotFound).has("nixplore api")
	s.run("api", "search_packages", `{"querry":"vim"}`).is(exitInvalid).has("query")

	r := s.run("show", "nothing", "--json").is(exitNotFound)
	var e struct{ Error app.Problem }
	if err := json.Unmarshal([]byte(r.err), &e); err != nil || e.Error.Code != app.NotFound || r.out != "" {
		t.Errorf("errors as JSON: %v, out %q, err %q", err, r.out, r.err)
	}
}

func TestServer(t *testing.T) {
	s := newShell(t)
	a, err := app.Open(app.Config{Dir: t.TempDir(), Accounts: true})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	ctx := context.Background()
	if _, err := a.CreateUser(ctx, app.UserRequest{Name: "kim", Password: "correct horse battery", Role: store.Member}); err != nil {
		t.Fatal(err)
	}
	u, err := a.Store.User(ctx, "kim")
	if err != nil {
		t.Fatal(err)
	}
	k, err := a.CreateToken(app.WithActor(ctx, app.Actor{User: u, Scope: store.AdminScope}), app.TokenRequest{Name: "test", Scope: store.WriteScope})
	if err != nil {
		t.Fatal(err)
	}
	h, err := server.New(a, server.Config{})
	if err != nil {
		t.Fatal(err)
	}
	web := httptest.NewServer(h)
	defer web.Close()
	a.URL = web.URL

	s.args = nil
	remote := []string{"--server", web.URL, "--server-token", k.Secret}
	s.run(append(remote, "create", "tools")...).is(0)
	s.run("--server", web.URL, "list").is(exitNotAllowed).has("log in")
	s.run("--server", "http://127.0.0.1:1", "list").is(exitUnavailable).has("cannot be reached")
	s.run("login", web.URL).is(exitInvalid).has("--server-token")
	s.run("login", web.URL, "--server-token", k.Secret).is(0).has("kim")
	s.run("list").is(0).has("tools")
	s.run("unit", "add", "tools", "devshell", "default").is(0)
	s.run("share", "tools", "public").is(0).has(web.URL + "/kim/tools").hasNot("not running")
	s.run("show", "tools").is(0).has("devshell/default")

	// Follow a job and changes, on the server.
	hold := make(chan struct{})
	j, err := a.Jobs.Start(ctx, jobs.Spec{User: u.ID, Kind: "test", Title: "A test", Steps: []store.Step{{ID: "a", Title: "Step A"}}}, func(ctx context.Context, r *jobs.Run) (any, error) {
		return "All good.", r.Do(ctx, "a", func(log func(string)) (string, error) {
			log("one")
			<-hold
			log("two")
			return "", nil
		})
	})
	if err != nil {
		t.Fatal(err)
	}
	time.AfterFunc(300*time.Millisecond, func() { close(hold) })
	s.run("job", "follow", fmt.Sprint(j.ID)).is(0).has("one", "two", "Step A")
	s.run("job", "follow", "x").is(exitInvalid).has("nixplore job list")
	time.AfterFunc(500*time.Millisecond, func() {
		a.Call(app.WithActor(ctx, app.Actor{User: u, Scope: store.WriteScope}), "edit_flake", []byte(`{"flake":"tools","changes":[{"do":"add_packages","unit":"devshell/default","names":["jq"]}]}`))
	})
	s.run("watch", "tools", "--wait", "3").is(0).has("Following kim/tools", "jq")
	s.run("watch", "--json").is(0).has(`"seen": "`, `"jobs": [`)
	s.run("watch", "nope").is(exitNotFound)

	s.run("logout").is(0)
	s.run("logout").is(exitNotFound)
	s.in("wrong password\n", "login", web.URL, "--user", "kim").is(exitNotAllowed).has("wrong")
	s.in("correct horse battery\n", "login", web.URL, "--user", "kim").is(0).has("as kim")
	s.run("list").is(0).has("tools")
}

func TestServeOptions(t *testing.T) {
	s := newShell(t)
	file := filepath.Join(t.TempDir(), "secret")
	if err := os.WriteFile(file, []byte("hush\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, x := range []struct{ args, want string }{
		{"--sign-up --accounts", "--sign-up needs"},
		{"--sign-up-role builder", "needs --sign-up"},
		{"--sign-up-role admin", "member or builder"},
		{"--accounts --sign-up --sign-up-role builder --github-client-id x --github-client-secret-file " + file, "each job needs a machine of its own"},
		{"--build-on moon", "here, vm, hetzner or digitalocean"},
		{"--build-on hetzner", "needs --build-token-file"},
		{"--build-size cx33", "need --build-on"},
		{"--github-client-id x", "belong together"},
		{"--accounts --mail-server smtp://localhost --mail-from a@example.org", "needs --url"},
		{"--accounts --mail-server smtp://localhost --url https://x.example", "needs --mail-from"},
		{"--mail-server smtp://localhost --url https://x.example --mail-from a@example.org", "needs --accounts"},
		{"--accounts --mail-server localhost --url https://x.example --mail-from a@example.org", "is not a mail server"},
		{"--mail-from a@example.org", "need --mail-server"},
	} {
		s.run(append([]string{"serve", "--no-open", "--no-sync"}, strings.Fields(x.args)...)...).is(exitInvalid).has(x.want)
	}
	o := serveOptions{accounts: true, signUp: true, signUpRole: "builder", builds: buildOptions{on: "hetzner", tokenFile: file, limits: app.Limits{Minutes: 30, AllMinutes: 600, JobMinutes: 0, Jobs: -1, Waiting: -1, StorageMiB: -1, KeepDays: -1, Flakes: -1}}, mailServer: "smtp://me@mail.example.org", mailFrom: "a@example.org", mailPasswordFile: file,
		clients: map[hosting.ID]*clientOptions{hosting.GitHub: {"id", file}, hosting.GitLab: {}}}
	dir := t.TempDir()
	cfg, err := o.config(dir, "https://x.example")
	if err != nil || cfg.Mail == nil || !cfg.SignUp || cfg.NewRole != store.Builder || len(cfg.Clients) != 1 || cfg.Clients[hosting.GitHub].Secret != "hush" {
		t.Errorf("%+v %v", cfg, err)
	}
	if want := (app.Limits{Minutes: 30, AllMinutes: 600, Jobs: 1, Waiting: 5, StorageMiB: 10240, KeepDays: 7, Flakes: 100}); cfg.Limits != want {
		t.Errorf("%+v", cfg.Limits)
	}
	b, ok := cfg.Builds.(*runner.Cloud)
	if again, err := app.Instance(dir); !ok || b.Token != "hush" || b.Instance == "" || again != b.Instance || err != nil {
		t.Errorf("%+v %s %v", b, again, err)
	}
	o = serveOptions{signUpRole: "member", builds: buildOptions{on: "here", limits: app.Limits{Minutes: -1, AllMinutes: -1, JobMinutes: 5, Jobs: -1, Waiting: -1, StorageMiB: -1, KeepDays: -1, Flakes: -1}}}
	if cfg, err := o.config(dir, ""); err != nil || cfg.Builds != nil || cfg.Limits != (app.Limits{JobMinutes: 5}) {
		t.Errorf("%+v %v", cfg, err)
	}
	o = serveOptions{accounts: true, signUp: true, clients: map[hosting.ID]*clientOptions{hosting.GitLab: {"id", file}}}
	if _, err := o.config("", "https://x.example"); err == nil {
		t.Error("people sign up with a service that has no login")
	}
	o.clients[hosting.Google] = &clientOptions{"id", file}
	if cfg, err := o.config("", "https://x.example"); err != nil {
		t.Errorf("%+v %v", cfg, err)
	}
	s.run("account", "connections").is(0).has("github", "not connected")
	s.run("account", "connect", "gitlab").is(exitInvalid).has("the scope api")
}

// TestTexts looks for commands in everything that people and agents read, and
// checks that they exist with the options that are mentioned.
func TestTexts(t *testing.T) {
	root := (&cli{}).root()
	// Words that follow the name in sentences.
	prose := strings.Fields(`access adds always and are as assumes at before builds can cannot checks connects could creates did do does downloads fetches fills finds first for found from generates gets has in installs is it keeps knows lays
		looks made make makes may module needs never offers on once only over partitions pushes puts reads repositories runs server sets should shows signs starts still stops supports that the to touches uses waits was web will with work works would write writes`)
	command := regexp.MustCompile("\\bnixplore ([a-z][a-z-]*)([^`\"<\\n\\\\')]*)")
	seen := 0
	err := filepath.WalkDir("../..", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		name := d.Name()
		if d.IsDir() {
			if strings.HasPrefix(name, ".") && name != ".." || name == "testdata" || name == "node_modules" {
				return filepath.SkipDir
			}
			return nil
		}
		if strings.HasSuffix(name, "_test.go") || !slices.Contains([]string{".go", ".md", ".html", ".sh", ".nix", ".js"}, filepath.Ext(name)) {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		for _, m := range command.FindAllStringSubmatch(string(data), -1) {
			words := append([]string{m[1]}, strings.Fields(m[2])...)
			at := root
			for len(words) > 0 {
				i := slices.IndexFunc(at.Commands(), func(x *cobra.Command) bool { return x.Name() == words[0] })
				if i < 0 {
					break
				}
				at, words = at.Commands()[i], words[1:]
			}
			if at == root {
				if !slices.Contains(prose, m[1]) {
					t.Errorf("%s mentions %q, which is no command", path, m[0])
				}
				continue
			}
			seen++
			if at.HasSubCommands() && len(words) > 0 && regexp.MustCompile("^[a-z]+$").MatchString(words[0]) {
				t.Errorf("%s mentions %q, but %q has no command %q", path, m[0], at.CommandPath(), words[0])
			}
			for _, w := range words {
				if w == "--" {
					break // for another program
				}
				if flag, ok := strings.CutPrefix(strings.TrimRight(w, ".,;:]"), "--"); ok {
					flag, _, _ = strings.Cut(flag, "=")
					if flag != "help" && at.Flags().Lookup(flag) == nil && at.InheritedFlags().Lookup(flag) == nil {
						t.Errorf("%s mentions %q, but there is no option --%s", path, m[0], flag)
					}
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if seen < 60 {
		t.Errorf("only %d commands found in the texts, is the search broken?", seen)
	}
}

// TestHelp opens the help of every command.
func TestHelp(t *testing.T) {
	s := newShell(t)
	var walk func(*cobra.Command)
	walk = func(x *cobra.Command) {
		for _, y := range x.Commands() {
			if y.Short == "" || strings.HasSuffix(y.Short, ".") {
				t.Errorf("%s: the short description is %q", y.CommandPath(), y.Short)
			}
			s.run(append(strings.Fields(y.CommandPath())[1:], "--help")...).is(0).has("Usage:")
			walk(y)
		}
	}
	walk((&cli{}).root())
	s.run().is(0).has("nixplore guide")
	s.run("guide").is(0).has("--json")
	s.run("api").is(0).has("search_packages")
	s.run("completion", "fish").is(0).has("nixplore")
	s.run("script").is(0).has("#!/bin/sh")
	for _, o := range app.Ops() {
		if o.Use == "" {
			t.Errorf("%s has no command", o.Name)
		}
	}
}
