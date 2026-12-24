package app

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"nixplore/internal/jobs"
	"nixplore/internal/repo"
	"nixplore/internal/store"
)

func init() {
	register(Op{Name: "list_mirrors", Title: "List mirrors", Group: "Sharing", Use: "mirror list FLAKE", Idempotent: true,
		Description: "Lists the repositories that releases of a flake are pushed to."}, (*App).ListMirrors)
	register(Op{Name: "add_mirror", Title: "Add a mirror", Group: "Sharing", Use: "mirror add FLAKE URL", Scope: store.WriteScope,
		Description: "Adds a repository on GitHub, GitLab, Codeberg or any git server that releases are pushed to. An https address needs an access token, unless your account at GitHub, GitLab or Codeberg is connected. " +
			"For an ssh address nixplore creates a key; add the returned public key to the repository with write access."}, (*App).AddMirror)
	register(Op{Name: "remove_mirror", Title: "Remove a mirror", Group: "Sharing", Use: "mirror remove FLAKE ID", Scope: store.WriteScope, Destructive: true,
		Description: "Forgets a mirror. The repository itself is not changed."}, (*App).RemoveMirror)
	register(Op{Name: "push_mirror", Title: "Push to a mirror", Group: "Sharing", Use: "mirror push FLAKE ID", Scope: store.WriteScope, Open: true,
		Description: "Pushes all releases to a mirror now. Returns a job."}, (*App).PushMirror)
}

// MirrorList lists mirrors.
type MirrorList struct {
	Mirrors []store.Mirror `json:"mirrors"`
}

// ListMirrors lists mirrors.
func (a *App) ListMirrors(ctx context.Context, in FlakeRef) (*MirrorList, error) {
	f, err := a.own(ctx, in.Flake)
	if err != nil {
		return nil, err
	}
	l, err := a.Store.Mirrors(ctx, f.ID)
	return &MirrorList{l}, err
}

// MirrorRequest describes a mirror.
type MirrorRequest struct {
	Flake    string `json:"flake" jsonschema:"name of the flake"`
	URL      string `json:"url" jsonschema:"repository, such as https://github.com/you/flake or git@github.com:you/flake.git"`
	Username string `json:"username,omitempty" jsonschema:"https: user name, if the server needs one next to the token"`
	Token    string `json:"token,omitempty" jsonschema:"https: access token that may write to the repository"`
	Manual   bool   `json:"manual,omitempty" jsonschema:"push only on request instead of after every release"`
	OwnLogin bool   `json:"own_login,omitempty" jsonschema:"use the git logins and SSH keys of the person at this computer instead of a token or a new key"`
}

// AddMirror adds a mirror.
func (a *App) AddMirror(ctx context.Context, in MirrorRequest) (*store.Mirror, error) {
	f, err := a.own(ctx, in.Flake)
	if err != nil {
		return nil, err
	}
	address, err := repo.ParseRemote(in.URL)
	if err != nil {
		return nil, err
	}
	local := ActorFrom(ctx).Local
	if in.OwnLogin && !local {
		return nil, problem(Forbidden, "the logins of the server cannot be used, enter a token or let nixplore create a key")
	}
	if !local {
		if err := repo.CheckPublic(ctx, address); err != nil {
			return nil, err
		}
	}
	m := store.Mirror{URL: address, Username: strings.TrimSpace(in.Username), Secret: strings.TrimSpace(in.Token), Auto: !in.Manual}
	ssh := strings.HasPrefix(address, "ssh://")
	if !ssh && m.Secret == "" && !in.OwnLogin {
		s, err := a.connected(ctx, f.OwnerID, address)
		if err != nil {
			return nil, err
		}
		if s != nil {
			m.Service, m.Username = string(s.ID), ""
			m.URL = strings.TrimSuffix(strings.TrimRight(address, "/"), ".git") + ".git" // git does not follow redirects with a token
		}
	}
	switch {
	case m.Service != "":
	case ssh && in.Token != "":
		return nil, problem(Invalid, "a token works with an https address only")
	case ssh && !in.OwnLogin:
		if m.Secret, m.PublicKey, err = repo.NewKey("nixplore " + f.Ref()); err != nil {
			return nil, err
		}
	case !ssh && m.Secret == "" && !in.OwnLogin && !local:
		return nil, &Problem{Code: Invalid, Message: "an https address needs an access token", Fields: map[string]string{"token": "required"}}
	}
	m, err = a.Store.AddMirror(ctx, f.ID, m)
	if errors.Is(err, store.ErrExists) {
		return nil, problem(Conflict, "%s is a mirror of this flake already", m.URL)
	}
	return &m, err
}

