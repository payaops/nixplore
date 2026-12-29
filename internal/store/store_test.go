package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"nixplore/internal/model"
)

func open(t *testing.T) (*Store, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "sub", "nixplore.db")
	s, err := Open(path, "")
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
	shared := flake(s.CreateFlake(ctx, b.ID, &model.Flake{Name: "one"}, "", Public, "k2", "a/one", "Forked"))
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
	// Others only see a public flake once it has a release.
	if n := count(FlakeFilter{}); n != 0 {
		t.Errorf("visitors see %d flakes without a release", n)
	}
	if n := count(FlakeFilter{Viewer: b.ID}); n != 1 {
		t.Errorf("the owner sees %d flakes", n)
	}
	must[Release](t)(s.CreateRelease(ctx, shared.ID, Release{Rev: 1, Level: "vet"}, func(int) (string, error) { return "c", nil }))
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
	s2, err := Open(path, "")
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

// older makes a file the way an earlier version left it.
func older(t *testing.T, path string, version int, content string) {
	t.Helper()
	db := must[*sql.DB](t)(sql.Open("sqlite", path))
	defer db.Close()
	for _, q := range append(slices.Clone(migrations[:version]), fmt.Sprintf("PRAGMA user_version = %d", version), content) {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
}

// TestUpgrade opens a file from before accounts could be connected.
func TestUpgrade(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "nixplore.db")
	older(t, path, 1, `INSERT INTO users(name, role, created) VALUES('kim', 'admin', 1), ('sam', 'member', 1);
			INSERT INTO flakes(owner_id, name, doc, visibility, share_key, created, updated) VALUES(1, 'x', '{}', 'private', 'k', 1, 1);
			INSERT INTO mirrors(flake_id, url, secret, created) VALUES(1, 'https://example.org/x', 'plain-text-token', 1)`)
	s := must[*Store](t)(Open(path, ""))
	defer s.Close()
	if m := must[Mirror](t)(s.Mirror(ctx, 1, 1)); m.Secret != "plain-text-token" || m.Service != "" {
		t.Errorf("%+v", m)
	}
	kim, sam := must[*User](t)(s.User(ctx, "kim")), must[*User](t)(s.User(ctx, "sam"))
	if kim.Email != "" || sam.Email != "" {
		t.Errorf("%+v %+v", kim, sam)
	}
	kim.Email, sam.Email = "kim@example.org", "KIM@example.org"
	if err := s.UpdateUser(ctx, kim); err != nil {
		t.Fatal(err)
	}
	if err := s.UpdateUser(ctx, sam); !errors.Is(err, ErrExists) {
		t.Errorf("two accounts have one address: %v", err)
	}
	// An account at a service logs in one person, but others may push to it.
	c := Connection{Service: "github", Subject: "1", Login: "k", SignIn: true}
	if err := s.Connect(ctx, kim.ID, c); err != nil {
		t.Fatal(err)
	}
	if err := s.Connect(ctx, sam.ID, c); !errors.Is(err, ErrExists) {
		t.Errorf("one login for two accounts: %v", err)
	}
	c.SignIn, c.Token = false, "t"
	if err := s.Connect(ctx, sam.ID, c); err != nil {
		t.Error(err)
	}
	if u := must[*User](t)(s.ConnectedUser(ctx, "github", "1")); u.ID != kim.ID {
		t.Errorf("logs in %s", u.Name)
	}
	if err := s.CreateMailLink(ctx, "old", MailLink{Email: "a@b.c"}, -time.Minute); err != nil {
		t.Fatal(err)
	}
	if _, err := s.MailLink(ctx, "old"); !errors.Is(err, ErrNotFound) || !errors.Is(s.UseMailLink(ctx, "old"), ErrNotFound) {
		t.Errorf("an old link works: %v", err)
	}
}

