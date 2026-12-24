package app

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"sync"
	"time"

	"nixplore/internal/store"
)

func init() {
	register(Op{Name: "watch_changes", Title: "Follow changes", Group: "Flakes", Use: "watch [FLAKE]", Idempotent: true,
		Description: "Tells what happens to a flake, or without one to everything of yours: edits, releases and jobs, no matter who caused them. " +
			"The first call returns the current state. Pass its seen to the next call, which then returns as soon as something changed or when the time is over."}, (*App).WatchChanges)
}

// held counts the requests that wait for something.
type held struct {
	sync.Mutex
	by map[int64]int
}

// maxHeld is how many requests of an account may wait at the same time. Each
// one asks the database again and again.
const maxHeld = 30

// hold gives a request the time to wait for something, unless too many of the
// account do that already.
func (a *App) hold(ctx context.Context, seconds int) (context.Context, func(), error) {
	x := ActorFrom(ctx)
	limited, cancel := context.WithTimeout(ctx, time.Duration(min(seconds, maxWait))*time.Second)
	if x.Local || x.User == nil {
		return limited, cancel, nil
	}
	h := &a.held
	h.Lock()
	defer h.Unlock()
	if h.by[x.User.ID] >= maxHeld {
		cancel()
		return nil, nil, problem(Limited, "%d of your requests wait for something already, which is the most you can have. Let one of them end first", maxHeld)
	}
	if h.by == nil {
		h.by = map[int64]int{}
	}
	h.by[x.User.ID]++
	return limited, func() {
		cancel()
		h.Lock()
		defer h.Unlock()
		if h.by[x.User.ID]--; h.by[x.User.ID] == 0 {
			delete(h.by, x.User.ID)
		}
	}, nil
}

// WatchRequest selects what to follow.
type WatchRequest struct {
	Flake  string `json:"flake,omitempty" jsonschema:"only this flake"`
	Seen   string `json:"seen,omitempty" jsonschema:"seen of the last answer; without it the call returns the current state right away"`
	Wait   int    `json:"wait,omitempty" jsonschema:"seconds to wait for a change, 30 by default, at most 600"`
	NoJobs bool   `json:"no_jobs,omitempty" jsonschema:"leave out jobs, and do not return because of them"`
}

// Changes is what happened to flakes.
type Changes struct {
	Seen    string       `json:"seen" jsonschema:"pass it as seen to wait for the next change"`
	Changed bool         `json:"changed" jsonschema:"whether something is different from the seen state"`
	Flake   string       `json:"flake,omitempty" jsonschema:"name of the flake, which can change too"`
	Rev     int          `json:"rev,omitempty"`
	Release int          `json:"release,omitempty" jsonschema:"number of the latest release"`
	Edits   []store.Edit `json:"edits,omitempty" jsonschema:"edits since the seen state, the latest last"`
	Jobs    []*store.Job `json:"jobs,omitempty" jsonschema:"the latest jobs, without their steps and results"`
}

// watched is how often the database is asked for changes. Other programs write
// to it too, so nothing else would notice all of them.
const watched = time.Second

// WatchChanges waits for changes.
func (a *App) WatchChanges(ctx context.Context, in WatchRequest) (*Changes, error) {
	x := ActorFrom(ctx)
	if x.User == nil {
		return nil, problem(Unauthorized, "log in first")
	}
	user, flake := x.User.ID, int64(0)
	if in.Flake != "" {
		f, err := a.own(ctx, in.Flake)
		if err != nil {
			return nil, err
		}
		user, flake = f.OwnerID, f.ID
	}
	// The number before the point says from where on edits are new.
	head, _, ok := strings.Cut(in.Seen, ".")
	after, err := strconv.ParseInt(head, 36, 64)
	if in.Seen != "" && (!ok || err != nil) {
		return nil, problem(Invalid, "seen has to be the value of the last answer")
	}
	state := func() (string, error) {
		mark, rest, err := a.Store.Seen(context.WithoutCancel(ctx), user, flake, !in.NoJobs)
		if errors.Is(err, store.ErrNotFound) {
			return "", problem(NotFound, "%s was deleted", in.Flake)
		}
		return strconv.FormatInt(mark, 36) + "." + rest, err
	}
	now, err := state()
	if err != nil {
		return nil, err
	}
	if now == in.Seen {
		if in.Wait <= 0 {
			in.Wait = 30
		}
		limited, done, err := a.hold(ctx, in.Wait)
		if err != nil {
			return nil, err
		}
		defer done()
		tick := time.NewTicker(watched)
		defer tick.Stop()
		for now == in.Seen && limited.Err() == nil {
			select {
			case <-limited.Done():
			case <-tick.C:
				if now, err = state(); err != nil {
					return nil, err
				}
			}
		}
	}
	out := &Changes{Seen: now, Changed: in.Seen != "" && now != in.Seen}
	if flake != 0 {
		f, err := a.Store.FlakeByID(context.WithoutCancel(ctx), flake)
		if err != nil {
			return nil, err
		}
		out.Flake, out.Rev, out.Release = f.Ref(), f.Rev, f.Releases
	}
	if in.Seen != "" && !out.Changed {
		return out, nil
	}
	if out.Changed {
		if out.Edits, err = a.Store.Edits(ctx, user, flake, after, 20); err != nil {
			return nil, err
		}
	}
	if !in.NoJobs {
		if out.Jobs, err = a.Store.Jobs(ctx, user, flake, 10); err != nil {
			return nil, err
		}
		for _, j := range out.Jobs {
			j.Steps, j.Result, j.Error = nil, nil, nil
		}
	}
	return out, nil
}
