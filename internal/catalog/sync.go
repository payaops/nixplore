package catalog

import (
	"bytes"
	"context"
	"database/sql"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/andybalholm/brotli"

	"nixplore/internal/known"
	"nixplore/internal/model"
)

// SourceIDs lists every data set in the order they are synchronised.
var SourceIDs = []string{"channels", "packages", "nixos", "hardware", "home", "darwin", "system-manager"}

// OptionSources are the module systems with an option index.
var OptionSources = []string{"nixos", "home", "darwin", "system-manager"}

// SourceTitle names an option source for people.
func SourceTitle(id string) string {
	switch id {
	case "packages":
		return "Packages"
	case "nixos":
		return "NixOS"
	case "home":
		return "Home Manager"
	case "darwin":
		return "nix-darwin"
	case "system-manager":
		return "System Manager"
	case "hardware":
		return "Hardware profiles"
	case "channels":
		return "Channels"
	}
	return id
}

// SyncOptions selects what to refresh.
type SyncOptions struct {
	Sources []string // empty for all
	Release string   // release key, see ReleaseOf
	Force   bool     // refresh even when upstream has not changed
	Log     func(format string, args ...any)
}

// Sync refreshes the index. A failing source does not stop the others; their
// errors are recorded and returned together.
func (c *Catalog) Sync(ctx context.Context, o SyncOptions) error {
	if o.Log == nil {
		o.Log = func(string, ...any) {}
	}
	if len(o.Sources) == 0 {
		o.Sources = SourceIDs
	}
	if o.Release == "" {
		o.Release = ReleaseOf("")
	}
	var errs []error
	for _, id := range SourceIDs {
		if !slices.Contains(o.Sources, id) {
			continue
		}
		start := time.Now()
		var n int
		var err error
		switch id {
		case "channels":
			n, err = c.syncChannels(ctx)
		case "packages":
			n, err = c.syncPackages(ctx, o)
		case "hardware":
			n, err = c.syncHardware(ctx)
		default:
			n, err = c.syncOptions(ctx, id, o)
		}
		title := SourceTitle(id)
		switch {
		case err != nil:
			o.Log("%s: %v", title, err)
			errs = append(errs, fmt.Errorf("%s: %w", title, err))
			c.db.ExecContext(context.WithoutCancel(ctx), `INSERT INTO sources(id, release, error) VALUES(?, ?, ?)
				ON CONFLICT(id, release) DO UPDATE SET error = excluded.error`, id, o.Release, err.Error())
		case n < 0:
			o.Log("%s: up to date", title)
		default:
			o.Log("%s: %d entries in %s", title, n, time.Since(start).Round(100*time.Millisecond))
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
	}
	for _, id := range o.Sources {
		if !slices.Contains(SourceIDs, id) {
			errs = append(errs, fmt.Errorf("unknown source %q, expected one of %s", id, strings.Join(SourceIDs, ", ")))
		}
	}
	return errors.Join(errs...)
}

var client = &http.Client{Timeout: 10 * time.Minute}

func get(ctx context.Context, method, url string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "nixplore")
	res, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	if res.StatusCode != http.StatusOK {
		res.Body.Close()
		return nil, fmt.Errorf("GET %s: %s", url, res.Status)
	}
	return res, nil
}

