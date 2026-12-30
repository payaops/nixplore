// Package app is the application behind every interface. The web pages, the
// REST API, the command line and the MCP server all call the operations
// defined here.
package app

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/user"
	"path/filepath"
	"runtime"
	"strings"
	"sync"

	"nixplore/internal/catalog"
	"nixplore/internal/cloud"
	"nixplore/internal/forge"
	"nixplore/internal/gen"
	"nixplore/internal/hosting"
	"nixplore/internal/jobs"
	"nixplore/internal/mail"
	"nixplore/internal/model"
	"nixplore/internal/nix"
	"nixplore/internal/repo"
	"nixplore/internal/runner"
	"nixplore/internal/store"
	"nixplore/internal/wizard"
)

// Version is set when nixplore is built.
var Version = "dev"

// DefaultURL is where the server listens unless told otherwise.
const DefaultURL = "http://localhost:7474"

// Config is how an installation is set up.
type Config struct {
	Dir      string // where everything is stored
	URL      string // public address of the server
	Accounts bool   // people have to log in; otherwise everything belongs to the person at this computer
	Parallel int    // jobs at the same time

	SignUp  bool                          // people create their own accounts, by email or with an account at another service
	NewRole store.Role                    // of the accounts that people create; member when empty
	Mail    *mail.Sender                  // nil when the server sends no messages
	Clients map[hosting.ID]hosting.Client // logins at other services, as they are registered there

	Web    http.Handler  // the website, once there is one
	Builds runner.Source // makes the machines that run Nix; nil to use this one
	Limits Limits        // for everybody but administrators
}

// App is a running application.
type App struct {
	Config
	Local   string // address for this computer, while Config.URL is for others
	Store   *store.Store
	Catalog *catalog.Catalog
	Nix     *nix.Nix
	Jobs    *jobs.Manager
	Forge   *forge.Client
	Pins    *repo.Pins
	Hosting []*hosting.Service
	Clouds  []cloud.Provider

	found    findings
	mails    throttle
	blobs    sync.RWMutex // held for writing while unused uploads are removed
	releases releaseCache
	renewing sync.Mutex // held while tokens of connected accounts change
	admitted sync.Mutex // held while a job is counted and added
	keys     sync.Mutex // held while the SSH key of an account is made
	held     held
}

// DataDir is the default place for data.
func DataDir() string {
	if d := os.Getenv("NIXPLORE_DIR"); d != "" {
		return d
	}
	if d := os.Getenv("STATE_DIRECTORY"); d != "" { // systemd
		return d
	}
	if d := os.Getenv("XDG_DATA_HOME"); d != "" {
		return filepath.Join(d, "nixplore")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "nixplore-data"
	}
	return filepath.Join(home, ".local", "share", "nixplore")
}

// Open opens the data directory and creates it when necessary.
func Open(cfg Config) (*App, error) {
	if cfg.Dir == "" {
		cfg.Dir = DataDir()
	}
	dir, err := filepath.Abs(cfg.Dir)
	if err != nil {
		return nil, err
	}
	cfg.Dir = dir
	cfg.URL = strings.TrimRight(cfg.URL, "/")
	local := DefaultURL
	if cfg.URL == "" {
		cfg.URL = DefaultURL
		// The server leaves its addresses here, so that links made on the
		// command line work.
		data, _ := os.ReadFile(filepath.Join(dir, "url"))
		if u := strings.Fields(string(data)); len(u) == 2 {
			cfg.URL, local = u[0], u[1]
		}
	}
	if cfg.Parallel == 0 {
		cfg.Parallel = 2
	}
	s, err := store.Open(filepath.Join(cfg.Dir, "nixplore.db"), os.Getenv("NIXPLORE_KEY_FILE"))
	if err != nil {
		return nil, err
	}
	c, err := catalog.Open(filepath.Join(cfg.Dir, "catalog.db"))
	if err != nil {
		s.Close()
		return nil, err
	}
	a := &App{Config: cfg, Local: local, Store: s, Catalog: c, Nix: nix.Find(), Forge: &forge.Client{}, Pins: &repo.Pins{}, Hosting: hosting.Services(), Clouds: cloud.Providers()}
	c.Nix, c.Pin = a.Nix.Bin, a.Pins.Pin
	a.Jobs = jobs.New(s, filepath.Join(cfg.Dir, "jobs"), cfg.Parallel)
	a.Jobs.Describe = func(err error) any { return Describe(err) }
	return a, nil
}

// Close stops running jobs and closes the databases.
func (a *App) Close() {
	a.Jobs.Close()
	a.Catalog.Close()
	a.Store.Close()
}

// evaluations is how many units are evaluated at the same time. A NixOS system
// takes one to two gigabytes of memory.
func evaluations() int { return min(4, max(1, runtime.NumCPU()/4)) }

// Actor is who performs an operation.
type Actor struct {
	User  *store.User // nil for visitors
	Scope store.Scope // limit of the access token
	Local bool        // the person at this computer, whose keys and files may be used
	URL   string      // address the server was reached at, if known
}

type actorKey struct{}

// WithActor returns a context for operations of an actor.
func WithActor(ctx context.Context, a Actor) context.Context {
	return context.WithValue(ctx, actorKey{}, a)
}

// ActorFrom returns who a context belongs to.
func ActorFrom(ctx context.Context) Actor {
	a, _ := ctx.Value(actorKey{}).(Actor)
	return a
}

