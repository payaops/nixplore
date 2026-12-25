package app

import (
	"context"
	"errors"
	"time"

	"nixplore/internal/jobs"
	"nixplore/internal/store"
)

func init() {
	register(Op{Name: "list_jobs", Title: "List jobs", Group: "Jobs", Use: "job list", Idempotent: true,
		Description: "Lists the latest checks, builds, releases and deployments."}, (*App).ListJobs)
	register(Op{Name: "get_job", Title: "Follow a job", Group: "Jobs", Use: "job show ID", Idempotent: true,
		Description: "Shows the state of a job with its log. With wait the call returns when the job is finished or when the time is over. " +
			"Pass next as from to get only new lines, and also seen to return as soon as there are any or a step changes."}, (*App).GetJob)
	register(Op{Name: "cancel_job", Title: "Cancel a job", Group: "Jobs", Use: "job cancel ID", Scope: store.WriteScope, Idempotent: true,
		Description: "Stops a running job."}, (*App).CancelJob)
}

// JobView is a job with its log.
type JobView struct {
	*store.Job
	Queue *jobs.Place `json:"queue,omitempty" jsonschema:"what the job waits for, while it is queued"`
	Log   []jobs.Line `json:"log,omitempty"`
	Next  int64       `json:"next,omitempty" jsonschema:"position in the log to continue from"`
	Seen  string      `json:"seen,omitempty" jsonschema:"state of the steps; pass it as seen to wait for the next change"`
}

// maxWait limits how long a request is kept open.
const maxWait = 600

// start runs work in the background on behalf of the actor.
func (a *App) start(ctx context.Context, spec jobs.Spec, work func(context.Context, *jobs.Run) (any, error)) (*JobView, error) {
	x := ActorFrom(ctx)
	if x.User == nil {
		return nil, problem(Unauthorized, "log in first")
	}
	spec.User = x.User.ID
	a.admitted.Lock()
	defer a.admitted.Unlock()
	if err := a.remember(ctx, x, &spec); err != nil {
		return nil, err
	}
	if err := a.admit(ctx, x, &spec); err != nil {
		return nil, err
	}
	j, err := a.Jobs.Start(ctx, spec, func(ctx context.Context, r *jobs.Run) (any, error) { return work(WithActor(ctx, x), r) })
	if err != nil {
		return nil, err
	}
	return &JobView{Job: j}, nil
}

// JobsRequest selects jobs.
type JobsRequest struct {
	Flake string `json:"flake,omitempty" jsonschema:"only jobs of this flake"`
	Limit int    `json:"limit,omitempty" jsonschema:"at most this many, 30 by default"`
}

// JobList is a list of jobs without their logs.
type JobList struct {
	Jobs []*store.Job `json:"jobs"`
}

// ListJobs lists jobs.
func (a *App) ListJobs(ctx context.Context, in JobsRequest) (JobList, error) {
	x := ActorFrom(ctx)
	if x.User == nil {
		return JobList{}, problem(Unauthorized, "log in first")
	}
	var flake int64
	if in.Flake != "" {
		f, err := a.own(ctx, in.Flake)
		if err != nil {
			return JobList{}, err
		}
		flake = f.ID
	}
	l, err := a.Store.Jobs(ctx, x.User.ID, flake, min(in.Limit, 200))
	return JobList{l}, err
}

// job returns a job the actor may see.
func (a *App) job(ctx context.Context, id int64) (*store.Job, error) {
	j, err := a.Store.Job(ctx, id)
	if x := ActorFrom(ctx); errors.Is(err, store.ErrNotFound) || err == nil && (x.User == nil || x.User.ID != j.UserID && !x.User.IsAdmin()) {
		return nil, problem(NotFound, "there is no job %d", id)
	}
	return j, err
}

// JobRequest selects a job and a part of its log.
type JobRequest struct {
	ID    int64  `json:"id" jsonschema:"number of the job"`
	Wait  int    `json:"wait,omitempty" jsonschema:"seconds to wait for the end of the job, at most 600"`
	From  int64  `json:"from,omitempty" jsonschema:"position in the log to start from, see next"`
	Seen  string `json:"seen,omitempty" jsonschema:"with wait: return already when the state differs from this one or when there is more log after from"`
	Step  string `json:"step,omitempty" jsonschema:"only the log of this step"`
	Tail  int    `json:"tail,omitempty" jsonschema:"only this many of the last lines, 60 by default; -1 for all"`
	NoLog bool   `json:"no_log,omitempty" jsonschema:"leave out the log"`
}

// GetJob shows a job.
func (a *App) GetJob(ctx context.Context, in JobRequest) (*JobView, error) {
	j, err := a.job(ctx, in.ID)
	if err != nil {
		return nil, err
	}
	if in.Wait > 0 && !j.Status.Done() {
		limited, done, err := a.hold(ctx, in.Wait)
		if err != nil {
			return nil, err
		}
		defer done()
		if in.Seen == "" {
			j, err = a.Jobs.Wait(limited, in.ID)
		} else {
			from := in.From
			if in.NoLog {
				from = -1
			}
			j, err = a.Jobs.News(limited, in.ID, from, in.Seen)
		}
		if errors.Is(err, store.ErrNotFound) {
			return nil, problem(NotFound, "job %d was deleted together with its flake", in.ID)
		} else if err != nil {
			return nil, err
		}
	}
	v := &JobView{Job: j, Next: in.From}
	if j.Status == store.Queued {
		v.Queue = a.Jobs.Place(j.ID)
	}
	if !j.Status.Done() {
		v.Seen = a.Jobs.Seen(j)
	}
	a.dated(j)
	if in.NoLog {
		return v, nil
	}
	lines, next, err := a.Jobs.Log(in.ID, in.From)
	if err != nil {
		return nil, err
	}
	v.Next = next
	for _, l := range lines {
		if in.Step == "" || l.Step == in.Step {
			v.Log = append(v.Log, l)
		}
	}
	if in.Tail == 0 && in.From == 0 {
		in.Tail = 60
	}
	if in.Tail > 0 && len(v.Log) > in.Tail {
		v.Log = v.Log[len(v.Log)-in.Tail:]
	}
	return v, nil
}

// JobRef names a job.
type JobRef struct {
	ID int64 `json:"id" jsonschema:"number of the job"`
}

// CancelJob stops a job.
func (a *App) CancelJob(ctx context.Context, in JobRef) (*JobView, error) {
	j, err := a.job(ctx, in.ID)
	if err != nil {
		return nil, err
	}
	if !j.Status.Done() {
		if err := a.Jobs.Cancel(ctx, in.ID); err != nil {
			return nil, err
		}
		limited, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		if j, err = a.Jobs.Wait(limited, in.ID); err != nil {
			return nil, err
		}
	}
	return &JobView{Job: j}, nil
}
