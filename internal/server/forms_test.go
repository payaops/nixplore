package server

import (
	"encoding/json"
	"html"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"

	"nixplore/internal/app"
	"nixplore/internal/model"
	"nixplore/internal/nix"
	"nixplore/internal/store"
	"nixplore/internal/wizard"
)

// form collects the fields of a form the way a browser does.
func (p *page) form(id string) url.Values {
	p.t.Helper()
	start := regexp.MustCompile(`<form[^>]*\bid="` + regexp.QuoteMeta(id) + `"`).FindStringIndex(p.Body)
	if start == nil {
		p.t.Fatalf("%s has no form %s:\n%s", p.Path, id, p.text())
	}
	body := p.Body[start[0]:]
	body = body[:strings.Index(body, "</form>")]
	out := url.Values{}
	list := "" // the select element around an option
	chosen := false
	for _, m := range tag.FindAllStringSubmatchIndex(body, -1) {
		closing, name, a := body[m[2]:m[3]] != "", strings.ToLower(body[m[4]:m[5]]), attributes(body[m[6]:m[7]])
		_, checked := a["checked"]
		_, selected := a["selected"]
		_, disabled := a["disabled"]
		value, hasValue := a["value"]
		switch {
		case disabled:
		case closing && name == "select":
			list = ""
		case closing:
		case name == "select":
			list, chosen = a["name"], false
		case name == "option" && list != "":
			if !hasValue {
				value = html.UnescapeString(body[m[1] : m[1]+strings.Index(body[m[1]:], "<")])
			}
			if selected || !chosen {
				out.Set(list, value) // the first one, until another is selected
			}
			if chosen = true; selected {
				list = ""
			}
		case name == "textarea" && a["name"] != "":
			out.Add(a["name"], strings.TrimPrefix(html.UnescapeString(body[m[1]:m[1]+strings.Index(body[m[1]:], "</textarea>")]), "\n"))
		case name == "input" && a["name"] != "" && a["type"] != "file" && a["type"] != "submit":
			if (a["type"] == "checkbox" || a["type"] == "radio") && !checked {
				continue
			}
			out.Add(a["name"], value)
		}
	}
	return out
}

func pairs(v url.Values) []string {
	var out []string
	for _, k := range slices.Sorted(func(yield func(string) bool) {
		for k := range v {
			if !yield(k) {
				return
			}
		}
	}) {
		for _, x := range v[k] {
			out = append(out, k, x)
		}
	}
	return out
}

func (s *site) unit(flake, ref string) *model.Unit {
	s.t.Helper()
	f := s.call("get_flake", `{"flake":"`+flake+`"}`).(*app.FlakeView)
	u, err := f.Doc.Find(ref)
	if err != nil {
		s.t.Fatal(err)
	}
	return u
}

