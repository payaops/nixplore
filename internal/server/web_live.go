package server

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"nixplore/internal/app"
)

// patience is how many seconds a request of a page waits for news. Many
// proxies give up after a minute.
const patience = 25

// live is an element of a page that notices changes made elsewhere: in another
// window, on the command line or by an agent. app.js does the rest.
type live struct {
	Flake string // empty for everything of the account
	Jobs  bool   // the page shows jobs
	Seen  string // the state that the page shows
	Swap  bool   // sent together with another part of the page

	Changed string // how the page reacts: "page" to draw it again, "notice" to show the message only
	Notice  *flash
	Redraw  bool // the message has a button that draws the page again
}

// URL is the address that answers when something has changed.
func (l *live) URL() string {
	if l.Seen == "" {
		return ""
	}
	q := url.Values{"seen": {l.Seen}}
	if l.Flake != "" {
		q.Set("flake", l.Flake)
	}
	if l.Jobs {
		q.Set("jobs", "1")
	}
	return "/ui/live?" + q.Encode()
}

// live returns the element for a page. It is nil when there is nothing to
// follow, such as for visitors and for flakes of others.
func (s *Server) live(r *http.Request, flake string, jobs bool) *live {
	c, err := run[*app.Changes](s, r, "watch_changes", app.WatchRequest{Flake: flake, NoJobs: !jobs})
	if err != nil {
		return nil
	}
	// The address of a page can also be a secret one, so take the name.
	return &live{Flake: c.Flake, Jobs: jobs, Seen: c.Seen}
}

// changes waits until something is different from what a page shows.
func (s *Server) changes(w http.ResponseWriter, r *http.Request) error {
	if err := needUser(r); err != nil {
		return err
	}
	l := &live{Flake: r.FormValue("flake"), Jobs: r.FormValue("jobs") != "", Seen: r.FormValue("seen")}
	c, err := run[*app.Changes](s, r, "watch_changes", app.WatchRequest{Flake: l.Flake, Seen: l.Seen, Wait: patience, NoJobs: !l.Jobs})
	if p := new(app.Problem); errors.As(err, &p) && p.Code == app.NotFound {
		l.Seen, l.Changed = "", "notice"
		l.Notice = &flash{"warn", "This flake was deleted or renamed elsewhere. [See your flakes](/)"}
		s.piece(w, l, "live")
		return nil
	}
	if err != nil {
		return err
	}
	l.Seen = c.Seen
	switch {
	case !c.Changed:
	case !strings.EqualFold(c.Flake, l.Flake):
		l.Seen, l.Changed = "", "notice"
		l.Notice = &flash{"warn", fmt.Sprintf("This flake was renamed elsewhere. [Go on with %s](/%s)", c.Flake, c.Flake)}
	default:
		l.Changed = "page"
		if n := len(c.Edits); n > 0 && l.Flake != "" {
			var list []string
			for _, e := range c.Edits[max(0, n-3):] {
				list = append(list, "- "+strings.ReplaceAll(e.Summary, "\n", "  \n  "))
			}
			if n > 3 {
				list = append([]string{fmt.Sprintf("- %d other changes", n-3)}, list...)
			}
			l.Notice, l.Redraw = &flash{Text: "This flake was changed elsewhere:\n\n" + strings.Join(list, "\n")}, true
		}
	}
	s.piece(w, l, "live")
	return nil
}
