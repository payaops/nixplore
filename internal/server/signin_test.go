package server

import (
	"bufio"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"net/url"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"nixplore/internal/app"
	"nixplore/internal/hosting"
	"nixplore/internal/mail"
	"nixplore/internal/store"
)

// forge behaves like GitHub, GitLab and Codeberg at the same time.
type forge struct {
	*httptest.Server
	t   *testing.T
	dir string // repositories

	mu       sync.Mutex
	id       int
	login    string
	emails   string
	person   string // answer of OpenID Connect
	deny     bool
	lifetime int               // of tokens in seconds, 0 for ever
	codes    map[string]string // code -> challenge
	tokens   map[string]bool   // access tokens that work
	refresh  map[string]bool
	made     int
	created  []string // bodies of requests for repositories
	scopes   []string
}

func (f *forge) issue(w http.ResponseWriter) {
	f.made++
	a, r := fmt.Sprintf("access-%d", f.made), fmt.Sprintf("refresh-%d", f.made)
	f.tokens[a] = true
	out := map[string]any{"access_token": a, "token_type": "bearer"}
	if f.lifetime > 0 {
		f.refresh[r] = true
		out["refresh_token"], out["expires_in"] = r, f.lifetime
	}
	json.NewEncoder(w).Encode(out)
}

func newForge(t *testing.T, s *site) *forge {
	t.Setenv("GIT_SSL_NO_VERIFY", "1")
	f := &forge{t: t, dir: t.TempDir(), id: 7, login: "Octo-Cat", emails: `[]`, codes: map[string]string{}, tokens: map[string]bool{}, refresh: map[string]bool{}}
	m := http.NewServeMux()
	m.HandleFunc("GET /authorize", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		q := r.URL.Query()
		if q.Get("client_id") != "client" || q.Get("code_challenge_method") != "S256" || q.Get("response_type") != "code" {
			t.Errorf("authorize: %s", r.URL)
		}
		f.scopes = append(f.scopes, q.Get("scope"))
		back := url.Values{"state": {q.Get("state")}}
		if f.deny {
			back.Set("error", "access_denied")
		} else {
			code := fmt.Sprintf("code-%d", len(f.scopes))
			f.codes[code] = q.Get("code_challenge")
			back.Set("code", code)
		}
		http.Redirect(w, r, q.Get("redirect_uri")+"?"+back.Encode(), http.StatusFound)
	})
	m.HandleFunc("POST /token", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if r.FormValue("client_id") != "client" || r.FormValue("client_secret") != "hush" {
			t.Errorf("token: %v", r.Form)
		}
		if old := r.FormValue("refresh_token"); r.FormValue("grant_type") == "refresh_token" && f.refresh[old] {
			delete(f.refresh, old)
			f.issue(w)
			return
		}
		sum := sha256.Sum256([]byte(r.FormValue("code_verifier")))
		if want, ok := f.codes[r.FormValue("code")]; ok && want == base64.RawURLEncoding.EncodeToString(sum[:]) {
			delete(f.codes, r.FormValue("code"))
			f.issue(w)
			return
		}
		fmt.Fprint(w, `{"error":"bad_verification_code","error_description":"The code is wrong"}`) // with 200, like GitHub
	})
	api := func(pattern string, h func(w http.ResponseWriter, r *http.Request)) {
		m.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			f.mu.Lock()
			defer f.mu.Unlock()
			if !f.tokens[strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")] {
				http.Error(w, `{"message":"Bad credentials"}`, http.StatusUnauthorized)
				return
			}
			h(w, r)
		})
	}
	api("GET /user", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"id": f.id, "login": f.login, "username": f.login})
	})
	api("GET /user/emails", func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, f.emails) })
	api("GET /userinfo", func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, f.person) })
	create := func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var in struct{ Name string }
		json.Unmarshal(body, &in)
		dir := filepath.Join(f.dir, f.login, in.Name+".git")
		if out, _ := exec.Command("git", "--git-dir="+dir, "rev-parse").CombinedOutput(); len(out) == 0 {
			w.WriteHeader(http.StatusUnprocessableEntity)
			io.WriteString(w, `{"message":"Repository creation failed.","errors":[{"message":"name already exists on this account"}]}`)
			return
		}
		f.created = append(f.created, r.URL.Path+" "+string(body))
		for _, args := range [][]string{{"init", "-q", "--bare", dir}, {"--git-dir=" + dir, "config", "http.receivepack", "true"}} {
			if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
				t.Errorf("git: %s", out)
			}
		}
		w.WriteHeader(http.StatusCreated)
		json.NewEncoder(w).Encode(map[string]any{"full_name": f.login + "/" + in.Name, "path_with_namespace": f.login + "/" + in.Name})
	}
	api("POST /user/repos", create)
	api("POST /projects", create)
	core, err := exec.Command("git", "--exec-path").Output()
	if err != nil {
		t.Fatal(err)
	}
	backend := &cgi.Handler{Path: filepath.Join(strings.TrimSpace(string(core)), "git-http-backend"), Env: []string{"GIT_PROJECT_ROOT=" + f.dir, "GIT_HTTP_EXPORT_ALL=1", "REMOTE_USER=x"}}
	m.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		_, password, _ := r.BasicAuth()
		f.mu.Lock()
		ok := f.tokens[password]
		f.mu.Unlock()
		if !ok {
			w.Header().Set("WWW-Authenticate", "Basic")
			http.Error(w, "log in", http.StatusUnauthorized)
			return
		}
		backend.ServeHTTP(w, r)
	})
	// The paths of the services differ, the rest is the same.
	f.Server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/login/oauth/authorize", "/oauth/authorize", "/o/oauth2/v2/auth", "/common/oauth2/v2.0/authorize":
			r.URL.Path = "/authorize"
		case "/login/oauth/access_token", "/oauth/token", "/common/oauth2/v2.0/token":
			r.URL.Path = "/token"
		}
		m.ServeHTTP(w, r)
	}))
	t.Cleanup(f.Close)
	s.app.Clients = map[hosting.ID]hosting.Client{}
	for _, h := range s.app.Hosting {
		h.Web, h.API, h.HTTP = f.URL, f.URL, f.Client()
		if h.Tokens != "" {
			h.Tokens = f.URL
		}
		s.app.Clients[h.ID] = hosting.Client{ID: "client", Secret: "hush"}
	}
	return f
}

