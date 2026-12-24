package app

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"nixplore/internal/jobs"
	"nixplore/internal/store"
)

func TestWatch(t *testing.T) {
	a, ctx := open(t, false)
	as := func(name string) context.Context {
		t.Helper()
		call[*UserResult](t, a, ctx, "create_user", `{"name":"`+name+`","password":"correct horse"}`)
		u, err := a.Store.User(ctx, name)
		if err != nil {
			t.Fatal(err)
		}
		return WithActor(context.Background(), Actor{User: u, Scope: store.AdminScope})
	}
	ada, eve := as("ada"), as("eve")
	call[*FlakeView](t, a, ada, "create_flake", `{"name":"x","units":[{"kind":"devshell","name":"default"}]}`)
	call[*FlakeView](t, a, ada, "create_flake", `{"name":"y"}`)

	fails(t, a, context.Background(), "watch_changes", `{}`, Unauthorized, "log in")
	fails(t, a, eve, "watch_changes", `{"flake":"ada/x"}`, NotFound, "")
	fails(t, a, ada, "watch_changes", `{"flake":"x","seen":"?"}`, Invalid, "last answer")
	call[*ShareResult](t, a, ada, "share_flake", `{"flake":"x","visibility":"public"}`)
	fails(t, a, eve, "watch_changes", `{"flake":"ada/x"}`, Forbidden, "belongs to ada")

	watch := func(in string) *Changes { t.Helper(); return call[*Changes](t, a, ada, "watch_changes", in) }
	one, all, other := watch(`{"flake":"x"}`), watch(`{}`), watch(`{"flake":"y","no_jobs":true}`)
	if one.Changed || one.Flake != "ada/x" || one.Rev != 1 || len(one.Edits) != 0 || all.Changed || all.Flake != "" {
		t.Fatalf("%+v %+v", one, all)
	}
	// Somebody waits while somebody else makes a change.
	time.AfterFunc(100*time.Millisecond, func() {
		a.Call(ada, "edit_flake", json.RawMessage(`{"flake":"x","changes":[{"do":"add_packages","unit":"devshell/default","names":["go"]}]}`))
	})
	begin := time.Now()
	next := watch(fmt.Sprintf(`{"flake":"x","seen":%q,"wait":20}`, one.Seen))
	if took := time.Since(begin); took > 5*time.Second || !next.Changed || next.Rev != 2 || len(next.Edits) != 1 || next.Edits[0].Rev != 2 || !strings.Contains(next.Edits[0].Summary, "go") {
		t.Fatalf("after %s: %+v", took, next)
	}
	if c := watch(fmt.Sprintf(`{"seen":%q}`, all.Seen)); !c.Changed || len(c.Edits) != 1 || c.Edits[0].Flake != "ada/x" {
		t.Errorf("%+v", c)
	}
	if c := watch(fmt.Sprintf(`{"flake":"y","seen":%q,"wait":1}`, other.Seen)); c.Changed {
		t.Errorf("another flake changed: %+v", c)
	}

	// A job counts unless it does not matter.
	quiet := watch(`{"flake":"x","no_jobs":true}`)
	f, err := a.Store.Flake(ada, "ada", "x")
	if err != nil {
		t.Fatal(err)
	}
	hold := make(chan struct{})
	j, err := a.start(ada, jobs.Spec{Flake: f.ID, Kind: "test", Title: "Test", Steps: []store.Step{{ID: "a", Title: "A"}}}, func(_ context.Context, r *jobs.Run) (any, error) {
		<-hold
		r.Logf("a", "hello")
		<-hold
		return nil, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if c := watch(fmt.Sprintf(`{"flake":"x","seen":%q}`, next.Seen)); !c.Changed || len(c.Edits) != 0 || len(c.Jobs) != 1 || c.Jobs[0].Steps != nil {
		t.Errorf("%+v", c)
	}
	if c := watch(fmt.Sprintf(`{"flake":"x","seen":%q,"wait":1,"no_jobs":true}`, quiet.Seen)); c.Changed || c.Jobs != nil {
		t.Errorf("%+v", c)
	}

	// The same for the output of the job.
	job := func(in string) *JobView { t.Helper(); return call[*JobView](t, a, ada, "get_job", in) }
	v := job(fmt.Sprintf(`{"id":%d}`, j.ID))
	for v.Status == store.Queued {
		v = job(fmt.Sprintf(`{"id":%d,"wait":9,"seen":%q}`, j.ID, v.Seen))
	}
	time.AfterFunc(100*time.Millisecond, func() { hold <- struct{}{} })
	begin = time.Now()
	v = job(fmt.Sprintf(`{"id":%d,"wait":20,"seen":%q}`, j.ID, v.Seen))
	if took := time.Since(begin); took > 5*time.Second || len(v.Log) != 1 || v.Log[0].Text != "hello" || v.Status.Done() {
		t.Errorf("after %s: %+v", took, v)
	}
	fails(t, a, eve, "get_job", fmt.Sprintf(`{"id":%d,"wait":1,"seen":"x"}`, j.ID), NotFound, "no job")
	close(hold)
	if v = job(fmt.Sprintf(`{"id":%d,"wait":20}`, j.ID)); v.Status != store.Succeeded || v.Seen != "" {
		t.Errorf("%+v", v)
	}

	// Release, lock file, name and the end of a flake.
	now := watch(`{"flake":"x"}`)
	if err := a.Store.SetLock(ctx, f.ID, "{}"); err != nil {
		t.Fatal(err)
	}
	if now = watch(fmt.Sprintf(`{"flake":"x","seen":%q}`, now.Seen)); !now.Changed {
		t.Error("a new lock file is no change")
	}
	time.AfterFunc(100*time.Millisecond, func() { a.Call(ada, "delete_flake", json.RawMessage(`{"flake":"x"}`)) })
	fails(t, a, ada, "watch_changes", fmt.Sprintf(`{"flake":"x","seen":%q}`, now.Seen), NotFound, "was deleted")

	// Waiting is limited for each account, and gets free again.
	var ends []func()
	for range maxHeld {
		_, end, err := a.hold(ada, 60)
		if err != nil {
			t.Fatal(err)
		}
		ends = append(ends, end)
	}
	state := watch(`{}`)
	fails(t, a, ada, "watch_changes", fmt.Sprintf(`{"seen":%q}`, state.Seen), Limited, "wait")
	if _, end, err := a.hold(eve, 60); err != nil {
		t.Error("somebody else has to wait too:", err)
	} else {
		end()
	}
	for _, end := range ends {
		end()
	}
	if c := watch(fmt.Sprintf(`{"seen":%q,"wait":1}`, state.Seen)); c.Changed || len(a.held.by) != 0 {
		t.Errorf("%+v %v", c, a.held.by)
	}
}
