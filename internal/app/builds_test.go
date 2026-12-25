package app

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"nixplore/internal/cloud"
	"nixplore/internal/jobs"
	"nixplore/internal/nix"
	"nixplore/internal/runner"
	"nixplore/internal/store"
)

// noMachines refuses to make machines and counts the attempts.
type noMachines struct{ asked, swept int }

func (n *noMachines) Title() string { return "a new test machine" }
func (n *noMachines) Start(context.Context, int64, func(string)) (*runner.Machine, error) {
	n.asked++
	return nil, errors.New("there are no machines today")
}
func (n *noMachines) Sweep(context.Context, func() []int64) error { n.swept++; return nil }

// public is a server where everybody may build, with an account.
func public(t *testing.T, l Limits) (*App, context.Context, *noMachines) {
	t.Helper()
	a, ctx := open(t, false)
	m := &noMachines{}
	a.Accounts, a.Limits, a.Builds = true, l, m
	// Whatever else runs here is a mistake.
	a.Nix = &nix.Nix{Bin: "/bin/false", Exec: func(_ context.Context, _ string, args []string, _ nix.Command) ([]byte, error) {
		if !slices.Equal(args, []string{"--version"}) {
			t.Errorf("Nix runs on the server: %q", args)
		}
		return nil, errors.New("no")
	}}
	call[*UserResult](t, a, ctx, "create_user", `{"name":"alice","password":"correct horse","role":"builder"}`)
	alice := actor(t, a, "alice")
	call[*FlakeView](t, a, alice, "create_flake", `{"name":"x","units":[{"kind":"devshell","name":"default","packages":["go"]},{"kind":"nixos","name":"box","images":["iso"]}]}`)
	return a, alice, m
}

func actor(t *testing.T, a *App, name string) context.Context {
	t.Helper()
	u, err := a.Store.User(context.Background(), name)
	if err != nil {
		t.Fatal(err)
	}
	return WithActor(context.Background(), Actor{User: u, Scope: store.BuildScope})
}

func problemOf(t *testing.T, j *JobView) Problem {
	t.Helper()
	var p Problem
	json.Unmarshal(j.Error, &p)
	return p
}

// TestApart makes sure that no command for somebody's flake runs on the
// server itself when there are machines for that.
func TestApart(t *testing.T) {
	a, ctx, m := public(t, Limits{})
	for i, x := range []struct{ op, in string }{
		{"check_flake", `{"flake":"x","until":"verify"}`}, {"check_flake", `{"flake":"x","until":"lock"}`}, {"update_lock", `{"flake":"x"}`},
		{"create_release", `{"flake":"x"}`}, {"build_image", `{"flake":"x","unit":"nixos/box","format":"iso"}`},
	} {
		j := finish(t, a, ctx, call[*JobView](t, a, ctx, x.op, x.in), store.Failed)
		if p := problemOf(t, j); !strings.Contains(p.Message, "no machines today") || m.asked != i+1 {
			t.Errorf("%s: %+v, %s", x.op, p, steps(j))
		}
	}
	// What needs no Nix needs no machine.
	finish(t, a, ctx, call[*JobView](t, a, ctx, "check_flake", `{"flake":"x","until":"code"}`), store.Succeeded)
	if m.asked != 5 {
		t.Errorf("%d machines", m.asked)
	}
	// People do not reach the network of the server.
	for _, host := range []string{"127.0.0.1", "root@10.0.0.1", "169.254.169.254", "localhost", "[::1]", "192.168.1.1", "::ffff:127.0.0.1"} {
		_, err := a.Call(ctx, "inspect_machine", json.RawMessage(`{"host":"`+host+`"}`))
		if p := Describe(err); p == nil || p.Code != Invalid {
			t.Errorf("%s: %+v", host, p)
		}
	}
	if me := call[*Me](t, a, ctx, "whoami", `{}`); me.BuildsOn != "a new test machine" {
		t.Errorf("%+v", me)
	}
	if err := a.Maintain(ctx); err != nil || m.swept != 1 {
		t.Errorf("%v %d", err, m.swept)
	}
}