// visitor is a browser that trusts the certificate of the forge.
func (f *forge) visitor(s *site) *browser {
	b := s.browser()
	b.http.Transport = f.Client().Transport
	return b
}

// postbox takes messages.
type postbox struct {
	mu       sync.Mutex
	messages []string
}

func newPostbox(t *testing.T, s *site) *postbox {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	p := &postbox{}
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go p.talk(c)
		}
	}()
	if s.app.Mail, err = mail.New("smtp://"+l.Addr().String(), "", "nixplore <nixplore@example.org>"); err != nil {
		t.Fatal(err)
	}
	return p
}

func (p *postbox) talk(c net.Conn) {
	defer c.Close()
	r := bufio.NewReader(c)
	fmt.Fprint(c, "220 hello\r\n")
	to := ""
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return
		}
		switch word, _, _ := strings.Cut(strings.TrimSpace(line), " "); strings.ToUpper(word) {
		case "DATA":
			fmt.Fprint(c, "354 go on\r\n")
			text := to
			for {
				line, err := r.ReadString('\n')
				if err != nil {
					return
				}
				if line == ".\r\n" {
					break
				}
				text += line
			}
			p.mu.Lock()
			p.messages = append(p.messages, text)
			p.mu.Unlock()
			fmt.Fprint(c, "250 ok\r\n")
		case "QUIT":
			fmt.Fprint(c, "221 bye\r\n")
			return
		case "RCPT":
			to = line
			fmt.Fprint(c, "250 ok\r\n")
		default:
			fmt.Fprint(c, "250 ok\r\n")
		}
	}
}

// link waits for message number n and returns the path of the link in it.
func (p *postbox) link(s *site, n int, to string) string {
	s.t.Helper()
	for range 500 {
		p.mu.Lock()
		have := append([]string{}, p.messages...)
		p.mu.Unlock()
		if len(have) >= n {
			text := have[n-1]
			m := regexp.MustCompile(regexp.QuoteMeta(s.url) + `(/login/email\?token=[0-9a-f]+)`).FindStringSubmatch(text)
			if m == nil || !strings.HasPrefix(text, "RCPT TO:<"+to+">") {
				s.t.Fatalf("message %d for %s: %s", n, to, text)
			}
			return m[1]
		}
		time.Sleep(10 * time.Millisecond)
	}
	s.t.Fatalf("message %d did not arrive", n)
	return ""
}

