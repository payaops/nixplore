package app

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"nixplore/internal/deploy"
	"nixplore/internal/jobs"
	"nixplore/internal/nix"
	"nixplore/internal/repo"
	"nixplore/internal/runner"
	"nixplore/internal/store"
)

func init() {
	register(Op{Name: "get_usage", Title: "Show your limits", Group: "Jobs", Use: "job usage", Idempotent: true,
		Description: "Shows how much you may build on this server, and how much of it is used."}, (*App).GetUsage)
	register(Op{Name: "delete_results", Title: "Delete built images", Group: "Releases", Use: "results delete FLAKE", Scope: store.WriteScope, Destructive: true, Idempotent: true,
		Description: "Deletes the images that were built from a flake, to make room for others. They can be built again."}, (*App).DeleteResults)
}

// Limits keep one account from using up the server. 0 means no limit.
type Limits struct {
	Minutes    int // of builds in 24 hours for each account
	AllMinutes int // of builds in 24 hours for all accounts together
	JobMinutes int // for one job
	Jobs       int // at the same time for each account
	Waiting    int // jobs of an account that wait or run
	StorageMiB int // of images for each account
	KeepDays   int // until images are deleted
}

// PublicLimits are for servers where everybody may build.
var PublicLimits = Limits{Minutes: 120, JobMinutes: 60, Jobs: 1, Waiting: 5, StorageMiB: 10240, KeepDays: 7}

// limits returns what an account may use.
func (a *App) limits(x Actor) Limits {
	l := a.Limits
	switch {
	case x.Local || !a.Accounts || x.User.IsAdmin():
		return Limits{KeepDays: l.KeepDays}
	case x.User.Minutes < 0:
		l.Minutes = 0
	case x.User.Minutes > 0:
		l.Minutes = x.User.Minutes
	}
	return l
}

func (a *App) used(ctx context.Context, user int64) (time.Duration, error) {
	return a.Store.Usage(ctx, user, time.Now().Add(-24*time.Hour))
}

// left is how long a job may take at most; 0 means as long as it wants.
func (a *App) left(ctx context.Context, x Actor, l Limits) (time.Duration, error) {
	most := time.Duration(l.JobMinutes) * time.Minute
	for _, t := range []struct {
		minutes int
		user    int64
		over    string
	}{
		{l.Minutes, x.User.ID, "you have used your %d minutes of builds. Minutes become free again 24 hours after they were used. Looking for mistakes and releases without a check by Nix still work, and so do builds on your own machine"},
		{l.AllMinutes, 0, "this server has used its %d minutes of builds for today. Try it again later, or build on your own machine"},
	} {
		if t.minutes <= 0 {
			continue
		}
		used, err := a.used(ctx, t.user)
		if err != nil {
			return 0, err
		}
		rest := time.Duration(t.minutes)*time.Minute - used
		if rest <= 0 {
			return 0, problem(Limited, t.over, t.minutes)
		}
		if most == 0 || rest < most {
			most = rest
		}
	}
	return most, nil
}

// admit checks the limits for a new job and passes them on to the queue.
func (a *App) admit(ctx context.Context, x Actor, spec *jobs.Spec) error {
	l := a.limits(x)
	spec.PerUser = l.Jobs
	if l.Waiting > 0 {
		n, err := a.Store.Unfinished(ctx, x.User.ID)
		if err != nil {
			return err
		}
		if n >= l.Waiting {
			return problem(Limited, "%d of your jobs are not finished yet, which is the most you can have. Wait for them or cancel one", n)
		}
	}
	if !spec.Builds {
		return nil
	}
	if _, err := a.left(ctx, x, l); err != nil {
		return err
	}
	done, begun := spec.Done, false
	var job int64
	spec.Begin = func(id int64) (time.Duration, error) {
		// Other jobs may have used the minutes while this one was waiting, and
		// the limits may have been changed.
		ctx := context.Background()
		u, err := a.Store.UserByID(ctx, x.User.ID)
		if err != nil {
			return 0, err
		}
		x.User = u
		most, err := a.left(ctx, x, a.limits(x))
		if err != nil {
			return 0, err
		}
		job, begun = id, true
		return most, a.Store.StartUsage(ctx, u.ID, id)
	}
	spec.Done = func() {
		if begun {
			a.Store.EndUsage(context.Background(), job)
		}
		if done != nil {
			done()
		}
	}
	return nil
}

