package store

import (
	"context"
	"time"
)

// Link is a secret address that lets one machine fetch one unit of a flake,
// also when the flake is private, and report how the installation goes.
type Link struct {
	ID      int64     `json:"id"`
	FlakeID int64     `json:"-"`
	UserID  int64     `json:"-"`
	Unit    string    `json:"unit"`
	Release int       `json:"release,omitempty" jsonschema:"number of the release, none means the latest"`
	Created time.Time `json:"created"`
	Expires time.Time `json:"expires"`
	State   string    `json:"state" jsonschema:"new, running, succeeded or failed"`
	Message string    `json:"message,omitempty" jsonschema:"what the machine reported last"`
	Machine string    `json:"machine,omitempty" jsonschema:"address the machine connected from"`
	Updated time.Time `json:"updated"`
}

const linkColumns = "id, flake_id, user_id, unit, release, created, expires, state, message, machine, updated"

func scanLink(r scanner) (Link, error) {
	var l Link
	var created, expires, updated int64
	err := r.Scan(&l.ID, &l.FlakeID, &l.UserID, &l.Unit, &l.Release, &created, &expires, &l.State, &l.Message, &l.Machine, &updated)
	l.Created, l.Expires, l.Updated = at(created), at(expires), at(updated)
	return l, translate(err)
}

// AddLink stores a link. Only the digest of its secret is kept.
func (s *Store) AddLink(ctx context.Context, l Link, digest string) (Link, error) {
	// Links that ended long ago are not interesting any more.
	if err := s.exec(ctx, "DELETE FROM links WHERE expires < ?", now()-(7*24*time.Hour).Milliseconds()); err != nil && err != ErrNotFound {
		return Link{}, err
	}
	r, err := s.db.ExecContext(ctx, "INSERT INTO links(digest, flake_id, user_id, unit, release, created, expires, updated) VALUES(?, ?, ?, ?, ?, ?, ?, ?)",
		digest, l.FlakeID, l.UserID, l.Unit, l.Release, now(), l.Expires.UnixMilli(), now())
	if err != nil {
		return Link{}, translate(err)
	}
	id, err := r.LastInsertId()
	if err != nil {
		return Link{}, err
	}
	return scanLink(s.db.QueryRowContext(ctx, "SELECT "+linkColumns+" FROM links WHERE id = ?", id))
}

// LinkByDigest finds a link that has not expired.
func (s *Store) LinkByDigest(ctx context.Context, digest string) (Link, error) {
	return scanLink(s.db.QueryRowContext(ctx, "SELECT "+linkColumns+" FROM links WHERE digest = ? AND expires > ?", digest, now()))
}

// Links lists the links of a flake, the newest first.
func (s *Store) Links(ctx context.Context, flake int64) ([]Link, error) {
	return list(ctx, s, scanLink, "SELECT "+linkColumns+" FROM links WHERE flake_id = ? ORDER BY id DESC LIMIT 50", flake)
}

// LinkProgress notes what a machine reports.
func (s *Store) LinkProgress(ctx context.Context, id int64, state, message, machine string) error {
	return s.exec(ctx, "UPDATE links SET state = ?, message = ?, machine = ?, updated = ? WHERE id = ?", state, message, machine, now(), id)
}

// DeleteLink makes a link useless.
func (s *Store) DeleteLink(ctx context.Context, flake, id int64) error {
	return s.exec(ctx, "DELETE FROM links WHERE flake_id = ? AND id = ?", flake, id)
}
