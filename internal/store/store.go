// Package store keeps accounts, flakes, releases and jobs in a SQLite file.
// The server and the command line may use the same file at the same time.
package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"modernc.org/sqlite"
	lib "modernc.org/sqlite/lib"

	"nixplore/internal/secret"
)

var (
	// ErrNotFound is returned when a row does not exist.
	ErrNotFound = errors.New("not found")
	// ErrExists is returned when a name is taken.
	ErrExists = errors.New("already exists")
	// ErrConflict is returned when somebody else changed a flake meanwhile.
	ErrConflict = errors.New("the flake was changed in the meantime, reload it and try again")
)

// Store is an open database.
type Store struct {
	db  *sql.DB
	box *secret.Box // encrypts tokens and keys
}

// migrations are applied in order. Released ones are never edited.
var migrations = []string{`
CREATE TABLE users(
  id INTEGER PRIMARY KEY AUTOINCREMENT, name TEXT NOT NULL UNIQUE COLLATE NOCASE, password TEXT NOT NULL DEFAULT '', role TEXT NOT NULL,
  git_name TEXT NOT NULL DEFAULT '', git_email TEXT NOT NULL DEFAULT '', created INTEGER NOT NULL);
CREATE TABLE sessions(
  digest TEXT PRIMARY KEY, user_id INTEGER NOT NULL REFERENCES users ON DELETE CASCADE, expires INTEGER NOT NULL);
CREATE TABLE tokens(
  id INTEGER PRIMARY KEY AUTOINCREMENT, user_id INTEGER NOT NULL REFERENCES users ON DELETE CASCADE, name TEXT NOT NULL,
  digest TEXT NOT NULL UNIQUE, scope TEXT NOT NULL, created INTEGER NOT NULL, used INTEGER NOT NULL DEFAULT 0);
CREATE TABLE flakes(
  id INTEGER PRIMARY KEY AUTOINCREMENT, owner_id INTEGER NOT NULL REFERENCES users ON DELETE CASCADE, name TEXT NOT NULL COLLATE NOCASE,
  doc TEXT NOT NULL, lock TEXT NOT NULL DEFAULT '', rev INTEGER NOT NULL DEFAULT 1, visibility TEXT NOT NULL,
  share_key TEXT NOT NULL UNIQUE, forked_from TEXT NOT NULL DEFAULT '', created INTEGER NOT NULL, updated INTEGER NOT NULL,
  UNIQUE(owner_id, name));
CREATE INDEX flakes_visibility ON flakes(visibility, updated DESC);
CREATE TABLE history(
  flake_id INTEGER NOT NULL REFERENCES flakes ON DELETE CASCADE, rev INTEGER NOT NULL, doc TEXT NOT NULL,
  summary TEXT NOT NULL, created INTEGER NOT NULL, PRIMARY KEY(flake_id, rev)) WITHOUT ROWID;
CREATE TABLE releases(
  flake_id INTEGER NOT NULL REFERENCES flakes ON DELETE CASCADE, number INTEGER NOT NULL, commit_id TEXT NOT NULL,
  rev INTEGER NOT NULL, notes TEXT NOT NULL, level TEXT NOT NULL, results TEXT NOT NULL, created INTEGER NOT NULL,
  PRIMARY KEY(flake_id, number)) WITHOUT ROWID;
CREATE TABLE jobs(
  id INTEGER PRIMARY KEY AUTOINCREMENT, user_id INTEGER NOT NULL REFERENCES users ON DELETE CASCADE,
  flake_id INTEGER REFERENCES flakes ON DELETE CASCADE, kind TEXT NOT NULL, title TEXT NOT NULL, status TEXT NOT NULL,
  steps TEXT NOT NULL DEFAULT '[]', result TEXT NOT NULL DEFAULT '', error TEXT NOT NULL DEFAULT '', pid INTEGER NOT NULL,
  cancel INTEGER NOT NULL DEFAULT 0, created INTEGER NOT NULL, started INTEGER NOT NULL DEFAULT 0, finished INTEGER NOT NULL DEFAULT 0);
CREATE INDEX jobs_flake ON jobs(flake_id, id DESC);
CREATE TABLE mirrors(
  id INTEGER PRIMARY KEY AUTOINCREMENT, flake_id INTEGER NOT NULL REFERENCES flakes ON DELETE CASCADE, url TEXT NOT NULL,
  username TEXT NOT NULL DEFAULT '', secret TEXT NOT NULL DEFAULT '', public_key TEXT NOT NULL DEFAULT '',
  auto INTEGER NOT NULL DEFAULT 0, pushed INTEGER NOT NULL DEFAULT 0, pushed_release INTEGER NOT NULL DEFAULT 0,
  error TEXT NOT NULL DEFAULT '', created INTEGER NOT NULL, UNIQUE(flake_id, url));
CREATE TABLE links(
  id INTEGER PRIMARY KEY AUTOINCREMENT, digest TEXT NOT NULL UNIQUE, flake_id INTEGER NOT NULL REFERENCES flakes ON DELETE CASCADE,
  user_id INTEGER NOT NULL REFERENCES users ON DELETE CASCADE, unit TEXT NOT NULL, release INTEGER NOT NULL DEFAULT 0,
  created INTEGER NOT NULL, expires INTEGER NOT NULL, state TEXT NOT NULL DEFAULT 'new', message TEXT NOT NULL DEFAULT '',
  machine TEXT NOT NULL DEFAULT '', updated INTEGER NOT NULL);
CREATE INDEX links_flake ON links(flake_id, id DESC);
`, `
ALTER TABLE users ADD COLUMN email TEXT NOT NULL DEFAULT '' COLLATE NOCASE;
CREATE UNIQUE INDEX users_email ON users(email) WHERE email <> '';
CREATE TABLE connections(
  user_id INTEGER NOT NULL REFERENCES users ON DELETE CASCADE, service TEXT NOT NULL, subject TEXT NOT NULL, login TEXT NOT NULL,
  token TEXT NOT NULL, refresh TEXT NOT NULL, expires INTEGER NOT NULL, signin INTEGER NOT NULL, created INTEGER NOT NULL,
  PRIMARY KEY(user_id, service)) WITHOUT ROWID;
CREATE UNIQUE INDEX connections_signin ON connections(service, subject) WHERE signin = 1;
CREATE TABLE mail_links(
  digest TEXT PRIMARY KEY, email TEXT NOT NULL, user_id INTEGER REFERENCES users ON DELETE CASCADE, expires INTEGER NOT NULL) WITHOUT ROWID;
ALTER TABLE mirrors ADD COLUMN service TEXT NOT NULL DEFAULT '';
`,
	// Secrets are encrypted from here on, see seal. Older versions would send
	// them as they are, so they must not open the file.
	`SELECT 1`, `
ALTER TABLE users ADD COLUMN minutes INTEGER NOT NULL DEFAULT 0;
CREATE TABLE usage(
  job_id INTEGER PRIMARY KEY, user_id INTEGER NOT NULL REFERENCES users ON DELETE CASCADE,
  started INTEGER NOT NULL, finished INTEGER NOT NULL DEFAULT 0);
CREATE INDEX usage_user ON usage(user_id, started);
CREATE TABLE clouds(
  user_id INTEGER NOT NULL REFERENCES users ON DELETE CASCADE, provider TEXT NOT NULL, token TEXT NOT NULL, created INTEGER NOT NULL,
  PRIMARY KEY(user_id, provider)) WITHOUT ROWID;
CREATE TABLE servers(
  id INTEGER PRIMARY KEY AUTOINCREMENT, user_id INTEGER NOT NULL REFERENCES users ON DELETE CASCADE,
  flake_id INTEGER REFERENCES flakes ON DELETE SET NULL, unit TEXT NOT NULL, provider TEXT NOT NULL, external TEXT NOT NULL DEFAULT '',
  name TEXT NOT NULL UNIQUE, address TEXT NOT NULL DEFAULT '', size TEXT NOT NULL, location TEXT NOT NULL, price TEXT NOT NULL,
  state TEXT NOT NULL, created INTEGER NOT NULL);
CREATE INDEX servers_user ON servers(user_id, id);
`, `
ALTER TABLE jobs ADD COLUMN request TEXT NOT NULL DEFAULT '';
`, `
CREATE TABLE blobs(
  user_id INTEGER NOT NULL REFERENCES users ON DELETE CASCADE, hash TEXT NOT NULL, size INTEGER NOT NULL, used INTEGER NOT NULL,
  PRIMARY KEY(user_id, hash)) WITHOUT ROWID;
CREATE INDEX blobs_hash ON blobs(hash);
`, `
ALTER TABLE users ADD COLUMN theme TEXT NOT NULL DEFAULT 'default';
ALTER TABLE users ADD COLUMN color_mode TEXT NOT NULL DEFAULT 'system';
ALTER TABLE users ADD COLUMN high_contrast INTEGER NOT NULL DEFAULT 0;
`}