// Usage says what an account may use and has used.
type Usage struct {
	On         string  `json:"builds_on,omitempty" jsonschema:"what each build runs on, when that is not this server itself"`
	Used       float64 `json:"minutes_used" jsonschema:"minutes of builds in the last 24 hours"`
	Minutes    int     `json:"minutes,omitempty" jsonschema:"limit for that; missing when there is none"`
	JobMinutes int     `json:"job_minutes,omitempty" jsonschema:"most minutes for one job"`
	Jobs       int     `json:"jobs,omitempty" jsonschema:"jobs that run at the same time"`
	Waiting    int     `json:"waiting,omitempty" jsonschema:"most jobs that may wait or run"`
	Stored     float64 `json:"stored_mib" jsonschema:"size of the images that were built"`
	StorageMiB int     `json:"storage_mib,omitempty" jsonschema:"limit for that"`
	KeepDays   int     `json:"keep_days,omitempty" jsonschema:"images are deleted after this many days"`
}

// Percent is how much of the minutes is used.
func (u *Usage) Percent() int {
	if u.Minutes <= 0 {
		return 0
	}
	return min(100, int(100*u.Used/float64(u.Minutes)))
}

// Limited reports whether there is a limit at all.
func (u *Usage) Limited() bool { return u.Minutes+u.JobMinutes+u.Jobs+u.Waiting+u.StorageMiB > 0 }

// GetUsage shows the limits of the account.
func (a *App) GetUsage(ctx context.Context, _ none) (*Usage, error) {
	x := ActorFrom(ctx)
	if x.User == nil {
		return nil, problem(Unauthorized, "log in first")
	}
	l := a.limits(x)
	used, err := a.used(ctx, x.User.ID)
	if err != nil {
		return nil, err
	}
	stored, err := a.stored(ctx, x.User.ID)
	u := &Usage{Used: used.Minutes(), Minutes: l.Minutes, JobMinutes: l.JobMinutes, Jobs: l.Jobs, Waiting: l.Waiting, Stored: float64(stored) / (1 << 20), StorageMiB: l.StorageMiB, KeepDays: l.KeepDays}
	if a.Builds != nil {
		u.On = a.Builds.Title()
	}
	return u, err
}

// stored is the size of the images of an account. Those in the Nix store of
// this server are not counted, nixplore only links to them.
func (a *App) stored(ctx context.Context, user int64) (int64, error) {
	flakes, _, err := a.Store.Flakes(ctx, store.FlakeFilter{Owner: user, All: true, Limit: 100000})
	if err != nil {
		return 0, err
	}
	var size int64
	for _, f := range flakes {
		filepath.WalkDir(a.resultDir(f), func(_ string, d fs.DirEntry, err error) error {
			if err == nil && d.Type().IsRegular() {
				if i, err := d.Info(); err == nil {
					size += i.Size()
				}
			}
			return nil
		})
	}
	return size, nil
}

// DeleteResults deletes the images of a flake.
func (a *App) DeleteResults(ctx context.Context, in FlakeRef) (Done, error) {
	f, err := a.own(ctx, in.Flake)
	if err != nil {
		return Done{}, err
	}
	return Done{"Deleted the images of " + f.Ref()}, os.RemoveAll(a.resultDir(f))
}

// Recover cleans up after an earlier run. The server calls it before it starts
// jobs of its own.
func (a *App) Recover(ctx context.Context) error {
	if err := a.Jobs.Recover(ctx); err != nil {
		return err
	}
	active, err := a.Store.ActiveJobs(ctx)
	if err != nil || len(active) > 0 { // of the command line
		return err
	}
	return a.Store.FailServers(ctx)
}

// Maintain deletes what is left over: old images, and machines for builds
// that nobody uses any more. The server calls it from time to time.
func (a *App) Maintain(ctx context.Context) error {
	var err error
	if days := a.Limits.KeepDays; days > 0 {
		old, _ := filepath.Glob(filepath.Join(a.Dir, "results", "*", "*"))
		for _, path := range old {
			if i, e := os.Lstat(path); e == nil && time.Since(i.ModTime()) > time.Duration(days)*24*time.Hour {
				err = errors.Join(err, os.RemoveAll(path))
			}
		}
	}
	if a.Builds != nil {
		err = errors.Join(err, a.Builds.Sweep(ctx, a.Jobs.Running))
	}
	return err
}

