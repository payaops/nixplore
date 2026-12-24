package repo

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"golang.org/x/crypto/ssh"

	"nixplore/internal/model"
)

// Remote is a repository to push to.
type Remote struct {
	URL      string
	Username string
	Secret   string // access token for https, private key for ssh
	// Own uses the git configuration, keys and logins of the user who runs
	// nixplore. Only for installations with a single user.
	Own        bool
	KnownHosts string // file that remembers the keys of SSH servers
}

var scpLike = regexp.MustCompile(`^([A-Za-z0-9_.-]+)@([A-Za-z0-9.-]+):([^/].*)$`)

// ParseRemote checks the address of a mirror and returns it in its normal form.
func ParseRemote(address string) (string, error) {
	address = strings.TrimSpace(address)
	if m := scpLike.FindStringSubmatch(address); m != nil {
		address = "ssh://" + m[1] + "@" + m[2] + "/" + m[3]
	}
	u, err := url.Parse(address)
	if err != nil || u.Host == "" || strings.Trim(u.Path, "/") == "" {
		return "", model.Invalid("%q is not the address of a repository, expected something like https://github.com/you/flake or git@github.com:you/flake.git", address)
	}
	if u.Scheme != "https" && u.Scheme != "ssh" {
		return "", model.Invalid("mirrors are pushed over https or ssh, not %s", u.Scheme)
	}
	if _, has := u.User.Password(); has {
		return "", model.Invalid("leave the password out of the address and enter it as the access token")
	}
	if u.Scheme == "https" {
		u.User = nil
	} else if u.User == nil {
		u.User = url.User("git")
	}
	if strings.HasPrefix(u.Hostname(), "-") || strings.HasPrefix(u.User.Username(), "-") {
		return "", model.Invalid("%q is not a valid address", address)
	}
	u.RawQuery, u.Fragment = "", ""
	return u.String(), nil
}

// CheckPublic refuses addresses inside of the network of the server. People
// with an account must not reach other services through it.
func CheckPublic(ctx context.Context, address string) error {
	u, err := url.Parse(address)
	if err != nil {
		return err
	}
	_, err = PublicIP(ctx, u.Hostname())
	return err
}

// PublicIP looks a name up and refuses it when one of its addresses is inside
// of the network of the server.
func PublicIP(ctx context.Context, host string) (netip.Addr, error) {
	ips, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
	if err != nil || len(ips) == 0 {
		return netip.Addr{}, model.Invalid("%s cannot be found", host)
	}
	for _, ip := range ips {
		if ip = ip.Unmap(); !ip.IsGlobalUnicast() || ip.IsPrivate() || shared.Contains(ip) {
			return netip.Addr{}, model.Invalid("%s is inside of the network of this server", host)
		}
	}
	return ips[0].Unmap(), nil
}

var shared = netip.MustParsePrefix("100.64.0.0/10")

// NewKey creates a key pair for a mirror.
func NewKey(comment string) (private, public string, err error) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return "", "", err
	}
	block, err := ssh.MarshalPrivateKey(priv, comment)
	if err != nil {
		return "", "", err
	}
	key, err := ssh.NewPublicKey(pub)
	if err != nil {
		return "", "", err
	}
	return string(pem.EncodeToMemory(block)), strings.TrimSpace(string(ssh.MarshalAuthorizedKey(key))) + " " + comment, nil
}

// ErrDiverged is returned when the remote has commits of its own.
var ErrDiverged = errors.New("the repository contains commits that did not come from nixplore; push with force to replace them")

// ErrLogin is returned when the remote does not accept the user or the token.
var ErrLogin = errors.New("refuses the login: check the user name, and that the access token may write to the repository")

// Push sends the main branch and all tags to a remote.
func (r *Repo) Push(ctx context.Context, to Remote, force bool) error {
	env := append([]string{"GIT_ALLOW_PROTOCOL=https:ssh"}, isolated...)
	args := []string{"--git-dir=" + r.Dir, "-c", "http.followRedirects=false"}
	if to.Own {
		env = []string{"GIT_ALLOW_PROTOCOL=https:ssh:file", "GIT_TERMINAL_PROMPT=0", "LC_ALL=C"}
	}
	sshOptions := " -o BatchMode=yes -o ConnectTimeout=15 -o StrictHostKeyChecking=accept-new"
	switch {
	case strings.HasPrefix(to.URL, "ssh://") && to.Secret != "":
		dir, err := os.MkdirTemp("", "nixplore-key-")
		if err != nil {
			return err
		}
		defer os.RemoveAll(dir)
		key := filepath.Join(dir, "key")
		if err := os.WriteFile(key, []byte(to.Secret), 0o600); err != nil {
			return err
		}
		env = append(env, "GIT_SSH_COMMAND=ssh -F none -i "+quote(key)+" -o IdentitiesOnly=yes -o UserKnownHostsFile="+quote(to.KnownHosts)+sshOptions)
	case strings.HasPrefix(to.URL, "ssh://") && to.Own:
		env = append(env, "GIT_SSH_COMMAND=ssh"+sshOptions)
	case to.Secret != "":
		user := to.Username
		if user == "" {
			user = "git"
		}
		// The secret travels through the environment, other users could read
		// the arguments of a process.
		env = append(env, "NIXPLORE_USERNAME="+user, "NIXPLORE_SECRET="+to.Secret)
		args = append(args, "-c", "credential.helper=", "-c", `credential.helper=!f() { test "$1" = get && printf 'username=%s\npassword=%s\n' "$NIXPLORE_USERNAME" "$NIXPLORE_SECRET"; }; f`)
	}
	args = append(args, "push", "--quiet", "--porcelain")
	if force {
		args = append(args, "--force")
	}
	args = append(args, "--end-of-options", to.URL, "refs/heads/main:refs/heads/main", "refs/tags/*:refs/tags/*")
	_, err := run(ctx, env, nil, args...)
	var e *Error
	if !errors.As(err, &e) {
		return err
	}
	out := e.Output
	if to.Secret != "" {
		out = strings.ReplaceAll(out, to.Secret, "…")
	}
	host := hideSecret(to.URL)
	switch {
	case strings.Contains(e.Status, "[remote rejected]"):
		_, why, _ := strings.Cut(e.Status, "[remote rejected]")
		why, _, _ = strings.Cut(why, "\n")
		return fmt.Errorf("%s refuses the changes: %s", host, strings.Trim(why, " ()"))
	case strings.Contains(e.Status, "[rejected]"):
		return ErrDiverged
	case strings.Contains(out, "Authentication failed") || strings.Contains(out, "could not read Username") || strings.Contains(out, "403"):
		return fmt.Errorf("%s %w", host, ErrLogin)
	case strings.Contains(out, "Permission denied"):
		return fmt.Errorf("%s refuses the key: add the public key of this mirror to the repository, with write access", host)
	case strings.Contains(out, "not found") || strings.Contains(out, "does not exist") || strings.Contains(out, "does not appear to be a git repository"):
		return fmt.Errorf("%s does not exist, or the login may not see it. Create an empty repository first", host)
	case strings.Contains(out, "Could not resolve host"):
		return fmt.Errorf("the server of %s cannot be found", host)
	}
	return &Error{Output: out, Err: e.Err}
}

func quote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }
