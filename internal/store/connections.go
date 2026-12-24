package store

import (
	"context"
	"time"
)

// Connection is an account at GitHub, GitLab or Codeberg that belongs to an
// account here.
type Connection struct {
	Service string
	Subject string // id of the account there
	Login   string // its name
	Token   string // for pushing; empty when it is only used to log in
	Refresh string
	Expires time.Time
	SignIn  bool // the person proved with a login that it is theirs, and can log in with it
}

const connectionColumns = "service, subject, login, token, refresh, expires, signin"

func (s *Store) scanConnection(r scanner) (Connection, error) {
	var c Connection
	var expires int64
	err := r.Scan(&c.Service, &c.Subject, &c.Login, &c.Token, &c.Refresh, &expires, &c.SignIn)
	if err != nil {
		return c, translate(err)
	}
	c.Expires = at(expires)
	token, err1 := s.box.Open(c.Token, c.place("token"))
	refresh, err2 := s.box.Open(c.Refresh, c.place("refresh"))
	if err1 != nil || err2 != nil {
		// It counts as not connected for pushing, so people connect it again.
		// They can still log in with it.
		token, refresh = "", ""
	}
	c.Token, c.Refresh = token, refresh
	return c, nil
}

// place ties a secret to the account it is for.
func (c *Connection) place(what string) string { return what + " " + c.Service + " " + c.Subject }

// Connect stores a connection, in place of the one to the same service.
func (s *Store) Connect(ctx context.Context, user int64, c Connection) error {
	expires := int64(0)
	if !c.Expires.IsZero() {
		expires = c.Expires.UnixMilli()
	}
	_, err := s.db.ExecContext(ctx, "INSERT INTO connections(user_id, "+connectionColumns+", created) VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?) "+
		"ON CONFLICT(user_id, service) DO UPDATE SET subject = excluded.subject, login = excluded.login, token = excluded.token, refresh = excluded.refresh, "+
		"expires = excluded.expires, signin = excluded.signin", user, c.Service, c.Subject, c.Login, s.box.Seal(c.Token, c.place("token")), s.box.Seal(c.Refresh, c.place("refresh")), expires, c.SignIn, now())
	return translate(err)
}

// Connection finds the connection of an account to a service.
func (s *Store) Connection(ctx context.Context, user int64, service string) (Connection, error) {
	return s.scanConnection(s.db.QueryRowContext(ctx, "SELECT "+connectionColumns+" FROM connections WHERE user_id = ? AND service = ?", user, service))
}

// Connections lists the connections of an account.
func (s *Store) Connections(ctx context.Context, user int64) ([]Connection, error) {
	return list(ctx, s, s.scanConnection, "SELECT "+connectionColumns+" FROM connections WHERE user_id = ? ORDER BY service", user)
}

// Disconnect forgets a connection.
func (s *Store) Disconnect(ctx context.Context, user int64, service string) error {
	return s.exec(ctx, "DELETE FROM connections WHERE user_id = ? AND service = ?", user, service)
}

// ConnectedUser finds who logs in with an account at a service.
func (s *Store) ConnectedUser(ctx context.Context, service, subject string) (*User, error) {
	return scanUser(s.db.QueryRowContext(ctx, "SELECT "+userColumns+" FROM connections c JOIN users u ON u.id = c.user_id WHERE c.service = ? AND c.subject = ? AND c.signin = 1", service, subject))
}

// MailLink is a link that was sent to an address. It proves that the person
// reads the messages.
type MailLink struct {
	Email string
	User  int64 // account that gets the address; 0 for a login
}

// CreateMailLink remembers a link. The secret itself is not stored.
func (s *Store) CreateMailLink(ctx context.Context, digest string, l MailLink, lifetime time.Duration) error {
	if _, err := s.db.ExecContext(ctx, "DELETE FROM mail_links WHERE expires < ?", now()); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, "INSERT INTO mail_links(digest, email, user_id, expires) VALUES(?, ?, nullif(?, 0), ?)", digest, l.Email, l.User, now()+lifetime.Milliseconds())
	return err
}

// MailLink finds a link that is still valid.
func (s *Store) MailLink(ctx context.Context, digest string) (l MailLink, err error) {
	err = s.db.QueryRowContext(ctx, "SELECT email, coalesce(user_id, 0) FROM mail_links WHERE digest = ? AND expires > ?", digest, now()).Scan(&l.Email, &l.User)
	return l, translate(err)
}

// UseMailLink deletes a link. Only one caller succeeds.
func (s *Store) UseMailLink(ctx context.Context, digest string) error {
	return s.exec(ctx, "DELETE FROM mail_links WHERE digest = ? AND expires > ?", digest, now())
}
