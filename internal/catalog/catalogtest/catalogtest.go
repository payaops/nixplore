// Package catalogtest provides an offline catalog for tests: the real option
// paths and types of every module system, and the most popular packages.
// Refresh it with: go run internal/catalog/catalogtest/update.go <catalog.db>
package catalogtest

import (
	"bytes"
	"context"
	"embed"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/andybalholm/brotli"

	"nixplore/internal/catalog"
)

//go:embed testdata/*.br
var data embed.FS

func read(name string) ([]byte, error) {
	b, err := data.ReadFile("testdata/" + name + ".json.br")
	if err != nil {
		return nil, err
	}
	return io.ReadAll(brotli.NewReader(bytes.NewReader(b)))
}

// template is the filled database, built once per test binary.
var template = sync.OnceValues(func() ([]byte, error) {
	dir, err := os.MkdirTemp("", "nixplore-catalog")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "catalog.db")
	if err := fill(path); err != nil {
		return nil, err
	}
	return os.ReadFile(path)
})

func fill(path string) error {
	c, err := catalog.Open(path)
	if err != nil {
		return err
	}
	defer c.Close()
	ctx := context.Background()
	b, err := read("packages")
	if err != nil {
		return err
	}
	if _, err := c.LoadPackages(ctx, "26.11", "test", bytes.NewReader(b)); err != nil {
		return err
	}
	for _, s := range catalog.OptionSources {
		if b, err = read(s); err != nil {
			return err
		}
		if _, err := c.LoadOptions(ctx, s, "26.11", "test", b); err != nil {
			return err
		}
	}
	var hw []string
	if b, err = read("hardware"); err != nil {
		return err
	}
	if err := json.Unmarshal(b, &hw); err != nil {
		return err
	}
	return c.LoadHardware(ctx, hw)
}

// Write puts a copy of the filled catalog into a file.
func Write(t testing.TB, path string) {
	t.Helper()
	db, err := template()
	if err == nil {
		err = os.WriteFile(path, db, 0o644)
	}
	if err != nil {
		t.Fatal(err)
	}
}

// Open returns a private copy of the filled catalog.
func Open(t testing.TB) *catalog.Catalog {
	t.Helper()
	path := filepath.Join(t.TempDir(), "catalog.db")
	Write(t, path)
	c, err := catalog.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	c.Mirror = "http://127.0.0.1:1" // tests must not reach the network
	return c
}
