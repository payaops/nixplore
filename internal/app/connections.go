package app

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"nixplore/internal/hosting"
	"nixplore/internal/repo"
	"nixplore/internal/store"
)

func init() {
	register(Op{Name: "list_connections", Title: "List connected accounts", Group: "Accounts", Use: "account connections", Account: true, Idempotent: true,
		Description: "Lists your accounts at GitHub, GitLab and Codeberg that nixplore may push releases to, and those at other services that you log in with."}, (*App).ListConnections)
	register(Op{Name: "connect_account", Title: "Connect an account at GitHub, GitLab or Codeberg", Group: "Accounts", Use: "account connect SERVICE", Scope: store.WriteScope, Account: true, Open: true,
		Description: "Connects your account at a service with an access token from there, so that nixplore can create repositories in it and push releases. " +
			"On the website it also works without a token, when the administrator has set that up."}, (*App).ConnectAccount)
	register(Op{Name: "disconnect_account", Title: "Disconnect an account", Group: "Accounts", Use: "account disconnect SERVICE", Scope: store.WriteScope, Account: true, Destructive: true,
		Description: "Forgets the login of a connected account. Mirrors in that account are not pushed any more until it is connected again; the repositories stay."}, (*App).DisconnectAccount)
	register(Op{Name: "create_mirror", Title: "Create a repository as a mirror", Group: "Sharing", Use: "mirror create FLAKE SERVICE", Scope: store.WriteScope, Open: true,
		Description: "Creates an empty repository in the connected account of the owner at github, gitlab or codeberg, and adds it as a mirror that releases are pushed to. " +
			"The account has to be connected first, in the settings of the website or with: nixplore account connect SERVICE"}, (*App).CreateMirror)
}

// Connection is an account at another service.
type Connection struct {
	Service hosting.ID `json:"service"`
	Title   string     `json:"title"`
	Login   string     `json:"login,omitempty" jsonschema:"name of the account there, empty when none is connected"`
	Mirrors bool       `json:"mirrors" jsonschema:"the service has repositories; the others are only for logging in"`
	Push    bool       `json:"push" jsonschema:"nixplore may create repositories and push"`
	SignIn  bool       `json:"sign_in,omitempty" jsonschema:"the account can be used to log in to nixplore"`
	Web     bool       `json:"web,omitempty" jsonschema:"it can be connected on the website without a token"`

	TokenPage   string `json:"token_page,omitempty" jsonschema:"where to create an access token"`
	TokenRights string `json:"token_rights,omitempty" jsonschema:"what the token has to allow"`
}

// ConnectionList has an entry for every service.
type ConnectionList struct {
	Connections []Connection `json:"connections"`
}

func (a *App) anyService(id hosting.ID) (*hosting.Service, error) {
	var all []string
	for _, s := range a.Hosting {
		if s.ID == id {
			return s, nil
		}
		all = append(all, string(s.ID))
	}
	return nil, &Problem{Code: Invalid, Message: "the service has to be one of: " + strings.Join(all, ", "), Fields: map[string]string{"service": "one of: " + strings.Join(all, ", ")}}
}

// service finds a service with repositories.
func (a *App) service(id hosting.ID) (*hosting.Service, error) {
	if s, err := a.anyService(id); err == nil && s.Repos {
		return s, nil
	}
	return nil, &Problem{Code: Invalid, Message: "the service has to be github, gitlab or codeberg", Fields: map[string]string{"service": "github, gitlab or codeberg"}}
}

func (a *App) connection(s *hosting.Service, c store.Connection) Connection {
	_, web := a.Clients[s.ID]
	return Connection{Service: s.ID, Title: s.Title, Login: c.Login, Mirrors: s.Repos, Push: c.Token != "", SignIn: c.SignIn, Web: web, TokenPage: s.TokenPage, TokenRights: s.TokenRights}
}

// ListConnections lists the connected accounts.
func (a *App) ListConnections(ctx context.Context, _ none) (*ConnectionList, error) {
	have, err := a.Store.Connections(ctx, ActorFrom(ctx).User.ID)
	if err != nil {
		return nil, err
	}
	out := &ConnectionList{}
	for _, s := range a.Hosting {
		c := store.Connection{}
		if i := slices.IndexFunc(have, func(c store.Connection) bool { return c.Service == string(s.ID) }); i >= 0 {
			c = have[i]
		}
		if !s.Repos && !a.CanSignIn(s.ID) && c.Login == "" {
			continue // of no use here
		}
		out.Connections = append(out.Connections, a.connection(s, c))
	}
	return out, nil
}

// ConnectRequest connects an account.
type ConnectRequest struct {
	Service hosting.ID `json:"service" jsonschema:"github, gitlab or codeberg"`
	Token   string     `json:"token,omitempty" jsonschema:"access token from the service that may create repositories and push; @file or @- keeps it out of the history of the shell"`
}

