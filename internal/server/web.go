package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"nixplore/internal/agent"
	"nixplore/internal/app"
	"nixplore/internal/known"
	"nixplore/internal/model"
	"nixplore/internal/secret"
	"nixplore/internal/store"
	"nixplore/internal/wizard"
)

type data = map[string]any

// on registers a page or an action. Errors become a message for the person.
func (s *Server) on(m *http.ServeMux, pattern string, h func(w http.ResponseWriter, r *http.Request) error) {
	s.onSized(m, pattern, "", h)
}

// onSized is like on, for forms whose files may be as large as those of an
// operation.
func (s *Server) onSized(m *http.ServeMux, pattern, op string, h func(w http.ResponseWriter, r *http.Request) error) {
	m.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			limit := bodyLimit(r, op)
			r.Body = http.MaxBytesReader(w, r.Body, limit)
			memory := int64(1 << 20)
			if limit > maxBody {
				memory = limit // a folder comes as one long value
			}
			if err := r.ParseMultipartForm(memory); err != nil && !errors.Is(err, http.ErrNotMultipart) {
				s.fail(w, r, &app.Problem{Code: app.Invalid, Message: "the form could not be read: " + err.Error()})
				return
			}
		}
		if err := h(w, r); err != nil {
			s.fail(w, r, err)
		}
	})
}

// run performs an operation the way the API does, with the same checks.
func run[Out any](s *Server, r *http.Request, name string, in any) (Out, error) {
	var out Out
	data, err := json.Marshal(in)
	if err != nil {
		return out, err
	}
	v, err := s.app.Call(r.Context(), name, data)
	if err != nil {
		return out, err
	}
	out, ok := v.(Out)
	if !ok {
		return out, fmt.Errorf("%s returned %T instead of %T", name, v, out)
	}
	return out, nil
}

// leave goes on to another page after an action.
func leave(w http.ResponseWriter, r *http.Request, to string) error {
	if r.Header.Get("HX-Request") != "" && r.Header.Get("HX-Boosted") == "" {
		w.Header().Set("HX-Location", to)
		return nil
	}
	http.Redirect(w, r, to, http.StatusSeeOther)
	return nil
}

func number(r *http.Request, name string) int {
	n, _ := strconv.Atoi(strings.TrimSpace(r.FormValue(name)))
	return n
}

// lines splits the text of a form into the entries of a list.
func lines(text string) []string {
	var out []string
	for _, l := range strings.FieldsFunc(text, func(c rune) bool { return c == '\n' || c == ',' }) {
		if l = strings.TrimSpace(l); l != "" && !slices.Contains(out, l) {
			out = append(out, l)
		}
	}
	return out
}

func (s *Server) webRoutes(m *http.ServeMux) {
	m.HandleFunc("GET /static/{file}", s.static)
	m.HandleFunc("GET /favicon.ico", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/static/icon.svg", http.StatusMovedPermanently)
	})
	s.on(m, "GET /{$}", s.home)
	s.on(m, "GET /login", s.loginPage)
	s.on(m, "POST /login", s.loginForm)
	s.on(m, "GET /setup", s.setupPage)
	s.on(m, "POST /setup", s.setupForm)
	s.on(m, "POST /logout", s.logout)
	s.on(m, "GET /new", s.newPage)
	s.on(m, "POST /new", s.newFlake)
	s.onSized(m, "POST /new/import", "import_flake", s.importFlake)
	s.on(m, "GET /jobs", s.jobs)
	s.on(m, "GET /jobs/{id}", s.job)
	s.on(m, "GET /jobs/{id}/more", s.jobMore)
	s.on(m, "POST /jobs/{id}/cancel", s.jobCancel)
	s.on(m, "GET /ui/live", s.changes)
	s.on(m, "GET /settings", s.settings)
	s.on(m, "POST /settings/{what}", s.changeSettings)
	s.on(m, "GET /help", s.help)
	s.docsRoutes(m)
	s.signinRoutes(m)
	s.searchRoutes(m)
	s.wizardRoutes(m)
}

func needUser(r *http.Request) error {
	if app.ActorFrom(r.Context()).User == nil {
		return &app.Problem{Code: app.Unauthorized, Message: "log in first"}
	}
	return nil
}

