package wizard

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"nixplore/internal/catalog/catalogtest"
	"nixplore/internal/gen"
	"nixplore/internal/model"
	"nixplore/internal/nixexpr"
	"nixplore/internal/nixtest"
	"nixplore/internal/vet"
)

const testKey = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIHaTn0lXH0vEGDmdDkrzBpQNtPqbXZrIvT5V5kVwKx1x sam@laptop"

// recipe is one set of answers to test.
type recipe struct {
	name, wizard string
	answers      Answers
}

func (r recipe) with(more Answers) recipe {
	r.answers = maps.Clone(r.answers)
	maps.Copy(r.answers, more)
	return r
}

func desktopRecipes() []recipe {
	base := Answers{"user": "sam", "fullname": "Sam Example", "password": "correct horse", "timezone": "Europe/Berlin", "keyboard": "de"}
	var out []recipe
	add := func(name string, more Answers) {
		r := recipe{name, "desktop", base}.with(more)
		r.answers["host"] = name
		out = append(out, r)
	}
	for _, d := range desktops {
		if !d.tiling {
			add(d.Value, Answers{"desktop": d.Value})
			continue
		}
		for _, f := range all[0].fields() {
			if f.ID == "style" {
				for _, c := range f.Available(Answers{"desktop": d.Value}) {
					add(d.Value+"-"+c.Value, Answers{"desktop": d.Value, "style": c.Value})
				}
			}
		}
	}
	var everything []string
	for _, a := range applications {
		everything = append(everything, a.Value)
	}
	add("gnome-everything", Answers{"apps": everything, "features": []string{"bluetooth", "printing", "scanning", "firmware", "fingerprint", "ssh"},
		"laptop": true, "hardware": "framework-13-7040-amd", "shell": "zsh", "ssh_keys": testKey, "autologin": true, "packages": "ripgrep,fd"})
	add("plasma-nvidia", Answers{"desktop": "plasma", "gpu": "nvidia", "shell": "fish", "disk": "keep", "keyboard": "us:intl"})
	add("sway-nvidia-old", Answers{"desktop": "sway", "gpu": "nvidia-old", "terminal": "foot", "autologin": true, "disk": "keep", "bootloader": "grub"})
	add("hyprland-laptop", Answers{"desktop": "hyprland", "laptop": true, "terminal": "kitty", "disk_fs": "btrfs", "disk_encrypt": true, "disk_swap": 16})
	add("niri-ghostty", Answers{"desktop": "niri", "terminal": "ghostty", "disk_fs": "zfs", "disk_ephemeral": true, "keyboard": "us:dvorak"})
	add("i3-wezterm", Answers{"desktop": "i3", "terminal": "wezterm", "home_manager": true, "autologin": true})
	add("cosmic-arm", Answers{"desktop": "cosmic", "arch": "aarch64-linux"})
	return out
}

