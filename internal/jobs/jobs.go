// Package jobs runs long tasks in the background and records their progress,
// so that a browser, the command line and agents can follow the same task.
package jobs

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"io"
	"maps"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"nixplore/internal/store"
)

// ErrCancelled is the cause of a context that ended because somebody cancelled
// the job.
var ErrCancelled = errors.New("cancelled")

// Manager starts jobs.
type Manager struct {
	store *store.Store
	dir   string
	slots chan struct{}
	// Describe turns an error into what is stored with a failed job.
	Describe func(error) any

	base context.Context
	stop context.CancelCauseFunc
	wg   sync.WaitGroup
	mu   sync.Mutex
	runs map[int64]*Run
	busy map[int64]int // running jobs by account
	free chan struct{} // closed when a job of anybody ends
}

// New creates a manager that writes logs to dir and runs a limited number of
// jobs at the same time.
func New(s *store.Store, dir string, parallel int) *Manager {
	ctx, stop := context.WithCancelCause(context.Background())
	return &Manager{store: s, dir: dir, slots: make(chan struct{}, max(1, parallel)), base: ctx, stop: stop, runs: map[int64]*Run{}, busy: map[int64]int{}, free: make(chan struct{}),
		Describe: func(err error) any { return map[string]string{"message": err.Error()} }}
}

// Recover marks jobs as failed whose process is gone. The server calls it
// before it starts jobs of its own.
func (m *Manager) Recover(ctx context.Context) error {
	jobs, err := m.store.ActiveJobs(ctx)
	if err != nil {
		return err
	}
	for _, j := range jobs {
		if j.PID != os.Getpid() && syscall.Kill(j.PID, 0) == nil {
			continue // started by the command line, still at work
		}
		j.Status, j.Finished = store.Failed, time.Now()
		for i := range j.Steps {
			if !j.Steps[i].Status.Done() {
				j.Steps[i].Status = store.Cancelled
			}
		}
		j.Error, _ = json.Marshal(map[string]string{"message": "nixplore was stopped while the job was running. Start it again."})
		if err := errors.Join(m.store.UpdateJob(ctx, j), m.store.DropUsage(ctx, j.ID)); err != nil {
			return err
		}
	}
	ids, err := m.store.PruneJobs(ctx, 1000)
	for _, id := range ids {
		os.Remove(m.path(id))
	}
	return err
}

// Close cancels all jobs of this process and waits for them.
func (m *Manager) Close() {
	m.stop(errors.New("nixplore was stopped"))
	m.wg.Wait()
}

func (m *Manager) path(id int64) string {
	return filepath.Join(m.dir, strconv.FormatInt(id, 10)+".log")
}

// Spec describes a job.
type Spec struct {
	User, Flake int64
	Kind, Title string
	Steps       []store.Step
	Builds      bool // runs Nix, so it counts for the minutes of the account
	// PerUser is how many jobs of the account may run at the same time, 0 for
	// any number.
	PerUser int
	// Begin runs when it is the turn of the job. The returned time is the most
	// the job may take, 0 for no limit.
	Begin func(id int64) (time.Duration, error)
	// Done runs when the job is over, also when it never started because it was
	// cancelled while it waited.
	Done func()
}

// Start runs work in the background. Its context ends when the job is
// cancelled.
func (m *Manager) Start(ctx context.Context, spec Spec, work func(context.Context, *Run) (any, error)) (*store.Job, error) {
	if m.base.Err() != nil {
		return nil, context.Cause(m.base)
	}
	for i := range spec.Steps {
		spec.Steps[i].Status = store.Queued
	}
	job, err := m.store.CreateJob(ctx, store.Job{UserID: spec.User, FlakeID: spec.Flake, Kind: spec.Kind, Title: spec.Title, Steps: spec.Steps, PID: os.Getpid()})
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(m.dir, 0o700); err != nil {
		return nil, err
	}
	log, err := os.OpenFile(m.path(job.ID), os.O_CREATE|os.O_TRUNC|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return nil, err
	}
	running, cancel := context.WithCancelCause(m.base)
	r := &Run{m: m, job: *job, spec: spec, log: log, cancel: cancel, done: make(chan struct{}), news: make(chan struct{})}
	m.mu.Lock()
	m.runs[job.ID] = r
	m.mu.Unlock()
	m.wg.Add(1)
	go func() {
		defer m.wg.Done()
		r.run(running, work)
		if spec.Done != nil {
			spec.Done()
		}
		m.mu.Lock()
		delete(m.runs, job.ID)
		m.mu.Unlock()
	}()
	return job, nil
}

// ErrTime is the cause of a context that ended because the job took too long.
type ErrTime struct{ Limit time.Duration }

func (e ErrTime) Error() string {
	return fmt.Sprintf("the job was stopped because it took longer than %d minutes", int(math.Ceil(e.Limit.Minutes())))
}

// Running lists the jobs of this process that are not finished.
func (m *Manager) Running() []int64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Collect(maps.Keys(m.runs))
}

