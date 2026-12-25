package server

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"testing"

	"nixplore/internal/app"
	"nixplore/internal/jobs"
	"nixplore/internal/store"
)

// htmx stops following a job when it cannot read the address of a log. The
// names of steps have characters that #name does not allow in CSS.
func TestLogAddress(t *testing.T) {
	s := start(t, false)
	b := s.browser().key()
	hold, wrote := make(chan struct{}), make(chan struct{})
	step := "build:package/a.b"
	j, err := s.app.Jobs.Start(s.ctx, jobs.Spec{User: app.ActorFrom(s.ctx).User.ID, Kind: "test", Title: "Test", Steps: []store.Step{{ID: step, Title: "Build"}}}, func(ctx context.Context, r *jobs.Run) (any, error) {
		return nil, r.Do(ctx, step, func(log func(string)) (string, error) {
			log("compiling")
			close(wrote)
			<-hold
			return "", nil
		})
	})
	if err != nil {
		t.Fatal(err)
	}
	defer close(hold)
	<-wrote
	p := b.part("GET", fmt.Sprintf("/jobs/%d/more", j.ID), "from", "0", "steps", "1", "seen", "old").is(200).has("compiling")
	targets := regexp.MustCompile(`hx-swap-oob="beforeend:([^"]*)"`).FindAllStringSubmatch(p.Body, -1)
	if len(targets) != 1 {
		t.Fatalf("%d logs in:\n%s", len(targets), p.Body)
	}
	if want := "[id='log-" + step + "']"; strings.ReplaceAll(targets[0][1], "&#39;", "'") != want {
		t.Errorf("the log goes to %s instead of %s", targets[0][1], want)
	}
	b.get(fmt.Sprintf("/jobs/%d", j.ID)).is(200).has(`id="log-` + step + `"`)
}

// Somebody whose session has ended gets to the login and back, instead of
// hearing that a flake does not exist.
func TestSessionEnds(t *testing.T) {
	s := start(t, true)
	s.call("create_flake", everything)
	at := "/" + app.ActorFrom(s.ctx).User.Name + "/all"
	b := s.browser()
	for _, path := range []string{at + "/nixos/box", at + "/do/readme", "/nobody/nothing/do/readme", "/jobs/1/cancel"} {
		p := b.send("POST", path, map[string][]string{"x": {"1"}}, "HX-Request", "true", "HX-Current-URL", s.url+at+"/nixos/box?option=a")
		if got, want := p.Header.Get("HX-Redirect"), "/login?next="+strings.ReplaceAll(at, "/", "%2F")+"%2Fnixos%2Fbox%3Foption%3Da"; got != want {
			t.Errorf("%s: goes to %q instead of %q", path, got, want)
		}
	}
	b.get(at).is(404)
}

// The deploy page tells people to look up their key in the settings.
func TestSSHKey(t *testing.T) {
	s := start(t, true)
	key, err := Key(s.app)
	if err != nil {
		t.Fatal(err)
	}
	boss := s.browser()
	boss.post("/setup", "key", key, "name", "ada", "password", "correct horse battery").is(200)
	for name, role := range map[string]string{"ben": "builder", "eve": "member"} {
		boss.post("/settings/user", "name", name, "password", "another long password", "role", role).is(200)
	}
	log := func(name string) *browser {
		b := s.browser()
		b.post("/login", "name", name, "password", "another long password").is(200)
		return b
	}
	ben, eve := log("ben"), log("eve")
	found := func() string {
		return regexp.MustCompile(`ssh-ed25519 [A-Za-z0-9+/=]+`).FindString(strings.ReplaceAll(ben.get("/settings").is(200).has(`id="ssh"`).Body, "&#43;", "+"))
	}
	if k := found(); k == "" || k != found() {
		t.Errorf("the key is %q, and then another one", k)
	}
	eve.get("/settings").is(200).hasNot(`id="ssh"`, "ssh-ed25519")
}

// A script has no address to take a name from.
func TestNameOfScript(t *testing.T) {
	s := start(t, false)
	b := s.browser().key()
	p := b.get("/wizards/package").is(200)
	next := func(set ...string) {
		t.Helper()
		f := p.form("wizard-form")
		for i := 0; i+1 < len(set); i += 2 {
			f.Set(set[i], set[i+1])
		}
		f.Set("go", "next")
		p = b.part("POST", "/wizards/package", pairs(f)...).is(200)
	}
	next()
	p.has(`<label for="a-name" class="required">`)
	next()
	p.has("This is required", `id="a-name"`)
	next("a.name", "hello")
	p.has(`id="a-script"`)

	p = b.get("/wizards/package").is(200)
	next("a.builder", "go")
	p.has(`<label for="a-name">`)
}

// Broken code is refused where it is entered. A flake that has some already
// opens, says so and can be repaired.
func TestBrokenOption(t *testing.T) {
	s := start(t, false)
	s.call("create_flake", `{"name":"old","units":[{"kind":"nixos","name":"box","options":[{"path":"environment.variables","value":{"$nix":"{ a = ; }"}}]}]}`)
	b := s.browser().key()
	at := "/" + app.ActorFrom(s.ctx).User.Name + "/old"
	b.get(at + "/code").is(200)
	b.get(at + "/checks").is(200).has("The value of environment.variables is not valid Nix code")
	b.get(at + "/nixos/box").is(200).has("environment.variables")
	b.part("POST", at+"/nixos/box", "do", "package-add", "name", "git").is(200)
	b.part("POST", at+"/nixos/box", "do", "option", "path", "environment.variables", "mode", "nix", "value", "{ a = 1 }").is(400).has("a semicolon is missing")
	b.part("POST", at+"/nixos/box", "do", "option", "path", "environment.variables", "mode", "nix", "value", `{ a = "1"; }`).is(200)
	b.get(at + "/checks").is(200).hasNot("is not valid Nix code")
}