func TestUnitForms(t *testing.T) {
	s := start(t, false)
	s.call("create_flake", everything)
	b := s.browser().key()
	base := "/" + app.ActorFrom(s.ctx).User.Name + "/all/"
	for _, x := range []struct {
		unit   string
		fields []string
		want   string // in the JSON of the unit; with ! it must not be there
	}{
		{"nixos/box", []string{"do", "package-add", "name", "vlc"}, `"vlc"`},
		{"nixos/box", []string{"do", "package-remove", "name", "vlc"}, `!"vlc"`},
		{"nixos/box", []string{"do", "module-on", "path", "programs.steam.enable"}, `{"path":"programs.steam.enable","value":true}`},
		{"nixos/box", []string{"do", "option", "path", "networking.firewall.allowedTCPPorts", "mode", "list", "value", "80\r\n443\r\n"}, `"value":[80,443]`},
		{"nixos/box", []string{"do", "option", "path", "services.openssh.enable", "mode", "bool", "value", "false", "comment", "Not now", "priority", "force"}, `{"path":"services.openssh.enable","value":false,"priority":"force","comment":"Not now"}`},
		{"nixos/box", []string{"do", "option", "path", "networking.hostName", "mode", "text", "value", "zebra"}, `{"path":"networking.hostName","value":"zebra"}`},
		{"nixos/box", []string{"do", "option", "path", "boot.kernelPackages", "mode", "nix", "value", "pkgs.linuxPackages_zen"}, `{"$nix":"pkgs.linuxPackages_zen"}`},
		{"nixos/box", []string{"do", "option", "path", "programs.bash.interactiveShellInit", "mode", "lines", "value", "a\r\nb"}, `"value":"a\nb\n"`},
		{"nixos/box", []string{"do", "option-remove", "path", "networking.hostName"}, `!zebra`},
		{"nixos/box", []string{"do", "import-add", "name", "./modules/mine.nix"}, `"./modules/mine.nix"`},
		{"nixos/box", []string{"do", "import-remove", "name", "./modules/mine.nix"}, `!mine.nix`},
		{"nixos/box", []string{"do", "file", "path", "/etc/one", "old", "", "content", "1\r\n2", "executable", "1"}, `{"path":"/etc/one","content":"1\n2","executable":true}`},
		{"nixos/box", []string{"do", "file", "path", "/etc/two", "old", "/etc/one", "content", "3"}, `!/etc/one`},
		{"nixos/box", []string{"do", "file", "do", "file-remove", "path", "/etc/two", "old", "/etc/two", "content", "3"}, `!/etc/two`},
		{"nixos/box", []string{"do", "homes", "home", "kim", "home", "alone"}, `"homes":["kim","alone"]`},
		{"nixos/box", []string{"do", "homes"}, `!"homes"`},
		{"nixos/box", []string{"do", "disk", "devices", "/dev/vda", "filesystem", "btrfs", "firmware", "hybrid", "swap", "4", "root", "", "encrypt", "1"}, `"encrypt":true,"swap_gib":4`},
		{"nixos/box", []string{"do", "disk-remove"}, `!"disk"`},
		{"nixos/box", []string{"do", "disk", "how", "custom", "custom", "{ disk.main.device = \"/dev/vda\"; }"}, `"custom":"{ disk.main.device`},
		{"nixos/box", []string{"do", "disk-remove"}, `!"disk"`},
		{"nixos/box", []string{"do", "hardware", "config", "{ }"}, `"hardware_config":"{ }\n"`},
		{"nixos/box", []string{"do", "hardware", "detect", "1", "config", " \r\n"}, `"detect_hardware":true`},
		{"nixos/box", []string{"do", "hardware", "detect", "1", "config", ""}, `!"hardware_config"`},
		{"nixos/box", []string{"do", "profile-add", "profile", "framework-13-7040-amd"}, `nixos-hardware#framework-13-7040-amd`},
		{"nixos/box", []string{"do", "profile-remove", "profile", "framework-13-7040-amd"}, `!nixos-hardware#`},
		{"nixos/box", []string{"do", "images", "image", "iso", "image", "qemu-efi"}, `"images":["iso","qemu-efi"]`},
		{"nixos/box", []string{"do", "general", "description", " A box ", "notes", "# Hi\r\nthere", "system", "aarch64-linux"}, `"description":"A box"`},
		{"home/alone", []string{"do", "general", "username", "samuel", "system", ""}, `"username":"samuel"`},
		{"devshell/default", []string{"do", "shell", "env", "B=2\r\nC=a=b", "hook", "echo 1\r\n", "library", "zlib"}, `"env":{"B":"2","C":"a=b"}`},
		{"devshell/default", []string{"do", "script", "path", "run", "old", "", "content", "echo run"}, `{"path":"run","content":"echo run\n"}`},
		{"devshell/default", []string{"do", "script", "do", "script-remove", "path", "run", "old", "run", "content", "x"}, `!"run"`},
		{"package/tool", []string{"do", "recipe", "builder", "script", "script", "echo 2", "inputs", "jq", "license", "mit", "homepage", "", "main_program", ""}, `"license":"mit"`},
		{"package/tool", []string{"do", "recipe", "builder", "go", "version", "1.2.3", "source", "github", "owner", "a", "repo", "b", "rev", "v${version}", "attributes", `{"tags":["x"]}`}, `"attributes":{"tags":["x"]}`},
		{"module/base", []string{"do", "module", "target", "home", "enable", "my.other.enable"}, `"target":"home","enable_option":"my.other.enable"`},
		{"darwin/mac", []string{"do", "option", "path", "system.defaults.dock.autohide", "mode", "bool", "value", "true"}, `system.defaults.dock.autohide`},
		{"system-manager/ubuntu", []string{"do", "json", "json", `{"packages":["jq"],"description":"Ubuntu"}`}, `"packages":["jq"]`},
	} {
		b.part("POST", base+x.unit, x.fields...).is(200)
		var now strings.Builder
		e := json.NewEncoder(&now)
		e.SetEscapeHTML(false)
		e.Encode(s.unit("all", x.unit))
		if want, not := strings.CutPrefix(x.want, "!"); strings.Contains(now.String(), want) == not {
			t.Errorf("%s %q: %s in %s", x.unit, x.fields, x.want, now.String())
		}
	}

	// Mistakes keep the page and say what is wrong.
	for _, x := range []struct {
		fields []string
		want   string
	}{
		{[]string{"do", "package-add", "name", "pkgs.;"}, "pkgs.;"},
		{[]string{"do", "option", "path", "networking.firewall.allowedTCPPorts", "mode", "list", "value", "http"}, "networking.firewall.allowedTCPPorts: the value must be a whole number"},
		{[]string{"do", "option", "path", "services.openssh.enable", "mode", "nix", "value", "{ a = "}, "services.openssh.enable"},
		{[]string{"do", "disk", "devices", "sda", "filesystem", "ext4", "firmware", "uefi"}, "is not a device path"},
		{[]string{"do", "profile-add", "profile", ""}, "choose it from the list"},
		{[]string{"do", "json", "json", `{"packges":[]}`}, "did you mean packages"},
		{[]string{"do", "nonsense"}, "there is no change"},
		{nil, "there is no change"},
	} {
		if p := b.part("POST", base+"nixos/box", x.fields...).is(400); !strings.Contains(html.UnescapeString(strings.ToLower(p.text())), strings.ToLower(x.want)) {
			t.Errorf("%q: no %q in %s", x.fields, x.want, p.text())
		}
	}

	b.part("GET", base+"nixos/box/json").is(200).has("A box")
	b.part("GET", base+"nixos/box/packages", "q", "firefox").is(200).has("Use the module", "programs.firefox.enable")
	b.part("GET", base+"nixos/box/find", "q", "openssh").is(200).has("services.openssh.enable")
	b.part("GET", base+"nixos/box/option", "path", "services.nginx.virtualHosts.<name>.root").is(200).has(`name="part"`)
	b.part("POST", base+"nixos/box", "do", "rename", "name", "crate").is(200)
	s.unit("all", "nixos/crate")
	b.part("POST", base+"module/base", "do", "remove").is(200)
	if f := s.call("get_flake", `{"flake":"all"}`).(*app.FlakeView); f.Doc.Unit(model.Module, "base") != nil {
		t.Error("the module is still there")
	}
}

