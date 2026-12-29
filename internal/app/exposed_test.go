package app

import (
	"context"
	"slices"
	"strings"
	"testing"

	"nixplore/internal/model"
	"nixplore/internal/nix"
	"nixplore/internal/store"
	"nixplore/internal/vet"
)

// Hashes of passwords only reach others when the owner said so.
func TestSharedPasswords(t *testing.T) {
	a, ctx := open(t, false)
	call[*FlakeView](t, a, ctx, "create_flake", `{"name":"x","units":[{"kind":"nixos","name":"box","detect_hardware":true,"options":[{"path":"boot.loader.systemd-boot.enable","value":true},
		{"path":"users.users.sam.isNormalUser","value":true},{"path":"users.users.eve.isNormalUser","value":true},
		{"path":"users.users.sam.hashedPassword","value":"$y$j9T$abcdefgh$0123456789"},
		{"path":"users.users.eve.hashedPasswordFile","value":"/run/secrets/eve"}]}]}`)
	finish(t, a, ctx, call[*JobView](t, a, ctx, "create_release", `{"flake":"x"}`), store.Succeeded)
	for _, v := range []string{"public", "unlisted"} {
		fails(t, a, ctx, "share_flake", `{"flake":"x","visibility":"`+v+`"}`, Invalid, "nixos/box: users.users.sam.hashedPassword")
	}

	// A release that others could download still has the hash.
	call[*EditResult](t, a, ctx, "edit_flake", `{"flake":"x","changes":[{"do":"unset_option","unit":"nixos/box","path":"users.users.sam.hashedPassword"}]}`)
	fails(t, a, ctx, "share_flake", `{"flake":"x","visibility":"public"}`, Invalid, "users.users.sam.hashedPassword (in v1)")
	if f, err := a.Find(ctx, "x"); err != nil || f.Visibility != store.Private {
		t.Fatalf("%v %+v", err, f)
	}

	call[*ShareResult](t, a, ctx, "share_flake", `{"flake":"x","visibility":"public","accept_passwords":true}`)
	call[*ShareResult](t, a, ctx, "share_flake", `{"flake":"x","visibility":"unlisted"}`) // fewer people than before
	warned := func() bool {
		return slices.ContainsFunc(call[*VetResult](t, a, ctx, "vet_flake", `{"flake":"x"}`).Findings, func(f vet.Finding) bool { return f.Code == "secret-shared" })
	}
	if warned() {
		t.Error("a warning without a password")
	}
	call[*EditResult](t, a, ctx, "edit_flake", `{"flake":"x","changes":[{"do":"set_option","unit":"nixos/box","path":"users.users.sam.initialPassword","value":"hello"}]}`)
	if !warned() {
		t.Error("no warning about a password in a shared flake")
	}
}

func TestSecretsIn(t *testing.T) {
	hash := "$2b$12$abcdefghijklmnopqrstuv"
	u := &model.Unit{Kind: model.NixOS, Name: "box", HardwareConfig: "# " + hash}
	u.Set("users.users.sam.hashedPassword", "")
	u.Set("environment.etc.price.text", "$5 for $7")
	u.Set("services.x.users", map[string]any{"sam": hash})
	got := strings.Join(secretsIn(&model.Flake{Name: "x", Units: []*model.Unit{u}, Files: []model.File{{Path: "htpasswd", Content: "sam:" + hash}, {Path: "a.nix", Content: "{ }"}}}), "; ")
	if got != "nixos/box: services.x.users; nixos/box; htpasswd" {
		t.Error(got)
	}
}

// What is being worked on stays with the owner until there is a release.
func TestUnreleased(t *testing.T) {
	a, ctx := open(t, false)
	call[*FlakeView](t, a, ctx, "create_flake", `{"name":"x","units":[{"kind":"devshell","name":"default","packages":["go"]}]}`)
	call[*ShareResult](t, a, ctx, "share_flake", `{"flake":"x","visibility":"public"}`)
	visitor, ref := context.Background(), ActorFrom(ctx).User.Name+"/x"
	fails(t, a, visitor, "get_flake", `{"flake":"`+ref+`"}`, NotFound, "no release yet")
	fails(t, a, visitor, "get_files", `{"flake":"`+ref+`"}`, NotFound, "no release yet")
	if l := call[FlakeResult](t, a, visitor, "search_flakes", `{}`); len(l.Published) != 0 {
		t.Errorf("%+v", l)
	}
	finish(t, a, ctx, call[*JobView](t, a, ctx, "create_release", `{"flake":"x"}`), store.Succeeded)
	call[*FlakeView](t, a, visitor, "get_flake", `{"flake":"`+ref+`"}`)
	if l := call[FlakeResult](t, a, visitor, "search_flakes", `{}`); len(l.Published) != 1 {
		t.Errorf("%+v", l)
	}
}

