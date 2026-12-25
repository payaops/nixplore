// Package catalog is the local search index over nixpkgs packages, module
// options, hardware profiles and flakes. It lives in its own SQLite file that
// can be deleted and rebuilt at any time.
package catalog

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	_ "modernc.org/sqlite" // database driver

	"nixplore/internal/known"
	"nixplore/internal/model"
)

// ErrNotFound is returned when a package or option is not in the index.
var ErrNotFound = errors.New("not found")

// Unstable is the release key of rolling channels.
const Unstable = "unstable"

// ReleaseOf maps a channel to the release its index is stored under.
func ReleaseOf(channel string) string {
	if channel == "" {
		channel = known.DefaultChannel()
	}
	if channel == Unstable || known.IsRolling(channel) {
		return Unstable
	}
	return known.Release(channel)
}

// Catalog is an open index.
type Catalog struct {
	db *sql.DB
	// Nix is the nix executable used to build option documentation. Sources
	// that need it are skipped when it is empty.
	Nix string
	// Pin finds the commit of a flake reference without the API of GitHub. It
	// may be nil, and the answer may be empty.
	Pin func(ctx context.Context, ref string) string
	// Mirror overrides https://channels.nixos.org, for tests and air-gapped use.
	Mirror string

	memo memo
}

// memo remembers answers that take long and only change with the content.
type memo struct {
	sync.Mutex
	stamp  string
	values map[string]any
}

// remember returns a remembered answer, or works it out. Callers must not
// change it.
func remember[T any](ctx context.Context, c *Catalog, key string, work func() (T, error)) (T, error) {
	stamp := c.Stamp(ctx)
	c.memo.Lock()
	if c.memo.stamp != stamp || c.memo.values == nil {
		c.memo.stamp, c.memo.values = stamp, map[string]any{}
	}
	v, ok := c.memo.values[key].(T)
	c.memo.Unlock()
	if ok {
		return v, nil
	}
	v, err := work()
	if err == nil && stamp != "" {
		c.memo.Lock()
		if c.memo.stamp == stamp {
			c.memo.values[key] = v
		}
		c.memo.Unlock()
	}
	return v, err
}

const schemaVersion = 5

const schema = `
CREATE TABLE sources(
  id TEXT NOT NULL, release TEXT NOT NULL, revision TEXT NOT NULL DEFAULT '',
  count INTEGER NOT NULL DEFAULT 0, synced INTEGER NOT NULL DEFAULT 0, error TEXT NOT NULL DEFAULT '',
  PRIMARY KEY(id, release));
CREATE TABLE packages(
  id INTEGER PRIMARY KEY, release TEXT NOT NULL, attr TEXT NOT NULL, name TEXT NOT NULL, version TEXT NOT NULL,
  program TEXT NOT NULL, description TEXT NOT NULL, category TEXT NOT NULL, collection TEXT NOT NULL, free INTEGER NOT NULL,
  platforms INTEGER NOT NULL, weight INTEGER NOT NULL, info TEXT NOT NULL);
CREATE UNIQUE INDEX packages_attr ON packages(release, attr);
CREATE INDEX packages_category ON packages(release, category, weight DESC);
CREATE INDEX packages_name ON packages(release, name COLLATE NOCASE);
CREATE VIRTUAL TABLE packages_fts USING fts5(attr, name, program, description, content='', contentless_delete=1, tokenize="unicode61 remove_diacritics 2");
CREATE TABLE options(
  id INTEGER PRIMARY KEY, source TEXT NOT NULL, release TEXT NOT NULL, path TEXT NOT NULL, type TEXT NOT NULL,
  description TEXT NOT NULL, dflt TEXT NOT NULL, example TEXT NOT NULL, declared TEXT NOT NULL, category TEXT NOT NULL,
  module INTEGER NOT NULL, weight INTEGER NOT NULL);
CREATE UNIQUE INDEX options_path ON options(source, release, path);
CREATE INDEX options_category ON options(source, release, module, category);
CREATE VIRTUAL TABLE options_fts USING fts5(path, words, description, content='', contentless_delete=1, tokenize="unicode61 remove_diacritics 2");
CREATE TABLE hardware(attr TEXT PRIMARY KEY, title TEXT NOT NULL, vendor TEXT NOT NULL);
CREATE TABLE channels(name TEXT PRIMARY KEY, release TEXT NOT NULL, status TEXT NOT NULL, position INTEGER NOT NULL);
`

