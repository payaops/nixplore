package app

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"nixplore/internal/hosting"
	"nixplore/internal/mail"
	"nixplore/internal/secret"
	"nixplore/internal/store"
)

func init() {
	register(Op{Name: "change_email", Title: "Set the email address for logging in", Group: "Accounts", Use: "account email EMAIL", Scope: store.WriteScope, Account: true, Open: true,
		Description: "Sends a link to the address. After you open it, you can log in with links that are sent there instead of a password."}, (*App).ChangeEmail)
}

// linkLifetime is how long a link in a message works.
const linkLifetime = 15 * time.Minute

// throttle limits how many messages are sent.
type throttle struct {
	mu   sync.Mutex
	sent map[string][]time.Time
}

// allow counts a message for every key, unless one of them had enough.
func (t *throttle) allow(limit int, keys ...string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.sent == nil {
		t.sent = map[string][]time.Time{}
	}
	const window = 10 * time.Minute
	for k, times := range t.sent {
		if time.Since(times[len(times)-1]) > window {
			delete(t.sent, k)
		}
	}
	for _, k := range keys {
		recent := 0
		for _, at := range t.sent[k] {
			if time.Since(at) < window {
				recent++
			}
		}
		if recent >= limit {
			return false
		}
	}
	for _, k := range keys {
		l := append(t.sent[k], time.Now())
		t.sent[k] = l[max(0, len(l)-limit):]
	}
	return true
}

var (
	errNoMail   = problem(Unavailable, "this server does not send messages. Its administrator can set that up, see: nixplore serve --help")
	errTooMany  = problem(Forbidden, "too many messages, try again in ten minutes")
	errBadEmail = &Problem{Code: Invalid, Message: "that is not an email address", Fields: map[string]string{"email": "not an email address"}}
	errOldLink  = problem(Forbidden, "this link has expired or was used already, ask for a new one")
)

// EmailRequest names an address.
type EmailRequest struct {
	Email string `json:"email" jsonschema:"your address; it is not shown to others"`
}

// ChangeEmail asks for a proof that an address belongs to the account.
func (a *App) ChangeEmail(ctx context.Context, in EmailRequest) (Done, error) {
	x := ActorFrom(ctx)
	if x.Scope != store.AdminScope {
		return Done{}, problem(Forbidden, "this access token is limited to %q, but the address gives access to the whole account. Change it on the website", x.Scope)
	}
	if !a.Accounts || a.Mail == nil {
		return Done{}, errNoMail
	}
	email, ok := mail.Normal(in.Email)
	if !ok {
		return Done{}, errBadEmail
	}
	if !a.mails.allow(5, "to "+email, fmt.Sprint("user ", x.User.ID)) {
		return Done{}, errTooMany
	}
	link, err := a.mailLink(ctx, store.MailLink{Email: email, User: x.User.ID})
	if err != nil {
		return Done{}, err
	}
	err = a.Mail.Send(ctx, email, "Confirm your address for nixplore", fmt.Sprintf("Open this link to use this address for the account %s at %s:\n\n%s\n\n"+
		"It works once, for 15 minutes. If this is not your account, ignore this message.", x.User.Name, a.URL, link))
	return Done{"Sent a link to " + email + ". Open it within 15 minutes to confirm the address"}, err
}

// mailLink makes a link for a message. It starts with the address from the
// configuration and never with the one of a request, which can be forged.
func (a *App) mailLink(ctx context.Context, l store.MailLink) (string, error) {
	token := secret.Token("")
	return a.URL + "/login/email?token=" + url.QueryEscape(token), a.Store.CreateMailLink(ctx, secret.Digest(token), l, linkLifetime)
}