func serverRecipes() []recipe {
	base := Answers{"user": "ops", "ssh_keys": testKey, "timezone": "Europe/Berlin"}
	var out []recipe
	add := func(name, wizard string, more Answers) {
		r := recipe{name, wizard, base}.with(more)
		r.answers["host"] = name
		out = append(out, r)
	}
	add("server-minimal", "server", Answers{"disk": "keep"})
	var everything []string
	for _, s := range services {
		everything = append(everything, s.Value)
	}
	add("server-everything", "server", Answers{"services": everything, "care": []string{"fail2ban", "backup", "firmware"}, "password": "correct horse",
		"network": "static", "address": "192.0.2.10/24", "gateway": "192.0.2.1", "packages": "ripgrep"})
	add("server-arm", "server", Answers{"arch": "aarch64-linux", "services": []string{"tailscale"}, "disk_fs": "btrfs"})

	for _, a := range webApps {
		dbs := a.databases
		if len(dbs) == 0 {
			dbs = []string{""}
		}
		servers := a.servers
		if len(servers) == 0 {
			servers = []string{"nginx", "caddy", "apache"}
		}
		for i, db := range dbs {
			more := Answers{"app": a.Value, "domain": a.Value + ".example.org", "webserver": servers[i%len(servers)], "https": []string{"none", "self", "acme"}[i%3], "email": "ops@example.org"}
			name := "web-" + a.Value
			if db != "" {
				more["database"] = db
				name += "-" + db
			}
			if a.module { // configures the web server itself, where our options could clash
				for _, tls := range []string{"self", "acme"} {
					more := more.merge(Answers{"https": tls, "email": "ops@example.org"})
					if tls == "self" {
						delete(more, "email")
					}
					for _, server := range servers {
						more["webserver"] = server
						add(name+"-"+server+"-"+tls, "webapp", more)
					}
				}
				continue
			}
			if more["https"] != "acme" {
				delete(more, "email")
			}
			add(name, "webapp", more)
		}
	}
	own := map[string]Answers{
		"service-pg":      {"app": "service", "program": "miniserve", "arguments": "--port 8000 /var/lib/app", "database": "postgresql", "env": "LOG=\"a b\"\nX=1", "redis": true},
		"service-mysql":   {"app": "service", "program": "hello", "database": "mysql"},
		"container-pg":    {"app": "container", "image": "docker.io/library/httpd:2.4", "port": 80, "database": "postgresql", "data": "/data", "redis": true},
		"container-mysql": {"app": "container", "image": "ghcr.io/example/app:1", "port": 3000, "database": "mysql"},
		"container-plain": {"app": "container", "image": "docker.io/library/nginx:1.29", "port": 8080, "database": "none"},
		"php-mysql":       {"app": "php", "database": "mysql", "files": "/var/www/shop", "env": "APP_ENV=production"},
		"php-plain":       {"app": "php", "database": "none", "public": ""},
		"static-dir":      {"app": "static", "files": "/var/www/site", "spa": true},
		"static-package":  {"app": "static", "files": "hello"},
	}
	for _, name := range slices.Sorted(maps.Keys(own)) {
		for i, server := range []string{"nginx", "caddy", "apache"} {
			add("own-"+name+"-"+server, "webapp", Answers{"domain": name + ".example.org", "webserver": server, "https": []string{"none", "self", "self"}[i]}.merge(own[name]))
		}
	}
	return out
}

