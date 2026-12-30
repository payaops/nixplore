package app

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"nixplore/internal/gen"
	"nixplore/internal/model"
	"nixplore/internal/vet"
)

func TestEditFile(t *testing.T) {
	a, ctx := open(t, false)
	call := func(op string, in any) any {
		t.Helper()
		data, _ := json.Marshal(in)
		out, err := a.Call(ctx, op, data)
		if err != nil {
			t.Fatalf("%s: %v", op, err)
		}
		return out
	}
	call("create_flake", map[string]any{"name": "web", "units": []any{map[string]any{"kind": "nixos", "name": "box", "detect_hardware": true, "packages": []string{"git"}}}})
	const file = "hosts/box/default.nix"
	code := func() string {
		return call("get_files", map[string]any{"flake": "web", "path": file}).(*FilesResult).Files[0].Content
	}
	edit := func(more map[string]any) *CodeResult {
		t.Helper()
		in := map[string]any{"flake": "web", "path": file}
		for k, v := range more {
			in[k] = v
		}
		return call("edit_file", in).(*CodeResult)
	}
	with := func(line string) string { return strings.TrimSuffix(code(), "}\n") + "\n  " + line + "\n}\n" }

	rev := call("get_flake", map[string]any{"flake": "web"}).(*FlakeView).Rev
	if r := edit(map[string]any{"content": with("services.nginx.enable = true;"), "dry_run": true}); r.Rev != rev || r.Unchanged || r.Own {
		t.Errorf("%+v", r)
	}
	if r := edit(map[string]any{"content": with("services.nginx.enable = true;")}); r.Rev == rev || len(r.Done) != 1 || !strings.Contains(r.Done[0], "services.nginx.enable") {
		t.Errorf("%+v", r)
	}
	if r := edit(map[string]any{"content": strings.ReplaceAll(code(), "\n", "\n\n")}); !r.Unchanged {
		t.Errorf("another layout is a change: %+v", r)
	}

	refused := func(in map[string]any, code Code, text string) *Problem {
		t.Helper()
		data, _ := json.Marshal(in)
		_, err := a.Call(ctx, "edit_file", data)
		p := Describe(err)
		if p == nil || p.Code != code || !strings.Contains(p.Message, text) {
			t.Errorf("got %+v, want %s %s", p, code, text)
			return &Problem{}
		}
		return p
	}
	own := "{ lib, ... }:\nwith lib;\n{ }\n"
	if p := refused(map[string]any{"flake": "web", "path": file, "content": own}, Invalid, "line 2: `with`"); len(p.Unread) != 1 || p.Unread[0].Line != 2 {
		t.Errorf("%+v", p)
	}
	refused(map[string]any{"flake": "web", "path": file, "content": with("# end")}, Invalid, "without these comments")
	refused(map[string]any{"flake": "web", "path": file, "content": own, "as": "settings"}, Invalid, "cannot hold")
	refused(map[string]any{"flake": "web", "path": file, "content": own, "as": "x"}, Invalid, "as has to be")
	refused(map[string]any{"flake": "web", "path": file, "content": own, "rev": 1}, Conflict, "")
	refused(map[string]any{"flake": "web", "path": "flake.lock", "content": "{}"}, Invalid, "update_lock")
	refused(map[string]any{"flake": "web", "path": "nothing.nix", "content": "{ }"}, NotFound, "nothing.nix")
	refused(map[string]any{"flake": "web", "path": "nixplore.json", "content": "{}", "as": "own"}, Invalid, "no file can take its place")
	refused(map[string]any{"flake": "web", "path": "nixplore.json", "content": "{}"}, Invalid, "schema")

	if r := edit(map[string]any{"content": own, "as": "own"}); !r.Own || code() != own {
		t.Errorf("%+v", r)
	}
	r := call("edit_flake", map[string]any{"flake": "web", "changes": []model.Change{{Do: "add_packages", Unit: "nixos/box", Names: []string{"vim"}}}}).(*EditResult)
	if len(r.Done) != 2 || !strings.Contains(r.Done[1], "no effect") {
		t.Errorf("%+v", r)
	}
	if r := edit(map[string]any{"content": own + "# more\n"}); !r.Own {
		t.Errorf("%+v", r)
	}
	// A copy of the flake keeps the file.
	call("fork_flake", map[string]any{"flake": "web", "name": "copy"})
	if f := call("get_files", map[string]any{"flake": "copy", "path": file}).(*FilesResult).Files[0]; f.Content != own+"# more\n" || !f.Replaces {
		t.Errorf("%+v", f)
	}
	// Files that nixplore still writes need an import, which only the user can add.
	alone := func(name string) bool {
		return slices.ContainsFunc(call("vet_flake", map[string]any{"flake": "copy"}).(*VetResult).Findings, func(x vet.Finding) bool { return x.Code == "not-imported" && strings.Contains(x.Message, "./"+name) })
	}
	if !alone("hardware-configuration.nix") || alone("disko.nix") {
		t.Error("nobody says that the hardware is not imported, or the disks are missing already")
	}
	call("edit_flake", map[string]any{"flake": "copy", "changes": []map[string]any{{"do": "patch_unit", "unit": "nixos/box", "patch": map[string]any{"disk": map[string]any{"devices": []string{"/dev/sda"}, "filesystem": "ext4"}}}}})
	if !alone("disko.nix") {
		t.Error("nobody says that the disk layout is not imported")
	}
	call("edit_file", map[string]any{"flake": "copy", "path": file, "content": "{ inputs, ... }:\n{\n  imports = [\n    inputs.disko.nixosModules.disko\n    ./disko.nix\n  ];\n}\n", "as": "own"})
	if alone("disko.nix") {
		t.Error("the import is there")
	}
	call("edit_flake", map[string]any{"flake": "web", "changes": []model.Change{{Do: "delete_file", Unit: "flake", Path: file}}})
	if !strings.Contains(code(), "nginx") || !strings.Contains(code(), "vim") {
		t.Errorf("the settings are gone: %s", code())
	}

	// flake.nix without a unit of the flake.
	call("edit_file", map[string]any{"flake": "web", "path": "flake.nix", "content": "{ outputs = _: { }; }\n", "as": "own"})
	found := false
	for _, x := range call("vet_flake", map[string]any{"flake": "web"}).(*VetResult).Findings {
		found = found || x.Code == "not-in-flake"
	}
	if !found {
		t.Error("nobody says that the unit is missing in flake.nix")
	}
	doc := call("get_flake", map[string]any{"flake": "web"}).(*FlakeView).Doc
	if in, err := gen.Inputs(doc); err != nil || len(in) != 0 {
		t.Errorf("%v %v", in, err)
	}
}
