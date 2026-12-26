package app

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"nixplore/internal/catalog/catalogtest"
	"nixplore/internal/cloud"
	"nixplore/internal/jobs"
	"nixplore/internal/known"
	"nixplore/internal/model"
	"nixplore/internal/nix"
	"nixplore/internal/store"
)

// open starts an application for the person at the computer. Nix is only
// available when withNix is set.
func open(t *testing.T, withNix bool) (*App, context.Context) {
	t.Helper()
	a, err := Open(Config{Dir: t.TempDir(), URL: "https://nix.example.org"})
	if err != nil {
		t.Fatal(err)
	}
	a.Catalog.Close()
	a.Catalog = catalogtest.Open(t)
	if !withNix {
		a.Nix = &nix.Nix{}
		a.Pins.GitHub = t.TempDir() // nothing asks the network
	}
	t.Cleanup(func() { a.Jobs.Close(); a.Store.Close() })
	x, err := a.LocalActor(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return a, WithActor(context.Background(), x)
}

// call runs an operation the way every interface does.
func call[T any](t *testing.T, a *App, ctx context.Context, op, in string) T {
	t.Helper()
	v, err := a.Call(ctx, op, json.RawMessage(in))
	if err != nil {
		p := Describe(err)
		t.Fatalf("%s %s: %+v", op, in, p)
	}
	out, ok := v.(T)
	if !ok {
		t.Fatalf("%s returned a %T", op, v)
	}
	return out
}

func fails(t *testing.T, a *App, ctx context.Context, op, in string, code Code, text string) {
	t.Helper()
	_, err := a.Call(ctx, op, json.RawMessage(in))
	if p := Describe(err); p == nil || p.Code != code || !strings.Contains(p.Message, text) {
		t.Errorf("%s %s: got %+v, want %s %q", op, in, p, code, text)
	}
}

// finish waits for a job.
func finish(t *testing.T, a *App, ctx context.Context, j *JobView, want store.Status) *JobView {
	t.Helper()
	v, err := a.GetJob(ctx, JobRequest{ID: j.ID, Wait: 600, Tail: -1})
	if err != nil {
		t.Fatal(err)
	}
	if v.Status != want {
		t.Fatalf("job %s: %s\n%s\n%s", v.Title, v.Status, v.Error, logText(v.Log))
	}
	return v
}

func logText(lines []jobs.Line) string {
	var b strings.Builder
	for _, l := range lines {
		b.WriteString(l.Step + " | " + l.Text + "\n")
	}
	return b.String()
}

func TestOps(t *testing.T) {
	seen := map[string]bool{}
	for _, o := range Ops() {
		if o.Title == "" || o.Description == "" || o.Use == "" || !slices.Contains(Groups, o.Group) {
			t.Errorf("%s is incomplete", o.Name)
		}
		if seen[o.Use] || seen[o.Name] {
			t.Errorf("%s exists twice", o.Name)
		}
		seen[o.Use], seen[o.Name] = true, true
		for name, p := range o.In.Properties {
			if p.Description == "" && name != "limit" && name != "offset" && name != "tag" {
				t.Errorf("%s: %s has no description", o.Name, name)
			}
		}
		// Words in capitals have to be parameters.
		for _, w := range strings.Fields(o.Use)[1:] {
			w = strings.Trim(w, "[].")
			if w == strings.ToUpper(w) && o.In.Properties[strings.ToLower(w)] == nil {
				t.Errorf("%s: %s is not a parameter", o.Name, w)
			}
		}
	}
	if len(seen) < 90 {
		t.Errorf("only %d operations", len(seen)/2)
	}
}

func TestFlakeLife(t *testing.T) {
	a, ctx := open(t, false)
	res := call[*RunWizardResult](t, a, ctx, "run_wizard", `{"wizard":"webapp","flake":"web","create":true,"answers":{"app":"nextcloud","domain":"cloud.example.org","email":"me@example.org","user":"ops","password":"secret"}}`)
	if res.Unit != "nixos/server" || res.Rev != 1 || res.Problems != 0 {
		t.Errorf("wizard: %+v", res)
	}
	fails(t, a, ctx, "run_wizard", `{"wizard":"webapp","flake":"web2","answers":{"app":"nextcloud"}}`, NotFound, "there is no flake")
	fails(t, a, ctx, "run_wizard", `{"wizard":"webapp","flake":"web","answers":{"app":"nextcloud","domain":"x y"}}`, Invalid, "")
	fails(t, a, ctx, "run_wizard", `{"wizard":"webapp","flake":"web","answers":{"aple":1}}`, Invalid, "does not ask for aple")
	res = call[*RunWizardResult](t, a, ctx, "run_wizard", `{"wizard":"webapp","flake":"web","unit":"server","answers":{"app":"vaultwarden","domain":"vault.example.org"}}`)
	if res.Rev != 2 {
		t.Errorf("second run: %+v", res)
	}
	view := call[*FlakeView](t, a, ctx, "get_flake", `{"flake":"web"}`)
	if len(view.Units) != 1 || !view.Editable || view.Access.Git != "https://nix.example.org/"+view.Owner+"/web.git" || !strings.Contains(view.Access.Note, "private") {
		t.Errorf("view %+v", view)
	}
	data, _ := json.Marshal(view)
	if strings.Contains(string(data), view.ShareKey) || strings.Contains(string(data), `"secret"`) {
		t.Error("the view gives secrets away")
	}

	// Editing.
	edit := call[*EditResult](t, a, ctx, "edit_flake", `{"flake":"web","rev":2,"changes":[{"do":"add_packages","names":["htop","firefoxx"]},{"do":"set_option","path":"services.nginx.recommendedTlsSettings","value":"yes"},{"do":"set_option","path":"services.openssh","value":true}]}`)
	if edit.Rev != 3 || len(edit.Done) != 3 || len(edit.New) != 2 {
		t.Errorf("edit %+v", edit)
	}
	if o := call[*FlakeView](t, a, ctx, "get_flake", `{"flake":"web"}`).Doc.Units[0].Option("services.nginx.recommendedTlsSettings"); string(o.Value) != "true" {
		t.Errorf("the text was not converted: %s", o.Value)
	}
	fails(t, a, ctx, "edit_flake", `{"flake":"web","rev":2,"changes":[{"do":"add_packages","names":["htop"]}]}`, Conflict, "changed in the meantime")
	fails(t, a, ctx, "edit_flake", `{"flake":"web","changes":[{"do":"nope"}]}`, Invalid, "unknown change")
	fails(t, a, ctx, "edit_flake", `{"flake":"web","change":[]}`, Invalid, `unknown parameter "change"`)
	fails(t, a, ctx, "edit_flake", `{"flake":"web"}`, Invalid, "changes is missing")
	fails(t, a, ctx, "edit_flake", `{"flake":"web","changes":[{"do":"add_packages","package":["x"]}]}`, Invalid, "did you mean packages")
	if dry := call[*EditResult](t, a, ctx, "edit_flake", `{"flake":"web","dry_run":true,"changes":[{"do":"add_packages","names":["git"]}]}`); dry.Rev != 3 {
		t.Errorf("dry run %+v", dry)
	}
	fixed := call[*VetResult](t, a, ctx, "fix_flake", `{"flake":"web"}`)
	if len(fixed.Fixed) != 2 || fixed.Errors != 0 {
		t.Errorf("fixed %+v", fixed)
	}

	// History.
	h := call[*HistoryResult](t, a, ctx, "list_history", `{"flake":"web"}`)
	if h.Rev != 4 || len(h.Changes) != 4 || !strings.HasPrefix(h.Changes[0].Summary, "Fixed: ") {
		t.Errorf("history %+v", h)
	}
	call[*EditResult](t, a, ctx, "restore_flake", `{"flake":"web","rev":1}`)
	fails(t, a, ctx, "restore_flake", `{"flake":"web","rev":99}`, NotFound, "no version 99")
	files := call[*FilesResult](t, a, ctx, "get_files", `{"flake":"web","path":"hosts/server"}`)
	if len(files.Files) == 0 || strings.Contains(files.Files[0].Content, "vaultwarden") {
		t.Errorf("files %+v", files)
	}
	fails(t, a, ctx, "get_files", `{"flake":"web","path":"nope"}`, NotFound, "flake.nix")

	// Releases without Nix have no lock file, but everything else.
	job := finish(t, a, ctx, call[*JobView](t, a, ctx, "create_release", `{"flake":"web","notes":"First"}`), store.Succeeded)
	var rel ReleaseView
	if err := json.Unmarshal(job.Result, &rel); err != nil || rel.Tag != "v1" || rel.Level != "code" || len(rel.Commands) != 1 {
		t.Errorf("release %s %v", job.Result, err)
	}
	again := finish(t, a, ctx, call[*JobView](t, a, ctx, "create_release", `{"flake":"web"}`), store.Failed)
	if !strings.Contains(string(again.Error), "nothing has changed since v1") {
		t.Errorf("second release: %s", again.Error)
	}
	if last := again.Steps[len(again.Steps)-1]; last.Status != store.Failed || !strings.Contains(last.Note, "nothing has changed") {
		t.Errorf("the step of the second release: %+v", last)
	}
	if none := call[*EditResult](t, a, ctx, "edit_flake", `{"flake":"web","changes":[{"do":"add_packages","names":["htop"]}]}`); !none.Unchanged || none.Rev != 5 {
		t.Errorf("an edit without effect: %+v", none)
	}
	call[*EditResult](t, a, ctx, "edit_flake", `{"flake":"web","changes":[{"do":"add_packages","names":["ripgrep"]}]}`)
	finish(t, a, ctx, call[*JobView](t, a, ctx, "create_release", `{"flake":"web"}`), store.Succeeded)
	got := call[*ReleaseView](t, a, ctx, "get_release", `{"flake":"web"}`)
	if got.Tag != "v2" || got.Notes != "- nixos/server: added package ripgrep" || !strings.Contains(got.Diff, "+") || strings.Contains(got.Diff, "nixplore.json") {
		t.Errorf("latest release %+v", got)
	}
	if first := call[*ReleaseView](t, a, ctx, "get_release", `{"flake":"web","release":"v1"}`); !strings.Contains(first.Diff, "flake.nix") || strings.Contains(first.Diff, "nixplore.json") {
		t.Errorf("first release\n%s", first.Diff)
	}
	fails(t, a, ctx, "get_release", `{"flake":"web","release":"v7"}`, NotFound, "the latest is v2")
	fails(t, a, ctx, "check_flake", `{"flake":"web"}`, Unavailable, "Nix is not installed")

	// Forks, deletion.
	fork := call[*FlakeView](t, a, ctx, "fork_flake", `{"flake":"web","name":"copy"}`)
	if fork.Doc.Name != "copy" || fork.Releases != 0 || fork.ForkedFrom != view.Owner+"/web" {
		t.Errorf("fork %+v", fork)
	}
	call[Done](t, a, ctx, "delete_flake", `{"flake":"web"}`)
	if _, err := os.Stat(a.repoDir(view.Flake)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the repository is still there: %v", err)
	}
	fails(t, a, ctx, "get_flake", `{"flake":"web"}`, NotFound, "you have: copy")
}

func TestAccess(t *testing.T) {
	a, ctx := open(t, false)
	call[*UserResult](t, a, ctx, "create_user", `{"name":"alice","password":"correct horse"}`)
	bob := call[*UserResult](t, a, ctx, "create_user", `{"name":"bob","role":"member"}`)
	if len(bob.Password) < 16 {
		t.Errorf("made up password %q", bob.Password)
	}
	fails(t, a, ctx, "create_user", `{"name":"api"}`, Conflict, "reserved")
	fails(t, a, ctx, "create_user", `{"name":"Bob"}`, Invalid, "lowercase")
	fails(t, a, ctx, "create_user", `{"name":"bob"}`, Conflict, "taken")
	login := func(name, password string) context.Context {
		t.Helper()
		tok, _, err := a.Login(context.Background(), name, password)
		if err != nil {
			t.Fatal(err)
		}
		x, err := a.Authenticate(context.Background(), tok)
		if err != nil {
			t.Fatal(err)
		}
		return WithActor(context.Background(), x)
	}
	if _, _, err := a.Login(ctx, "alice", "wrong"); err == nil {
		t.Error("wrong password")
	}
	if _, _, err := a.Login(ctx, "nobody", "x"); err == nil {
		t.Error("unknown account")
	}
	as, bs := login("alice", "correct horse"), login("bob", bob.Password)
	visitor := context.Background()

	call[*FlakeView](t, a, as, "create_flake", `{"name":"x","units":[{"kind":"devshell","name":"default","packages":["go"]}]}`)
	for _, c := range []context.Context{bs, visitor} {
		fails(t, a, c, "get_flake", `{"flake":"alice/x"}`, NotFound, "there is no flake")
	}
	fails(t, a, visitor, "create_flake", `{"name":"y"}`, Unauthorized, "log in")
	fails(t, a, visitor, "list_flakes", `{}`, Unauthorized, "log in")
	fails(t, a, visitor, "list_tokens", `{}`, Unauthorized, "log in")
	fails(t, a, bs, "list_users", `{}`, Forbidden, "administrators")
	fails(t, a, bs, "sync_index", `{}`, Forbidden, "administrators")

	// Others see what was released, not what is being worked on.
	finish(t, a, as, call[*JobView](t, a, as, "create_release", `{"flake":"x"}`), store.Succeeded)
	call[*EditResult](t, a, as, "edit_flake", `{"flake":"x","changes":[{"do":"add_packages","names":["git"]}]}`)
	call[*ShareResult](t, a, as, "share_flake", `{"flake":"x","visibility":"public"}`)
	for _, c := range []context.Context{bs, visitor} {
		v := call[*FlakeView](t, a, c, "get_flake", `{"flake":"alice/x"}`)
		if v.Editable || slices.Contains(v.Doc.Units[0].Packages, "git") {
			t.Errorf("others see %+v", v.Doc.Units[0])
		}
	}
	if v := call[*FlakeView](t, a, as, "get_flake", `{"flake":"x"}`); !slices.Contains(v.Doc.Units[0].Packages, "git") || !v.Unsaved {
		t.Errorf("the owner sees %+v", v)
	}
	fails(t, a, bs, "edit_flake", `{"flake":"alice/x","changes":[{"do":"add_packages","names":["git"]}]}`, Forbidden, "belongs to alice")
	fails(t, a, bs, "delete_flake", `{"flake":"alice/x"}`, Forbidden, "belongs to alice")
	fails(t, a, bs, "list_mirrors", `{"flake":"alice/x"}`, Forbidden, "belongs to alice")
	if l := call[FlakeList](t, a, visitor, "list_flakes", `{"public":true}`); l.Total != 1 {
		t.Errorf("public flakes %+v", l)
	}
	if v := call[*FlakeView](t, a, bs, "fork_flake", `{"flake":"alice/x"}`); v.Owner != "bob" || v.ForkedFrom != "alice/x" || v.Visibility != store.Private {
		t.Errorf("fork %+v", v)
	}

	// Secret links.
	s := call[*ShareResult](t, a, as, "share_flake", `{"flake":"x","visibility":"unlisted"}`)
	key := s.Access.Web[strings.LastIndex(s.Access.Web, "/")+1:]
	fails(t, a, visitor, "get_flake", `{"flake":"alice/x"}`, NotFound, "there is no flake")
	call[*FlakeView](t, a, visitor, "get_flake", `{"flake":"s/`+key+`"}`)
	call[*ShareResult](t, a, as, "share_flake", `{"flake":"x","visibility":"unlisted","new_link":true}`)
	fails(t, a, visitor, "get_flake", `{"flake":"s/`+key+`"}`, NotFound, "there is no flake")

	// Members cannot run Nix, and nobody can use files of the server.
	fails(t, a, bs, "check_flake", `{"flake":"x","until":"eval"}`, Forbidden, "role builder")
	for _, url := range []string{"path:/etc", "/etc", "git+file:///srv/x", "file:///etc/passwd", "./x"} {
		fails(t, a, as, "edit_flake", `{"flake":"x","changes":[{"do":"add_input","name":"a","url":"`+url+`"}]}`, Invalid, "file of the server")
	}
	fails(t, a, as, "add_mirror", `{"flake":"x","url":"https://127.0.0.1/x","token":"t"}`, Invalid, "network of this server")
	fails(t, a, as, "add_mirror", `{"flake":"x","url":"https://github.com/a/b","own_login":true}`, Forbidden, "logins of the server")
	fails(t, a, as, "import_flake", `{"address":"https://localhost/x"}`, Invalid, "network of this server")

	// Tokens do less than the account.
	read := call[*NewToken](t, a, as, "create_token", `{"name":"ci","scope":"read"}`)
	x, err := a.Authenticate(context.Background(), read.Secret)
	if err != nil {
		t.Fatal(err)
	}
	rs := WithActor(context.Background(), x)
	call[*FlakeView](t, a, rs, "get_flake", `{"flake":"x"}`)
	fails(t, a, rs, "edit_flake", `{"flake":"x","changes":[{"do":"add_packages","names":["git"]}]}`, Forbidden, `limited to "read"`)
	fails(t, a, rs, "create_token", `{"name":"more","scope":"write"}`, Forbidden, "limited")
	call[Done](t, a, as, "revoke_token", `{"id":1}`)
	if _, err := a.Authenticate(context.Background(), read.Secret); err == nil {
		t.Error("the token still works")
	}

	// Accounts.
	fails(t, a, ctx, "delete_user", `{"name":"`+ActorFrom(ctx).User.Name+`"}`, Rejected, "only administrator")
	fails(t, a, as, "update_account", `{"password":"another one 1","old_password":"no"}`, Invalid, "old password")
	call[*store.User](t, a, as, "update_account", `{"password":"another one 1","old_password":"correct horse"}`)
	login("alice", "another one 1")

	// The theme of the website.
	look := func(in, light, dark string) {
		t.Helper()
		call[*store.User](t, a, as, "update_account", in)
		u, err := a.Store.User(ctx, "alice")
		if err != nil {
			t.Fatal(err)
		}
		if l, d := u.Sheets(); l != light || d != dark {
			t.Errorf("%s: %s and %s", in, l, d)
		}
		as = WithActor(context.Background(), Actor{User: u, Scope: store.AdminScope})
	}
	look(`{}`, "light", "dark")
	look(`{"theme":"dimmed"}`, "light", "dark-dimmed")
	look(`{"high_contrast":true}`, "light-high-contrast", "dark-dimmed-high-contrast")
	look(`{"theme":"tritanopia","color_mode":"dark"}`, "dark-tritanopia-high-contrast", "dark-tritanopia-high-contrast")
	look(`{"git_name":"Alice"}`, "dark-tritanopia-high-contrast", "dark-tritanopia-high-contrast")
	look(`{"high_contrast":false,"color_mode":"light"}`, "light-tritanopia", "light-tritanopia")
	look(`{"color_mode":"system"}`, "light-tritanopia", "dark-tritanopia")
	fails(t, a, as, "update_account", `{"theme":"pink"}`, Invalid, "theme must be")
	fails(t, a, as, "update_account", `{"color_mode":"dim"}`, Invalid, "color_mode must be")
	call[*store.User](t, a, ctx, "update_user", `{"name":"alice","password":"set by admin"}`)
	u, err := a.Store.User(ctx, "alice")
	if err != nil {
		t.Fatal(err)
	}
	file, _, err := a.identity(u)
	if err != nil {
		t.Fatal(err)
	}
	call[Done](t, a, ctx, "delete_user", `{"name":"alice"}`)
	if left, _ := filepath.Glob(file + "*"); len(left) != 0 {
		t.Errorf("the SSH key of a deleted account stays: %s", left)
	}
	fails(t, a, visitor, "get_flake", `{"flake":"alice/x"}`, NotFound, "")
}

func TestSearchOps(t *testing.T) {
	a, ctx := open(t, false)
	if v := call[*PackageView](t, a, ctx, "get_package", `{"attr":"firefox"}`); len(v.Modules) == 0 || v.Source == "" {
		t.Errorf("package %+v", v)
	}
	fails(t, a, ctx, "get_package", `{"attr":"firefoxx"}`, NotFound, "similar: firefox")
	if v := call[*OptionView](t, a, ctx, "get_option", `{"path":"services.nginx.virtualHosts.example.root"}`); v.Option == nil || v.Type == nil {
		t.Errorf("option %+v", v)
	}
	if v := call[*OptionView](t, a, ctx, "get_option", `{"path":"services.nginx"}`); v.Option != nil || len(v.Children) == 0 {
		t.Errorf("group %+v", v)
	}
	fails(t, a, ctx, "get_option", `{"path":"services.nginxx.enable"}`, NotFound, "similar")
	fails(t, a, ctx, "search_options", `{"source":"windows"}`, Invalid, "expected one of")
	call[map[string][]Value](t, a, ctx, "get_reference", `{}`)
	fails(t, a, ctx, "get_reference", `{"topic":"x"}`, NotFound, "unknown topic")
	if r := call[FlakeResult](t, a, ctx, "search_flakes", `{"query":"disk"}`); len(r.Known) == 0 {
		t.Error("disko was not found")
	}
	if x := call[*nix.Explanation](t, a, ctx, "explain_error", `{"output":"error: undefined variable 'foo'"}`); x.Code != "undefined" {
		t.Errorf("%+v", x)
	}
	w := call[*WizardView](t, a, ctx, "get_wizard", `{"wizard":"desktop","answers":{"desktop":"hyprland"}}`)
	if len(w.Steps) == 0 || w.Hidden == 0 {
		t.Errorf("wizard %+v", w)
	}
	if out, _ := json.Marshal(w); len(out) > 40000 {
		t.Errorf("the wizard takes %d bytes", len(out))
	}
	fails(t, a, ctx, "get_wizard", `{"wizard":"x"}`, NotFound, "desktop")
}

func TestImport(t *testing.T) {
	a, ctx := open(t, false)
	call[*RunWizardResult](t, a, ctx, "run_wizard", `{"wizard":"devshell","flake":"dev","create":true,"answers":{"languages":["go"]}}`)
	files := call[*FilesResult](t, a, ctx, "get_files", `{"flake":"dev"}`)
	for i := range files.Files {
		if strings.HasSuffix(files.Files[i].Path, "/default.nix") {
			files.Files[i].Content += "# mine\n"
		}
	}
	in, _ := json.Marshal(map[string]any{"files": files.Files, "name": "dev2"})
	r := call[*ImportResult](t, a, ctx, "import_flake", string(in))
	if r.Doc.Name != "dev2" || len(r.Units) != 1 || len(r.Notes) != 1 || !strings.Contains(r.Notes[0], "changed outside") {
		t.Errorf("import %+v %q", r.Doc, r.Notes)
	}
	r = call[*ImportResult](t, a, ctx, "import_flake", `{"files":[{"path":"configuration.nix","content":"{ imports = [ ./hardware-configuration.nix ]; networking.hostName = \"box\"; }"},{"path":"hardware-configuration.nix","content":"{ }"}]}`)
	if r.Doc.Name != "imported" || r.Units[0].Ref != "nixos/box" || len(r.Doc.Files) != 2 {
		t.Errorf("wrapped %+v", r.Doc)
	}
	fails(t, a, ctx, "import_flake", `{"files":[{"path":"flake.nix","content":"{ }"}]}`, Invalid, "not made with nixplore")
	fails(t, a, ctx, "import_flake", `{"files":[{"path":"x","content":""}]}`, Invalid, "does not know what to do")
	fails(t, a, ctx, "import_flake", `{}`, Invalid, "nothing to import")
}

func TestMirrorOps(t *testing.T) {
	a, ctx := open(t, false)
	call[*FlakeView](t, a, ctx, "create_flake", `{"name":"x","units":[{"kind":"devshell","name":"default"}]}`)
	m := call[*store.Mirror](t, a, ctx, "add_mirror", `{"flake":"x","url":"git@example.org:a/b.git"}`)
	if m.URL != "ssh://git@example.org/a/b.git" || !strings.HasPrefix(m.PublicKey, "ssh-ed25519 ") || !m.Auto {
		t.Errorf("%+v", m)
	}
	fails(t, a, ctx, "add_mirror", `{"flake":"x","url":"git@example.org:a/b.git"}`, Conflict, "already")
	fails(t, a, ctx, "add_mirror", `{"flake":"x","url":"http://example.org/x"}`, Invalid, "https or ssh")
	fails(t, a, ctx, "push_mirror", `{"flake":"x","id":1}`, Rejected, "no releases")
	fails(t, a, ctx, "push_mirror", `{"flake":"x","id":5}`, NotFound, "no mirror 5")
	call[Done](t, a, ctx, "remove_mirror", `{"flake":"x","id":1}`)
	out, _ := json.Marshal(m)
	if strings.Contains(string(out), "PRIVATE") {
		t.Error("the private key is shown")
	}
}

func TestConnectionOps(t *testing.T) {
	a, ctx := open(t, false)
	call[*FlakeView](t, a, ctx, "create_flake", `{"name":"x","units":[{"kind":"devshell","name":"default"}]}`)
	if l := call[*ConnectionList](t, a, ctx, "list_connections", `{}`); len(l.Connections) != 3 || l.Connections[0].Push {
		t.Errorf("%+v", l)
	}
	fails(t, a, ctx, "connect_account", `{"service":"github"}`, Invalid, "Create one with the scope repo at https://github.com/")
	fails(t, a, ctx, "connect_account", `{"service":"sourcehut","token":"x"}`, Invalid, "github, gitlab or codeberg")
	fails(t, a, ctx, "disconnect_account", `{"service":"github"}`, NotFound, "no account at GitHub")
	fails(t, a, ctx, "create_mirror", `{"flake":"x","service":"github"}`, Rejected, "not connected")
	fails(t, a, ctx, "create_mirror", `{"flake":"x","service":"github","repository":"-x"}`, Invalid, "letters, digits")
	fails(t, a, ctx, "change_email", `{"email":"a@example.org"}`, Unavailable, "does not send messages")

	// The address of a repository is enough when the account is connected.
	me := ActorFrom(ctx).User.ID
	if err := a.Store.Connect(ctx, me, store.Connection{Service: "gitlab", Subject: "1", Login: "kim", Token: "t", Expires: time.Now().Add(-time.Hour), Refresh: "r"}); err != nil {
		t.Fatal(err)
	}
	if m := call[*store.Mirror](t, a, ctx, "add_mirror", `{"flake":"x","url":"https://gitlab.com/kim/x"}`); m.Service != "gitlab" || m.URL != "https://gitlab.com/kim/x.git" {
		t.Errorf("%+v", m)
	}
	for _, x := range []string{`"url":"https://gitlab.com.example.org/kim/x"`, `"url":"https://gitlab.com/kim/y","token":"own"`, `"url":"git@gitlab.com:kim/x.git"`} {
		if m := call[*store.Mirror](t, a, ctx, "add_mirror", `{"flake":"x",`+x+`}`); m.Service != "" {
			t.Errorf("%s gets the token of the connected account", x)
		}
	}
	// The command line cannot renew a login of the website.
	fails(t, a, ctx, "create_mirror", `{"flake":"x","service":"gitlab"}`, Failed, "can only be renewed by the server")
}

func needNix(t *testing.T) {
	t.Helper()
	if os.Getenv("NIXPLORE_NIX_TESTS") == "" {
		t.Skip("set NIXPLORE_NIX_TESTS=1 to run Nix")
	}
}

func steps(j *JobView) string {
	var out []string
	for _, s := range j.Steps {
		out = append(out, s.ID+"="+string(s.Status)+"("+s.Note+")")
	}
	return strings.Join(out, " ")
}

// TestCheckWithNix runs the pipeline on small flakes.
func TestCheckWithNix(t *testing.T) {
	needNix(t)
	t.Run("packages", func(t *testing.T) {
		t.Parallel()
		a, ctx := open(t, true)
		for _, url := range []string{"https://github.com/sharkdp/hexyl", "https://ftp.gnu.org/gnu/hello/hello-2.12.1.tar.gz"} {
			r := call[*RunWizardResult](t, a, ctx, "run_wizard", `{"wizard":"package","flake":"tools","create":true,"answers":{"url":"`+url+`"}}`)
			t.Logf("%+v", r)
		}
		j := finish(t, a, ctx, call[*JobView](t, a, ctx, "check_flake", `{"flake":"tools","until":"verify"}`), store.Succeeded)
		t.Log(steps(j))
		var res CheckResult
		json.Unmarshal(j.Result, &res)
		if len(res.Units) != 2 || !res.Units[0].Verified || res.Units[0].Out == "" || res.Rev <= 2 {
			t.Errorf("result %s", j.Result)
		}
		if _, err := os.Stat(filepath.Join(res.Units[0].Out, "bin")); err != nil {
			t.Error(err)
		}
	})
	t.Run("errors", func(t *testing.T) {
		t.Parallel()
		a, ctx := open(t, true)
		call[*FlakeView](t, a, ctx, "create_flake", `{"name":"x","units":[{"kind":"devshell","name":"default","packages":["go"]},{"kind":"devshell","name":"bad","packages":["nope"]},{"kind":"module","name":"m","module":{"target":"nixos"},"options":[{"path":"services.nginx.enable","value":true}]},{"kind":"module","name":"h","module":{"target":"home"},"options":[{"path":"programs.git.enable","value":true}]}]}`)
		j := finish(t, a, ctx, call[*JobView](t, a, ctx, "check_flake", `{"flake":"x"}`), store.Failed)
		t.Log(steps(j))
		var p Problem
		json.Unmarshal(j.Error, &p)
		if p.Unit != "devshell/bad" || p.Explanation == nil || p.Explanation.Subject != "nope" || !strings.Contains(steps(j), "eval:devshell/default=succeeded") || !strings.Contains(steps(j), "eval:module/h=succeeded") || !strings.Contains(steps(j), "eval:module/m=succeeded") {
			t.Errorf("%s\n%s", j.Error, logText(j.Log))
		}
	})
	t.Run("cloud", func(t *testing.T) { // what is added for a rented server
		t.Parallel()
		a, ctx := open(t, true)
		call[*FlakeView](t, a, ctx, "create_flake", `{"name":"x","units":[{"kind":"nixos","name":"a","options":[`+login1+`]},{"kind":"nixos","name":"b","options":[`+login1+`]}]}`)
		doc := must(a.Find(ctx, "x")).Doc
		for i, static := range []bool{false, true} {
			changes, _ := json.Marshal(cloudChanges(doc.Units[i], cloud.About{StaticNetwork: static}))
			call[*EditResult](t, a, ctx, "edit_flake", `{"flake":"x","changes":`+string(changes)+`}`)
		}
		j := finish(t, a, ctx, call[*JobView](t, a, ctx, "check_flake", `{"flake":"x"}`), store.Succeeded)
		t.Log(steps(j), string(j.Result))
	})
	t.Run("release", func(t *testing.T) {
		t.Parallel()
		a, ctx := open(t, true)
		call[*ImportResult](t, a, ctx, "import_flake", `{"name":"box","files":[{"path":"configuration.nix","content":"{ boot.isContainer = true; networking.hostName = \"box\"; system.stateVersion = \"24.05\"; nix.settings.experimental-features = [ \"nix-command\" ]; }"}]}`)
		started := time.Now()
		j := finish(t, a, ctx, call[*JobView](t, a, ctx, "create_release", `{"flake":"box"}`), store.Succeeded)
		t.Log(time.Since(started), steps(j))
		files := call[*FilesResult](t, a, ctx, "get_files", `{"flake":"box","release":"v1","path":"flake.lock"}`)
		if len(files.Files) != 1 || !strings.Contains(files.Files[0].Content, "nixpkgs") {
			t.Errorf("no lock file in %+v", files)
		}
		v := call[*ReleaseView](t, a, ctx, "get_release", `{"flake":"box"}`)
		if len(v.Inputs) != 1 || v.Inputs[0].To == "" || v.Level != "eval" || len(v.Results) != 1 || v.Results[0].Drv == "" {
			t.Errorf("release %+v", v)
		}
		// The same again, from the release.
		j = finish(t, a, ctx, call[*JobView](t, a, ctx, "check_flake", `{"flake":"box","release":"v1"}`), store.Succeeded)
		j = finish(t, a, ctx, call[*JobView](t, a, ctx, "update_lock", `{"flake":"box"}`), store.Succeeded)
		t.Log(steps(j))
	})
}

func TestImageOf(t *testing.T) {
	iso, _ := known.ImageByID("iso")
	qemu, _ := known.ImageByID("qemu-efi")
	f := &model.Flake{Name: "x", Channel: known.DefaultChannel(), Units: []*model.Unit{{Kind: model.NixOS, Name: "box", Images: []string{"iso"}, Packages: []string{"hello"},
		Disk: &model.Disk{Devices: []string{"/dev/sda"}, Filesystem: "ext4"}, HardwareConfig: "{ fileSystems.\"/\" = { }; }"}}}
	u := f.Units[0]
	if imageOf(f, u, iso) != nil {
		t.Error("the flake offers the ISO already")
	}
	g := imageOf(f, u, qemu)
	if v := g.Units[0]; v.HasRoot() || !slices.Equal(v.Images, []string{"qemu-efi"}) || len(v.Packages) != 1 {
		t.Errorf("the image keeps the disks of the machine: %+v", v)
	}
	if u.Disk == nil || u.HardwareConfig == "" || len(u.Images) != 1 {
		t.Error("the flake itself was changed")
	}
	u.Images = nil
	if v := imageOf(f, u, iso).Units[0]; !v.HasRoot() {
		t.Error("an ISO keeps the disk layout")
	}
}
