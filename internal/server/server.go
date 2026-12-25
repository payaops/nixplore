// Package server is the web server of nixplore. It serves the pages, the REST
// API, the MCP endpoint, the git repositories and the install links.
package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"
	"time"

	"nixplore/internal/app"
	"nixplore/internal/store"
)

// Config says how to serve.
type Config struct {
	Listen string // address, such as 127.0.0.1:7474
	URL    string // public address; worked out from Listen when it is empty
	NoSync bool   // do not refresh the search index
	// Contact is who runs the website, for the privacy policy and the terms: an
	// email address, also with a name in front of it, or the address of a page.
	Contact string
	Log     *slog.Logger
	// Ready is called as soon as the server answers, with its address for this
	// computer and the one for others.
	Ready func(local, public string)
}

// Server answers requests.
type Server struct {
	app    *app.App
	log    *slog.Logger
	url    string // public address
	fixed  bool   // it was chosen, so it is used for all links
	origin *http.CrossOriginProtection
	logins *limiter
	pages  *pages
	drafts drafts
	flows  flows
	handle http.Handler

	contact *contact // nil when nobody is named
}

// New creates a server for an application.
func New(a *app.App, cfg Config) (*Server, error) {
	if cfg.Log == nil {
		cfg.Log = slog.New(slog.DiscardHandler)
	}
	p, err := loadPages()
	if err != nil {
		return nil, err
	}
	s := &Server{app: a, log: cfg.Log, url: strings.TrimRight(cfg.URL, "/"), origin: http.NewCrossOriginProtection(), logins: newLimiter(), pages: p}
	if s.url != "" {
		u, err := url.Parse(s.url)
		if err != nil || u.Host == "" || u.Scheme != "http" && u.Scheme != "https" || strings.Trim(u.Path, "/") != "" {
			return nil, fmt.Errorf("%q cannot be the address of the server, expected something like https://nix.example.org", cfg.URL)
		}
		if err := s.origin.AddTrustedOrigin(u.Scheme + "://" + u.Host); err != nil {
			return nil, err
		}
	}
	if s.contact, err = parseContact(cfg.Contact); err != nil {
		return nil, err
	}
	s.handle = s.routes()
	a.Web = s
	return s, nil
}

// routes builds the tree of handlers. Pages with a fixed name go first,
// everything else is the page of a flake.
func (s *Server) routes() http.Handler {
	top := http.NewServeMux()
	top.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) { fmt.Fprintln(w, "ok") })
	top.HandleFunc("GET /robots.txt", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "User-agent: *\nDisallow: /s/\nDisallow: /i/\nDisallow: /jobs\nDisallow: /settings\n")
	})
	s.apiRoutes(top)
	s.installRoutes(top)
	s.webRoutes(top)

	flakes := http.NewServeMux()
	s.gitRoutes(flakes)
	s.flakeRoutes(flakes)
	top.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		first, rest, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
		if rest == "" || app.Reserved[first] && first != "s" {
			s.fail(w, r, &app.Problem{Code: app.NotFound, Message: "this page does not exist"})
			return
		}
		flakes.ServeHTTP(w, r)
	})
	return top
}

type status struct {
	http.ResponseWriter
	code int
}

func (s *status) WriteHeader(code int) {
	if s.code == 0 {
		s.code = code
	}
	s.ResponseWriter.WriteHeader(code)
}

func (s *status) Write(b []byte) (int, error) {
	if s.code == 0 {
		s.code = http.StatusOK
	}
	return s.ResponseWriter.Write(b)
}

func (s *status) Unwrap() http.ResponseWriter { return s.ResponseWriter }

const policy = "default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self' data: https:; font-src 'self'; connect-src 'self'; " +
	"form-action 'self'; frame-ancestors 'none'; base-uri 'none'"

