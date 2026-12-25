package repo

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"nixplore/internal/gen"
)

func TestParseHub(t *testing.T) {
	id := strings.Repeat("0a", 20)
	for ref, want := range map[string]Hub{
		"github:NixOS/nixpkgs":                       {"NixOS", "nixpkgs", "", ""},
		"github:NixOS/nixpkgs/nixos-26.11":           {"NixOS", "nixpkgs", "nixos-26.11", ""},
		"github:a/b/release/1.0?dir=x/y":             {"a", "b", "release/1.0", "x/y"},
		"github:a/b.nix?ref=main&dir=a%20b":          {"a", "b.nix", "main", "a b"},
		"github:a/b/refs/tags/v1":                    {"a", "b", "refs/tags/v1", ""},
		"github:a/b/" + id:                           {},
		"github:a/b?rev=" + id:                       {},
		"github:a/b?host=git.example.org":            {},
		"github:a/b/main?ref=other":                  {},
		"github:a/b/--upload-pack=x":                 {},
		"github:a/b/x..y":                            {},
		"github:a/b/x y":                             {},
		"github:a/../b":                              {},
		"github:a/..":                                {},
		"github:-a/b":                                {},
		"github:a":                                   {},
		"gitlab:a/b":                                 {},
		"git+https://github.com/a/b":                 {},
		"nixpkgs":                                    {},
		"github:a/b/main?dir=%zz":                    {},
		"github:a/b\"; x = \"c":                      {},
		"github:a/b?dir=sub&narHash=sha256-AAAAAAAA": {},
	} {
		if got, ok := ParseHub(ref); got != want || ok != (want != Hub{}) {
			t.Errorf("%s: %+v %v", ref, got, ok)
		}
	}
	if at := (Hub{"a", "b", "main", `x "${y}/z`}).at(id); at != "github:a/b/"+id+"?dir=x%20%22$%7By%7D/z" {
		t.Error(at)
	}
	if !(Hub{"NixOS", "nixpkgs", "x", ""}).Same(Hub{"nixos", "Nixpkgs", "x", ""}) || (Hub{"a", "b", "x", ""}).Same(Hub{"a", "b", "X", ""}) {
		t.Error("only the case of names does not matter")
	}
}

// hub makes a folder with the repository acme/tool and returns its commits.
func hub(t *testing.T) (base string, r *Repo, ids []string) {
	t.Helper()
	ctx := context.Background()
	base = t.TempDir()
	r, err := Open(ctx, filepath.Join(base, "acme", "tool"))
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"a", "b", "c"} {
		id, err := r.Commit(ctx, Commit{Tree: gen.Tree{{Path: name, Content: name}, {Path: "ü/x", Content: "x"}}, Message: name, Author: Person{"A", "a@example.org"}, When: when})
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	for _, args := range [][]string{
		{"branch", "release/1", ids[0]}, {"branch", "other/release/1", ids[1]}, {"tag", "v1", ids[0]},
		{"-c", "user.name=a", "-c", "user.email=a", "tag", "-a", "-m", "x", "v2", ids[1]}, {"branch", "both", ids[0]}, {"tag", "both", ids[1]},
	} {
		git(t, append([]string{"--git-dir=" + r.Dir}, args...)...)
	}
	return base, r, ids
}