// Fixing everything repairs slips. It does not decide anything.
func TestFixClear(t *testing.T) {
	a, ctx := open(t, false)
	call[*FlakeView](t, a, ctx, "create_flake", `{"name":"x","units":[{"kind":"nixos","name":"box","detect_hardware":true,"packages":["fierfox","discord"],"options":[
		{"path":"services.nginx.enable","value":"yes"}]}]}`)
	before := call[*VetResult](t, a, ctx, "vet_flake", `{"flake":"x"}`)
	open := map[string]bool{} // what a person has to decide
	for _, f := range before.Findings {
		if len(f.Fixes) > 0 && f.ClearFix() == nil {
			open[f.Code] = true
		}
	}
	if !open["package-unfree"] || !open["no-bootloader"] {
		t.Errorf("decisions: %v", open)
	}
	r := call[*VetResult](t, a, ctx, "fix_flake", `{"flake":"x"}`)
	if len(r.Fixed) < 2 {
		t.Errorf("fixed %q", r.Fixed)
	}
	left := map[string]bool{}
	for _, f := range r.Findings {
		left[f.Code] = true
	}
	for c := range open {
		if !left[c] {
			t.Errorf("%s was decided without asking", c)
		}
	}
	doc := call[*FlakeView](t, a, ctx, "get_flake", `{"flake":"x"}`).Doc
	u := doc.Units[0]
	if doc.AllowUnfree || !slices.Equal(u.Packages, []string{"discord", "firefox"}) || string(u.Option("services.nginx.enable").Value) != "true" || len(u.Options) != 1 {
		t.Errorf("%+v %+v", doc, u)
	}
	if again := call[*VetResult](t, a, ctx, "fix_flake", `{"flake":"x"}`); len(again.Fixed) != 0 {
		t.Errorf("again: %q", again.Fixed)
	}
}

func TestEasiest(t *testing.T) {
	a, ctx := open(t, false)
	call[*FlakeView](t, a, ctx, "create_flake", `{"name":"x","units":[
		{"kind":"nixos","name":"box","detect_hardware":true,"options":[{"path":"boot.loader.systemd-boot.enable","value":true}]},
		{"kind":"nixos","name":"server","detect_hardware":true,"disk":{"devices":["/dev/sda"]},"options":[{"path":"boot.loader.systemd-boot.enable","value":true}]},
		{"kind":"nixos","name":"desk","detect_hardware":true,"disk":{"devices":["/dev/sda"]},"options":[{"path":"boot.loader.systemd-boot.enable","value":true},{"path":"services.desktopManager.gnome.enable","value":true}]},
		{"kind":"nixos","name":"stick","images":["iso"]},
		{"kind":"home","name":"sam","username":"somebody-else"},{"kind":"devshell","name":"default","packages":["go"]},
		{"kind":"package","name":"tool","package":{"builder":"script","script":"echo hi"}},
		{"kind":"module","name":"base","module":{"target":"nixos"}}]}`)
	check := func(want map[string]string) {
		t.Helper()
		for unit, id := range want {
			p := call[*Plan](t, a, ctx, "plan_deployment", `{"flake":"x","unit":"`+unit+`"}`)
			w := p.Recommended()
			if w == nil {
				t.Errorf("%s: nothing is recommended", unit)
				continue
			}
			if w.ID != id || w.Blocked != "" || p.Why == "" {
				t.Errorf("%s: %s because %q, want %s", unit, w.ID, p.Why, id)
			}
		}
	}
	// There is no Nix here, so nixplore cannot do any of it.
	check(map[string]string{"nixos/box": "command", "nixos/server": "live-system", "nixos/desk": "live-system", "nixos/stick": "image",
		"home/sam": "command", "devshell/default": "command", "package/tool": "command", "module/base": "import"})
	finish(t, a, ctx, call[*JobView](t, a, ctx, "create_release", `{"flake":"x"}`), store.Succeeded)
	call[*ShareResult](t, a, ctx, "share_flake", `{"flake":"x","visibility":"public"}`)
	check(map[string]string{"devshell/default": "open", "package/tool": "run"})
	a.Nix = &nix.Nix{Bin: "/nowhere/nix"}
	check(map[string]string{"nixos/box": "command", "nixos/server": "erase", "nixos/desk": "live-system"})
}
