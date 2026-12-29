package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"
	"time"

	"nixplore/internal/model"
)

// Visibility says who can see a flake.
type Visibility string

// Visibilities.
const (
	Private  Visibility = "private"  // only the owner
	Unlisted Visibility = "unlisted" // everybody who knows the secret address
	Public   Visibility = "public"   // everybody, and it is listed
)

// Visibilities in ascending order.
var Visibilities = []Visibility{Private, Unlisted, Public}

// Flake is a stored flake.
type Flake struct {
	ID         int64        `json:"-"`
	OwnerID    int64        `json:"-"`
	Owner      string       `json:"owner"`
	Doc        *model.Flake `json:"flake"`
	Lock       string       `json:"-"` // flake.lock
	Rev        int          `json:"rev" jsonschema:"number of the last change; pass it with an edit to notice changes made by others"`
	Visibility Visibility   `json:"visibility" jsonschema:"private, unlisted or public"`
	ShareKey   string       `json:"-"`
	ForkedFrom string       `json:"forked_from,omitempty"`
	Created    time.Time    `json:"created"`
	Updated    time.Time    `json:"updated"`
	Releases   int          `json:"releases" jsonschema:"number of the latest release, 0 when there is none"`
	Released   time.Time    `json:"released,omitzero"`
	ReleaseRev int          `json:"-"` // rev the latest release was made from
}

// Ref is the owner/name reference of a flake.
func (f *Flake) Ref() string { return f.Owner + "/" + f.Doc.Name }

const flakeQuery = `SELECT f.id, f.owner_id, u.name, f.doc, f.lock, f.rev, f.visibility, f.share_key, f.forked_from, f.created, f.updated,
  coalesce(r.number, 0), coalesce(r.created, 0), coalesce(r.rev, 0)
FROM flakes f JOIN users u ON u.id = f.owner_id
LEFT JOIN releases r ON r.flake_id = f.id AND r.number = (SELECT max(number) FROM releases WHERE flake_id = f.id) `

func scanFlake(r scanner) (*Flake, error) {
	var f Flake
	var doc string
	var created, updated, released int64
	if err := r.Scan(&f.ID, &f.OwnerID, &f.Owner, &doc, &f.Lock, &f.Rev, &f.Visibility, &f.ShareKey, &f.ForkedFrom, &created, &updated, &f.Releases, &released, &f.ReleaseRev); err != nil {
		return nil, translate(err)
	}
	f.Created, f.Updated, f.Released = at(created), at(updated), at(released)
	return &f, json.Unmarshal([]byte(doc), &f.Doc)
}

// CreateFlake stores a new flake.
func (s *Store) CreateFlake(ctx context.Context, owner int64, doc *model.Flake, lock string, v Visibility, shareKey, forkedFrom, summary string) (*Flake, error) {
	var id int64
	err := s.tx(ctx, func(tx *sql.Tx) error {
		t := now()
		r, err := tx.ExecContext(ctx, "INSERT INTO flakes(owner_id, name, doc, lock, visibility, share_key, forked_from, created, updated) VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?)",
			owner, doc.Name, encode(doc), lock, v, shareKey, forkedFrom, t, t)
		if err != nil {
			return translate(err)
		}
		id, _ = r.LastInsertId()
		_, err = tx.ExecContext(ctx, "INSERT INTO history(flake_id, rev, doc, summary, created) VALUES(?, 1, ?, ?, ?)", id, encode(doc), summary, t)
		return err
	})
	if err != nil {
		return nil, err
	}
	return s.FlakeByID(ctx, id)
}

// Flake finds a flake by owner and name.
func (s *Store) Flake(ctx context.Context, owner, name string) (*Flake, error) {
	return scanFlake(s.db.QueryRowContext(ctx, flakeQuery+"WHERE u.name = ? AND f.name = ?", owner, name))
}

// FlakeByID finds a flake by its internal number.
func (s *Store) FlakeByID(ctx context.Context, id int64) (*Flake, error) {
	return scanFlake(s.db.QueryRowContext(ctx, flakeQuery+"WHERE f.id = ?", id))
}

// FlakeByKey finds a shared flake by the secret in its address.
func (s *Store) FlakeByKey(ctx context.Context, key string) (*Flake, error) {
	return scanFlake(s.db.QueryRowContext(ctx, flakeQuery+"WHERE f.share_key = ? AND f.visibility <> 'private'", key))
}

// FlakeFilter selects flakes. Empty fields do not restrict the result.
type FlakeFilter struct {
	Owner  int64
	Viewer int64 // leaves out flakes this account cannot list; 0 for visitors
	All    bool  // ignore Viewer
	Query  string
	Tag    string
	Kind   model.Kind // has a unit of this kind
	Limit  int
	Offset int
}