func (c *Catalog) syncChannels(ctx context.Context) (int, error) {
	res, err := get(ctx, "GET", "https://prometheus.nixos.org/api/v1/query?query=channel_revision")
	if err != nil {
		return 0, err
	}
	defer res.Body.Close()
	var data struct {
		Data struct {
			Result []struct {
				Metric struct{ Channel, Status, Current string }
			}
		}
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 4<<20)).Decode(&data); err != nil {
		return 0, err
	}
	var cs []known.Channel
	newest := ""
	number := regexp.MustCompile(`^(nixos|nixpkgs)-(\d\d\.\d\d|unstable)$`)
	for _, r := range data.Data.Result {
		m := number.FindStringSubmatch(r.Metric.Channel)
		if m == nil || r.Metric.Current == "0" || r.Metric.Status == "unmaintained" {
			continue
		}
		if m[2] != "unstable" && m[2] > newest {
			newest = m[2]
		}
		cs = append(cs, known.Channel{Name: r.Metric.Channel, Release: m[2], Status: r.Metric.Status})
	}
	if newest == "" {
		return 0, fmt.Errorf("the channel list is empty")
	}
	for i := range cs {
		if cs[i].Release == "unstable" {
			cs[i].Status, cs[i].Release = "rolling", nextRelease(newest)
		}
	}
	score := func(ch known.Channel) int {
		s := map[string]int{"stable": 0, "beta": 1, "rolling": 2, "deprecated": 4}[ch.Status]
		if strings.HasPrefix(ch.Name, "nixpkgs-") {
			s += 10
		}
		return s
	}
	slices.SortStableFunc(cs, func(a, b known.Channel) int { return score(a) - score(b) })
	tx, err := c.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	if _, err := tx.Exec("DELETE FROM channels"); err != nil {
		return 0, err
	}
	for i, ch := range cs {
		if _, err := tx.Exec("INSERT INTO channels VALUES(?, ?, ?, ?)", ch.Name, ch.Release, ch.Status, i); err != nil {
			return 0, err
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	known.SetChannels(cs)
	return len(cs), nil
}

// nextRelease returns the version nixos-unstable is heading for.
func nextRelease(stable string) string {
	var y, m int
	fmt.Sscanf(stable, "%d.%d", &y, &m)
	if m >= 11 {
		return fmt.Sprintf("%02d.05", y+1)
	}
	return fmt.Sprintf("%02d.11", y)
}

// channelFile opens a file published with a channel. It returns a nil reader
// when the index already matches the channel's current revision.
func (c *Catalog) channelFile(ctx context.Context, id, name string, o SyncOptions) (io.ReadCloser, string, error) {
	url := c.Mirror + "/nixos-" + o.Release + "/" + name
	res, err := get(ctx, "GET", url)
	if err != nil {
		return nil, "", err
	}
	rev := res.Request.URL.Path // redirects to a path naming the release
	if i := strings.LastIndex(rev, "/"); i > 0 {
		rev = rev[strings.LastIndex(rev[:i], "/")+1 : i]
	}
	var have string
	c.db.QueryRowContext(ctx, "SELECT revision FROM sources WHERE id = ? AND release = ? AND count > 0", id, o.Release).Scan(&have)
	if have == rev && !o.Force {
		res.Body.Close()
		c.db.ExecContext(ctx, "UPDATE sources SET synced = ?, error = '' WHERE id = ? AND release = ?", time.Now().Unix(), id, o.Release)
		return nil, rev, nil
	}
	return struct {
		io.Reader
		io.Closer
	}{brotli.NewReader(res.Body), res.Body}, rev, nil
}

func (c *Catalog) syncPackages(ctx context.Context, o SyncOptions) (int, error) {
	o.Log("Downloading the package index of nixos-%s", o.Release)
	body, rev, err := c.channelFile(ctx, "packages", "packages.json.br", o)
	if err != nil || body == nil {
		return -1, err
	}
	defer body.Close()
	return c.LoadPackages(ctx, o.Release, rev, body)
}

// LoadPackages replaces the packages of a release with the contents of an
// uncompressed packages.json and returns their number.
func (c *Catalog) LoadPackages(ctx context.Context, release, revision string, r io.Reader) (int, error) {
	pkgs, err := decodePackages(r)
	if err != nil {
		return 0, err
	}
	if len(pkgs) == 0 {
		return 0, fmt.Errorf("the package index is empty")
	}
	return len(pkgs), c.storePackages(ctx, release, revision, pkgs)
}

type rawMeta struct {
	Description     string          `json:"description"`
	LongDescription string          `json:"longDescription"`
	Homepage        json.RawMessage `json:"homepage"`
	Changelog       json.RawMessage `json:"changelog"`
	License         json.RawMessage `json:"license"`
	Maintainers     []struct {
		Name   string `json:"name"`
		Github string `json:"github"`
		Matrix string `json:"matrix"`
	} `json:"maintainers"`
	Platforms            []json.RawMessage `json:"platforms"`
	BadPlatforms         []json.RawMessage `json:"badPlatforms"`
	MainProgram          string            `json:"mainProgram"`
	Position             string            `json:"position"`
	Broken               bool              `json:"broken"`
	Insecure             bool              `json:"insecure"`
	Unfree               bool              `json:"unfree"`
	KnownVulnerabilities []string          `json:"knownVulnerabilities"`
}

type rawPackage struct {
	Pname   string  `json:"pname"`
	Version string  `json:"version"`
	Name    string  `json:"name"`
	Meta    rawMeta `json:"meta"`
}

// decodePackages streams packages.json, which is far too large to load whole.
func decodePackages(r io.Reader) ([]Package, error) {
	d := json.NewDecoder(r)
	if err := seek(d, "packages"); err != nil {
		return nil, err
	}
	if t, err := d.Token(); err != nil || t != json.Delim('{') {
		return nil, fmt.Errorf("unexpected package index format")
	}
	var out []Package
	pythons := map[string]string{} // minor version by attribute
	for d.More() {
		key, err := d.Token()
		if err != nil {
			return nil, err
		}
		attr, _ := key.(string)
		var raw rawPackage
		if skipCollection(attr) {
			var skip json.RawMessage
			if err := d.Decode(&skip); err != nil {
				return nil, err
			}
			continue
		}
		if err := d.Decode(&raw); err != nil {
			return nil, fmt.Errorf("%s: %w", attr, err)
		}
		if attr == "python3" {
			pythons["default"] = strings.Join(strings.SplitN(raw.Version, ".", 3)[:2], "")
		}
		out = append(out, convertPackage(attr, raw))
	}
	// Python packages are listed once per interpreter. Keep the default one,
	// under the name people should use.
	if v := pythons["default"]; v != "" {
		kept := out[:0]
		for _, p := range out {
			if m := pythonSet.FindStringSubmatch(p.Attr); m != nil {
				if m[1] != v {
					continue
				}
				p.Attr = "python3Packages." + p.Attr[len(m[0]):]
			}
			kept = append(kept, p)
		}
		out = kept
	}
	return out, nil
}

var (
	pythonSet = regexp.MustCompile(`^python(3\d+)Packages\.`)
	// Sets that repeat another set for a different compiler, kernel or OS.
	duplicateSets = regexp.MustCompile(`^(linuxKernel|linuxPackages_[a-z_0-9]+|perl5Packages|ocamlPackages_latest|rubyPackages_[0-9_]+|php8\dExtensions|php8\dPackages|lua5[1235]Packages|chickenPackages_6|freebsd|openbsd|netbsd|darwin|lixPackageSets|nixComponents\w*|python27Packages|pypy\w*Packages|dockerTools|tests)\.`)
)

func skipCollection(attr string) bool { return duplicateSets.MatchString(attr) }

func seek(d *json.Decoder, key string) error {
	if t, err := d.Token(); err != nil || t != json.Delim('{') {
		return fmt.Errorf("unexpected index format: %v", err)
	}
	for d.More() {
		t, err := d.Token()
		if err != nil {
			return err
		}
		if t == key {
			return nil
		}
		var skip json.RawMessage
		if err := d.Decode(&skip); err != nil {
			return err
		}
	}
	return fmt.Errorf("the index has no %q section", key)
}

func firstString(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var l []string
	if json.Unmarshal(raw, &l) == nil && len(l) > 0 {
		return l[0]
	}
	return ""
}

var (
	githubName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]*$`)
	matrixName = regexp.MustCompile(`^@[^\s:/?#]+:[A-Za-z0-9.-]+(:\d+)?$`)
)

func convertPackage(attr string, r rawPackage) Package {
	m := r.Meta
	p := Package{Attr: attr, Name: r.Pname, Version: r.Version, Description: strings.TrimSpace(m.Description), Program: m.MainProgram, Free: true}
	if p.Name == "" {
		p.Name = attr[strings.LastIndex(attr, ".")+1:]
	}
	p.Long = strings.TrimSpace(m.LongDescription)
	p.Homepage, p.Changelog = firstString(m.Homepage), firstString(m.Changelog)
	p.Position, p.Broken, p.Insecure, p.Problems = m.Position, m.Broken, m.Insecure, m.KnownVulnerabilities

	type license struct {
		FullName, ShortName, SpdxID string
		Free                        *bool
	}
	var ls []json.RawMessage
	if json.Unmarshal(m.License, &ls) != nil && len(m.License) > 0 {
		ls = []json.RawMessage{m.License}
	}
	for _, raw := range ls {
		var l license
		name := ""
		if json.Unmarshal(raw, &l) == nil {
			name = l.SpdxID
			if name == "" {
				name = l.FullName
			}
			if name == "" {
				name = l.ShortName
			}
			if l.Free != nil && !*l.Free {
				p.Free = false
			}
		} else {
			json.Unmarshal(raw, &name)
		}
		if name != "" && !slices.Contains(p.Licenses, name) {
			p.Licenses = append(p.Licenses, name)
		}
	}
	if m.Unfree {
		p.Free = false
	}
	for _, x := range m.Maintainers {
		n := x.Github
		if n == "" {
			n = x.Name
		}
		if n != "" {
			p.Maintainers = append(p.Maintainers, n)
			who := Person{Name: x.Name}
			if githubName.MatchString(x.Github) {
				who.GitHub = x.Github
			}
			if matrixName.MatchString(x.Matrix) {
				who.Matrix = x.Matrix
			}
			p.People = append(p.People, who)
		}
	}
	if len(m.Platforms) == 0 {
		p.Platforms = platformNames(-1) // no restriction declared
	}
	var bad []string
	for _, raw := range m.BadPlatforms {
		bad = append(bad, firstString(raw))
	}
	for _, raw := range m.Platforms {
		names := []string{firstString(raw)}
		if names[0] == "" {
			names = matchPlatform(raw)
		}
		for _, s := range names {
			if platformMask([]string{s}) != 0 && !slices.Contains(bad, s) && !slices.Contains(p.Platforms, s) {
				p.Platforms = append(p.Platforms, s)
			}
		}
	}
	return p
}

// matchPlatform lists the systems covered by a platform pattern such as
// {"cpu": {"bits": 64}, "kernel": {"name": "linux"}}.
func matchPlatform(raw json.RawMessage) []string {
	var want struct {
		CPU struct {
			Bits         int
			Family, Name string
		}
		Kernel struct {
			Name     string
			Families map[string]any
		}
	}
	if json.Unmarshal(raw, &want) != nil {
		return nil
	}
	var out []string
	for _, s := range model.Systems { // all of them are 64 bit
		arch, kernel, _ := strings.Cut(s, "-")
		family := map[string]string{"x86_64": "x86", "aarch64": "arm"}[arch]
		_, darwin := want.Kernel.Families["darwin"]
		if (want.CPU.Bits == 0 || want.CPU.Bits == 64) && (want.CPU.Family == "" || want.CPU.Family == family) &&
			(want.CPU.Name == "" || want.CPU.Name == arch) && (want.Kernel.Name == "" && len(want.Kernel.Families) == 0 ||
			want.Kernel.Name == kernel || darwin && kernel == "darwin") {
			out = append(out, s)
		}
	}
	return out
}

func collectionOf(attr string) string {
	if i := strings.LastIndex(attr, "."); i > 0 {
		return attr[:i]
	}
	return ""
}

func (c *Catalog) storePackages(ctx context.Context, release, rev string, pkgs []Package) error {
	tx, err := c.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, q := range []string{
		"DELETE FROM packages_fts WHERE rowid IN (SELECT id FROM packages WHERE release = ?)",
		"DELETE FROM packages WHERE release = ?",
	} {
		if _, err := tx.ExecContext(ctx, q, release); err != nil {
			return err
		}
	}
	ins, err := tx.PrepareContext(ctx, "INSERT OR IGNORE INTO packages VALUES(NULL,?,?,?,?,?,?,?,?,?,?,?,?)")
	if err != nil {
		return err
	}
	fts, err := tx.PrepareContext(ctx, "INSERT INTO packages_fts(rowid, attr, name, program, description) VALUES(?,?,?,?,?)")
	if err != nil {
		return err
	}
	for _, p := range pkgs {
		set := collectionOf(p.Attr)
		weight := 0
		if _, ok := popularCategory[p.Attr]; ok {
			weight += 140
		}
		if set == "" {
			weight += 20
		} else if set == "kdePackages" || collections[set] != "" && collections[set] != "plugins" {
			weight += 8
		} else if collections[set] == "" {
			weight -= 60 // libraries of one language
		}
		if p.Program != "" {
			weight += 10
		}
		if p.Broken || p.Insecure {
			weight -= 15
		}
		category := categorize(p.Attr, set, p.Program, p.Position, p.Description)
		info, err := json.Marshal(p.PackageInfo)
		if err != nil {
			return err
		}
		res, err := ins.ExecContext(ctx, release, p.Attr, p.Name, p.Version, p.Program, p.Description, category, set, p.Free, platformMask(p.Platforms), weight, info)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			continue
		}
		id, _ := res.LastInsertId()
		if _, err := fts.ExecContext(ctx, id, p.Attr, p.Name, p.Program, p.Description); err != nil {
			return err
		}
	}
	if err := record(ctx, tx, "packages", release, rev, len(pkgs)); err != nil {
		return err
	}
	return tx.Commit()
}

