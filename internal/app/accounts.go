package app

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"nixplore/internal/mail"
	"nixplore/internal/secret"
	"nixplore/internal/store"
)

func init() {
	register(Op{Name: "whoami", Title: "Show your account", Group: "Accounts", Use: "account show", Idempotent: true,
		Description: "Shows who you are and what you may do on this server."}, (*App).WhoAmI)
	register(Op{Name: "update_account", Title: "Change your account", Group: "Accounts", Use: "account update", Scope: store.WriteScope, Account: true, Idempotent: true,
		Description: "Changes your password, the name and address in the commits of your releases, or the theme of the website."}, (*App).UpdateAccount)
	register(Op{Name: "list_tokens", Title: "List access tokens", Group: "Accounts", Use: "token list", Account: true, Idempotent: true,
		Description: "Lists your access tokens."}, (*App).ListTokens)
	register(Op{Name: "create_token", Title: "Create an access token", Group: "Accounts", Use: "token create NAME", Scope: store.WriteScope, Account: true,
		Description: "Creates a token for the API, git, the command line or an agent. It is shown only once."}, (*App).CreateToken)
	register(Op{Name: "revoke_token", Title: "Revoke an access token", Group: "Accounts", Use: "token revoke ID", Scope: store.WriteScope, Account: true, Destructive: true,
		Description: "Deletes a token, it stops working at once."}, (*App).RevokeToken)
	register(Op{Name: "list_users", Title: "List accounts", Group: "Accounts", Use: "user list", Scope: store.AdminScope, Account: true, Idempotent: true,
		Description: "Lists the accounts of this server."}, (*App).ListUsers)
	register(Op{Name: "create_user", Title: "Create an account", Group: "Accounts", Use: "user create NAME", Scope: store.AdminScope, Account: true,
		Description: "Creates an account. Without a password nixplore makes one up and shows it once."}, (*App).CreateUser)
	register(Op{Name: "update_user", Title: "Change an account", Group: "Accounts", Use: "user update NAME", Scope: store.AdminScope, Account: true, Idempotent: true,
		Description: "Changes the role, the password or the limit for builds of an account."}, (*App).UpdateUser)
	register(Op{Name: "delete_user", Title: "Delete an account", Group: "Accounts", Use: "user delete NAME", Scope: store.AdminScope, Account: true, Destructive: true,
		Description: "Deletes an account with all of its flakes and releases."}, (*App).DeleteUser)
}

// Reserved names cannot be used for accounts, they are pages of the site.
var Reserved = map[string]bool{"api": true, "s": true, "static": true, "new": true, "packages": true, "options": true, "hardware": true, "flakes": true, "explore": true,
	"wizards": true, "jobs": true, "settings": true, "login": true, "logout": true, "setup": true, "mcp": true, "install.sh": true, "install": true, "docs": true, "admin": true,
	"i": true, "ui": true, "search": true, "help": true, "about": true, "import": true, "account": true, "favicon.ico": true, "robots.txt": true, "healthz": true, "disks": true, "images": true}

var userName = regexp.MustCompile(`^[a-z0-9]([a-z0-9_-]{0,37}[a-z0-9])?$`)

func checkUserName(name string) error {
	if !userName.MatchString(name) {
		return &Problem{Code: Invalid, Message: "a user name consists of lowercase letters, digits, dashes and underscores", Fields: map[string]string{"name": "lowercase letters, digits, dashes and underscores"}}
	}
	if Reserved[name] {
		return &Problem{Code: Conflict, Message: name + " is a reserved name", Fields: map[string]string{"name": "reserved"}}
	}
	return nil
}

func checkPassword(p string) error {
	if len([]rune(p)) < 10 {
		return &Problem{Code: Invalid, Message: "the password needs at least 10 characters", Fields: map[string]string{"password": "at least 10 characters"}}
	}
	return nil
}

// Me is the current account.
type Me struct {
	*store.User
	Scope    store.Scope `json:"scope" jsonschema:"what this login may do"`
	CanBuild bool        `json:"can_build" jsonschema:"whether Nix can be used on this machine"`
	Nix      string      `json:"nix,omitempty" jsonschema:"version of Nix on this machine, for administrators"`
	SSHKey   string      `json:"ssh_key,omitempty" jsonschema:"public key for logins to machines over SSH; add it to ~/.ssh/authorized_keys there"`
	BuildsOn string      `json:"builds_on,omitempty" jsonschema:"what each build runs on, when that is not this machine"`
	Version  string      `json:"nixplore"`
}

