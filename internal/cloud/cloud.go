// Package cloud rents servers at cloud providers: for people in their own
// account there, and for the builds of this server.
package cloud

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"
)

// ID names a provider.
type ID string

// The providers.
const (
	Hetzner      ID = "hetzner"
	DigitalOcean ID = "digitalocean"
)

// Size is a kind of server.
type Size struct {
	ID        string  `json:"id"`
	Cores     int     `json:"cores"`
	Dedicated bool    `json:"dedicated,omitempty" jsonschema:"the cores are not shared with other customers"`
	MemoryMiB int     `json:"memory_mib"`
	DiskGB    int     `json:"disk_gb"`
	System    string  `json:"system" jsonschema:"platform, such as x86_64-linux"`
	Offers    []Offer `json:"offers" jsonschema:"where it is available, and for how much"`
}

// Offer is the price of a size in a place.
type Offer struct {
	Location string  `json:"location"`
	City     string  `json:"city,omitempty"`
	Monthly  float64 `json:"monthly"`
	Hourly   float64 `json:"hourly"`
	Currency string  `json:"currency"`
}

// Price is the price in words.
func (o Offer) Price() string {
	sign, after := map[string]string{"EUR": "€", "USD": "$"}[o.Currency], ""
	if sign == "" {
		after = " " + o.Currency
	}
	return fmt.Sprintf("%s%.2f%s a month", sign, o.Monthly, after)
}

// Offer finds the price in a location; without a name it is the cheapest.
func (s Size) Offer(location string) (Offer, bool) {
	var best Offer
	found := false
	for _, o := range s.Offers {
		if (location == "" || o.Location == location) && (!found || o.Monthly < best.Monthly) {
			best, found = o, true
		}
	}
	return best, found
}

// Server is a rented server.
type Server struct {
	ID      string
	Name    string
	IP      string // empty until the provider has assigned one
	Running bool
	Created time.Time
}

// Request describes a server to create.
type Request struct {
	Name, Size, Location string
	// Script runs as root on the first start.
	Script string
	// Tag marks the server, so that it is found again.
	Tag string
}

// Provider is a cloud provider. The token of an account comes with each call.
type Provider interface {
	About() About
	// Sizes lists what can be ordered now, the cheapest first.
	Sizes(ctx context.Context, token string) ([]Size, error)
	Create(ctx context.Context, token string, r Request) (Server, error)
	Server(ctx context.Context, token, id string) (Server, error)
	// Delete succeeds when the server is gone already.
	Delete(ctx context.Context, token, id string) error
	List(ctx context.Context, token, tag string) ([]Server, error)
}

// About describes a provider.
type About struct {
	ID    ID
	Title string
	// TokenPage is where a person creates a token, and TokenRights is what it
	// has to allow.
	TokenPage, TokenRights string
	// StaticNetwork is set when servers get no address over DHCP.
	StaticNetwork bool
}

// Providers lists all providers.
func Providers() []Provider {
	return []Provider{&hetzner{rest{base: "https://api.hetzner.cloud/v1", title: "Hetzner"}}, &digitalOcean{rest{base: "https://api.digitalocean.com/v2", title: "DigitalOcean"}}}
}

// Find returns the provider with a name.
func Find(list []Provider, id ID) (Provider, bool) {
	i := slices.IndexFunc(list, func(p Provider) bool { return p.About().ID == id })
	if i < 0 {
		return nil, false
	}
	return list[i], true
}

var (
	// ErrLogin is returned when the provider does not accept the token.
	ErrLogin = errors.New("the token is refused")
	// ErrNotFound is returned when a server does not exist.
	ErrNotFound = errors.New("there is no such server")
)

var client = &http.Client{Timeout: 30 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error {
	return http.ErrUseLastResponse // requests carry secrets
}}

// rest talks JSON to a provider.
type rest struct{ base, title string }

func (c rest) call(ctx context.Context, token, method, path string, in, out any) error {
	var body io.Reader
	if in != nil {
		data, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(data)
	}
	r, err := http.NewRequestWithContext(ctx, method, c.base+path, body)
	if err != nil {
		return err
	}
	r.Header.Set("Authorization", "Bearer "+token)
	r.Header.Set("Accept", "application/json")
	r.Header.Set("User-Agent", "nixplore")
	if in != nil {
		r.Header.Set("Content-Type", "application/json")
	}
	res, err := client.Do(r)
	if err != nil {
		if ctx.Err() != nil {
			return context.Cause(ctx)
		}
		return fmt.Errorf("%s does not answer, try it again later", c.title)
	}
	defer res.Body.Close()
	data, err := io.ReadAll(io.LimitReader(res.Body, 16<<20))
	if err != nil {
		return fmt.Errorf("the answer of %s is incomplete, try it again later", c.title)
	}
	switch {
	case res.StatusCode == http.StatusNotFound:
		return ErrNotFound
	case res.StatusCode == http.StatusUnauthorized:
		return ErrLogin
	case res.StatusCode >= 300:
		// Hetzner puts the message into an object, DigitalOcean does not.
		var e struct {
			Message string
			Error   json.RawMessage
		}
		json.Unmarshal(data, &e)
		var inner struct{ Message string }
		if json.Unmarshal(e.Error, &inner) == nil && inner.Message != "" {
			e.Message = inner.Message
		}
		if e.Message == "" {
			e.Message = res.Status
		}
		return fmt.Errorf("%s says: %s", c.title, e.Message)
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(data, out); err != nil {
		return fmt.Errorf("the answer of %s cannot be read: %w", c.title, err)
	}
	return nil
}

func byPrice(l []Size) []Size {
	l = slices.DeleteFunc(l, func(s Size) bool { return len(s.Offers) == 0 })
	for _, s := range l {
		slices.SortFunc(s.Offers, func(a, b Offer) int { return strings.Compare(a.Location, b.Location) })
	}
	slices.SortStableFunc(l, func(a, b Size) int {
		x, _ := a.Offer("")
		y, _ := b.Offer("")
		switch {
		case x.Monthly < y.Monthly:
			return -1
		case x.Monthly > y.Monthly:
			return 1
		}
		return strings.Compare(a.ID, b.ID)
	})
	return l
}

// Script prepares a new server: it gets a host key that is known before the
// first connection, and lets one key log in as root. It works with every
// provider, and leaves no keys in the account there.
func Script(hostKey, hostPublic, authorized string) string {
	quote := func(s string) string { return "'" + strings.ReplaceAll(strings.TrimSpace(s), "'", `'\''`) + "'" }
	return `#!/bin/sh
umask 077
mkdir -p /root/.ssh
printf '%s\n' ` + quote(authorized) + ` >/root/.ssh/authorized_keys
rm -f /etc/ssh/ssh_host_*
printf '%s\n' ` + quote(hostKey) + ` >/etc/ssh/ssh_host_ed25519_key
printf '%s\n' ` + quote(hostPublic) + ` >/etc/ssh/ssh_host_ed25519_key.pub
# Nobody needs the password that some providers send by mail, and an expired
# one would keep the key out too.
passwd -l root
chage -d "$(date +%Y-%m-%d)" -M 99999 root
systemctl restart ssh.service || systemctl restart sshd.service
`
}
