package server

import (
	"fmt"
	"net/http"
	"net/mail"
	"net/url"
	"strings"

	"nixplore/internal/app"
	"nixplore/internal/deploy"
)

// contact is who runs the website.
type contact struct {
	Name string // may be empty
	Link string // mailto: or https:
	Text string // of the link
}

// parseContact reads the option --contact.
func parseContact(text string) (*contact, error) {
	if text = strings.TrimSpace(text); text == "" {
		return nil, nil
	}
	if u, err := url.Parse(text); err == nil && (u.Scheme == "https" || u.Scheme == "http") && u.Host != "" {
		return &contact{Link: text, Text: text}, nil
	}
	a, err := mail.ParseAddress(text)
	if err != nil {
		return nil, fmt.Errorf("%q cannot be the contact, expected something like \"Jane Doe <jane@example.org>\" or https://example.org/contact", text)
	}
	return &contact{Name: a.Name, Link: (&url.URL{Scheme: "mailto", Opaque: url.PathEscape(a.Address)}).String(), Text: a.Address}, nil
}

func (s *Server) docsRoutes(m *http.ServeMux) {
	m.Handle("GET /docs", http.RedirectHandler("/help", http.StatusSeeOther))
	s.on(m, "GET /docs/install", s.installDocs)
	s.on(m, "GET /docs/privacy", s.legal("Privacy policy", "privacy"))
	s.on(m, "GET /docs/terms", s.legal("Terms of use", "terms"))
}

// installDocs explains the install script.
func (s *Server) installDocs(w http.ResponseWriter, r *http.Request) error {
	s.page(w, http.StatusOK, "docs-install", s.view(w, r, "Install script", data{"Base": s.base(r), "Usage": deploy.Usage(), "Script": deploy.Script(deploy.Settings{})}))
	return nil
}

// legal shows the privacy policy or the terms. They are about a website for
// others: without accounts, nixplore is a program of the person at this computer.
func (s *Server) legal(title, name string) func(w http.ResponseWriter, r *http.Request) error {
	return func(w http.ResponseWriter, r *http.Request) error {
		if !s.app.Accounts {
			return &app.Problem{Code: app.NotFound, Message: "this server belongs to one person and has no accounts, so it has no privacy policy and no terms of use. What you make stays on the computer it runs on, unless you share it"}
		}
		var logins []string
		for _, x := range s.app.SignIns() {
			logins = append(logins, x.Title)
		}
		d := data{"Base": s.base(r), "Contact": s.contact, "Logins": strings.Join(logins, ", "), "Mail": s.app.Mail != nil, "Limits": s.app.Limits}
		if s.app.Builds != nil {
			d["Apart"] = s.app.Builds.Title()
		}
		s.page(w, http.StatusOK, "docs-"+name, s.view(w, r, title, d))
		return nil
	}
}
