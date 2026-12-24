package nix

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestExplainReal provokes errors and checks that they are recognised.
func TestExplainReal(t *testing.T) {
	if os.Getenv("NIXPLORE_NIX_TESTS") == "" {
		t.Skip("set NIXPLORE_NIX_TESTS=1 to run Nix")
	}
	n := Find()
	system := func(module string) string {
		return `(nixpkgs.lib.nixosSystem { system = "x86_64-linux"; modules = [ { boot.isContainer = true; system.stateVersion = "26.11"; } ./host.nix ]; }).config.system.build.toplevel` + "\n" + module
	}
	for name, c := range map[string]struct {
		expr, code, subject string
		build               bool
	}{
		"unfree":     {expr: `pkgs.vivaldi`, code: "unfree"},
		"insecure":   {expr: `(pkgs.hello.overrideAttrs { meta.knownVulnerabilities = [ "CVE-2026-0001" ]; })`, code: "insecure"},
		"broken":     {expr: `(pkgs.hello.overrideAttrs { meta.broken = true; })`, code: "broken"},
		"platform":   {expr: `(import nixpkgs { system = "aarch64-darwin"; }).hello.overrideAttrs { x = 1; }`, code: "platform", build: true},
		"unsupp":     {expr: `(import nixpkgs { system = "aarch64-darwin"; }).systemd`, code: "unsupported-system"},
		"missing":    {expr: system(`{ services.nginxx.enable = true; }`), code: "option-missing", subject: "services.nginxx"},
		"conflict":   {expr: system(`{ imports = [ { networking.hostName = "a"; } ]; networking.hostName = "b"; }`), code: "option-conflict", subject: "networking.hostName"},
		"type":       {expr: system(`{ networking.hostName = 1; }`), code: "option-type", subject: "networking.hostName"},
		"assertion":  {expr: system(`{ services.pulseaudio.enable = true; services.pipewire = { enable = true; pulse.enable = true; }; }`), code: "assertion"},
		"required":   {expr: system(`{ services.borgbackup.jobs.a = { paths = "/x"; encryption.mode = "none"; }; }`), code: "option-required", subject: "services.borgbackup.jobs.a.repo"},
		"undefined":  {expr: system(`{ environment.systemPackages = [ helloo ]; }`), code: "undefined", subject: "helloo"},
		"attribute":  {expr: system(`{ pkgs, ... }: { environment.systemPackages = [ pkgs.helloo ]; }`), code: "attribute-missing", subject: "helloo"},
		"syntax":     {expr: system(`{ a = 1 }`), code: "syntax"},
		"recursion":  {expr: system(`{ config, ... }: { imports = if config.services.nginx.enable then [ ] else [ ]; }`), code: "recursion"},
		"hash":       {expr: `pkgs.runCommand "x" { outputHash = "sha256-AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA="; outputHashMode = "flat"; } "echo hi > $out"`, code: "hash-mismatch", build: true},
		"build":      {expr: `pkgs.runCommand "x" { } "echo the reason; exit 3"`, code: "build", build: true},
		"program":    {expr: `pkgs.runCommand "x" { } "echo 'The archive has no program called ripgrep, only: rg ' >&2; exit 1"`, code: "program-missing", build: true},
		"not-found":  {expr: `builtins.readFile (builtins.fetchurl { url = "https://github.com/NixOS/nixpkgs/archive/refs/tags/does-not-exist.tar.gz"; sha256 = "sha256-AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA="; })`, code: "not-found"},
		"collision":  {expr: `pkgs.buildEnv { name = "x"; paths = [ (pkgs.writeTextDir "a" "1") (pkgs.writeTextDir "a" "2") ]; }`, code: "collision", build: true},
		"no-network": {expr: `builtins.readFile (builtins.fetchurl { url = "https://nixplore.invalid/x"; sha256 = "sha256-AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA="; })`, code: "network"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			expr, module, _ := strings.Cut(c.expr, "\n")
			write := func(file, content string) { os.WriteFile(filepath.Join(dir, file), []byte(content), 0o644) }
			write("host.nix", module)
			os.MkdirAll(filepath.Join(dir, "hosts/x"), 0o755)
			write("hosts/x/default.nix", module)
			write("flake.nix", `{
  inputs.nixpkgs.url = "github:NixOS/nixpkgs/nixos-26.11";
  outputs = { nixpkgs, ... }: let pkgs = nixpkgs.legacyPackages.x86_64-linux; in { x = `+strings.ReplaceAll(expr, "./host.nix", "./hosts/x")+`; };
}`)
			if err := n.Lock(context.Background(), dir, nil, nil); err != nil {
				t.Fatal(err)
			}
			var err error
			if c.build {
				_, err = n.Build(context.Background(), dir, []string{"x"}, nil)
			} else {
				_, err = n.Drv(context.Background(), dir, "x", nil)
			}
			var e *Error
			if !errors.As(err, &e) {
				t.Fatalf("expected an error, got %v", err)
			}
			x := Explain(e.Output)
			if x == nil || x.Code != c.code || c.subject != "" && x.Subject != c.subject {
				t.Fatalf("explained as %+v\n%s", x, e.Output)
			}
			t.Logf("%s | %s | %s %s:%d | %.200s", x.Title, x.Advice, x.Subject, x.File, x.Line, x.Detail)
		})
	}
}

func TestMessage(t *testing.T) {
	got := Message("warning: x\nerror:\n       … while calling the 'head' builtin\n         at /nix/store/aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa-source/lib/attrsets.nix:1:1:\n\n       error: undefined variable 'x'\n       at /nix/store/aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa-source/hosts/a/default.nix:3:4:\n")
	if want := "undefined variable 'x'\nat hosts/a/default.nix:3:4:"; got != want {
		t.Errorf("got %q", got)
	}
}
