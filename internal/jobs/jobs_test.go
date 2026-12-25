package jobs

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"nixplore/internal/store"
)

func setup(t *testing.T) (*Manager, *store.Store, Spec) {
	t.Helper()
	dir := t.TempDir()
	s, err := store.Open(filepath.Join(dir, "x.db"), "")
	if err != nil {
		t.Fatal(err)
	}
	u, err := s.CreateUser(context.Background(), "a", "", store.Admin)
	if err != nil {
		t.Fatal(err)
	}
	m := New(s, filepath.Join(dir, "jobs"), 1)
	t.Cleanup(func() { m.Close(); s.Close() })
	return m, s, Spec{User: u.ID, Kind: "test", Title: "Test", Steps: []store.Step{{ID: "a", Title: "A"}, {ID: "b", Title: "B"}}}
}

func TestJob(t *testing.T) {
	ctx := context.Background()
	m, _, spec := setup(t)
	j, err := m.Start(ctx, spec, func(ctx context.Context, r *Run) (any, error) {
		r.Add("b", store.Step{ID: "x", Title: "X"})
		err := r.Do(ctx, "a", func(log func(string)) (string, error) { log("one\ntwo"); return "fine", nil })
		if err != nil {
			return nil, err
		}
		r.Do(ctx, "x", func(func(string)) (string, error) { return "", errors.New("bad\nthing") })
		return map[string]int{"n": 1}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if j, err = m.Wait(ctx, j.ID); err != nil || j.Status != store.Succeeded || string(j.Result) != `{"n":1}` || j.Started.IsZero() || j.Finished.IsZero() {
		t.Fatalf("%+v %v", j, err)
	}
	var steps []string
	for _, s := range j.Steps {
		steps = append(steps, s.ID+" "+string(s.Status)+" "+s.Note)
	}
	if got := strings.Join(steps, "; "); got != "a succeeded fine; x failed bad; b skipped " {
		t.Errorf("steps: %s", got)
	}
	lines, pos, err := m.Log(j.ID, 0)
	if err != nil || len(lines) != 2 || lines[1] != (Line{"a", "two"}) {
		t.Errorf("log %+v %v", lines, err)
	}
	if lines, _, _ := m.Log(j.ID, pos); len(lines) != 0 {
		t.Errorf("read twice: %+v", lines)
	}
}

func TestFailAndPanic(t *testing.T) {
	m, _, spec := setup(t)
	for want, work := range map[string]func(context.Context, *Run) (any, error){
		"broken": func(context.Context, *Run) (any, error) { return nil, errors.New("broken") },
		"internal error": func(context.Context, *Run) (any, error) {
			var x map[string]int
			x["a"] = 1
			return nil, nil
		},
	} {
		j, _ := m.Start(context.Background(), spec, work)
		if j, _ = m.Wait(context.Background(), j.ID); j.Status != store.Failed || !strings.Contains(string(j.Error), want) {
			t.Errorf("%+v %s", j, j.Error)
		}
	}
}

func TestCancel(t *testing.T) {
	ctx := context.Background()
	m, s, spec := setup(t)
	block := func(ctx context.Context, r *Run) (any, error) {
		return nil, r.Do(ctx, "a", func(func(string)) (string, error) { <-ctx.Done(); return "", context.Cause(ctx) })
	}
	first, _ := m.Start(ctx, spec, block)
	closed := make(chan bool, 1)
	spec.Done = func() { closed <- true }
	second, _ := m.Start(ctx, spec, block) // waits for a free slot
	time.Sleep(50 * time.Millisecond)
	if j, _ := s.Job(ctx, second.ID); j.Status != store.Queued {
		t.Errorf("second job is %s", j.Status)
	}
	short, stop := context.WithTimeout(ctx, 20*time.Millisecond)
	defer stop()
	if j, err := m.Wait(short, first.ID); err != nil || j.Status != store.Running {
		t.Errorf("wait with a limit: %+v %v", j, err)
	}
	m.Cancel(ctx, second.ID)
	s.RequestCancel(ctx, first.ID) // as another process would do it
	for _, id := range []int64{first.ID, second.ID} {
		if j, _ := m.Wait(ctx, id); j.Status != store.Cancelled || j.Steps[0].Status != store.Cancelled || j.Steps[1].Status != store.Cancelled {
			t.Errorf("%+v", j)
		}
	}
	select {
	case <-closed:
	case <-time.After(5 * time.Second):
		t.Error("a job that was cancelled before it started did not clean up")
	}
}

func TestRecover(t *testing.T) {
	ctx := context.Background()
	m, s, spec := setup(t)
	j, err := s.CreateJob(ctx, store.Job{UserID: spec.User, Kind: "x", Title: "X", PID: 1 << 22})
	if err != nil {
		t.Fatal(err)
	}
	if again, err := m.Recover(ctx); err != nil || len(again) != 0 {
		t.Fatal(again, err)
	}
	if j, _ = s.Job(ctx, j.ID); j.Status != store.Failed || !strings.Contains(string(j.Error), "Start it again") {
		t.Errorf("%+v", j)
	}
}

func waitFor(t *testing.T, m *Manager, id int64) *store.Job {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	j, err := m.Wait(ctx, id)
	if err != nil || !j.Status.Done() {
		t.Fatalf("%+v %v", j, err)
	}
	return j
}

// TestFair lets a person run one job at a time, while others go on.
func TestFair(t *testing.T) {
	m, s, spec := setup(t)
	m.parallel = 2
	ctx := context.Background()
	b, err := s.CreateUser(ctx, "b", "", store.Member)
	if err != nil {
		t.Fatal(err)
	}
	spec.PerUser = 1
	hold, started := make(chan struct{}), make(chan string, 9)
	start := func(user int64, name string, wait bool) int64 {
		t.Helper()
		x := spec
		x.User, x.Steps = user, []store.Step{{ID: "a", Title: "A"}}
		j, err := m.Start(ctx, x, func(context.Context, *Run) (any, error) {
			started <- name
			if wait {
				<-hold
			}
			return nil, nil
		})
		if err != nil {
			t.Fatal(err)
		}
		return j.ID
	}
	start(spec.User, "a1", true)
	if x := <-started; x != "a1" {
		t.Fatal(x)
	}
	second := start(spec.User, "a2", false)
	time.Sleep(50 * time.Millisecond)
	waitFor(t, m, start(b.ID, "b1", false))
	if x := <-started; x != "b1" {
		t.Errorf("%s ran before b1", x)
	}
	if len(m.Running()) != 2 {
		t.Errorf("%v", m.Running())
	}
	close(hold)
	waitFor(t, m, second)
	if x := <-started; x != "a2" {
		t.Error(x)
	}
}

func TestLimits(t *testing.T) {
	m, _, spec := setup(t)
	ctx := context.Background()
	done := make(chan bool, 1)
	spec.Done = func() { done <- true }
	spec.Begin = func(int64) (time.Duration, error) { return 50 * time.Millisecond, nil }
	j, err := m.Start(ctx, spec, func(ctx context.Context, r *Run) (any, error) {
		return nil, r.Do(ctx, "a", func(func(string)) (string, error) { <-ctx.Done(); return "", context.Cause(ctx) })
	})
	if err != nil {
		t.Fatal(err)
	}
	if j := waitFor(t, m, j.ID); j.Status != store.Failed || !strings.Contains(string(j.Error), "longer than 1 minutes") {
		t.Errorf("%s %s", j.Status, j.Error)
	}
	<-done
	// Begin can refuse a job that waited.
	spec.Begin = func(int64) (time.Duration, error) { return 0, errors.New("nothing left") }
	j, err = m.Start(ctx, spec, func(context.Context, *Run) (any, error) { t.Error("it runs"); return nil, nil })
	if err != nil {
		t.Fatal(err)
	}
	if j := waitFor(t, m, j.ID); j.Status != store.Failed || !strings.Contains(string(j.Error), "nothing left") {
		t.Errorf("%s %s", j.Status, j.Error)
	}
	<-done
}

// TestLongLog stops a log from filling the disk.
func TestLongLog(t *testing.T) {
	m, _, spec := setup(t)
	line := strings.Repeat("x", 1<<20)
	j, err := m.Start(context.Background(), spec, func(ctx context.Context, r *Run) (any, error) {
		return nil, r.Do(ctx, "a", func(log func(string)) (string, error) {
			for range 40 {
				log(line)
			}
			return "", nil
		})
	})
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, m, j.ID)
	i, err := os.Stat(m.path(j.ID))
	if err != nil || i.Size() > maxLog+2<<20 {
		t.Errorf("%v %v", i.Size(), err)
	}
}

func TestNews(t *testing.T) {
	m, s, spec := setup(t)
	next := make(chan func(*Run))
	j, err := m.Start(context.Background(), spec, func(ctx context.Context, r *Run) (any, error) {
		for do := range next {
			do(r)
		}
		return nil, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	do := func(f func(*Run)) {
		done := make(chan struct{})
		next <- func(r *Run) { f(r); close(done) }
		<-done
	}
	do(func(*Run) {}) // it runs now
	// Another process sees the same database and files.
	other := New(s, m.dir, 1)
	defer other.Close()
	for name, from := range map[string]*Manager{"this process": m, "another process": other} {
		news := func(limit time.Duration, pos int64, seen string) (*store.Job, time.Duration) {
			t.Helper()
			ctx, cancel := context.WithTimeout(context.Background(), limit)
			defer cancel()
			begin := time.Now()
			got, err := from.News(ctx, j.ID, pos, seen)
			if err != nil {
				t.Fatal(name, err)
			}
			return got, time.Since(begin)
		}
		now, _ := news(time.Second, 0, "")
		seen, pos := m.Seen(now), m.size(j.ID)
		if _, took := news(300*time.Millisecond, pos, seen); took < 290*time.Millisecond {
			t.Errorf("%s: returned after %s without news", name, took)
		}
		time.AfterFunc(50*time.Millisecond, func() { do(func(r *Run) { r.Logf("a", "hello") }) })
		if got, took := news(10*time.Second, pos, seen); took > 2*time.Second || m.Seen(got) != seen || m.size(j.ID) <= pos {
			t.Errorf("%s: a line took %s", name, took)
		}
		// Without the log only the steps count.
		if _, took := news(200*time.Millisecond, -1, seen); took < 190*time.Millisecond {
			t.Errorf("%s: returned after %s because of the log", name, took)
		}
		time.AfterFunc(50*time.Millisecond, func() { do(func(r *Run) { r.Set("a", store.Running, name) }) })
		if got, took := news(10*time.Second, -1, seen); took > 2*time.Second || m.Seen(got) == seen || got.Steps[0].Note != name {
			t.Errorf("%s: a step took %s: %+v", name, took, got.Steps)
		}
	}
	time.AfterFunc(50*time.Millisecond, func() { close(next) })
	now, _ := s.Job(context.Background(), j.ID)
	for range 3 { // the end can come in two parts, the last step and the result
		if now, err = m.News(context.Background(), j.ID, -1, m.Seen(now)); err != nil {
			t.Fatal(err)
		}
	}
	if now.Status != store.Succeeded {
		t.Errorf("%+v", now)
	}
}

// TestQueue starts the oldest job first and says where the others are.
func TestQueue(t *testing.T) {
	m, s, spec := setup(t)
	ctx := context.Background()
	b, err := s.CreateUser(ctx, "b", "", store.Member)
	if err != nil {
		t.Fatal(err)
	}
	hold, started := make(chan struct{}), make(chan string, 20)
	start := func(user int64, name string, builds bool) int64 {
		t.Helper()
		x := spec
		x.User, x.PerUser, x.Builds, x.Steps = user, 1, builds, nil
		j, err := m.Start(ctx, x, func(context.Context, *Run) (any, error) {
			started <- name
			if builds {
				<-hold
			}
			return nil, nil
		})
		if err != nil {
			t.Fatal(err)
		}
		return j.ID
	}
	place := func(id int64, want string) {
		t.Helper()
		got := ""
		if p := m.Place(id); p != nil {
			got = p.String()
		}
		if got != want {
			t.Errorf("job %d: %q instead of %q", id, got, want)
		}
	}
	first := start(spec.User, "a1", true)
	if x := <-started; x != "a1" {
		t.Fatal(x)
	}
	a2, b1, b2 := start(spec.User, "a2", true), start(b.ID, "b1", true), start(b.ID, "b2", true)
	c, err := s.CreateUser(ctx, "c", "", store.Member)
	if err != nil {
		t.Fatal(err)
	}
	c1 := start(c.ID, "c1", true)
	place(first, "")
	place(a2, "Waiting for another job of yours to finish.")
	place(b1, "Waiting for a free place. This job is the next one.")
	place(b2, "Waiting for another job of yours to finish.")
	place(c1, "Waiting for a free place. 1 other job starts before this one.")
	// What needs no Nix does not wait for builds, not even for those of the same person.
	waitFor(t, m, start(spec.User, "quick", false))
	if x := <-started; x != "quick" {
		t.Error(x)
	}
	// News come when the place changes.
	j, err := s.Job(ctx, b2)
	if err != nil {
		t.Fatal(err)
	}
	seen, news := m.Seen(j), make(chan bool)
	go func() {
		limited, cancel := context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
		m.News(limited, b2, -1, seen)
		news <- true
	}()
	time.Sleep(20 * time.Millisecond) // let it wait
	if err := m.Cancel(ctx, b1); err != nil {
		t.Fatal(err)
	}
	waitFor(t, m, b1)
	begun := time.Now()
	<-news
	if time.Since(begun) > 10*time.Second {
		t.Error("nobody told that the place changed")
	}
	place(b2, "Waiting for a free place. This job is the next one.")
	close(hold)
	for _, id := range []int64{first, a2, b2, c1} {
		waitFor(t, m, id)
	}
	// Of those that may run, the oldest goes first.
	for _, want := range []string{"a2", "b2", "c1"} {
		if got := <-started; got != want {
			t.Errorf("%s instead of %s", got, want)
		}
	}
	if len(m.queue)+len(m.busy)+m.taken[true]+m.taken[false] != 0 {
		t.Errorf("something is left: %v %v %v", m.queue, m.busy, m.taken)
	}
}

// TestStop puts jobs that can be repeated back into the queue.
func TestStop(t *testing.T) {
	m, s, spec := setup(t)
	ctx := context.Background()
	m.Keep = func(j *store.Job) bool { return j.Request != "" }
	work := func(ctx context.Context, r *Run) (any, error) {
		return nil, r.Do(ctx, "a", func(log func(string)) (string, error) {
			log("first")
			<-ctx.Done()
			return "", context.Cause(ctx)
		})
	}
	var ids []int64
	for _, q := range []string{"x", "", "y", ""} {
		spec.Request = q
		j, err := m.Start(ctx, spec, work)
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, j.ID)
	}
	for j, _ := s.Job(ctx, ids[0]); j.Steps[0].Status != store.Running; j, _ = s.Job(ctx, ids[0]) {
		time.Sleep(5 * time.Millisecond)
	}
	m.Close()
	for i, want := range []store.Status{store.Queued, store.Failed, store.Queued, store.Failed} {
		if j, _ := s.Job(ctx, ids[i]); j.Status != want || !j.Started.IsZero() || want == store.Failed && !strings.Contains(string(j.Error), "Start it again") {
			t.Errorf("job %d: %+v", i, j)
		}
	}
	next := New(s, m.dir, 1)
	next.Keep = m.Keep
	defer next.Close()
	again, err := next.Recover(ctx)
	if err != nil || len(again) != 2 || again[0].ID != ids[0] || again[1].ID != ids[2] || again[0].Request != "x" {
		t.Fatalf("%+v %v", again, err)
	}
	spec.Again, spec.Request = again[0], "x"
	j, err := next.Start(ctx, spec, func(ctx context.Context, r *Run) (any, error) {
		return nil, r.Do(ctx, "a", func(log func(string)) (string, error) { log("second"); return "", nil })
	})
	if err != nil || j.ID != ids[0] {
		t.Fatalf("%+v %v", j, err)
	}
	if j = waitFor(t, next, j.ID); j.Status != store.Succeeded || len(j.Error) != 0 {
		t.Errorf("%+v", j)
	}
	lines, _, _ := next.Log(j.ID, 0)
	if len(lines) != 3 || lines[0].Text != "first" || !strings.Contains(lines[1].Text, "restarted") || lines[2].Text != "second" {
		t.Errorf("%+v", lines)
	}
}

// Logs do not outlive the flake or the account of their job.
func TestPrune(t *testing.T) {
	ctx := context.Background()
	m, s, spec := setup(t)
	if err := m.Prune(ctx); err != nil { // nothing ran yet
		t.Fatal(err)
	}
	b, err := s.CreateUser(ctx, "b", "", store.Member)
	if err != nil {
		t.Fatal(err)
	}
	var logs []string
	for _, user := range []int64{spec.User, b.ID} {
		spec.User = user
		j, err := m.Start(ctx, spec, func(ctx context.Context, r *Run) (any, error) {
			return nil, r.Do(ctx, "a", func(log func(string)) (string, error) { log("x"); return "", nil })
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := m.Wait(ctx, j.ID); err != nil {
			t.Fatal(err)
		}
		logs = append(logs, m.path(j.ID))
	}
	if err := s.DeleteUser(ctx, b.ID); err != nil {
		t.Fatal(err)
	}
	if err := m.Prune(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(logs[0]); err != nil {
		t.Errorf("the log of a job that is still there: %v", err)
	}
	if _, err := os.Stat(logs[1]); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the log of a deleted account stays: %v", err)
	}
}