// card is a wizard in a list.
type card struct {
	ID, Title, Summary, Icon, Query string
	Extends                         bool
}

type cards struct {
	Title string
	Cards []card
}

// starts leads people to a wizard who do not know the words of Nix yet.
var starts = []card{
	{ID: "desktop", Icon: "device-desktop", Title: "Set up a computer with NixOS", Summary: "A whole new system for a PC or laptop, with your desktop, apps and account."},
	{ID: "home", Icon: "home", Title: "Bring my apps and settings along", Summary: "Keep your Linux or Mac. Shell, editor, Git and tools are the same on every computer."},
	{ID: "devshell", Icon: "code", Title: "Get the tools for a project", Summary: "Compilers, tools and databases in one command, the same for everyone who works on it."},
	{ID: "webapp", Icon: "globe", Title: "Host a website or an app", Summary: "Nextcloud, Immich, Forgejo or your own, with a web server, a database and HTTPS."},
}

// wizards groups the wizards the way they are shown. query is added to the
// addresses.
func wizards(query string, keep func(*wizard.Wizard) bool) []cards {
	var out []cards
	for _, x := range wizard.All() {
		if keep != nil && !keep(x) {
			continue
		}
		if len(out) == 0 || out[len(out)-1].Title != x.Group {
			out = append(out, cards{Title: x.Group})
		}
		g := &out[len(out)-1]
		g.Cards = append(g.Cards, card{x.ID, x.Title, x.Summary, x.Icon, query, x.Extends})
	}
	return out
}

func (s *Server) home(w http.ResponseWriter, r *http.Request) error {
	if app.ActorFrom(r.Context()).User == nil {
		public, err := run[app.FlakeResult](s, r, "search_flakes", data{})
		if err != nil {
			return err
		}
		v := s.view(w, r, "Nix without the learning curve", data{"Published": public.Published, "Starts": starts, "Groups": wizards("", nil), "Local": !s.app.Accounts})
		s.page(w, http.StatusOK, "welcome", v)
		return nil
	}
	now := s.live(r, "", true)
	q := strings.TrimSpace(r.FormValue("q"))
	flakes, err := run[app.FlakeList](s, r, "list_flakes", data{"query": q, "limit": 200})
	if err != nil {
		return err
	}
	jobs, err := run[app.JobList](s, r, "list_jobs", data{"limit": 6})
	if err != nil {
		return err
	}
	index, err := run[app.IndexState](s, r, "index_status", data{})
	if err != nil {
		return err
	}
	v := s.view(w, r, "Your flakes", data{"Flakes": flakes.Flakes, "Total": flakes.Total, "Filter": q, "Jobs": jobs.Jobs, "Starts": starts, "Groups": wizards("", nil), "Index": index})
	v.Live = now
	s.page(w, http.StatusOK, "home", v)
	return nil
}

func (s *Server) loginPage(w http.ResponseWriter, r *http.Request) error {
	if key := r.FormValue("key"); key != "" {
		if err := s.checkKey(r, key); err != nil {
			return err
		}
		if s.app.Accounts {
			users, err := s.app.Store.Users(r.Context())
			if err != nil {
				return err
			}
			if !slices.ContainsFunc(users, canLogIn) {
				http.Redirect(w, r, "/setup?key="+url.QueryEscape(key), http.StatusSeeOther)
				return nil
			}
		} else if !here(r) {
			return &app.Problem{Code: app.Forbidden, Message: "without accounts only the person at the computer that runs nixplore can log in. Start it with --accounts to let others in"}
		}
		// Whoever can read the data folder is the administrator.
		who, err := s.app.LocalActor(r.Context())
		if err != nil {
			return err
		}
		if err := s.enter(w, r, who.User); err != nil {
			return err
		}
		http.Redirect(w, r, next(r), http.StatusSeeOther)
		return nil
	}
	if app.ActorFrom(r.Context()).User != nil {
		http.Redirect(w, r, next(r), http.StatusSeeOther)
		return nil
	}
	s.page(w, http.StatusOK, "login", s.loginView(w, r, nil))
	return nil
}

