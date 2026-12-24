// Package repo stores releases in bare git repositories and lets others read
// them over HTTP.
package repo

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"

	"nixplore/internal/gen"
	"nixplore/internal/model"
)

// ErrMissing is returned when git is not installed.
var ErrMissing = errors.New("git is not installed on this machine")

// Repo is a bare repository.
type Repo struct {
	Dir string
}

// Person is an author of commits.
type Person struct{ Name, Email string }

// Commit describes a commit to create on the main branch.
type Commit struct {
	Tree    []gen.File
	Message string
	Author  Person
	Tag     string
	When    time.Time
}

// isolated keeps the configuration of the user and of the system from changing
// how git behaves.
var isolated = []string{"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_TERMINAL_PROMPT=0", "LC_ALL=C"}

func command(ctx context.Context, env []string, args ...string) (*exec.Cmd, error) {
	bin, err := exec.LookPath("git")
	if err != nil {
		return nil, ErrMissing
	}
	cmd := exec.CommandContext(ctx, bin, args...)
	for _, v := range os.Environ() {
		if !strings.HasPrefix(v, "GIT_") || strings.HasPrefix(v, "GIT_SSL_") { // the CA bundle is fine
			cmd.Env = append(cmd.Env, v)
		}
	}
	cmd.Env = append(cmd.Env, env...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM) }
	cmd.WaitDelay = 5 * time.Second
	return cmd, nil
}

// run executes git and returns its output.
func run(ctx context.Context, env []string, stdin io.Reader, args ...string) ([]byte, error) {
	cmd, err := command(ctx, env, args...)
	if err != nil {
		return nil, err
	}
	var out, errs bytes.Buffer
	cmd.Stdin, cmd.Stdout, cmd.Stderr = stdin, &out, &errs
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return nil, context.Cause(ctx)
		}
		return nil, &Error{Output: strings.TrimSpace(errs.String()), Status: strings.TrimSpace(out.String()), Err: err}
	}
	return out.Bytes(), nil
}

// Error is a failed git command.
type Error struct {
	Output string
	Status string // what a push printed for each branch and tag
	Err    error
}

func (e *Error) Unwrap() error { return e.Err }

func (e *Error) Error() string {
	var out []string
	for _, l := range strings.Split(e.Output, "\n") {
		if l = strings.TrimSpace(l); l != "" && !strings.HasPrefix(l, "hint:") {
			out = append(out, l)
		}
	}
	if len(out) == 0 {
		return "git: " + e.Err.Error()
	}
	return "git: " + strings.Join(out[max(0, len(out)-4):], "\n")
}

// Open opens the repository at dir and creates it when it does not exist.
func Open(ctx context.Context, dir string) (*Repo, error) {
	r := &Repo{Dir: dir}
	if _, err := os.Stat(filepath.Join(dir, "HEAD")); err == nil {
		return r, nil
	}
	if err := os.MkdirAll(filepath.Dir(dir), 0o700); err != nil {
		return nil, err
	}
	if _, err := run(ctx, isolated, nil, "init", "--quiet", "--bare", "--initial-branch=main", "--template=", dir); err != nil {
		return nil, err
	}
	// Nix fetches single commits by their hash.
	return r, os.WriteFile(filepath.Join(dir, "config"), []byte("[core]\n\trepositoryformatversion = 0\n\tbare = true\n[uploadpack]\n\tallowReachableSHA1InWant = true\n[gc]\n\tauto = 0\n"), 0o600)
}

func (r *Repo) git(ctx context.Context, stdin io.Reader, args ...string) ([]byte, error) {
	return run(ctx, isolated, stdin, append([]string{"--git-dir=" + r.Dir}, args...)...)
}

// quotePath writes a path the way fast-import reads it.
func quotePath(p string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`).Replace(p) + `"`
}

func (p Person) stamp(t time.Time) string {
	clean := strings.NewReplacer("<", "", ">", "", "\n", " ")
	return fmt.Sprintf("%s <%s> %d +0000", strings.TrimSpace(clean.Replace(p.Name)), strings.TrimSpace(clean.Replace(p.Email)), t.Unix())
}

// Commit replaces the files on the main branch and returns the commit id.
func (r *Repo) Commit(ctx context.Context, c Commit) (string, error) {
	parent, err := r.Resolve(ctx, "main")
	if err != nil && !errors.Is(err, ErrNoCommit) {
		return "", err
	}
	var in bytes.Buffer
	data := func(s string) { fmt.Fprintf(&in, "data %d\n%s\n", len(s), s) }
	who := c.Author.stamp(c.When)
	fmt.Fprintf(&in, "commit refs/heads/main\nmark :1\nauthor %s\ncommitter %s\n", who, who)
	data(c.Message)
	if parent != "" {
		fmt.Fprintf(&in, "from %s\n", parent)
	}
	in.WriteString("deleteall\n")
	for _, f := range c.Tree {
		mode := "100644"
		if f.Executable {
			mode = "100755"
		}
		fmt.Fprintf(&in, "M %s inline %s\n", mode, quotePath(f.Path))
		data(f.Content)
	}
	if c.Tag != "" {
		fmt.Fprintf(&in, "tag %s\nfrom :1\ntagger %s\n", c.Tag, who)
		data(c.Message)
	}
	in.WriteString("done\n")
	if _, err := r.git(ctx, &in, "fast-import", "--quiet", "--done"); err != nil {
		return "", err
	}
	return r.Resolve(ctx, "main")
}

// ErrNoCommit is returned for a branch, tag or commit that does not exist.
var ErrNoCommit = errors.New("there is no such version")