func TestMinutes(t *testing.T) {
	a, ctx, m := public(t, Limits{Minutes: 30, JobMinutes: 20, Waiting: 2})
	alice := ActorFrom(ctx).User
	db, err := sql.Open("sqlite", filepath.Join(a.Dir, "nixplore.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if u := call[*Usage](t, a, ctx, "get_usage", `{}`); u.Minutes != 30 || u.Used != 0 || !u.Limited() || u.Percent() != 0 {
		t.Errorf("%+v", u)
	}
	left := func(want time.Duration) {
		t.Helper()
		x := actor(t, a, "alice")
		got, err := a.left(x, ActorFrom(x), a.limits(ActorFrom(x)))
		if err != nil || got > want || got < want-time.Minute {
			t.Errorf("%s %v instead of %s", got, err, want)
		}
	}
	left(20 * time.Minute)
	use := func(job int64, user int64, minutes int) {
		t.Helper()
		if err := a.Store.StartUsage(ctx, user, job); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec("UPDATE usage SET started = started - ? WHERE job_id = ?", (time.Duration(minutes) * time.Minute).Milliseconds(), job); err != nil {
			t.Fatal(err)
		}
		if err := a.Store.EndUsage(ctx, job); err != nil {
			t.Fatal(err)
		}
	}
	use(1001, alice.ID, 25)
	left(5 * time.Minute)
	use(1002, alice.ID, 6)
	fails(t, a, ctx, "check_flake", `{"flake":"x"}`, Limited, "used your 30 minutes")
	fails(t, a, ctx, "create_release", `{"flake":"x"}`, Limited, "used your 30 minutes")
	finish(t, a, ctx, call[*JobView](t, a, ctx, "check_flake", `{"flake":"x","until":"code"}`), store.Succeeded)
	// Deleting everything does not bring the minutes back.
	call[Done](t, a, ctx, "delete_flake", `{"flake":"x"}`)
	call[*FlakeView](t, a, ctx, "create_flake", `{"name":"x","units":[{"kind":"devshell","name":"default"}]}`)
	fails(t, a, ctx, "check_flake", `{"flake":"x"}`, Limited, "used your 30 minutes")

	// An administrator can give one account more, and has no limits.
	admin, err := a.LocalActor(ctx)
	if err != nil {
		t.Fatal(err)
	}
	admin.Local = false
	boss := WithActor(ctx, admin)
	if u := call[*store.User](t, a, boss, "update_user", `{"name":"alice","minutes_per_day":60}`); u.Minutes != 60 {
		t.Errorf("%+v", u)
	}
	left(20 * time.Minute)
	if l := a.limits(admin); l.Minutes != 0 || l.Jobs != 0 {
		t.Errorf("%+v", l)
	}
	fails(t, a, ctx, "update_user", `{"name":"alice","minutes_per_day":-1}`, Forbidden, "")
	// The limit for everybody counts as well.
	a.Limits.AllMinutes = 30
	fails(t, a, actor(t, a, "alice"), "check_flake", `{"flake":"x"}`, Limited, "this server has used its 30 minutes")
	if m.asked != 0 {
		t.Errorf("%d machines", m.asked)
	}
}

func TestWaiting(t *testing.T) {
	a, ctx, _ := public(t, Limits{Waiting: 2, Jobs: 1})
	hold := make(chan struct{})
	begin := func() (*JobView, error) {
		return a.start(ctx, jobs.Spec{Kind: "test", Title: "Test"}, func(context.Context, *jobs.Run) (any, error) { <-hold; return nil, nil })
	}
	var l []*JobView
	for range 2 {
		j, err := begin()
		if err != nil {
			t.Fatal(err)
		}
		l = append(l, j)
	}
	if _, err := begin(); Describe(err) == nil || Describe(err).Code != Limited || !strings.Contains(err.Error(), "2 of your jobs") {
		t.Errorf("%v", err)
	}
	close(hold)
	for _, j := range l {
		finish(t, a, ctx, j, store.Succeeded)
	}
	j, err := begin()
	if err != nil {
		t.Fatal(err)
	}
	finish(t, a, ctx, j, store.Succeeded)
}

func TestResults(t *testing.T) {
	a, ctx, _ := public(t, Limits{StorageMiB: 100, KeepDays: 7})
	f, err := a.Find(ctx, "x")
	if err != nil {
		t.Fatal(err)
	}
	old, fresh := filepath.Join(a.resultDir(f), "old"), filepath.Join(a.resultDir(f), "fresh")
	for _, d := range []string{old, fresh} {
		if err := errors.Join(os.MkdirAll(d, 0o700), os.WriteFile(filepath.Join(d, "image"), make([]byte, 1<<20), 0o600)); err != nil {
			t.Fatal(err)
		}
	}
	past := time.Now().Add(-8 * 24 * time.Hour)
	os.Chtimes(old, past, past)
	if u := call[*Usage](t, a, ctx, "get_usage", `{}`); int(u.Stored) != 2 {
		t.Errorf("%+v", u)
	}
	if err := a.Maintain(ctx); err != nil {
		t.Fatal(err)
	}
	if u := call[*Usage](t, a, ctx, "get_usage", `{}`); int(u.Stored) != 1 {
		t.Errorf("%+v", u)
	}
	// The job says until when the image is there.
	image := func(want bool) ImageResult {
		t.Helper()
		j := &store.Job{Kind: "image", Status: store.Succeeded, FlakeID: f.ID, Result: json.RawMessage(`{"flake":"alice/x","unit":"nixos/box","format":"iso","out":"/x","files":[]}`)}
		a.dated(j)
		var r ImageResult
		if err := json.Unmarshal(j.Result, &r); err != nil || r.Deleted == want {
			t.Errorf("%s %v", j.Result, err)
		}
		return r
	}
	link := filepath.Join(a.resultDir(f), "nixos-box-iso")
	image(false)
	if err := os.Symlink("/nix/store/00000000000000000000000000000000-x.iso", link); err != nil {
		t.Fatal(err)
	}
	if r := image(true); time.Until(r.Expires) < 167*time.Hour || time.Until(r.Expires) > 168*time.Hour {
		t.Errorf("%+v", r)
	}
	// What is only linked goes from the Nix store of the server, too.
	var gone []string
	a.Nix = &nix.Nix{Bin: "/bin/false", Exec: func(_ context.Context, _ string, args []string, _ nix.Command) ([]byte, error) {
		if _, err := os.Lstat(link); err == nil {
			t.Error("the link still protects the path")
		}
		gone = append(gone, strings.Join(args[max(0, len(args)-3):], " "))
		return nil, nil
	}}
	call[Done](t, a, ctx, "delete_results", `{"flake":"x"}`)
	if !slices.Equal(gone, []string{"store delete /nix/store/00000000000000000000000000000000-x.iso"}) {
		t.Errorf("%q", gone)
	}
	image(false)
	if _, err := os.Stat(fresh); !errors.Is(err, os.ErrNotExist) {
		t.Error("the image is still there")
	}
}

func TestFlakeLimit(t *testing.T) {
	a, ctx, _ := public(t, Limits{Flakes: 2})
	call[*FlakeView](t, a, ctx, "create_flake", `{"name":"y"}`)
	fails(t, a, ctx, "create_flake", `{"name":"z"}`, Limited, "you have 2 flakes, and 2 is the most")
	fails(t, a, ctx, "fork_flake", `{"flake":"x","name":"z"}`, Limited, "Delete one")
	if u := call[*Usage](t, a, ctx, "get_usage", `{}`); u.Flakes != 2 || u.MostFlakes != 2 || !u.Limited() {
		t.Errorf("%+v", u)
	}
	call[Done](t, a, ctx, "delete_flake", `{"flake":"y"}`)
	call[*FlakeView](t, a, ctx, "create_flake", `{"name":"z"}`)
	boss, err := a.LocalActor(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"a", "b", "c"} {
		call[*FlakeView](t, a, WithActor(context.Background(), boss), "create_flake", `{"name":"`+name+`"}`)
	}
}

// shop is a cloud provider that sells one server, which never answers.
type shop struct {
	created       []cloud.Request
	deleted       []string
	there         []cloud.Server
	refuse, stuck bool
}

func (s *shop) About() cloud.About {
	return cloud.About{ID: cloud.DigitalOcean, Title: "The shop", TokenRights: "all rights", TokenPage: "https://shop.example", StaticNetwork: true}
}
func (s *shop) Sizes(_ context.Context, token string) ([]cloud.Size, error) {
	if token != "good" {
		return nil, cloud.ErrLogin
	}
	return []cloud.Size{
		{ID: "tiny", Cores: 1, MemoryMiB: 512, DiskGB: 10, System: "x86_64-linux", Offers: []cloud.Offer{{Location: "x", Monthly: 1, Currency: "EUR"}}},
		{ID: "arm", Cores: 2, MemoryMiB: 4096, DiskGB: 40, System: "aarch64-linux", Offers: []cloud.Offer{{Location: "x", Monthly: 2, Currency: "EUR"}}},
		{ID: "small", Cores: 2, MemoryMiB: 4096, DiskGB: 40, System: "x86_64-linux", Offers: []cloud.Offer{{Location: "x", Monthly: 5, Currency: "EUR"}, {Location: "y", Monthly: 4, Currency: "EUR"}}},
	}, nil
}
func (s *shop) Create(_ context.Context, _ string, r cloud.Request) (cloud.Server, error) {
	s.created = append(s.created, r)
	x := cloud.Server{ID: "77", Name: r.Name}
	s.there = append(s.there, x)
	if s.refuse {
		return cloud.Server{}, errors.New("the answer got lost")
	}
	return x, nil
}
func (s *shop) Server(context.Context, string, string) (cloud.Server, error) {
	return cloud.Server{}, cloud.ErrNotFound
}
func (s *shop) Delete(_ context.Context, _, id string) error {
	if s.stuck {
		return errors.New("try it later")
	}
	s.deleted = append(s.deleted, id)
	return nil
}
func (s *shop) List(_ context.Context, _, tag string) ([]cloud.Server, error) {
	var out []cloud.Server
	for _, x := range s.there {
		if x.Name == tag {
			out = append(out, x)
		}
	}
	return out, nil
}

const login1 = `{"path":"users.users.root.openssh.authorizedKeys.keys","value":["ssh-ed25519 AAAA me"]}`

func TestServers(t *testing.T) {
	a, ctx, m := public(t, Limits{})
	s := &shop{}
	a.Clouds = []cloud.Provider{s}
	fails(t, a, ctx, "connect_cloud", `{"provider":"hetzner","token":"good"}`, Invalid, "hetzner or digitalocean")
	fails(t, a, ctx, "connect_cloud", `{"provider":"digitalocean"}`, Invalid, "https://shop.example")
	fails(t, a, ctx, "connect_cloud", `{"provider":"digitalocean","token":"bad"}`, Failed, "refuses the token")
	fails(t, a, ctx, "list_server_sizes", `{"provider":"digitalocean"}`, Rejected, "not connected")
	call[*Cloud](t, a, ctx, "connect_cloud", `{"provider":"digitalocean","token":" good\n"}`)
	if l := call[*CloudList](t, a, ctx, "list_clouds", `{}`); len(l.Clouds) != 1 || !l.Clouds[0].Connected {
		t.Errorf("%+v", l)
	}
	if l := call[*SizeList](t, a, ctx, "list_server_sizes", `{"provider":"digitalocean","system":"x86_64-linux"}`); len(l.Sizes) != 1 || l.Sizes[0].ID != "small" {
		t.Errorf("%+v", l)
	}

	call[*FlakeView](t, a, ctx, "create_flake", `{"name":"y","units":[
		{"kind":"nixos","name":"locked"},{"kind":"nixos","name":"two","disk":{"devices":["/dev/sda","/dev/sdb"],"filesystem":"btrfs","mirror":true}},
		{"kind":"nixos","name":"secret","disk":{"devices":["/dev/sda"],"encrypt":true}},
		{"kind":"nixos","name":"arm","system":"aarch64-linux","options":[`+login1+`]},
		{"kind":"nixos","name":"web","options":[`+login1+`]}]}`)
	try := func(unit, more string) string {
		return `{"flake":"y","unit":"` + unit + `","provider":"digitalocean"` + more + `}`
	}
	fails(t, a, ctx, "create_server", try("locked", ""), Rejected, "nobody could log in")
	fails(t, a, ctx, "create_server", try("two", ""), Rejected, "2 disks")
	fails(t, a, ctx, "create_server", try("secret", ""), Rejected, "encrypted")
	fails(t, a, ctx, "create_server", try("web", `,"size":"huge"`), Invalid, `does not offer the size "huge"`)
	fails(t, a, ctx, "create_server", try("web", `,"size":"tiny"`), Invalid, "too little memory")
	fails(t, a, ctx, "create_server", try("web", `,"size":"arm"`), Invalid, "aarch64-linux")
	fails(t, a, ctx, "create_server", try("web", `,"location":"z"`), Invalid, `in "z"`)
	// Nothing happens before the price was confirmed.
	fails(t, a, ctx, "create_server", try("web", ""), Invalid, "small at The shop in y, with 2 cores, 4 GiB of memory and 40 GB of disk, for about €4.00 a month")
	fails(t, a, ctx, "create_server", try("web", `,"confirm":"yes"`), Invalid, `Repeat "small"`)
	fails(t, a, ctx, "create_server", try("arm", ""), Invalid, "arm at The shop")
	if u := must(a.Find(ctx, "y")).Doc.Units[4]; u.Disk != nil || len(u.Options) != 1 {
		t.Errorf("the flake was changed without a confirmation: %+v", u)
	}
	// The flake is adapted, and a mistake in it costs nothing.
	j := finish(t, a, ctx, call[*JobView](t, a, ctx, "create_server", try("web", `,"confirm":"small"`)), store.Failed)
	if p := problemOf(t, j); !strings.Contains(p.Message, "no machines today") || m.asked != 1 || len(s.created) != 0 {
		t.Errorf("%+v %+v", p, s)
	}
	u := must(a.Find(ctx, "y")).Doc.Units[4]
	if u.Disk == nil || u.Disk.Firmware != "hybrid" || !u.DetectHardware || !u.Enabled("services.openssh.enable") || u.Option("networking.useDHCP") == nil || !u.Enabled("services.cloud-init.network.enable") {
		t.Errorf("%+v", u)
	}
	if c := cloudChanges(u, s.About()); len(c) != 0 {
		t.Errorf("it is changed again: %+v", c)
	}
	if l := call[*ServerList](t, a, ctx, "list_servers", `{}`); len(l.Servers) != 0 {
		t.Errorf("%+v", l)
	}
}

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

// TestRental sets up servers that never answer. None of them may stay.
func TestRental(t *testing.T) {
	a, ctx, _ := public(t, Limits{})
	s := &shop{}
	a.Clouds = []cloud.Provider{s}
	call[*Cloud](t, a, ctx, "connect_cloud", `{"provider":"digitalocean","token":"good"}`)
	call[*FlakeView](t, a, ctx, "create_flake", `{"name":"y","units":[{"kind":"nixos","name":"web","disk":{"devices":["/dev/sda"]},"options":[`+login1+`]}]}`)
	f := must(a.Find(ctx, "y"))
	rent := func(name string) *JobView {
		t.Helper()
		line := must(a.pipeline(ctx, f, LevelEval, nil))
		x := store.Server{UserID: ActorFrom(ctx).User.ID, FlakeID: f.ID, Name: name, Unit: "nixos/web", Provider: "digitalocean", Size: "small", Location: "y", Price: "€4", State: "creating"}
		j := must(a.start(ctx, jobs.Spec{Flake: f.ID, Kind: "deploy", Title: "Rent", Steps: []store.Step{{ID: "rent"}, {ID: "install"}, {ID: "confirm"}}}, func(ctx context.Context, r *jobs.Run) (any, error) {
			return (&rental{a: a, p: s, token: "good", line: line, server: x}).install(ctx, r)
		}))
		return finish(t, a, ctx, j, store.Failed)
	}
	if p := problemOf(t, rent("web-1")); !strings.Contains(p.Message, "disappeared") {
		t.Errorf("%+v", p)
	}
	if c := s.created[0]; c.Tag != "web-1" || !strings.Contains(c.Script, "ssh-ed25519 ") || !slices.Equal(s.deleted, []string{"77"}) {
		t.Errorf("%+v %v", c, s.deleted)
	}
	// The provider may have created it although its answer got lost.
	s.refuse, s.deleted = true, nil
	if p := problemOf(t, rent("web-2")); !strings.Contains(p.Message, "the answer got lost") || !slices.Equal(s.deleted, []string{"77"}) {
		t.Errorf("%+v %v", p, s.deleted)
	}
	if l := call[*ServerList](t, a, ctx, "list_servers", `{}`); len(l.Servers) != 0 {
		t.Errorf("%+v", l)
	}

	// Only the owner can delete a server.
	must(a.Store.AddServer(ctx, store.Server{UserID: ActorFrom(ctx).User.ID, FlakeID: f.ID, Name: "web-3", Unit: "nixos/web", Provider: "digitalocean", State: "ready"}))
	admin := WithActor(ctx, must(a.LocalActor(ctx)))
	fails(t, a, admin, "delete_server", `{"name":"web-3"}`, NotFound, "no server web-3")
	s.stuck, s.there, s.deleted = true, []cloud.Server{{ID: "78", Name: "web-3"}}, nil
	fails(t, a, ctx, "delete_server", `{"name":"web-3"}`, Failed, "try it later")
	if d := call[Done](t, a, ctx, "disconnect_cloud", `{"provider":"digitalocean"}`); !strings.Contains(d.Done, "keep running and cost money") {
		t.Error(d.Done)
	}
	fails(t, a, ctx, "delete_server", `{"name":"web-3"}`, Rejected, "not connected")
	call[*Cloud](t, a, ctx, "connect_cloud", `{"provider":"digitalocean","token":"good"}`)
	s.stuck = false
	call[Done](t, a, ctx, "delete_server", `{"name":"web-3"}`)
	if l := call[*ServerList](t, a, ctx, "list_servers", `{}`); len(l.Servers) != 0 || !slices.Equal(s.deleted, []string{"78"}) {
		t.Errorf("%+v %v", l, s.deleted)
	}
}

// TestBuildOnMachine checks and builds in a virtual machine, see
// NIXPLORE_BUILD_SOCKET in AGENTS.md.
func TestBuildOnMachine(t *testing.T) {
	socket := os.Getenv("NIXPLORE_BUILD_SOCKET")
	if socket == "" {
		t.Skip("NIXPLORE_BUILD_SOCKET is not set")
	}
	a, ctx, _ := public(t, Limits{Minutes: 60, StorageMiB: 100})
	a.Builds = &runner.VM{Socket: socket, Program: os.Getenv("NIXPLORE_BIN")}
	call[*FlakeView](t, a, ctx, "create_flake", `{"name":"mine","units":[{"kind":"devshell","name":"default","packages":["hello"]}]}`)
	j := finish(t, a, ctx, call[*JobView](t, a, ctx, "create_release", `{"flake":"mine","until":"build"}`), store.Succeeded)
	t.Log(steps(j), logText(j.Log))
	files := call[*FilesResult](t, a, ctx, "get_files", `{"flake":"mine","release":"v1","path":"flake.lock"}`)
	if len(files.Files) != 1 {
		t.Errorf("no lock file in %+v", files)
	}
	if u := call[*Usage](t, a, ctx, "get_usage", `{}`); u.Used <= 0 || u.On != "a new virtual machine" {
		t.Errorf("%+v", u)
	}
}
