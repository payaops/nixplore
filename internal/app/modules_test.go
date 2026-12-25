package app

import (
	"strings"
	"testing"

	"nixplore/internal/store"
)

func TestModules(t *testing.T) {
	a, kim := open(t, false)
	eve := other(t, a, "eve", store.Member)
	me := ActorFrom(kim).User.Name
	const desk = `{"kind":"module","name":"desk","description":"Everything for a desk","module":{"target":"nixos","enable_option":"my.desk.enable"},"options":[{"path":"programs.firefox.enable","value":true}]}`
	call[*FlakeView](t, a, kim, "create_flake", `{"name":"tools","units":[`+desk+`,{"kind":"module","name":"shell","module":{"target":"home"},"options":[{"path":"programs.git.enable","value":true}]},{"kind":"package","name":"hey","package":{"builder":"script","script":"echo hey"}}]}`)
	call[*FlakeView](t, a, kim, "create_flake", `{"name":"pc","units":[{"kind":"nixos","name":"pc","detect_hardware":true},{"kind":"home","name":"kim"},{"kind":"devshell","name":"default"}]}`)
	call[*FlakeView](t, a, eve, "create_flake", `{"name":"laptop","units":[{"kind":"nixos","name":"laptop","detect_hardware":true}]}`)
	find := func(who string, q string) (out []string) {
		ctx := kim
		if who == "eve" {
			ctx = eve
		}
		for _, m := range call[*ModuleResult](t, a, ctx, "search_modules", q).Modules {
			s := m.From
			if m.Problem != "" {
				s += "!"
			}
			out = append(out, s)
		}
		return out
	}
	same := func(got []string, want string) {
		t.Helper()
		if strings.Join(got, " ") != want {
			t.Errorf("got %v, want %s", got, want)
		}
	}

	// Before the release, and while it is private.
	all := me + "/tools#module/desk! " + me + "/tools#module/shell!"
	same(find("kim", `{}`), all)
	fails(t, a, kim, "add_module", `{"flake":"pc","unit":"nixos/pc","from":"tools#desk"}`, Rejected, "no release yet")
	finish(t, a, kim, call[*JobView](t, a, kim, "create_release", `{"flake":"tools","until":"code"}`), store.Succeeded)
	same(find("kim", `{}`), all)
	fails(t, a, kim, "add_module", `{"flake":"pc","unit":"nixos/pc","from":"tools#desk"}`, Rejected, "is private")
	same(find("eve", `{}`), "")
	fails(t, a, eve, "add_module", `{"flake":"laptop","from":"`+me+`/tools#desk"}`, NotFound, "no flake")

	// Others see the release, not what comes next.
	call[*ShareResult](t, a, kim, "share_flake", `{"flake":"tools","visibility":"public"}`)
	call[*EditResult](t, a, kim, "edit_flake", `{"flake":"tools","changes":[{"do":"rename_unit","unit":"module/desk","name":"secret"}]}`)
	same(find("eve", `{"target":"nixos"}`), me+"/tools#module/desk")
	same(find("eve", `{"query":"everything DESK"}`), me+"/tools#module/desk")
	same(find("eve", `{"query":"secret"}`), "")
	same(find("eve", `{"kind":"package"}`), me+"/tools#package/hey")
	fails(t, a, eve, "search_modules", `{"kind":"home"}`, Invalid, "module or package")
	fails(t, a, eve, "add_module", `{"flake":"laptop","from":"`+me+`/tools#secret"}`, NotFound, "it has: module/desk")
	fails(t, a, eve, "add_module", `{"flake":"laptop","from":"`+me+`/tools#shell"}`, Invalid, "is for Home Manager, not for NixOS")
	fails(t, a, eve, "add_module", `{"flake":"laptop","from":"`+me+`/tools"}`, Invalid, "choose one of")

	r := call[*EditResult](t, a, eve, "add_module", `{"flake":"laptop","from":"`+me+`/tools#desk"}`)
	doc := call[*FlakeView](t, a, eve, "get_flake", `{"flake":"laptop"}`).Doc
	if len(doc.Inputs) != 1 || doc.Inputs[0].Name != "tools" || !strings.HasSuffix(doc.Inputs[0].URL, "/"+me+"/tools/archive/main.tar.gz") || doc.Inputs[0].Follows["nixpkgs"] != "nixpkgs" {
		t.Errorf("got %+v", doc.Inputs)
	}
	if u := doc.Units[0]; len(u.Imports) != 1 || u.Imports[0] != "tools#desk" || !u.Enabled("my.desk.enable") || len(r.New) != 0 {
		t.Errorf("got %+v %+v", u, r)
	}
	call[*EditResult](t, a, eve, "add_module", `{"flake":"laptop","from":"`+me+`/tools#package/hey"}`)
	doc = call[*FlakeView](t, a, eve, "get_flake", `{"flake":"laptop"}`).Doc
	if len(doc.Inputs) != 1 || strings.Join(doc.Units[0].Packages, " ") != "tools#hey" {
		t.Errorf("got %+v %+v", doc.Inputs, doc.Units[0].Packages)
	}

	// With a secret link, and a name that is taken.
	key := call[*ShareResult](t, a, kim, "share_flake", `{"flake":"tools","visibility":"unlisted"}`)
	call[*EditResult](t, a, kim, "edit_flake", `{"flake":"pc","changes":[{"do":"add_input","name":"tools","url":"github:me/tools"}]}`)
	r = call[*EditResult](t, a, kim, "add_module", `{"flake":"pc","unit":"home/kim","from":"tools#shell"}`)
	doc = call[*FlakeView](t, a, kim, "get_flake", `{"flake":"pc"}`).Doc
	if i := doc.Inputs[1]; i.Name != me+"-tools" || !strings.Contains(i.URL, "/s/") || !strings.Contains(strings.Join(r.Done, "\n"), "secret link") {
		t.Errorf("got %+v %+v", i, r)
	}
	link := strings.TrimSuffix(strings.TrimPrefix(doc.Inputs[1].URL, a.base(kim)+"/"), "/archive/main.tar.gz")
	r = call[*EditResult](t, a, eve, "add_module", `{"flake":"laptop","from":"`+link+`#desk","dry_run":true}`)
	if !strings.Contains(strings.Join(r.Done, "\n"), "secret link") {
		t.Errorf("got %+v from %s, %+v", r, link, key)
	}
	fails(t, a, kim, "add_module", `{"flake":"pc","unit":"devshell/default","from":"tools#shell"}`, Invalid, "cannot import modules")

	// A server without https may use its own flakes, but nothing else nearby.
	a.URL = "http://server:7474"
	call[*ShareResult](t, a, kim, "share_flake", `{"flake":"tools","visibility":"public"}`)
	call[*FlakeView](t, a, eve, "create_flake", `{"name":"plain","units":[{"kind":"nixos","name":"plain","detect_hardware":true}]}`)
	x := ActorFrom(eve)
	x.URL = "http://169.254.169.254"
	call[*EditResult](t, a, WithActor(eve, x), "add_module", `{"flake":"plain","from":"`+me+`/tools#desk"}`)
	if i := call[*FlakeView](t, a, eve, "get_flake", `{"flake":"plain"}`).Doc.Inputs; len(i) != 1 || i[0].URL != "http://server:7474/"+me+"/tools/archive/main.tar.gz" {
		t.Errorf("got %+v", i)
	}
	for _, url := range []string{"http://169.254.169.254/a/b/archive/main.tar.gz", "http://server:7474.example.org/a/b/archive/main.tar.gz", "http://server:7474@10.0.0.1/a/b/archive/main.tar.gz",
		"http://server:7474/api/v1/whoami", "http://server:7474/a/../archive/main.tar.gz", "http://server:7474/a/b/archive/main.tar.gz?x=1", "file:///etc", "/etc"} {
		fails(t, a, WithActor(eve, x), "edit_flake", `{"flake":"plain","changes":[{"do":"add_input","name":"bad","url":"`+url+`"}]}`, Invalid, "file of the server")
	}

	// Within a flake.
	call[*EditResult](t, a, kim, "edit_flake", `{"flake":"pc","changes":[{"do":"add_unit","new":`+desk+`}]}`)
	call[*EditResult](t, a, kim, "add_module", `{"flake":"pc","unit":"nixos/pc","from":"pc#desk"}`)
	u, _ := call[*FlakeView](t, a, kim, "get_flake", `{"flake":"pc"}`).Doc.Find("nixos/pc")
	if len(u.Imports) != 1 || u.Imports[0] != "self#desk" || !u.Enabled("my.desk.enable") {
		t.Errorf("got %+v", u)
	}
}