var refName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/-]{0,100}$`)

// Resolve returns the commit a branch, a tag or a commit id stands for.
func (r *Repo) Resolve(ctx context.Context, ref string) (string, error) {
	if !refName.MatchString(ref) || strings.Contains(ref, "..") {
		return "", ErrNoCommit
	}
	out, err := r.git(ctx, nil, "rev-parse", "--verify", "--quiet", "--end-of-options", ref+"^{commit}")
	if err != nil {
		var e *Error
		if errors.As(err, &e) && e.Output == "" {
			return "", ErrNoCommit
		}
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

// Time returns when a commit was made.
func (r *Repo) Time(ctx context.Context, commit string) (time.Time, error) {
	out, err := r.git(ctx, nil, "show", "--no-patch", "--format=%ct", commit, "--")
	if err != nil {
		return time.Time{}, err
	}
	sec, err := strconv.ParseInt(strings.TrimSpace(string(out)), 10, 64)
	return time.Unix(sec, 0).UTC(), err
}

// Files reads all files of a commit.
func (r *Repo) Files(ctx context.Context, commit string) (gen.Tree, error) {
	out, err := r.git(ctx, nil, "archive", "--format=tar", commit)
	if err != nil {
		return nil, err
	}
	return untar(bytes.NewReader(out), 64<<20)
}

// File reads one file of a commit.
func (r *Repo) File(ctx context.Context, commit, path string) (string, error) {
	out, err := r.git(ctx, nil, "cat-file", "blob", commit+":"+path)
	return string(out), err
}

func untar(r io.Reader, limit int64) (gen.Tree, error) {
	var tree gen.Tree
	t := tar.NewReader(r)
	for {
		h, err := t.Next()
		if err == io.EOF {
			return tree, nil
		}
		if err != nil {
			return nil, err
		}
		if h.Typeflag != tar.TypeReg {
			continue
		}
		if limit -= h.Size; limit < 0 {
			return nil, model.Invalid("the repository is too large")
		}
		data, err := io.ReadAll(t)
		if err != nil {
			return nil, err
		}
		tree = append(tree, gen.File{Path: h.Name, Content: string(data), Executable: h.Mode&0o100 != 0})
	}
}

// Diff compares two commits. An empty from compares with nothing.
func (r *Repo) Diff(ctx context.Context, from, to string) (string, error) {
	if from == "" {
		from = "4b825dc642cb6eb9a060e54bf8d69288fbee4904" // the empty tree
	}
	out, err := r.git(ctx, nil, "diff", "--no-ext-diff", "--no-textconv", "--find-renames", from, to, "--")
	return string(out), err
}

// Formats of archives, by file extension.
var Formats = map[string]string{"tar.gz": "application/gzip", "zip": "application/zip"}

// Archive writes the files of a commit below the folder name. The same commit
// always gives the same bytes.
func (r *Repo) Archive(ctx context.Context, w io.Writer, commit, format, name string) error {
	cmd, err := command(ctx, isolated, "--git-dir="+r.Dir, "archive", "--format="+format, "--prefix="+name+"/", commit)
	if err != nil {
		return err
	}
	cmd.Stdout = w
	return cmd.Run()
}

// Fetch downloads the files of a remote repository without its history.
func Fetch(ctx context.Context, address, ref string, local bool) (gen.Tree, error) {
	dir, err := os.MkdirTemp("", "nixplore-fetch-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	r, err := Open(ctx, filepath.Join(dir, "x.git"))
	if err != nil {
		return nil, err
	}
	env := append([]string{"GIT_ALLOW_PROTOCOL=https"}, isolated...)
	if local { // the user's own machine: their keys and repositories may be used
		env = []string{"GIT_ALLOW_PROTOCOL=https:http:ssh:file:git", "GIT_TERMINAL_PROMPT=0", "LC_ALL=C"}
	}
	if ref == "" {
		ref = "HEAD"
	} else if !refName.MatchString(ref) {
		return nil, ErrNoCommit
	}
	if _, err := run(ctx, env, nil, "--git-dir="+r.Dir, "-c", "http.followRedirects=initial", "fetch", "--quiet", "--depth=1", "--no-tags", "--end-of-options", address, ref); err != nil {
		return nil, fmt.Errorf("%s cannot be read: %w", hideSecret(address), err)
	}
	return r.Files(ctx, "FETCH_HEAD")
}

// CloneURL converts a flake reference such as github:owner/repo/ref to the
// address of the repository and the ref.
func CloneURL(ref string) (address, rev string) {
	for prefix, host := range map[string]string{"github:": "https://github.com/", "gitlab:": "https://gitlab.com/", "sourcehut:": "https://git.sr.ht/"} {
		if rest, ok := strings.CutPrefix(ref, prefix); ok {
			rest, _, _ = strings.Cut(rest, "?")
			p := strings.SplitN(rest, "/", 3)
			if len(p) < 2 {
				return ref, ""
			}
			if len(p) == 3 {
				rev = p[2]
			}
			if o, err := url.PathUnescape(p[0]); err == nil { // subgroups are escaped
				p[0] = o
			}
			return host + p[0] + "/" + p[1], rev
		}
	}
	ref = strings.TrimPrefix(ref, "git+")
	if u, err := url.Parse(ref); err == nil && u.Scheme != "" {
		q := u.Query()
		if rev = q.Get("rev"); rev == "" {
			rev = strings.TrimPrefix(q.Get("ref"), "refs/heads/")
		}
		u.RawQuery = ""
		return u.String(), rev
	}
	return ref, ""
}

func hideSecret(address string) string {
	if u, err := url.Parse(address); err == nil {
		return u.Redacted()
	}
	return address
}