func TestSecrets(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "nixplore.db")
	older(t, path, 2, `INSERT INTO users(name, role, created) VALUES('kim', 'admin', 1);
		INSERT INTO flakes(owner_id, name, doc, visibility, share_key, created, updated) VALUES(1, 'x', '{}', 'private', 'k', 1, 1);
		INSERT INTO mirrors(flake_id, url, secret, created) VALUES(1, 'https://example.org/x', 'plain-mirror', 1), (1, 'https://example.org/y', '', 1);
		INSERT INTO connections VALUES(1, 'gitlab', '7', 'kim', 'plain-token', 'plain-refresh', 5, 0, 1)`)
	s := must[*Store](t)(Open(path, ""))
	key := filepath.Join(filepath.Dir(path), "secret.key")
	if st := must[os.FileInfo](t)(os.Stat(key)); st.Mode().Perm() != 0o600 {
		t.Errorf("mode of the key: %v", st.Mode())
	}
	check := func(s *Store) {
		t.Helper()
		m := must[[]Mirror](t)(s.Mirrors(ctx, 1))
		if m[0].Secret != "plain-mirror" || m[0].Locked || m[1].Secret != "" || m[1].Locked {
			t.Errorf("%+v", m)
		}
		if c := must[Connection](t)(s.Connection(ctx, 1, "gitlab")); c.Token != "plain-token" || c.Refresh != "plain-refresh" {
			t.Errorf("%+v", c)
		}
	}
	check(s)
	if err := s.Connect(ctx, 1, Connection{Service: "github", Subject: "8", Login: "k", Token: "plain-other", SignIn: true}); err != nil {
		t.Fatal(err)
	}
	must[Mirror](t)(s.AddMirror(ctx, 1, Mirror{URL: "ssh://git@example.org/z", Secret: "plain-key"}))
	// The files hold nothing readable, also not in the journal of an open one.
	for _, f := range must[[]string](t)(filepath.Glob(path + "*")) {
		if strings.Contains(string(must[[]byte](t)(os.ReadFile(f))), "plain-") {
			t.Errorf("%s has a secret in plain text", filepath.Base(f))
		}
	}
	// A secret cannot be moved to an address that somebody else controls.
	s.db.Exec("UPDATE mirrors SET secret = (SELECT secret FROM mirrors WHERE id = 1) WHERE id = 2")
	if m := must[Mirror](t)(s.Mirror(ctx, 1, 2)); !m.Locked || m.Secret != "" {
		t.Errorf("moved: %+v", m)
	}
	s.db.Exec("UPDATE mirrors SET secret = '' WHERE id = 2")
	s.Close()
	s = must[*Store](t)(Open(path, ""))
	check(s)
	s.Close()

	// With another key everything else goes on working.
	other := filepath.Join(t.TempDir(), "key")
	if _, err := Open(path, other); err == nil {
		t.Error("a key file that is missing is not noticed")
	}
	os.WriteFile(other, []byte("short"), 0o600)
	if _, err := Open(path, other); err == nil {
		t.Error("a short key is accepted")
	}
	os.WriteFile(other, []byte(strings.Repeat("k", 40)), 0o600)
	s = must[*Store](t)(Open(path, other))
	if m := must[[]Mirror](t)(s.Mirrors(ctx, 1)); !m[0].Locked || m[0].Secret != "" {
		t.Errorf("%+v", m[0])
	}
	if c := must[Connection](t)(s.Connection(ctx, 1, "github")); c.Token != "" || !c.SignIn {
		t.Errorf("%+v", c)
	}
	s.Close()
	s = must[*Store](t)(Open(path, "")) // the right key is back
	defer s.Close()
	check(s)
}

