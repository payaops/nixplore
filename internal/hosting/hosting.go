// Package hosting talks to GitHub, GitLab and Codeberg on behalf of a person:
// it lets them log in there, and creates repositories in their account. With
// Google and Microsoft it only lets them log in.
package hosting

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// ID names a service.
type ID string

// The services.
const (
	GitHub    ID = "github"
	GitLab    ID = "gitlab"
	Codeberg  ID = "codeberg"
	Google    ID = "google"
	Microsoft ID = "microsoft"
)

// Service is a website where people have accounts.
type Service struct {
	ID    ID
	Title string
	Web   string // address of the website
	API   string
	// Tokens is the address that gives out tokens, when it is not the website.
	Tokens string
	Repos  bool // it has git repositories
	Login  bool // people can log in to nixplore with their account there
	// TokenPage is where a person creates an access token, and TokenRights is
	// what the token needs.
	TokenPage   string
	TokenRights string
	// Apps is where the login of nixplore is registered.
	Apps string
	// HTTP is used for requests instead of the usual client, for tests.
	HTTP *http.Client

	authorize, token string // paths on the website
	identify, mirror string // scopes: to know who it is, and to push
	user             string // name for git when it sends a token; empty for the name of the account
}

// Services lists all services.
func Services() []*Service {
	return []*Service{
		{ID: GitHub, Title: "GitHub", Web: "https://github.com", API: "https://api.github.com", Repos: true, Login: true,
			TokenPage: "https://github.com/settings/tokens/new?scopes=repo&description=nixplore", TokenRights: "the scope repo",
			Apps:      "https://github.com/settings/developers",
			authorize: "/login/oauth/authorize", token: "/login/oauth/access_token", identify: "read:user user:email", mirror: "repo", user: "x-access-token"},
		{ID: GitLab, Title: "GitLab", Web: "https://gitlab.com", API: "https://gitlab.com/api/v4", Repos: true,
			TokenPage: "https://gitlab.com/-/user_settings/personal_access_tokens?name=nixplore&scopes=api", TokenRights: "the scope api",
			Apps:      "https://gitlab.com/-/user_settings/applications",
			authorize: "/oauth/authorize", token: "/oauth/token", identify: "read_user", mirror: "api", user: "oauth2"},
		// Codeberg has no scopes, a login gives access to the whole account.
		{ID: Codeberg, Title: "Codeberg", Web: "https://codeberg.org", API: "https://codeberg.org/api/v1", Repos: true,
			TokenPage: "https://codeberg.org/user/settings/applications", TokenRights: "the permissions repository and user, both read and write",
			Apps:      "https://codeberg.org/user/settings/applications",
			authorize: "/login/oauth/authorize", token: "/login/oauth/access_token"},
		{ID: Google, Title: "Google", Web: "https://accounts.google.com", API: "https://openidconnect.googleapis.com/v1", Tokens: "https://oauth2.googleapis.com", Login: true,
			Apps:      "https://console.cloud.google.com/apis/credentials",
			authorize: "/o/oauth2/v2/auth", token: "/token", identify: "openid email profile"},
		{ID: Microsoft, Title: "Microsoft", Web: "https://login.microsoftonline.com", API: "https://graph.microsoft.com/oidc", Login: true,
			Apps:      "https://entra.microsoft.com",
			authorize: "/common/oauth2/v2.0/authorize", token: "/common/oauth2/v2.0/token", identify: "openid email profile"},
	}
}

// Client is how nixplore is registered at a service.
type Client struct{ ID, Secret string }

// Token gives access to an account.
type Token struct {
	Access  string
	Refresh string    // empty when the token does not expire
	Expires time.Time // zero when it does not
}

// Account is a person at a service.
type Account struct {
	ID    string // never changes, unlike the login
	Login string
}

var client = &http.Client{Timeout: 20 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error {
	return http.ErrUseLastResponse // requests carry secrets
}}

// AuthorizeURL is the page that asks a person to log in. push asks for the
// right to create repositories and to push. verifier is a random secret that
// Exchange needs again.
func (s *Service) AuthorizeURL(c Client, redirect, state, verifier string, push bool) string {
	sum := sha256.Sum256([]byte(verifier))
	q := url.Values{"client_id": {c.ID}, "redirect_uri": {redirect}, "response_type": {"code"}, "state": {state},
		"code_challenge": {base64.RawURLEncoding.EncodeToString(sum[:])}, "code_challenge_method": {"S256"}}
	scope := s.identify
	if push && s.Repos {
		scope = s.mirror
	}
	if !s.Repos {
		q.Set("prompt", "select_account") // many people have several
	}
	if scope != "" {
		q.Set("scope", scope)
	}
	return s.Web + s.authorize + "?" + q.Encode()
}

