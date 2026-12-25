package app

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"nixplore/internal/store"
)

// TestArchives makes sure that machines which run the code of other people get
// nothing from the website but archives of flakes.
func TestArchives(t *testing.T) {
	a, ctx := open(t, false)
	var got *http.Request
	a.Web = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { got = r; io.WriteString(w, "archive") })
	ask := func(method, path string) int {
		got = nil
		r := httptest.NewRequest(method, path, nil)
		r.RemoteAddr = "127.0.0.1:5"
		for _, h := range []string{"Cookie", "Authorization", "X-Forwarded-For", "X-Forwarded-Proto"} {
			r.Header.Set(h, "x")
		}
		w := httptest.NewRecorder()
		a.archives().ServeHTTP(w, r)
		return w.Code
	}
	for _, path := range []string{"/kim/tools/archive/main.tar.gz", "/s/secret/archive/v3.tar.gz"} {
		if code := ask("GET", path+"?x=1"); code != 200 || got == nil {
			t.Errorf("%s: %d", path, code)
		} else if got.URL.String() != path || got.Host != "nix.example.org" || got.RemoteAddr != "build-machine" || len(got.Header) != 1 || got.Header.Get("X-Forwarded-Proto") != "https" {
			t.Errorf("%s: %+v", path, got)
		}
	}
	for _, x := range [][2]string{{"POST", "/kim/tools/archive/main.tar.gz"}, {"GET", "/"}, {"GET", "/settings"}, {"GET", "/api/v1/list_users"}, {"GET", "/kim/tools/archive/../../../settings"},
		{"GET", "/kim/tools/archive/a/b.tar.gz"}, {"GET", "/kim/tools/results/x/y"}, {"GET", "/kim/tools/archive/main.zip"}} {
		if code := ask(x[0], x[1]); code != 403 || got != nil {
			t.Errorf("%s: %d", x, code)
		}
	}

	// Only flakes that use others of this server need it.
	call[*FlakeView](t, a, ctx, "create_flake", `{"name":"x","units":[{"kind":"devshell","name":"default"}]}`)
	needs := func() bool {
		f, err := a.own(ctx, "x")
		if err != nil {
			t.Fatal(err)
		}
		return (&pipeline{a: a, f: &store.Flake{Doc: f.Doc}}).needsWebsite()
	}
	call[*EditResult](t, a, ctx, "edit_flake", `{"flake":"x","changes":[{"do":"add_input","name":"other","url":"https://nix.example.org.evil.example/kim/tools/archive/main.tar.gz"}]}`)
	if needs() {
		t.Error("another server")
	}
	call[*EditResult](t, a, ctx, "edit_flake", `{"flake":"x","changes":[{"do":"add_input","name":"tools","url":"https://nix.example.org/kim/tools/archive/main.tar.gz"}]}`)
	if !needs() {
		t.Error("a flake of this server")
	}
}
