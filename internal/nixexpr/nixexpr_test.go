package nixexpr

import (
	"encoding/json"
	"math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestQuoteAndIndent(t *testing.T) {
	cases := []struct{ in, want string }{
		{"plain", `"plain"`},
		{`a "b" \ ${c}`, `"a \"b\" \\ \${c}"`},
		{"one\ntwo\n", "''\n  one\n  two\n''"},
		{"one\ntwo", "''\n  one\n  two''"},
		{"x = ${y};\nz = '';\n", "''\n  x = ''${y};\n  z = ''';\n''"},
		{"  all\n  indented\n", `"  all\n  indented\n"`},
		{"tricky'${x}\nb\n", `"tricky'\${x}\nb\n"`},
		{"ends with'\nquote'", `"ends with'\nquote'"`},
	}
	for _, c := range cases {
		if got := Inline(Str(c.in)); got != c.want {
			t.Errorf("Str(%q)\n got %s\nwant %s", c.in, got, c.want)
		}
	}
}

func TestSplitPath(t *testing.T) {
	got, err := SplitPath(`services.nginx.virtualHosts."example.org".locations."/".proxyPass`)
	want := []string{"services", "nginx", "virtualHosts", "example.org", "locations", "/", "proxyPass"}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("got %q, %v", got, err)
	}
	if s := AttrPath(got); s != `services.nginx.virtualHosts."example.org".locations."/".proxyPass` {
		t.Fatalf("round trip gave %s", s)
	}
	for _, bad := range []string{"", ".", "a..b", "a.", `a."b`, `a."b"c`, "a b", "a = 1; b", `a."${x}"`, "a;b"} {
		if p, err := SplitPath(bad); err == nil {
			t.Errorf("SplitPath(%q) = %q, want an error", bad, p)
		}
	}
}

func TestCheckExpr(t *testing.T) {
	for _, ok := range []string{
		"pkgs.hello", "with pkgs; [ git ]", "let a = 1; in a", "{ a = 1; b.c = 2; }", "x: x + 1",
		"{ pkgs, ... }@args: pkgs", `"a ${toString (1 + 2)} b"`, "''\n  a ${b} ''${c}\n''", "assert true; 1",
		"if a == b then 1 else 2", "/* note */ 1", "# note\n1", "<nixpkgs>", "./a/b.nix", "a.b or c", "[ (f x) ]",
		"let f = { a ? 1 }: a; in with x; f { a = 2; }", "https://example.org/x?y=z",
		"x: with let a = 1; b = 2; in { inherit a; }; { inherit (x) c; d = assert a; -a; ${a} = !a; }", "let in 1", "let { body = 1; }",
		"assert let a = 1; in a == 1; 2", "with let a = with b; c; in a; d", "(let { a = 1; body = a; })", "let a = let { body = 1; }; in a",
		"{ a ? 1, b ? let c = 1; in c, ... }: a", "{ a = /* one */ 1; # two\n }", "[ (a: -1) ]", "let inherit (a) b; in b", "{ a = b.c or d; inherit; }",
	} {
		if err := CheckExpr(ok); err != nil {
			t.Errorf("CheckExpr(%q): %v", ok, err)
		}
		if err := Incomplete(ok); err != nil {
			t.Errorf("Incomplete(%q): %v", ok, err)
		}
	}
	for _, bad := range []string{
		"", "   ", "# only a comment", "1; evil = 2", "1; }", "a = 1", "(1", "1)", "[ 1", `"open`, "''open", "let a = 1;",
		"in x", "1 # swallow", `"${"`, "{ a = 1; ] }", "with a; b; c",
		"let { body = 1; }; evil = 2", "let { body = 1; } in 1; evil", "with let a = 1; in a; b; evil", "with let a = 1; in a; b; evil = 2",
		"let a = with b in c; evil", "let", "with let a = 1; a; b",
	} {
		if err := CheckExpr(bad); err == nil {
			t.Errorf("CheckExpr(%q) passed", bad)
		}
	}
	if err := CheckFile("{ }\n# the end\n"); err != nil {
		t.Error(err)
	}
	for _, bad := range []string{"", "# only a comment", "{ a = 1;", "{ }\n}"} {
		if err := CheckFile(bad); err == nil {
			t.Errorf("CheckFile(%q) passed", bad)
		}
	}
}

