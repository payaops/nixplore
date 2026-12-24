//go:build ignore

// Command update rebuilds the test fixtures from a synchronised catalog.
package main

import (
	"database/sql"
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"strings"

	"github.com/andybalholm/brotli"
	_ "modernc.org/sqlite"
)

func main() {
	if len(os.Args) != 2 {
		log.Fatal("usage: update <catalog.db>")
	}
	db, err := sql.Open("sqlite", "file:"+os.Args[1]+"?mode=ro")
	check(err)
	const release = "26.11"
	used := mentioned("internal/wizard")

	pkgs := map[string]any{}
	rows, err := db.Query(`SELECT attr, name, version, program, description, free, platforms, info, weight >= 120 FROM packages
		WHERE release = ? ORDER BY attr`, release)
	check(err)
	for rows.Next() {
		var attr, name, version, program, description string
		var free, popular bool
		var mask int
		var info []byte
		check(rows.Scan(&attr, &name, &version, &program, &description, &free, &mask, &info, &popular))
		if !popular && !used[attr] {
			continue
		}
		var more struct {
			Position string `json:"position"`
			Homepage string `json:"homepage"`
		}
		check(json.Unmarshal(info, &more))
		var platforms []string
		for i, s := range []string{"x86_64-linux", "aarch64-linux", "aarch64-darwin"} {
			if mask&(1<<i) != 0 {
				platforms = append(platforms, s)
			}
		}
		meta := map[string]any{"description": description, "platforms": platforms, "unfree": !free, "position": more.Position, "homepage": more.Homepage}
		if program != "" {
			meta["mainProgram"] = program
		}
		pkgs[attr] = map[string]any{"pname": name, "version": version, "meta": meta}
	}
	check(rows.Err())
	write("packages", map[string]any{"version": 2, "packages": pkgs})

	for _, source := range []string{"nixos", "home", "darwin", "system-manager"} {
		opts := map[string]any{}
		rows, err := db.Query("SELECT path, type, declared FROM options WHERE source = ? AND release = ?", source, release)
		check(err)
		for rows.Next() {
			var path, typ, declared string
			check(rows.Scan(&path, &typ, &declared))
			first, _, _ := strings.Cut(declared, "\n")
			opts[path] = map[string]any{"type": typ, "declarations": []string{first}}
		}
		check(rows.Err())
		write(source, opts)
	}

	var hardware []string
	rows, err = db.Query("SELECT attr FROM hardware ORDER BY attr")
	check(err)
	for rows.Next() {
		var a string
		check(rows.Scan(&a))
		hardware = append(hardware, a)
	}
	write("hardware", hardware)
}

// mentioned collects every word in the sources of a package, so that the
// catalog has the nixpkgs packages it refers to.
func mentioned(dir string) map[string]bool {
	words := map[string]bool{}
	files, err := filepath.Glob(dir + "/*.go")
	check(err)
	for _, f := range files {
		data, err := os.ReadFile(f)
		check(err)
		for _, w := range strings.FieldsFunc(string(data), func(r rune) bool { return strings.ContainsRune(" \t\n\"`',;(){}[]", r) }) {
			words[strings.TrimPrefix(w, "pkgs.")] = true
		}
	}
	return words
}

func write(name string, v any) {
	f, err := os.Create(filepath.Join("internal/catalog/catalogtest/testdata", name+".json.br"))
	check(err)
	w := brotli.NewWriterLevel(f, brotli.BestCompression)
	check(json.NewEncoder(w).Encode(v))
	check(w.Close())
	check(f.Close())
}

func check(err error) {
	if err != nil {
		log.Fatal(err)
	}
}
