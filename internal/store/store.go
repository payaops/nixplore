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
	db *sql.DB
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
`}

// Open opens or creates the database. The file can hold access tokens of
// mirrors, so nobody else may read it.
func Open(path string) (*Store, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	f.Close()
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)&_pragma=foreign_keys(1)&_pragma=busy_timeout(15000)&_txlock=immediate")
	if err != nil {
		return nil, err
	}
	s := &Store{db}
	if err := s.migrate(); err != nil {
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