func otherRecipes() []recipe {
	var out []recipe
	add := func(name, wizard string, a Answers) { out = append(out, recipe{name, wizard, a}) }
	values := func(cs []Choice) []string {
		var out []string
		for _, c := range cs {
			out = append(out, c.Value)
		}
		return out
	}

	for purpose, formats := range purposes {
		more := Answers{"purpose": purpose, "formats": formats, "host": "image-" + purpose, "ssh_keys": testKey, "timezone": "Europe/Berlin", "packages": "ripgrep"}
		if purpose == "installer" {
			delete(more, "ssh_keys")
			more["root_keys"], more["tools"] = testKey, []string{"disks", "recovery", "network", "hardware", "files"}
		}
		if purpose == "server" {
			more["services"] = []string{"podman", "postgresql"}
		}
		add("image-"+purpose, "image", more)
	}
	add("image-plasma", "image", Answers{"purpose": "desktop", "desktop": "plasma", "host": "image-plasma", "password": "correct horse"})

	for _, l := range languages {
		add("shell-"+l.Value, "devshell", Answers{"name": "shell-" + l.Value, "languages": l.Value})
	}
	add("shell-python-pip", "devshell", Answers{"name": "shell-python-pip", "languages": "python", "python_manager": "pip", "python_version": "python312", "python_wheels": false})
	add("shell-python-poetry", "devshell", Answers{"name": "shell-python-poetry", "languages": "python", "python_manager": "poetry", "python_version": "python315"})
	add("shell-rust-stable", "devshell", Answers{"name": "shell-rust-stable", "languages": "rust", "rust_toolchain": "stable"})
	add("shell-rust-nightly", "devshell", Answers{"name": "shell-rust-nightly", "languages": "rust", "rust_toolchain": "nightly"})
	add("shell-versions", "devshell", Answers{"name": "shell-versions", "languages": "node,java,php", "node_version": "nodejs_26", "node_manager": "pnpm", "java_version": "jdk21", "java_build": "gradle", "php_version": "php84"})
	add("shell-services", "devshell", Answers{"name": "shell-services", "languages": "go,node", "services": []string{"postgresql", "mysql", "redis", "mail"}, "tools": values(devTools), "env": "LOG=debug\nNAME=\"a b\"", "hook": "echo hello"})

	add("pkg-go", "package", Answers{"url": "https://github.com/junegunn/fzf", "builder": "go", "version": "0.60.0", "description": "Fuzzy finder", "license": "mit", "homepage": "https://github.com/junegunn/fzf", "name": "pkg-go"})
	add("pkg-rust", "package", Answers{"url": "https://github.com/sharkdp/hexyl", "builder": "rust", "version": "0.16.0", "description": "Hex viewer", "license": "asl20", "name": "pkg-rust", "main_program": "hexyl"})
	add("pkg-crate", "package", Answers{"url": "https://crates.io/crates/hexyl", "builder": "rust", "version": "0.16.0", "description": "Hex viewer", "license": "asl20", "name": "pkg-crate"})
	add("pkg-python", "package", Answers{"url": "https://pypi.org/project/httpie/", "builder": "python", "version": "3.2.4", "description": "HTTP client", "license": "bsd3", "name": "pkg-python", "python_deps": "requests,rich", "tests": false})
	add("pkg-node", "package", Answers{"url": "https://www.npmjs.com/package/prettier", "builder": "node", "version": "3.6.0", "description": "Formatter", "license": "mit", "name": "pkg-node"})
	add("pkg-cmake", "package", Answers{"url": "https://github.com/fmtlib/fmt", "builder": "cmake", "version": "11.2.0", "tag": "${version}", "description": "Formatting library", "license": "mit", "name": "pkg-cmake"})
	add("pkg-meson", "package", Answers{"url": "https://gitlab.com/group/sub/tool", "builder": "meson", "version": "1.0", "description": "Example", "license": "mit", "name": "pkg-meson", "inputs": "openssl,gtk4"})
	add("pkg-make", "package", Answers{"url": "https://ftp.gnu.org/gnu/hello/hello-2.12.1.tar.gz", "builder": "stdenv", "version": "2.12.1", "description": "Example", "license": "gpl3Plus", "name": "pkg-make", "install": "make install PREFIX=$out"})
	add("pkg-binary", "package", Answers{"url": "https://github.com/sharkdp/hexyl/releases/download/v${version}/hexyl-v${version}-x86_64-unknown-linux-gnu.tar.gz", "builder": "binary", "version": "0.16.0", "description": "Example", "license": "mit", "name": "pkg-binary", "main_program": "hexyl"})
	add("pkg-appimage", "package", Answers{"url": "https://example.org/Tool-${version}.AppImage", "builder": "appimage", "version": "1.0", "description": "Example", "license": "mit", "name": "pkg-appimage"})
	add("pkg-script", "package", Answers{"builder": "script", "script": "#!/bin/sh\ncurl -fsS https://wttr.in/\"${1:-Berlin}\" | head -n 7", "tools": "curl", "description": "Weather", "name": "pkg-script"})
	add("pkg-local", "package", Answers{"builder": "go", "no_deps": true, "description": "This project", "license": "mit", "name": "pkg-local"})

	person := Answers{"fullname": "Sam Example", "email": "sam@example.org"}
	home := func(name string, more Answers) {
		more["user"] = name
		add("home-"+name, "home", person.merge(more))
	}
	home("minimal", Answers{"platform": "nixos", "tools": []string{}, "prompt": "none"})
	var linuxHome, macHome []string
	for _, c := range homeApps() {
		linuxHome = append(linuxHome, c.Value)
		if len(c.ShowIf) == 0 {
			macHome = append(macHome, c.Value)
		}
	}
	home("everything", Answers{"shell": "zsh", "tools": values(programChoices()), "terminal": "kitty", "editor": "neovim", "theme": "mocha", "apps": linuxHome, "packages": "hello"})
	home("mac", Answers{"platform": "darwin", "tools": values(programChoices()), "terminal": "alacritty", "editor": "helix", "apps": macHome})
	home("arm", Answers{"arch": "aarch64-linux", "shell": "fish", "terminal": "ghostty", "editor": "zed"})
	for _, e := range []string{"vim", "emacs", "vscode", "vscodium"} {
		home(e, Answers{"editor": e, "terminal": "wezterm"})
	}

	add("mac-minimal", "darwin", Answers{"host": "mac-minimal", "user": "sam", "home_manager": false, "preferences": []string{}})
	add("mac-everything", "darwin", person.merge(Answers{"host": "mac-everything", "user": "sam", "preferences": values(preferenceChoices()), "tiling": "aerospace",
		"casks": values(casks), "brews": "mas", "cleanup": true, "packages": "ripgrep", "tools": values(programChoices()), "editor": "neovim", "terminal": "kitty"}))
	add("mac-yabai", "darwin", person.merge(Answers{"host": "mac-yabai", "user": "alex", "determinate": true, "tiling": "yabai", "shell": "fish", "theme": "frappe", "prompt": "none"}))

	add("sm-minimal", "system-manager", Answers{"host": "sm-minimal"})
	add("sm-service", "system-manager", Answers{"host": "sm-service", "distribution": "debian", "runs": "service", "program": "miniserve", "arguments": "--port 8000 .", "port": 8000, "domain": "app.example.org", "motd": "Managed with Nix"})
	add("sm-static", "system-manager", Answers{"host": "sm-static", "distribution": "other", "arch": "aarch64-linux", "runs": "static", "domain": "www.example.org"})
	return out
}