func TestPins(t *testing.T) {
	ctx := context.Background()
	base, r, ids := hub(t)
	p := &Pins{GitHub: base}
	for ref, want := range map[string]string{
		"github:acme/tool": ids[2], "github:acme/tool/main?dir=x": ids[2] + "?dir=x", "github:acme/tool/HEAD": ids[2],
		"github:acme/tool/release/1": ids[0], "github:acme/tool/v1": ids[0], "github:acme/tool?ref=v2": ids[1],
		"github:acme/tool/refs/tags/v2": ids[1], "github:acme/tool/refs/heads/main": ids[2],
		"github:acme/tool/both": "", "github:acme/tool/missing": "", "github:acme/tool/" + ids[0][:10]: "", "github:acme/none": "", "gitlab:acme/tool": "",
	} {
		if want != "" {
			want = "github:acme/tool/" + want
		}
		if got := p.Pin(ctx, ref); got != want {
			t.Errorf("%s: %q instead of %q", ref, got, want)
		}
	}
	if got := p.All(ctx, map[string]string{"x": "github:acme/tool/v1", "y": "path:/tmp"}); len(got) != 1 || got["x"] != "github:acme/tool/"+ids[0] {
		t.Errorf("%q", got)
	}

	// An answer is kept for a while, a failure is not.
	git(t, "--git-dir="+r.Dir, "branch", "-f", "main", ids[0])
	git(t, "--git-dir="+r.Dir, "branch", "missing", ids[0])
	if got := p.Pin(ctx, "github:ACME/tool/main"); got != "github:ACME/tool/"+ids[2] {
		t.Errorf("asked again: %s", got)
	}
	if got := p.Pin(ctx, "github:acme/tool/missing"); got != "github:acme/tool/"+ids[0] {
		t.Errorf("remembers a failure: %q", got)
	}
	p.mu.Lock()
	for _, a := range p.asked {
		a.until = time.Now().Add(-time.Second)
	}
	p.mu.Unlock()
	if got := p.Pin(ctx, "github:acme/tool/main"); got != "github:acme/tool/"+ids[0] || len(p.asked) != 1 {
		t.Errorf("old answer %s, %d", got, len(p.asked))
	}
}

// TestPinsTogether makes sure that many jobs ask only once, and that one that
// was stopped does not spoil the answer for the others.
func TestPinsTogether(t *testing.T) {
	base, _, ids := hub(t)
	// Every call of git leaves a line.
	real, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte("#!/bin/sh\necho x >>"+bin+"/calls\nsleep 0.2\nexec "+real+` "$@"`+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	p := &Pins{GitHub: base}
	stopped, stop := context.WithCancel(context.Background())
	first := make(chan string)
	go func() { first <- p.Pin(stopped, "github:acme/tool/main") }()
	time.Sleep(50 * time.Millisecond)
	stop()
	if got := <-first; got != "" {
		t.Errorf("stopped: %s", got)
	}
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() {
			if got := p.Pin(context.Background(), "github:acme/tool/main"); got != "github:acme/tool/"+ids[2] {
				t.Errorf("%q", got)
			}
		})
	}
	wg.Wait()
	if calls, _ := os.ReadFile(filepath.Join(bin, "calls")); string(calls) != "x\n" {
		t.Errorf("%d calls", strings.Count(string(calls), "x"))
	}
}

func TestLookAt(t *testing.T) {
	ctx := context.Background()
	base, _, ids := hub(t)
	for ref, want := range map[string]int{"": 2, "v1": 0, "v2": 1, "release/1": 0} {
		l, err := LookAt(ctx, base, "acme", "tool", ref)
		if err != nil {
			t.Errorf("%s: %v", ref, err)
			continue
		}
		if l.Commit != ids[want] || !l.Date.Equal(when) || !slices.Equal(l.Files, []string{string(rune('a' + want)), "ü"}) {
			t.Errorf("%s: %+v", ref, l)
		}
	}
	for _, ref := range []string{"missing", "--help", "a..b"} {
		if _, err := LookAt(ctx, base, "acme", "tool", ref); err == nil {
			t.Errorf("%s exists", ref)
		}
	}
	tags, err := HubTags(ctx, base, "acme", "tool")
	if slices.Sort(tags); err != nil || !slices.Equal(tags, []string{"both", "v1", "v2"}) {
		t.Errorf("%q %v", tags, err)
	}
	if _, err := HubTags(ctx, base, "acme", "none"); err == nil {
		t.Error("no error")
	}
}