// WhoAmI shows the current account.
func (a *App) WhoAmI(ctx context.Context, _ none) (*Me, error) {
	x := ActorFrom(ctx)
	if x.User == nil {
		return nil, problem(Unauthorized, "you are not logged in")
	}
	m := &Me{User: x.User, Scope: x.Scope, Version: Version}
	if x.User.IsAdmin() {
		m.Nix = a.Nix.Version(ctx)
	}
	m.CanBuild = a.canNix() && x.Allowed(store.BuildScope)
	if a.Builds != nil {
		m.BuildsOn = a.Builds.Title()
	}
	if !x.Local && x.Allowed(store.BuildScope) { // others cannot deploy, and the person here uses their own keys
		var err error
		if _, m.SSHKey, err = a.identity(x.User); err != nil {
			return nil, err
		}
	}
	return m, nil
}

// AccountRequest changes the current account.
type AccountRequest struct {
	OldPassword string      `json:"old_password,omitempty" jsonschema:"needed to change the password"`
	Password    string      `json:"password,omitempty" jsonschema:"new password"`
	GitName     string      `json:"git_name,omitempty" jsonschema:"name in the commits of releases"`
	GitEmail    string      `json:"git_email,omitempty" jsonschema:"email address in the commits of releases, visible to everybody who sees them"`
	Theme       string      `json:"theme,omitempty" jsonschema:"theme of the website: system for one by day and one by night, whichever mode your computer is in, or one of the themes that day_theme lists for all the time"`
	DayTheme    store.Theme `json:"day_theme,omitempty" jsonschema:"theme by day, when theme is system"`
	NightTheme  store.Theme `json:"night_theme,omitempty" jsonschema:"theme by night, when theme is system"`
}

func themeNames() []any {
	var out []any
	for _, t := range store.Themes {
		out = append(out, string(t))
	}
	return out
}

// UpdateAccount changes the current account.
func (a *App) UpdateAccount(ctx context.Context, in AccountRequest) (*store.User, error) {
	x := ActorFrom(ctx)
	u := *x.User
	if in.Password != "" {
		if u.Password == "" && x.Scope != store.AdminScope {
			return nil, problem(Forbidden, "this access token is limited to %q, but a password gives access to the whole account. Set it on the website", x.Scope)
		}
		if u.Password != "" && !secret.CheckPassword(in.OldPassword, u.Password) {
			return nil, &Problem{Code: Invalid, Message: "the old password is wrong", Fields: map[string]string{"old_password": "wrong"}}
		}
		if err := checkPassword(in.Password); err != nil {
			return nil, err
		}
		h, err := secret.HashPassword(in.Password)
		if err != nil {
			return nil, err
		}
		u.Password = h
	}
	if in.GitName != "" {
		u.GitName = strings.TrimSpace(in.GitName)
	}
	if in.GitEmail != "" {
		if strings.Count(in.GitEmail, "@") != 1 || strings.ContainsAny(in.GitEmail, " <>\n") {
			return nil, &Problem{Code: Invalid, Message: "that is not an email address", Fields: map[string]string{"git_email": "not an email address"}}
		}
		u.GitEmail = in.GitEmail
	}
	for _, x := range []struct {
		field string
		value store.Theme
		to    *store.Theme
	}{{"theme", store.Theme(in.Theme), &u.Theme}, {"day_theme", in.DayTheme, &u.Day}, {"night_theme", in.NightTheme, &u.Night}} {
		switch {
		case x.value == "":
		case x.field == "theme" && x.value == "system":
			*x.to = ""
		case !x.value.Valid():
			known := strings.Trim(strings.Join(strings.Fields(fmt.Sprint(store.Themes)), ", "), "[]")
			if x.field == "theme" {
				known = "system, " + known
			}
			return nil, &Problem{Code: Invalid, Message: fmt.Sprintf("there is no theme %q, expected one of: %s", x.value, known), Fields: map[string]string{x.field: "unknown"}}
		default:
			*x.to = x.value
		}
	}
	if err := a.Store.UpdateUser(ctx, &u); err != nil || in.Password == "" {
		return &u, err
	}
	// Whoever knew the old password is logged out. The website starts a new
	// session for the browser that changed it.
	return &u, a.Store.DeleteSessions(ctx, u.ID, "")
}

// TokenList lists tokens.
type TokenList struct {
	Tokens []store.Token `json:"tokens"`
}

// ListTokens lists access tokens.
func (a *App) ListTokens(ctx context.Context, _ none) (*TokenList, error) {
	l, err := a.Store.Tokens(ctx, ActorFrom(ctx).User.ID)
	return &TokenList{l}, err
}

// TokenRequest describes a token.
type TokenRequest struct {
	Name  string      `json:"name" jsonschema:"what it is for"`
	Scope store.Scope `json:"scope,omitempty" jsonschema:"read: see your flakes; write (default): change them; build: also run Nix and deploy; admin: the whole account with its email address and password. No token can do more than its account"`
}

// NewToken is a fresh token.
type NewToken struct {
	store.Token
	Secret string `json:"token" jsonschema:"the token itself, it cannot be shown again"`
}