func rank(s store.Scope) int {
	for i, x := range store.Scopes {
		if x == s {
			return i
		}
	}
	return -1
}

// Allowed reports whether an actor may use operations of a scope.
func (x Actor) Allowed(need store.Scope) bool { return x.require(need) == nil }

// Check says why an actor may not use a scope.
func (x Actor) Check(need store.Scope) error { return x.require(need) }

func (x Actor) require(need store.Scope) error {
	if need == store.ReadScope {
		return nil // what can be read depends on the flake
	}
	if x.User == nil {
		return problem(Unauthorized, "log in first")
	}
	if rank(x.Scope) < rank(need) {
		return problem(Forbidden, "this access token is limited to %q, the operation needs %q", x.Scope, need)
	}
	switch {
	case need == store.BuildScope && !x.User.CanBuild():
		return problem(Forbidden, "your account may not run Nix on this server; an administrator can give you the role builder")
	case need == store.AdminScope && !x.User.IsAdmin():
		return problem(Forbidden, "only administrators can do this")
	}
	return nil
}

// LocalActor returns the person at this computer, and creates their account on
// the first use.
func (a *App) LocalActor(ctx context.Context) (Actor, error) {
	users, err := a.Store.Users(ctx)
	if err != nil {
		return Actor{}, err
	}
	var me *store.User
	for _, u := range users {
		if u.IsAdmin() && (me == nil || u.ID < me.ID) {
			me = u
		}
	}
	if me == nil {
		name := "me"
		if u, err := user.Current(); err == nil {
			name = model.Slug(u.Username)
		}
		if checkUserName(name) != nil {
			name = "me"
		}
		me, err = a.Store.CreateUser(ctx, name, "", store.Admin)
		if errors.Is(err, store.ErrExists) { // another process was faster
			me, err = a.Store.User(ctx, name)
		}
		if err != nil {
			return Actor{}, err
		}
	}
	return Actor{User: me, Scope: store.AdminScope, Local: true}, nil
}

// base is the address links start with.
func (a *App) base(ctx context.Context) string {
	if u := ActorFrom(ctx).URL; u != "" {
		return u
	}
	return a.URL
}

// Code classifies a problem.
type Code string

// Codes of problems. They are part of the API.
const (
	Invalid      Code = "invalid"      // the input is wrong
	Unauthorized Code = "unauthorized" // not logged in
	Forbidden    Code = "forbidden"    // logged in, but not allowed
	NotFound     Code = "not_found"
	Conflict     Code = "conflict"    // somebody else changed it, or the name is taken
	Rejected     Code = "rejected"    // the flake has errors
	Limited      Code = "limited"     // a limit of the account or the server is reached
	Unavailable  Code = "unavailable" // something is missing on this machine
	Failed       Code = "failed"      // a command or a remote service failed
	Internal     Code = "internal"    // a bug
)

// Problem is an error in the form that every interface shows.
type Problem struct {
	Code        Code              `json:"code"`
	Message     string            `json:"message"`
	Fields      map[string]string `json:"fields,omitempty" jsonschema:"what is wrong with single inputs"`
	Explanation *nix.Explanation  `json:"explanation,omitempty" jsonschema:"what an error of Nix means and how to fix it"`
	Unit        string            `json:"unit,omitempty"`
	Changes     any               `json:"changes,omitempty" jsonschema:"changes that would solve the problem"`
	Unread      []gen.Unread      `json:"unread,omitempty" jsonschema:"what an edited file has that settings cannot hold"`
}

func (p *Problem) Error() string { return p.Message }

// Sentence starts a message with a capital letter, unless it starts with a
// name such as networking.hostName or flake.nix.
func Sentence(s string) string {
	if word, _, _ := strings.Cut(s, " "); s == "" || strings.ContainsAny(word, "./_") {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

func problem(code Code, format string, args ...any) *Problem {
	return &Problem{Code: code, Message: fmt.Sprintf(format, args...)}
}

// Describe turns any error into a problem.
func Describe(err error) *Problem {
	var p *Problem
	var fields wizard.FieldErrors
	var e *nix.Error
	switch {
	case err == nil:
		return nil
	case errors.As(err, &p):
		return p
	case errors.As(err, &e):
		p = problem(Failed, "%s", err.Error())
		if x := nix.Explain(e.Output); x != nil {
			p.Explanation = x
			p.Message = x.Title
		}
		return p
	case errors.Is(err, model.ErrInvalid):
		p = problem(Invalid, "%s", err.Error())
		if errors.As(err, &fields) {
			p.Fields = fields
		}
		return p
	case errors.Is(err, store.ErrNotFound), errors.Is(err, catalog.ErrNotFound):
		return problem(NotFound, "%s", err.Error())
	case errors.Is(err, store.ErrExists), errors.Is(err, store.ErrConflict):
		return problem(Conflict, "%s", err.Error())
	case errors.As(err, new(jobs.ErrTime)):
		return problem(Limited, "%s", err.Error())
	case errors.Is(err, nix.ErrMissing):
		return problem(Unavailable, "Nix is not installed on this machine, so nothing can be locked, evaluated or built here. Install it with: curl -sSfL https://channels.nixos.org/nix-latest/nix-installer | sh -s -- install")
	case errors.Is(err, context.Canceled), errors.Is(err, jobs.ErrCancelled):
		return problem(Failed, "cancelled")
	}
	return problem(Failed, "%s", err.Error())
}