func (s *Server) loginForm(w http.ResponseWriter, r *http.Request) error {
	if !s.app.Accounts {
		return &app.Problem{Code: app.Invalid, Message: "this server has no accounts, log in with: nixplore open"}
	}
	token, lifetime, err := s.login(r, r.FormValue("name"), r.FormValue("password"))
	if err != nil {
		p := app.Describe(err)
		s.page(w, statusOf(p), "login", s.loginView(w, r, data{"Name": r.FormValue("name"), "Error": p.Message}))
		return nil
	}
	http.SetCookie(w, s.cookie(r, token, int(lifetime.Seconds())))
	http.Redirect(w, r, next(r), http.StatusSeeOther)
	return nil
}

func (s *Server) setupPage(w http.ResponseWriter, r *http.Request) error {
	if err := s.checkKey(r, r.FormValue("key")); err != nil {
		return err
	}
	v := s.view(w, r, "Welcome", data{"Key": r.FormValue("key"), "Name": "", "Error": ""})
	v.Narrow = true
	s.page(w, http.StatusOK, "setup", v)
	return nil
}

// setupForm creates the first administrator.
func (s *Server) setupForm(w http.ResponseWriter, r *http.Request) error {
	if err := s.checkKey(r, r.FormValue("key")); err != nil {
		return err
	}
	name, password := r.FormValue("name"), r.FormValue("password")
	var u *app.UserResult
	var err error
	if password == "" {
		err = &app.Problem{Code: app.Invalid, Message: "choose a password"}
	} else {
		u, err = s.app.CreateUser(r.Context(), app.UserRequest{Name: name, Role: store.Admin, Password: password})
	}
	if err != nil {
		p := app.Describe(err)
		v := s.view(w, r, "Welcome", data{"Key": r.FormValue("key"), "Name": name, "Error": p.Message})
		v.Narrow = true
		s.page(w, statusOf(p), "setup", v)
		return nil
	}
	if err := s.enter(w, r, u.User); err != nil {
		return err
	}
	http.Redirect(w, r, "/", http.StatusSeeOther)
	return nil
}

func (s *Server) logout(w http.ResponseWriter, r *http.Request) error {
	if c, err := r.Cookie(cookieName); err == nil {
		s.app.Store.DeleteSession(r.Context(), secret.Digest(c.Value))
	}
	http.SetCookie(w, s.cookie(r, "", -1))
	http.Redirect(w, r, "/", http.StatusSeeOther)
	return nil
}

func (s *Server) newPage(w http.ResponseWriter, r *http.Request) error {
	if err := needUser(r); err != nil {
		return err
	}
	v := s.view(w, r, "What do you want to make?", data{"Starts": starts, "Groups": wizards("", nil), "Channels": known.Channels(), "Channel": known.DefaultChannel()})
	v.Nav = "new"
	s.page(w, http.StatusOK, "new", v)
	return nil
}

func (s *Server) newFlake(w http.ResponseWriter, r *http.Request) error {
	f, err := run[*app.FlakeView](s, r, "create_flake", data{"name": strings.TrimSpace(r.FormValue("name")), "description": strings.TrimSpace(r.FormValue("description")), "channel": r.FormValue("channel")})
	if err != nil {
		return err
	}
	return leave(w, r, "/"+f.Ref())
}

func (s *Server) importFlake(w http.ResponseWriter, r *http.Request) error {
	in := app.ImportRequest{Address: strings.TrimSpace(r.FormValue("address")), Name: strings.TrimSpace(r.FormValue("name")), Host: strings.TrimSpace(r.FormValue("host"))}
	if files := r.FormValue("files"); files != "" && in.Address == "" {
		if err := decode(files, &in.Files); err != nil {
			return err
		}
	}
	res, err := run[*app.ImportResult](s, r, "import_flake", in)
	if err != nil {
		return err
	}
	text := "Imported " + res.Doc.Name + "."
	for _, n := range res.Notes {
		if text += "\n- " + n; len(text) > 1500 {
			break
		}
	}
	say(w, "success", "%s", text)
	return leave(w, r, "/"+res.Ref())
}

func (s *Server) jobs(w http.ResponseWriter, r *http.Request) error {
	if err := needUser(r); err != nil {
		return err
	}
	now := s.live(r, r.FormValue("flake"), true)
	l, err := run[app.JobList](s, r, "list_jobs", data{"limit": 100, "flake": r.FormValue("flake")})
	if err != nil {
		return err
	}
	v := s.view(w, r, "Jobs", data{"Jobs": l.Jobs, "Flake": r.FormValue("flake")})
	v.Live = now
	s.page(w, http.StatusOK, "jobs", v)
	return nil
}

