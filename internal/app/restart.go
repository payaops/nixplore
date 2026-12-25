package app

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"nixplore/internal/jobs"
	"nixplore/internal/store"
)

// request is what a job was started with. The server keeps it with the job, so
// that the job can start again after nixplore was stopped.
type request struct {
	Op    string          `json:"op"`
	In    json.RawMessage `json:"in"`
	Scope store.Scope     `json:"scope"`
	Local bool            `json:"local,omitempty"`
	URL   string          `json:"url,omitempty"`
	Rev   int             `json:"rev,omitempty"`   // of the flake
	Tries int             `json:"tries,omitempty"` // how often the server broke down during the job

	job *store.Job // to start again
}

type requestKey struct{}

// repeatable are the operations whose jobs can start again. Their parameters
// contain no secrets, and what they do half can be done once more.
var repeatable = []string{"check_flake", "update_lock", "build_image", "create_release", "push_mirror"}

// maxTries keeps a job that breaks nixplore from doing it again and again.
const maxTries = 2

// remember adds to a job what is needed to start it again.
func (a *App) remember(ctx context.Context, x Actor, spec *jobs.Spec) error {
	q, ok := ctx.Value(requestKey{}).(request)
	if !ok {
		return nil
	}
	spec.Again = q.job
	if a.Jobs.Keep == nil || !slices.Contains(repeatable, q.Op) {
		return nil
	}
	f, err := a.Store.FlakeByID(ctx, spec.Flake)
	if err != nil {
		return err
	}
	q.Scope, q.Local, q.URL, q.Rev = x.Scope, x.Local, x.URL, f.Rev
	data, err := json.Marshal(q)
	spec.Request = string(data)
	return err
}

// repeatableJob reports whether an interrupted job can start again.
func repeatableJob(j *store.Job) bool {
	var q request
	if j.Request == "" || json.Unmarshal([]byte(j.Request), &q) != nil || q.Tries > maxTries {
		return false
	}
	// A release that is saved, or half saved, must not be saved twice.
	return !slices.ContainsFunc(j.Steps, func(s store.Step) bool { return s.ID == "release" && s.Status != store.Queued })
}

// again starts a job again that was interrupted, for the person who started it
// and with the rights they have now.
func (a *App) again(ctx context.Context, j *store.Job) error {
	var q request
	if err := json.Unmarshal([]byte(j.Request), &q); err != nil {
		return err
	}
	if j.Status == store.Running { // the server did not end in good order
		q.Tries++
	}
	if q.Tries > maxTries {
		return problem(Failed, "the server broke down %d times while this job was running, so it does not start again by itself", q.Tries)
	}
	u, err := a.Store.UserByID(ctx, j.UserID)
	if err != nil {
		return err
	}
	f, err := a.Store.FlakeByID(ctx, j.FlakeID)
	if err != nil {
		return err
	}
	if q.Op == "create_release" && f.Rev != q.Rev {
		return problem(Conflict, "nixplore was restarted before it was the turn of this job, and the flake was changed since then. Make the release again if it should contain the changes")
	}
	var in map[string]json.RawMessage
	if err := json.Unmarshal(q.In, &in); err != nil {
		return err
	}
	in["flake"], _ = json.Marshal(f.Ref()) // it may have another name now
	raw, err := json.Marshal(in)
	if err != nil {
		return err
	}
	q.job = j
	ctx = context.WithValue(ctx, requestKey{}, q)
	_, err = a.Call(WithActor(ctx, Actor{User: u, Scope: q.Scope, Local: q.Local, URL: q.URL}), q.Op, raw)
	return err
}

// Recover cleans up after an earlier run and starts the jobs again that it
// interrupted. The server calls it before it starts jobs of its own.
func (a *App) Recover(ctx context.Context) error {
	a.Jobs.Keep = repeatableJob
	open, err := a.Jobs.Recover(ctx)
	if err != nil {
		return err
	}
	if len(open) > 0 && a.Builds != nil {
		// The old machines of these jobs are of no use, and a rented one costs
		// money. What does not work now is left to Maintain.
		limited, cancel := context.WithTimeout(ctx, 30*time.Second)
		a.Builds.Sweep(limited, func() []int64 { return nil })
		cancel()
	}
	for _, j := range open {
		if err := a.again(ctx, j); err != nil {
			j.Status, j.Finished = store.Failed, time.Now()
			for i := range j.Steps {
				j.Steps[i].Status = store.Cancelled
			}
			j.Error, _ = json.Marshal(Describe(err))
			if err := a.Store.UpdateJob(ctx, j); err != nil && !errors.Is(err, store.ErrNotFound) {
				return err
			}
		}
	}
	active, err := a.Store.ActiveJobs(ctx)
	if err != nil {
		return err
	}
	for _, j := range active {
		if !slices.ContainsFunc(open, func(x *store.Job) bool { return x.ID == j.ID }) {
			return nil // a job of the command line, which may set up a server
		}
	}
	return a.Store.FailServers(ctx)
}