func record(ctx context.Context, tx *sql.Tx, id, release, rev string, count int) error {
	_, err := tx.ExecContext(ctx, "INSERT OR REPLACE INTO sources(id, release, revision, count, synced, error) VALUES(?,?,?,?,?,'')",
		id, release, rev, count, time.Now().Unix())
	return err
}

type rawOption struct {
	Declarations []json.RawMessage `json:"declarations"`
	Default      json.RawMessage   `json:"default"`
	Example      json.RawMessage   `json:"example"`
	Description  json.RawMessage   `json:"description"`
	Loc          []string          `json:"loc"`
	ReadOnly     bool              `json:"readOnly"`
	Type         string            `json:"type"`
}

func literal(raw json.RawMessage) string {
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	var l struct {
		Text string `json:"text"`
	}
	if json.Unmarshal(raw, &l) == nil && l.Text != "" {
		return strings.TrimSpace(l.Text)
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	return string(raw)
}

func (c *Catalog) syncOptions(ctx context.Context, id string, o SyncOptions) (int, error) {
	var data []byte
	var rev string
	if id == "nixos" {
		o.Log("Downloading the NixOS options of nixos-%s", o.Release)
		body, r, err := c.channelFile(ctx, id, "options.json.br", o)
		if err != nil || body == nil {
			return -1, err
		}
		defer body.Close()
		rev = r
		if data, err = io.ReadAll(body); err != nil {
			return 0, err
		}
	} else {
		if c.Nix == "" {
			return 0, fmt.Errorf("needs nix, which is not installed on this machine")
		}
		var err error
		if data, rev, err = c.buildOptions(ctx, id, o); err != nil || data == nil {
			return -1, err
		}
	}
	return c.LoadOptions(ctx, id, o.Release, rev, data)
}

// LoadOptions replaces the options of a module system with the contents of an
// options.json and returns their number.
func (c *Catalog) LoadOptions(ctx context.Context, source, release, revision string, data []byte) (int, error) {
	var raw map[string]rawOption
	if err := json.Unmarshal(data, &raw); err != nil {
		return 0, fmt.Errorf("parse options: %w", err)
	}
	if len(raw) == 0 {
		return 0, fmt.Errorf("the option index is empty")
	}
	return len(raw), c.storeOptions(ctx, source, release, revision, raw)
}

//go:embed system-manager-options.nix
var systemManagerOptions string

// buildOptions produces options.json for sources that do not publish one.
func (c *Catalog) buildOptions(ctx context.Context, id string, o SyncOptions) ([]byte, string, error) {
	name := map[string]string{"home": "home-manager", "darwin": "nix-darwin", "system-manager": "system-manager"}[id]
	k, ok := known.Lookup(name)
	if !ok {
		return nil, "", fmt.Errorf("unknown source %q", id)
	}
	url := k.URLFor("nixos-" + o.Release)
	rev, err := c.commit(ctx, url)
	if err != nil {
		return nil, "", err
	}
	var have string
	c.db.QueryRowContext(ctx, "SELECT revision FROM sources WHERE id = ? AND release = ? AND count > 0", id, o.Release).Scan(&have)
	if have == rev && rev != "" && !o.Force {
		c.db.ExecContext(ctx, "UPDATE sources SET synced = ?, error = '' WHERE id = ? AND release = ?", time.Now().Unix(), id, o.Release)
		return nil, rev, nil
	}
	o.Log("Building the %s option index from %s", SourceTitle(id), url)
	pinned := strings.TrimSuffix(url, "/"+strings.TrimPrefix(url, k.URL+"/")) + "/" + rev
	if id == "system-manager" {
		expr := fmt.Sprintf("(%s) (builtins.getFlake %q)", systemManagerOptions, pinned)
		out, err := c.nix(ctx, "eval", "--json", "--expr", expr)
		return out, rev, err
	}
	attr, file := "docs-json", "share/doc/home-manager/options.json"
	if id == "darwin" {
		attr, file = "optionsJSON", "share/doc/darwin/options.json"
	}
	out, err := c.nix(ctx, "build", "--no-link", "--print-out-paths", pinned+"#"+attr)
	if err != nil {
		return nil, "", err
	}
	data, err := os.ReadFile(filepath.Join(strings.TrimSpace(string(out)), file))
	return data, rev, err
}

// commit returns the commit that a flake reference points to now.
func (c *Catalog) commit(ctx context.Context, url string) (string, error) {
	if c.Pin != nil {
		if pinned := c.Pin(ctx, url); pinned != "" {
			return path.Base(pinned), nil // none of these references has a folder
		}
	}
	meta, err := c.nix(ctx, "flake", "metadata", "--json", url)
	if err != nil {
		return "", err
	}
	var m struct {
		Locked struct {
			Rev string `json:"rev"`
		} `json:"locked"`
	}
	err = json.Unmarshal(meta, &m)
	return m.Locked.Rev, err
}

func (c *Catalog) nix(ctx context.Context, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, c.Nix, append([]string{"--extra-experimental-features", "nix-command flakes",
		"--option", "accept-flake-config", "false"}, args...)...)
	var out, errs bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errs
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(errs.String())
		if i := strings.LastIndex(msg, "error:"); i >= 0 {
			msg = strings.TrimSpace(msg[i+len("error:"):])
		}
		if len(msg) > 400 {
			msg = msg[:400] + "…"
		}
		return nil, fmt.Errorf("nix %s: %s", args[0], msg)
	}
	return out.Bytes(), nil
}

