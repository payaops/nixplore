package store

import (
	"context"
	"time"
)

// Role says what an account may do.
type Role string

// Roles, from the least to the most powerful.
const (
	Member  Role = "member"  // edits and shares flakes
	Builder Role = "builder" // also builds and deploys on this machine
	Admin   Role = "admin"   // also manages accounts and the index
)

// Roles in ascending order.
var Roles = []Role{Member, Builder, Admin}

// User is an account.
type User struct {
	ID       int64     `json:"-"`
	Name     string    `json:"name"`
	Role     Role      `json:"role" jsonschema:"member, builder or admin"`
	Email    string    `json:"email,omitempty" jsonschema:"confirmed address, for logging in with a link"`
	GitName  string    `json:"git_name,omitempty" jsonschema:"author of the commits of releases"`
	GitEmail string    `json:"git_email,omitempty"`
	Created  time.Time `json:"created"`
	// Minutes of builds in 24 hours: 0 for what the server allows, -1 for no limit.
	Minutes  int    `json:"minutes_per_day,omitempty" jsonschema:"minutes of builds in 24 hours when it differs from the limit of the server; -1 for no limit"`
	Password string `json:"-"` // hash, empty when the account cannot log in
	Appearance
}

// CanBuild reports whether the account may run Nix on this machine.
func (u *User) CanBuild() bool { return u != nil && (u.Role == Builder || u.Role == Admin) }

// IsAdmin reports whether the account manages this server.
func (u *User) IsAdmin() bool { return u != nil && u.Role == Admin }

const userColumns = "u.id, u.name, u.role, u.git_name, u.git_email, u.created, u.password, u.email, u.minutes, u.theme, u.color_mode, u.high_contrast"

func scanUser(r scanner) (*User, error) {
	var u User
	var created int64
	if err := r.Scan(&u.ID, &u.Name, &u.Role, &u.GitName, &u.GitEmail, &created, &u.Password, &u.Email, &u.Minutes, &u.Theme, &u.Mode, &u.HighContrast); err != nil {
		return nil, translate(err)
	}
	u.Created = at(created)
	return &u, nil
}

// CreateUser adds an account.
func (s *Store) CreateUser(ctx context.Context, name, passwordHash string, role Role) (*User, error) {
	if _, err := s.db.ExecContext(ctx, "INSERT INTO users(name, password, role, created) VALUES(?, ?, ?, ?)", name, passwordHash, role, now()); err != nil {
		return nil, translate(err)
	}
	return s.User(ctx, name)
}

// User finds an account by name.
func (s *Store) User(ctx context.Context, name string) (*User, error) {
	return scanUser(s.db.QueryRowContext(ctx, "SELECT "+userColumns+" FROM users u WHERE u.name = ?", name))
}

// UserByEmail finds an account by its confirmed address.
func (s *Store) UserByEmail(ctx context.Context, email string) (*User, error) {
	if email == "" {
		return nil, ErrNotFound
	}
	return scanUser(s.db.QueryRowContext(ctx, "SELECT "+userColumns+" FROM users u WHERE u.email = ?", email))
}

// UserByID finds an account by its number.
func (s *Store) UserByID(ctx context.Context, id int64) (*User, error) {
	return scanUser(s.db.QueryRowContext(ctx, "SELECT "+userColumns+" FROM users u WHERE u.id = ?", id))
}

// Users lists all accounts by name.
func (s *Store) Users(ctx context.Context) ([]*User, error) {
	return list(ctx, s, scanUser, "SELECT "+userColumns+" FROM users u ORDER BY u.name")
}

// UpdateUser saves everything but the name of an account.
func (s *Store) UpdateUser(ctx context.Context, u *User) error {
	return s.exec(ctx, "UPDATE users SET password = ?, role = ?, git_name = ?, git_email = ?, email = ?, minutes = ?, theme = ?, color_mode = ?, high_contrast = ? WHERE id = ?",
		u.Password, u.Role, u.GitName, u.GitEmail, u.Email, u.Minutes, u.Theme, u.Mode, u.HighContrast, u.ID)
}

// DeleteUser removes an account with everything it owns.
func (s *Store) DeleteUser(ctx context.Context, id int64) error {
	return s.exec(ctx, "DELETE FROM users WHERE id = ?", id)
}