// Open opens or creates the database. Tokens and keys in it are encrypted with
// the key in a file. Without a name for that, it is secret.key next to the
// database and made when it is missing.
func Open(path, key string) (*Store, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	f.Close()
	own := key == ""
	if own {
		key = filepath.Join(filepath.Dir(path), "secret.key")
	}
	box, err := secret.OpenBox(key, own)
	if err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)&_pragma=foreign_keys(1)&_pragma=secure_delete(1)&_pragma=busy_timeout(15000)&_txlock=immediate")
	if err != nil {
		return nil, err
	}
	s := &Store{db, box}
	if err = s.migrate(); err == nil {
		err = s.seal()
	}
	if err != nil {
		db.Close()
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return s, nil
}

func (s *Store) migrate() error {
	return s.tx(context.Background(), func(tx *sql.Tx) error {
		var version int
		if err := tx.QueryRow("PRAGMA user_version").Scan(&version); err != nil {
			return err
		}
		if version > len(migrations) {
			return fmt.Errorf("was written by a newer nixplore")
		}
		for i := version; i < len(migrations); i++ {
			if _, err := tx.Exec(migrations[i]); err != nil {
				return err
			}
		}
		_, err := tx.Exec(fmt.Sprintf("PRAGMA user_version = %d", len(migrations)))
		return err
	})
}