func (p *postbox) count() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.messages)
}

func (s *site) user(name, email string) *store.User {
	s.t.Helper()
	u, err := s.app.CreateUser(s.ctx, app.UserRequest{Name: name, Email: email, Password: "correct horse battery", Role: store.Member})
	if err != nil {
		s.t.Fatal(err)
	}
	return u.User
}

func TestGitHubLogin(t *testing.T) {
	s := start(t, true)
	f := newForge(t, s)

	b := f.visitor(s)
	b.get("/login").is(200).has("Continue with GitHub", "created by the administrator").hasNot("Send me a link")
	b.get("/login/github").is(200).has("No account here belongs to Octo-Cat")
	b.get("/login/gitlab").is(404)
	f.deny = true
	b.get("/login/github?next=/new").has("You cancelled the login")
	f.deny = false

	// An address that GitHub has not confirmed proves nothing.
	kim := s.user("kim", "Kim@Example.org")
	f.emails = `[{"email":"kim@example.org","primary":true,"verified":false},{"email":"\u212aim@example.org","verified":true}]`
	b.get("/login/github").has("No account here belongs to")
	f.emails = `[{"email":"other@example.org","primary":true,"verified":true},{"email":"kim@example.org","verified":true}]`
	if p := b.get("/login/github?next=/new").is(200); p.Path != "/new" {
		t.Errorf("after the login: %s", p.Path)
	}
	b.get("/settings").is(200).has("kim", "Octo-Cat")
	if c, err := s.app.Store.Connection(s.ctx, kim.ID, "github"); err != nil || !c.SignIn || c.Token != "" {
		t.Errorf("a login keeps a token: %+v %v", c, err)
	}
	if strings.Contains(strings.Join(f.scopes, ","), "repo") {
		t.Errorf("a login asks for too much: %s", f.scopes)
	}
	// From now on the address does not matter.
	f.emails = `[]`
	b = f.visitor(s)
	b.get("/login/github?next=/settings").is(200).has("<b>kim</b>, a member")

	// Somebody new.
	f.id, f.login, f.emails = 8, "Settings", `[{"email":"new@example.org","primary":true,"verified":true}]`
	b = f.visitor(s)
	b.get("/login/github").has("No account here")
	s.app.SignUp = true
	b.get("/login").has("New here?")
	b.get("/login/github").is(200).has("<strong>settings-2</strong>")
	if u, err := s.app.Store.User(s.ctx, "settings-2"); err != nil || u.Role != store.Member || u.Email != "new@example.org" || u.Password != "" {
		t.Errorf("%+v %v", u, err)
	}

	// The server can let everybody build.
	s.app.NewRole = store.Builder
	f.id, f.login, f.emails = 9, "maker", `[{"email":"maker@example.org","primary":true,"verified":true}]`
	f.visitor(s).get("/login/github").is(200)
	if u, err := s.app.Store.User(s.ctx, "maker"); err != nil || !u.CanBuild() || u.IsAdmin() {
		t.Errorf("%+v %v", u, err)
	}

	// It is the only way in, so it stays.
	b.post("/settings/disconnect", "service", "github").is(422).has("only way to log in")
	b.post("/settings/password", "password", "a new long password", "again", "a new long password").is(200)
	b.post("/settings/disconnect", "service", "github").is(200).has("Disconnected Settings")
}

