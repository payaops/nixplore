package nixexpr

import (
	"encoding/json"
	"errors"
	"os/exec"
	"strings"
	"testing"
)

func TestReadFile(t *testing.T) {
	f, err := ReadFile(`# A machine
# at home
{ config, lib, ... }@args:
{
  # The web server,
  # for everybody
  services.nginx = {
    enable = true; # really
    virtualHosts."a.example".root = "/srv";
    inherit (config.my) user;
  };
  a.b = lib.mkForce (-5);
  list = [ 1 2.5 "x" ./y (f z) pkgs.git.out { a.b = 1; } ];
  kept = [ "a" /* why */ ];
  code = let x = 1; in with x; y;
  text = ''
      one
        two ''${x}
    '';
  empty = { };
  computed = { ${x} = 1; };
  # nothing follows
}
`)
	if err != nil {
		t.Fatal(err)
	}
	if f.Header != "A machine\nat home" || strings.Join(f.Args, " ") != "args config lib" {
		t.Errorf("%q %q", f.Header, f.Args)
	}
	if len(f.Loose) != 1 || f.Loose[0].Line != 22 {
		t.Errorf("%+v", f.Loose)
	}
	want := []struct {
		path, json, comment string
		line                int
	}{
		{"services.nginx.enable", "true", "The web server,\nfor everybody\nreally", 8},
		{`services.nginx.virtualHosts."a.example".root`, `"/srv"`, "", 9},
		{"services.nginx.user", `{"$nix":"config.my.user"}`, "", 10},
		{"a.b", `{"$nix":"lib.mkForce (-5)"}`, "", 12},
		{"list", `[1,2.5,"x",{"$nix":"./y"},{"$nix":"f z"},{"$nix":"pkgs.git.out"},{"a":{"b":1}}]`, "", 13},
		{"kept", `{"$nix":"[ \"a\" /* why */ ]"}`, "", 14},
		{"code", `{"$nix":"let x = 1; in with x; y"}`, "", 15},
		{"text", `"one\n  two ${x}\n"`, "", 16},
		{"empty", `{}`, "", 20},
		{"computed", `{"$nix":"{ ${x} = 1; }"}`, "", 21},
	}
	if len(f.Set) != len(want) {
		t.Fatalf("%+v", f.Set)
	}
	for i, w := range want {
		x := f.Set[i]
		data, ok := ToJSON(x.Value)
		if !ok || AttrPath(x.Path) != w.path || string(data) != w.json || x.Comment != w.comment || x.Line != w.line {
			t.Errorf("got %s %s %q line %d, want %+v", AttrPath(x.Path), data, x.Comment, x.Line, w)
		}
	}
}

func TestUnreadable(t *testing.T) {
	for src, want := range map[string]string{
		"{ lib, ... }:\nwith lib;\n{ }": "line 2: `with`",
		"{ pkgs ? null }: { }":          "default value",
		"{ a = 1; } // { b = 2; }":      "`//` stands after",
		"{\n  ${x}.y = 1;\n}":           "line 2: the name of a setting is computed",
		"{ \"a${x}\" = 1; }":            "computed",
		"map (x: x) [ ]":                "`map` stands before",
		"rec { a = 1; }":                "`rec` stands before",
	} {
		_, err := ReadFile(src)
		var u *Unreadable
		if !errors.As(err, &u) || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %s", src, err, want)
		}
	}
	for _, src := range []string{"", "{", "{ a", "{ a = ; }", "{ a = 1 }", "}", "{ inherit", "{ inherit (a", "a@", "{ a.", "let", "let a = 1; in", "{ a = [ 1; }", "{ a = {; }", "{ . }", "{ = 1; }",
		"[ rec ]", "{ a = lib.mkForce; }", "{ a = -; }"} {
		ReadFile(src) // must not crash
		ReadSet(src, 1)
		ReadList(src, 1)
	}
}

func FuzzRead(f *testing.F) {
	for _, s := range []string{"{ a.b = { c = [ 1 (x y) ]; }; }", "{ lib, ... }: let a = 1; in { inherit (lib) x; b = lib.mkForce { }; }", "{ a = ''\n  x ${y}\n''; # z\n}", "with a; [ b c.d ]"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		if x, err := ReadFile(s); err == nil {
			for _, a := range x.Set {
				ToJSON(a.Value)
				Same(a.Value, true)
			}
		}
		ReadList(s, 1)
		Differs(s, "{ }")
	})
}

func TestSame(t *testing.T) {
	read := func(s string) string {
		set, _, err := ReadSet("{ x = "+s+"; }", 1)
		if err != nil {
			t.Fatalf("%s: %v", s, err)
		}
		return Same(set[0].Value, false)
	}
	for _, x := range [][2]string{
		{`"a\nb\n"`, "''\n    a\n    b\n  ''"},
		{"[ { a.b = 1; c = 2; } ]", "[\n {\n c = 2; a = { b = 1; }; } ]"},
		{"f  x # hi\n y", "f x y"},
		{"f \"a${b}\\n\"", "f ''\n  a${ b }\n''"},
		{"(a b)", "a b"},
		{"1.50", "1.5"},
	} {
		if a, b := read(x[0]), read(x[1]); a != b {
			t.Errorf("%s and %s differ: %s, %s", x[0], x[1], a, b)
		}
	}
	for _, x := range [][2]string{{`"a"`, "a"}, {"f x", "f y"}, {`"1"`, "1"}, {"f ''\n  a\n   b\n''", "f ''\n  a\n  b\n''"}} {
		if read(x[0]) == read(x[1]) {
			t.Errorf("%s and %s are the same", x[0], x[1])
		}
	}
}

// TestStringsLikeNix compares the reading of strings with Nix itself.
func TestStringsLikeNix(t *testing.T) {
	bin, err := exec.LookPath("nix-instantiate")
	if err != nil {
		t.Skip("Nix is not installed")
	}
	for _, s := range []string{
		`"a\tb\\c\"d\${e}$f$$"`, `"$${x}"`, "''x''", "''\n  a\n\n    b\n  c''", "''\n    a\n   \n  ''", "''  a\n    b\n''", "''a\n  b''",
		"''\n  ''$x '''y''' ''\\t $${z}\n''", "''\n   ''\\  a\n     b\n''", "''\n''", "''   ''", "''\n\ta\n  b\n''", `""`, "''\n  a\n    ''",
	} {
		out, err := exec.Command(bin, "--eval", "--strict", "--json", "-E", s).Output()
		if err != nil {
			t.Fatalf("%s: %v", s, err)
		}
		var want string
		if err := json.Unmarshal(out, &want); err != nil {
			t.Fatal(err)
		}
		toks, err := Lex(s)
		if err != nil || len(toks) != 1 {
			t.Fatalf("%s: %v %v", s, toks, err)
		}
		if got, ok := literal(toks[0]); !ok || got != want {
			t.Errorf("%q: got %q, Nix says %q", s, got, want)
		}
	}
}
