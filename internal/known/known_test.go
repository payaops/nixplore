package known

import (
	"strings"
	"testing"

	"nixplore/internal/nixtest"
)

func TestLists(t *testing.T) {
	if !Has(Timezones(), "Europe/Berlin") || !Has(Keyboards(), "de") || !Has(Locales(), "en_US.UTF-8") || !Has(Licenses(), "mit") {
		t.Error("a picker list is incomplete")
	}
	seen := map[string]bool{}
	for _, f := range Flakes {
		if seen[f.Name] {
			t.Errorf("%s is listed twice", f.Name)
		}
		seen[f.Name] = true
		found := false
		for _, c := range FlakeCategories {
			found = found || c == f.Category
		}
		if !found {
			t.Errorf("%s has the unknown category %q", f.Name, f.Category)
		}
		if f.Release != "" && !strings.Contains(f.Release, "%s") {
			t.Errorf("%s: release branch %q has no placeholder", f.Name, f.Release)
		}
	}
	if f, ok := ModuleFor("nixos", "stylix.image"); !ok || f.Name != "stylix" {
		t.Errorf("ModuleFor: %+v", f)
	}
	if _, ok := ModuleFor("nixos", "programs.plasma.enable"); ok {
		t.Error("plasma-manager has no NixOS module")
	}
	if hm, _ := Lookup("home-manager"); hm.URLFor("nixos-26.11") != "github:nix-community/home-manager/release-26.11" || hm.URLFor("nixos-unstable") != hm.URL {
		t.Error("release branches are not matched to the channel")
	}
}

// TestKnownFlakes checks the attributes we rely on against upstream.
func TestKnownFlakes(t *testing.T) {
	nixtest.Require(t)
	for _, f := range Flakes {
		t.Run(f.Name, func(t *testing.T) {
			t.Parallel()
			var want []string
			for _, m := range f.Modules {
				want = append(want, `x.outputs ? `+m)
			}
			if f.Overlay != "" {
				want = append(want, `x.outputs ? overlays.`+f.Overlay)
			}
			if f.Package != "" {
				want = append(want, `x.outputs.packages.x86_64-linux ? "`+f.Package+`"`)
			}
			for _, in := range f.Follows {
				want = append(want, `x.inputs ? "`+in+`"`)
			}
			expr := `ref: let x = builtins.getFlake ref; in builtins.filter (y: !y.ok) [ `
			for _, w := range want {
				expr += `{ ok = ` + w + `; what = ''` + w + `''; } `
			}
			refs := []string{f.URL}
			if f.Release != "" {
				refs = append(refs, f.URLFor("nixos-26.11"))
			}
			for _, ref := range refs {
				out, errs, err := nixtest.Run(t, "eval", "--impure", "--json", "--expr", "("+expr+"]) \""+ref+"\"")
				if err != nil {
					t.Errorf("%s: %s", ref, errs[max(0, len(errs)-1500):])
				} else if out != "[]" {
					t.Errorf("%s: %s", ref, out)
				}
			}
		})
	}
}

// TestKnownOptions checks that the listed modules declare the option roots
// that the checks point people to.
func TestKnownOptions(t *testing.T) {
	nixtest.Require(t)
	nixpkgs := `(builtins.getFlake "github:NixOS/nixpkgs/nixos-unstable")`
	for _, f := range Flakes {
		module := f.Modules["nixos"]
		if len(f.Options) == 0 || module == "" {
			continue
		}
		t.Run(f.Name, func(t *testing.T) {
			t.Parallel()
			for _, root := range f.Options {
				expr := `(` + nixpkgs + `.lib.nixosSystem { modules = [ (builtins.getFlake "` + f.URL + `").` + module +
					` { nixpkgs.hostPlatform = "x86_64-linux"; } ]; }).options ? ` + root
				out, errs, err := nixtest.Run(t, "eval", "--impure", "--json", "--expr", expr)
				if err != nil {
					t.Errorf("%s: %s", root, errs[max(0, len(errs)-1500):])
				} else if out != "true" {
					t.Errorf("%s is not declared by %s", root, module)
				}
			}
		})
	}
}