// canNix reports whether flakes can be evaluated and built at all.
func (a *App) canNix() bool { return a.Builds != nil || a.Nix.Available() }

// remote reports whether a pipeline needs a machine of its own.
func (p *pipeline) remote() bool { return p.a.Builds != nil && p.level.includes(LevelLock) }

// start gets a machine for the job, once.
func (p *pipeline) start(ctx context.Context, r *jobs.Run) error {
	if !p.remote() || p.machine != nil {
		return nil
	}
	return r.Do(ctx, "machine", func(log func(string)) (string, error) {
		var err error
		p.machine, err = p.a.Builds.Start(ctx, r.ID(), log)
		if err != nil && ctx.Err() == nil {
			return "", problem(Failed, "%s", err)
		}
		return "", err
	})
}

// nix runs the commands on what belongs to somebody else. With machines for
// builds there is no way to do that on this server by mistake.
func (p *pipeline) nix() *nix.Nix {
	switch {
	case p.machine != nil:
		return p.machine.Nix
	case p.a.Builds != nil:
		return &nix.Nix{}
	}
	return p.a.Nix
}

// push copies a folder to the machine that runs Nix.
func (p *pipeline) push(ctx context.Context, dir string) error {
	if p.machine == nil {
		return nil
	}
	return p.machine.Push(ctx, dir)
}

// pull gets a file back that Nix may have written.
func (p *pipeline) pull(ctx context.Context, file string) error {
	if p.machine == nil {
		return nil
	}
	if err := p.machine.Pull(ctx, file); !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// has reports whether a path exists on the machine that runs Nix.
func (p *pipeline) has(ctx context.Context, path string) bool {
	if p.machine == nil {
		_, err := os.Stat(path)
		return err == nil
	}
	return p.machine.Do(ctx, "test -e "+deploy.Quote(path)) == nil
}

// fetch copies an image from the machine that built it, in place of the last
// one.
func (p *pipeline) fetch(ctx context.Context, out, link string, log func(string)) error {
	limit := int64(1) << 40
	x := ActorFrom(ctx)
	l := p.a.limits(x)
	if l.StorageMiB > 0 {
		if err := os.RemoveAll(link); err != nil { // it makes room
			return err
		}
		stored, err := p.a.stored(ctx, x.User.ID)
		if err != nil {
			return err
		}
		limit = int64(l.StorageMiB)<<20 - stored
	}
	log("Copying the image to the server")
	fresh := link + ".new"
	defer os.RemoveAll(fresh)
	err := os.RemoveAll(fresh)
	if err == nil {
		err = p.machine.Fetch(ctx, out, fresh, limit)
	}
	if errors.Is(err, runner.ErrSize) {
		return problem(Limited, "the image is too large: your images may take %d MiB together. Delete older ones with: nixplore results delete FLAKE", l.StorageMiB)
	}
	if err != nil {
		return err
	}
	return errors.Join(os.RemoveAll(link), os.Rename(fresh, link))
}

// outside returns the address to connect to for a host, and refuses the
// network of this server for people who only have an account on it.
func (a *App) outside(ctx context.Context, host string) (string, error) {
	x := ActorFrom(ctx)
	if x.Local || x.User.IsAdmin() || a.Builds == nil {
		return "", nil
	}
	_, name, err := deploy.Split(strings.TrimSpace(host))
	if err != nil {
		return "", &Problem{Code: Invalid, Message: err.Error(), Fields: map[string]string{"host": err.Error()}}
	}
	ip, err := repo.PublicIP(ctx, name)
	if err != nil {
		return "", &Problem{Code: Invalid, Message: err.Error(), Fields: map[string]string{"host": err.Error()}}
	}
	return ip.String(), nil
}

// Instance is a name for this installation that stays the same. It tells its
// servers at a cloud provider apart from those of others.
func Instance(dir string) (string, error) {
	file := filepath.Join(cmp.Or(dir, DataDir()), "instance")
	if data, err := os.ReadFile(file); err == nil && len(strings.TrimSpace(string(data))) >= 8 {
		return strings.TrimSpace(string(data)), nil
	}
	id := strings.ToLower(fmt.Sprintf("%x", time.Now().UnixNano()))
	id = id[len(id)-10:]
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		return "", err
	}
	return id, os.WriteFile(file, []byte(id+"\n"), 0o600)
}