// turn waits until a job may run. Jobs that wait for others of the same
// person do not keep anybody else waiting.
func (m *Manager) turn(ctx context.Context, spec Spec) bool {
	for {
		m.mu.Lock()
		free := m.free
		if spec.PerUser <= 0 || m.busy[spec.User] < spec.PerUser {
			select {
			case m.slots <- struct{}{}:
				m.busy[spec.User]++
				m.mu.Unlock()
				return true
			default:
			}
		}
		m.mu.Unlock()
		select {
		case <-free:
		case <-ctx.Done():
			return false
		}
	}
}

func (m *Manager) leave(user int64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	<-m.slots
	if m.busy[user]--; m.busy[user] == 0 {
		delete(m.busy, user)
	}
	close(m.free)
	m.free = make(chan struct{})
}

// Cancel stops a job, in this process or another one.
func (m *Manager) Cancel(ctx context.Context, id int64) error {
	m.mu.Lock()
	r := m.runs[id]
	m.mu.Unlock()
	if r != nil {
		r.cancel(ErrCancelled)
	}
	return m.store.RequestCancel(ctx, id)
}

// Wait returns the job as soon as it is finished. When ctx ends earlier it
// returns the job as it is.
func (m *Manager) Wait(ctx context.Context, id int64) (*store.Job, error) {
	m.mu.Lock()
	r := m.runs[id]
	m.mu.Unlock()
	if r != nil {
		select {
		case <-r.done:
		case <-ctx.Done():
		}
	}
	for {
		job, err := m.store.Job(context.WithoutCancel(ctx), id)
		if err != nil || job.Status.Done() {
			return job, err
		}
		select {
		case <-ctx.Done():
			return job, nil
		case <-time.After(300 * time.Millisecond):
		}
	}
}

// Seen sums up the state of a job and its steps in a few letters. It differs as
// soon as one of them changes.
func Seen(j *store.Job) string {
	h := fnv.New64a()
	fmt.Fprintln(h, j.Status)
	for _, s := range j.Steps {
		fmt.Fprintf(h, "%q %s %q\n", s.ID, s.Status, s.Note)
	}
	return strconv.FormatUint(h.Sum64(), 36)
}

const (
	// gather is how long News waits for more after something happened. Without
	// it a build that prints a lot would cause a request for every line.
	gather = 100 * time.Millisecond
	// look is how often News looks after a job of another process.
	look = 500 * time.Millisecond
)

// News returns the job as soon as its log is longer than from, its state is
// not the seen one, or it is finished. A negative position ignores the log.
// When ctx ends earlier it returns the job as it is.
func (m *Manager) News(ctx context.Context, id, from int64, seen string) (*store.Job, error) {
	alive := context.WithoutCancel(ctx)
	for {
		var news chan struct{} // stays nil when another process runs the job
		m.mu.Lock()
		r := m.runs[id]
		m.mu.Unlock()
		if r != nil {
			r.mu.Lock()
			news = r.news
			r.mu.Unlock()
		}
		job, err := m.store.Job(alive, id)
		if err != nil || job.Status.Done() {
			return job, err
		}
		if Seen(job) != seen || from >= 0 && m.size(id) > from {
			select {
			case <-ctx.Done():
			case <-time.After(gather):
			}
			return m.store.Job(alive, id)
		}
		var again <-chan time.Time
		if r == nil {
			again = time.After(look)
		}
		select {
		case <-ctx.Done():
			return job, nil
		case <-news:
		case <-again:
		}
	}
}

func (m *Manager) size(id int64) int64 {
	if f, err := os.Stat(m.path(id)); err == nil {
		return f.Size()
	}
	return 0
}

// Line is a line of a log.
type Line struct {
	Step string `json:"step,omitempty"`
	Text string `json:"text"`
}

// Log reads the log of a job from a position on and returns the position after
// the last complete line.
func (m *Manager) Log(id, from int64) ([]Line, int64, error) {
	f, err := os.Open(m.path(id))
	if errors.Is(err, os.ErrNotExist) {
		return nil, from, nil
	}
	if err != nil {
		return nil, from, err
	}
	defer f.Close()
	if _, err := f.Seek(from, io.SeekStart); err != nil {
		return nil, from, err
	}
	var lines []Line
	r := bufio.NewReader(f)
	for {
		s, err := r.ReadString('\n')
		if err != nil {
			return lines, from, nil
		}
		from += int64(len(s))
		step, text, _ := strings.Cut(strings.TrimSuffix(s, "\n"), "\t")
		lines = append(lines, Line{step, text})
	}
}

// Run is a job at work.
type Run struct {
	m      *Manager
	cancel context.CancelCauseFunc
	done   chan struct{}

	mu    sync.Mutex
	news  chan struct{} // closed and replaced when there is something new
	job   store.Job
	spec  Spec
	log   *os.File
	size  int // of the log
	begun map[string]time.Time
}

// maxLog limits what a job can write to the disk.
const maxLog = 32 << 20

// ID is the number of the job.
func (r *Run) ID() int64 { return r.job.ID }

