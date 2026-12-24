package jobs

import (
	"context"
	"errors"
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
	if err := m.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	if j, _ = s.Job(ctx, j.ID); j.Status != store.Failed || !strings.Contains(string(j.Error), "Start it again") {
		t.Errorf("%+v", j)
	}
}
