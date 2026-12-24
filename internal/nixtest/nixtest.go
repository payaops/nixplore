// Package nixtest evaluates generated flakes with a real Nix. The tests that
// use it need network access and take a while, so they only run when
// NIXPLORE_NIX_TESTS is set.
package nixtest

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// File is a file to write into the flake under test.
type File struct{ Path, Content string }

// Require skips the test unless integration tests are enabled.
func Require(t *testing.T) {
	t.Helper()
	if os.Getenv("NIXPLORE_NIX_TESTS") == "" {
		t.Skip("set NIXPLORE_NIX_TESTS=1 to evaluate with Nix")
	}
	if _, err := exec.LookPath("nix"); err != nil {
		t.Skip("nix is not installed")
	}
}

// Write stores files below a temporary directory and returns it.
func Write(t *testing.T, files []File) string {
	t.Helper()
	dir := t.TempDir()
	for _, f := range files {
		p := filepath.Join(dir, f.Path)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(f.Content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// Run executes nix with flakes enabled and returns stdout and stderr.
func Run(t *testing.T, args ...string) (string, string, error) {
	t.Helper()
	return RunFor(t, 10*time.Minute, args...)
}

// RunFor is Run for commands that build something.
func RunFor(t *testing.T, limit time.Duration, args ...string) (string, string, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	defer cancel()
	cmd := exec.CommandContext(ctx, "nix", append([]string{
		"--extra-experimental-features", "nix-command flakes",
		"--option", "accept-flake-config", "false",
		"--option", "warn-dirty", "false"}, args...)...)
	var out, errs bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errs
	err := cmd.Run()
	return strings.TrimSpace(out.String()), strings.TrimSpace(errs.String()), err
}

// Eval evaluates attr of the flake in dir to a string.
func Eval(t *testing.T, dir, attr string) (string, string) {
	t.Helper()
	out, errs, err := Run(t, "eval", "--read-only", "--raw", "path:"+dir+"#"+attr)
	if err != nil && strings.Contains(errs, ".drv' is not valid") { // something has to be built during evaluation
		out, errs, err = Run(t, "eval", "--raw", "path:"+dir+"#"+attr)
	}
	if err != nil {
		if i := strings.LastIndex(errs, "error: "); i >= 0 {
			errs = errs[i:] // skip the stack trace
		}
		t.Errorf("%s does not evaluate:\n%.1500s", attr, errs)
	}
	return out, errs
}

// Warnings lists what Nix warned about, except for conditions that every
// generated system has before it is installed.
func Warnings(stderr string) []string {
	var out []string
	for _, line := range strings.Split(stderr, "\n") {
		if strings.Contains(line, "warning:") && !strings.Contains(line, "still the placeholder") &&
			!strings.Contains(line, "is busy") && !strings.Contains(line, "Git tree") {
			out = append(out, line)
		}
	}
	return out
}

// Lock writes flake.lock.
func Lock(t *testing.T, dir string) {
	t.Helper()
	if _, errs, err := Run(t, "flake", "lock", "path:"+dir); err != nil {
		t.Fatalf("nix flake lock: %v\n%s", err, tail(errs, 3000))
	}
}

func tail(s string, n int) string {
	if len(s) > n {
		return "…" + s[len(s)-n:]
	}
	return s
}
