package gen

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"nixplore/internal/model"
)

func asJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

// TestReadUnchanged saves every generated file as it is. Nothing may change.
func TestReadUnchanged(t *testing.T) {
	f := full()
	if err := f.Validate(); err != nil {
		t.Fatal(err)
	}
	tree, err := Generate(f)
	if err != nil {
		t.Fatal(err)
	}
	for _, x := range tree {
		if slices.ContainsFunc(f.Files, func(y model.File) bool { return y.Path == x.Path }) || x.Path == ".envrc" || x.Path == ".gitignore" {
			continue
		}
		r, err := Read(f, x.Path, x.Content)
		if err != nil {
			t.Errorf("%s: %v", x.Path, err)
			continue
		}
		if r.Doc == nil || len(r.Unread) > 0 {
			t.Errorf("%s: %v", x.Path, r.Unread)
			continue
		}
		again, err := Generate(r.Doc)
		if err != nil {
			t.Fatal(err)
		}
		if dump(again) != dump(tree) {
			t.Errorf("%s: saving it without a change gives other code", x.Path)
		}
	}
}

func box() *model.Flake {
	u := &model.Unit{Kind: model.NixOS, Name: "box", DetectHardware: true, Packages: []string{"git", "vim"}, Imports: []string{"./extra.nix"},
		Files: []model.File{{Path: "/etc/motd", Content: "hello\n"}}, Homes: []string{"kim"}}
	u.Set("services.nginx.enable", true)
	u.Set("services.nginx.virtualHosts", map[string]any{"a.example": map[string]any{"root": "/srv"}})
	u.Set("time.timeZone", "Europe/Berlin").Comment = "Where it stands"
	m := &model.Unit{Kind: model.Module, Name: "base", Description: "Basics", Module: &model.ModuleSpec{Target: model.NixOS, Enable: "my.base"}}
	m.Set("programs.zsh.enable", true)
	return &model.Flake{Name: "demo", Channel: "nixos-26.11", Units: []*model.Unit{u, {Kind: model.Home, Name: "kim"}, m, {Kind: model.Shell, Name: "default", Packages: []string{"go"}}},
		Files: []model.File{{Path: "extra.nix", Content: "{ }\n"}}}
}

const host = "hosts/box/default.nix"

