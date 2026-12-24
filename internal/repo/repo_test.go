package repo

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/pem"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"nixplore/internal/gen"
)

var when = time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)

func example(t *testing.T) (*Repo, []string) {
	t.Helper()
	ctx := context.Background()
	r, err := Open(ctx, filepath.Join(t.TempDir(), "repos", "1.git"))
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for i, tree := range []gen.Tree{
		{{Path: "flake.nix", Content: "{ }\n"}, {Path: "odd \"name\"\\ü.txt", Content: "no newline"}, {Path: "bin/run", Content: "#!/bin/sh\n", Executable: true}},
		{{Path: "flake.nix", Content: "{ a = 1; }\n"}, {Path: "bin/run", Content: "#!/bin/sh\n"}},
	} {
		id, err := r.Commit(ctx, Commit{Tree: tree, Message: "Release", Author: Person{"A <B>", "a@example.org"}, Tag: []string{"v1", "v2"}[i], When: when})
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	return r, ids
}

func git(t *testing.T, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

func TestCommit(t *testing.T) {
	ctx := context.Background()
	r, ids := example(t)
	for ref, want := range map[string]string{"main": ids[1], "v1": ids[0], "v2": ids[1], ids[0]: ids[0], ids[0][:10]: ids[0]} {
		if id, err := r.Resolve(ctx, ref); err != nil || id != want {
			t.Errorf("%s is %s, %v", ref, id, err)
		}
	}
	for _, ref := range []string{"v3", "--help", "main..v1", "", "HEAD@{1}", "main:flake.nix"} {
		if _, err := r.Resolve(ctx, ref); !errors.Is(err, ErrNoCommit) {
			t.Errorf("%q: %v", ref, err)
		}
	}
	files, err := r.Files(ctx, ids[0])
	if err != nil || len(files) != 3 {
		t.Fatal(files, err)
	}
	if f, ok := files.Get("odd \"name\"\\ü.txt"); !ok || f.Content != "no newline" {
		t.Errorf("files %+v", files)
	}
	if f, _ := files.Get("bin/run"); !f.Executable {
		t.Error("the executable bit is lost")
	}
	if tm, err := r.Time(ctx, ids[0]); err != nil || !tm.Equal(when) {
		t.Errorf("time %v %v", tm, err)
	}
	diff, err := r.Diff(ctx, ids[0], ids[1])
	if err != nil || !strings.Contains(diff, "+{ a = 1; }") || !strings.Contains(diff, "deleted file") {
		t.Errorf("diff %v\n%s", err, diff)
	}
	if diff, err := r.Diff(ctx, "", ids[0]); err != nil || !strings.Contains(diff, "new file") {
		t.Errorf("first diff %v\n%s", err, diff)
	}
	git(t, "--git-dir="+r.Dir, "fsck", "--strict")
	if who := git(t, "--git-dir="+r.Dir, "log", "-1", "--format=%an|%ae"); who != "A B|a@example.org" {
		t.Errorf("author %s", who)
	}
	for format := range Formats {
		var a, b bytes.Buffer
		if err := r.Archive(ctx, &a, ids[0], format, "x-v1"); err != nil {
			t.Fatal(err)
		}
		r.Archive(ctx, &b, ids[0], format, "x-v1")
		if a.Len() == 0 || !bytes.Equal(a.Bytes(), b.Bytes()) {
			t.Errorf("%s archives differ", format)
		}
	}
}

func TestServe(t *testing.T) {
	r, ids := example(t)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /x.git/info/refs", r.ServeInfo)
	mux.HandleFunc("POST /x.git/git-upload-pack", r.ServePack)
	srv := httptest.NewServer(mux)
	defer srv.Close()
	for _, version := range []string{"0", "2"} {
		dir := filepath.Join(t.TempDir(), "clone")
		git(t, "-c", "protocol.version="+version, "clone", "--quiet", srv.URL+"/x.git", dir)
		if id := git(t, "-C", dir, "rev-parse", "HEAD"); id != ids[1] {
			t.Errorf("protocol %s: cloned %s", version, id)
		}
		if tags := git(t, "-C", dir, "tag"); tags != "v1\nv2" {
			t.Errorf("tags %q", tags)
		}
		one := filepath.Join(t.TempDir(), "one")
		git(t, "init", "--quiet", one)
		git(t, "-C", one, "-c", "protocol.version="+version, "fetch", "--quiet", "--depth=1", srv.URL+"/x.git", ids[0])
	}
	cmd := exec.Command("git", "push", srv.URL+"/x.git", "HEAD:main")
	cmd.Dir = filepath.Join(r.Dir)
	if out, err := cmd.CombinedOutput(); err == nil || !strings.Contains(string(out), "403") {
		t.Errorf("push was not refused: %s", out)
	}
}

func TestFetch(t *testing.T) {
	r, ids := example(t)
	for ref, n := range map[string]int{"": 2, "v1": 3, ids[0]: 3} {
		tree, err := Fetch(context.Background(), "file://"+r.Dir, ref, true)
		if err != nil || len(tree) != n {
			t.Errorf("%q: %d files, %v", ref, len(tree), err)
		}
	}
	if _, err := Fetch(context.Background(), "file://"+r.Dir, "", false); err == nil {
		t.Error("local repositories must not be readable for other users")
	}
	for in, want := range map[string][2]string{
		"github:o/r": {"https://github.com/o/r", ""}, "github:o/r/v1": {"https://github.com/o/r", "v1"}, "gitlab:a%2Fb/c/x": {"https://gitlab.com/a/b/c", "x"},
		"git+https://h/x.git?ref=dev": {"https://h/x.git", "dev"}, "https://h/x": {"https://h/x", ""}, "git+ssh://git@h/x?rev=abc": {"ssh://git@h/x", "abc"},
	} {
		if a, rev := CloneURL(in); a != want[0] || rev != want[1] {
			t.Errorf("CloneURL(%s) = %s %s", in, a, rev)
		}
	}
}

func TestParseRemote(t *testing.T) {
	for in, want := range map[string]string{
		"https://github.com/a/b": "https://github.com/a/b", "git@github.com:a/b.git": "ssh://git@github.com/a/b.git", "ssh://h.example/x.git": "ssh://git@h.example/x.git",
		"https://user@h.example/x": "https://h.example/x",
	} {
		if got, err := ParseRemote(in); err != nil || got != want {
			t.Errorf("ParseRemote(%s) = %s, %v", in, got, err)
		}
	}
	for _, in := range []string{"", "x", "http://h/x", "file:///etc", "ext::sh -c id", "https://h", "https://u:p@h/x", "ssh://-oProxyCommand=x/y", "-u@h:x"} {
		if got, err := ParseRemote(in); err == nil {
			t.Errorf("ParseRemote(%q) = %s", in, got)
		}
	}
	for _, in := range []string{"https://localhost/x", "https://127.0.0.1/x", "ssh://git@[::1]/x", "https://10.1.2.3/x", "https://169.254.169.254/x", "https://100.64.1.1/x"} {
		if CheckPublic(context.Background(), in) == nil {
			t.Errorf("%s is not public", in)
		}
	}
}

// pushTo checks a push, a second push, and one to a changed remote.
func pushTo(t *testing.T, r *Repo, ids []string, to Remote, bare string) {
	t.Helper()
	ctx := context.Background()
	for range 2 {
		if err := r.Push(ctx, to, false); err != nil {
			t.Fatal(err)
		}
	}
	if id := git(t, "--git-dir="+bare, "rev-parse", "main", "v1^{commit}"); id != ids[1]+"\n"+ids[0] {
		t.Errorf("remote has %s", id)
	}
	git(t, "--git-dir="+bare, "update-ref", "refs/heads/main", git(t, "--git-dir="+bare, "-c", "user.name=x", "-c", "user.email=x@example.org", "commit-tree", "-m", "other", ids[0]+"^{tree}"))
	if err := r.Push(ctx, to, false); !errors.Is(err, ErrDiverged) {
		t.Errorf("changed remote: %v", err)
	}
	if err := r.Push(ctx, to, true); err != nil {
		t.Errorf("force: %v", err)
	}
}

func emptyRemote(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "remote.git")
	git(t, "init", "--quiet", "--bare", "--initial-branch=main", dir)
	git(t, "--git-dir="+dir, "config", "http.receivepack", "true")
	return dir
}

func TestPushHTTPS(t *testing.T) {
	r, ids := example(t)
	bare := emptyRemote(t)
	backend := &cgi.Handler{Path: filepath.Join(git(t, "--exec-path"), "git-http-backend"), Env: []string{"GIT_PROJECT_ROOT=" + filepath.Dir(bare), "GIT_HTTP_EXPORT_ALL=1", "REMOTE_USER=x"}}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if u, p, _ := req.BasicAuth(); u != "git" || p != "to'ken $x" {
			w.Header().Set("WWW-Authenticate", "Basic")
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		backend.ServeHTTP(w, req)
	}))
	defer srv.Close()
	ca := filepath.Join(t.TempDir(), "ca.pem")
	os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}), 0o600)
	t.Setenv("GIT_SSL_CAINFO", ca)
	to := Remote{URL: srv.URL + "/remote.git", Secret: "to'ken $x"}
	pushTo(t, r, ids, to, bare)
	to.Secret = "wrong"
	if err := r.Push(context.Background(), to, false); err == nil || !strings.Contains(err.Error(), "refuses the login") || strings.Contains(err.Error(), "wrong") {
		t.Errorf("wrong token: %v", err)
	}
	to = Remote{URL: srv.URL + "/none.git", Secret: "to'ken $x"}
	if err := r.Push(context.Background(), to, false); err == nil || !strings.Contains(err.Error(), "does not exist") {
		t.Errorf("missing repository: %v", err)
	}
}