// seal encrypts secrets from before version 3 of the database.
func (s *Store) seal() error {
	type row struct {
		id    []any
		value string
	}
	found := false
	err := s.tx(context.Background(), func(tx *sql.Tx) error {
		for _, x := range []struct{ table, column, id, where, place string }{
			{"mirrors", "secret", "id, 0", "id = ? AND 0 = ?", "'mirror ' || url"},
			{"connections", "token", "user_id, service", "user_id = ? AND service = ?", "'token ' || service || ' ' || subject"},
			{"connections", "refresh", "user_id, service", "user_id = ? AND service = ?", "'refresh ' || service || ' ' || subject"},
		} {
			rows, err := tx.Query("SELECT " + x.id + ", " + x.column + ", " + x.place + " FROM " + x.table + " WHERE " + x.column + " <> '' AND " + x.column + " NOT LIKE 'enc:v1:%'")
			if err != nil {
				return err
			}
			var plain []row
			for rows.Next() {
				var a, b any
				var value, place string
				if err := rows.Scan(&a, &b, &value, &place); err != nil {
					rows.Close()
					return err
				}
				plain = append(plain, row{[]any{a, b}, s.box.Seal(value, place)})
			}
			if err := errors.Join(rows.Err(), rows.Close()); err != nil {
				return err
			}
			for _, r := range plain {
				found = true
				if _, err := tx.Exec("UPDATE "+x.table+" SET "+x.column+" = ? WHERE "+x.where, append([]any{r.value}, r.id...)...); err != nil {
					return err
				}
			}
		}
		return nil
	})
	if err != nil || !found {
		return err
	}
	// Nothing of the old text may stay in unused parts of the files.
	for _, q := range []string{"VACUUM", "PRAGMA wal_checkpoint(TRUNCATE)"} {
		if _, err := s.db.Exec(q); err != nil {
			return err
		}
	}
	return nil
}

// Close closes the database.
func (s *Store) Close() error { return s.db.Close() }

func (s *Store) tx(ctx context.Context, f func(*sql.Tx) error) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := f(tx); err != nil {
		return err
	}
	return tx.Commit()
}

// exec runs a statement that has to change a row.
func (s *Store) exec(ctx context.Context, query string, args ...any) error {
	r, err := s.db.ExecContext(ctx, query, args...)
	if err != nil {
		return translate(err)
	}
	if n, _ := r.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

func translate(err error) error {
	var e *sqlite.Error
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return ErrNotFound
	case errors.As(err, &e) && (e.Code() == lib.SQLITE_CONSTRAINT_UNIQUE || e.Code() == lib.SQLITE_CONSTRAINT_PRIMARYKEY):
		return ErrExists
	}
	return err
}

type scanner interface{ Scan(...any) error }

// list collects the rows of a query.
func list[T any](ctx context.Context, s *Store, scan func(scanner) (T, error), query string, args ...any) ([]T, error) {
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []T{}
	for rows.Next() {
		v, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

func now() int64 { return time.Now().UnixMilli() }

func at(ms int64) time.Time {
	if ms == 0 {
		return time.Time{}
	}
	return time.UnixMilli(ms).UTC()
}

func encode(v any) string {
	data, err := json.Marshal(v)
	if err != nil {
		panic(err) // plain data only
	}
	return string(data)
}

func like(s string) string {
	return "%" + strings.NewReplacer(`\`, `\\`, "%", `\%`, "_", `\_`).Replace(s) + "%"
}