// Code that is only incomplete passes CheckExpr, so that flakes with it open.
func TestIncomplete(t *testing.T) {
	for _, bad := range []string{
		"{ a = ; }", "{ a = 1 }", "{ a = 1 b = 2; }", "{ a = 1; b 2; }", "let a = 1 in a", "1 +", "[ (a ++ ) ]", "if a then else 1", "{ a = with b }", "x:", "{ inherit a }", "let a = 1; b", "(let a = 1; a)",
	} {
		if err := Incomplete(bad); err == nil {
			t.Errorf("Incomplete(%q) passed", bad)
		}
		if err := CheckFile(bad); err == nil {
			t.Errorf("CheckFile(%q) passed", bad)
		}
	}
	for _, old := range []string{"{ a = ; }", "{ a = 1 b = 2; }"} {
		if err := CheckExpr(old); err != nil {
			t.Errorf("CheckExpr(%q): %v", old, err)
		}
	}
	if err := IncompleteJSON([]byte(`{"a":[1,{"$nix":"{ b = ; }"}]}`)); err == nil {
		t.Error("code inside of a value is not checked")
	}
}

func TestFreeNames(t *testing.T) {
	src := `{ config.x = 1; environment.pkgs = 2; a = config.y; b = "${lib.foo}"; c = x.inputs; }`
	got := FreeNames(src, "config", "lib", "pkgs", "inputs")
	if want := map[string]bool{"config": true, "lib": true}; !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	if got := FreeNames("{ config.x = 1; }", "config"); len(got) != 0 {
		t.Fatalf("assignment counted as a use: %v", got)
	}
}

func TestMerge(t *testing.T) {
	leaf := func(p string, v Expr) Leaf {
		path, err := SplitPath(p)
		if err != nil {
			t.Fatal(err)
		}
		return Leaf{Path: path, Value: v}
	}
	set, rest := Merge([]Leaf{
		leaf("networking.hostName", Str("box")),
		leaf("services.nginx.enable", Bool(true)),
		leaf(`services.nginx.virtualHosts."a.org".root`, Str("/srv")),
		leaf("services.openssh.enable", Bool(true)),
		leaf("services.openssh", Raw("foo")),
		leaf("services.nginx.enable.x", Int(1)),
	})
	want := `{
  networking.hostName = "box";

  services = {
    nginx = {
      enable = true;
      virtualHosts."a.org".root = "/srv";
    };

    openssh.enable = true;
  };
}
`
	if got := Print(set); got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
	if len(rest) != 2 {
		t.Errorf("want 2 clashing leaves, got %v", rest)
	}
}

func TestFromValueRejectsBadCode(t *testing.T) {
	if _, err := ParseJSON([]byte(`{"a": {"$nix": "1; b = 2"}}`)); err == nil {
		t.Fatal("code that escapes its binding was accepted")
	}
	if _, err := ParseJSON([]byte(`{"$nix": "1", "x": 2}`)); err == nil {
		t.Fatal("mixed $nix object was accepted")
	}
}