var storePrefix = regexp.MustCompile(`^/nix/store/[a-z0-9]{32}-[^/]+/`)

func (c *Catalog) storeOptions(ctx context.Context, source, release, rev string, raw map[string]rawOption) error {
	tx, err := c.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, q := range []string{
		"DELETE FROM options_fts WHERE rowid IN (SELECT id FROM options WHERE source = ? AND release = ?)",
		"DELETE FROM options WHERE source = ? AND release = ?",
	} {
		if _, err := tx.ExecContext(ctx, q, source, release); err != nil {
			return err
		}
	}
	ins, err := tx.PrepareContext(ctx, "INSERT INTO options VALUES(NULL,?,?,?,?,?,?,?,?,?,?,?)")
	if err != nil {
		return err
	}
	fts, err := tx.PrepareContext(ctx, "INSERT INTO options_fts(rowid, path, words, description) VALUES(?,?,?,?)")
	if err != nil {
		return err
	}
	for path, r := range raw {
		// Options below <imports = […]> belong to services that packages bring
		// along. A configuration cannot set them by this path.
		if r.ReadOnly || strings.HasPrefix(path, "_module.") || strings.HasPrefix(path, "<imports") {
			continue
		}
		var declared []string
		for _, d := range r.Declarations {
			var s string
			if json.Unmarshal(d, &s) != nil {
				var link struct{ Name, URL string }
				json.Unmarshal(d, &link)
				if s = strings.Trim(link.Name, "<>"); strings.Contains(s, "/") {
					_, s, _ = strings.Cut(s, "/") // <home-manager/modules/…>
				}
			}
			if s = storePrefix.ReplaceAllString(s, ""); s != "" {
				declared = append(declared, s)
			}
		}
		first := ""
		if len(declared) > 0 {
			first = declared[0]
		}
		desc := literal(r.Description)
		depth := strings.Count(path, ".")
		module := strings.HasSuffix(path, ".enable") && depth <= 3 && !strings.Contains(path, "<")
		weight := 30 - 4*depth
		if module {
			weight += 20
		}
		if strings.Contains(path, "<") || strings.Contains(path, "*") {
			weight -= 6
		}
		if commonOptions[path] {
			weight += 100
		}
		res, err := ins.ExecContext(ctx, source, release, path, r.Type, desc, literal(r.Default), literal(r.Example),
			strings.Join(declared, "\n"), optionCategory(first), module, weight)
		if err != nil {
			return err
		}
		id, _ := res.LastInsertId()
		if _, err := fts.ExecContext(ctx, id, path, splitWords(path), desc); err != nil {
			return err
		}
	}
	if err := record(ctx, tx, source, release, rev, len(raw)); err != nil {
		return err
	}
	return tx.Commit()
}