// TokenPrefix marks access tokens, so that they are recognised when they leak.
const TokenPrefix = "nxp_"

// CreateToken creates an access token.
func (a *App) CreateToken(ctx context.Context, in TokenRequest) (*NewToken, error) {
	x := ActorFrom(ctx)
	if in.Scope == "" {
		in.Scope = store.WriteScope
	}
	if !slices.Contains(store.Scopes, in.Scope) {
		return nil, problem(Invalid, "scope must be read, write, build or admin")
	}
	if rank(in.Scope) > rank(x.Scope) {
		return nil, problem(Forbidden, "a token cannot do more than the one it is created with")
	}
	s := secret.Token(TokenPrefix)
	t, err := a.Store.CreateToken(ctx, x.User.ID, strings.TrimSpace(in.Name), secret.Digest(s), in.Scope)
	return &NewToken{t, s}, err
}

// TokenRef names a token.
type TokenRef struct {
	ID int64 `json:"id" jsonschema:"number of the token, see list_tokens"`
}

// RevokeToken deletes a token.
func (a *App) RevokeToken(ctx context.Context, in TokenRef) (Done, error) {
	err := a.Store.DeleteToken(ctx, ActorFrom(ctx).User.ID, in.ID)
	if errors.Is(err, store.ErrNotFound) {
		return Done{}, problem(NotFound, "there is no token %d", in.ID)
	}
	return Done{"Revoked"}, err
}

// UserList lists accounts.
type UserList struct {
	Users []*store.User `json:"users"`
}

// ListUsers lists accounts.
func (a *App) ListUsers(ctx context.Context, _ none) (*UserList, error) {
	l, err := a.Store.Users(ctx)
	return &UserList{l}, err
}

// UserRequest describes an account.
type UserRequest struct {
	Name     string     `json:"name" jsonschema:"lowercase letters, digits, dashes and underscores"`
	Role     store.Role `json:"role,omitempty" jsonschema:"member: edits and shares flakes; builder (default): also runs Nix on the server; admin: also manages accounts"`
	Email    string     `json:"email,omitempty" jsonschema:"address for logging in with a link, when the server sends messages; also finds the account when the person logs in with GitHub or Google"`
	Password string     `json:"password,omitempty" jsonschema:"at least 10 characters; made up when it is missing"`
	Minutes  *int       `json:"minutes_per_day,omitempty" jsonschema:"minutes of builds in 24 hours: 0 for the limit of the server, -1 for no limit"`
}

// UserResult is an account with a made up password.
type UserResult struct {
	*store.User
	Password string `json:"password,omitempty" jsonschema:"set when nixplore made the password up"`
}

// CreateUser creates an account.
func (a *App) CreateUser(ctx context.Context, in UserRequest) (*UserResult, error) {
	if in.Role == "" {
		in.Role = store.Builder
	}
	if err := checkUserName(in.Name); err != nil {
		return nil, err
	}
	if !slices.Contains(store.Roles, in.Role) {
		return nil, problem(Invalid, "role must be member, builder or admin")
	}
	if err := a.checkEmail(ctx, &in, 0); err != nil {
		return nil, err
	}
	shown := ""
	if in.Password == "" {
		in.Password = secret.Token("")[:20]
		shown = in.Password
	}
	if err := checkPassword(in.Password); err != nil {
		return nil, err
	}
	h, err := secret.HashPassword(in.Password)
	if err != nil {
		return nil, err
	}
	u, err := a.Store.CreateUser(ctx, in.Name, h, in.Role)
	if errors.Is(err, store.ErrExists) {
		return nil, &Problem{Code: Conflict, Message: "the name " + in.Name + " is taken", Fields: map[string]string{"name": "taken"}}
	}
	if err == nil && (in.Email != "" || in.Minutes != nil) {
		u.Email = in.Email
		if in.Minutes != nil {
			u.Minutes = max(-1, *in.Minutes)
		}
		if err := a.Store.UpdateUser(ctx, u); err != nil {
			return nil, errors.Join(emailTaken(err), a.Store.DeleteUser(ctx, u.ID))
		}
	}
	return &UserResult{u, shown}, err
}

// checkEmail puts the address of an account into its normal form and makes
// sure that no other account has it.
func (a *App) checkEmail(ctx context.Context, in *UserRequest, id int64) error {
	if in.Email == "" {
		return nil
	}
	var ok bool
	if in.Email, ok = mail.Normal(in.Email); !ok {
		return errBadEmail
	}
	u, err := a.Store.UserByEmail(ctx, in.Email)
	if errors.Is(err, store.ErrNotFound) {
		return nil
	}
	if err == nil && u.ID != id {
		return emailTaken(store.ErrExists)
	}
	return err
}