// ConnectAccount connects an account with an access token.
func (a *App) ConnectAccount(ctx context.Context, in ConnectRequest) (*Connection, error) {
	s, err := a.service(in.Service)
	if err != nil {
		return nil, err
	}
	in.Token = strings.TrimSpace(in.Token)
	if in.Token == "" || strings.ContainsAny(in.Token, " \r\n") {
		return nil, &Problem{Code: Invalid, Message: "an access token of " + s.Title + " is needed. Create one with " + s.TokenRights + " at " + s.TokenPage, Fields: map[string]string{"token": "required"}}
	}
	who, err := s.Who(ctx, in.Token)
	if err != nil {
		return nil, refused(s, err)
	}
	user := ActorFrom(ctx).User.ID
	c := store.Connection{Service: string(s.ID), Subject: who.ID, Login: who.Login, Token: in.Token}
	switch old, err := a.Store.Connection(ctx, user, c.Service); {
	case errors.Is(err, store.ErrNotFound):
	case err != nil:
		return nil, err
	case old.SignIn && old.Subject != c.Subject:
		return nil, problem(Conflict, "you log in to nixplore with the %s account %s, but this token belongs to %s. Disconnect %s first", s.Title, old.Login, c.Login, old.Login)
	default:
		// A token does not prove that the account is theirs, only a login does.
		c.SignIn = old.SignIn
	}
	if err := a.Store.Connect(ctx, user, c); err != nil {
		return nil, err
	}
	out := a.connection(s, c)
	return &out, nil
}

// ConnectWith connects an account after a login on the website of a service.
func (a *App) ConnectWith(ctx context.Context, id hosting.ID, redirect, code, verifier string) (*Connection, error) {
	x := ActorFrom(ctx)
	if err := x.require(store.WriteScope); err != nil {
		return nil, err
	}
	s, t, who, err := a.identify(ctx, id, redirect, code, verifier)
	if err != nil {
		return nil, err
	}
	c := store.Connection{Service: string(id), Subject: who.ID, Login: who.Login, Token: t.Access, Refresh: t.Refresh, Expires: t.Expires, SignIn: s.Login}
	if !s.Repos {
		c.Token, c.Refresh, c.Expires = "", "", time.Time{} // it has done its work
	}
	a.renewing.Lock() // a renewal must not put the old token back
	defer a.renewing.Unlock()
	if err := a.Store.Connect(ctx, x.User.ID, c); errors.Is(err, store.ErrExists) {
		return nil, problem(Conflict, "somebody else logs in here with the %s account %s", s.Title, who.Login)
	} else if err != nil {
		return nil, err
	}
	out := a.connection(s, c)
	return &out, nil
}

// identify finishes a login at a service.
func (a *App) identify(ctx context.Context, id hosting.ID, redirect, code, verifier string) (*hosting.Service, hosting.Token, hosting.Account, error) {
	s, err := a.anyService(id)
	if err != nil {
		return nil, hosting.Token{}, hosting.Account{}, err
	}
	t, err := s.Exchange(ctx, a.Clients[id], redirect, code, verifier)
	if err != nil {
		return nil, t, hosting.Account{}, problem(Failed, "%s", err)
	}
	who, err := s.Who(ctx, t.Access)
	return s, t, who, refused(s, err)
}

// ServiceRef names a service.
type ServiceRef struct {
	Service string `json:"service" jsonschema:"github, gitlab, codeberg, google or microsoft"`
}

// DisconnectAccount forgets a connected account.
func (a *App) DisconnectAccount(ctx context.Context, in ServiceRef) (Done, error) {
	s, err := a.anyService(hosting.ID(in.Service))
	if err != nil {
		return Done{}, err
	}
	u := ActorFrom(ctx).User
	c, err := a.Store.Connection(ctx, u.ID, string(s.ID))
	if errors.Is(err, store.ErrNotFound) {
		return Done{}, problem(NotFound, "no account at %s is connected", s.Title)
	} else if err != nil {
		return Done{}, err
	}
	all, err := a.Store.Connections(ctx, u.ID)
	if err != nil {
		return Done{}, err
	}
	another := slices.ContainsFunc(all, func(x store.Connection) bool {
		return x.SignIn && x.Service != c.Service && a.CanSignIn(hosting.ID(x.Service))
	})
	if a.Accounts && c.SignIn && !another && u.Password == "" && (u.Email == "" || a.Mail == nil) {
		return Done{}, problem(Rejected, "%s is the only way to log in to your account; set a password first", s.Title)
	}
	a.renewing.Lock()
	defer a.renewing.Unlock()
	done := "Disconnected " + c.Login + " at " + s.Title
	if c.Token != "" {
		done += ". Repositories that were made there stay, but get no new releases"
	}
	return Done{done}, a.Store.Disconnect(ctx, u.ID, c.Service)
}

// refused explains errors of a service.
func refused(s *hosting.Service, err error) error {
	switch {
	case errors.Is(err, hosting.ErrLogin):
		return problem(Failed, "%s refuses the access token: it has expired or may not do this. It needs %s", s.Title, s.TokenRights)
	case err == nil, errors.Is(err, context.Canceled):
		return err
	}
	return problem(Failed, "%s", err)
}

func notConnected(s *hosting.Service) *Problem {
	return problem(Rejected, "your %s account is not connected. Connect it in the settings of the website, or with: nixplore account connect %s", s.Title, s.ID)
}