// Open opens or creates the index at path.
func Open(path string) (*Catalog, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)&_pragma=busy_timeout(30000)&_txlock=immediate")
	if err != nil {
		return nil, err
	}
	c := &Catalog{db: db, Mirror: "https://channels.nixos.org"}
	if err := c.migrate(); err != nil {
		db.Close()
		return nil, fmt.Errorf("open catalog: %w", err)
	}
	c.loadChannels()
	return c, nil
}

// migrate creates the schema. An index from another version is dropped, since
// it only holds data that can be fetched again.
func (c *Catalog) migrate() error {
	var v int
	if err := c.db.QueryRow("PRAGMA user_version").Scan(&v); err != nil {
		return err
	}
	if v == schemaVersion {
		return nil
	}
	tx, err := c.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := tx.QueryRow("PRAGMA user_version").Scan(&v); err != nil {
		return err
	}
	if v == schemaVersion {
		return nil // another process was faster
	}
	for _, t := range []string{"sources", "packages", "packages_fts", "options", "options_fts", "hardware", "channels"} {
		if _, err := tx.Exec("DROP TABLE IF EXISTS " + t); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(schema); err != nil {
		return err
	}
	if _, err := tx.Exec(fmt.Sprintf("PRAGMA user_version = %d", schemaVersion)); err != nil {
		return err
	}
	return tx.Commit()
}

// Close releases the database.
func (c *Catalog) Close() error { return c.db.Close() }

// Source describes one indexed data set.
type Source struct {
	ID       string    `json:"id" jsonschema:"packages, nixos, home, darwin, system-manager or hardware"`
	Release  string    `json:"release"`
	Revision string    `json:"revision,omitempty"`
	Count    int       `json:"count"`
	Synced   time.Time `json:"synced,omitzero"`
	Error    string    `json:"error,omitempty"`
}

// Status lists the indexed sources.
func (c *Catalog) Status(ctx context.Context) ([]Source, error) {
	rows, err := c.db.QueryContext(ctx, "SELECT id, release, revision, count, synced, error FROM sources ORDER BY release DESC, id")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Source{}
	for rows.Next() {
		var s Source
		var at int64
		if err := rows.Scan(&s.ID, &s.Release, &s.Revision, &s.Count, &at, &s.Error); err != nil {
			return nil, err
		}
		if at > 0 {
			s.Synced = time.Unix(at, 0).UTC()
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// Stamp changes whenever the content does.
func (c *Catalog) Stamp(ctx context.Context) string {
	var n, last, sum int64
	if err := c.db.QueryRowContext(ctx, "SELECT count(*), coalesce(max(synced), 0), coalesce(sum(count), 0) FROM sources").Scan(&n, &last, &sum); err != nil {
		return ""
	}
	return fmt.Sprint(n, last, sum)
}

// Has reports whether a source is indexed for a release.
func (c *Catalog) Has(ctx context.Context, id, release string) bool {
	var n int
	err := c.db.QueryRowContext(ctx, "SELECT count FROM sources WHERE id = ? AND release = ?", id, release).Scan(&n)
	return err == nil && n > 0
}

// Resolve picks the best indexed release: the wanted one when it exists,
// otherwise any other, so that search keeps working.
func (c *Catalog) Resolve(ctx context.Context, id, release string) string {
	if c.Has(ctx, id, release) {
		return release
	}
	var r string
	err := c.db.QueryRowContext(ctx, "SELECT release FROM sources WHERE id = ? AND count > 0 ORDER BY release DESC LIMIT 1", id).Scan(&r)
	if err != nil {
		return release
	}
	return r
}

func (c *Catalog) loadChannels() {
	rows, err := c.db.Query("SELECT name, release, status FROM channels ORDER BY position")
	if err != nil {
		return
	}
	defer rows.Close()
	var cs []known.Channel
	for rows.Next() {
		var ch known.Channel
		if rows.Scan(&ch.Name, &ch.Release, &ch.Status) == nil {
			cs = append(cs, ch)
		}
	}
	known.SetChannels(cs)
}

// Package is an indexed nixpkgs package.
type Package struct {
	Attr        string   `json:"attr"`
	Name        string   `json:"name"`
	Version     string   `json:"version,omitempty"`
	Description string   `json:"description,omitempty"`
	Program     string   `json:"program,omitempty" jsonschema:"main command"`
	Category    string   `json:"category"`
	Free        bool     `json:"free"`
	Platforms   []string `json:"platforms,omitempty"`
	PackageInfo
}

// PackageInfo holds the details that are not used for searching.
type PackageInfo struct {
	Long        string   `json:"long_description,omitempty"`
	Homepage    string   `json:"homepage,omitempty"`
	Changelog   string   `json:"changelog,omitempty"`
	Licenses    []string `json:"licenses,omitempty"`
	Maintainers []string `json:"maintainers,omitempty"`
	People      []Person `json:"people,omitempty" jsonschema:"the maintainers, with the accounts where they can be reached"`
	Position    string   `json:"position,omitempty" jsonschema:"file in nixpkgs"`
	Broken      bool     `json:"broken,omitempty"`
	Insecure    bool     `json:"insecure,omitempty"`
	Problems    []string `json:"known_vulnerabilities,omitempty"`
}

// Person maintains a package.
type Person struct {
	Name   string `json:"name,omitempty"`
	GitHub string `json:"github,omitempty"`
	Matrix string `json:"matrix,omitempty"`
}

func platformMask(ps []string) int {
	mask := 0
	for i, s := range model.Systems {
		for _, p := range ps {
			if p == s {
				mask |= 1 << i
			}
		}
	}
	return mask
}

func platformNames(mask int) []string {
	var out []string
	for i, s := range model.Systems {
		if mask&(1<<i) != 0 {
			out = append(out, s)
		}
	}
	return out
}

// Option is an indexed module option.
type Option struct {
	Path        string   `json:"path"`
	Source      string   `json:"source" jsonschema:"nixos, home, darwin or system-manager"`
	Type        string   `json:"type"`
	Description string   `json:"description,omitempty"`
	Default     string   `json:"default,omitempty"`
	Example     string   `json:"example,omitempty"`
	Declared    []string `json:"declared,omitempty"`
	Category    string   `json:"category,omitempty"`
}

// DeclaredURL links to the file that declares the option.
func (o Option) DeclaredURL(release string) string {
	if len(o.Declared) == 0 {
		return ""
	}
	file := o.Declared[0]
	if strings.HasPrefix(file, "https://") {
		return file
	}
	branch := func(rolling, format string) string {
		if release == Unstable {
			return rolling
		}
		return fmt.Sprintf(format, release)
	}
	switch o.Source {
	case "nixos":
		return "https://github.com/NixOS/nixpkgs/blob/" + branch("nixos-unstable", "nixos-%s") + "/" + file
	case "home":
		return "https://github.com/nix-community/home-manager/blob/" + branch("master", "release-%s") + "/" + file
	case "darwin":
		return "https://github.com/nix-darwin/nix-darwin/blob/" + branch("master", "nix-darwin-%s") + "/" + file
	case "system-manager":
		if strings.HasPrefix(file, "nixos/") {
			return "https://github.com/NixOS/nixpkgs/blob/" + branch("nixos-unstable", "nixos-%s") + "/" + file
		}
		return "https://github.com/numtide/system-manager/blob/" + branch("main", "release-%s") + "/" + file
	}
	return ""
}

// SourceURL links to the package definition in nixpkgs.
func (p Package) SourceURL(release string) string {
	if p.Position == "" {
		return ""
	}
	branch := "nixos-unstable"
	if release != Unstable {
		branch = "nixos-" + release
	}
	file, line, ok := strings.Cut(p.Position, ":")
	if ok {
		line = "#L" + line
	}
	return "https://github.com/NixOS/nixpkgs/blob/" + branch + "/" + file + line
}
