package server

import (
	"strings"
	"testing"

	"nixplore/internal/app"
	"nixplore/internal/hosting"
)

func TestDocs(t *testing.T) {
	s := start(t, true)
	s.app.SignUp = true
	s.app.Clients = map[hosting.ID]hosting.Client{hosting.GitHub: {ID: "id", Secret: "secret"}}
	s.app.Limits = app.Limits{KeepDays: 7}
	v := s.browser()
	v.get("/").is(200).has(`href="/docs/install"`, `href="/docs/privacy"`, `href="/docs/terms"`, "not affiliated").hasNot(`href="/install.sh"`)
	v.get("/docs/install").is(200).has("--dry-run", "channels.nixos.org", s.url+"/install.sh", "Show the script", `aria-current="page"`)
	v.get("/docs/privacy").is(200).has("7 days", "GitHub", "the administrator of this website")
	v.get("/docs/terms").is(200).has("not affiliated with", "NixOS Foundation")
	v.get("/login").is(200).has("terms of use", "privacy policy")

	// A server of one person has no visitors to inform.
	local := start(t, false).browser()
	local.get("/").is(200).has(`href="/docs/install"`, "not affiliated").hasNot("/docs/privacy", "/docs/terms")
	local.get("/docs/privacy").is(404).has("belongs to one person")
	local.get("/docs/install").is(200).hasNot("/docs/terms")
}

func TestContact(t *testing.T) {
	for text, want := range map[string]contact{
		"Jane Doe <jane@example.org>": {"Jane Doe", "mailto:jane@example.org", "jane@example.org"},
		"jane@example.org":            {"", "mailto:jane@example.org", "jane@example.org"},
		"https://example.org/contact": {"", "https://example.org/contact", "https://example.org/contact"},
	} {
		c, err := parseContact(text)
		if err != nil || *c != want {
			t.Errorf("%s: %+v %v", text, c, err)
		}
		if err != nil {
			continue
		}
		p, err := loadPages()
		if err != nil {
			t.Fatal(err)
		}
		var b strings.Builder
		if err := p.parts.ExecuteTemplate(&b, "contact", c); err != nil || !strings.Contains(b.String(), `<a href="`+want.Link+`">`+want.Text+`</a>`) {
			t.Errorf("%s: %s %v", text, &b, err)
		}
	}
	if c, err := parseContact(""); c != nil || err != nil {
		t.Errorf("no contact: %+v %v", c, err)
	}
	for _, text := range []string{"jane", "javascript:alert(1)", "https://"} {
		if _, err := parseContact(text); err == nil {
			t.Errorf("%q was accepted", text)
		}
	}
}