// sample covers every construct the generator emits.
func sample() Expr {
	return Lambda{Args: []string{"config", "lib", "pkgs"}, Ellipsis: true, Body: Let{
		Bindings: []Binding{Bind(Raw("config.services.demo"), "cfg")},
		Body: Set(
			Bind(List{Path("./disko.nix")}, "imports"),
			Bind(List{Int(22), Int(80)}, "networking", "firewall", "allowedTCPPorts"),
			Bind(With{"pkgs", List{Raw("git"), Raw("vim")}}, "environment", "systemPackages"),
			Bind(With{"pkgs", List{Raw("git")}}, "one"),
			Bind(Call{"lib.mkForce", []Expr{Set(Bind(Int(1), "a"), Bind(Int(2), "b"))}}, "forced"),
			Bind(Call{"lib.mkForce", []Expr{List{Str("a"), Str("b")}}}, "forcedList"),
			Bind(Call{"lib.mkIf", []Expr{Raw("cfg.enable"), Set(Bind(Int(1), "a"))}}, "conditional"),
			Bind(Call{"lib.mkIf", []Expr{Raw("cfg.enable && true"), Set(Bind(Int(1), "a"))}}, "parens"),
			Bind(List{Set(Bind(Int(1), "x"))}, "small"),
			Bind(List{Set(Bind(Int(1), "x"), Bind(Int(2), "y")), Set(Bind(List{Int(1), Int(2)}, "x"))}, "sets"),
			Bind(List{List{Int(1), Int(2)}, List{Int(3)}}, "nested"),
			Bind(List{Call{"pkgs.callPackage", []Expr{Path("./x.nix"), Attrs{}}}, Raw("pkgs.hello // { }")}, "calls"),
			Bind(List{Call{"pkgs.writeShellScriptBin", []Expr{Str("hi"), Str("echo hi\necho ho\n")}}}, "script"),
			Bind(Str("echo ${HOME}\n\necho 'x'\n"), "text"),
			Bind(Str(strings.Repeat("long ", 30)), "long"),
			Bind(List{Str(strings.Repeat("x", 100))}, "longList"),
			Bind(Set(Inherit("inputs")), "specialArgs"),
			Bind(Attrs{}, "empty"), Bind(List{}, "emptyList"), Bind(Null{}, "nothing"),
			Bind(Float(1.5), "float"), Bind(Int(-3), "negative"), Bind(List{Int(-3)}, "negativeList"),
			Bind(Raw("{\n      deep = {\n        x = 1;\n      };\n    }"), "raw"),
			Bind(Call{"forAllSystems", []Expr{Lambda{Arg: "system", Body: Set(
				Bind(Call{"import", []Expr{Path("./s.nix"), Set(Bind(Raw("pkgsFor.${system}"), "pkgs"))}}, "default"))}}}, "shells"),
			Bind(Call{"lib.recursiveUpdate", []Expr{
				Call{"forAllSystems", []Expr{Lambda{Arg: "system", Body: Set(Bind(Int(1), "a"))}}},
				Set(Bind(Int(1), "a"), Bind(Int(2), "b")),
			}}, "stacked"),
			Bind(Call{"forAllSystems", []Expr{Lambda{Arg: "system", Body: Let{
				Bindings: []Binding{Bind(Raw("pkgsFor.${system}"), "pkgs")},
				Body:     Set(Bind(Raw("pkgs.hello"), "hello")),
			}}}}, "packages"),
			Bind(Call{"forAllSystems", []Expr{Lambda{Arg: "system", Body: Call{"import", []Expr{Raw("nixpkgs"),
				Set(Inherit("system"), Bind(Bool(true), "config", "allowUnfree"))}}}}}, "pkgsFor"),
			Binding{Path: []string{"commented"}, Value: Bool(true), Comment: "Why this is here.\n\nMore.", Gap: true},
		),
	}}
}

func TestPrintedCodeIsFormatted(t *testing.T) {
	nixfmt := tool(t, "nixfmt")
	f := filepath.Join(t.TempDir(), "x.nix")
	src := Print(sample())
	if err := os.WriteFile(f, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command(nixfmt, f).CombinedOutput(); err != nil {
		t.Fatalf("nixfmt: %v\n%s\n%s", err, out, src)
	}
	formatted, _ := os.ReadFile(f)
	if string(formatted) != src {
		t.Errorf("nixfmt disagrees\n--- printed\n%s\n--- nixfmt\n%s", src, formatted)
	}
}

// TestStringsSurviveEvaluation has Nix read back randomly generated strings.
func TestStringsSurviveEvaluation(t *testing.T) {
	nix := tool(t, "nix-instantiate")
	r := rand.New(rand.NewSource(1))
	alphabet := []string{"a", " ", "  ", "\n", "\n", "'", "''", "$", "${", "}", "{", `\`, `"`, "\t", "é", "#", ";", "/*", "\r"}
	want := make([]string, 3000)
	exprs := make(List, len(want))
	for i := range want {
		var b strings.Builder
		for n := r.Intn(14); n > 0; n-- {
			b.WriteString(alphabet[r.Intn(len(alphabet))])
		}
		want[i], exprs[i] = b.String(), Str(b.String())
	}
	f := filepath.Join(t.TempDir(), "s.nix")
	if err := os.WriteFile(f, []byte(Print(exprs)), 0o644); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command(nix, "--eval", "--strict", "--json", f).Output()
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatal(err)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("%q came back as %q via %s", want[i], got[i], Inline(Str(want[i])))
		}
	}
}

func tool(t *testing.T, name string) string {
	t.Helper()
	p, err := exec.LookPath(name)
	if err != nil {
		t.Skipf("%s not installed", name)
	}
	return p
}

func TestVariables(t *testing.T) {
	for src, want := range map[string]string{
		`lib.optionals stdenv.hostPlatform.isLinux [ alsa-lib ]`: "lib stdenv alsa-lib",
		`"${openssl.dev}/include"`:                               "openssl",
		`let x = curl; in [ x zlib ]`:                            "curl zlib",
		`{ a = 1; b = a; }`:                                      "a",
		`x: x + y`:                                               "y",
		`{ a, b ? 1, ... }: a b d`:                               "d",
		`{ inherit (lib) id; inherit zlib; }`:                    "lib zlib",
		`if true then null else builtins.toString 1`:             "",
	} {
		if got := strings.Join(Variables(src), " "); got != want {
			t.Errorf("Variables(%s) = %q, want %q", src, got, want)
		}
	}
}