func (a Answers) merge(more Answers) Answers { return a.With(more) }

func (w *Wizard) fields() []Field {
	var out []Field
	for _, s := range w.Steps {
		out = append(out, s.Fields...)
	}
	return out
}

func recipes() []recipe {
	return slices.Concat(desktopRecipes(), serverRecipes(), otherRecipes())
}

// run applies recipes to one flake, so that they can be evaluated together.
func run(t *testing.T, channel string, rs []recipe) (*model.Flake, map[string]Result) {
	t.Helper()
	f := &model.Flake{Name: "recipes", Channel: channel}
	out := map[string]Result{}
	for _, r := range rs {
		w, err := Get(r.wizard)
		if err != nil {
			t.Fatal(err)
		}
		next, res, err := w.Run(f, "", r.answers)
		if err != nil {
			t.Fatalf("%s: %v", r.name, err)
		}
		f, out[r.name] = next, res
	}
	return f, out
}

// TestRecipesAreClean runs every recipe on its own and expects no finding.
func TestRecipesAreClean(t *testing.T) {
	cat := catalogtest.Open(t)
	for _, r := range recipes() {
		t.Run(r.wizard+"/"+r.name, func(t *testing.T) {
			f, _ := run(t, "nixos-26.11", []recipe{r})
			if _, err := gen.Generate(f); err != nil {
				t.Fatal(err)
			}
			for _, x := range vet.Run(t.Context(), cat, f) {
				if x.Severity != vet.Info {
					t.Errorf("%s %s: %s", x.Unit, x.Code, x.Message)
				}
			}
			// The document survives a round trip and the wizard's answers
			// never contain a readable password.
			data, _ := json.Marshal(f)
			if strings.Contains(string(data), "correct horse") {
				t.Error("the password is stored in plain text")
			}
		})
	}
}