// Exchange turns the code that a login ends with into a token.
func (s *Service) Exchange(ctx context.Context, c Client, redirect, code, verifier string) (Token, error) {
	return s.grant(ctx, c, url.Values{"grant_type": {"authorization_code"}, "code": {code}, "redirect_uri": {redirect}, "code_verifier": {verifier}})
}

// Renew replaces a token that expires. The old refresh token stops working.
func (s *Service) Renew(ctx context.Context, c Client, refresh string) (Token, error) {
	return s.grant(ctx, c, url.Values{"grant_type": {"refresh_token"}, "refresh_token": {refresh}})
}

func (s *Service) grant(ctx context.Context, c Client, form url.Values) (Token, error) {
	form.Set("client_id", c.ID)
	form.Set("client_secret", c.Secret)
	host := s.Tokens
	if host == "" {
		host = s.Web
	}
	r, err := http.NewRequestWithContext(ctx, http.MethodPost, host+s.token, strings.NewReader(form.Encode()))
	if err != nil {
		return Token{}, err
	}
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	var out struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
		ExpiresIn    int64  `json:"expires_in"`
		Error        string `json:"error"`
		Description  string `json:"error_description"`
	}
	code, body, err := s.send(r)
	if err != nil {
		return Token{}, err
	}
	// GitHub reports errors with the status 200.
	if err := json.Unmarshal(body, &out); err != nil || out.AccessToken == "" {
		why := out.Description
		if why == "" {
			why = out.Error
		}
		if why == "" {
			why = "status " + strconv.Itoa(code)
		}
		return Token{}, fmt.Errorf("%s refuses the login: %s", s.Title, why)
	}
	t := Token{Access: out.AccessToken, Refresh: out.RefreshToken}
	if out.ExpiresIn > 0 {
		t.Expires = time.Now().Add(time.Duration(out.ExpiresIn) * time.Second)
	}
	return t, nil
}

// ErrLogin is returned when a token is not valid (any more) or may do too
// little.
var ErrLogin = errors.New("the access token does not work")

// ErrTaken is returned when a repository exists already.
var ErrTaken = errors.New("the repository exists already")

func (s *Service) send(r *http.Request) (int, []byte, error) {
	r.Header.Set("Accept", "application/json")
	r.Header.Set("User-Agent", "nixplore")
	c := client
	if s.HTTP != nil {
		c = s.HTTP
	}
	res, err := c.Do(r)
	if err != nil {
		if r.Context().Err() != nil {
			return 0, nil, r.Context().Err()
		}
		return 0, nil, fmt.Errorf("%s cannot be reached", s.Title)
	}
	defer res.Body.Close()
	body, err := io.ReadAll(io.LimitReader(res.Body, 4<<20))
	if err != nil {
		return 0, nil, fmt.Errorf("%s stopped answering", s.Title)
	}
	return res.StatusCode, body, nil
}

// call uses the API.
func (s *Service) call(ctx context.Context, token, method, path string, in, out any) error {
	var body io.Reader
	if in != nil {
		data, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(data)
	}
	r, err := http.NewRequestWithContext(ctx, method, s.API+path, body)
	if err != nil {
		return err
	}
	r.Header.Set("Authorization", "Bearer "+token)
	if in != nil {
		r.Header.Set("Content-Type", "application/json")
	}
	code, data, err := s.send(r)
	if err != nil {
		return err
	}
	text := strings.ToLower(string(data))
	switch {
	case code >= 200 && code < 300:
		if err := json.Unmarshal(data, out); err != nil {
			return fmt.Errorf("%s sent an answer that nixplore does not understand", s.Title)
		}
		return nil
	case code == http.StatusUnauthorized || code == http.StatusForbidden && !strings.Contains(text, "rate limit"):
		return ErrLogin
	case code == http.StatusConflict, strings.Contains(text, "already exists"), strings.Contains(text, "already been taken"):
		return ErrTaken
	}
	return fmt.Errorf("%s answers with status %d: %s", s.Title, code, reason(data))
}

// reason finds the message in an error of the API.
func reason(data []byte) string {
	var out struct {
		Message json.RawMessage
		Errors  []struct{ Message string }
	}
	text := ""
	if json.Unmarshal(data, &out) == nil {
		if json.Unmarshal(out.Message, &text) != nil {
			text = string(out.Message) // GitLab sends an object with the fields
		}
		for _, e := range out.Errors {
			if e.Message != "" {
				text += "; " + e.Message
			}
		}
	}
	if text == "" {
		return "no reason given"
	}
	if r := []rune(text); len(r) > 300 {
		text = string(r[:300]) + "…"
	}
	return text
}

