package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"
)

// Status is the state of a job or of one of its steps.
type Status string

// States. A step can also be skipped.
const (
	Queued    Status = "queued"
	Running   Status = "running"
	Succeeded Status = "succeeded"
	Failed    Status = "failed"
	Cancelled Status = "cancelled"
	Skipped   Status = "skipped"
)

// Done reports whether nothing more will happen.
func (s Status) Done() bool { return s != Queued && s != Running }

// Step is a part of a job.
type Step struct {
	ID      string  `json:"id"`
	Title   string  `json:"title"`
	Status  Status  `json:"status"`
	Note    string  `json:"note,omitempty"`
	Seconds float64 `json:"seconds,omitempty"`
}

// Job is work that runs in the background.
type Job struct {
	ID       int64           `json:"id"`
	UserID   int64           `json:"-"`
	User     string          `json:"user"`
	FlakeID  int64           `json:"-"`
	Flake    string          `json:"flake,omitempty"`
	Kind     string          `json:"kind"`
	Title    string          `json:"title"`
	Status   Status          `json:"status" jsonschema:"queued, running, succeeded, failed or cancelled"`
	Steps    []Step          `json:"steps,omitempty"`
	Result   json.RawMessage `json:"result,omitempty"`
	Error    json.RawMessage `json:"error,omitempty" jsonschema:"what went wrong and what to do about it"`
	PID      int             `json:"-"`
	Request  string          `json:"-"` // how to start it again, empty when that is not possible
	Created  time.Time       `json:"created"`
	Started  time.Time       `json:"started,omitzero"`
	Finished time.Time       `json:"finished,omitzero"`
}

const jobQuery = `SELECT j.id, j.user_id, u.name, coalesce(j.flake_id, 0), coalesce(o.name || '/' || f.name, ''), j.kind, j.title, j.status, j.steps, j.result, j.error,
  j.pid, j.request, j.created, j.started, j.finished
FROM jobs j JOIN users u ON u.id = j.user_id LEFT JOIN flakes f ON f.id = j.flake_id LEFT JOIN users o ON o.id = f.owner_id `

func scanJob(r scanner) (*Job, error) {
	var j Job
	var steps, result, failure string
	var created, started, finished int64
	if err := r.Scan(&j.ID, &j.UserID, &j.User, &j.FlakeID, &j.Flake, &j.Kind, &j.Title, &j.Status, &steps, &result, &failure, &j.PID, &j.Request, &created, &started, &finished); err != nil {
		return nil, translate(err)
	}
	j.Created, j.Started, j.Finished = at(created), at(started), at(finished)
	if result != "" {
		j.Result = json.RawMessage(result)
	}
	if failure != "" {
		j.Error = json.RawMessage(failure)
	}
	return &j, json.Unmarshal([]byte(steps), &j.Steps)
}

// CreateJob stores a queued job.
func (s *Store) CreateJob(ctx context.Context, j Job) (*Job, error) {
	var flake any
	if j.FlakeID != 0 {
		flake = j.FlakeID
	}
	r, err := s.db.ExecContext(ctx, "INSERT INTO jobs(user_id, flake_id, kind, title, status, steps, pid, request, created) VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?)",
		j.UserID, flake, j.Kind, j.Title, Queued, encode(append([]Step{}, j.Steps...)), j.PID, j.Request, now())
	if err != nil {
		return nil, translate(err)
	}
	id, _ := r.LastInsertId()
	return s.Job(ctx, id)
}

// RestartJob puts a job back into the queue as if it had never run.
func (s *Store) RestartJob(ctx context.Context, j Job) (*Job, error) {
	err := s.exec(ctx, "UPDATE jobs SET title = ?, status = ?, steps = ?, result = '', error = '', started = 0, finished = 0, pid = ?, request = ? WHERE id = ?",
		j.Title, Queued, encode(append([]Step{}, j.Steps...)), j.PID, j.Request, j.ID)
	if err != nil {
		return nil, err
	}
	return s.Job(ctx, j.ID)
}

// Job finds a job.
func (s *Store) Job(ctx context.Context, id int64) (*Job, error) {
	return scanJob(s.db.QueryRowContext(ctx, jobQuery+"WHERE j.id = ?", id))
}

// Jobs lists the latest jobs of an account or a flake; 0 means any.
func (s *Store) Jobs(ctx context.Context, user, flake int64, limit int) ([]*Job, error) {
	if limit <= 0 {
		limit = 30
	}
	return list(ctx, s, scanJob, jobQuery+"WHERE (? = 0 OR j.user_id = ?) AND (? = 0 OR j.flake_id = ?) ORDER BY j.id DESC LIMIT ?", user, user, flake, flake, limit)
}

// JobIDs lists the numbers of all jobs.
func (s *Store) JobIDs(ctx context.Context) ([]int64, error) {
	return list(ctx, s, func(r scanner) (id int64, err error) { return id, r.Scan(&id) }, "SELECT id FROM jobs")
}

// ActiveJobs lists jobs that are not finished.
func (s *Store) ActiveJobs(ctx context.Context) ([]*Job, error) {
	return list(ctx, s, scanJob, jobQuery+"WHERE j.status IN (?, ?) ORDER BY j.id", Queued, Running)
}

// UpdateJob saves the progress of a job.
func (s *Store) UpdateJob(ctx context.Context, j *Job) error {
	ms := func(t time.Time) int64 {
		if t.IsZero() {
			return 0
		}
		return t.UnixMilli()
	}
	return s.exec(ctx, "UPDATE jobs SET status = ?, steps = ?, result = ?, error = ?, started = ?, finished = ?, pid = ? WHERE id = ?",
		j.Status, encode(append([]Step{}, j.Steps...)), string(j.Result), string(j.Error), ms(j.Started), ms(j.Finished), j.PID, j.ID)
}

// RequestCancel asks the process that runs a job to stop it.
func (s *Store) RequestCancel(ctx context.Context, id int64) error {
	return s.exec(ctx, "UPDATE jobs SET cancel = 1 WHERE id = ?", id)
}

// CancelRequested reports whether a job should stop.
func (s *Store) CancelRequested(ctx context.Context, id int64) bool {
	var cancel bool
	err := s.db.QueryRowContext(ctx, "SELECT cancel FROM jobs WHERE id = ?", id).Scan(&cancel)
	return cancel || errors.Is(err, sql.ErrNoRows) // deleted together with its flake
}

// PruneJobs deletes finished jobs beyond the latest ones and returns their ids.
func (s *Store) PruneJobs(ctx context.Context, keep int) ([]int64, error) {
	var ids []int64
	err := s.tx(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, "DELETE FROM jobs WHERE finished > 0 AND id <= (SELECT coalesce(max(id), 0) - ? FROM jobs) RETURNING id", keep)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id int64
			if err := rows.Scan(&id); err != nil {
				return err
			}
			ids = append(ids, id)
		}
		return rows.Err()
	})
	return ids, err
}