// login returns the token of a connected account, and renews it when it is
// about to expire.
func (a *App) login(ctx context.Context, user int64, id hosting.ID) (*hosting.Service, store.Connection, error) {
	s, err := a.service(id)
	if err != nil {
		return nil, store.Connection{}, err
	}
	// Every refresh token works only once, so there is one renewal at a time.
	a.renewing.Lock()
	defer a.renewing.Unlock()
	c, err := a.Store.Connection(ctx, user, string(id))
	if errors.Is(err, store.ErrNotFound) || err == nil && c.Token == "" {
		return s, c, notConnected(s)
	}
	if err != nil || c.Expires.IsZero() || time.Until(c.Expires) > 10*time.Minute {
		return s, c, err
	}
	valid := time.Until(c.Expires) > 0
	app, ok := a.Clients[id]
	if !ok || c.Refresh == "" {
		if valid {
			return s, c, nil
		}
		return s, c, problem(Failed, "the login at %s has expired and can only be renewed by the server. Push from the website, or connect the account with a token: nixplore account connect %s", s.Title, id)
	}
	// Whoever asks may leave, but the new token has to be stored.
	ctx = context.WithoutCancel(ctx)
	t, err := s.Renew(ctx, app, c.Refresh)
	if err != nil {
		if now, e := a.Store.Connection(ctx, user, string(id)); e == nil && now.Token != c.Token {
			return s, now, nil // another process was faster
		}
		if valid {
			return s, c, nil
		}
		return s, c, problem(Failed, "%s. Connect your %s account again in the settings", err, s.Title)
	}
	c.Token, c.Expires = t.Access, t.Expires
	if t.Refresh != "" {
		c.Refresh = t.Refresh
	}
	return s, c, a.Store.Connect(ctx, user, c)
}

// connected finds the service that an address belongs to, when the account
// there is connected.
func (a *App) connected(ctx context.Context, user int64, address string) (*hosting.Service, error) {
	for _, s := range a.Hosting {
		if s.Hosts(address) {
			c, err := a.Store.Connection(ctx, user, string(s.ID))
			if errors.Is(err, store.ErrNotFound) || err == nil && c.Token == "" {
				return nil, nil
			}
			return s, err
		}
	}
	return nil, nil
}

// NewMirror describes a repository to create.
type NewMirror struct {
	Flake      string     `json:"flake" jsonschema:"name of the flake"`
	Service    hosting.ID `json:"service" jsonschema:"github, gitlab or codeberg"`
	Repository string     `json:"repository,omitempty" jsonschema:"name of the new repository, the name of the flake by default"`
	Public     bool       `json:"public,omitempty" jsonschema:"everybody can see the repository; otherwise it is private"`
	Manual     bool       `json:"manual,omitempty" jsonschema:"push only on request instead of after every release"`
}

// CreateMirror creates a repository and adds it as a mirror.
func (a *App) CreateMirror(ctx context.Context, in NewMirror) (*store.Mirror, error) {
	f, err := a.own(ctx, in.Flake)
	if err != nil {
		return nil, err
	}
	if in.Repository == "" {
		in.Repository = f.Doc.Name
	}
	if !hosting.ValidName(in.Repository) {
		return nil, &Problem{Code: Invalid, Message: "the name of a repository consists of letters, digits, dashes, dots and underscores", Fields: map[string]string{"repository": "letters, digits, dashes, dots and underscores"}}
	}
	s, c, err := a.login(ctx, f.OwnerID, in.Service)
	if err != nil {
		return nil, err
	}
	address, err := s.Create(ctx, c.Token, in.Repository, f.Doc.Description, in.Public)
	if errors.Is(err, hosting.ErrTaken) {
		return nil, &Problem{Code: Conflict, Message: c.Login + " has a repository " + in.Repository + " at " + s.Title + " already. Choose another name, or add that repository by its address", Fields: map[string]string{"repository": "taken"}}
	} else if err != nil {
		return nil, refused(s, err)
	}
	m, err := a.Store.AddMirror(ctx, f.ID, store.Mirror{URL: address, Service: string(s.ID), Auto: !in.Manual})
	if errors.Is(err, store.ErrExists) { // the repository was deleted there, and is back
		return nil, problem(Conflict, "%s is a mirror of this flake already", address)
	}
	return &m, err
}

// remote is how a mirror is reached.
func (a *App) remote(ctx context.Context, f *store.Flake, m store.Mirror) (repo.Remote, error) {
	if m.Locked {
		return repo.Remote{}, problem(Failed, "the login for %s cannot be decrypted because the key of this installation has changed. Remove the mirror and add it again", m.URL)
	}
	if m.Service == "" {
		return repo.Remote{URL: m.URL, Username: m.Username, Secret: m.Secret, Own: ActorFrom(ctx).Local && m.Secret == ""}, nil
	}
	s, c, err := a.login(ctx, f.OwnerID, hosting.ID(m.Service))
	if err != nil {
		return repo.Remote{}, err
	}
	return repo.Remote{URL: m.URL, Username: s.GitUser(c.Login), Secret: c.Token}, nil
}