func TestReadChanges(t *testing.T) {
	opt := func(path string) func(*model.Flake) string {
		return func(f *model.Flake) string {
			o := f.Units[0].Option(path)
			if o == nil {
				return "unset"
			}
			return strings.TrimSpace(string(o.Value) + " " + o.Priority + " " + o.Comment)
		}
	}
	packages := func(f *model.Flake) string { return strings.Join(f.Units[0].Packages, " ") }
	imports := func(f *model.Flake) string { return strings.Join(f.Units[0].Imports, " ") }
	end := "\n}\n"
	add := func(code string) [2]string { return [2]string{end, "\n  " + code + end} }
	for _, x := range []struct {
		name, file string
		replace    [2]string
		get        func(*model.Flake) string
		want       string
		unread     string
	}{
		{"value", host, [2]string{"nginx = {\n    enable = true;", "nginx = {\n    enable = false;"}, opt("services.nginx.enable"), "false", ""},
		{"code as value", host, [2]string{"enable = true;", "enable = lib.mkIf (config.networking.hostName == \"web\") true;"}, opt("services.nginx.enable"), `{"$nix":"lib.mkIf (config.networking.hostName == \"web\") true"}`, ""},
		{"priority", host, add("services.fwupd.enable = lib.mkForce true;"), opt("services.fwupd.enable"), "true force", ""},
		{"comments", host, add("# Updates\n  services.fwupd.enable = true; # of the firmware"), opt("services.fwupd.enable"), "true  Updates\nof the firmware", ""},
		{"nested", host, add("users.users.sam = { isNormalUser = true; extraGroups = [ \"wheel\" ]; };"), opt("users.users.sam.extraGroups"), `["wheel"]`, ""},
		{"text", host, add("programs.bash.interactiveShellInit = ''\n    echo a\n      b\n  '';"), opt("programs.bash.interactiveShellInit"), `"echo a\n  b\n"`, ""},
		{"inside of a set", host, [2]string{`root = "/srv";`, "root = \"/www\";\n      locations.\"/\".index = \"x\";"}, opt("services.nginx.virtualHosts"), `{"a.example":{"locations":{"/":{"index":"x"}},"root":"/www"}}`, ""},
		{"wildcard", host, add(`services.nginx.virtualHosts."*.example".root = "/all";`), opt("services.nginx.virtualHosts"), `{"*.example":{"root":"/all"},"a.example":{"root":"/srv"}}`, ""},
		{"wildcard elsewhere", host, add(`services.caddy.virtualHosts."*.example".extraConfig = "x";`), opt("services.caddy.virtualHosts"), `{"*.example":{"extraConfig":"x"}}`, ""},
		{"remove", host, [2]string{"  # Where it stands\n  time.timeZone = \"Europe/Berlin\";\n", ""}, opt("time.timeZone"), "unset", ""},
		{"own value", host, [2]string{`hostName = lib.mkDefault "box";`, `hostName = "other";`}, opt("networking.hostName"), `"other"`, ""},
		{"packages", host, [2]string{"    vim\n", "    ripgrep\n    python3Packages.requests\n"}, packages, "git ripgrep python3Packages.requests", ""},
		{"one package", host, [2]string{"with pkgs; [\n      git\n      vim\n    ]", "[ pkgs.git ]"}, packages, "git", ""},
		{"package of an input", host, [2]string{"    vim\n", "    inputs.zen-browser.packages.${pkgs.stdenv.hostPlatform.system}.default\n"}, packages, "git zen-browser#default", ""},
		{"packages with code", host, [2]string{"    vim\n", "    (python3.withPackages (p: [ p.requests ]))\n"}, opt("environment.systemPackages"), `{"$nix":"with pkgs; [\n  git\n  (python3.withPackages (p: [ p.requests ]))\n]"}`, ""},
		{"packages with a comment", host, [2]string{"    vim\n", "    # vim\n"}, opt("environment.systemPackages"), `{"$nix":"with pkgs; [\n  git\n  # vim\n]"}`, ""},
		{"import a file", host, [2]string{"../../extra.nix\n", "../../extra.nix\n    ../../more.nix\n"}, imports, "./extra.nix ./more.nix", ""},
		{"import a module", host, [2]string{"imports = [", "imports = [\n    inputs.nixos-hardware.nixosModules.framework-13-7040-amd"}, imports, "nixos-hardware#framework-13-7040-amd ./extra.nix", ""},
		{"remove an import", host, [2]string{"    ../../extra.nix\n", ""}, imports, "", ""},
		{"remove a file", host, [2]string{"etc.motd.source = ./files/etc/motd;", ""}, func(f *model.Flake) string { return asJSON(f.Units[0].Files) }, "[]", ""},
		{"description", host, [2]string{"{\n  inputs,", "# My box\n{\n  inputs,"}, func(f *model.Flake) string { return f.Units[0].Description }, "My box", ""},
		{"file of a unit", "hosts/box/files/etc/motd", [2]string{"hello", "bye"}, func(f *model.Flake) string { return f.Units[0].Files[0].Content }, "bye\n", ""},
		{"hardware", "hosts/box/hardware-configuration.nix", [2]string{`"ahci"`, `"ehci"`}, func(f *model.Flake) string {
			return map[bool]string{true: "kept"}[strings.Contains(f.Units[0].HardwareConfig, "ehci")]
		}, "kept", ""},
		{"readme", "README.md", [2]string{"# demo", "# Mine"}, func(f *model.Flake) string { return f.Readme[:6] }, "# Mine", ""},
		{"module", "modules/nixos/base/default.nix", [2]string{"zsh.enable = true;", "fish.enable = true;"}, func(f *model.Flake) string { return asJSON(f.Units[2].Options) }, `[{"path":"programs.fish.enable","value":true}]`, ""},
		{"title of a module", "modules/nixos/base/default.nix", [2]string{`mkEnableOption "Basics"`, `mkEnableOption "Everything"`}, func(f *model.Flake) string { return f.Units[2].Description }, "Everything", ""},
		{"channel", "flake.nix", [2]string{"nixpkgs/nixos-26.11", "nixpkgs/nixos-unstable"}, nil, "", "home-manager.url"},
		{"input", "flake.nix", [2]string{"  inputs = {", "  inputs = {\n    mine = { url = \"github:me/mine\"; inputs.nixpkgs.follows = \"nixpkgs\"; };"}, func(f *model.Flake) string { return asJSON(f.Inputs) }, `[{"name":"mine","url":"github:me/mine","follows":{"nixpkgs":"nixpkgs"}}]`, ""},
		{"flake description", "flake.nix", [2]string{"{\n  inputs", "{\n  description = \"Mine\";\n  inputs"}, func(f *model.Flake) string { return f.Description }, "Mine", ""},

		{"default removed", host, [2]string{`hostName = lib.mkDefault "box";`, ""}, nil, "", "networking.hostName is missing"},
		{"let", host, [2]string{"}:\n{\n", "}:\nlet\n  x = 1;\nin\n{\n"}, nil, "", "`let … in`"},
		{"with", host, [2]string{"}:\n{\n", "}:\nwith lib;\n{\n"}, nil, "", "`with` stands before"},
		{"own options", host, add("options.my.x = lib.mkOption { };"), nil, "", "`options` is not an option"},
		{"import with code", host, [2]string{"imports = [", "imports = [ (modulesPath + \"/profiles/minimal.nix\")"}, nil, "", "cannot be a setting"},
		{"import as code", host, [2]string{"imports = [", "imports = lib.optional true ./x.nix ++ ["}, nil, "", "more than a plain list"},
		{"other argument", host, [2]string{"  ...\n}", "  utils,\n  ...\n}"}, func(f *model.Flake) string { return "" }, "", ""},
		{"used argument", host, [2]string{"  ...\n}:\n{\n", "  options,\n  ...\n}:\n{\n  a = options.b;\n"}, nil, "", "uses the argument options"},
		{"unknown input", host, [2]string{"imports = [", "imports = [ inputs.what.nixosModules.default"}, nil, "", `input "what" is used but not defined`},
		{"home by hand", host, [2]string{"users.kim = ../../home/kim;", ""}, nil, "", "home/kim is part of this system"},
		{"outputs", "flake.nix", [2]string{"nixfmt-tree", "alejandra"}, nil, "", "nixplore writes the outputs"},
		{"shell", "shells/default/default.nix", [2]string{"pkgs.go", "pkgs.rustc"}, nil, "", "cannot read it"},
		{"lost comment", host, [2]string{end, "\n  # The end" + end}, func(f *model.Flake) string { return "" }, "", "“The end”"},
		{"comment on packages", host, [2]string{"with pkgs; [\n      git\n      vim\n    ];", "with pkgs; [\n      git\n      vim\n    ]; # tools"}, func(f *model.Flake) string { return "" }, "", "“tools”"},
	} {
		t.Run(x.name, func(t *testing.T) {
			f := box()
			tree, err := Generate(f)
			if err != nil {
				t.Fatal(err)
			}
			old, _ := tree.Get(x.file)
			if !strings.Contains(old.Content, x.replace[0]) {
				t.Fatalf("no %q in\n%s", x.replace[0], old.Content)
			}
			i := strings.Index(old.Content, x.replace[0])
			if x.replace[0] == end {
				i = strings.LastIndex(old.Content, end)
			}
			text := old.Content[:i] + x.replace[1] + old.Content[i+len(x.replace[0]):]
			before := asJSON(f)
			r, err := Read(f, x.file, text)
			if err != nil {
				t.Fatal(err)
			}
			if asJSON(f) != before {
				t.Error("the original has changed")
			}
			var unread []string
			for _, u := range r.Unread {
				unread = append(unread, u.String())
			}
			if all := strings.Join(unread, "\n"); x.unread == "" && all != "" || !strings.Contains(all, x.unread) {
				t.Errorf("unread: %s", all)
			}
			if x.get == nil {
				if r.Doc != nil {
					t.Error("the settings cannot say this")
				}
				return
			}
			if r.Doc == nil {
				t.Fatal("it was not read")
			}
			if got := x.get(r.Doc); got != x.want {
				t.Errorf("got %s, want %s", got, x.want)
			}
			// What was read once is read again without a change.
			tree, err = Generate(r.Doc)
			if err != nil {
				t.Fatal(err)
			}
			now, _ := tree.Get(x.file)
			again, err := Read(r.Doc, x.file, now.Content)
			if err != nil || again.Doc == nil || len(again.Unread) > 0 || asJSON(again.Doc) != asJSON(r.Doc) {
				t.Errorf("not stable: %v %+v\n%s\n%s", err, again, asJSON(r.Doc), now.Content)
			}
		})
	}
}