// splitWords breaks camelCase so that "virtual hosts" finds virtualHosts.
func splitWords(s string) string {
	var b strings.Builder
	rs := []rune(s)
	for i, r := range rs {
		if i > 0 && unicode.IsUpper(r) && (unicode.IsLower(rs[i-1]) || i+1 < len(rs) && unicode.IsLower(rs[i+1])) {
			b.WriteByte(' ')
		}
		b.WriteRune(r)
	}
	return b.String()
}

var hardwareEntry = regexp.MustCompile(`(?m)^\s*(?:"([^"]+)"|([A-Za-z_][A-Za-z0-9_'-]*))\s*=\s*(?:import\s+)?\./`)

// syncHardware reads the profile names from the project's flake.nix, which
// works without Nix.
func (c *Catalog) syncHardware(ctx context.Context) (int, error) {
	res, err := get(ctx, "GET", "https://raw.githubusercontent.com/NixOS/nixos-hardware/master/flake.nix")
	if err != nil {
		return 0, err
	}
	defer res.Body.Close()
	src, err := io.ReadAll(io.LimitReader(res.Body, 4<<20))
	if err != nil {
		return 0, err
	}
	var names []string
	for _, m := range hardwareEntry.FindAllStringSubmatch(string(src), -1) {
		// nixosTests is an output of the flake, not a profile.
		if n := m[1] + m[2]; n != "nixosTests" && !slices.Contains(names, n) {
			names = append(names, n)
		}
	}
	if len(names) < 100 {
		return 0, fmt.Errorf("found only %d profiles, the upstream format may have changed", len(names))
	}
	return len(names), c.LoadHardware(ctx, names)
}