// Flakes lists flakes, the latest change first, and counts all matches.
func (s *Store) Flakes(ctx context.Context, q FlakeFilter) ([]*Flake, int, error) {
	where, args := []string{"1"}, []any{}
	add := func(cond string, a ...any) { where, args = append(where, cond), append(args, a...) }
	if q.Owner != 0 {
		add("f.owner_id = ?", q.Owner)
	}
	if !q.All {
		add("(f.visibility = 'public' AND EXISTS(SELECT 1 FROM releases WHERE flake_id = f.id) OR f.owner_id = ?)", q.Viewer)
	}
	for _, w := range strings.Fields(q.Query) {
		p := like(w)
		add(`(f.name LIKE ? ESCAPE '\' OR u.name LIKE ? ESCAPE '\' OR json_extract(f.doc, '$.description') LIKE ? ESCAPE '\'
  OR EXISTS(SELECT 1 FROM json_each(f.doc, '$.tags') WHERE value LIKE ? ESCAPE '\')
  OR EXISTS(SELECT 1 FROM json_each(f.doc, '$.units') WHERE json_extract(value, '$.name') LIKE ? ESCAPE '\'))`, p, p, p, p, p)
	}
	if q.Tag != "" {
		add("EXISTS(SELECT 1 FROM json_each(f.doc, '$.tags') WHERE value = ?)", q.Tag)
	}
	if q.Kind != "" {
		add("EXISTS(SELECT 1 FROM json_each(f.doc, '$.units') WHERE json_extract(value, '$.kind') = ?)", q.Kind)
	}
	cond := "WHERE " + strings.Join(where, " AND ")
	var total int
	if err := s.db.QueryRowContext(ctx, "SELECT count(*) FROM flakes f JOIN users u ON u.id = f.owner_id "+cond, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	if q.Limit <= 0 {
		q.Limit = 50
	}
	flakes, err := list(ctx, s, scanFlake, flakeQuery+cond+" ORDER BY f.updated DESC, f.id DESC LIMIT ? OFFSET ?", append(args, q.Limit, q.Offset)...)
	return flakes, total, err
}

// Tags counts the categories of public flakes.
func (s *Store) Tags(ctx context.Context) (map[string]int, error) {
	out := map[string]int{}
	_, err := list(ctx, s, func(r scanner) (int, error) {
		var tag string
		var n int
		err := r.Scan(&tag, &n)
		out[tag] = n
		return n, err
	}, "SELECT t.value, count(*) FROM flakes f, json_each(f.doc, '$.tags') t WHERE f.visibility = 'public' AND EXISTS(SELECT 1 FROM releases WHERE flake_id = f.id) GROUP BY t.value")
	return out, err
}

// keepHistory is how many versions of a flake can be restored. The privacy policy
// says so, too.
const keepHistory = 200

// SaveFlake replaces the contents of a flake. rev is the version the change
// is based on, or 0 to overwrite whatever is there.
func (s *Store) SaveFlake(ctx context.Context, id int64, rev int, doc *model.Flake, summary string) (*Flake, error) {
	err := s.tx(ctx, func(tx *sql.Tx) error {
		var current int
		if err := tx.QueryRowContext(ctx, "SELECT rev FROM flakes WHERE id = ?", id).Scan(&current); err != nil {
			return translate(err)
		}
		if rev != 0 && rev != current {
			return ErrConflict
		}
		t := now()
		if _, err := tx.ExecContext(ctx, "UPDATE flakes SET doc = ?, name = ?, rev = ?, updated = ? WHERE id = ?", encode(doc), doc.Name, current+1, t, id); err != nil {
			return translate(err)
		}
		if _, err := tx.ExecContext(ctx, "INSERT INTO history(flake_id, rev, doc, summary, created) VALUES(?, ?, ?, ?, ?)", id, current+1, encode(doc), summary, t); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, "DELETE FROM history WHERE flake_id = ? AND rev <= ?", id, current+1-keepHistory)
		return err
	})
	if err != nil {
		return nil, err
	}
	return s.FlakeByID(ctx, id)
}

// SetLock stores flake.lock. The lock file is not part of the history.
func (s *Store) SetLock(ctx context.Context, id int64, lock string) error {
	return s.exec(ctx, "UPDATE flakes SET lock = ? WHERE id = ?", lock, id)
}

// SetVisibility changes who can see a flake, and its secret address.
func (s *Store) SetVisibility(ctx context.Context, id int64, v Visibility, shareKey string) error {
	return s.exec(ctx, "UPDATE flakes SET visibility = ?, share_key = ? WHERE id = ?", v, shareKey, id)
}

// DeleteFlake removes a flake with its history, releases and jobs.
func (s *Store) DeleteFlake(ctx context.Context, id int64) error {
	return s.exec(ctx, "DELETE FROM flakes WHERE id = ?", id)
}

// Revision is an earlier version of a flake.
type Revision struct {
	Rev     int       `json:"rev"`
	Summary string    `json:"summary"`
	Created time.Time `json:"created"`
}

// History lists the versions of a flake, the latest first.
func (s *Store) History(ctx context.Context, id int64, limit int) ([]Revision, error) {
	if limit <= 0 {
		limit = keepHistory
	}
	return list(ctx, s, func(r scanner) (Revision, error) {
		var v Revision
		var created int64
		err := r.Scan(&v.Rev, &v.Summary, &created)
		v.Created = at(created)
		return v, err
	}, "SELECT rev, summary, created FROM history WHERE flake_id = ? ORDER BY rev DESC LIMIT ?", id, limit)
}

// Revision returns an earlier version of a flake.
func (s *Store) Revision(ctx context.Context, id int64, rev int) (*model.Flake, error) {
	var doc string
	if err := s.db.QueryRowContext(ctx, "SELECT doc FROM history WHERE flake_id = ? AND rev = ?", id, rev).Scan(&doc); err != nil {
		return nil, translate(err)
	}
	var f *model.Flake
	return f, json.Unmarshal([]byte(doc), &f)
}
