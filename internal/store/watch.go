package store

import (
	"context"
	"fmt"
	"hash/fnv"
	"strconv"
)

// Edit is a change of one of several flakes.
type Edit struct {
	Flake string `json:"flake"`
	Revision
}

// Seen sums up everything that can change about a flake, or without one about
// all flakes of an account, and about its latest jobs unless they do not
// matter. The number goes up with every edit; see Edits.
func (s *Store) Seen(ctx context.Context, user, flake int64, jobs bool) (int64, string, error) {
	var mark int64
	var rest, work, lock string
	var err error
	if flake != 0 {
		err = s.db.QueryRowContext(ctx, `SELECT rev, visibility || ' ' || (SELECT coalesce(max(number), 0) FROM releases WHERE flake_id = f.id), lock
  FROM flakes f WHERE id = ?`, flake).Scan(&mark, &rest, &lock)
	} else {
		err = s.db.QueryRowContext(ctx, `SELECT coalesce(max(updated), 0), count(*) || ' ' || coalesce(sum(rev), 0) || ' ' ||
  coalesce(sum((SELECT coalesce(max(number), 0) FROM releases WHERE flake_id = f.id)), 0) || ' ' || coalesce(group_concat(visibility), '')
  FROM flakes f WHERE owner_id = ?`, user).Scan(&mark, &rest)
	}
	if err != nil {
		return 0, "", translate(err)
	}
	if jobs {
		err = s.db.QueryRowContext(ctx, `SELECT coalesce(group_concat(id || status), '') FROM
  (SELECT id, status FROM jobs WHERE user_id = ? AND (? = 0 OR flake_id = ?) ORDER BY id DESC LIMIT 10)`, user, flake, flake).Scan(&work)
		if err != nil {
			return 0, "", err
		}
	}
	h := fnv.New64a()
	fmt.Fprintf(h, "%d\n%s\n%s\n%s", mark, rest, work, lock)
	return mark, strconv.FormatUint(h.Sum64(), 36), nil
}

// Edits lists the latest changes after the number that Seen returned, the
// first one first.
func (s *Store) Edits(ctx context.Context, user, flake, after int64, limit int) ([]Edit, error) {
	where, arg := "f.id = ? AND h.rev > ?", flake
	if flake == 0 {
		where, arg = "f.owner_id = ? AND h.created > ?", user
	}
	return list(ctx, s, func(r scanner) (Edit, error) {
		var e Edit
		var created int64
		err := r.Scan(&e.Flake, &e.Rev, &e.Summary, &created)
		e.Created = at(created)
		return e, err
	}, `SELECT * FROM (SELECT u.name || '/' || f.name, h.rev, h.summary, h.created FROM history h JOIN flakes f ON f.id = h.flake_id
  JOIN users u ON u.id = f.owner_id WHERE `+where+` ORDER BY h.created DESC, h.rev DESC LIMIT ?) ORDER BY created, rev`, arg, after, limit)
}
