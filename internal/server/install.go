package server

import (
	"io"
	"net/http"

	"nixplore/internal/app"
	"nixplore/internal/deploy"
)

func (s *Server) installRoutes(m *http.ServeMux) {
	m.HandleFunc("GET /install.sh", func(w http.ResponseWriter, r *http.Request) { script(w, deploy.Script(deploy.Settings{})) })
	machine := func(do func(w http.ResponseWriter, r *http.Request, x *app.Machine)) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if s.logins.blocked("link " + client(r)) {
				http.Error(w, "too many attempts, try again in ten minutes", http.StatusTooManyRequests)
				return
			}
			x, err := s.app.Machine(r.Context(), r.PathValue("code"))
			if err != nil {
				s.logins.failed("link " + client(r))
				s.fail(w, r, err)
				return
			}
			do(w, r, x)
		}
	}
	m.HandleFunc("GET /i/{code}", machine(func(w http.ResponseWriter, r *http.Request, x *app.Machine) { script(w, x.Script()) }))
	m.HandleFunc("GET /i/{code}/flake.tar.gz", machine(func(w http.ResponseWriter, r *http.Request, x *app.Machine) {
		w.Header().Set("Content-Type", "application/gzip")
		w.Header().Set("Cache-Control", "no-store")
		if r.Method == http.MethodHead {
			return
		}
		if err := x.WriteArchive(r.Context(), w); err != nil {
			s.log.Warn("the files of an install link could not be sent", "error", err)
			panic(http.ErrAbortHandler)
		}
	}))
	m.HandleFunc("POST /i/{code}/status", machine(func(w http.ResponseWriter, r *http.Request, x *app.Machine) {
		message, _ := io.ReadAll(io.LimitReader(r.Body, 4096))
		if err := x.Report(r.Context(), r.URL.Query().Get("state"), string(message), client(r)); err != nil {
			s.fail(w, r, err)
		}
	}))
	m.HandleFunc("POST /i/{code}/hardware", machine(func(w http.ResponseWriter, r *http.Request, x *app.Machine) {
		text, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		if err := x.Hardware(r.Context(), string(text), client(r)); err != nil {
			s.fail(w, r, err)
		}
	}))
	m.HandleFunc("POST /i/{code}/disks", machine(func(w http.ResponseWriter, r *http.Request, x *app.Machine) {
		text, _ := io.ReadAll(io.LimitReader(r.Body, 1<<14))
		if err := x.Disks(r.Context(), string(text), client(r)); err != nil {
			s.fail(w, r, err)
		}
	}))
}