func TestOtherLogins(t *testing.T) {
	s := start(t, true)
	f := newForge(t, s)
	s.user("kim", "kim@gmail.com")
	s.user("lee", "lee@example.org")

	b := f.visitor(s)
	b.get("/login").is(200).has("Continue with Google", "Continue with Microsoft")
	// Only addresses that Google manages tell who somebody is.
	f.person = `{"sub":"1","email":"lee@example.org","email_verified":true}`
	b.get("/login/google").has("No account here belongs to", "at Google")
	f.person = `{"sub":"1","email":"kim@gmail.com"}`
	b.get("/login/google").has("No account here belongs to")
	f.person = `{"sub":"1","email":"kim@gmail.com","email_verified":true}`
	b.get("/login/google?next=/settings").is(200).has("<b>kim</b>, a member")
	f.person = `{"sub":"2","email":"lee@example.org","email_verified":true,"hd":"example.org"}`
	f.visitor(s).get("/login/google?next=/settings").is(200).has("<b>lee</b>, a member")
	f.person = `{}`
	f.visitor(s).get("/login/google").has("does not say whose account it is")
	// Anybody can give themselves any address at Microsoft.
	f.person = `{"sub":"3","email":"kim@gmail.com","email_verified":true,"name":"Kim"}`
	b = f.visitor(s)
	b.get("/login/microsoft").has("No account here belongs to", "at Microsoft")

	s.app.SignUp = true
	b.get("/login").has("Continue with GitHub, Google or Microsoft, that creates an account")
	b.get("/login/microsoft").is(200).has("<strong>kim-2</strong>")
	u, err := s.app.Store.User(s.ctx, "kim-2")
	if err != nil || u.Email != "" {
		t.Errorf("%+v %v", u, err)
	}
	c, err := s.app.Store.Connection(s.ctx, u.ID, "microsoft")
	if err != nil || c.Token != "" || !c.SignIn {
		t.Errorf("%+v %v", c, err)
	}

	// With a second way in, the first can go.
	b.post("/settings/disconnect", "service", "microsoft").is(422).has("only way to log in")
	f.person = `{"sub":"4","name":"Kim"}`
	b.get("/settings/connect/google").is(200).has("You can log in with it now")
	if c, _ = s.app.Store.Connection(s.ctx, u.ID, "google"); c.Token != "" || c.Refresh != "" {
		t.Errorf("a login keeps a token: %+v", c)
	}
	b.post("/settings/disconnect", "service", "microsoft").is(200).has("Disconnected").hasNot("Repositories that were made")
	b.post("/settings/disconnect", "service", "google").is(422).has("only way to log in")
	b.post("/settings/connect", "service", "google", "token", "x").is(400).has("github, gitlab or codeberg")
	if got := strings.Join(f.scopes, ","); strings.Trim(strings.ReplaceAll(got, "openid email profile", ""), ",") != "" {
		t.Errorf("scopes: %s", got)
	}

	// What is not set up is not offered.
	delete(s.app.Clients, hosting.Microsoft)
	b.get("/settings").has("Google").hasNot("Microsoft")
	b.get("/login/microsoft").is(404)
}

func TestLoginFlowIsBound(t *testing.T) {
	s := start(t, true)
	f := newForge(t, s)
	s.app.SignUp = true
	// A browser that stops before it goes back.
	hold := func(b *browser, path string) string {
		b.http.CheckRedirect = func(r *http.Request, _ []*http.Request) error {
			if strings.HasSuffix(r.URL.Path, "/callback") {
				return http.ErrUseLastResponse
			}
			return nil
		}
		at := b.get(path).Header.Get("Location")
		b.http.CheckRedirect = nil
		return strings.TrimPrefix(at, s.url)
	}
	b, other := f.visitor(s), f.visitor(s)
	back := hold(b, "/login/github")
	other.get(back).is(403).has("did not start in this browser")
	other.get("/login/github/callback?code=x").is(403)
	b.get(back).is(200).has("<strong>octo-cat</strong>")
	b.get(back).is(403)

	// Another account in the meantime.
	s.user("eve", "")
	back = hold(b, "/settings/connect/gitlab")
	b.post("/logout")
	b.post("/login", "name", "eve", "password", "correct horse battery").is(200)
	b.get(back).is(403).has("changed the account")
	// Another website cannot start it.
	b.send("GET", "/settings/connect/gitlab", nil, "Sec-Fetch-Site", "cross-site").is(403)
	if p := other.get("/settings/connect/gitlab"); !strings.HasPrefix(p.Path, "/login?next=") {
		t.Errorf("a visitor connects an account: %s", p.Path)
	}
	// GitHub accounts log one person in.
	b.get("/settings/connect/github").has("Somebody else logs in here")
}

