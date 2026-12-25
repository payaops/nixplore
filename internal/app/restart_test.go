package app

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"nixplore/internal/jobs"
	"nixplore/internal/runner"
	"nixplore/internal/store"
)

// slowMachines takes its time, until the job is stopped.
type slowMachines struct {
	noMachines
	asked chan int64
}

func (s *slowMachines) Start(ctx context.Context, job int64, _ func(string)) (*runner.Machine, error) {
	s.asked <- job
	<-ctx.Done()
	return nil, context.Cause(ctx)
}

// TestRestart stops a server with jobs and starts the next one.
func TestRestart(t *testing.T) {
	a, ctx, m := public(t, Limits{Jobs: 1, Waiting: 5, Minutes: 60})
	slow := &slowMachines{asked: make(chan int64, 9)}
	a.Builds = slow
	if err := a.Recover(context.Background()); err != nil {
		t.Fatal(err)
	}
	run := call[*JobView](t, a, ctx, "check_flake", `{"flake":"x","until":"eval"}`)
	<-slow.asked
	image := call[*JobView](t, a, ctx, "build_image", `{"flake":"x","unit":"nixos/box","format":"iso"}`)
	if v := call[*JobView](t, a, ctx, "get_job", `{"id":2}`); v.Queue == nil || !v.Queue.Own || v.Seen == "" {
		t.Errorf("%+v", v)
	}
	stale := call[*JobView](t, a, ctx, "create_release", `{"flake":"x"}`)
	broken := call[*JobView](t, a, ctx, "check_flake", `{"flake":"x"}`)
	other, err := a.start(ctx, jobs.Spec{Kind: "deploy", Title: "Deploy", Builds: true}, func(context.Context, *jobs.Run) (any, error) { return nil, nil })
	if err != nil {
		t.Fatal(err)
	}

	a.Jobs.Close()
	next := jobs.New(a.Store, filepath.Join(a.Dir, "jobs"), 1)
	next.Describe, a.Jobs = a.Jobs.Describe, next
	t.Cleanup(next.Close)
	a.Builds = m
	// Meanwhile the flake gets another name, and one job was the reason of a crash before.
	call[*EditResult](t, a, ctx, "edit_flake", `{"flake":"x","changes":[{"do":"patch_flake","patch":{"name":"renamed"}}]}`)
	j, err := a.Store.Job(ctx, broken.ID)
	if err != nil {
		t.Fatal(err)
	}
	var q request
	if err := json.Unmarshal([]byte(j.Request), &q); err != nil || q.Op != "check_flake" || q.Scope != store.BuildScope {
		t.Fatalf("%s %v", j.Request, err)
	}
	q.Tries = maxTries
	data, _ := json.Marshal(q)
	j.Request = string(data)
	if j, err = a.Store.RestartJob(ctx, *j); err != nil {
		t.Fatal(err)
	}
	j.Status, j.Started, j.PID = store.Running, time.Now(), 0
	if err := a.Store.UpdateJob(ctx, j); err != nil {
		t.Fatal(err)
	}
	if err := a.Recover(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, x := range []struct {
		job  *JobView
		want string
	}{{run, "no machines today"}, {image, "no machines today"}, {stale, "the flake was changed since then"}, {broken, "broke down 3 times"}, {other, "Start it again"}} {
		v := finish(t, a, ctx, x.job, store.Failed)
		if p := problemOf(t, v); !strings.Contains(p.Message, x.want) {
			t.Errorf("%s: %s", v.Title, p.Message)
		}
	}
	if m.asked != 2 || m.swept != 1 {
		t.Errorf("%d machines, looked for old ones %d times", m.asked, m.swept)
	}
	if used, err := a.used(ctx, 0); err != nil || used > time.Minute {
		t.Errorf("%s %v", used, err)
	}
}

// TestRepeatable keeps a release from being saved twice.
func TestRepeatable(t *testing.T) {
	step := func(s store.Status) []store.Step {
		return []store.Step{{ID: "eval:x", Status: store.Failed}, {ID: "release", Status: s}}
	}
	for want, j := range map[bool]*store.Job{
		true:  {Request: `{"op":"create_release"}`, Steps: step(store.Queued)},
		false: {Request: `{"op":"create_release"}`, Steps: step(store.Running)},
	} {
		if repeatableJob(j) != want {
			t.Errorf("%+v", j)
		}
	}
	if repeatableJob(&store.Job{}) {
		t.Error("a job without a request")
	}
}
