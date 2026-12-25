package server

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"nixplore/internal/app"
	"nixplore/internal/cloud"
	"nixplore/internal/jobs"
	"nixplore/internal/runner"
	"nixplore/internal/store"
)

// shop is a cloud provider with one size.
type shop struct{ cloud.Provider }

func (shop) About() cloud.About {
	return cloud.About{ID: cloud.Hetzner, Title: "The shop", TokenPage: "https://shop.example/tokens", TokenRights: "all rights"}
}
func (shop) Sizes(_ context.Context, token string) ([]cloud.Size, error) {
	if token != "good" {
		return nil, cloud.ErrLogin
	}
	return []cloud.Size{{ID: "cx1", Cores: 2, MemoryMiB: 4096, DiskGB: 40, System: "x86_64-linux", Offers: []cloud.Offer{{Location: "fsn1", City: "Falkenstein", Monthly: 4.5, Currency: "EUR"}}}}, nil
}
func (shop) List(context.Context, string, string) ([]cloud.Server, error) { return nil, nil }

// machines has none left.
type machines struct{}

func (machines) Title() string { return "a new test machine" }
func (machines) Start(context.Context, int64, func(string)) (*runner.Machine, error) {
	return nil, errors.New("no machine is left")
}
func (machines) Sweep(context.Context, func() []int64) error { return nil }

