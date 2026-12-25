package repo

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

// GitHub answers only 60 questions an hour to an address that is not logged
// in, and everybody who uses this server shares them. Git itself has no such
// limit, so what git can tell is asked with git.

// Hub is a flake reference such as github:owner/repo/ref?dir=sub.
type Hub struct{ Owner, Repo, Ref, Dir string }

var (
	hubOwner = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,99}$`)
	hubRepo  = regexp.MustCompile(`^[A-Za-z0-9._-]{1,100}$`)
	fullID   = regexp.MustCompile(`^[0-9a-f]{40}$`)
)

// ParseHub reads a flake reference. It is false for everything but a branch, a
// tag or the default branch of a repository on GitHub.
func ParseHub(ref string) (Hub, bool) {
	rest, ok := strings.CutPrefix(ref, "github:")
	if !ok {
		return Hub{}, false
	}
	rest, query, _ := strings.Cut(rest, "?")
	p := strings.SplitN(rest, "/", 3)
	if len(p) < 2 || !hubOwner.MatchString(p[0]) || !hubRepo.MatchString(p[1]) || p[1] == "." || p[1] == ".." {
		return Hub{}, false
	}
	h := Hub{Owner: p[0], Repo: p[1]}
	if len(p) == 3 {
		h.Ref = p[2]
	}
	for _, q := range strings.Split(query, "&") {
		key, value, _ := strings.Cut(q, "=")
		value, err := url.PathUnescape(value)
		switch {
		case err != nil:
			return Hub{}, false
		case key == "":
		case key == "dir":
			h.Dir = value
		case key == "ref" && h.Ref == "":
			h.Ref = value
		default: // a commit, another server, or something new
			return Hub{}, false
		}
	}
	if h.Ref != "" && (!refName.MatchString(h.Ref) || strings.Contains(h.Ref, "..")) || fullID.MatchString(h.Ref) {
		return Hub{}, false
	}
	return h, true
}

// Same reports whether two references name the same thing. GitHub does not
// care about the case of an owner and a repository.
func (h Hub) Same(o Hub) bool {
	return strings.EqualFold(h.Owner, o.Owner) && strings.EqualFold(h.Repo, o.Repo) && h.Ref == o.Ref && h.Dir == o.Dir
}

func (h Hub) at(commit string) string {
	s := "github:" + h.Owner + "/" + h.Repo + "/" + commit
	if h.Dir != "" {
		s += "?dir=" + (&url.URL{Path: h.Dir}).EscapedPath()
	}
	return s
}

// Pins finds the commits that branches and tags on GitHub point to, and
// remembers them for a few minutes.
type Pins struct {
	GitHub string // folder with repositories to use instead of github.com, for tests

	mu    sync.Mutex
	asked map[string]*pin
}

type pin struct {
	done   chan struct{}
	commit string
	until  time.Time
}

const (
	pinFor  = 5 * time.Minute
	pinWait = 15 * time.Second
)

// asking limits how many programs ask GitHub at the same time.
var asking = make(chan struct{}, 8)

// Pin returns the reference with the commit it points to now. It is empty when
// there is nothing to look up or git cannot tell, for example because the
// repository is private. Nix then has to ask GitHub itself.
func (p *Pins) Pin(ctx context.Context, ref string) string {
	h, ok := ParseHub(ref)
	if !ok {
		return ""
	}
	key := strings.ToLower(h.Owner+"/"+h.Repo) + " " + h.Ref
	p.mu.Lock()
	a := p.asked[key]
	if a == nil || !a.until.IsZero() && time.Now().After(a.until) {
		for k, old := range p.asked {
			if !old.until.IsZero() && time.Now().After(old.until) {
				delete(p.asked, k)
			}
		}
		if p.asked == nil {
			p.asked = map[string]*pin{}
		}
		a = &pin{done: make(chan struct{})}
		p.asked[key] = a
		// Others may wait for the answer as well, so it does not end with the
		// request that asked first.
		go func(ctx context.Context) {
			commit := p.ask(ctx, h)
			p.mu.Lock()
			defer p.mu.Unlock()
			a.commit, a.until = commit, time.Now().Add(pinFor)
			if commit == "" { // the next one may have more luck
				delete(p.asked, key)
			}
			close(a.done)
		}(context.WithoutCancel(ctx))
	}
	p.mu.Unlock()
	select {
	case <-a.done:
	case <-ctx.Done():
		return ""
	}
	if a.commit == "" {
		return ""
	}
	return h.at(a.commit)
}

// All pins several references at the same time. Those that git cannot tell are
// missing in the result.
func (p *Pins) All(ctx context.Context, refs map[string]string) map[string]string {
	var (
		wg  sync.WaitGroup
		mu  sync.Mutex
		out = map[string]string{}
	)
	for name, ref := range refs {
		wg.Go(func() {
			if pinned := p.Pin(ctx, ref); pinned != "" {
				mu.Lock()
				defer mu.Unlock()
				out[name] = pinned
			}
		})
	}
	wg.Wait()
	return out
}

func (p *Pins) ask(ctx context.Context, h Hub) string {
	asking <- struct{}{}
	defer func() { <-asking }()
	ctx, cancel := context.WithTimeout(ctx, pinWait)
	defer cancel()
	names := []string{"HEAD"}
	if strings.HasPrefix(h.Ref, "refs/") {
		names = []string{h.Ref, h.Ref + "^{}"}
	} else if h.Ref != "" && h.Ref != "HEAD" {
		names = []string{"refs/heads/" + h.Ref, "refs/tags/" + h.Ref, "refs/tags/" + h.Ref + "^{}"}
	}
	refs, err := lsRemote(ctx, p.GitHub, h.Owner, h.Repo, names...)
	if err != nil {
		return ""
	}
	if len(names) == 3 && refs[names[0]] != "" {
		if refs[names[1]] != "" {
			return "" // both a branch and a tag, Nix knows which one it takes
		}
		return refs[names[0]]
	}
	for i := len(names) - 1; i >= 0; i-- { // the commit behind an annotated tag comes first
		if id := refs[names[i]]; id != "" {
			return id
		}
	}
	return ""
}

// remote returns the address of a repository on GitHub, or its folder in base,
// and the environment to read it with.
func remote(base, owner, repo string) (string, []string) {
	if base != "" {
		return filepath.Join(base, owner, repo), append([]string{"GIT_ALLOW_PROTOCOL=file"}, isolated...)
	}
	// Without an answer to questions about a password, private repositories
	// fail at once.
	return "https://github.com/" + owner + "/" + repo, append([]string{"GIT_ALLOW_PROTOCOL=https", "GIT_ASKPASS=true"}, isolated...)
}

func lsRemote(ctx context.Context, base, owner, repo string, names ...string) (map[string]string, error) {
	address, env := remote(base, owner, repo)
	out, err := run(ctx, env, nil, append([]string{"-c", "http.followRedirects=initial", "ls-remote", "--quiet", "--end-of-options", address}, names...)...)
	if err != nil {
		return nil, err
	}
	refs := map[string]string{}
	for _, l := range strings.Split(string(out), "\n") {
		if id, name, ok := strings.Cut(l, "\t"); ok && fullID.MatchString(id) {
			refs[name] = id
		}
	}
	return refs, nil
}

// HubTags lists the tags of a repository on GitHub. Base is a folder with
// repositories to use instead, for tests.
func HubTags(ctx context.Context, base, owner, repo string) ([]string, error) {
	refs, err := lsRemote(ctx, base, owner, repo, "refs/tags/*")
	if err != nil {
		return nil, err
	}
	var out []string
	for name := range refs {
		if tag, ok := strings.CutPrefix(name, "refs/tags/"); ok && !strings.HasSuffix(tag, "^{}") {
			out = append(out, tag)
		}
	}
	return out, nil
}

// Look is a glance into a repository.
type Look struct {
	Commit string
	Date   time.Time
	Files  []string // names in the top folder
}

// LookAt reads the top folder of a repository on GitHub without downloading its
// files. Without a ref it reads the default branch.
func LookAt(ctx context.Context, base, owner, repo, ref string) (*Look, error) {
	if ref == "" {
		ref = "HEAD"
	} else if !refName.MatchString(ref) || strings.Contains(ref, "..") {
		return nil, ErrNoCommit
	}
	dir, err := os.MkdirTemp("", "nixplore-look-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	r, err := Open(ctx, filepath.Join(dir, "x.git"))
	if err != nil {
		return nil, err
	}
	address, env := remote(base, owner, repo)
	if _, err := run(ctx, env, nil, "--git-dir="+r.Dir, "-c", "http.followRedirects=initial", "fetch", "--quiet", "--depth=1", "--no-tags", "--filter=blob:none", "--end-of-options", address, ref); err != nil {
		return nil, fmt.Errorf("%s cannot be read: %w", address, err)
	}
	about, err := r.git(ctx, nil, "log", "-1", "--format=%H %cI", "FETCH_HEAD")
	if err != nil {
		return nil, err
	}
	id, date, _ := strings.Cut(strings.TrimSpace(string(about)), " ")
	l := &Look{Commit: id}
	if l.Date, err = time.Parse(time.RFC3339, date); err != nil {
		return nil, err
	}
	names, err := r.git(ctx, nil, "ls-tree", "--name-only", "-z", "FETCH_HEAD")
	l.Files = strings.Split(strings.TrimRight(string(names), "\x00"), "\x00")
	return l, err
}
