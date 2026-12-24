package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"time"
)

// Release is a published version: generated code and a lock file, stored as a
// tagged commit.
type Release struct {
	Number  int          `json:"number"`
	Commit  string       `json:"commit"`
	Rev     int          `json:"rev" jsonschema:"version of the flake it was made from"`
	Notes   string       `json:"notes,omitempty"`
	Level   string       `json:"checked" jsonschema:"how far it was checked: vet, code, lock, eval, build or verify"`
	Results []UnitResult `json:"results,omitempty"`
	Created time.Time    `json:"created"`
}

// Tag is the git tag of a release.
func (r Release) Tag() string { return fmt.Sprintf("v%d", r.Number) }

// UnitResult is what checking one unit found out.
type UnitResult struct {
	Unit        string   `json:"unit" jsonschema:"kind/name, or kind/name:format for an image"`
	Drv         string   `json:"drv,omitempty" jsonschema:"derivation; two releases with the same one are identical"`
	Out         string   `json:"out,omitempty" jsonschema:"store path, when it was built"`
	SizeMiB     float64  `json:"size_mib,omitempty" jsonschema:"size of the result with everything it needs"`
	Warnings    []string `json:"warnings,omitempty"`
	Verified    bool     `json:"verified,omitempty"`
	Seconds     float64  `json:"seconds,omitempty"`
	Explanation any      `json:"-"`
}

const releaseColumns = "number, commit_id, rev, notes, level, results, created"

func scanRelease(r scanner) (Release, error) {
	var x Release
	var results string
	var created int64
	if err := r.Scan(&x.Number, &x.Commit, &x.Rev, &x.Notes, &x.Level, &results, &created); err != nil {
		return x, translate(err)
	}
	x.Created = at(created)
	return x, json.Unmarshal([]byte(results), &x.Results)
}

// CreateRelease adds the next release. commit is called with its number and
// returns the id of the commit it was stored as.
func (s *Store) CreateRelease(ctx context.Context, flake int64, r Release, commit func(number int) (string, error)) (Release, error) {
	err := s.tx(ctx, func(tx *sql.Tx) error {
		if err := tx.QueryRowContext(ctx, "SELECT coalesce(max(number), 0) + 1 FROM releases WHERE flake_id = ?", flake).Scan(&r.Number); err != nil {
			return err
		}
		var err error
		if r.Commit, err = commit(r.Number); err != nil {
			return err
		}
		created := now()
		r.Created = at(created)
		_, err = tx.ExecContext(ctx, "INSERT INTO releases(flake_id, "+releaseColumns+") VALUES(?, ?, ?, ?, ?, ?, ?, ?)", flake, r.Number, r.Commit, r.Rev, r.Notes, r.Level, encode(r.Results), created)
		return translate(err)
	})
	return r, err
}

// UpdateRelease stores new results of checks.
func (s *Store) UpdateRelease(ctx context.Context, flake int64, number int, level string, results []UnitResult) error {
	return s.exec(ctx, "UPDATE releases SET level = ?, results = ? WHERE flake_id = ? AND number = ?", level, encode(results), flake, number)
}

// Release finds a release; number 0 means the latest.
func (s *Store) Release(ctx context.Context, flake int64, number int) (Release, error) {
	return scanRelease(s.db.QueryRowContext(ctx, "SELECT "+releaseColumns+" FROM releases WHERE flake_id = ? AND (number = ? OR ? = 0) ORDER BY number DESC LIMIT 1", flake, number, number))
}

// Releases lists releases, the latest first.
func (s *Store) Releases(ctx context.Context, flake int64) ([]Release, error) {
	return list(ctx, s, scanRelease, "SELECT "+releaseColumns+" FROM releases WHERE flake_id = ? ORDER BY number DESC", flake)
}

// Mirror is a repository that releases are pushed to.
type Mirror struct {
	ID        int64     `json:"id"`
	URL       string    `json:"url"`
	Service   string    `json:"service,omitempty" jsonschema:"github, gitlab or codeberg, when it is pushed with the connected account of the owner"`
	Username  string    `json:"username,omitempty"`
	Secret    string    `json:"-"` // access token, or private key
	PublicKey string    `json:"public_key,omitempty" jsonschema:"add this key to the repository with write access"`
	Auto      bool      `json:"auto" jsonschema:"push every new release"`
	Pushed    time.Time `json:"pushed,omitzero"`
	Release   int       `json:"pushed_release,omitempty"`
	Error     string    `json:"error,omitempty"`
	Locked    bool      `json:"-"` // the secret cannot be decrypted
}

const mirrorColumns = "id, url, username, secret, public_key, auto, pushed, pushed_release, error, service"

func (s *Store) scanMirror(r scanner) (Mirror, error) {
	var m Mirror
	var pushed int64
	err := r.Scan(&m.ID, &m.URL, &m.Username, &m.Secret, &m.PublicKey, &m.Auto, &pushed, &m.Release, &m.Error, &m.Service)
	if err != nil {
		return m, translate(err)
	}
	m.Pushed = at(pushed)
	m.Secret, err = s.box.Open(m.Secret, m.place())
	m.Locked = err != nil // the others still work
	return m, nil
}

// place ties the secret to the address it is for.
func (m *Mirror) place() string { return "mirror " + m.URL }

// AddMirror stores a mirror.
func (s *Store) AddMirror(ctx context.Context, flake int64, m Mirror) (Mirror, error) {
	r, err := s.db.ExecContext(ctx, "INSERT INTO mirrors(flake_id, url, username, secret, public_key, auto, service, created) VALUES(?, ?, ?, ?, ?, ?, ?, ?)", flake, m.URL, m.Username, s.box.Seal(m.Secret, m.place()), m.PublicKey, m.Auto, m.Service, now())
	if err != nil {
		return m, translate(err)
	}
	id, _ := r.LastInsertId()
	return s.Mirror(ctx, flake, id)
}

// Mirror finds a mirror of a flake.
func (s *Store) Mirror(ctx context.Context, flake, id int64) (Mirror, error) {
	return s.scanMirror(s.db.QueryRowContext(ctx, "SELECT "+mirrorColumns+" FROM mirrors WHERE flake_id = ? AND id = ?", flake, id))
}

// Mirrors lists the mirrors of a flake.
func (s *Store) Mirrors(ctx context.Context, flake int64) ([]Mirror, error) {
	return list(ctx, s, s.scanMirror, "SELECT "+mirrorColumns+" FROM mirrors WHERE flake_id = ? ORDER BY id", flake)
}

// MirrorPushed records the result of a push.
func (s *Store) MirrorPushed(ctx context.Context, id int64, release int, failure string) error {
	if failure != "" {
		return s.exec(ctx, "UPDATE mirrors SET error = ? WHERE id = ?", failure, id)
	}
	return s.exec(ctx, "UPDATE mirrors SET error = '', pushed = ?, pushed_release = ? WHERE id = ?", now(), release, id)
}

// DeleteMirror forgets a mirror.
func (s *Store) DeleteMirror(ctx context.Context, flake, id int64) error {
	return s.exec(ctx, "DELETE FROM mirrors WHERE flake_id = ? AND id = ?", flake, id)
}
