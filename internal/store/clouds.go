package store

import (
	"context"
	"fmt"
	"time"
)

func cloudPlace(user int64, provider string) string {
	return fmt.Sprintf("cloud %d %s", user, provider)
}

// ConnectCloud stores the token of an account at a cloud provider.
func (s *Store) ConnectCloud(ctx context.Context, user int64, provider, token string) error {
	_, err := s.db.ExecContext(ctx, "INSERT INTO clouds(user_id, provider, token, created) VALUES(?, ?, ?, ?) ON CONFLICT(user_id, provider) DO UPDATE SET token = excluded.token",
		user, provider, s.box.Seal(token, cloudPlace(user, provider)), now())
	return translate(err)
}

// CloudToken returns the token for a provider. It counts as missing when the
// key of the installation has changed.
func (s *Store) CloudToken(ctx context.Context, user int64, provider string) (string, error) {
	var token string
	if err := s.db.QueryRowContext(ctx, "SELECT token FROM clouds WHERE user_id = ? AND provider = ?", user, provider).Scan(&token); err != nil {
		return "", translate(err)
	}
	token, err := s.box.Open(token, cloudPlace(user, provider))
	if err != nil {
		return "", ErrNotFound
	}
	return token, nil
}

// DisconnectCloud forgets the token for a provider.
func (s *Store) DisconnectCloud(ctx context.Context, user int64, provider string) error {
	return s.exec(ctx, "DELETE FROM clouds WHERE user_id = ? AND provider = ?", user, provider)
}

// Server is a machine that was rented for somebody.
type Server struct {
	ID       int64     `json:"-"`
	UserID   int64     `json:"-"`
	FlakeID  int64     `json:"-"`
	Name     string    `json:"name"`
	Flake    string    `json:"flake,omitempty" jsonschema:"flake it was installed from; empty when that was deleted"`
	Unit     string    `json:"unit"`
	Provider string    `json:"provider"`
	External string    `json:"id,omitempty" jsonschema:"number of the server at the provider"`
	Address  string    `json:"address,omitempty"`
	Size     string    `json:"size"`
	Location string    `json:"location"`
	Price    string    `json:"price" jsonschema:"price a month when it was created"`
	State    string    `json:"state" jsonschema:"creating, installing, ready, or failed when it exists but may not work"`
	Created  time.Time `json:"created"`
}

const serverQuery = `SELECT s.id, s.user_id, coalesce(s.flake_id, 0), coalesce(o.name || '/' || f.name, ''), s.unit, s.provider, s.external, s.name, s.address, s.size, s.location,
  s.price, s.state, s.created FROM servers s LEFT JOIN flakes f ON f.id = s.flake_id LEFT JOIN users o ON o.id = f.owner_id `

func scanServer(r scanner) (Server, error) {
	var x Server
	var created int64
	err := r.Scan(&x.ID, &x.UserID, &x.FlakeID, &x.Flake, &x.Unit, &x.Provider, &x.External, &x.Name, &x.Address, &x.Size, &x.Location, &x.Price, &x.State, &created)
	x.Created = at(created)
	return x, translate(err)
}

// AddServer remembers a server before it is created, so that none is lost.
func (s *Store) AddServer(ctx context.Context, x Server) (Server, error) {
	if _, err := s.db.ExecContext(ctx, "INSERT INTO servers(user_id, flake_id, unit, provider, name, size, location, price, state, created) VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?)",
		x.UserID, x.FlakeID, x.Unit, x.Provider, x.Name, x.Size, x.Location, x.Price, x.State, now()); err != nil {
		return x, translate(err)
	}
	return s.Server(ctx, x.UserID, x.Name)
}

// Server finds a server of an account.
func (s *Store) Server(ctx context.Context, user int64, name string) (Server, error) {
	return scanServer(s.db.QueryRowContext(ctx, serverQuery+"WHERE s.user_id = ? AND s.name = ?", user, name))
}

// Servers lists the servers of an account.
func (s *Store) Servers(ctx context.Context, user int64) ([]Server, error) {
	return list(ctx, s, scanServer, serverQuery+"WHERE s.user_id = ? ORDER BY s.id", user)
}

// UpdateServer saves what became known about a server.
func (s *Store) UpdateServer(ctx context.Context, x Server) error {
	return s.exec(ctx, "UPDATE servers SET external = ?, address = ?, state = ? WHERE id = ?", x.External, x.Address, x.State, x.ID)
}

// FailServers marks servers that were being set up when the last
// process ended. They may exist and cost money, so they stay in the list.
func (s *Store) FailServers(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, "UPDATE servers SET state = 'failed' WHERE state IN ('creating', 'installing')")
	return err
}

// DeleteServer forgets a server.
func (s *Store) DeleteServer(ctx context.Context, id int64) error {
	return s.exec(ctx, "DELETE FROM servers WHERE id = ?", id)
}
