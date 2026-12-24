// Package mail sends messages through an SMTP server.
package mail

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/mail"
	"net/smtp"
	"net/url"
	"strings"
	"time"
)

// Sender knows the server that takes messages.
type Sender struct {
	host, port     string
	direct         bool // TLS from the first byte, instead of STARTTLS
	user, password string
	from           *mail.Address
}

// New checks the settings. server is an address such as
// smtp://user@mail.example.org:587, or smtps:// for TLS from the start.
func New(server, password, from string) (*Sender, error) {
	u, err := url.Parse(server)
	if err != nil || u.Hostname() == "" || u.Scheme != "smtp" && u.Scheme != "smtps" || strings.Trim(u.Path, "/") != "" {
		return nil, fmt.Errorf("%q is not a mail server, expected something like smtp://user@mail.example.org:587", server)
	}
	if _, has := u.User.Password(); has {
		return nil, errors.New("leave the password out of the address of the mail server and put it into a file")
	}
	s := &Sender{host: u.Hostname(), port: u.Port(), direct: u.Scheme == "smtps", user: u.User.Username(), password: password}
	if s.port == "" {
		if s.port = "587"; s.direct {
			s.port = "465"
		}
	}
	if s.user != "" && password == "" {
		return nil, fmt.Errorf("the user %s of the mail server needs a password", s.user)
	}
	if s.from, err = mail.ParseAddress(from); err != nil {
		return nil, fmt.Errorf("%q cannot be the sender of messages, expected something like nixplore@example.org", from)
	}
	return s, nil
}

// Normal checks an address and returns it in the form that is compared.
// Only ASCII is allowed: other letters can become the same as ASCII ones when
// their case changes, and would pass for the address of somebody else.
func Normal(address string) (string, bool) {
	address = strings.TrimSpace(address)
	for _, c := range address {
		if c <= ' ' || c > '~' {
			return "", false
		}
	}
	a, err := mail.ParseAddress(address)
	if err != nil || a.Address != address || a.Name != "" || len(address) > 254 || strings.ContainsAny(address, `"<>\`) {
		return "", false
	}
	return strings.ToLower(address), true
}

func local(host string) bool {
	ip := net.ParseIP(host)
	return host == "localhost" || ip != nil && ip.IsLoopback()
}

// Send delivers a message in plain text to one person. to has the form that
// Normal returns, and the subject is ASCII.
func (s *Sender) Send(ctx context.Context, to, subject, text string) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if err := s.send(ctx, to, subject, text); err != nil {
		return fmt.Errorf("the mail server %s did not take the message: %w", s.host, err)
	}
	return nil
}

func (s *Sender) send(ctx context.Context, to, subject, text string) error {
	secure := &tls.Config{ServerName: s.host}
	var c net.Conn
	var err error
	if address := net.JoinHostPort(s.host, s.port); s.direct {
		c, err = (&tls.Dialer{Config: secure}).DialContext(ctx, "tcp", address)
	} else {
		c, err = (&net.Dialer{}).DialContext(ctx, "tcp", address)
	}
	if err != nil {
		return err
	}
	defer c.Close()
	end, _ := ctx.Deadline()
	c.SetDeadline(end)
	m, err := smtp.NewClient(c, s.host)
	if err != nil {
		return err
	}
	if !s.direct {
		if ok, _ := m.Extension("STARTTLS"); ok {
			if err := m.StartTLS(secure); err != nil {
				return err
			}
		} else if !local(s.host) {
			// The message contains a link that logs somebody in.
			return errors.New("it does not support encryption")
		}
	}
	if s.user != "" {
		if err := m.Auth(smtp.PlainAuth("", s.user, s.password, s.host)); err != nil {
			return err
		}
	}
	if err := m.Mail(s.from.Address); err != nil {
		return err
	}
	if err := m.Rcpt(to); err != nil {
		return err
	}
	w, err := m.Data()
	if err != nil {
		return err
	}
	id := make([]byte, 16)
	rand.Read(id)
	_, domain, _ := strings.Cut(s.from.Address, "@")
	head := []string{"From: " + s.from.String(), "To: <" + to + ">", "Subject: " + subject, "Date: " + time.Now().Format(time.RFC1123Z),
		"Message-ID: <" + hex.EncodeToString(id) + "@" + domain + ">", "Auto-Submitted: auto-generated",
		"MIME-Version: 1.0", "Content-Type: text/plain; charset=utf-8", "Content-Transfer-Encoding: 8bit"}
	if _, err := fmt.Fprintf(w, "%s\r\n\r\n%s\r\n", strings.Join(head, "\r\n"), strings.ReplaceAll(strings.TrimSpace(text), "\n", "\r\n")); err != nil {
		return err
	}
	if err := w.Close(); err != nil {
		return err
	}
	m.Quit() // the message is delivered already
	return nil
}