func TestUsage(t *testing.T) {
	ctx := context.Background()
	s := must[*Store](t)(Open(filepath.Join(t.TempDir(), "x.db"), ""))
	defer s.Close()
	a, b := must[*User](t)(s.CreateUser(ctx, "a", "", Builder)), must[*User](t)(s.CreateUser(ctx, "b", "", Builder))
	since := time.Now().Add(-24 * time.Hour)
	for job, u := range []*User{a, a, b} {
		if err := s.StartUsage(ctx, u.ID, int64(job+1)); err != nil {
			t.Fatal(err)
		}
	}
	minutes := func(minutes ...int) {
		t.Helper()
		for i, m := range minutes {
			if _, err := s.db.Exec("UPDATE usage SET started = started - ? WHERE job_id = ?", (time.Duration(m) * time.Minute).Milliseconds(), i+1); err != nil {
				t.Fatal(err)
			}
		}
	}
	minutes(10, 20, 40)
	if err := errors.Join(s.EndUsage(ctx, 1), s.EndUsage(ctx, 1)); err != nil {
		t.Fatal(err)
	}
	near := func(got time.Duration, want int) {
		t.Helper()
		if d := got - time.Duration(want)*time.Minute; d < -time.Second || d > time.Minute {
			t.Errorf("%s instead of %d minutes", got, want)
		}
	}
	near(must[time.Duration](t)(s.Usage(ctx, a.ID, since)), 30) // one still runs
	near(must[time.Duration](t)(s.Usage(ctx, 0, since)), 70)
	near(must[time.Duration](t)(s.Usage(ctx, a.ID, time.Now().Add(-5*time.Minute))), 10)
	if err := errors.Join(s.DropUsage(ctx, 1), s.DropUsage(ctx, 2)); err != nil {
		t.Fatal(err)
	}
	near(must[time.Duration](t)(s.Usage(ctx, a.ID, since)), 0)

	a.Minutes = -1
	if err := s.UpdateUser(ctx, a); err != nil {
		t.Fatal(err)
	}
	if u := must[*User](t)(s.User(ctx, "a")); u.Minutes != -1 {
		t.Errorf("%+v", u)
	}
}

func TestClouds(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "x.db")
	s := must[*Store](t)(Open(path, ""))
	defer s.Close()
	a, b := must[*User](t)(s.CreateUser(ctx, "a", "", Builder)), must[*User](t)(s.CreateUser(ctx, "b", "", Builder))
	if _, err := s.CloudToken(ctx, a.ID, "hetzner"); !errors.Is(err, ErrNotFound) {
		t.Error(err)
	}
	for _, token := range []string{"first-token", "second-token"} {
		if err := s.ConnectCloud(ctx, a.ID, "hetzner", token); err != nil {
			t.Fatal(err)
		}
	}
	if x := must[string](t)(s.CloudToken(ctx, a.ID, "hetzner")); x != "second-token" {
		t.Error(x)
	}
	if _, err := s.CloudToken(ctx, b.ID, "hetzner"); !errors.Is(err, ErrNotFound) {
		t.Errorf("somebody else gets the token: %v", err)
	}
	for _, f := range []string{path, path + "-wal"} {
		if data, _ := os.ReadFile(f); strings.Contains(string(data), "second-token") {
			t.Errorf("%s has the token as plain text", f)
		}
	}
	f, err := s.CreateFlake(ctx, a.ID, &model.Flake{Name: "y"}, "", Private, "k9", "", "Created")
	if err != nil {
		t.Fatal(err)
	}
	x := must[Server](t)(s.AddServer(ctx, Server{UserID: a.ID, FlakeID: f.ID, Unit: "nixos/box", Provider: "hetzner", Name: "box-1", Size: "s", Location: "l", Price: "€4", State: "creating"}))
	if _, err := s.Server(ctx, b.ID, "box-1"); !errors.Is(err, ErrNotFound) {
		t.Errorf("somebody else sees the server: %v", err)
	}
	x.External, x.Address = "42", "192.0.2.1"
	if err := errors.Join(s.UpdateServer(ctx, x), s.FailServers(ctx)); err != nil {
		t.Fatal(err)
	}
	if l := must[[]Server](t)(s.Servers(ctx, a.ID)); len(l) != 1 || l[0].Flake != "a/y" {
		t.Errorf("%+v", l)
	}
	if err := s.DeleteFlake(ctx, f.ID); err != nil { // the server stays
		t.Fatal(err)
	}
	if l := must[[]Server](t)(s.Servers(ctx, a.ID)); len(l) != 1 || l[0].Flake != "" || l[0].State != "failed" || l[0].External != "42" || l[0].Created.IsZero() {
		t.Errorf("%+v", l)
	}
	if err := errors.Join(s.DeleteServer(ctx, x.ID), s.DisconnectCloud(ctx, a.ID, "hetzner")); err != nil {
		t.Fatal(err)
	}
	if err := s.DisconnectCloud(ctx, a.ID, "hetzner"); !errors.Is(err, ErrNotFound) {
		t.Error(err)
	}
}
