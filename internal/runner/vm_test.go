package runner

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"nixplore/internal/nix"
)

// TestVM uses a real machine. NIXPLORE_BUILD_SOCKET is the socket of its
// service, and the program under test has to be the nixplore in PATH.
func TestVM(t *testing.T) {
	socket := os.Getenv("NIXPLORE_BUILD_SOCKET")
	if socket == "" {
		t.Skip("NIXPLORE_BUILD_SOCKET is not set")
	}
	ctx := context.Background()
	begin := time.Now()
	m, err := (&VM{Socket: socket, Program: os.Getenv("NIXPLORE_BIN")}).Start(ctx, 1, func(l string) { t.Log(l) })
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	t.Logf("ready after %s", time.Since(begin).Round(time.Second))
	dir := filepath.Join(t.TempDir(), "flake it's")
	os.MkdirAll(dir, 0o700)
	os.WriteFile(filepath.Join(dir, "flake.nix"), []byte(`{ outputs = _: { x = 1 + 1; }; }`), 0o600)
	if err := m.Push(ctx, dir); err != nil {
		t.Fatal(err)
	}
	if out, err := m.Nix.Run(ctx, nix.Command{Args: []string{"eval", ".#x"}, Dir: dir}); err != nil || strings.TrimSpace(string(out)) != "2" {
		t.Errorf("%s %v", out, err)
	}
	if v := m.Nix.Platforms(ctx); len(v) == 0 || m.Nix.System(ctx) == "" {
		t.Errorf("%v", v)
	}
	if err := m.Pull(ctx, filepath.Join(dir, "nope")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("%v", err)
	}
	if err := m.Do(ctx, "mkdir -p /root/r/sub && echo hello >/root/r/a && ln -s ../a /root/r/sub/b"); err != nil {
		t.Fatal(err)
	}
	to := filepath.Join(t.TempDir(), "r")
	if err := m.Fetch(ctx, "/root/r", to, 100); err != nil {
		t.Error(err)
	}
	if b, err := os.ReadFile(filepath.Join(to, "sub", "b")); string(b) != "hello\n" {
		t.Errorf("%q %v", b, err)
	}
	if err := m.Fetch(ctx, "/root/r", to+"2", 7); !errors.Is(err, ErrSize) {
		t.Errorf("%v", err)
	}
	// It reaches the website only through its connection.
	for _, address := range []string{"https://website.example", "http://127.0.0.1:7474"} {
		if err := m.Publish(ctx, address, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, r.Host+r.URL.Path) })); err != nil {
			t.Fatal(err)
		}
		out, err := m.Nix.Run(ctx, nix.Command{Args: []string{"eval", "--impure", "--raw", "--expr", `builtins.readFile (builtins.fetchurl "` + address + `/a")`}})
		if want := address[strings.Index(address, "//")+2:] + "/a"; err != nil || string(out) != want {
			t.Errorf("%s: %q %v", address, out, err)
		}
	}
	// It has the internet.
	if _, err := m.Nix.Run(ctx, nix.Command{Args: []string{"store", "info", "--store", "https://cache.nixos.org"}}); err != nil {
		t.Error(err)
	}
}