// LoadHardware replaces the list of nixos-hardware profiles.
func (c *Catalog) LoadHardware(ctx context.Context, names []string) error {
	tx, err := c.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec("DELETE FROM hardware"); err != nil {
		return err
	}
	for _, n := range names {
		title, vendor := hardwareTitle(n)
		if _, err := tx.Exec("INSERT INTO hardware VALUES(?,?,?)", n, title, vendor); err != nil {
			return err
		}
	}
	if err := record(ctx, tx, "hardware", Unstable, "", len(names)); err != nil {
		return err
	}
	return tx.Commit()
}

var vendorNames = map[string]string{
	"hp": "HP", "msi": "MSI", "gpd": "GPD", "nxp": "NXP", "gmktec": "GMKtec", "mnt": "MNT", "ucm": "Compulab", "milkv": "Milk-V",
	"starfive": "StarFive", "pcengines": "PC Engines", "asrock": "ASRock", "asus": "ASUS", "friendlyarm": "FriendlyARM", "rock": "Radxa",
	"microsoft": "Microsoft", "common": "Generic", "raspberry": "Raspberry Pi", "system76": "System76", "tuxedo": "TUXEDO", "omen": "HP Omen",
	"beagleboard": "BeagleBoard", "onenetbook": "One-Netbook", "pine64": "PINE64", "bananapi": "Banana Pi", "aoostar": "AOOSTAR",
}