func (s *Server) settings(w http.ResponseWriter, r *http.Request) error {
	if err := needUser(r); err != nil {
		return err
	}
	me, err := run[*app.Me](s, r, "whoami", data{})
	if err != nil {
		return err
	}
	tokens, err := run[*app.TokenList](s, r, "list_tokens", data{})
	if err != nil {
		return err
	}
	index, err := run[app.IndexState](s, r, "index_status", data{})
	if err != nil {
		return err
	}
	connections, err := run[*app.ConnectionList](s, r, "list_connections", data{})
	if err != nil {
		return err
	}
	out := data{"Connections": connections.Connections, "Mail": s.app.Mail != nil, "Me": me, "Tokens": tokens.Tokens, "Index": index, "Roles": store.Roles, "Scopes": store.Scopes, "Base": s.base(r)}
	if s.app.Accounts && me.IsAdmin() {
		users, err := run[*app.UserList](s, r, "list_users", data{})
		if err != nil {
			return err
		}
		out["Users"] = users.Users
	}
	out["Themes"], out["Look"] = store.Themes, me.Appearance
	who := app.ActorFrom(r.Context())
	if who.Allowed(store.BuildScope) {
		clouds, err := run[*app.CloudList](s, r, "list_clouds", data{})
		if err != nil {
			return err
		}
		servers, err := run[*app.ServerList](s, r, "list_servers", data{})
		if err != nil {
			return err
		}
		out["Clouds"], out["Servers"], out["Minutes"] = clouds.Clouds, servers.Servers, s.app.Limits.Minutes
	}
	usage, err := run[*app.Usage](s, r, "get_usage", data{})
	if err != nil {
		return err
	}
	if usage.Limited() || usage.On != "" {
		out["Usage"] = usage
	}
	s.page(w, http.StatusOK, "settings", s.view(w, r, "Settings", out))
	return nil
}