func TestKey(t *testing.T) {
	s := start(t, false)
	os.Remove(filepath.Join(s.app.Dir, "key"))
	keys := make([]string, 20)
	var wg sync.WaitGroup
	for i := range keys {
		wg.Go(func() { keys[i], _ = Key(s.app) })
	}
	wg.Wait()
	if keys = slices.Compact(keys); len(keys) != 1 || len(keys[0]) < 20 {
		t.Errorf("not one key: %q", keys)
	}
	if left, _ := filepath.Glob(filepath.Join(s.app.Dir, ".new-*")); len(left) > 0 {
		t.Errorf("left behind: %s", left)
	}
	if err := os.WriteFile(filepath.Join(s.app.Dir, "key"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if k, err := Key(s.app); err == nil {
		t.Errorf("an empty key file gives %q", k)
	}
}

func TestAccounts(t *testing.T) {
	s := start(t, true)
	key, err := Key(s.app)
	if err != nil {
		t.Fatal(err)
	}
	b := s.browser()
	b.get("/setup?key=wrong").is(403)
	b.get("/setup?key=" + key).is(200).has("Create the first account")
	b.post("/setup", "key", key, "name", "ada", "password", "").is(400).has("Choose a password")
	b.post("/setup", "key", key, "name", "ada", "password", "short").is(400).has("at least 10 characters")
	b.post("/setup", "key", "wrong", "name", "eve", "password", "long enough for this").is(403)
	b.post("/setup", "key", key, "name", "ada", "password", "correct horse battery").is(200).has("ada")
	b.get("/settings").is(200).has("People", "an administrator")
	b.post("/settings/user", "name", "ben", "password", "another long password", "role", "member").is(200).has("ben")

	ben := s.browser()
	ben.get("/settings").has("Log in")
	ben.post("/login", "name", "ben", "password", "wrong").is(401).has("The name or the password is wrong")
	if p := ben.post("/login", "name", "ben", "password", "another long password", "next", "/new").is(200); p.Path != "/new" {
		t.Errorf("after the login: %s", p.Path)
	}
	ben.get("/settings").is(200).hasNot("People").has("a member")
	ben.post("/new", "name", "mine", "channel", "nixos-26.11").is(200)
	ben.post("/ben/mine/do/check", "until", "eval").is(403)
	ben.post("/settings/user", "name", "eve", "role", "admin").is(403)
	ben.post("/settings/password", "old_password", "wrong", "password", "a third long password", "again", "a third long password").is(400)
	ben.post("/settings/password", "old_password", "another long password", "password", "a third long password", "again", "a different password").is(400)
	second := s.browser()
	second.post("/login", "name", "ben", "password", "another long password").is(200)
	ben.post("/settings/password", "old_password", "another long password", "password", "a third long password", "again", "a third long password").is(200)
	if p := ben.get("/settings"); p.Path != "/settings" {
		t.Errorf("the browser that changed the password is logged out: %s", p.Path)
	}
	if p := second.get("/settings"); !strings.HasPrefix(p.Path, "/login") {
		t.Errorf("another browser stays logged in after the password changed: %s", p.Path)
	}
	b.get("/ben/mine").is(404) // private, also for administrators
	b.post("/settings/user-role", "name", "ben", "role", "builder").is(200)
	b.post("/settings/user-delete", "name", "ben", "confirm", "be").is(400)
	b.post("/settings/user-delete", "name", "ben", "confirm", "ben").is(200).hasNot("another")
	if p := ben.get("/settings"); !strings.HasPrefix(p.Path, "/login") {
		t.Errorf("a deleted account still works: %s", p.Path)
	}
	b.post("/logout").is(200)
	if p := b.get("/settings"); !strings.HasPrefix(p.Path, "/login") {
		t.Errorf("after the logout: %s", p.Path)
	}
	// A page of another website cannot send forms.
	if p := b.send("POST", "/login", url.Values{"name": {"ada"}, "password": {"correct horse battery"}}, "Origin", "https://evil.example", "Sec-Fetch-Site", "cross-site"); p.Status != 403 {
		t.Errorf("a form of another website: %d", p.Status)
	}
}

// fill answers the questions that have no default.
func fill(f url.Values, wiz *wizard.Wizard, given map[string]string) {
	samples := map[string]string{"email": "kim@example.org", "domain": "app.example.org", "user": "kim", "username": "kim", "password": "a long enough password", "name": "hello", "program": "hello", "package": "hello", "image": "docker.io/library/nginx"}
	for _, st := range wiz.Steps {
		for _, x := range st.Fields {
			name := "a." + x.ID
			if v, ok := given[x.ID]; ok && slices.Contains(strings.Split(f.Get("shown"), ","), x.ID) {
				f.Set(name, v)
			} else if f.Has(name) && f.Get(name) == "" && (x.Required || len(x.RequiredIf) > 0) {
				f.Set(name, samples[x.ID])
			}
		}
	}
}

func (b *browser) wizard(id, flake string, given map[string]string) *page {
	b.t.Helper()
	wiz, err := wizard.Get(id)
	if err != nil {
		b.t.Fatal(err)
	}
	p := b.get("/wizards/" + id).is(200)
	for range 20 {
		f := p.form("wizard-form")
		fill(f, wiz, given)
		if strings.Contains(p.Body, `id="target-new"`) {
			f.Set("name", flake)
			f.Set("go", "finish")
			return b.part("POST", "/wizards/"+id, pairs(f)...)
		}
		f.Set("go", "next")
		before := f.Get("shown")
		p = b.part("POST", "/wizards/"+id, pairs(f)...).is(200)
		if !strings.Contains(p.Body, `id="target-new"`) && p.form("wizard-form").Get("shown") == before {
			b.t.Fatalf("%s %v does not get past %s:\n%s", id, given, before, strings.Join(regexp.MustCompile(`<div class="problem">[^<]*`).FindAllString(p.Body, -1), "\n"))
		}
	}
	b.t.Fatalf("%s has no end", id)
	return nil
}

// A box of a wizard shows its default, and can be ticked and unticked.
func TestWizardBoxes(t *testing.T) {
	s := start(t, false)
	b := s.browser().key()
	for _, wiz := range wizard.All() {
		at := "/wizards/" + wiz.ID
		f := b.get(at).is(200).form("wizard-form")
		f.Set("go", "advanced")
		p := b.part("POST", at, pairs(f)...).is(200)
		seen := 0
		for range 20 {
			if strings.Contains(p.Body, `id="target-new"`) {
				break
			}
			for _, st := range wiz.Steps {
				for _, x := range st.Fields {
					if x.Type != wizard.Bool || !slices.Contains(strings.Split(p.form("wizard-form").Get("shown"), ","), x.ID) {
						continue
					}
					seen++
					name := "a." + x.ID
					want := x.Default == true
					for _, now := range []string{"at first", "after a click", "after another click"} {
						if f = p.form("wizard-form"); f.Has(name) != want {
							t.Errorf("%s: %s is ticked %s: %v", wiz.ID, x.ID, now, !want)
						}
						if want = !want; want {
							f.Set(name, "true")
						} else {
							f.Del(name)
						}
						if p = b.part("POST", at, pairs(f)...).is(200); p.Header.Get("HX-Reswap") != "" {
							t.Errorf("%s: a click on %s moves the page", wiz.ID, x.ID)
						}
					}
					// It ends as it began, for the questions that follow.
					if f = p.form("wizard-form"); x.Default == true {
						f.Set(name, "true")
					} else {
						f.Del(name)
					}
					p = b.part("POST", at, pairs(f)...).is(200)
				}
			}
			f = p.form("wizard-form")
			fill(f, wiz, map[string]string{"script": "echo hello"})
			f.Set("go", "next")
			if p = b.part("POST", at, pairs(f)...).is(200); !strings.HasSuffix(p.Header.Get("HX-Reswap"), "show:window:top") {
				t.Errorf("%s: the step after %s does not start at the top", wiz.ID, f.Get("shown"))
			}
		}
		if !strings.Contains(p.Body, `id="target-new"`) {
			t.Errorf("%s does not reach the review", wiz.ID)
		}
		t.Logf("%s: %d boxes", wiz.ID, seen)
	}
}

func TestWizardForms(t *testing.T) {
	s := start(t, false)
	me := app.ActorFrom(s.ctx).User.Name
	try := func(id, flake string, given map[string]string) {
		t.Run(flake, func(t *testing.T) {
			t.Parallel()
			b := s.browser().key()
			b.t = t
			// It ends with the easiest way to use the result, before all others.
			done := b.wizard(id, flake, given).is(200).has("The easiest way to use it")
			to := done.Header.Get("HX-Push-Url")
			if !strings.HasPrefix(to, "/"+me+"/"+flake+"/") {
				t.Fatalf("it ends at %q", to)
			}
			b.get(to).is(200)
			b.get("/" + me + "/" + flake + "/checks").is(200)
			v, err := s.app.Call(s.ctx, "vet_flake", []byte(`{"flake":"`+flake+`"}`))
			if err != nil {
				t.Fatal(err)
			}
			if v := v.(*app.VetResult); v.Errors > 0 {
				t.Errorf("errors: %+v", v.Findings)
			}
		})
	}
	for _, w := range wizard.All() {
		given := map[string]string{}
		if w.ID == "package" {
			given["builder"], given["name"], given["script"] = "script", "hello", "echo hello"
		}
		try(w.ID, "w-"+w.ID, given)
	}
	// Every web application and every desktop can be chosen.
	for id, field := range map[string]string{"webapp": "app", "desktop": "desktop"} {
		wiz, err := wizard.Get(id)
		if err != nil {
			t.Fatal(err)
		}
		found := 0
		for _, st := range wiz.Steps {
			for _, f := range st.Fields {
				if f.ID != field {
					continue
				}
				for _, c := range f.Choices {
					found++
					try(id, "c-"+c.Value, map[string]string{field: c.Value})
				}
			}
		}
		if found < 8 {
			t.Errorf("%s has %d choices of %s", id, found, field)
		}
	}
}

// testEditor writes, changes and deletes a file on the Code page.
func testEditor(b *browser, all string) {
	was := func(p *page) string {
		b.t.Helper()
		m := regexp.MustCompile(`name="was" value="([^"]+)"`).FindStringSubmatch(p.Body)
		if m == nil {
			b.t.Fatal("no editor on ", p.Path)
		}
		return m[1]
	}
	b.get(all+"/code").has("New file", "nixplore writes this file", "?edit=1")
	b.get(all + "/code/hosts/box/default.nix").is(200).has("page of nixos/box").hasNot(`name="was"`)
	b.get(all + "/code?release=draft").is(200)
	fresh := was(b.get(all + "/code?new=1").is(200).has(`value="nixos/box"`))
	module := []string{"path", "./modules/my.nix", "content", "{ }:\r\n{ }", "was", fresh, "import", "nixos/box"}
	b.post(all+"/do/file", module...).is(200).has("modules/my.nix", "?edit=1")
	b.get(all + "/code/hosts/box/default.nix").has("modules/my.nix")
	b.post(all+"/do/file", module...).is(409).has("already")
	b.post(all+"/do/file", "path", "a.txt", "content", "", "was", fresh, "import", "nixos/box").is(400).has("end with .nix")

	// Two people open the same file. Other changes do not get in their way.
	first := was(b.get(all + "/code/modules/my.nix?edit=1").is(200))
	b.post(all+"/do/file", "path", "other.txt", "content", "x", "was", fresh).is(200)
	b.post(all+"/do/file", "path", "modules/my.nix", "content", "{ a = 1;", "was", first).is(200).has("not valid Nix", `name="was"`)
	b.post(all+"/do/file", "path", "modules/my.nix", "content", "{ }", "was", first).is(409).has("omebody else changed")
	b.post(all+"/do/file-remove", "path", "modules/my.nix").is(200).has("no such file")
	b.post(all+"/do/file", "path", "modules/my.nix", "content", "{ }", "was", first).is(409).has("omebody removed")
	b.post(all+"/do/file-remove", "path", "other.txt", "back", all+"/settings#files").is(200).has("Everything as JSON")
	b.part("POST", all+"/nixos/box", "do", "import-remove", "name", "./modules/my.nix").is(200)
}

// TestEditGenerated changes files that nixplore writes, on the Code page.
func TestEditGenerated(t *testing.T) {
	s := start(t, false)
	s.call("create_flake", `{"name":"web","units":[{"kind":"nixos","name":"box","detect_hardware":true,"packages":["git"],"options":[{"path":"services.nginx.enable","value":true}]}]}`)
	b := s.browser().key()
	all := "/" + app.ActorFrom(s.ctx).User.Name + "/web"
	const file = "hosts/box/default.nix"
	unit := func() *model.Unit { return s.call("get_flake", `{"flake":"web"}`).(*app.FlakeView).Doc.Units[0] }
	open := func(edit string) (was, text string) {
		t.Helper()
		p := b.get(all + "/code/" + file + "?edit=1").is(200).has(edit)
		m := regexp.MustCompile(`(?s)name="was" value="([^"]+)".*<textarea[^>]*>\n(.*?)</textarea>`).FindStringSubmatch(p.Body)
		if m == nil {
			t.Fatal("no editor")
		}
		return m[1], html.UnescapeString(m[2])
	}
	save := func(was, text string, more ...string) *page {
		t.Helper()
		return b.post(all+"/do/file", append([]string{"path", file, "was", was, "content", strings.ReplaceAll(text, "\n", "\r\n")}, more...)...)
	}

	was, code := open("reads your changes back")
	next := strings.Replace(code, "nginx.enable = true", "nginx.enable = false", 1)
	save(was, next).is(200).has("set services.nginx.enable", "nixplore writes this file")
	if u := unit(); string(u.Option("services.nginx.enable").Value) != "false" {
		t.Errorf("%+v", u)
	}
	save(was, code).is(409).has("omebody else changed")
	save("new", code).is(409).has("already")
	was, code = open("reads your changes back")
	save(was, code).is(200).has("means the same as before")
	save(was, "{ a = 1;").is(400).has("not valid Nix")

	// Comments without a place are lost only when the person agrees.
	loose := strings.TrimSuffix(code, "}\n") + "  # The end\n}\n"
	save(was, loose).is(400).has("The end", "Save without these comments", "Keep the file as I wrote it")
	save(was, loose, "as", "settings").is(200)
	hard := strings.Replace(code, "\n{\n", "\nlet\n  on = true;\nin\n{\n", 1)
	save(was, hard).is(400).has("defines names", "Keep the file as I wrote it").hasNot("Save without these comments").
		// Without the type, htmx leaves out the value of a button outside its form.
		has(`type="submit" class="btn sm" form="code-form" name="as" value="own"`)

	save(was, hard, "as", "own").is(200).has("does not write "+file+" any more", "You write this file yourself", "Give it back to nixplore")
	b.get(all+"/nixos/box").is(200).has("yourself", "Edit the code").hasNot(`id="packages"`, `id="options"`)
	b.get(all + "/checks").is(200).has("have no effect")
	was, code = open("You write this file yourself")
	save(was, strings.Replace(code, "on = true", "on = false", 1)).is(200).has("Changed file "+file, "You write this file yourself")
	if was, code = open("You write this file yourself"); !strings.Contains(code, "on = false") {
		t.Error(code)
	}
	save(was, strings.Replace(next, "enable = false", "enable = true", 1), "as", "settings").is(200).has("nixplore writes this file")
	if u := unit(); string(u.Option("services.nginx.enable").Value) != "true" {
		t.Errorf("%+v", u)
	}
	was, code = open("reads your changes back")
	save(was, code, "as", "own").is(200)
	b.post(all+"/do/file-remove", "path", file, "back", all+"/code/"+file).is(200).has("writes "+file+" again", "nixplore writes this file")
	b.get(all + "/code/flake.nix?edit=1").is(200).has(`name="was"`)
	b.post(all+"/do/file", "path", "nixplore.json", "content", `{"schema":1,"flake":{"name":"other","units":[]}}`).is(200).has("/other/code")
}

func TestFlakeForms(t *testing.T) {
	s := start(t, false)
	s.call("create_flake", everything)
	b := s.browser().key()
	me := "/" + app.ActorFrom(s.ctx).User.Name
	all := me + "/all"
	b.post("/new", "name", "all", "channel", "nixos-26.11").is(409)
	b.post("/new", "name", "Bad Name", "channel", "nixos-26.11").is(400)
	b.post(all+"/do/unit", "kind", "module", "name", "more", "target", "home").is(200).has("Module")
	b.post(all+"/do/unit", "kind", "package", "name", "hey").is(200).has("Recipe")
	b.post(all+"/do/unit", "kind", "nothing", "name", "hey").is(400)
	b.post(all+"/do/unit-remove", "unit", "package/hey").is(200)
	b.post(all+"/do/readme", "readme", "# My **own** text").is(200).has("<strong>own</strong>")
	b.post(all+"/do/input", "name", "nixvim").is(200).has("nixvim")
	b.post(all+"/do/input", "name", "mine", "url", "github:me/mine", "follows", "nixpkgs").is(200).has("github:me/mine", "nixpkgs follows nixpkgs")
	b.post(all+"/do/input-remove", "name", "mine").is(200).hasNot("github:me/mine")
	b.post(all+"/do/file", "path", "modules/mine.nix", "content", "{ }").is(200).has("modules/mine.nix")
	b.post(all+"/do/file", "path", "../../evil", "content", "").is(400)
	b.post(all+"/do/file-remove", "path", "modules/mine.nix").is(200)
	testEditor(b, all)
	b.post(all+"/do/general", "name", "all", "channel", "nixos-unstable", "description", "Now unstable", "allow_unfree", "1", "system", "x86_64-linux", "tag", "desktop").is(200).has("Now unstable")
	f := s.call("get_flake", `{"flake":"all"}`).(*app.FlakeView)
	if d := f.Doc; d.Unit(model.Package, "hey") != nil || d.Unit(model.Module, "more") == nil || len(d.Files) != 0 || d.Channel != "nixos-unstable" || !d.AllowUnfree || !slices.Equal(d.Systems, []string{"x86_64-linux"}) || !slices.Equal(d.Tags, []string{"desktop"}) {
		t.Errorf("general: %+v", d)
	}
	b.post(all+"/do/share", "visibility", "unlisted").is(200).has("Secret link")
	b.post(all+"/do/mirror", "url", "not an address").is(400)
	b.post(all+"/do/mirror", "url", "git@example.org:me/all.git", "auto", "1").is(200).has("ssh://git@example.org/me/all.git", "ssh-ed25519")
	b.post(all+"/do/restore", "rev", "1").is(200).hasNot("not found")
	b.post(all+"/do/fork", "name", "copy").is(200)
	b.post(all + "/do/nothing").is(404)
	b.post(me+"/copy/do/delete", "confirm", "cop").is(400)
	b.post(me+"/copy/do/delete", "confirm", "copy").is(200)
	b.get(me + "/copy").is(404)

	// Somebody else's flake.
	b.post(all+"/do/share", "visibility", "public").is(200)
	visitor := s.browser()
	visitor.part("POST", all+"/nixos/box", "do", "package-add", "name", "vim")
	visitor.post(all+"/do/delete", "confirm", "all")
	if u := s.unit("all", "nixos/box"); slices.Contains(u.Packages, "vim") {
		t.Error("a visitor changed a flake")
	}
}

func TestDeployForms(t *testing.T) {
	s := start(t, false)
	s.call("create_flake", everything)
	b := s.browser().key()
	at := "/" + app.ActorFrom(s.ctx).User.Name + "/all/deploy/nixos/box"
	b.get(at).is(200).has("Make a link")
	p := b.part("POST", at+"/link", "hours", "24").is(200).has("curl -fsSL "+s.url+"/i/", "Not used yet")
	code := regexp.MustCompile(`/i/([a-z0-9-]+)`).FindStringSubmatch(p.Body)[1]
	b.send("GET", "/i/"+code, nil, "Accept", "*/*").is(200).has("#!/bin/sh")
	b.part("GET", at+"/links").is(200).has("Not used yet")
	id := regexp.MustCompile(`"id": (\d+)`).FindStringSubmatch(p.Body)[1]
	b.part("POST", at+"/revoke", "id", id).is(200).hasNot("Not used yet")
	b.send("GET", "/i/"+code, nil, "Accept", "*/*").is(404)
	b.part("POST", at+"/link", "hours", "100000").is(400)
	b.get(at[:strings.Index(at, "/nixos/")]).is(200).has("Use box")
	b.get(at[:strings.Index(at, "nixos/")] + "module/base").is(200).has("Import it in")
}

// Units and changes that are newer than the latest release.
func TestDeployVersions(t *testing.T) {
	s := start(t, false)
	s.release("tools")
	at := "/" + app.ActorFrom(s.ctx).User.Name + "/tools/deploy"
	b := s.browser().key()
	button := `hx-target="next [data-new-link]"`
	b.get(at+"/devshell/default").is(200).has(button, "Make a link")
	b.part("POST", at+"/devshell/default/link", "release", "draft").is(200).has("data-once", "curl -fsSL ") // nothing has changed
	s.call("edit_flake", `{"flake":"tools","changes":[{"do":"add_unit","new":{"kind":"nixos","name":"box"}}]}`)

	p := b.get(at).is(200).has("nixos/box is not in v1", "Create a release", `name="release" value="draft"`).hasNot(button, "Make a link")
	if p.Path != at+"/nixos/box?release=draft" {
		t.Errorf("the tab leads to %s", p.Path)
	}
	b.get(at+"/devshell/default?release=draft").is(200).has("The flake was changed after v1", "commands that download the flake use v1").hasNot(button)
	b.get(at + "/devshell/default").is(200).has(button)
	b.part("POST", at+"/devshell/default/link", "release", "draft").is(400).has("create a release first")
	b.part("POST", at+"/nixos/box/link").is(404).has("nixos/box is not in v1")
	b.get(at + "/nixos/nope").is(404)

	s.share("tools", store.Public)
	b.get(at + "/nixos/box?release=v1").is(200).has("nixos/box is not in v1")
	visitor := s.browser()
	visitor.get(at + "/nixos/box").is(404)
	visitor.get(at).is(200).has("Use default")
}

// A page that was left open installs what it showed, also after a newer release.
func TestDeployPinned(t *testing.T) {
	s := start(t, false)
	s.call("create_flake", `{"name":"x","units":[{"kind":"nixos","name":"box","detect_hardware":true,"options":[{"path":"boot.loader.systemd-boot.enable","value":true}]}]}`)
	at := "/" + app.ActorFrom(s.ctx).User.Name + "/x/deploy/nixos/box"
	release := func() {
		t.Helper()
		j, err := s.app.CreateRelease(s.ctx, app.ReleaseRequest{Flake: "x"})
		if err != nil {
			t.Fatal(err)
		}
		if v, err := s.app.GetJob(s.ctx, app.JobRequest{ID: j.ID, Wait: 60}); err != nil || v.Status != store.Succeeded {
			t.Fatalf("release: %v %+v", err, v)
		}
	}
	b := s.browser().key()
	shows := func(path, want string) {
		t.Helper()
		p := b.get(path).is(200).has(`/do/image"><input type="hidden" name="unit" value="nixos/box"><input type="hidden" name="release" value="` + want + `"`)
		if s.app.Nix.Available() {
			if got := p.form("form-ssh").Get("release"); got != want {
				t.Errorf("%s installs %q, want %s", path, got, want)
			}
		}
	}
	shows(at, "draft")
	release()
	shows(at, "v1")
	s.call("edit_flake", `{"flake":"x","changes":[{"do":"add_packages","names":["git"]}]}`)
	release()
	s.app.Nix = &nix.Nix{Bin: "/nowhere/nix"} // the forms are for servers with Nix
	shows(at, "v2")
	shows(at+"?release=v1", "v1")
	shows(at+"?release=draft", "draft")
}
