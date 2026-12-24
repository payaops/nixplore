package cloud

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// api answers with fixed texts and remembers what it was asked.
type api struct {
	answers map[string]string // "GET /path?query"
	asked   []string
	body    map[string]any
}

func (x *api) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	call := r.Method + " " + r.URL.RequestURI()
	x.asked = append(x.asked, call)
	if r.Header.Get("Authorization") != "Bearer good" {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	if data, _ := io.ReadAll(r.Body); len(data) > 0 {
		x.body = nil
		json.Unmarshal(data, &x.body)
	}
	text, ok := x.answers[call]
	if !ok {
		w.WriteHeader(http.StatusNotFound)
		text = `{"error":{"code":"not_found","message":"no such thing"},"id":"not_found","message":"no such thing"}`
	}
	if strings.HasPrefix(text, "!") {
		w.WriteHeader(http.StatusUnprocessableEntity)
		text = text[1:]
	}
	io.WriteString(w, text)
}

func serve(t *testing.T, answers map[string]string) (*api, string) {
	x := &api{answers: answers}
	s := httptest.NewServer(x)
	t.Cleanup(s.Close)
	return x, s.URL
}

func TestHetzner(t *testing.T) {
	ctx := context.Background()
	x, base := serve(t, map[string]string{
		"GET /pricing":   `{"pricing":{"currency":"EUR","primary_ips":[{"type":"ipv6","prices":[{"location":"fsn1","price_monthly":{"gross":"9"},"price_hourly":{"gross":"9"}}]},{"type":"ipv4","prices":[{"location":"fsn1","price_monthly":{"gross":"0.60"},"price_hourly":{"gross":"0.001"}}]}]}}`,
		"GET /locations": `{"locations":[{"name":"fsn1","city":"Falkenstein"},{"name":"hel1","city":"Helsinki"}]}`,
		"GET /server_types?per_page=50&page=1": `{"server_types":[
			{"name":"big","cores":8,"memory":16.0,"disk":160,"architecture":"x86","cpu_type":"dedicated","prices":[{"location":"fsn1","price_monthly":{"gross":"20.00"},"price_hourly":{"gross":"0.03"}}],"locations":[{"name":"fsn1","available":true,"deprecation":null}]},
			{"name":"gone","cores":1,"memory":2,"disk":20,"architecture":"x86","cpu_type":"shared","prices":[{"location":"fsn1","price_monthly":{"gross":"1.00"},"price_hourly":{"gross":"0.01"}}],"locations":[{"name":"fsn1","available":true,"deprecation":{"unavailable_after":"2020-01-01T00:00:00Z"}}]}],
			"meta":{"pagination":{"next_page":2}}}`,
		"GET /server_types?per_page=50&page=2": `{"server_types":[
			{"name":"small","cores":2,"memory":4.0,"disk":40,"architecture":"arm","cpu_type":"shared","prices":[{"location":"fsn1","price_monthly":{"gross":"4.00"},"price_hourly":{"gross":"0.005"}},{"location":"hel1","price_monthly":{"gross":"3.00"},"price_hourly":{"gross":"0.004"}}],"locations":[{"name":"fsn1","available":true,"deprecation":null},{"name":"hel1","available":false,"deprecation":null}]}],
			"meta":{"pagination":{"next_page":null}}}`,
		"POST /servers":      `{"server":{"id":42,"name":"a","status":"initializing","created":"2026-01-02T03:04:05+00:00","public_net":{"ipv4":{"ip":"192.0.2.7"}}}}`,
		"GET /servers/42":    `{"server":{"id":42,"name":"a","status":"running","created":"2026-01-02T03:04:05+00:00","public_net":{"ipv4":null}}}`,
		"DELETE /servers/42": `{"action":{}}`,
		"GET /servers?label_selector=nixplore%3Dbuild-x&page=1&per_page=50": `{"servers":[{"id":42,"name":"a","status":"off","created":"2026-01-02T03:04:05+00:00","public_net":{"ipv4":{"ip":"192.0.2.7"}}}],"meta":{"pagination":{"next_page":null}}}`,
	})
	h := &hetzner{rest{base: base, title: "Hetzner"}}
	l, err := h.Sizes(ctx, "good")
	if err != nil || len(l) != 2 || l[0].ID != "small" || l[1].ID != "big" {
		t.Fatalf("%+v %v", l, err)
	}
	if s := l[0]; s.System != "aarch64-linux" || s.MemoryMiB != 4096 || len(s.Offers) != 1 || s.Offers[0].City != "Falkenstein" || s.Offers[0].Price() != "€4.60 a month" {
		t.Errorf("%+v", s)
	}
	s, err := h.Create(ctx, "good", Request{Name: "a", Size: "small", Location: "fsn1", Script: "#!/bin/sh", Tag: "build-x"})
	if err != nil || s.ID != "42" || s.IP != "192.0.2.7" || s.Running {
		t.Errorf("%+v %v", s, err)
	}
	if x.body["server_type"] != "small" || x.body["location"] != "fsn1" || x.body["user_data"] != "#!/bin/sh" || x.body["labels"].(map[string]any)["nixplore"] != "build-x" {
		t.Errorf("%+v", x.body)
	}
	if s, err := h.Server(ctx, "good", "42"); err != nil || !s.Running || s.IP != "" {
		t.Errorf("%+v %v", s, err)
	}
	if l, err := h.List(ctx, "good", "build-x"); err != nil || len(l) != 1 || l[0].Name != "a" {
		t.Errorf("%+v %v", l, err)
	}
	if err := errors.Join(h.Delete(ctx, "good", "42"), h.Delete(ctx, "good", "43")); err != nil {
		t.Error(err)
	}
	if _, err := h.Server(ctx, "good", "43"); !errors.Is(err, ErrNotFound) {
		t.Error(err)
	}
	if _, err := h.Sizes(ctx, "bad"); !errors.Is(err, ErrLogin) {
		t.Error(err)
	}
	x.answers["POST /servers"] = `!{"error":{"code":"resource_limit_exceeded","message":"server limit exceeded"}}`
	if _, err := h.Create(ctx, "good", Request{}); err == nil || !strings.Contains(err.Error(), "server limit exceeded") {
		t.Error(err)
	}
}

