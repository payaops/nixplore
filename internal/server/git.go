package server

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"nixplore/internal/app"
	"nixplore/internal/repo"
	"nixplore/internal/store"
)

func (s *Server) gitRoutes(m *http.ServeMux) {
	m.HandleFunc("GET /{owner}/{flake}/info/refs", func(w http.ResponseWriter, r *http.Request) {
		if g, _, ok := s.repo(w, r); ok {
			g.ServeInfo(w, r)
		}
	})
	m.HandleFunc("POST /{owner}/{flake}/git-upload-pack", func(w http.ResponseWriter, r *http.Request) {
		if g, _, ok := s.repo(w, r); ok {
			g.ServePack(w, r)
		}
	})
	m.HandleFunc("POST /{owner}/{flake}/git-receive-pack", func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "nixplore repositories are read-only, change the flake in nixplore instead", http.StatusForbidden)
	})
	m.HandleFunc("GET /{owner}/{flake}/archive/{file}", s.archive)
	m.HandleFunc("GET /{owner}/{flake}/results/{link}/{path...}", s.result)
	m.HandleFunc("GET /{owner}/{flake}/install/{kind}/{name}", s.publicScript)
}

func ref(r *http.Request) string {
	return r.PathValue("owner") + "/" + strings.TrimSuffix(r.PathValue("flake"), ".git")
}

// shared finds a flake for a program such as git or Nix. When the flake may
// be private, it asks for a token.
func (s *Server) shared(w http.ResponseWriter, r *http.Request) (*store.Flake, bool) {
	f, err := s.app.Find(r.Context(), ref(r))
	if err == nil {
		return f, true
	}
	if app.Describe(err).Code == app.NotFound && app.ActorFrom(r.Context()).User == nil && r.PathValue("owner") != "s" {
		w.Header().Set("WWW-Authenticate", `Basic realm="nixplore: user name and access token"`)
		http.Error(w, "there is no public flake "+ref(r)+"; a private one needs your name and an access token, for Nix in its netrc file. Create a token at "+s.base(r)+"/settings#tokens, the next page says how to use it", http.StatusUnauthorized)
		return nil, false
	}
	s.fail(w, r, err)
	return nil, false
}

func (s *Server) repo(w http.ResponseWriter, r *http.Request) (*repo.Repo, *store.Flake, bool) {
	f, ok := s.shared(w, r)
	if !ok {
		return nil, nil, false
	}
	if f.Releases == 0 {
		http.Error(w, f.Ref()+" has no releases yet; the address works after its owner has created the first one", http.StatusNotFound)
		return nil, nil, false
	}
	g, err := s.app.Repo(r.Context(), f)
	if err != nil {
		s.fail(w, r, err)
		return nil, nil, false
	}
	return g, f, true
}

// archive serves a release as a file, which Nix also accepts as a flake.
func (s *Server) archive(w http.ResponseWriter, r *http.Request) {
	file := r.PathValue("file")
	format, version := "", ""
	for f := range repo.Formats {
		if v, ok := strings.CutSuffix(file, "."+f); ok {
			format, version = f, v
		}
	}
	if format == "" {
		http.Error(w, "archives are available as .tar.gz and .zip", http.StatusNotFound)
		return
	}
	g, f, ok := s.repo(w, r)
	if !ok {
		return
	}
	if version == "latest" {
		version = "main"
	}
	commit, err := g.Resolve(r.Context(), version)
	if errors.Is(err, repo.ErrNoCommit) {
		http.Error(w, fmt.Sprintf("%s has no version %s", f.Ref(), version), http.StatusNotFound)
		return
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	h := w.Header()
	h.Set("Content-Type", repo.Formats[format])
	h.Set("ETag", `"`+commit+"."+format+`"`)
	// Nix writes this address into the lock file.
	h.Set("Link", fmt.Sprintf(`<%s/%s/archive/%s.%s>; rel="immutable"`, s.base(r), ref(r), commit, format))
	if version == commit {
		h.Set("Cache-Control", "private, max-age=31536000, immutable")
	} else {
		h.Set("Cache-Control", "no-cache")
	}
	name := f.Doc.Name + "-" + version
	h.Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s.%s"`, name, format))
	if r.Header.Get("If-None-Match") == h.Get("ETag") {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	if r.Method == http.MethodHead {
		return
	}
	if err := g.Archive(r.Context(), w, commit, format, f.Doc.Name); err != nil {
		s.log.Warn("an archive could not be sent", "flake", f.Ref(), "error", err)
		panic(http.ErrAbortHandler) // so that nobody mistakes it for a complete file
	}
}

// result serves files that were built, such as images. They belong to the
// owner of the flake only, because they can come from an unreleased state.
func (s *Server) result(w http.ResponseWriter, r *http.Request) {
	f, ok := s.shared(w, r)
	if !ok {
		return
	}
	who := app.ActorFrom(r.Context())
	if who.User == nil || who.User.ID != f.OwnerID {
		s.fail(w, r, &app.Problem{Code: app.Forbidden, Message: "only the owner of a flake can download what was built from it"})
		return
	}
	path, err := s.app.ResultFile(f, r.PathValue("link"), r.PathValue("path"))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	file, err := os.Open(path)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	defer file.Close()
	st, err := file.Stat()
	if err != nil || !st.Mode().IsRegular() {
		s.fail(w, r, &app.Problem{Code: app.NotFound, Message: "there is no such file"})
		return
	}
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", filepath.Base(r.PathValue("path"))))
	w.Header().Set("Content-Type", "application/octet-stream")
	http.ServeContent(w, r, "", st.ModTime(), file)
}

// publicScript installs a unit of a published flake.
func (s *Server) publicScript(w http.ResponseWriter, r *http.Request) {
	f, ok := s.shared(w, r)
	if !ok {
		return
	}
	text, err := s.app.InstallScript(r.Context(), f, r.PathValue("kind")+"/"+r.PathValue("name"))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	script(w, text)
}

func script(w http.ResponseWriter, text string) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	io.WriteString(w, text)
}

// netrc is what a person runs once, so that Nix can download private flakes.
func netrc(base, user, token string) string {
	host := base
	if u, err := url.Parse(base); err == nil {
		host = u.Hostname()
	}
	return "mkdir -p ~/.config/nix\n" +
		"touch ~/.config/nix/netrc && chmod 600 ~/.config/nix/netrc\n" +
		"echo 'machine " + host + " login " + user + " password " + token + "' >> ~/.config/nix/netrc\n" +
		`echo "netrc-file = $HOME/.config/nix/netrc" >> ~/.config/nix/nix.conf`
}