func TestPushSSH(t *testing.T) {
	if _, err := exec.LookPath("ssh"); err != nil {
		t.Skip("ssh is not installed")
	}
	r, ids := example(t)
	bare := emptyRemote(t)
	hostKey, _, err := NewKey("host")
	if err != nil {
		t.Fatal(err)
	}
	key, public, err := NewKey("nixplore mirror")
	if err != nil || !strings.HasPrefix(public, "ssh-ed25519 ") || !strings.HasSuffix(public, " nixplore mirror") {
		t.Fatal(public, err)
	}
	allowed, _, _, _, _ := ssh.ParseAuthorizedKey([]byte(public))
	signer, _ := ssh.ParsePrivateKey([]byte(hostKey))
	config := &ssh.ServerConfig{PublicKeyCallback: func(_ ssh.ConnMetadata, k ssh.PublicKey) (*ssh.Permissions, error) {
		if !bytes.Equal(k.Marshal(), allowed.Marshal()) {
			return nil, errors.New("unknown key")
		}
		return nil, nil
	}}
	config.AddHostKey(signer)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go serveSSH(c, config, bare)
		}
	}()
	to := Remote{URL: "ssh://git@" + l.Addr().String() + "/remote.git", Secret: key, KnownHosts: filepath.Join(t.TempDir(), "known hosts")}
	pushTo(t, r, ids, to, bare)
	to.Secret = hostKey
	if err := r.Push(context.Background(), to, false); err == nil || !strings.Contains(err.Error(), "refuses the key") {
		t.Errorf("unknown key: %v", err)
	}
}

// serveSSH answers git push.
func serveSSH(c net.Conn, config *ssh.ServerConfig, bare string) {
	_, chans, reqs, err := ssh.NewServerConn(c, config)
	if err != nil {
		return
	}
	go ssh.DiscardRequests(reqs)
	for nc := range chans {
		ch, reqs, _ := nc.Accept()
		go func() {
			for req := range reqs {
				if req.Type != "exec" || !slices.Contains([]string{"git-receive-pack '/remote.git'"}, string(req.Payload[4:])) {
					req.Reply(req.Type == "env", nil)
					continue
				}
				req.Reply(true, nil)
				cmd := exec.Command("git-receive-pack", bare)
				cmd.Stdout, cmd.Stderr = ch, ch.Stderr()
				in, _ := cmd.StdinPipe()
				go func() { io.Copy(in, ch); in.Close() }()
				status := make([]byte, 4)
				if cmd.Run() != nil {
					binary.BigEndian.PutUint32(status, 1)
				}
				ch.SendRequest("exit-status", false, status)
				ch.Close()
			}
		}()
	}
}