// SendLogin sends a link that logs in. from is where the request comes from.
// The returned function sends the message; it takes longer when there is an
// account, so callers answer first and do not tell anybody about its errors.
func (a *App) SendLogin(ctx context.Context, email, from string) (func(context.Context) error, error) {
	if !a.Accounts || a.Mail == nil {
		return nil, errNoMail
	}
	email, ok := mail.Normal(email)
	if !ok {
		return nil, errBadEmail
	}
	if !a.mails.allow(5, "to "+email, "from "+from) {
		return nil, errTooMany
	}
	return func(ctx context.Context) error {
		if _, err := a.Store.UserByEmail(ctx, email); errors.Is(err, store.ErrNotFound) && !a.SignUp {
			return nil
		} else if err != nil && !errors.Is(err, store.ErrNotFound) {
			return err
		}
		link, err := a.mailLink(ctx, store.MailLink{Email: email})
		if err != nil {
			return err
		}
		return a.Mail.Send(ctx, email, "Log in to nixplore", fmt.Sprintf("Open this link to log in to nixplore at %s:\n\n%s\n\n"+
			"It works once, for 15 minutes. If you did not ask for it, ignore this message.", a.URL, link))
	}, nil
}

// MailVisit is what a link from a message is about to do.
type MailVisit struct {
	Email   string
	Account string // that gets the address or is logged in; empty for a new one
	Confirm bool   // the address is added to the account
	Suggest string // name for a new account
}

func (a *App) openLink(ctx context.Context, token string) (*MailVisit, store.MailLink, error) {
	l, err := a.Store.MailLink(ctx, secret.Digest(token))
	if errors.Is(err, store.ErrNotFound) {
		return nil, l, errOldLink
	} else if err != nil {
		return nil, l, err
	}
	v := &MailVisit{Email: l.Email, Confirm: l.User != 0}
	if v.Confirm {
		u, err := a.Store.UserByID(ctx, l.User)
		if err != nil {
			return nil, l, err
		}
		// Otherwise somebody could add the address of another person to their
		// own account, and wait for that person to log in to it.
		if x := ActorFrom(ctx); x.User == nil {
			return nil, l, problem(Unauthorized, "log in as %s first", u.Name)
		} else if x.User.ID != l.User {
			return nil, l, problem(Forbidden, "log in as %s in this browser first, then open the link again", u.Name)
		}
		v.Account = u.Name
		return v, l, nil
	}
	u, err := a.Store.UserByEmail(ctx, l.Email)
	switch {
	case err == nil:
		v.Account = u.Name
	case !errors.Is(err, store.ErrNotFound):
		return nil, l, err
	case !a.SignUp:
		return nil, l, errOldLink
	default:
		before, _, _ := strings.Cut(l.Email, "@")
		v.Suggest, err = a.freeName(ctx, before)
		return v, l, err
	}
	return v, l, nil
}

// OpenMailLink tells what a link does, without using it up. Programs that
// check messages open links as well.
func (a *App) OpenMailLink(ctx context.Context, token string) (*MailVisit, error) {
	v, _, err := a.openLink(ctx, token)
	return v, err
}

// UseMailLink logs in, creates an account with a name, or confirms an address.
func (a *App) UseMailLink(ctx context.Context, token, name string) (*store.User, *MailVisit, error) {
	v, l, err := a.openLink(ctx, token)
	if err != nil {
		return nil, nil, err
	}
	if v.Account == "" {
		if err := checkUserName(name); err != nil {
			return nil, nil, err
		}
		if _, err := a.Store.User(ctx, name); err == nil {
			return nil, nil, &Problem{Code: Conflict, Message: "the name " + name + " is taken", Fields: map[string]string{"name": "taken"}}
		}
	}
	if err := a.Store.UseMailLink(ctx, secret.Digest(token)); errors.Is(err, store.ErrNotFound) {
		return nil, nil, errOldLink
	} else if err != nil {
		return nil, nil, err
	}
	if v.Account == "" {
		u, err := a.signUp(ctx, name, l.Email)
		return u, v, err
	}
	u, err := a.user(ctx, v.Account)
	if err != nil || !v.Confirm {
		return u, v, err
	}
	u.Email = l.Email
	return u, v, emailTaken(a.Store.UpdateUser(ctx, u))
}

func emailTaken(err error) error {
	if errors.Is(err, store.ErrExists) {
		return &Problem{Code: Conflict, Message: "another account uses this email address", Fields: map[string]string{"email": "taken"}}
	}
	return err
}

// SignIns lists the services that people can log in with.
func (a *App) SignIns() []*hosting.Service {
	var out []*hosting.Service
	for _, s := range a.Hosting {
		if _, ok := a.Clients[s.ID]; ok && s.Login && a.Accounts {
			out = append(out, s)
		}
	}
	return out
}