// person is the answer of OpenID Connect to the question who somebody is.
type person struct {
	Sub      string `json:"sub"`
	Name     string `json:"name"`
	Email    string `json:"email"`
	Verified bool   `json:"email_verified"`
	Domain   string `json:"hd"` // Google: the organisation that manages the account
}

func (s *Service) person(ctx context.Context, token string) (person, error) {
	var p person
	err := s.call(ctx, token, http.MethodGet, "/userinfo", nil, &p)
	if err == nil && p.Sub == "" {
		err = fmt.Errorf("%s does not say whose account it is", s.Title)
	}
	return p, err
}

// Who tells whose token it is.
func (s *Service) Who(ctx context.Context, token string) (Account, error) {
	if !s.Repos {
		p, err := s.person(ctx, token)
		if err != nil {
			return Account{}, err
		}
		a := Account{ID: p.Sub, Login: p.Email}
		if a.Login == "" {
			a.Login = p.Name
		}
		if a.Login == "" {
			a.Login = s.Title + " account"
		}
		return a, nil
	}
	var u struct {
		ID       int64
		Login    string // GitHub and Codeberg
		Username string // GitLab, and Codeberg as well
	}
	if err := s.call(ctx, token, http.MethodGet, "/user", nil, &u); err != nil {
		return Account{}, err
	}
	if u.Login == "" {
		u.Login = u.Username
	}
	if u.ID == 0 || u.Login == "" {
		return Account{}, fmt.Errorf("%s does not say whose account it is", s.Title)
	}
	return Account{ID: strconv.FormatInt(u.ID, 10), Login: u.Login}, nil
}

// Emails lists the addresses that certainly belong to the person, the primary
// one first.
func (s *Service) Emails(ctx context.Context, token string) ([]string, error) {
	switch s.ID {
	case Microsoft:
		// The administrator of any organisation there can enter any address for
		// its members, so it proves nothing.
		return nil, nil
	case Google:
		p, err := s.person(ctx, token)
		if err != nil {
			return nil, err
		}
		// Google only knows about the present owner of an address that it
		// manages itself.
		if p.Verified && (p.Domain != "" || strings.HasSuffix(strings.ToLower(p.Email), "@gmail.com")) {
			return []string{p.Email}, nil
		}
		return nil, nil
	}
	var l []struct {
		Email             string
		Primary, Verified bool
	}
	if err := s.call(ctx, token, http.MethodGet, "/user/emails", nil, &l); err != nil {
		return nil, err
	}
	var out []string
	for _, e := range l {
		switch {
		case !e.Verified:
		case e.Primary:
			out = append([]string{e.Email}, out...)
		default:
			out = append(out, e.Email)
		}
	}
	return out, nil
}

var repoName = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._-]{0,99}$`)

// ValidName reports whether all services accept a name for a repository.
func ValidName(name string) bool {
	return repoName.MatchString(name) && !strings.HasSuffix(name, ".git") && !strings.HasSuffix(name, ".")
}

// Create makes an empty repository in the account of a person and returns its
// address.
func (s *Service) Create(ctx context.Context, token, name, description string, public bool) (string, error) {
	in, path := map[string]any{"name": name, "description": description, "private": !public}, "/user/repos"
	if s.ID == GitLab {
		in = map[string]any{"name": name, "path": name, "description": description, "visibility": "private"}
		if path = "/projects"; public {
			in["visibility"] = "public"
		}
	} else if s.ID == Codeberg {
		in["default_branch"] = "main"
	}
	var out struct {
		FullName string `json:"full_name"`
		Path     string `json:"path_with_namespace"` // GitLab
	}
	if err := s.call(ctx, token, http.MethodPost, path, in, &out); err != nil {
		return "", err
	}
	if out.FullName == "" {
		out.FullName = out.Path
	}
	if out.FullName == "" {
		return "", fmt.Errorf("%s does not say where the repository is", s.Title)
	}
	return s.Web + "/" + out.FullName + ".git", nil
}

// GitUser is the user name that git sends along with a token.
func (s *Service) GitUser(login string) string {
	if s.user == "" {
		return login
	}
	return s.user
}

// Hosts reports whether the address of a repository belongs to the service.
func (s *Service) Hosts(address string) bool { return s.Repos && strings.HasPrefix(address, s.Web+"/") }