func TestMailLogin(t *testing.T) {
	s := start(t, true)
	box := newPostbox(t, s)
	s.user("kim", "kim@example.org")
	b := s.browser()
	b.get("/login").has("Send me a link").hasNot("Continue with", "/login/github")
	b.post("/login/email", "email", "nobody@example.org").is(200).has("If an account uses")
	b.post("/login/email", "email", "nonsense").is(400).has("not an email address")
	b.send("POST", "/login/email", url.Values{"email": {"KIM@example.org"}}, "X-Forwarded-Proto", "https").is(200).has("If an account uses")
	link := box.link(s, 1, "kim@example.org")
	s.browser().get(link).is(200).has("Log in as kim") // a scanner of messages
	token := strings.TrimPrefix(link, "/login/email?token=")
	b.post("/login/email/confirm", "token", token).is(200)
	b.get("/settings").has("<b>kim</b>, a member", "kim@example.org")
	s.browser().post("/login/email/confirm", "token", token).is(403).has("used already")
	s.browser().post("/login", "name", "Kim@example.org", "password", "correct horse battery").is(200).has("Your flakes")
	if box.count() != 1 {
		t.Errorf("%d messages, the unknown address got one", box.count())
	}

	// A new account.
	s.app.SignUp = true
	b = s.browser()
	b.post("/login/email", "email", "kim@elsewhere.example").is(200).has("on its way to")
	link = box.link(s, 2, "kim@elsewhere.example")
	b.get(link).is(200).has("Create your account").has("kim-2")
	token = strings.TrimPrefix(link, "/login/email?token=")
	b.post("/login/email/confirm", "token", token, "name", "kim").is(409).has("is taken")
	b.post("/login/email/confirm", "token", token, "name", "New One").is(400)
	b.post("/login/email/confirm", "token", token, "name", "one").is(200)
	b.get("/settings").has("<b>one</b>, a member", "a member", "Set a password")

	// A changed address has to be confirmed by the same person.
	b.post("/settings/email", "email", "kim@example.org").is(200).has("Sent a link")
	theirs := box.link(s, 3, "kim@example.org")
	victim := s.browser()
	if p := victim.get(theirs); !strings.HasPrefix(p.Path, "/login?next=") {
		t.Errorf("a stranger confirms an address: %s", p.Path)
	}
	victim.post("/login", "name", "kim", "password", "correct horse battery")
	victim.get(theirs).is(403).has("Log in as one")
	b.post("/login/email/confirm", "token", strings.TrimPrefix(theirs, "/login/email?token=")).is(409).has("Another account uses")
	b.post("/settings/email", "email", "one@example.org").is(200)
	b.post("/login/email/confirm", "token", strings.TrimPrefix(box.link(s, 4, "one@example.org"), "/login/email?token=")).is(200).has("one@example.org")

	// Tokens with fewer rights must not take the account over.
	u, _ := s.app.Store.User(s.ctx, "one")
	k, err := s.app.CreateToken(app.WithActor(s.ctx, app.Actor{User: u, Scope: store.AdminScope}), app.TokenRequest{Name: "x", Scope: store.WriteScope})
	if err != nil {
		t.Fatal(err)
	}
	s.expect(403, "whole account", "POST", "/api/v1/change_email", k.Secret, `{"email":"eve@example.org"}`)
	s.expect(403, "whole account", "POST", "/api/v1/update_account", k.Secret, `{"password":"a very long password"}`)

	// Nobody fills the postbox of another person.
	for range 5 {
		b.post("/login/email", "email", "poor@example.org")
	}
	b.post("/login/email", "email", "poor@example.org").is(403).has("Too many messages")
}