// CanSignIn reports whether people can log in with a service.
func (a *App) CanSignIn(id hosting.ID) bool {
	return slices.ContainsFunc(a.SignIns(), func(s *hosting.Service) bool { return s.ID == id })
}

// signUp creates an account for somebody who has no password.
func (a *App) signUp(ctx context.Context, name, email string) (*store.User, error) {
	u, err := a.Store.CreateUser(ctx, name, "", cmp.Or(a.NewRole, store.Member))
	if errors.Is(err, store.ErrExists) {
		return nil, problem(Conflict, "the name %s is taken", name)
	} else if err != nil {
		return nil, err
	}
	if u.Email = email; email == "" {
		return u, nil
	}
	if err := a.Store.UpdateUser(ctx, u); err != nil {
		return nil, errors.Join(emailTaken(err), a.Store.DeleteUser(ctx, u.ID))
	}
	return u, nil
}

// freeName turns a name from somewhere else into one that is free here.
func (a *App) freeName(ctx context.Context, wish string) (string, error) {
	base := strings.Map(func(c rune) rune {
		if c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '_' {
			return c
		}
		return '-'
	}, strings.ToLower(wish))
	base = strings.Trim(base[:min(len(base), 34)], "-_")
	if base == "" {
		base = "user"
	}
	for i := 1; i < 1000; i++ {
		name := base
		if i > 1 {
			name = fmt.Sprintf("%s-%d", base, i)
		}
		if checkUserName(name) != nil {
			continue
		}
		if _, err := a.Store.User(ctx, name); errors.Is(err, store.ErrNotFound) {
			return name, nil
		} else if err != nil {
			return "", err
		}
	}
	return "", problem(Conflict, "no name like %s is free", base)
}

// SignInWith finishes a login at another service and returns the account here. fresh
// is set when it was created.
func (a *App) SignInWith(ctx context.Context, id hosting.ID, redirect, code, verifier string) (u *store.User, fresh bool, err error) {
	if !a.CanSignIn(id) {
		return nil, false, problem(NotFound, "this server has no login with %s", id)
	}
	s, t, who, err := a.identify(ctx, id, redirect, code, verifier)
	if err != nil {
		return nil, false, err
	}
	// The token is only used to find out who it is, and forgotten afterwards.
	u, err = a.Store.ConnectedUser(ctx, string(id), who.ID)
	if !errors.Is(err, store.ErrNotFound) {
		return u, false, err
	}
	emails, err := s.Emails(ctx, t.Access)
	if err != nil {
		return nil, false, refused(s, err)
	}
	link := store.Connection{Service: string(id), Subject: who.ID, Login: who.Login, SignIn: true}
	first := ""
	for _, e := range emails {
		e, ok := mail.Normal(e)
		if !ok {
			continue
		}
		if first == "" {
			first = e
		}
		u, err := a.Store.UserByEmail(ctx, e)
		if errors.Is(err, store.ErrNotFound) {
			continue
		} else if err != nil {
			return nil, false, err
		}
		// Both sides know that the address belongs to this person.
		old, err := a.Store.Connection(ctx, u.ID, string(id))
		switch {
		case errors.Is(err, store.ErrNotFound):
		case err != nil:
			return nil, false, err
		case old.Subject != who.ID:
			return nil, false, problem(Conflict, "your account %s is connected to %s at %s. Log in another way and change that in the settings", u.Name, old.Login, s.Title)
		default:
			old.Login, old.SignIn = who.Login, true // it may have a token already
			link = old
		}
		return u, false, a.Store.Connect(ctx, u.ID, link)
	}
	if !a.SignUp {
		return nil, false, problem(Forbidden, "no account here belongs to %s at %s. Log in another way and connect it in the settings, or ask the administrator for an account", who.Login, s.Title)
	}
	wish, _, _ := strings.Cut(who.Login, "@")
	name, err := a.freeName(ctx, wish)
	if err != nil {
		return nil, false, err
	}
	if u, err = a.signUp(ctx, name, first); err != nil {
		return nil, false, err
	}
	if err := a.Store.Connect(ctx, u.ID, link); err != nil {
		return nil, false, errors.Join(err, a.Store.DeleteUser(ctx, u.ID))
	}
	return u, true, nil
}