func hardwareTitle(attr string) (title, vendor string) {
	parts := strings.Split(attr, "-")
	vendor = vendorNames[parts[0]]
	if vendor == "" {
		vendor = strings.ToUpper(parts[0][:1]) + parts[0][1:]
	}
	rest := parts[1:]
	if parts[0] == "raspberry" && len(rest) > 0 {
		rest = rest[1:]
	}
	for i, p := range rest {
		switch strings.ToLower(p) {
		case "amd", "xps", "cpu", "gpu", "pc", "ssd", "hdd", "nuc", "rog", "hidpi", "ai", "imx8", "ii", "oled", "ibm":
			rest[i] = strings.ToUpper(p)
		case "nvidia":
			rest[i] = "NVIDIA"
		case "thinkpad":
			rest[i] = "ThinkPad"
		case "ideapad":
			rest[i] = "IdeaPad"
		case "macbook":
			rest[i] = "MacBook"
		case "elitebook":
			rest[i] = "EliteBook"
		case "probook":
			rest[i] = "ProBook"
		default:
			if p != "" && (len(p) > 3 || i == 0) && p[0] >= 'a' && p[0] <= 'z' && strings.Trim(p, "abcdefghijklmnopqrstuvwxyz") == "" {
				rest[i] = strings.ToUpper(p[:1]) + p[1:]
			} else if len(p) <= 5 && strings.Trim(p, "abcdefghijklmnopqrstuvwxyz") != "" && !strings.HasSuffix(p, "th") && !strings.HasPrefix(p, "gen") {
				rest[i] = strings.ToUpper(p)
			}
		}
	}
	if vendor == "Generic" {
		return strings.Join(rest, " "), vendor
	}
	return strings.TrimSpace(vendor + " " + strings.Join(rest, " ")), vendor
}
