package store

import (
	"context"
	"database/sql"
	"regexp"
	"time"
)

// Uploaded contents lie in files named after their hash. The database knows
// who may use them, so that nobody gets a file by guessing its hash.

// AddBlob notes that an account has uploaded contents.
func (s *Store) AddBlob(ctx context.Context, user int64, hash string, size int64) error {
	_, err := s.db.ExecContext(ctx, "INSERT INTO blobs(user_id, hash, size, used) VALUES(?, ?, ?, ?) ON CONFLICT(user_id, hash) DO UPDATE SET used = excluded.used", user, hash, size, now())
	return err
}

// UseBlob returns the size of contents of an account, and keeps them from
// being removed until they are part of a flake.
func (s *Store) UseBlob(ctx context.Context, user int64, hash string) (int64, error) {
	var size int64
	err := s.db.QueryRowContext(ctx, "UPDATE blobs SET used = ? WHERE user_id = ? AND hash = ? RETURNING size", now(), user, hash).Scan(&size)
	return size, translate(err)
}

// HasBlob reports whether any account uses contents.
func (s *Store) HasBlob(ctx context.Context, hash string) (bool, error) {
	var n int
	err := s.db.QueryRowContext(ctx, "SELECT count(*) FROM (SELECT 1 FROM blobs WHERE hash = ? LIMIT 1)", hash).Scan(&n)
	return n > 0, err
}

var blobField = regexp.MustCompile(`"blob":"([0-9a-f]{64})"`)

// PruneBlobs forgets contents that no flake and no earlier version of one
// refers to, unless they were used recently. 0 means every account.
func (s *Store) PruneBlobs(ctx context.Context, user int64, recent time.Duration) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		type key struct {
			user int64
			hash string
		}
		stale := map[key]bool{}
		rows, err := tx.QueryContext(ctx, "SELECT user_id, hash FROM blobs WHERE (? = 0 OR user_id = ?) AND used < ?", user, user, now()-recent.Milliseconds())
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var k key
			if err := rows.Scan(&k.user, &k.hash); err != nil {
				return err
			}
			stale[k] = true
		}
		if err := rows.Err(); err != nil || len(stale) == 0 {
			return err
		}
		docs, err := tx.QueryContext(ctx, `SELECT f.owner_id, f.doc FROM flakes f WHERE (? = 0 OR f.owner_id = ?) AND instr(f.doc, '"blob":"') > 0
UNION ALL SELECT f.owner_id, h.doc FROM history h JOIN flakes f ON f.id = h.flake_id WHERE (? = 0 OR f.owner_id = ?) AND instr(h.doc, '"blob":"') > 0`, user, user, user, user)
		if err != nil {
			return err
		}
		defer docs.Close()
		for docs.Next() {
			var owner int64
			var doc sql.RawBytes
			if err := docs.Scan(&owner, &doc); err != nil {
				return err
			}
			for _, m := range blobField.FindAllSubmatch(doc, -1) {
				delete(stale, key{owner, string(m[1])})
			}
		}
		if err := docs.Err(); err != nil {
			return err
		}
		docs.Close()
		for k := range stale {
			if _, err := tx.ExecContext(ctx, "DELETE FROM blobs WHERE user_id = ? AND hash = ?", k.user, k.hash); err != nil {
				return err
			}
		}
		return nil
	})
}

// Stored is how many bytes the documents of an account, their history and its
// uploads take.
func (s *Store) Stored(ctx context.Context, user int64) (int64, error) {
	var n int64
	err := s.db.QueryRowContext(ctx, `SELECT
  (SELECT coalesce(sum(size), 0) FROM blobs WHERE user_id = ?) +
  (SELECT coalesce(sum(octet_length(doc) + octet_length(lock)), 0) FROM flakes WHERE owner_id = ?) +
  (SELECT coalesce(sum(octet_length(h.doc)), 0) FROM history h JOIN flakes f ON f.id = h.flake_id WHERE f.owner_id = ?)`, user, user, user).Scan(&n)
	return n, err
}

// ForgetHistory deletes the earlier versions of a flake.
func (s *Store) ForgetHistory(ctx context.Context, flake int64) (int64, error) {
	r, err := s.db.ExecContext(ctx, "DELETE FROM history WHERE flake_id = ? AND rev < (SELECT rev FROM flakes WHERE id = ?)", flake, flake)
	if err != nil {
		return 0, err
	}
	return r.RowsAffected()
}
