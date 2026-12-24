package store

import (
	"context"
	"time"
)

// StartUsage notes that a job of an account started to build. The notes are
// kept apart from the jobs, which disappear together with their flakes.
func (s *Store) StartUsage(ctx context.Context, user, job int64) error {
	if _, err := s.db.ExecContext(ctx, "DELETE FROM usage WHERE finished > 0 AND finished < ?", now()-(48*time.Hour).Milliseconds()); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, "INSERT INTO usage(job_id, user_id, started) VALUES(?, ?, ?)", job, user, now())
	return translate(err)
}

// EndUsage notes that a job stopped building.
func (s *Store) EndUsage(ctx context.Context, job int64) error {
	_, err := s.db.ExecContext(ctx, "UPDATE usage SET finished = ? WHERE job_id = ? AND finished = 0", now(), job)
	return err
}

// DropUsage forgets a job that was interrupted by the server.
func (s *Store) DropUsage(ctx context.Context, job int64) error {
	_, err := s.db.ExecContext(ctx, "DELETE FROM usage WHERE job_id = ? AND finished = 0", job)
	return err
}

// Usage is how long the jobs of an account were building since a moment; user
// 0 means all accounts.
func (s *Store) Usage(ctx context.Context, user int64, since time.Time) (time.Duration, error) {
	var ms int64
	err := s.db.QueryRowContext(ctx, `SELECT coalesce(sum(ending - max(started, ?1)), 0) FROM
  (SELECT started, CASE finished WHEN 0 THEN ?2 ELSE finished END AS ending FROM usage WHERE ?3 = 0 OR user_id = ?3) WHERE ending > ?1`,
		since.UnixMilli(), now(), user).Scan(&ms)
	return time.Duration(ms) * time.Millisecond, err
}

// Unfinished counts the jobs of an account that wait or run.
func (s *Store) Unfinished(ctx context.Context, user int64) (n int, err error) {
	err = s.db.QueryRowContext(ctx, "SELECT count(*) FROM jobs WHERE user_id = ? AND status IN (?, ?)", user, Queued, Running).Scan(&n)
	return n, err
}
