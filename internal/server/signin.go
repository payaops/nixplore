package server

import (
	"context"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"nixplore/internal/app"
	"nixplore/internal/hosting"
	"nixplore/internal/secret"
)

// flow is a login at another website that has not come back yet. It stays on
// the server, so that nobody can change for whom it is.
type flow struct {
	service  hosting.ID
	user     int64 // who connects an account; 0 for a login
	verifier string
	redirect string
	next     string
	begin    time.Time
}

const (
	flowCookie   = "nixplore_flow" // ties a flow to the browser it started in
	flowLifetime = 15 * time.Minute
	maxFlows     = 10000
)

type flows struct {
	mu   sync.Mutex
	open map[string]flow
}

func (f *flows) add(x flow) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	for k, old := range f.open {
		if time.Since(old.begin) > flowLifetime {
			delete(f.open, k)
		}
	}
	if f.open == nil || len(f.open) >= maxFlows {
		f.open = map[string]flow{}
	}
	state := secret.Token("")
	f.open[state] = x
	return state
}

// take returns a flow once.
func (f *flows) take(state string) (flow, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	x, ok := f.open[state]
	delete(f.open, state)
	return x, ok && time.Since(x.begin) < flowLifetime
}

func (s *Server) signinRoutes(m *http.ServeMux) {
	s.on(m, "GET /login/{service}", s.loginWith)
	s.on(m, "GET /login/{service}/callback", s.callback)
	s.on(m, "GET /settings/connect/{service}", s.connectWith)
	s.on(m, "POST /login/email", s.mailForm)
	s.on(m, "GET /login/email", s.mailLink)
	s.on(m, "POST /login/email/confirm", s.mailConfirm)
}

// loginWith starts a login with another service.
func (s *Server) loginWith(w http.ResponseWriter, r *http.Request) error {
	id := hosting.ID(r.PathValue("service"))
	if !s.app.CanSignIn(id) {
		return &app.Problem{Code: app.NotFound, Message: "this page does not exist"}
	}
	return s.leaveFor(w, r, flow{service: id, next: next(r)})
}

// connectWith starts to connect an account for pushing.
func (s *Server) connectWith(w http.ResponseWriter, r *http.Request) error {
	if err := needUser(r); err != nil {
		return err
	}
	// It is a link and no form because the policy of the pages forbids forms
	// that end on another site. Other sites must not start it all the same.
	if from := r.Header.Get("Sec-Fetch-Site"); from != "" && from != "same-origin" && from != "none" {
		return &app.Problem{Code: app.Forbidden, Message: "this request comes from another site"}
	}
	x := flow{service: hosting.ID(r.PathValue("service")), user: app.ActorFrom(r.Context()).User.ID, next: "/settings#connections"}
	if r.FormValue("next") != "" {
		x.next = next(r)
	}
	return s.leaveFor(w, r, x)
}

// leaveFor sends the browser to another website to log in there.
func (s *Server) leaveFor(w http.ResponseWriter, r *http.Request, x flow) error {
	c, ok := s.app.Clients[x.service]
	for _, h := range s.app.Hosting {
		if !ok || h.ID != x.service {
			continue
		}
		// The website has to come back to the address that the browser uses,
		// because that one has the cookies. It only accepts registered ones.
		base := s.url
		if !s.fixed {
			base = origin(r)
		}
		x.redirect, x.verifier, x.begin = base+"/login/"+string(x.service)+"/callback", secret.Token(""), time.Now()
		state := s.flows.add(x)
		k := s.cookie(r, state, int(flowLifetime.Seconds()))
		k.Name, k.Path = flowCookie, "/login"
		http.SetCookie(w, k)
		w.Header().Set("Cache-Control", "no-store")
		http.Redirect(w, r, h.AuthorizeURL(c, x.redirect, state, x.verifier, x.user != 0), http.StatusSeeOther)
		return nil
	}
	return &app.Problem{Code: app.NotFound, Message: "the administrator of this server has not set up this login"}
}

var errorCode = regexp.MustCompile(`^[a-z_]{1,40}$`)