func (s *Server) changeSettings(w http.ResponseWriter, r *http.Request) error {
	id, _ := strconv.ParseInt(r.FormValue("id"), 10, 64)
	name := strings.TrimSpace(r.FormValue("name"))
	var err error
	to := "/settings"
	switch what := r.PathValue("what"); what {
	case "email":
		var d app.Done
		if d, err = run[app.Done](s, r, "change_email", data{"email": strings.TrimSpace(r.FormValue("email"))}); err == nil {
			say(w, "success", "%s.", d.Done)
		}
	case "connect":
		to += "#connections"
		var c *app.Connection
		if c, err = run[*app.Connection](s, r, "connect_account", data{"service": r.FormValue("service"), "token": r.FormValue("token")}); err == nil {
			say(w, "success", "Connected **%s** at %s. You can create mirrors there now.", c.Login, c.Title)
		}
	case "disconnect":
		to += "#connections"
		var d app.Done
		if d, err = run[app.Done](s, r, "disconnect_account", data{"service": r.FormValue("service")}); err == nil {
			say(w, "success", "%s", d.Done)
		}
	case "cloud-connect":
		to += "#servers"
		var c *app.Cloud
		if c, err = run[*app.Cloud](s, r, "connect_cloud", data{"provider": r.FormValue("provider"), "token": r.FormValue("token")}); err == nil {
			say(w, "success", "Connected %s. Create a server there on the page *Deploy* of a flake.", c.Title)
		}
	case "cloud-disconnect":
		to += "#servers"
		var d app.Done
		if d, err = run[app.Done](s, r, "disconnect_cloud", data{"provider": r.FormValue("provider")}); err == nil {
			say(w, "success", "%s.", d.Done)
		}
	case "server-delete":
		to += "#servers"
		if r.FormValue("confirm") != name {
			return &app.Problem{Code: app.Invalid, Message: "type " + name + " to confirm that the server and everything on it will be deleted"}
		}
		var d app.Done
		if d, err = run[app.Done](s, r, "delete_server", data{"name": name}); err == nil {
			say(w, "success", "%s.", d.Done)
		}
	case "git":
		if _, err = run[*store.User](s, r, "update_account", data{"git_name": strings.TrimSpace(r.FormValue("git_name")), "git_email": strings.TrimSpace(r.FormValue("git_email"))}); err == nil {
			say(w, "success", "Saved. New releases use this name.")
		}
	case "theme":
		var u *store.User
		if u, err = run[*store.User](s, r, "update_account", data{"theme": r.FormValue("theme"), "color_mode": r.FormValue("mode"), "high_contrast": r.FormValue("contrast") != ""}); err != nil {
			return err
		}
		if r.Header.Get("HX-Request") != "" && r.Header.Get("HX-Boosted") == "" {
			s.piece(w, s.colors(u), "colors")
			return nil
		}
		to += "#appearance"
	case "password":
		if r.FormValue("password") != r.FormValue("again") {
			return &app.Problem{Code: app.Invalid, Message: "the two new passwords are different"}
		}
		if _, err = run[*store.User](s, r, "update_account", data{"old_password": r.FormValue("old_password"), "password": r.FormValue("password")}); err == nil {
			who := app.ActorFrom(r.Context())
			if err := s.enter(w, r, who.User); err != nil { // the other sessions have ended
				return err
			}
			say(w, "success", "Your password was changed. Other browsers have to log in again.")
		}
	case "token":
		var t *app.NewToken
		if t, err = run[*app.NewToken](s, r, "create_token", data{"name": name, "scope": r.FormValue("scope")}); err == nil {
			v := s.view(w, r, "New access token", data{"Token": t, "Base": s.base(r), "Netrc": netrc(s.base(r), app.ActorFrom(r.Context()).User.Name, t.Secret)})
			s.page(w, http.StatusOK, "token", v)
			return nil
		}
	case "token-revoke":
		if _, err = run[app.Done](s, r, "revoke_token", data{"id": id}); err == nil {
			say(w, "success", "The token does not work any more.")
		}
	case "user":
		var u *app.UserResult
		if u, err = run[*app.UserResult](s, r, "create_user", data{"name": name, "role": r.FormValue("role"), "password": r.FormValue("password"), "email": strings.TrimSpace(r.FormValue("email"))}); err == nil {
			if u.Password != "" {
				say(w, "success", "Created the account **%s** with the password `%s`. It is shown only once.", u.Name, u.Password)
			} else {
				say(w, "success", "Created the account **%s**.", u.Name)
			}
		}
	case "user-role":
		in := data{"name": name, "role": r.FormValue("role")}
		if r.PostForm.Has("minutes") {
			in["minutes_per_day"] = number(r, "minutes") // 0 when it is empty
		}
		if _, err = run[*store.User](s, r, "update_user", in); err == nil {
			say(w, "success", "%s is now %s.", name, r.FormValue("role"))
		}
	case "user-delete":
		if r.FormValue("confirm") != name {
			return &app.Problem{Code: app.Invalid, Message: "type " + name + " to confirm that the account and its flakes will be deleted"}
		}
		if _, err = run[app.Done](s, r, "delete_user", data{"name": name}); err == nil {
			say(w, "success", "Deleted the account %s.", name)
		}
	case "index":
		var j *app.JobView
		if j, err = run[*app.JobView](s, r, "sync_index", data{"force": r.FormValue("force") != ""}); err == nil {
			return leave(w, r, fmt.Sprintf("/jobs/%d", j.ID))
		}
	default:
		return &app.Problem{Code: app.NotFound, Message: "there is no setting " + what}
	}
	if err != nil {
		return err
	}
	return leave(w, r, to)
}

func (s *Server) help(w http.ResponseWriter, r *http.Request) error {
	type group struct {
		Title string
		Ops   []*app.Op
	}
	var groups []group
	for _, o := range documented(app.ActorFrom(r.Context())) {
		if len(groups) == 0 || groups[len(groups)-1].Title != o.Group {
			groups = append(groups, group{Title: o.Group})
		}
		g := &groups[len(groups)-1]
		g.Ops = append(g.Ops, o)
	}
	v := s.view(w, r, "Help", data{"Groups": groups, "Base": s.base(r), "Guide": agent.Guide(), "Channels": known.Channels(), "Kinds": model.Kinds, "Local": !s.app.Accounts})
	if s.app.Builds != nil {
		v.Data.(data)["Apart"] = s.app.Builds.Title()
	}
	s.page(w, http.StatusOK, "help", v)
	return nil
}
