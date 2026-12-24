package store

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"nixplore/internal/model"
)

func open(t *testing.T) (*Store, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "sub", "nixplore.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s, path
}

func must[T any](t *testing.T) func(T, error) T {
	return func(v T, err error) T {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
}

func TestUsers(t *testing.T) {
	ctx := context.Background()
	s, path := open(t)
	if st, _ := os.Stat(path); st.Mode().Perm() != 0o600 {
		t.Errorf("mode %v", st.Mode())
	}
	u := must[*User](t)(s.CreateUser(ctx, "Alice", "hash", Builder))
	if _, err := s.CreateUser(ctx, "alice", "", Member); !errors.Is(err, ErrExists) {
		t.Errorf("names are not case-insensitive: %v", err)
	}
	if x := must[*User](t)(s.User(ctx, "ALICE")); x.ID != u.ID || !x.CanBuild() || x.IsAdmin() {
		t.Errorf("got %+v", x)
	}
	if err := s.CreateSession(ctx, "d1", u.ID, time.Hour); err != nil {
		t.Fatal(err)
	}
	s.CreateSession(ctx, "d2", u.ID, -time.Hour)
	if _, err := s.SessionUser(ctx, "d1"); err != nil {
		t.Error(err)
	}
	if _, err := s.SessionUser(ctx, "d2"); !errors.Is(err, ErrNotFound) {
		t.Errorf("expired session: %v", err)
	}
	s.DeleteSessions(ctx, u.ID, "")
	if _, err := s.SessionUser(ctx, "d1"); !errors.Is(err, ErrNotFound) {
		t.Errorf("ended session: %v", err)
	}
	tok := must[Token](t)(s.CreateToken(ctx, u.ID, "ci", "td", WriteScope))
	x, scope, err := s.TokenUser(ctx, "td")
	if err != nil || x.ID != u.ID || scope != WriteScope {
		t.Errorf("%+v %s %v", x, scope, err)
	}
	if l := must[[]Token](t)(s.Tokens(ctx, u.ID)); len(l) != 1 || l[0].Used.IsZero() {
		t.Errorf("tokens %+v", l)
	}
	if err := s.DeleteToken(ctx, u.ID+1, tok.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("token of somebody else: %v", err)
	}
	if err := s.DeleteToken(ctx, u.ID, tok.ID); err != nil {
		t.Error(err)
	}
}

func TestFlakes(t *testing.T) {
	ctx := context.Background()
	s, path := open(t)
	a := must[*User](t)(s.CreateUser(ctx, "a", "", Admin))
	b := must[*User](t)(s.CreateUser(ctx, "b", "", Member))
	flake := must[*Flake](t)
	doc := &model.Flake{Name: "one", Description: "100% mine", Tags: []string{"Server"}, Units: []*model.Unit{{Kind: model.NixOS, Name: "web"}}}
	f := flake(s.CreateFlake(ctx, a.ID, doc, "", Private, "k1", "", "Created"))
	flake(s.CreateFlake(ctx, b.ID, &model.Flake{Name: "one"}, "", Public, "k2", "a/one", "Forked"))
	if _, err := s.CreateFlake(ctx, a.ID, &model.Flake{Name: "ONE"}, "", Private, "k3", "", ""); !errors.Is(err, ErrExists) {
		t.Errorf("name taken: %v", err)
	}
	if f.Ref() != "a/one" || f.Rev != 1 || f.Releases != 0 {
		t.Errorf("%+v", f)
	}
	count := func(q FlakeFilter) int {
		t.Helper()
		l, n, err := s.Flakes(ctx, q)
		if err != nil || len(l) != n {
			t.Fatal(l, n, err)
		}
		return n
	}
	for i, c := range []struct {
		q    FlakeFilter
		want int
	}{
		{FlakeFilter{}, 1}, {FlakeFilter{Viewer: a.ID}, 2}, {FlakeFilter{All: true}, 2}, {FlakeFilter{Viewer: a.ID, Query: "100% ser"}, 1},
		{FlakeFilter{Viewer: a.ID, Query: "web"}, 1}, {FlakeFilter{Viewer: a.ID, Tag: "Server"}, 1}, {FlakeFilter{Viewer: b.ID, Tag: "Server"}, 0},
		{FlakeFilter{Viewer: a.ID, Kind: model.NixOS}, 1}, {FlakeFilter{All: true, Owner: b.ID}, 1}, {FlakeFilter{All: true, Query: "_"}, 0},
	} {
		if n := count(c.q); n != c.want {
			t.Errorf("filter %d: %d flakes, want %d", i, n, c.want)
		}
	}
	if _, err := s.FlakeByKey(ctx, "k1"); !errors.Is(err, ErrNotFound) {
		t.Errorf("private flake by key: %v", err)
	}
	s.SetVisibility(ctx, f.ID, Unlisted, "k4")
	if x := flake(s.FlakeByKey(ctx, "k4")); x.ID != f.ID {
		t.Error("wrong flake")
	}

	next := f.Doc.Clone()
	next.Name = "two"
	f2 := flake(s.SaveFlake(ctx, f.ID, 1, next, "Renamed"))
	if f2.Rev != 2 || f2.Doc.Name != "two" {
		t.Errorf("%+v", f2)
	}
	if _, err := s.SaveFlake(ctx, f.ID, 1, next, "late"); !errors.Is(err, ErrConflict) {
		t.Errorf("stale edit: %v", err)
	}
	if h := must[[]Revision](t)(s.History(ctx, f.ID, 0)); len(h) != 2 || h[0].Summary != "Renamed" {
		t.Errorf("history %+v", h)
	}
	if old := must[*model.Flake](t)(s.Revision(ctx, f.ID, 1)); old.Name != "one" {
		t.Errorf("old version %+v", old)
	}

	commit := func(n int) (string, error) { return "c" + string(rune('0'+n)), nil }
	release := must[Release](t)
	release(s.CreateRelease(ctx, f.ID, Release{Rev: 2, Level: "eval", Results: []UnitResult{{Unit: "nixos/web", Drv: "x"}}}, commit))
	release(s.CreateRelease(ctx, f.ID, Release{Rev: 2, Level: "vet"}, commit))
	boom := errors.New("boom")
	if _, err := s.CreateRelease(ctx, f.ID, Release{}, func(int) (string, error) { return "", boom }); !errors.Is(err, boom) {
		t.Errorf("failed commit: %v", err)
	}
	if r := release(s.Release(ctx, f.ID, 0)); r.Tag() != "v2" || r.Commit != "c2" {
		t.Errorf("latest %+v", r)
	}
	if r := release(s.Release(ctx, f.ID, 1)); len(r.Results) != 1 || r.Results[0].Drv != "x" {
		t.Errorf("first %+v", r)
	}
	if x := flake(s.FlakeByID(ctx, f.ID)); x.Releases != 2 || x.ReleaseRev != 2 || x.Released.IsZero() {
		t.Errorf("%+v", x)
	}

	m := must[Mirror](t)(s.AddMirror(ctx, f.ID, Mirror{URL: "https://example.org/x.git", Secret: "s", Auto: true}))
	s.MirrorPushed(ctx, m.ID, 0, "no access")
	if m = must[Mirror](t)(s.Mirror(ctx, f.ID, m.ID)); m.Error != "no access" || !m.Auto || m.Secret != "s" {
		t.Errorf("%+v", m)
	}

	j := must[*Job](t)(s.CreateJob(ctx, Job{UserID: a.ID, FlakeID: f.ID, Kind: "check", Title: "Check", PID: 1}))
	j.Status, j.Steps, j.Result, j.Finished = Failed, []Step{{ID: "vet", Status: Succeeded}}, []byte(`{"a":1}`), time.Now()
	if err := s.UpdateJob(ctx, j); err != nil {
		t.Fatal(err)
	}
	if j = must[*Job](t)(s.Job(ctx, j.ID)); j.Flake != "a/two" || len(j.Steps) != 1 || string(j.Result) != `{"a":1}` {
		t.Errorf("%+v", j)
	}
	if l := must[[]*Job](t)(s.ActiveJobs(ctx)); len(l) != 0 {
		t.Errorf("active %+v", l)
	}
	if ids := must[[]int64](t)(s.PruneJobs(ctx, 0)); len(ids) != 1 {
		t.Errorf("pruned %v", ids)
	}

	// Everything of an account goes away with it, also in a second process.
	s2, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	if err := s2.DeleteUser(ctx, a.ID); err != nil {
		t.Fatal(err)
	}
	if n := count(FlakeFilter{All: true}); n != 1 {
		t.Errorf("%d flakes are left", n)
	}
	if h := must[[]Revision](t)(s.History(ctx, f.ID, 0)); len(h) != 0 {
		t.Errorf("history is left: %+v", h)
	}
}