func TestDigitalOcean(t *testing.T) {
	ctx := context.Background()
	droplet := `{"id":7,"name":"a","status":"active","created_at":"2026-01-02T03:04:05Z","networks":{"v4":[{"ip_address":"10.0.0.2","type":"private"},{"ip_address":"192.0.2.8","type":"public"}]}}`
	x, base := serve(t, map[string]string{
		"GET /regions?per_page=200&page=1": `{"regions":[{"slug":"fra1","name":"Frankfurt 1","available":true},{"slug":"nyc2","name":"New York 2","available":false}],"links":{}}`,
		"GET /sizes?per_page=200&page=1":   `{"sizes":[{"slug":"c-4","memory":8192,"vcpus":4,"disk":50,"price_monthly":84.0,"price_hourly":0.125,"regions":["fra1","nyc2"],"available":true}],"links":{"pages":{"next":"https://x"}}}`,
		"GET /sizes?per_page=200&page=2":   `{"sizes":[{"slug":"s-1vcpu-2gb","memory":2048,"vcpus":1,"disk":50,"price_monthly":12.0,"price_hourly":0.01786,"regions":["fra1"],"available":true},{"slug":"gpu","memory":2048,"vcpus":1,"disk":50,"price_monthly":1.0,"price_hourly":0.01,"regions":["fra1"],"available":true,"gpu_info":{"count":1}},{"slug":"s-old","memory":2048,"vcpus":1,"disk":50,"price_monthly":1.0,"price_hourly":0.01,"regions":["fra1"],"available":false}],"links":{}}`,
		"POST /droplets":                   `{"droplet":` + strings.Replace(droplet, `{"v4":[{"ip_address":"10.0.0.2","type":"private"},{"ip_address":"192.0.2.8","type":"public"}]}`, `{}`, 1) + `}`,
		"GET /droplets/7":                  `{"droplet":` + droplet + `}`,
		"DELETE /droplets/7":               ``,
		"GET /droplets?page=1&per_page=200&tag_name=nixplore%3Abuild-x": `{"droplets":[` + droplet + `],"links":{}}`,
	})
	d := &digitalOcean{rest{base: base, title: "DigitalOcean"}}
	l, err := d.Sizes(ctx, "good")
	if err != nil || len(l) != 2 || l[0].ID != "s-1vcpu-2gb" || l[0].Dedicated || !l[1].Dedicated || len(l[1].Offers) != 1 || l[0].Offers[0].Price() != "$12.00 a month" {
		t.Fatalf("%+v %v", l, err)
	}
	s, err := d.Create(ctx, "good", Request{Name: "a", Size: "c-4", Location: "fra1", Script: "#!/bin/sh", Tag: "build-x"})
	if err != nil || s.ID != "7" || s.IP != "" || x.body["region"] != "fra1" || x.body["tags"].([]any)[0] != "nixplore:build-x" {
		t.Errorf("%+v %v %+v", s, err, x.body)
	}
	if s, err := d.Server(ctx, "good", "7"); err != nil || s.IP != "192.0.2.8" || !s.Running {
		t.Errorf("%+v %v", s, err)
	}
	if l, err := d.List(ctx, "good", "build-x"); err != nil || len(l) != 1 {
		t.Errorf("%+v %v", l, err)
	}
	if err := errors.Join(d.Delete(ctx, "good", "7"), d.Delete(ctx, "good", "8")); err != nil {
		t.Error(err)
	}
	if _, err := d.Sizes(ctx, "bad"); !errors.Is(err, ErrLogin) {
		t.Error(err)
	}
}

func TestScript(t *testing.T) {
	s := Script("-----BEGIN KEY-----\nabc\n-----END KEY-----\n", "ssh-ed25519 AAAA nixplore", "ssh-ed25519 BBBB me")
	for _, want := range []string{"#!/bin/sh", "abc", "AAAA", "BBBB"} {
		if !strings.Contains(s, want) {
			t.Errorf("%q is missing in\n%s", want, s)
		}
	}
}
