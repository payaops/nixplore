package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"time"

	"nixplore/internal/app"
)

// backend performs operations: with the files of this account, or on a
// server.
type backend interface {
	call(ctx context.Context, o *app.Op, in json.RawMessage) (any, error)
	local() bool
	close()
}

type localBackend struct {
	app   *app.App
	actor app.Actor
}

func (b *localBackend) call(ctx context.Context, o *app.Op, in json.RawMessage) (any, error) {
	return b.app.Call(app.WithActor(ctx, b.actor), o.Name, in)
}
func (b *localBackend) local() bool { return true }
func (b *localBackend) close()      { b.app.Close() }

// remoteBackend talks to the REST API of a server.
type remoteBackend struct {
	base, token string
	client      http.Client
}

func (b *remoteBackend) local() bool { return false }
func (b *remoteBackend) close()      {}

func (b *remoteBackend) call(ctx context.Context, o *app.Op, in json.RawMessage) (any, error) {
	body, err := b.post(ctx, "/api/v1/"+o.Name, in)
	if err != nil {
		return nil, err
	}
	t := o.Output
	pointer := t.Kind() == reflect.Pointer
	if pointer {
		t = t.Elem()
	}
	v := reflect.New(t)
	if err := json.Unmarshal(body, v.Interface()); err != nil {
		return nil, fmt.Errorf("the server at %s sent something unexpected: %w. Does it run the same version of nixplore?", b.base, err)
	}
	if pointer {
		return v.Interface(), nil
	}
	return v.Elem().Interface(), nil
}

func (b *remoteBackend) post(ctx context.Context, path string, in []byte) ([]byte, error) {
	r, err := http.NewRequestWithContext(ctx, http.MethodPost, b.base+path, bytes.NewReader(in))
	if err != nil {
		return nil, err
	}
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("User-Agent", "nixplore/"+app.Version)
	if b.token != "" {
		r.Header.Set("Authorization", "Bearer "+b.token)
	}
	res, err := b.client.Do(r)
	if err != nil {
		if ctx.Err() != nil {
			return nil, context.Cause(ctx)
		}
		var u *url.Error
		if errors.As(err, &u) {
			err = u.Err
		}
		return nil, &app.Problem{Code: app.Unavailable, Message: fmt.Sprintf("the server at %s cannot be reached: %s", b.base, err)}
	}
	defer res.Body.Close()
	body, err := io.ReadAll(io.LimitReader(res.Body, 128<<20))
	if err != nil {
		return nil, err
	}
	if res.StatusCode == http.StatusOK {
		return body, nil
	}
	var e struct{ Error *app.Problem }
	if json.Unmarshal(body, &e) != nil || e.Error == nil {
		return nil, fmt.Errorf("the server at %s answered %s, is this really a nixplore server?", b.base, res.Status)
	}
	return nil, e.Error
}

// login is what "nixplore login" remembers.
type login struct {
	Server string `json:"server"`
	Token  string `json:"token"`
	ID     int64  `json:"id,omitempty"` // of the token, when login created it
}

func loginFile() (string, error) {
	dir, err := os.UserConfigDir()
	return filepath.Join(dir, "nixplore", "login.json"), err
}

func readLogin() login {
	var l login
	if f, err := loginFile(); err == nil {
		if data, err := os.ReadFile(f); err == nil {
			json.Unmarshal(data, &l)
		}
	}
	return l
}

func serverAddress(s string) (string, error) {
	if !strings.Contains(s, "://") {
		s = "https://" + s
	}
	u, err := url.Parse(s)
	if err != nil || u.Host == "" || u.Scheme != "http" && u.Scheme != "https" {
		return "", &app.Problem{Code: app.Invalid, Message: fmt.Sprintf("%q is not the address of a server", s)}
	}
	return strings.TrimRight(s, "/"), nil
}

// open decides where operations are performed: --server, NIXPLORE_SERVER, the
// server from "nixplore login", and otherwise the files of this account.
func (c *cli) open(ctx context.Context) (backend, error) {
	server, token := c.server, c.serverToken
	if server == "" && c.dir == "" && os.Getenv("NIXPLORE_DIR") == "" {
		server = os.Getenv("NIXPLORE_SERVER")
		if l := readLogin(); server == "" && l.Server != "" {
			server = l.Server
			if token == "" && os.Getenv("NIXPLORE_TOKEN") == "" {
				token = l.Token
			}
		}
	}
	if server != "" {
		base, err := serverAddress(server)
		if err != nil {
			return nil, err
		}
		if token == "" {
			token = os.Getenv("NIXPLORE_TOKEN")
		}
		if l := readLogin(); token == "" && l.Server == base {
			token = l.Token
		}
		return &remoteBackend{base: base, token: token, client: http.Client{Timeout: 15 * time.Minute}}, nil
	}
	a, err := app.Open(app.Config{Dir: c.dir})
	if err != nil {
		return nil, err
	}
	actor, err := a.LocalActor(ctx)
	if err != nil {
		a.Close()
		return nil, err
	}
	return &localBackend{a, actor}, nil
}