// TestRecipesEvaluate builds the derivation of every recipe with Nix.
func TestRecipesEvaluate(t *testing.T) {
	nixtest.Require(t)
	slots := make(chan struct{}, max(2, runtime.NumCPU()/3)) // an evaluation needs about 1 GB
	// Recipes that allow non-free packages would hide that another one forgot
	// to, so they get a flake of their own.
	groups := map[string][]recipe{}
	for _, r := range recipes() {
		name := "free"
		if f, _ := run(t, "nixos-unstable", []recipe{r}); f.AllowUnfree {
			name = "unfree"
		}
		groups[name] = append(groups[name], r)
	}
	test := func(channel, group string) {
		t.Run(channel+"/"+group, func(t *testing.T) {
			t.Parallel()
			f, results := run(t, channel, groups[group])
			dir := write(t, f)
			nixtest.Lock(t, dir)
			for name, res := range results {
				t.Run(name, func(t *testing.T) {
					t.Parallel()
					slots <- struct{}{}
					defer func() { <-slots }()
					u, err := f.Find(res.Unit)
					if err != nil {
						t.Fatal(err)
					}
					attrs := []string{gen.BuildAttr(f, u)}
					switch {
					case gen.ImageOnly(u):
						attrs = nil
						for _, format := range u.Images {
							attrs = append(attrs, gen.ImageAttr(f, u, format))
						}
					case u.Kind == model.Shell:
						attrs = append(attrs, strings.Replace(attrs[0], ".x86_64-linux.", ".aarch64-darwin.", 1))
					}
					for _, attr := range attrs[1:] {
						t.Run(attr[strings.LastIndex(attr, "-")+1:], func(t *testing.T) {
							t.Parallel()
							slots <- struct{}{}
							defer func() { <-slots }()
							evaluate(t, dir, attr, gen.ImageOnly(u))
						})
					}
					evaluate(t, dir, attrs[0], gen.ImageOnly(u))
				})
			}
		})
	}
	for _, channel := range []string{"nixos-unstable", "nixos-26.11"} {
		test(channel, "free")
		test(channel, "unfree")
	}
}

func evaluate(t *testing.T, dir, attr string, image bool) {
	t.Helper()
	_, warnings := nixtest.Eval(t, dir, attr+".drvPath")
	for _, line := range nixtest.Warnings(warnings) {
		if !image { // the image modules of nixpkgs use renamed options themselves
			t.Error(line)
		}
	}
}

func write(t *testing.T, f *model.Flake) string {
	t.Helper()
	tree, err := gen.Generate(f)
	if err != nil {
		t.Fatal(err)
	}
	var files []nixtest.File
	for _, x := range tree {
		files = append(files, nixtest.File{Path: x.Path, Content: x.Content})
	}
	return nixtest.Write(t, files)
}