// ServeHTTP answers a request.
func (s *Server) ServeHTTP(rw http.ResponseWriter, r *http.Request) {
	begin := time.Now()
	w := &status{ResponseWriter: rw}
	defer func() {
		if p := recover(); p != nil {
			if p == http.ErrAbortHandler {
				panic(p)
			}
			s.log.Error("a request failed because of a bug", "path", redact(r.URL.Path), "error", p, "stack", string(debug.Stack()))
			if w.code == 0 {
				s.fail(w, r, &app.Problem{Code: app.Internal, Message: "something went wrong inside of nixplore; the log of the server has the details"})
			}
		}
		s.log.Debug("request", "method", r.Method, "path", redact(r.URL.Path), "status", w.code, "ms", time.Since(begin).Milliseconds(), "from", client(r))
	}()
	h := w.Header()
	h.Set("Content-Security-Policy", policy)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "same-origin")
	h.Set("Cross-Origin-Opener-Policy", "same-origin")
	if err := s.origin.Check(r); err != nil {
		s.fail(w, r, &app.Problem{Code: app.Forbidden, Message: "this request comes from another site"})
		return
	}
	a, err := s.actor(r)
	if err != nil {
		if strings.HasPrefix(r.URL.Path, "/api/") || r.URL.Path == "/mcp" || r.Header.Get("Authorization") != "" {
			s.fail(w, r, err)
			return
		}
		http.SetCookie(w, s.cookie(r, "", -1)) // an old session
	}
	s.handle.ServeHTTP(w, r.WithContext(app.WithActor(r.Context(), a)))
}

// redact removes secrets that are part of an address.
func redact(path string) string {
	for _, p := range []string{"/i/", "/s/"} {
		if rest, ok := strings.CutPrefix(path, p); ok {
			_, tail, _ := strings.Cut(rest, "/")
			return p + "***/" + tail
		}
	}
	return path
}

// client is the address a request comes from. A proxy on this computer says
// whom it works for.
func client(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	if f := r.Header.Values("X-Forwarded-For"); len(f) > 0 && isLoopback(host) {
		last := f[len(f)-1]
		last = strings.TrimSpace(last[strings.LastIndex(last, ",")+1:])
		if a, err := netip.ParseAddr(last); err == nil {
			return a.Unmap().String()
		}
		return "unknown"
	}
	return host
}

// here reports whether a request comes from this computer.
func here(r *http.Request) bool {
	from := client(r)
	if isLoopback(from) {
		return true
	}
	// It may use its own address on the network.
	to, ok := r.Context().Value(http.LocalAddrContextKey).(net.Addr)
	if !ok {
		return false
	}
	host, _, err := net.SplitHostPort(to.String())
	return err == nil && host == from
}

func isLoopback(host string) bool {
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return true
	}
	a, err := netip.ParseAddr(strings.Trim(host, "[]"))
	return err == nil && a.Unmap().IsLoopback()
}

// base is the address that links in answers start with: the one the request
// used, unless only this computer can use that one.
func (s *Server) base(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.Host)
	if err != nil {
		host = r.Host
	}
	if s.url != "" && (s.fixed || isLoopback(host)) || r.Host == "" {
		return s.url
	}
	return origin(r)
}

// origin is the address that a request used.
func origin(r *http.Request) string {
	scheme := "http"
	if r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https" {
		scheme = "https"
	}
	return scheme + "://" + r.Host
}

// reachable works out the address others use when the server listens on the
// network.
func reachable(address string) string {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return "http://" + address
	}
	if ip, err := netip.ParseAddr(host); err == nil && ip.IsUnspecified() {
		host = "localhost"
		// Nothing is sent, this only asks for the address of the default route.
		if c, err := net.Dial("udp", "192.0.2.1:9"); err == nil {
			host, _, _ = net.SplitHostPort(c.LocalAddr().String())
			c.Close()
		}
	} else if isLoopback(host) {
		host = "localhost"
	}
	return website(host, port)
}

// local is the address this computer uses.
func local(address string) string {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return "http://" + address
	}
	if ip, err := netip.ParseAddr(host); err == nil && (ip.IsUnspecified() || ip.IsLoopback()) {
		host = "localhost"
	}
	return website(host, port)
}

func website(host, port string) string {
	if port == "80" {
		return "http://" + host
	}
	return "http://" + net.JoinHostPort(host, port)
}