func TestReadMistakes(t *testing.T) {
	f := box()
	for _, x := range [][3]string{
		{host, "{ a = 1;", "missing closing"},
		{host, "{ a.b = 1; a.b = 2; }", "set twice"},
		{Manifest, `{"schema":1,"flake":{"name":"demo","nonsense":1}}`, "nonsense"},
		{Manifest, `{"schema":7}`, "schema"},
		{"flake.lock", "{}", "does not write"},
		{"extra.nix", "{ }", "does not write"},
	} {
		if _, err := Read(f, x[0], x[1]); err == nil || !strings.Contains(err.Error(), x[2]) {
			t.Errorf("%s: %v, want %s", x[0], err, x[2])
		}
	}
}

func TestOwnCode(t *testing.T) {
	f := box()
	own := "{ inputs, ... }:\n{\n  imports = [ inputs.disko.nixosModules.disko ];\n}\n"
	if _, _, err := f.Apply([]model.Change{{Do: "write_file", Unit: "flake", Path: host, Content: own}}); err != nil {
		t.Fatal(err)
	}
	next, _, _ := f.Apply([]model.Change{{Do: "write_file", Unit: "flake", Path: host, Content: own}})
	if _, err := Generate(next); err == nil || !strings.Contains(err.Error(), "edit_file") {
		t.Errorf("a file took the place of a generated one by accident: %v", err)
	}
	next, _, err := f.Apply([]model.Change{{Do: "write_file", Unit: "flake", Path: host, Content: own, Replaces: true}})
	if err != nil {
		t.Fatal(err)
	}
	tree, err := Generate(next)
	if err != nil {
		t.Fatal(err)
	}
	if x, _ := tree.Get(host); x.Content != own || !x.Replaces {
		t.Errorf("%+v", x)
	}
	if x, _ := tree.Get("flake.nix"); !strings.Contains(x.Content, "nix-community/disko") {
		t.Error("the input of the user's code is missing in flake.nix")
	}
	if !Generated(next, host) || Generated(next, "extra.nix") || Generated(next, "nothing") {
		t.Error("Generated is wrong")
	}
	// The file follows its unit, also through a patch of the whole flake.
	next, _, err = next.Apply([]model.Change{{Do: "patch_flake", Patch: []byte(`{"description":"x"}`)}, {Do: "rename_unit", Unit: "nixos/box", Name: "web"},
		{Do: "write_file", Unit: "flake", Path: "hosts/web/default.nix", Content: "{ }\n"}})
	if err != nil {
		t.Fatal(err)
	}
	if x := next.OwnCode(next.Units[0]); x == nil || x.Content != "{ }\n" {
		t.Errorf("%+v", next.Files)
	}
	back, done, err := next.Apply([]model.Change{{Do: "delete_file", Unit: "flake", Path: "hosts/web/default.nix"}})
	if err != nil || len(back.Files) != 1 || !strings.Contains(done[0], "again") {
		t.Errorf("%v %v %+v", err, done, back.Files)
	}
	if gone, _, err := next.Apply([]model.Change{{Do: "remove_unit", Unit: "nixos/web"}}); err != nil || len(gone.Files) != 1 {
		t.Errorf("%v %+v", err, gone)
	}

	// The inputs of an own flake.nix are the ones in there.
	next, _, _ = f.Apply([]model.Change{{Do: "write_file", Unit: "flake", Path: "flake.nix", Replaces: true, Content: "{ inputs.a.url = \"github:x/y\"; outputs = _: { }; }"}})
	if in, err := Inputs(next); err != nil || len(in) != 1 || in[0].URL != "github:x/y" {
		t.Errorf("%v %v", in, err)
	}
	next.Files = append(next.Files, model.File{Path: Manifest, Replaces: true})
	if _, err := Generate(next); err == nil {
		t.Error("nixplore.json was replaced")
	}
}