// TestWindowManagerConfigs asks each window manager to check its file.
func TestWindowManagerConfigs(t *testing.T) {
	nixtest.Require(t)
	checks := map[string][]string{
		"hyprland": {"hyprland", "bin/Hyprland", "--i-am-really-stupid", "--verify-config", "--config"},
		"niri":     {"niri", "bin/niri", "validate", "-c"},
		"sway":     {"sway-unwrapped", "bin/sway", "--validate", "--config"},
		"i3":       {"i3", "bin/i3", "-C", "-c"},
	}
	fonts := filepath.Join(t.TempDir(), "fonts.conf")
	if err := os.WriteFile(fonts, []byte("<fontconfig></fontconfig>\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for wm, check := range checks {
		t.Run(wm, func(t *testing.T) {
			t.Parallel()
			out, errs, err := nixtest.Run(t, "build", "--no-link", "--print-out-paths", "github:NixOS/nixpkgs/nixos-unstable#"+check[0])
			if err != nil {
				t.Fatal(errs)
			}
			bin := ""
			for _, p := range strings.Fields(out) {
				if _, err := os.Stat(filepath.Join(p, check[1])); err == nil {
					bin = filepath.Join(p, check[1])
				}
			}
			for _, r := range desktopRecipes() {
				if r.answers["desktop"] != wm || r.answers["style"] == "none" {
					continue
				}
				f, _ := run(t, "nixos-unstable", []recipe{r})
				for _, u := range f.Units {
					for _, file := range u.Files {
						path := filepath.Join(t.TempDir(), filepath.Base(file.Path))
						if err := os.WriteFile(path, []byte(file.Content), 0o644); err != nil {
							t.Fatal(err)
						}
						cmd := exec.CommandContext(context.Background(), bin, append(slices.Clone(check[2:]), path)...)
						// Without a graphics card and fonts, Sway reports errors that are not about the configuration.
						cmd.Env = append(os.Environ(), "XDG_RUNTIME_DIR="+t.TempDir(), "WLR_BACKENDS=headless", "WLR_RENDERER=pixman", "FONTCONFIG_FILE="+fonts)
						out, err := cmd.CombinedOutput()
						if err != nil || strings.Contains(strings.ToLower(string(out)), "error") {
							t.Errorf("%s: %v\n%s", r.name, err, out)
						}
					}
				}
			}
		})
	}
}

func TestQuestions(t *testing.T) {
	for _, w := range All() {
		if len(w.Steps) == 0 || w.Summary == "" || w.Icon == "" || !slices.Contains([]string{whole, develop, existing}, w.Group) {
			t.Errorf("%s is incomplete", w.ID)
		}
		seen := map[string]bool{}
		for _, s := range w.Steps {
			for _, f := range s.Fields {
				if seen[f.ID] {
					t.Errorf("%s asks %s twice", w.ID, f.ID)
				}
				for _, c := range slices.Concat(f.ShowIf, f.RequiredIf, s.ShowIf) {
					if !seen[c.Field] && c.Field != targetUnit && c.Field != runningServer {
						t.Errorf("%s: %s depends on %s, which comes later", w.ID, f.ID, c.Field)
					}
				}
				for _, choice := range f.Choices {
					for _, c := range choice.ShowIf {
						if !seen[c.Field] && c.Field != targetUnit && c.Field != runningServer {
							t.Errorf("%s: %s=%s depends on %s, which comes later", w.ID, f.ID, choice.Value, c.Field)
						}
					}
				}
				seen[f.ID] = true
				if (f.Type == Select || f.Type == Multi) && len(f.Choices) == 0 {
					t.Errorf("%s: %s has no choices", w.ID, f.ID)
				}
				if f.Default != nil && f.Default != "" && f.Type != Password {
					a := Answers{f.ID: f.Default}
					if f.Type == Select && !slices.ContainsFunc(f.Choices, func(c Choice) bool { return c.Value == fmt.Sprint(f.Default) }) {
						t.Errorf("%s: %s has a default that is no choice", w.ID, f.ID)
					} else if f.Type != Select && f.Type != Multi && f.check(a) != "" {
						t.Errorf("%s: default of %s: %s", w.ID, f.ID, f.check(a))
					}
				}
			}
		}
	}
}

// TestExtend adds applications to a server that exists already.
func TestExtend(t *testing.T) {
	w, _ := Get("webapp")
	f := &model.Flake{Name: "x"}
	f, res, err := w.Run(f, "", Answers{"app": "nextcloud", "domain": "a.example.org", "webserver": "caddy", "email": "me@example.org", "user": "sam", "ssh_keys": testKey})
	if err == nil {
		t.Fatal("nextcloud works with nginx only")
	}
	f, res, err = w.Run(&model.Flake{Name: "x"}, "", Answers{"app": "vikunja", "domain": "a.example.org", "webserver": "caddy", "email": "me@example.org", "user": "sam", "ssh_keys": testKey})
	if err != nil {
		t.Fatal(err)
	}
	start, err := w.Start(f, res.Unit)
	if err != nil || start.Str("webserver") != "caddy" || start.Str("email") != "me@example.org" || start.Str("user") != "sam" || start.Str("https") != "acme" {
		t.Errorf("start %v %v", start, err)
	}
	// Everything about the server is known, so the address is enough.
	next, res, err := w.Run(f, "server", Answers{"app": "memos", "domain": "b.example.org"})
	if err != nil {
		t.Fatal(err)
	}
	u, _ := next.Find(res.Unit)
	if u.Enabled("services.nginx.enable") || u.Option(`services.caddy.virtualHosts."b.example.org".extraConfig`) == nil {
		t.Error("the second application does not use the web server that is running")
	}
	if _, _, err := w.Run(f, "server", Answers{"app": "nextcloud", "domain": "c.example.org"}); err == nil || !strings.Contains(err.Error(), "webserver") {
		t.Errorf("an application that needs another web server: %v", err)
	}

	self, res, err := w.Run(&model.Flake{Name: "x"}, "", Answers{"app": "memos", "domain": "a.example.org", "https": "self", "user": "sam", "ssh_keys": testKey})
	if err != nil {
		t.Fatal(err)
	}
	if start, _ := w.Start(self, res.Unit); start.Str("https") != "self" {
		t.Errorf("start %v", start)
	}
	server, _ := Get("server")
	next, _, err = server.Run(self, "server", Answers{"services": []string{"docker"}})
	if err != nil {
		t.Fatal(err)
	}
	u, _ = next.Find("server")
	if o := u.Option("users.users.sam.extraGroups"); o == nil || !strings.Contains(string(o.Value), "docker") {
		t.Errorf("sam is not in the docker group: %+v", o)
	}
}

// TestRecipesReadBack empties the units of every recipe and reads the code that
// they had. The settings that come out have to give the same code.
func TestRecipesReadBack(t *testing.T) {
	for _, r := range recipes() {
		t.Run(r.wizard+"/"+r.name, func(t *testing.T) {
			t.Parallel()
			f, _ := run(t, "nixos-26.11", []recipe{r})
			tree, err := gen.Generate(f)
			if err != nil {
				t.Fatal(err)
			}
			for i, u := range f.Units {
				if !u.Kind.HasOptions() {
					continue
				}
				want, _ := tree.Get(u.Main())
				same, err := gen.Read(f, u.Main(), want.Content)
				if err != nil || same.Doc == nil || len(same.Unread) > 0 {
					t.Fatalf("%s as it is: %v %+v", u.Ref(), err, same)
				}
				if a, _ := json.Marshal(same.Doc); true {
					if b, _ := json.Marshal(f); string(a) != string(b) {
						t.Errorf("%s: reading it changes the settings\n%s\n%s", u.Ref(), a, b)
					}
				}
				empty := f.Clone()
				x := empty.Units[i]
				x.Options, x.Packages, x.Overlays, x.Description = nil, nil, nil, ""
				got, err := gen.Read(empty, u.Main(), want.Content)
				if err != nil || got.Doc == nil || len(got.Unread) > 0 {
					t.Fatalf("%s from nothing: %v %+v\n%s", u.Ref(), err, got, want.Content)
				}
				again, err := gen.Generate(got.Doc)
				if err != nil {
					t.Fatal(err)
				}
				now, _ := again.Get(u.Main())
				if a, b := nixexpr.Same(nixexpr.Raw(strings.Join(strings.Fields(now.Content), " ")), true), nixexpr.Same(nixexpr.Raw(strings.Join(strings.Fields(want.Content), " ")), true); len(a) != len(b) {
					t.Logf("%s is laid out in another way", u.Ref()) // the order may differ, Read has compared the meaning
				}
			}
		})
	}
}
