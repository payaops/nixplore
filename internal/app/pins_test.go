package app

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"nixplore/internal/gen"
	"nixplore/internal/nix"
	"nixplore/internal/repo"
	"nixplore/internal/store"
)

// TestPins makes sure that Nix has to look up at GitHub only what git cannot
// tell, and that a commit in flake.lock changes only when it should.
func TestPins(t *testing.T) {
	a, ctx := open(t, false)
	commit := func(name, tag string) string {
		t.Helper()
		r, err := repo.Open(ctx, filepath.Join(a.Pins.GitHub, name))
		if err != nil {
			t.Fatal(err)
		}
		id, err := r.Commit(ctx, repo.Commit{Tree: gen.Tree{{Path: "flake.nix", Content: "{ }"}}, Message: name + tag, Author: repo.Person{Name: "a", Email: "a@example.org"}, Tag: tag})
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	nixpkgs, tool, hm := commit("NixOS/nixpkgs", "nixos-26.11"), commit("acme/tool", "v1"), commit("nix-community/home-manager", "release-26.11")
	lock := ""
	var ran []string
	a.Nix = &nix.Nix{Bin: "/bin/false", Exec: func(_ context.Context, _ string, args []string, _ nix.Command) ([]byte, error) {
		i := slices.Index(args, "flake")
		if i < 0 {
			return nil, nil
		}
		line, _, _ := strings.Cut(strings.Join(args[i+1:], " ")+" ", " path:")
		for j, arg := range args {
			if dir, ok := strings.CutPrefix(arg, "path:"); ok {
				if args[i+1] == "lock" {
					line += " " + strings.Join(args[j+1:], " ")
				}
				if err := os.WriteFile(filepath.Join(dir, "flake.lock"), []byte(lock), 0o644); err != nil {
					return nil, err
				}
			}
		}
		ran = append(ran, strings.TrimSpace(line))
		return nil, nil
	}}
	expect := func(op, in string, want ...string) {
		t.Helper()
		ran = nil
		finish(t, a, ctx, call[*JobView](t, a, ctx, op, in), store.Succeeded)
		if !slices.Equal(ran, want) {
			t.Errorf("%s %s:\n got %q\nwant %q", op, in, ran, want)
		}
	}
	at := func(name, project, id string) string {
		return " --override-input " + name + " github:" + project + "/" + id
	}

	call[*FlakeView](t, a, ctx, "create_flake", `{"name":"x","channel":"nixos-26.11","units":[{"kind":"devshell","name":"default"}]}`)
	call[*EditResult](t, a, ctx, "edit_flake", `{"flake":"x","changes":[{"do":"add_input","name":"tool","url":"github:acme/tool/v1?dir=sub"},
		{"do":"add_input","name":"other","url":"git+https://example.org/x"},{"do":"add_input","name":"closed","url":"github:acme/closed"}]}`)
	lock = `{"root":"root","version":7,"nodes":{"root":{"inputs":{"nixpkgs":"nixpkgs","tool":"tool","other":"other"}},
		"nixpkgs":{"locked":{"rev":"1111111111"},"original":{"type":"github","owner":"nixos","repo":"nixpkgs","ref":"nixos-26.11"}},
		"tool":{"locked":{"rev":"2222222222"},"original":{"type":"github","owner":"acme","repo":"tool","ref":"v0","dir":"sub"}},
		"other":{"locked":{"rev":"3333333333"},"original":{"type":"git","url":"https://example.org/x"}}}}`
	check, all := `{"flake":"x","until":"lock"}`, at("nixpkgs", "NixOS/nixpkgs", nixpkgs)+at("tool", "acme/tool", tool+"?dir=sub")
	expect("check_flake", check, "lock"+all)
	// nixpkgs is locked already, the tag of the tool is another one.
	expect("check_flake", check, "lock"+at("tool", "acme/tool", tool+"?dir=sub"))
	expect("update_lock", `{"flake":"x","until":"lock"}`, "lock"+all, "update other closed --flake", "lock"+at("tool", "acme/tool", tool+"?dir=sub"))
	expect("update_lock", `{"flake":"x","until":"lock","inputs":["nixpkgs"]}`, "lock"+at("nixpkgs", "NixOS/nixpkgs", nixpkgs), "lock"+at("tool", "acme/tool", tool+"?dir=sub"))
	expect("update_lock", `{"flake":"x","until":"lock","inputs":["other"]}`, "update other --flake", "lock"+at("tool", "acme/tool", tool+"?dir=sub"))

	// The input of a unit counts as well.
	call[*FlakeView](t, a, ctx, "create_flake", `{"name":"y","channel":"nixos-26.11","units":[{"kind":"home","name":"me"}]}`)
	expect("check_flake", `{"flake":"y","until":"lock"}`, "lock"+at("home-manager", "nix-community/home-manager", hm)+at("nixpkgs", "NixOS/nixpkgs", nixpkgs))
}