// Run serves until the context ends.
func Run(ctx context.Context, a *app.App, cfg Config) error {
	if cfg.Listen == "" {
		cfg.Listen = "127.0.0.1:7474"
	}
	l, err := net.Listen("tcp", cfg.Listen)
	if err != nil {
		return err
	}
	defer l.Close()
	fixed := cfg.URL != ""
	if !fixed {
		cfg.URL = reachable(l.Addr().String())
	}
	s, err := New(a, cfg)
	if err != nil {
		return err
	}
	s.fixed, a.URL, a.Local = fixed, s.url, local(l.Addr().String())
	if err := a.Recover(ctx); err != nil {
		return err
	}
	// The command line makes links with the first address and opens the second.
	os.WriteFile(filepath.Join(a.Dir, "url"), []byte(a.URL+"\n"+a.Local+"\n"), 0o600)
	if !cfg.NoSync {
		go s.maintain(ctx)
	}
	go s.tidy(ctx)
	web := &http.Server{Handler: s, ReadHeaderTimeout: 20 * time.Second, IdleTimeout: 2 * time.Minute, ErrorLog: slog.NewLogLogger(s.log.Handler(), slog.LevelDebug),
		BaseContext: func(net.Listener) context.Context { return ctx }}
	done := make(chan error, 1)
	go func() { done <- web.Serve(l) }()
	if cfg.Ready != nil {
		cfg.Ready(a.Local, a.URL)
	}
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
	}
	limited, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	web.Shutdown(limited)
	return nil
}

// tidy deletes old images, and machines that a build left behind when nixplore
// was stopped. Those cost money, so the first round is right at the start.
func (s *Server) tidy(ctx context.Context) {
	for {
		limited, cancel := context.WithTimeout(ctx, 4*time.Minute)
		if err := s.app.Maintain(limited); err != nil && ctx.Err() == nil {
			s.log.Warn("not everything that is left over could be deleted", "error", err)
		}
		cancel()
		select {
		case <-ctx.Done():
			return
		case <-time.After(5 * time.Minute):
		}
	}
}

// maintain keeps the search index fresh.
func (s *Server) maintain(ctx context.Context) {
	pause := 5 * time.Second
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(pause):
		}
		pause = time.Minute
		users, err := s.app.Store.Users(ctx)
		if err != nil || len(users) == 0 {
			continue // before the first account exists nobody can own the job
		}
		pause = time.Hour
		st, err := s.app.IndexStatus(ctx, struct{}{})
		if err != nil || !st.Stale {
			continue
		}
		for _, u := range users {
			if !u.IsAdmin() {
				continue
			}
			job, err := s.app.SyncIndex(app.WithActor(ctx, app.Actor{User: u, Scope: store.AdminScope}), app.SyncRequest{})
			if err == nil {
				var j *store.Job
				if j, err = s.app.Jobs.Wait(ctx, job.ID); err == nil && j.Status != store.Succeeded {
					err = errors.New(string(j.Error))
				}
			}
			if err != nil && ctx.Err() == nil {
				s.log.Warn("the search index could not be refreshed", "error", err)
				pause = 6 * time.Hour
			}
			break
		}
	}
}

// statusOf maps problems to HTTP.
func statusOf(p *app.Problem) int {
	switch p.Code {
	case app.Invalid:
		return http.StatusBadRequest
	case app.Unauthorized:
		return http.StatusUnauthorized
	case app.Forbidden:
		return http.StatusForbidden
	case app.NotFound:
		return http.StatusNotFound
	case app.Conflict:
		return http.StatusConflict
	case app.Rejected, app.Failed:
		return http.StatusUnprocessableEntity
	case app.Limited:
		return http.StatusTooManyRequests
	case app.Unavailable:
		return http.StatusServiceUnavailable
	}
	return http.StatusInternalServerError
}

// fail answers with a problem: as JSON for programs, as text for git and curl
// and as a page for browsers.
func (s *Server) fail(w http.ResponseWriter, r *http.Request, err error) {
	p := app.Describe(err)
	code := statusOf(p)
	switch {
	case strings.HasPrefix(r.URL.Path, "/api/"):
		writeJSON(w, code, map[string]any{"error": p})
	case strings.Contains(r.Header.Get("Accept"), "text/html") || r.Header.Get("HX-Request") != "":
		s.problemPage(w, r, p, code)
	default:
		http.Error(w, p.Message, code)
	}
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	e := json.NewEncoder(w)
	e.SetEscapeHTML(false)
	e.Encode(v)
}
