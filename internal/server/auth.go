package server

import (
	"crypto/subtle"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"nixplore/internal/app"
	"nixplore/internal/secret"
	"nixplore/internal/store"
)

const cookieName = "nixplore"

// Key is the secret that proves that somebody may read the data folder. It
// logs the person at this computer in, and creates the first account of a
// server.
func Key(a *app.App) (string, error) {
	path := filepath.Join(a.Dir, "key")
	for {
		data, err := os.ReadFile(path)
		if err == nil {
			k := strings.TrimSpace(string(data))
			if len(k) < 20 {
				return "", fmt.Errorf("%s should hold the key for the login but does not. Delete it, then a new one is made", path)
			}
			return k, nil
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return "", err
		}
		// Several programs may get here at the same time. The first one wins.
		if err := secret.WriteNew(path, secret.Token("")+"\n"); err != nil && !errors.Is(err, fs.ErrExist) {
			return "", err
		}
	}
}

// LoginURL is the address that logs the person at this computer in.
func LoginURL(a *app.App, base string) (string, error) {
	k, err := Key(a)
	if err != nil {
		return "", err
	}
	return strings.TrimRight(base, "/") + "/login?key=" + url.QueryEscape(k), nil
}

// actor works out who sends a request. Without credentials it is a visitor.
func (s *Server) actor(r *http.Request) (app.Actor, error) {
	visitor := app.Actor{URL: s.base(r)}
	credential, session := "", false
	if h := r.Header.Get("Authorization"); h != "" {
		scheme, rest, _ := strings.Cut(h, " ")
		switch strings.ToLower(scheme) {
		case "bearer":
			credential = strings.TrimSpace(rest)
		case "basic": // git, curl and Nix
			name, password, _ := r.BasicAuth()
			credential = password
			if password == "" {
				credential = name
			}
		}
		if !strings.HasPrefix(credential, app.TokenPrefix) {
			return visitor, &app.Problem{Code: app.Unauthorized, Message: "use an access token instead of a password; create one in the settings or with: nixplore token create NAME"}
		}
	} else if c, err := r.Cookie(cookieName); err == nil && c.Value != "" {
		credential, session = c.Value, true
	}
	if credential == "" {
		return visitor, nil
	}
	if session && strings.HasPrefix(credential, app.TokenPrefix) {
		return visitor, nil
	}
	a, err := s.app.Authenticate(r.Context(), credential)
	if err != nil {
		return visitor, err
	}
	a.URL = visitor.URL
	if !s.app.Accounts {
		// Without accounts everything belongs to the person at this computer.
		if session && !here(r) {
			return visitor, nil
		}
		a.Local = a.Scope == store.AdminScope && here(r)
	}
	return a, nil
}

func (s *Server) cookie(r *http.Request, value string, age int) *http.Cookie {
	return &http.Cookie{Name: cookieName, Value: value, Path: "/", MaxAge: age, HttpOnly: true, SameSite: http.SameSiteLaxMode,
		Secure: r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https"}
}

// checkKey compares the key of a login link.
func (s *Server) checkKey(r *http.Request, given string) error {
	key, err := Key(s.app)
	if err != nil {
		return err
	}
	if subtle.ConstantTimeCompare([]byte(given), []byte(key)) != 1 {
		p := &app.Problem{Code: app.Forbidden, Message: "this login link is not valid any more. Get a new one with: nixplore open"}
		if s.app.Accounts {
			p.Message = "this link is not valid any more. Log in with your account instead"
			// Until somebody can log in, only the person who sets the server up is here.
			if users, err := s.app.Store.Users(r.Context()); err == nil && !slices.ContainsFunc(users, canLogIn) {
				p.Message = "this link is not valid any more. Get a new one on the server with: nixplore open"
			}
		}
		return p
	}
	return nil
}

// canLogIn reports whether an account is an administrator with a password.
func canLogIn(u *store.User) bool { return u.IsAdmin() && u.Password != "" }

// enter starts a session.
func (s *Server) enter(w http.ResponseWriter, r *http.Request, u *store.User) error {
	token := secret.Token("")
	const month = 30 * 24 * time.Hour
	if err := s.app.Store.CreateSession(r.Context(), secret.Digest(token), u.ID, month); err != nil {
		return err
	}
	http.SetCookie(w, s.cookie(r, token, int(month.Seconds())))
	return nil
}

// next is where to go after the login. Only pages of this site are allowed.
func next(r *http.Request) string {
	to := r.FormValue("next")
	u, err := url.Parse(to)
	if err != nil || u.Scheme != "" || u.Host != "" || !strings.HasPrefix(to, "/") || strings.HasPrefix(to, "//") || strings.ContainsAny(to, "\\\n\r\t") {
		return "/"
	}
	return to
}

// limiter slows down attempts to guess passwords.
type limiter struct {
	mu    sync.Mutex
	fails map[string][]time.Time
	slots chan struct{} // checking a password is expensive on purpose
}

func newLimiter() *limiter {
	return &limiter{fails: map[string][]time.Time{}, slots: make(chan struct{}, 4)}
}

const (
	maxFails   = 10
	failWindow = 10 * time.Minute
)

func (l *limiter) blocked(keys ...string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.fails) > 10000 {
		clear(l.fails)
	}
	for _, k := range keys {
		var recent []time.Time
		for _, t := range l.fails[k] {
			if time.Since(t) < failWindow {
				recent = append(recent, t)
			}
		}
		if len(recent) == 0 {
			delete(l.fails, k)
		} else {
			l.fails[k] = recent
		}
		if len(recent) >= maxFails {
			return true
		}
	}
	return false
}

func (l *limiter) failed(keys ...string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, k := range keys {
		l.fails[k] = append(l.fails[k], time.Now())
	}
}

// login checks a password without giving away whether the account exists.
func (s *Server) login(r *http.Request, name, password string) (string, time.Duration, error) {
	keys := []string{"ip " + client(r), "name " + strings.ToLower(name)}
	if s.logins.blocked(keys...) {
		return "", 0, &app.Problem{Code: app.Forbidden, Message: "too many attempts, try again in ten minutes"}
	}
	select {
	case s.logins.slots <- struct{}{}:
		defer func() { <-s.logins.slots }()
	case <-r.Context().Done():
		return "", 0, r.Context().Err()
	}
	token, lifetime, err := s.app.Login(r.Context(), name, password)
	if err != nil {
		s.logins.failed(keys...)
	}
	return token, lifetime, err
}