func (a *App) user(ctx context.Context, name string) (*store.User, error) {
	u, err := a.Store.User(ctx, name)
	if errors.Is(err, store.ErrNotFound) {
		return nil, problem(NotFound, "there is no account %s", name)
	}
	return u, err
}

// lastAdmin keeps people from locking themselves out.
func (a *App) lastAdmin(ctx context.Context, u *store.User) error {
	l, err := a.Store.Users(ctx)
	if err != nil {
		return err
	}
	for _, x := range l {
		if x.IsAdmin() && x.ID != u.ID {
			return nil
		}
	}
	return problem(Rejected, "%s is the only administrator", u.Name)
}

// UpdateUser changes an account.
func (a *App) UpdateUser(ctx context.Context, in UserRequest) (*store.User, error) {
	u, err := a.user(ctx, in.Name)
	if err != nil {
		return nil, err
	}
	if err := a.checkEmail(ctx, &in, u.ID); err != nil {
		return nil, err
	}
	if in.Email != "" {
		u.Email = in.Email
	}
	if in.Minutes != nil {
		u.Minutes = max(-1, *in.Minutes)
	}
	if in.Role != "" && in.Role != u.Role {
		if !slices.Contains(store.Roles, in.Role) {
			return nil, problem(Invalid, "role must be member, builder or admin")
		}
		if u.IsAdmin() {
			if err := a.lastAdmin(ctx, u); err != nil {
				return nil, err
			}
		}
		u.Role = in.Role
	}
	if in.Password != "" {
		if err := checkPassword(in.Password); err != nil {
			return nil, err
		}
		if u.Password, err = secret.HashPassword(in.Password); err != nil {
			return nil, err
		}
		if err := a.Store.DeleteSessions(ctx, u.ID, ""); err != nil {
			return nil, err
		}
	}
	return u, emailTaken(a.Store.UpdateUser(ctx, u))
}

// UserRef names an account.
type UserRef struct {
	Name string `json:"name" jsonschema:"name of the account"`
}

// DeleteUser deletes an account.
func (a *App) DeleteUser(ctx context.Context, in UserRef) (Done, error) {
	u, err := a.user(ctx, in.Name)
	if err != nil {
		return Done{}, err
	}
	if u.IsAdmin() {
		if err := a.lastAdmin(ctx, u); err != nil {
			return Done{}, err
		}
	}
	flakes, _, err := a.Store.Flakes(ctx, store.FlakeFilter{Owner: u.ID, All: true, Limit: 100000})
	if err != nil {
		return Done{}, err
	}
	if err := a.Store.DeleteUser(ctx, u.ID); err != nil {
		return Done{}, err
	}
	for _, f := range flakes {
		err = errors.Join(err, a.removeRepo(ctx, f))
	}
	for _, file := range []string{a.keyFile(u), a.keyFile(u) + ".pub"} {
		if e := os.Remove(file); !errors.Is(e, fs.ErrNotExist) {
			err = errors.Join(err, e)
		}
	}
	return Done{"Deleted " + u.Name}, errors.Join(err, a.cleanBlobs(ctx, 0))
}

// sessionLifetime is how long a browser stays logged in.
const sessionLifetime = 30 * 24 * time.Hour

// unknownUser is a hash that no password matches in practice.
var unknownUser = sync.OnceValue(func() string {
	h, _ := secret.HashPassword(secret.Token(""))
	return h
})

// Login checks a password and returns the secret of a new session.
func (a *App) Login(ctx context.Context, name, password string) (token string, lifetime time.Duration, err error) {
	name = strings.ToLower(strings.TrimSpace(name))
	find := a.Store.User
	if strings.Contains(name, "@") {
		find = a.Store.UserByEmail
	}
	u, err := find(ctx, name)
	hash := unknownUser()
	if err == nil && u.Password != "" {
		hash = u.Password
	}
	// Unknown names take as long as wrong passwords.
	if !secret.CheckPassword(password, hash) || err != nil {
		return "", 0, problem(Unauthorized, "the name or the password is wrong")
	}
	token = secret.Token("")
	return token, sessionLifetime, a.Store.CreateSession(ctx, secret.Digest(token), u.ID, sessionLifetime)
}

// Authenticate returns the actor behind a session cookie or an access token.
func (a *App) Authenticate(ctx context.Context, credential string) (Actor, error) {
	if strings.HasPrefix(credential, TokenPrefix) {
		u, scope, err := a.Store.TokenUser(ctx, secret.Digest(credential))
		if err != nil {
			return Actor{}, problem(Unauthorized, "the access token is not valid")
		}
		return Actor{User: u, Scope: scope}, nil
	}
	u, err := a.Store.SessionUser(ctx, secret.Digest(credential))
	if err != nil {
		return Actor{}, problem(Unauthorized, "log in first")
	}
	return Actor{User: u, Scope: store.AdminScope}, nil
}