// callback is where the other website sends the browser back to.
func (s *Server) callback(w http.ResponseWriter, r *http.Request) error {
	state := r.FormValue("state")
	c, err := r.Cookie(flowCookie)
	if err != nil || state == "" || c.Value != state {
		return &app.Problem{Code: app.Forbidden, Message: "this login did not start in this browser, try again"}
	}
	http.SetCookie(w, &http.Cookie{Name: flowCookie, Path: "/login", MaxAge: -1})
	x, ok := s.flows.take(state)
	if !ok || string(x.service) != r.PathValue("service") {
		return &app.Problem{Code: app.Forbidden, Message: "this login took too long or was used already, try again"}
	}
	back := x.next
	if x.user == 0 {
		back = "/login?next=" + url.QueryEscape(x.next)
	}
	failed := func(text string) error {
		say(w, "error", "%s", app.Sentence(text))
		http.Redirect(w, r, back, http.StatusSeeOther)
		return nil
	}
	if code := r.FormValue("error"); code == "access_denied" {
		return failed("you cancelled the login")
	} else if code != "" || r.FormValue("code") == "" {
		if !errorCode.MatchString(code) {
			code = "no reason given"
		}
		return failed("the login failed: " + strings.ReplaceAll(code, "_", " "))
	}
	if x.user != 0 {
		if who := app.ActorFrom(r.Context()); who.User == nil || who.User.ID != x.user {
			return &app.Problem{Code: app.Forbidden, Message: "you logged out or changed the account in the meantime, try again"}
		}
		n, err := s.app.ConnectWith(r.Context(), x.service, x.redirect, r.FormValue("code"), x.verifier)
		if err != nil {
			return failed(app.Describe(err).Message)
		}
		if n.Mirrors {
			say(w, "success", "Connected **%s** at %s. You can create mirrors there now.", n.Login, n.Title)
		} else {
			say(w, "success", "Connected **%s** at %s. You can log in with it now.", n.Login, n.Title)
		}
		http.Redirect(w, r, x.next, http.StatusSeeOther)
		return nil
	}
	u, fresh, err := s.app.SignInWith(r.Context(), x.service, x.redirect, r.FormValue("code"), x.verifier)
	if err != nil {
		s.log.Info("a login failed", "service", x.service, "error", err, "from", client(r))
		return failed(app.Describe(err).Message)
	}
	if err := s.enter(w, r, u); err != nil {
		return err
	}
	if fresh {
		say(w, "success", "Welcome! Your account is called **%s**.", u.Name)
	}
	http.Redirect(w, r, x.next, http.StatusSeeOther)
	return nil
}

// loginView is the login page with all the ways that this server offers.
func (s *Server) loginView(w http.ResponseWriter, r *http.Request, more data) *view {
	d := data{"Next": r.FormValue("next"), "Services": s.app.SignIns(), "Mail": s.app.Mail != nil}
	var ways []string
	for _, x := range s.app.SignIns() {
		ways = append(ways, x.Title)
	}
	if s.app.Mail != nil {
		ways = append(ways, "your email address")
	}
	if n := len(ways); s.app.SignUp && n > 0 {
		d["SignUp"] = ways[0]
		if n > 1 {
			d["SignUp"] = strings.Join(ways[:n-1], ", ") + " or " + ways[n-1]
		}
	}
	for k, v := range more {
		d[k] = v
	}
	v := s.view(w, r, "Log in", d)
	v.Narrow = true
	return v
}

// mailForm sends a link to log in with.
func (s *Server) mailForm(w http.ResponseWriter, r *http.Request) error {
	email := strings.TrimSpace(r.FormValue("email"))
	send, err := s.app.SendLogin(r.Context(), email, client(r))
	if err != nil {
		p := app.Describe(err)
		s.page(w, statusOf(p), "login", s.loginView(w, r, data{"Email": email, "Error": p.Message}))
		return nil
	}
	// The answer must not tell whether there is an account, not even by the
	// time it takes.
	go func() {
		if err := send(context.WithoutCancel(r.Context())); err != nil {
			s.log.Error("a login link could not be sent", "error", err)
		}
	}()
	v := s.view(w, r, "Look at your messages", data{"Email": email, "SignUp": s.app.SignUp})
	v.Narrow = true
	s.page(w, http.StatusOK, "mail-sent", v)
	return nil
}

func (s *Server) mailPage(w http.ResponseWriter, r *http.Request, code int, visit *app.MailVisit, problem string) {
	v := s.view(w, r, "Your link", data{"Visit": visit, "Token": r.FormValue("token"), "Error": problem})
	v.Narrow = true
	s.page(w, code, "mail-link", v)
}

// mailLink is opened from a message. It asks once more, because programs that
// scan messages follow links too, and would use it up.
func (s *Server) mailLink(w http.ResponseWriter, r *http.Request) error {
	visit, err := s.app.OpenMailLink(r.Context(), r.FormValue("token"))
	if err != nil {
		return err
	}
	s.mailPage(w, r, http.StatusOK, visit, "")
	return nil
}

func (s *Server) mailConfirm(w http.ResponseWriter, r *http.Request) error {
	name := strings.TrimSpace(r.FormValue("name"))
	u, visit, err := s.app.UseMailLink(r.Context(), r.FormValue("token"), name)
	if err != nil {
		// The link still works when only the name was wrong.
		if again, e := s.app.OpenMailLink(r.Context(), r.FormValue("token")); e == nil {
			p := app.Describe(err)
			again.Suggest = name
			s.mailPage(w, r, statusOf(p), again, p.Message)
			return nil
		}
		return err
	}
	if visit.Confirm {
		say(w, "success", "%s belongs to your account now.", visit.Email)
		http.Redirect(w, r, "/settings", http.StatusSeeOther)
		return nil
	}
	if err := s.enter(w, r, u); err != nil {
		return err
	}
	http.Redirect(w, r, "/", http.StatusSeeOther)
	return nil
}