// CreateSession remembers a login. The token itself is not stored.
func (s *Store) CreateSession(ctx context.Context, digest string, user int64, lifetime time.Duration) error {
	if _, err := s.db.ExecContext(ctx, "DELETE FROM sessions WHERE expires < ?", now()); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, "INSERT INTO sessions(digest, user_id, expires) VALUES(?, ?, ?)", digest, user, now()+lifetime.Milliseconds())
	return err
}

// SessionUser returns the account a session belongs to.
func (s *Store) SessionUser(ctx context.Context, digest string) (*User, error) {
	return scanUser(s.db.QueryRowContext(ctx, "SELECT "+userColumns+" FROM sessions x JOIN users u ON u.id = x.user_id WHERE x.digest = ? AND x.expires > ?", digest, now()))
}

// DeleteSession ends a login.
func (s *Store) DeleteSession(ctx context.Context, digest string) error {
	return s.exec(ctx, "DELETE FROM sessions WHERE digest = ?", digest)
}

// DeleteSessions ends every login of an account except for one.
func (s *Store) DeleteSessions(ctx context.Context, user int64, keep string) error {
	_, err := s.db.ExecContext(ctx, "DELETE FROM sessions WHERE user_id = ? AND digest <> ?", user, keep)
	return err
}

// Scope limits what a token may do.
type Scope string

// Scopes, each includes the ones before.
const (
	ReadScope  Scope = "read"
	WriteScope Scope = "write"
	BuildScope Scope = "build"
	AdminScope Scope = "admin"
)

// Scopes in ascending order.
var Scopes = []Scope{ReadScope, WriteScope, BuildScope, AdminScope}

// Token is an access token for the API, git and MCP.
type Token struct {
	ID      int64     `json:"id"`
	Name    string    `json:"name"`
	Scope   Scope     `json:"scope" jsonschema:"read, write, build or admin"`
	Created time.Time `json:"created"`
	Used    time.Time `json:"used,omitzero"`
}

func scanToken(r scanner) (Token, error) {
	var t Token
	var created, used int64
	err := r.Scan(&t.ID, &t.Name, &t.Scope, &created, &used)
	t.Created, t.Used = at(created), at(used)
	return t, translate(err)
}

// CreateToken stores a token by its digest.
func (s *Store) CreateToken(ctx context.Context, user int64, name, digest string, scope Scope) (Token, error) {
	r, err := s.db.ExecContext(ctx, "INSERT INTO tokens(user_id, name, digest, scope, created) VALUES(?, ?, ?, ?, ?)", user, name, digest, scope, now())
	if err != nil {
		return Token{}, translate(err)
	}
	id, _ := r.LastInsertId()
	return scanToken(s.db.QueryRowContext(ctx, "SELECT id, name, scope, created, used FROM tokens WHERE id = ?", id))
}

// Tokens lists the tokens of an account.
func (s *Store) Tokens(ctx context.Context, user int64) ([]Token, error) {
	return list(ctx, s, scanToken, "SELECT id, name, scope, created, used FROM tokens WHERE user_id = ? ORDER BY id", user)
}

// DeleteToken revokes a token.
func (s *Store) DeleteToken(ctx context.Context, user, id int64) error {
	return s.exec(ctx, "DELETE FROM tokens WHERE user_id = ? AND id = ?", user, id)
}

// TokenUser returns the account and the scope of a token.
func (s *Store) TokenUser(ctx context.Context, digest string) (*User, Scope, error) {
	var id, used int64
	var scope Scope
	if err := s.db.QueryRowContext(ctx, "SELECT id, scope, used FROM tokens WHERE digest = ?", digest).Scan(&id, &scope, &used); err != nil {
		return nil, "", translate(err)
	}
	if now()-used > time.Minute.Milliseconds() { // not on every request
		s.db.ExecContext(ctx, "UPDATE tokens SET used = ? WHERE id = ?", now(), id)
	}
	u, err := scanUser(s.db.QueryRowContext(ctx, "SELECT "+userColumns+" FROM tokens t JOIN users u ON u.id = t.user_id WHERE t.id = ?", id))
	return u, scope, err
}