func (r *Run) run(ctx context.Context, work func(context.Context, *Run) (any, error)) {
	defer close(r.done)
	defer r.cancel(nil)
	defer r.log.Close()
	watch := time.NewTicker(time.Second)
	defer watch.Stop()
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case <-watch.C:
				if r.m.store.CancelRequested(context.Background(), r.job.ID) {
					r.cancel(ErrCancelled)
				}
			}
		}
	}()

	var result any
	var err error
	if r.m.turn(ctx, r.spec) {
		defer r.m.leave(r.spec.User)
		r.update(func(j *store.Job) { j.Status, j.Started = store.Running, time.Now() })
		var limit time.Duration
		if r.spec.Begin != nil {
			limit, err = r.spec.Begin(r.job.ID)
		}
		if err == nil {
			limited, stop := ctx, context.CancelFunc(func() {})
			if limit > 0 {
				limited, stop = context.WithTimeoutCause(ctx, limit, ErrTime{limit})
			}
			result, err = guard(limited, r, work)
			if cause := context.Cause(limited); err != nil && ctx.Err() == nil && errors.As(cause, new(ErrTime)) {
				err = cause
			}
			stop()
		}
	}
	if ctx.Err() != nil && err == nil && result == nil {
		err = context.Cause(ctx)
	}
	r.update(func(j *store.Job) {
		j.Finished = time.Now()
		if result != nil {
			j.Result, _ = json.Marshal(result)
		}
		rest := store.Skipped
		switch {
		case err == nil:
			j.Status = store.Succeeded
		case errors.Is(err, ErrCancelled) || errors.Is(context.Cause(ctx), ErrCancelled):
			j.Status, rest = store.Cancelled, store.Cancelled
			j.Error, _ = json.Marshal(map[string]string{"message": "The job was cancelled."})
		default:
			j.Status = store.Failed
			j.Error, _ = json.Marshal(r.m.Describe(err))
		}
		for i := range j.Steps {
			switch s := &j.Steps[i]; s.Status {
			case store.Queued:
				s.Status = rest
			case store.Running:
				s.Status = j.Status
			}
		}
	})
}

// guard keeps a bug in one job from stopping the server.
func guard(ctx context.Context, r *Run, work func(context.Context, *Run) (any, error)) (result any, err error) {
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("internal error: %v", p)
		}
	}()
	return work(ctx, r)
}

func (r *Run) update(change func(*store.Job)) {
	r.mu.Lock()
	defer r.mu.Unlock()
	change(&r.job)
	r.m.store.UpdateJob(context.Background(), &r.job) // the job may have been deleted
	r.tell()
}

// tell wakes everybody who waits for news. The caller holds r.mu.
func (r *Run) tell() {
	close(r.news)
	r.news = make(chan struct{})
}

// Logf writes a line that belongs to a step.
func (r *Run) Logf(step, format string, args ...any) {
	r.Logger(step)(fmt.Sprintf(format, args...))
}

// Logger returns a function that writes the lines of a step.
func (r *Run) Logger(step string) func(string) {
	return func(text string) {
		r.mu.Lock()
		defer r.mu.Unlock()
		defer r.tell()
		for _, l := range strings.Split(strings.TrimRight(text, "\n"), "\n") {
			if r.size > maxLog {
				return
			}
			if r.size += len(step) + len(l) + 2; r.size > maxLog {
				l = "The log is too long, the rest is left out."
			}
			fmt.Fprintf(r.log, "%s\t%s\n", step, l)
		}
	}
}

// Add appends steps that were not known when the job started. They go before
// the step named by before, if there is one.
func (r *Run) Add(before string, steps ...store.Step) {
	r.update(func(j *store.Job) {
		at := len(j.Steps)
		for i, s := range j.Steps {
			if s.ID == before {
				at = i
			}
		}
		for i := range steps {
			steps[i].Status = store.Queued
		}
		j.Steps = append(j.Steps[:at:at], append(steps, j.Steps[at:]...)...)
	})
}

// Set changes the state of a step.
func (r *Run) Set(id string, status store.Status, note string) {
	r.update(func(j *store.Job) {
		for i := range j.Steps {
			s := &j.Steps[i]
			if s.ID != id {
				continue
			}
			if status == store.Running {
				if r.begun == nil {
					r.begun = map[string]time.Time{}
				}
				r.begun[id] = time.Now()
			} else if t, ok := r.begun[id]; ok {
				s.Seconds = float64(time.Since(t).Milliseconds()) / 1000
			}
			s.Status, s.Note = status, note
		}
	})
}

// Do runs a step. The note it returns is shown next to its title.
func (r *Run) Do(ctx context.Context, id string, work func(log func(string)) (note string, err error)) error {
	if ctx.Err() != nil {
		return context.Cause(ctx)
	}
	r.Set(id, store.Running, "")
	note, err := work(r.Logger(id))
	switch {
	case err == nil:
		r.Set(id, store.Succeeded, note)
	case ctx.Err() != nil:
		r.Set(id, store.Cancelled, note)
	default:
		if note == "" {
			note, _, _ = strings.Cut(err.Error(), "\n")
		}
		r.Set(id, store.Failed, note)
	}
	return err
}