// MirrorRef names a mirror.
type MirrorRef struct {
	Flake string `json:"flake" jsonschema:"name of the flake"`
	ID    int64  `json:"id" jsonschema:"number of the mirror, see list_mirrors"`
}

func (a *App) mirror(ctx context.Context, ref string, id int64) (*store.Flake, store.Mirror, error) {
	f, err := a.own(ctx, ref)
	if err != nil {
		return nil, store.Mirror{}, err
	}
	m, err := a.Store.Mirror(ctx, f.ID, id)
	if errors.Is(err, store.ErrNotFound) {
		err = problem(NotFound, "%s has no mirror %d", f.Ref(), id)
	}
	return f, m, err
}

// RemoveMirror forgets a mirror.
func (a *App) RemoveMirror(ctx context.Context, in MirrorRef) (Done, error) {
	f, m, err := a.mirror(ctx, in.Flake, in.ID)
	if err != nil {
		return Done{}, err
	}
	return Done{"Removed the mirror " + m.URL}, a.Store.DeleteMirror(ctx, f.ID, m.ID)
}

// PushRequest starts a push.
type PushRequest struct {
	Flake string `json:"flake" jsonschema:"name of the flake"`
	ID    int64  `json:"id" jsonschema:"number of the mirror, see list_mirrors"`
	Force bool   `json:"force,omitempty" jsonschema:"replace commits in the mirror that did not come from nixplore"`
}

// PushMirror pushes all releases.
func (a *App) PushMirror(ctx context.Context, in PushRequest) (*JobView, error) {
	f, m, err := a.mirror(ctx, in.Flake, in.ID)
	if err != nil {
		return nil, err
	}
	if f.Releases == 0 {
		return nil, problem(Rejected, "%s has no releases yet, there is nothing to push", f.Ref())
	}
	return a.start(ctx, jobs.Spec{Flake: f.ID, Kind: "push", Title: "Push to " + m.URL, Steps: []store.Step{{ID: "push", Title: "Push to " + m.URL}}}, func(ctx context.Context, r *jobs.Run) (any, error) {
		return nil, r.Do(ctx, "push", func(log func(string)) (string, error) {
			err := a.push(ctx, f, m, f.Releases, in.Force)
			if err != nil {
				log(err.Error())
				return "", err
			}
			return fmt.Sprintf("v%d", f.Releases), nil
		})
	})
}

func (a *App) push(ctx context.Context, f *store.Flake, m store.Mirror, number int, force bool) error {
	if !ActorFrom(ctx).Local && m.Service == "" {
		if err := repo.CheckPublic(ctx, m.URL); err != nil {
			return err
		}
	}
	g, err := a.Repo(ctx, f)
	if err != nil {
		return err
	}
	to, err := a.remote(ctx, f, m)
	if err == nil {
		to.KnownHosts = filepath.Join(a.Dir, "known_hosts")
		err = g.Push(ctx, to, force)
	}
	if errors.Is(err, repo.ErrLogin) && m.Service != "" {
		err = fmt.Errorf("%w. Connect your account again in the settings", err)
	}
	failure := ""
	if err != nil {
		failure = err.Error()
	}
	return errors.Join(err, a.Store.MirrorPushed(context.WithoutCancel(ctx), m.ID, number, failure))
}