func TestCloudForms(t *testing.T) {
	s := start(t, true)
	s.app.Clouds, s.app.Builds, s.app.Limits = []cloud.Provider{shop{}}, machines{}, app.PublicLimits
	key, err := Key(s.app)
	if err != nil {
		t.Fatal(err)
	}
	boss := s.browser()
	boss.post("/setup", "key", key, "name", "ada", "password", "correct horse battery").is(200)
	boss.post("/settings/user", "name", "ben", "password", "another long password", "role", "builder").is(200)
	boss.post("/settings/user", "name", "eve", "password", "another long password", "role", "member").is(200)

	b := s.browser()
	b.post("/login", "name", "ben", "password", "another long password").is(200)
	b.get("/settings").is(200).has("Servers in the cloud", "https://shop.example/tokens", "0 of 120 minutes", "60 minutes at most", "Each job runs on a new test machine").hasNot("Builds run on")
	boss.get("/settings").is(200).has("Builds run on")
	b.post("/new", "name", "mine", "channel", "nixos-26.11").is(200)
	u, err := s.app.Store.User(s.ctx, "ben")
	if err != nil {
		t.Fatal(err)
	}
	ctx := app.WithActor(s.ctx, app.Actor{User: u, Scope: store.BuildScope})
	if _, err := s.app.Call(ctx, "create_flake", []byte(`{"name":"srv","units":[{"kind":"nixos","name":"web","options":[{"path":"users.users.root.openssh.authorizedKeys.keys","value":["ssh-ed25519 AAAA me"]}]},{"kind":"nixos","name":"locked"}]}`)); err != nil {
		t.Fatal(err)
	}
	at := "/ben/srv/deploy/nixos/web"
	b.get(at).is(200).has("A new server in your cloud account", "Connect your account at Hetzner Cloud or DigitalOcean").hasNot("On the server of nixplore")
	b.get("/ben/srv/deploy/nixos/locked").is(200).has("Nobody could log in to the server")
	b.post("/settings/cloud-connect", "provider", "hetzner", "token", "bad").is(422).has("refuses the token")
	b.post("/settings/cloud-connect", "provider", "hetzner", "token", "good").is(200).has("Connected The shop", "Disconnect")
	b.get(at).is(200).has("Show sizes and prices")
	b.part("POST", at+"/sizes", "provider", "hetzner").is(200).has("cx1 in Falkenstein: €4.50 a month", `value="cx1 fsn1"`, "Create the server")
	b.post(at+"/server", "provider", "hetzner").is(400).has("choose one first")
	b.post(at+"/server", "provider", "hetzner", "sizes_of", "hetzner", "size", "cx1 fsn1").is(400).has("for about €4.50 a month")
	p := b.post(at+"/server", "provider", "hetzner", "sizes_of", "hetzner", "size", "cx1 fsn1", "pay", "1").is(200)
	if !strings.HasPrefix(p.Path, "/jobs/") {
		t.Errorf("no job: %s", p.Path)
	}
	if _, err := s.app.Jobs.Wait(s.ctx, 1); err != nil {
		t.Fatal(err)
	}
	b.get(p.Path).is(200).has("No machine is left")

	x, err := s.app.Store.Flake(s.ctx, "ben", "srv")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.app.Store.AddServer(s.ctx, store.Server{UserID: u.ID, FlakeID: x.ID, Name: "web-1", Unit: "nixos/web", Provider: "hetzner", Size: "cx1", Location: "fsn1", Price: "€4.50 a month", State: "failed"}); err != nil {
		t.Fatal(err)
	}
	b.get("/settings").is(200).has("web-1", "may still exist and cost money")
	b.post("/settings/server-delete", "name", "web-1", "confirm", "web").is(400).has("Type web-1 to confirm")
	b.post("/settings/server-delete", "name", "web-1", "confirm", "web-1").is(200).has("Deleted web-1")
	b.post("/settings/cloud-disconnect", "provider", "hetzner").is(200).has("Disconnected The shop")

	// An administrator changes the minutes of one account.
	boss.get("/settings").is(200).has("Minutes of builds in 24 hours for ben").hasNot("minutes-used")
	boss.post("/settings/user-role", "name", "ben", "role", "builder", "minutes", "5").is(200)
	b.get("/settings").is(200).has("0 of 5 minutes")
	boss.post("/settings/user-role", "name", "ben", "role", "builder", "minutes", "").is(200)
	b.get("/settings").is(200).has("0 of 120 minutes")

	s.app.Limits.Waiting = 1
	hold := make(chan struct{})
	if _, err := s.app.Jobs.Start(s.ctx, jobs.Spec{User: u.ID, Kind: "test", Title: "Test"}, func(context.Context, *jobs.Run) (any, error) { <-hold; return nil, nil }); err != nil {
		t.Fatal(err)
	}
	b.post("/ben/srv/do/check", "until", "eval").is(429).has("1 of your jobs")

	// The page of a job says what it waits for.
	s.app.Limits.Waiting = 0
	wait := b.post("/ben/srv/do/check", "until", "vet").is(200).has("Waiting for another job of yours to finish", "you can close this page")
	b.part("GET", wait.Path+"/more?seen=old&steps=1").is(200).has("Waiting for another job of yours", `id="job-queue" hx-swap-oob="true"`)
	other := boss.post("/new", "name", "own", "channel", "nixos-26.11").is(200)
	boss.post(other.Path+"/do/check", "until", "vet").is(200)
	close(hold)
	if _, err := s.app.Jobs.Wait(s.ctx, 3); err != nil {
		t.Fatal(err)
	}
	b.get(wait.Path).is(200).hasNot("Waiting for", "you can close this page")

	// Images say when they are deleted.
	image, err := s.app.Store.CreateJob(s.ctx, store.Job{UserID: u.ID, FlakeID: x.ID, Kind: "image", Title: "Build web as an image"})
	if err != nil {
		t.Fatal(err)
	}
	image.Status, image.Result = store.Succeeded, []byte(`{"flake":"ben/srv","unit":"nixos/web","format":"iso","out":"/x","files":[{"path":"/x/web.iso","url":"https://nix.example.org/ben/srv/results/nixos-web-iso/web.iso","mib":700}]}`)
	image.Finished = time.Now()
	if err := s.app.Store.UpdateJob(s.ctx, image); err != nil {
		t.Fatal(err)
	}
	at = fmt.Sprintf("/jobs/%d", image.ID)
	b.get(at).is(200).has("The image was deleted", `href="/ben/srv/nixos/web#images"`).hasNot("web.iso")
	dir := filepath.Join(s.app.Dir, "results", fmt.Sprint(x.ID), "nixos-web-iso")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	b.get(at).is(200).has("The image is ready", "web.iso", "Download it before "+time.Now().Add(7*24*time.Hour).Format("Jan 2, 2006"))
	b.get("/ben/srv/nixos/web").is(200).has(`id="images"`, "for 7 days after it was built")
	b.get("/settings").is(200).has("<dt>Flakes</dt><dd>2 of 100</dd>")

	eve := s.browser()
	eve.post("/login", "name", "eve", "password", "another long password").is(200)
	eve.get("/settings").is(200).hasNot("Servers in the cloud", "minutes-used")
	eve.post("/settings/cloud-connect", "provider", "hetzner", "token", "good")
	eve.post("/settings/server-delete", "name", "web-1", "confirm", "web-1").is(403)
}