func TestConnectedMirrors(t *testing.T) {
	s := start(t, true)
	f := newForge(t, s)
	f.lifetime = 7200
	who := app.ActorFrom(s.ctx).User
	s.release("tools")
	s.app.UpdateUser(s.ctx, app.UserRequest{Name: who.Name, Password: "correct horse battery"})
	b := f.visitor(s)
	b.post("/login", "name", who.Name, "password", "correct horse battery").is(200)
	flake := "/" + who.Name + "/tools"

	b.get(flake+"/settings").is(200).has("Connect GitHub", "Connect GitLab", "Connect Codeberg").hasNot("Create a repository in your account")
	b.post(flake+"/do/mirror-create", "service", "gitlab").is(422).has("not connected")
	for i, x := range []struct{ service, title, body string }{
		{"github", "GitHub", `/user/repos {"description":`}, {"gitlab", "GitLab", `/projects {"description":`}, {"codeberg", "Codeberg", `/user/repos {"default_branch":"main"`},
	} {
		p := b.get("/settings/connect/"+x.service+"?next="+flake+"/settings").is(200).has("<strong>Octo-Cat</strong> at "+x.title, "Create a repository in your account")
		if !strings.HasPrefix(p.Path, flake+"/settings") {
			t.Errorf("after connecting: %s", p.Path)
		}
		repo := "tools-" + x.service
		b.post(flake+"/do/mirror-create", "service", x.service, "repository", repo, "auto", "1").is(200)
		l, _ := s.app.ListMirrors(s.ctx, app.FlakeRef{Flake: "tools"})
		m := l.Mirrors[i]
		if m.URL != f.URL+"/Octo-Cat/"+repo+".git" || m.Service != x.service || !m.Auto {
			t.Errorf("%+v", m)
		}
		for range 500 {
			if l, _ = s.app.ListMirrors(s.ctx, app.FlakeRef{Flake: "tools"}); l.Mirrors[i].Release == 1 || l.Mirrors[i].Error != "" {
				break
			}
			time.Sleep(20 * time.Millisecond)
		}
		if l.Mirrors[i].Error != "" || !strings.Contains(refs(t, f, repo), "refs/tags/v1") {
			t.Errorf("%s: %q, refs %s", x.service, l.Mirrors[i].Error, refs(t, f, repo))
		}
		if got := f.created[i]; !strings.HasPrefix(got, x.body) || !strings.Contains(got, "private") {
			t.Errorf("%s: %s", x.service, got)
		}
	}
	if got := strings.Join(f.scopes, ","); got != "repo,api," {
		t.Errorf("scopes: %q", got)
	}
	b.post(flake+"/do/mirror-create", "service", "gitlab", "repository", "tools-gitlab").is(409).has("already")
	b.post(flake+"/do/mirror-create", "service", "gitlab", "repository", "../x").is(400)

	// A token that has expired is replaced, and the next one works again.
	for range 2 {
		c, err := s.app.Store.Connection(s.ctx, who.ID, "gitlab")
		if err != nil {
			t.Fatal(err)
		}
		f.mu.Lock()
		delete(f.tokens, c.Token)
		f.mu.Unlock()
		c.Expires = time.Now().Add(-time.Hour)
		s.app.Store.Connect(s.ctx, who.ID, c)
		s.push("tools", 2, store.Succeeded)
	}
	// When that fails too, the person learns what to do.
	c, _ := s.app.Store.Connection(s.ctx, who.ID, "gitlab")
	c.Expires, c.Refresh = time.Now().Add(-time.Hour), "gone"
	s.app.Store.Connect(s.ctx, who.ID, c)
	s.push("tools", 2, store.Failed)
	b.get(flake + "/settings").has("Connect your GitLab account again")

	// Secrets stay here.
	for _, op := range []string{"list_connections", "list_mirrors?flake=tools", "whoami"} {
		if _, out, _ := s.do("GET", "/api/v1/"+op, s.token(store.ReadScope), ""); strings.Contains(out, "access-") || strings.Contains(out, "refresh-") {
			t.Errorf("%s shows a token: %s", op, out)
		}
	}

	// Without a login on the website, with a token.
	b.post("/settings/disconnect", "service", "gitlab").is(200).has("Disconnected Octo-Cat")
	b.post("/settings/connect", "service", "gitlab", "token", "wrong").is(422).has("refuses the access token")
	f.tokens["personal"] = true
	b.post("/settings/connect", "service", "gitlab", "token", "personal").is(200).has("<strong>Octo-Cat</strong> at GitLab")
	s.push("tools", 2, store.Succeeded)
}

// push pushes to a mirror and waits.
func (s *site) push(flake string, id int64, want store.Status) {
	s.t.Helper()
	j, err := s.app.PushMirror(s.ctx, app.PushRequest{Flake: flake, ID: id})
	if err != nil {
		s.t.Fatal(err)
	}
	if v, err := s.app.GetJob(s.ctx, app.JobRequest{ID: j.ID, Wait: 60, Tail: -1}); err != nil || v.Status != want {
		s.t.Fatalf("push: %v %+v", err, v)
	}
}

func refs(t *testing.T, f *forge, repo string) string {
	t.Helper()
	out, _ := exec.Command("git", "--git-dir="+filepath.Join(f.dir, "Octo-Cat", repo+".git"), "for-each-ref").CombinedOutput()
	return string(out)
}
