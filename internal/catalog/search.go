package catalog

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"
	"unicode"

	"nixplore/internal/known"
	"nixplore/internal/nixexpr"
	"nixplore/internal/strict"
)

// PackageQuery selects packages. The zero value lists the most popular ones.
type PackageQuery struct {
	Query      string `json:"query,omitempty" jsonschema:"words to look for in the name, command and description; also =name, ^start, end$, !without, ~similar, \"a phrase\" and |"`
	Release    string `json:"release,omitempty" jsonschema:"release number or channel, defaults to the current stable release"`
	Category   string `json:"category,omitempty" jsonschema:"category id, see list_categories"`
	Collection string `json:"collection,omitempty" jsonschema:"package set, such as vimPlugins or python3Packages"`
	System     string `json:"system,omitempty" jsonschema:"only packages for this system, such as aarch64-darwin"`
	FreeOnly   bool   `json:"free_only,omitempty" jsonschema:"leave out packages with a non-free license"`
	Limit      int    `json:"limit,omitempty" jsonschema:"at most this many results, 20 by default and 200 at most"`
	Offset     int    `json:"offset,omitempty"`
}

// PackageResult is one page of matches.
type PackageResult struct {
	Total    int       `json:"total"`
	Similar  bool      `json:"similar,omitempty" jsonschema:"nothing matches the words as they are written, these names are close to them"`
	Release  string    `json:"release"`
	Packages []Package `json:"packages"`
}

func clamp(limit int) int {
	if limit <= 0 {
		return 20
	}
	return min(limit, 200)
}

