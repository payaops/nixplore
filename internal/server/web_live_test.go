package server

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
	"regexp"
	"strings"
	"testing"
	"time"

	"nixplore/internal/jobs"
	"nixplore/internal/store"
)

// value finds the value of an attribute of an element with an id.
func value(t *testing.T, body, id, name string) string {
	t.Helper()
	m := regexp.MustCompile(`<div id="` + id + `"[^>]* ` + name + `="([^"]*)"`).FindStringSubmatch(body)
	if m == nil {
		t.Fatalf("no %s of #%s in %.2000s", name, id, body)
	}
	return html.UnescapeString(m[1])
}

func TestLive(t *testing.T) {
	s := start(t, false)
	b := s.browser().key()
	edit := func(changes string) {
		t.Helper()
		if _, err := s.app.Call(s.ctx, "edit_flake", json.RawMessage(`{"flake":"web","changes":`+changes+`}`)); err != nil {
			t.Error(err)
		}
	}
	if _, err := s.app.Call(s.ctx, "create_flake", json.RawMessage(`{"name":"web","units":[{"kind":"devshell","name":"default"}]}`)); err != nil {
		t.Fatal(err)
	}
	list := b.get("/")
	at := regexp.MustCompile(`href="(/[a-z0-9-]+/web)"`).FindStringSubmatch(list.Body)[1]
	unit := at + "/devshell/default"
	for _, path := range []string{"/", "/jobs", "/jobs?flake=" + at[1:], at, at + "/checks", at + "/code", at + "/history", at + "/releases", at + "/settings", unit} {
		b.get(path).is(200).has(`id="live"`, `data-url="/ui/live?`)
	}
	s.browser().get("/").is(200).hasNot(`id="live"`)

	// An edit elsewhere answers the request that waits.
	p := b.get(unit)
	time.AfterFunc(100*time.Millisecond, func() {
		edit(`[{"do":"add_packages","unit":"devshell/default","names":["go"]}]`)
	})
	begin := time.Now()
	news := b.get(value(t, p.Body, "live", "data-url")).is(200).has(`data-changed="page"`, "changed elsewhere", "go", "data-redraw")
	if took := time.Since(begin); took > 5*time.Second {
		t.Errorf("it took %s", took)
	}

	// The page knows what it changed itself.
	seen := value(t, news.Body, "live", "data-seen")
	form := func(seen, name string) *page {
		return b.send("POST", unit, map[string][]string{"do": {"package-add"}, "name": {name}}, "HX-Request", "true", "X-Seen", seen)
	}
	p = form(seen, "htop").is(200).has(`hx-swap-oob="true" data-seen=`)
	if now := value(t, p.Body, "live", "data-seen"); now == seen {
		t.Error("the page would hear about its own change")
	}
	// It did not see a change right before its own.
	edit(`[{"do":"add_packages","unit":"devshell/default","names":["jq"]}]`)
	form(value(t, p.Body, "live", "data-seen"), "curl").is(200).hasNot(`id="live"`)

	p = b.get(at)
	edit(`[{"do":"patch_flake","patch":{"name":"site"}}]`)
	b.get(value(t, p.Body, "live", "data-url")).is(200).has(`data-changed="notice"`)
	b.get("/ui/live?flake=nope&seen=1.1").is(200).has(`data-changed="notice"`, "deleted or renamed").hasNot("data-url")
	s.browser().get("/ui/live?seen=1.1").hasNot(`id="live"`)
}

func TestLiveLog(t *testing.T) {
	s := start(t, false)
	b := s.browser().key()
	u, err := s.app.Store.Users(s.ctx)
	if err != nil {
		t.Fatal(err)
	}
	next := make(chan string)
	j, err := s.app.Jobs.Start(s.ctx, jobs.Spec{User: u[0].ID, Kind: "test", Title: "Test", Steps: []store.Step{{ID: "a", Title: "A"}}}, func(ctx context.Context, r *jobs.Run) (any, error) {
		return nil, r.Do(ctx, "a", func(log func(string)) (string, error) {
			for l := range next {
				log(l)
			}
			return "", nil
		})
	})
	if err != nil {
		t.Fatal(err)
	}
	next <- "first"
	next <- "second" // now the first line is in the log
	p := b.get(fmt.Sprintf("/jobs/%d", j.ID)).is(200).has("first", `hx-trigger="load, again"`)
	for i := range 3 {
		line := fmt.Sprintf("line %d", i)
		time.AfterFunc(50*time.Millisecond, func() { next <- line })
		begin := time.Now()
		for {
			p = b.part("GET", value(t, p.Body, "poll", "hx-get")).is(200).has(`id="job-state"`)
			if strings.Contains(p.Body, line) || time.Since(begin) > 5*time.Second {
				break
			}
		}
		if took := time.Since(begin); took > 3*time.Second {
			t.Errorf("%q took %s", line, took)
		}
		if strings.Contains(p.Body, "first") {
			t.Error("the log is sent again")
		}
	}
	time.AfterFunc(50*time.Millisecond, func() { close(next) })
	for range 9 {
		if p = b.part("GET", value(t, p.Body, "poll", "hx-get")).is(200); !strings.Contains(p.Body, `id="poll"`) {
			break
		}
	}
	p.has("first", "line 2").hasNot(`id="poll"`)
}