// words splits a query the way the full-text tokenizer does.
func words(q string) []string {
	return strings.FieldsFunc(strings.ToLower(q), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
}

// match builds an FTS query that requires every word, as a prefix.
func match(q string) string {
	var out []string
	for _, w := range words(q) {
		out = append(out, `"`+w+`"*`)
	}
	return strings.Join(out, " ")
}

func likeEscape(s string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(s)
}

const packageColumns = "p.attr, p.name, p.version, p.program, p.description, p.category, p.free, p.platforms, p.info"

func scanPackage(rows interface{ Scan(...any) error }) (Package, error) {
	var p Package
	var mask int
	var info []byte
	if err := rows.Scan(&p.Attr, &p.Name, &p.Version, &p.Program, &p.Description, &p.Category, &p.Free, &mask, &info); err != nil {
		return p, err
	}
	p.Platforms = platformNames(mask)
	return p, json.Unmarshal(info, &p.PackageInfo)
}

// counted is a row with the number of all rows at its end.
type counted struct {
	*sql.Rows
	total *int
}

func (c counted) Scan(to ...any) error { return c.Rows.Scan(append(to, c.total)...) }

// SearchPackages finds packages, best match first.
func (c *Catalog) SearchPackages(ctx context.Context, q PackageQuery) (PackageResult, error) {
	res := PackageResult{Release: c.Resolve(ctx, "packages", ReleaseOf(q.Release)), Packages: []Package{}}
	where, args := "p.release = ?", []any{res.Release}
	if q.Category != "" {
		where, args = where+" AND p.category = ?", append(args, q.Category)
	}
	if q.Collection != "" {
		where, args = where+" AND p.collection = ?", append(args, q.Collection)
	}
	if q.FreeOnly {
		where += " AND p.free = 1"
	}
	if q.System != "" {
		where, args = where+" AND (p.platforms & ?) <> 0", append(args, platformMask([]string{q.System}))
	}
	run := func(from, order string, extra []any, args []any) error {
		// Without the full-text index the database reads everything, so it
		// counts on the way.
		once := q.Query != "" && q.Offset <= 0 && !strings.HasPrefix(from, "packages_fts")
		columns := packageColumns
		if once {
			columns += ", count(*) OVER ()"
		} else if err := c.db.QueryRowContext(ctx, "SELECT count(*) FROM "+from+" WHERE "+where, args...).Scan(&res.Total); err != nil || res.Total == 0 {
			return err
		}
		all := append(append(slices.Clone(args), extra...), clamp(q.Limit), max(q.Offset, 0))
		rows, err := c.db.QueryContext(ctx, "SELECT "+columns+" FROM "+from+" WHERE "+where+" ORDER BY "+order+" LIMIT ? OFFSET ?", all...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var row interface{ Scan(...any) error } = rows
			if once {
				row = counted{rows, &res.Total}
			}
			p, err := scanPackage(row)
			if err != nil {
				return err
			}
			res.Packages = append(res.Packages, p)
		}
		return rows.Err()
	}
	groups, err := parseQuery(q.Query)
	if err != nil {
		return res, err
	}
	if groups != nil {
		w, a, score, extra := inPackages.search(groups, rankPackage)
		where, args = where+" AND "+w, append(args, a...)
		return res, run("packages p", "(p.weight"+score+") DESC, length(p.attr), p.attr", extra, args)
	}
	text := strings.ToLower(strings.TrimSpace(q.Query))
	fts := match(text)
	if fts == "" {
		return res, run("packages p", "p.weight DESC, p.attr COLLATE NOCASE", nil, args)
	}
	base, baseArgs := where, slices.Clone(args)
	where, args = where+" AND packages_fts MATCH ?", append(args, fts)
	rank, rankArgs := rankPackage(text)
	score := "(" + rank + " + p.weight - 6 * bm25(packages_fts, 8, 10, 10, 2)) DESC, length(p.attr), p.attr"
	if err := run("packages_fts JOIN packages p ON p.id = packages_fts.rowid", score, rankArgs, args); err != nil {
		return res, err
	}
	if res.Total == 0 {
		// Nothing starts with these words, look inside names instead.
		where, args = base, baseArgs
		for _, w := range words(text) {
			where += ` AND (p.attr LIKE ? ESCAPE '\' OR p.name LIKE ? ESCAPE '\' OR p.description LIKE ? ESCAPE '\')`
			x := "%" + likeEscape(w) + "%"
			args = append(args, x, x, x)
		}
		if err := run("packages p", "p.weight DESC, length(p.attr), p.attr", nil, args); err != nil {
			return res, err
		}
	}
	if res.Total == 0 {
		w, a, score, extra := inPackages.typos(text)
		where, args = base+" AND "+w, append(slices.Clone(baseArgs), a...)
		if err := run("packages p", "(p.weight"+score+") DESC, length(p.attr), p.attr", extra, args); err != nil {
			return res, err
		}
		res.Similar = res.Total > 0
	}
	return res, nil
}

// rankPackage tells how well the names of a package fit a search.
func rankPackage(text string) (string, []any) {
	like := likeEscape(text) + "%"
	return `CASE WHEN lower(p.attr) = ? THEN 1000 WHEN lower(p.name) IN (?, ?) OR lower(p.program) = ? THEN 300
		WHEN p.attr LIKE ? ESCAPE '\' THEN 160 WHEN p.name LIKE ? ESCAPE '\' OR p.program LIKE ? ESCAPE '\' THEN 120
		WHEN p.name LIKE ? ESCAPE '\' THEN 90 ELSE 0 END`, []any{text, text, strings.Join(words(text), "-"), text, like, like, like, "%-" + like}
}

// Package returns one package by attribute path.
func (c *Catalog) Package(ctx context.Context, release, attr string) (Package, error) {
	release = c.Resolve(ctx, "packages", ReleaseOf(release))
	attr = strings.TrimPrefix(attr, "pkgs.")
	if m := pythonSet.FindString(attr); m != "" {
		attr = "python3Packages." + attr[len(m):]
	}
	p, err := scanPackage(c.db.QueryRowContext(ctx, "SELECT "+packageColumns+" FROM packages p WHERE p.release = ? AND p.attr = ?", release, attr))
	if errors.Is(err, sql.ErrNoRows) {
		return p, ErrNotFound
	}
	return p, err
}

// Related is a package that has to do with another one.
type Related struct {
	Attr        string `json:"attr"`
	Version     string `json:"version,omitempty"`
	Description string `json:"description,omitempty"`
	Variant     bool   `json:"variant,omitempty" jsonschema:"another build or release of the same program; the others are for the same purpose"`
}

// variants are endings of names that only tell builds of a program apart.
var variants = regexp.MustCompile(`([-_](bin|esr|beta|alpha|dev|devel|devedition|unwrapped|wrapped|unstable|stable|nightly|full|minimal|lts|latest|git|gtk|gtk[234]|qt|qt[456]|cli|nox|x11|wayland|headless|lite|light|small|static|mobile|desktop|server|client|cuda|rocm|vulkan|cpu|free|legacy|mainline|fresh|still|community|enterprise)|[-_]?v?\d+([._]\d+)*)$`)

func baseName(name string) string {
	for {
		s := variants.ReplaceAllString(name, "")
		if s == name || len(s) < 2 {
			return name
		}
		name = s
	}
}

// common words say little about what a program is for.
var common = strings.Fields("and the for not can you all are its any via use run new set get has let with that this from your into which using used uses based make makes written library program package tool tools utility simple small fast modern lightweight free open source software application support supports built command line interface python rust linux unix other more very easy like without through between implementation collection provides providing allows files data")

// Related lists other builds of a program, and others with the same purpose.
func (c *Catalog) Related(ctx context.Context, release string, p Package, limit int) ([]Related, error) {
	release = c.Resolve(ctx, "packages", ReleaseOf(release))
	out := []Related{}
	taken := map[string]bool{p.Attr: true}
	base := strings.ToLower(baseName(p.Name))
	collection := collectionOf(p.Attr)
	add := func(limit int, variant bool, fits func(Package) bool, query string, args ...any) error {
		rows, err := c.db.QueryContext(ctx, "SELECT "+packageColumns+" FROM "+query, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() && len(out) < limit {
			x, err := scanPackage(rows)
			if err != nil {
				return err
			}
			if !taken[x.Attr] && fits(x) {
				taken[x.Attr] = true
				out = append(out, Related{x.Attr, x.Version, x.Description, variant})
			}
		}
		return rows.Err()
	}
	same := func(x Package) bool {
		name := strings.ToLower(x.Name)
		if baseName(name) != base && !strings.HasPrefix(name, base+"-") {
			return false
		}
		home := strings.TrimSuffix(p.Homepage, "/")
		return home != "" && strings.TrimSuffix(x.Homepage, "/") == home || p.Description != "" && x.Description == p.Description
	}
	if err := add(limit-limit/3, true, same, `packages p WHERE p.release = ? AND (p.name = ? COLLATE NOCASE OR p.name LIKE ? ESCAPE '\') ORDER BY p.weight DESC, length(p.attr), p.attr LIMIT 500`,
		release, base, likeEscape(base)+"%"); err != nil {
		return nil, err
	}
	// Descriptions with the same words, in the same category.
	var purpose []string
	for _, w := range words(p.Description) {
		if len(w) > 2 && !slices.Contains(common, w) && !slices.Contains(purpose, `"`+w+`"`) && w != base {
			purpose = append(purpose, `"`+w+`"`)
		}
	}
	if len(purpose) < 2 || p.Category == "" || p.Category == "other" {
		return out, nil
	}
	purpose = purpose[:min(len(purpose), 12)]
	seen := map[string]bool{base: true}
	fits := func(x Package) bool {
		name := strings.ToLower(baseName(x.Name))
		if collectionOf(x.Attr) != collection || x.Broken || seen[name] || same(x) {
			return false
		}
		n := 0
		for _, w := range words(x.Description) {
			if i := slices.Index(purpose, `"`+w+`"`); i >= 0 {
				n++
			}
		}
		seen[name] = n > 1
		return n > 1
	}
	return out, add(limit, false, fits, `packages_fts JOIN packages p ON p.id = packages_fts.rowid WHERE packages_fts MATCH ? AND p.release = ? AND p.category = ?
		ORDER BY p.weight - 12 * bm25(packages_fts, 0, 0, 0, 1) DESC, length(p.attr), p.attr LIMIT 200`, "description : ("+strings.Join(purpose, " OR ")+")", release, p.Category)
}

// Collections lists the larger package sets.
func (c *Catalog) Collections(ctx context.Context, release string) ([]Category, error) {
	release = c.Resolve(ctx, "packages", ReleaseOf(release))
	return c.counts(ctx, nil, "SELECT collection, count(*) FROM packages WHERE release = ? AND collection <> '' GROUP BY 1 HAVING count(*) >= 5 ORDER BY 2 DESC", release)
}

// PackageCategoryCounts returns the categories with their number of packages.
func (c *Catalog) PackageCategoryCounts(ctx context.Context, release string) ([]Category, error) {
	release = c.Resolve(ctx, "packages", ReleaseOf(release))
	return c.counts(ctx, PackageCategories, "SELECT category, count(*) FROM packages WHERE release = ? GROUP BY 1", release)
}

// OptionCategoryCounts returns the categories of a module system with the
// number of things that can be enabled in each.
func (c *Catalog) OptionCategoryCounts(ctx context.Context, source, release string) ([]Category, error) {
	release = c.Resolve(ctx, source, ReleaseOf(release))
	return c.counts(ctx, OptionCategories, "SELECT category, count(*) FROM options WHERE source = ? AND release = ? AND module = 1 GROUP BY 1", source, release)
}

// counts fills in the listed categories, or returns the rows as they are.
func (c *Catalog) counts(ctx context.Context, list []Category, query string, args ...any) ([]Category, error) {
	return remember(ctx, c, fmt.Sprint(query, args), func() ([]Category, error) { return c.count(ctx, list, query, args...) })
}

func (c *Catalog) count(ctx context.Context, list []Category, query string, args ...any) ([]Category, error) {
	rows, err := c.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out, byID := []Category{}, map[string]int{}
	for rows.Next() {
		var x Category
		if err := rows.Scan(&x.ID, &x.Count); err != nil {
			return nil, err
		}
		x.Title = x.ID
		byID[x.ID] = x.Count
		if list == nil {
			out = append(out, x)
		}
	}
	for _, x := range list {
		if x.Count = byID[x.ID]; x.Count > 0 {
			out = append(out, x)
		}
	}
	return out, rows.Err()
}

// OptionQuery selects options of one module system.
type OptionQuery struct {
	Query    string `json:"query,omitempty" jsonschema:"words or part of an option path; also =part, ^start, end$, !without, ~similar, \"a phrase\" and |"`
	Source   string `json:"source,omitempty" jsonschema:"module system: nixos (default), home, darwin or system-manager"`
	Release  string `json:"release,omitempty" jsonschema:"release number or channel, defaults to the current stable release"`
	Category string `json:"category,omitempty" jsonschema:"category id, see list_categories"`
	Prefix   string `json:"prefix,omitempty" jsonschema:"only options below this path, such as services.nginx"`
	Modules  bool   `json:"modules,omitempty" jsonschema:"only list things that can be enabled, one entry per module"`
	Limit    int    `json:"limit,omitempty" jsonschema:"at most this many results, 20 by default and 200 at most"`
	Offset   int    `json:"offset,omitempty"`
}

// OptionResult is one page of matches.
type OptionResult struct {
	Total   int      `json:"total"`
	Similar bool     `json:"similar,omitempty" jsonschema:"nothing matches the words as they are written, these paths are close to them"`
	Source  string   `json:"source"`
	Release string   `json:"release"`
	Options []Option `json:"options"`
}

const optionColumns = "o.path, o.source, o.type, o.description, o.dflt, o.example, o.declared, o.category"

func scanOption(rows interface{ Scan(...any) error }) (Option, error) {
	var o Option
	var declared string
	err := rows.Scan(&o.Path, &o.Source, &o.Type, &o.Description, &o.Default, &o.Example, &declared, &o.Category)
	if declared != "" {
		o.Declared = strings.Split(declared, "\n")
	}
	return o, err
}

// below limits a query to the options under a path. "/" sorts right after ".".
func below(prefix string) (string, []any) {
	return " AND (o.path = ? OR o.path >= ? AND o.path < ?)", []any{prefix, prefix + ".", prefix + "/"}
}

// SearchOptions finds options, best match first.
func (c *Catalog) SearchOptions(ctx context.Context, q OptionQuery) (OptionResult, error) {
	if q.Source == "" {
		q.Source = "nixos"
	}
	res := OptionResult{Source: q.Source, Release: c.Resolve(ctx, q.Source, ReleaseOf(q.Release)), Options: []Option{}}
	where, args := "o.source = ? AND o.release = ?", []any{q.Source, res.Release}
	if q.Category != "" {
		where, args = where+" AND o.category = ?", append(args, q.Category)
	}
	if q.Modules {
		where += " AND o.module = 1"
	}
	if q.Prefix != "" {
		w, a := below(strings.TrimSuffix(q.Prefix, "."))
		where, args = where+w, append(args, a...)
	}
	run := func(from, order string, extra []any) error {
		if err := c.db.QueryRowContext(ctx, "SELECT count(*) FROM "+from+" WHERE "+where, args...).Scan(&res.Total); err != nil || res.Total == 0 {
			return err
		}
		all := append(append(slices.Clone(args), extra...), clamp(q.Limit), max(q.Offset, 0))
		rows, err := c.db.QueryContext(ctx, "SELECT "+optionColumns+" FROM "+from+" WHERE "+where+" ORDER BY "+order+" LIMIT ? OFFSET ?", all...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			o, err := scanOption(rows)
			if err != nil {
				return err
			}
			res.Options = append(res.Options, o)
		}
		return rows.Err()
	}
	groups, err := parseQuery(q.Query)
	if err != nil {
		return res, err
	}
	if groups != nil {
		w, a, score, extra := inOptions.search(groups, rankOption)
		where, args = where+" AND "+w, append(args, a...)
		return res, run("options o", "(o.weight"+score+") DESC, length(o.path), o.path", extra)
	}
	text := strings.ToLower(strings.TrimSpace(q.Query))
	fts := match(text)
	if fts == "" {
		return res, run("options o", "o.path COLLATE NOCASE", nil)
	}
	base, baseArgs := where, slices.Clone(args)
	where, args = where+" AND options_fts MATCH ?", append(args, fts)
	rank, rankArgs := rankOption(text)
	score := "(" + rank + " + o.weight - 6 * bm25(options_fts, 10, 8, 1)) DESC, length(o.path), o.path"
	if err := run("options_fts JOIN options o ON o.id = options_fts.rowid", score, rankArgs); err != nil {
		return res, err
	}
	if res.Total == 0 {
		where, args = base, baseArgs
		for _, w := range words(text) {
			where, args = where+` AND o.path LIKE ? ESCAPE '\'`, append(args, "%"+likeEscape(w)+"%")
		}
		if err := run("options o", "o.weight DESC, length(o.path), o.path", nil); err != nil {
			return res, err
		}
	}
	if res.Total == 0 {
		w, a, score, extra := inOptions.typos(text)
		where, args = base+" AND "+w, append(slices.Clone(baseArgs), a...)
		if err := run("options o", "(o.weight"+score+") DESC, length(o.path), o.path", extra); err != nil {
			return res, err
		}
		res.Similar = res.Total > 0
	}
	return res, nil
}

// rankOption tells how well the path of an option fits a search: "nginx" should
// list services.nginx.enable before options that mention it.
func rankOption(text string) (string, []any) {
	exact, like := "%."+likeEscape(text)+".enable", likeEscape(text)+"%"
	return `CASE WHEN lower(o.path) = ? THEN 1000 WHEN o.path LIKE ? ESCAPE '\' AND o.module = 1 THEN 500 WHEN o.path LIKE ? ESCAPE '\' THEN 200
		WHEN o.path LIKE ? ESCAPE '\' THEN 60 ELSE 0 END`, []any{text, exact, like, "%." + like}
}

// Segments splits an option path. Unlike nixexpr.SplitPath it accepts the
// placeholders <name> and * that the documentation uses.
func Segments(path string) []string {
	var out []string
	var b strings.Builder
	quoted := false
	for i := 0; i < len(path); i++ {
		switch ch := path[i]; {
		case ch == '\\' && quoted && i+1 < len(path):
			i++
			b.WriteByte(path[i])
		case ch == '"':
			quoted = !quoted
		case ch == '.' && !quoted:
			out = append(out, b.String())
			b.Reset()
		default:
			b.WriteByte(ch)
		}
	}
	return append(out, b.String())
}

func placeholder(s string) bool {
	return s == "*" || strings.HasPrefix(s, "<") && strings.HasSuffix(s, ">")
}

// head returns the first n segments of a path as they are written.
func head(path string, n int) string {
	quoted := false
	for i := 0; i < len(path); i++ {
		switch path[i] {
		case '\\':
			i++
		case '"':
			quoted = !quoted
		case '.':
			if n--; n == 0 && !quoted {
				return path[:i]
			}
			if quoted {
				n++
			}
		}
	}
	return path
}

// Documented returns the path under which the documentation describes a path:
// names chosen by the user become placeholders.
func (x *Index) Documented(ctx context.Context, path string) string {
	want := Segments(path)
	list, err := x.under(ctx, nixexpr.AttrName(want[0]))
	if err != nil {
		return path
	}
	best, most := path, -1
	for _, o := range list {
		if len(o.segments) < len(want) {
			continue
		}
		exact, ok := 0, true
		for i, s := range want {
			if o.segments[i] == s {
				exact++
			} else if !placeholder(o.segments[i]) {
				ok = false
				break
			}
		}
		if ok && exact > most {
			best, most = head(o.path, len(want)), exact
		}
	}
	return best
}

// Match is the documentation entry a configuration path belongs to.
type Match struct {
	Option Option
	// Rest is the part of the path below the option, for options that accept
	// arbitrary settings.
	Rest []string
	// Group is set when there are options below the path.
	Group bool
}

// Type is what the value at the path has to look like.
func (m Match) Type() Type {
	t := ParseType(m.Option.Type)
	for range m.Rest {
		if t.Kind != TAttrs || t.Elem == nil {
			return Type{Kind: TAny}
		}
		t = *t.Elem
	}
	return t
}

// TypeOf returns the type for a path, if it is known.
func (x *Index) TypeOf(ctx context.Context, path string) (Type, bool) {
	m, err := x.Find(ctx, path)
	if err != nil || m.Option.Path == "" {
		return Type{}, false
	}
	return m.Type(), true
}

// Index answers many lookups in one module system quickly.
type Index struct {
	c               *Catalog
	source, release string
	roots           map[string][]indexed
}

type indexed struct {
	segments []string
	path     string
}

// Index prepares lookups for a module system. It returns ErrNotFound when the
// options are not available, in which case nothing can be said about a path.
func (c *Catalog) Index(ctx context.Context, source, release string) (*Index, error) {
	release = c.Resolve(ctx, source, ReleaseOf(release))
	if !c.Has(ctx, source, release) {
		return nil, ErrNotFound
	}
	return &Index{c: c, source: source, release: release, roots: map[string][]indexed{}}, nil
}

// Release is the release the index describes.
func (x *Index) Release() string { return x.release }

func (x *Index) under(ctx context.Context, root string) ([]indexed, error) {
	if l, ok := x.roots[root]; ok {
		return l, nil
	}
	w, a := below(root)
	rows, err := x.c.db.QueryContext(ctx, "SELECT o.path FROM options o WHERE o.source = ? AND o.release = ?"+w, append([]any{x.source, x.release}, a...)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	l := []indexed{}
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err != nil {
			return nil, err
		}
		l = append(l, indexed{Segments(p), p})
	}
	x.roots[root] = l
	return l, rows.Err()
}

// Find locates the option for a path such as
// services.nginx.virtualHosts."example.org".root.
func (x *Index) Find(ctx context.Context, path string) (Match, error) {
	want := Segments(path)
	list, err := x.under(ctx, nixexpr.AttrName(want[0]))
	if err != nil {
		return Match{}, err
	}
	best, bestLen, bestExact, group := "", 0, -1, false
	for _, o := range list {
		n := min(len(o.segments), len(want))
		exact, ok := 0, true
		for i := range n {
			if o.segments[i] == want[i] {
				exact++
			} else if !placeholder(o.segments[i]) {
				ok = false
				break
			}
		}
		if !ok {
			continue
		}
		if len(o.segments) > len(want) {
			group = true
			continue
		}
		if n > bestLen || n == bestLen && exact > bestExact {
			best, bestLen, bestExact = o.path, n, exact
		}
	}
	if best == "" {
		if group {
			return Match{Group: true}, nil
		}
		return Match{}, ErrNotFound
	}
	o, err := scanOption(x.c.db.QueryRowContext(ctx, "SELECT "+optionColumns+" FROM options o WHERE o.source = ? AND o.release = ? AND o.path = ?", x.source, x.release, best))
	if err != nil {
		return Match{}, err
	}
	m := Match{Option: o, Rest: want[bestLen:], Group: group}
	if len(m.Rest) == 0 || group {
		return m, nil
	}
	// Only free-form options have settings that are not documented.
	if t := ParseType(o.Type); t.Kind != TAttrs && t.Kind != TAny {
		return m, ErrNotFound
	}
	if closed(o.Type) {
		names := 0
		if strings.Contains(o.Type, " of ") {
			names = 1 // the first part is a name chosen by the user
		}
		if len(m.Rest) > names && slices.ContainsFunc(list, func(i indexed) bool {
			return len(i.segments) > bestLen && strings.HasPrefix(i.path, best+".")
		}) {
			return m, ErrNotFound
		}
	}
	return m, nil
}

// closed reports whether a type only accepts documented settings.
func closed(typ string) bool {
	return strings.Contains(typ, "submodule") && !strings.Contains(typ, "open submodule") && !strings.Contains(typ, "lazy attribute set of")
}

// Option returns the documentation of an option path, which may contain real
// names where the documentation has placeholders.
func (c *Catalog) Option(ctx context.Context, source, release, path string) (Option, error) {
	x, err := c.Index(ctx, source, release)
	if err != nil {
		return Option{}, err
	}
	m, err := x.Find(ctx, path)
	if err != nil {
		return Option{}, err
	}
	if m.Group && m.Option.Path == "" {
		return Option{}, ErrNotFound
	}
	return m.Option, nil
}

// Node is one level of the option tree.
type Node struct {
	Name    string  `json:"name"`
	Path    string  `json:"path"`
	Options int     `json:"options" jsonschema:"number of options at and below this node"`
	Option  *Option `json:"option,omitempty" jsonschema:"set when the node is an option itself"`
}

// Children lists the next level of the option tree below a path.
func (c *Catalog) Children(ctx context.Context, source, release, prefix string) ([]Node, error) {
	release = c.Resolve(ctx, source, ReleaseOf(release))
	if prefix == "" { // needs to look at everything
		nodes, err := remember(ctx, c, "children of "+source+" "+release, func() ([]Node, error) { return c.children(ctx, source, release, "") })
		return slices.Clone(nodes), err
	}
	return c.children(ctx, source, release, prefix)
}

func (c *Catalog) children(ctx context.Context, source, release, prefix string) ([]Node, error) {
	where, args, depth := "o.source = ? AND o.release = ?", []any{source, release}, 0
	if prefix != "" {
		w, a := below(prefix)
		where, args, depth = where+w, append(args, a...), len(Segments(prefix))
	}
	rows, err := c.db.QueryContext(ctx, "SELECT "+optionColumns+" FROM options o WHERE "+where+" ORDER BY o.path COLLATE NOCASE", args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out, index := []Node{}, map[string]int{}
	for rows.Next() {
		o, err := scanOption(rows)
		if err != nil {
			return nil, err
		}
		seg := Segments(o.Path)
		if len(seg) <= depth {
			continue
		}
		name := seg[depth]
		i, ok := index[name]
		if !ok {
			i = len(out)
			index[name] = i
			shown := name
			if !placeholder(name) {
				shown = nixexpr.AttrName(name)
			}
			path := shown
			if prefix != "" {
				path = prefix + "." + shown
			}
			out = append(out, Node{Name: name, Path: path})
		}
		out[i].Options++
		if len(seg) == depth+1 {
			out[i].Option = &o
		}
	}
	return out, rows.Err()
}

type candidate struct {
	name string
	d    int
	w    int
}

func closest(cs []candidate, limit int) []string {
	sort.SliceStable(cs, func(i, j int) bool {
		if cs[i].d != cs[j].d {
			return cs[i].d < cs[j].d
		}
		return cs[i].w > cs[j].w
	})
	var out []string
	for _, c := range cs {
		if len(out) == limit {
			break
		}
		if !slices.Contains(out, c.name) {
			out = append(out, c.name)
		}
	}
	return out
}

// SimilarPackages suggests attributes for a misspelt or outdated name.
func (c *Catalog) SimilarPackages(ctx context.Context, release, attr string, limit int) []string {
	release = c.Resolve(ctx, "packages", ReleaseOf(release))
	want := strings.ToLower(attr)
	last := want[strings.LastIndex(want, ".")+1:]
	rows, err := c.db.QueryContext(ctx, "SELECT attr, lower(name), lower(program), weight FROM packages WHERE release = ? AND abs(length(name) - ?) <= 6", release, len(last))
	if err != nil {
		return nil
	}
	defer rows.Close()
	var cs []candidate
	allowed := 1 + len(last)/5
	for rows.Next() {
		var a, name, program string
		var weight int
		if rows.Scan(&a, &name, &program, &weight) != nil {
			return nil
		}
		low := strings.ToLower(a)
		d := min(strict.Distance(want, low), strict.Distance(last, name), strict.Distance(last, low[strings.LastIndex(low, ".")+1:]))
		if program != "" {
			d = min(d, strict.Distance(last, program))
		}
		if strings.ReplaceAll(low, "-", "") == strings.NewReplacer("-", "", "_", "").Replace(want) {
			d = 0
		}
		if d <= min(allowed, 3) {
			cs = append(cs, candidate{a, d, weight})
		}
	}
	return closest(cs, limit)
}

// SimilarOptions suggests paths for an option that does not exist: a typo in
// one part, or the same option in another place.
func (x *Index) SimilarOptions(ctx context.Context, path string, limit int) []string {
	want := Segments(path)
	last := strings.ToLower(want[len(want)-1])
	rows, err := x.c.db.QueryContext(ctx, "SELECT path, weight FROM options WHERE source = ? AND release = ?", x.source, x.release)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var cs []candidate
	for rows.Next() {
		var p string
		var w int
		if rows.Scan(&p, &w) != nil {
			return nil
		}
		got := Segments(p)
		if len(got) == len(want) {
			d := 0
			for i := range got {
				if !placeholder(got[i]) && got[i] != want[i] {
					d += min(strict.Distance(strings.ToLower(want[i]), strings.ToLower(got[i])), 4)
				}
				if d > 3 {
					break
				}
			}
			if d <= 3 {
				cs = append(cs, candidate{p, d, w})
				continue
			}
		}
		// Moved options keep their last parts, such as
		// services.xserver.desktopManager.gnome.enable.
		if len(want) >= 2 && len(got) >= 2 && strings.ToLower(got[len(got)-1]) == last && got[len(got)-2] == want[len(want)-2] {
			cs = append(cs, candidate{p, 3, w})
		}
	}
	return closest(cs, limit)
}

// ModulesFor lists modules that configure a package, which is usually a
// better choice than installing it on its own. With exact it leaves out
// modules that install another variant, such as programs.firefox for
// firefox-bin.
func (c *Catalog) ModulesFor(ctx context.Context, source, release string, p Package, exact bool) ([]Option, error) {
	release = c.Resolve(ctx, source, ReleaseOf(release))
	names := []string{p.Attr, p.Name, p.Program, strings.TrimSuffix(p.Name, "-desktop"), strings.TrimSuffix(p.Name, "-unwrapped")}
	var paths []any
	for _, n := range names {
		if n == "" || strings.Contains(n, ".") {
			continue
		}
		// The name can belong to another package: emacsPackages.vlc is not vlc.
		if n != p.Attr && (exact || strings.Contains(p.Attr, ".")) {
			if _, err := c.Package(ctx, release, n); err == nil {
				continue
			}
		}
		n = nixexpr.AttrName(n)
		for _, prefix := range []string{"programs.", "services.", "virtualisation.", "services.desktopManager.", "services.displayManager.",
			"services.xserver.windowManager.", "wayland.windowManager.", "xsession.windowManager.", "hardware."} {
			if v := any(prefix + n + ".enable"); !slices.Contains(paths, v) {
				paths = append(paths, v)
			}
		}
	}
	if len(paths) == 0 {
		return nil, nil
	}
	rows, err := c.db.QueryContext(ctx, "SELECT "+optionColumns+" FROM options o WHERE o.source = ? AND o.release = ? AND o.path IN (?"+
		strings.Repeat(",?", len(paths)-1)+") ORDER BY o.path", append([]any{source, release}, paths...)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Option
	for rows.Next() {
		o, err := scanOption(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, o)
	}
	return out, rows.Err()
}

// Hardware is a nixos-hardware profile.
type Hardware struct {
	Attr   string `json:"attr" jsonschema:"module name in nixos-hardware, use it as the hardware setting"`
	Title  string `json:"title"`
	Vendor string `json:"vendor"`
}

// Hardware finds machine profiles by model or vendor. Profiles that match
// every word come first; words that match nothing, such as marketing names,
// do not hide the rest.
func (c *Catalog) Hardware(ctx context.Context, query string, limit int) ([]Hardware, error) {
	rows, err := c.db.QueryContext(ctx, "SELECT attr, title, vendor FROM hardware ORDER BY vendor COLLATE NOCASE, title COLLATE NOCASE")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	type scored struct {
		Hardware
		hits, whole int
	}
	var all []scored
	best, ws := 0, words(query)
	for rows.Next() {
		var h scored
		if err := rows.Scan(&h.Attr, &h.Title, &h.Vendor); err != nil {
			return nil, err
		}
		text, parts := h.Attr+" "+strings.ToLower(strings.ReplaceAll(h.Title, " ", "")), words(h.Attr)
		for _, w := range ws {
			if strings.Contains(text, w) {
				h.hits++
			}
			if slices.Contains(parts, w) {
				h.whole++
			}
		}
		best = max(best, h.hits)
		all = append(all, h)
	}
	slices.SortStableFunc(all, func(a, b scored) int { return b.whole - a.whole })
	out := []Hardware{}
	for _, h := range all {
		// At least half of the words have to match.
		if h.hits == best && best*2 >= len(ws) && (limit <= 0 || len(out) < limit) {
			out = append(out, h.Hardware)
		}
	}
	return out, rows.Err()
}

// HasHardware reports whether a profile exists. The second result is false
// when the list has not been fetched.
func (c *Catalog) HasHardware(ctx context.Context, attr string) (exists, certain bool) {
	var n, total int
	c.db.QueryRowContext(ctx, "SELECT count(*) FROM hardware WHERE attr = ?", attr).Scan(&n)
	c.db.QueryRowContext(ctx, "SELECT count(*) FROM hardware").Scan(&total)
	return n > 0, total > 0
}

// SearchFlakes finds well-known flakes.
func SearchFlakes(query, category string) []known.Flake {
	out := []known.Flake{}
	ws := words(query)
	for _, f := range known.Flakes {
		if category != "" && f.Category != category {
			continue
		}
		text := strings.ToLower(strings.Join([]string{f.Name, f.Title, f.Summary, f.Category, f.URL}, " "))
		if !slices.ContainsFunc(ws, func(w string) bool { return !strings.Contains(text, w) }) {
			out = append(out, f)
		}
	}
	return out
}
