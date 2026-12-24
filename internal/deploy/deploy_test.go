package deploy

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"nixplore/internal/repo"
)

// server is an SSH server that runs commands on this machine. It knows one
// key and one password.
func server(t *testing.T) Host {
	t.Helper()
	if _, err := exec.LookPath("ssh"); err != nil {
		t.Skip("ssh is not installed")
	}
	private, public, err := repo.NewKey("test")
	if err != nil {
		t.Fatal(err)
	}
	hostKey, _, err := repo.NewKey("host")
	if err != nil {
		t.Fatal(err)
	}
	allowed, _, _, _, _ := ssh.ParseAuthorizedKey([]byte(public))
	signer, _ := ssh.ParsePrivateKey([]byte(hostKey))
	config := &ssh.ServerConfig{
		PublicKeyCallback: func(_ ssh.ConnMetadata, k ssh.PublicKey) (*ssh.Permissions, error) {
			if bytes.Equal(k.Marshal(), allowed.Marshal()) {
				return nil, nil
			}
			return nil, errors.New("unknown key")
		},
		PasswordCallback: func(_ ssh.ConnMetadata, p []byte) (*ssh.Permissions, error) {
			if string(p) == `it's "secret" $HOME` {
				return nil, nil
			}
			return nil, errors.New("wrong password")
		},
	}
	config.AddHostKey(signer)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go serve(c, config)
		}
	}()
	dir := t.TempDir()
	key, knownHosts := filepath.Join(dir, "key"), filepath.Join(dir, "known hosts")
	if err := os.WriteFile(key, []byte(private), 0o600); err != nil {
		t.Fatal(err)
	}
	return Host{Address: "tester@127.0.0.1", Port: l.Addr().(*net.TCPAddr).Port, Key: key, KnownHosts: knownHosts}
}

func serve(c net.Conn, config *ssh.ServerConfig) {
	_, chans, reqs, err := ssh.NewServerConn(c, config)
	if err != nil {
		return
	}
	go ssh.DiscardRequests(reqs)
	for n := range chans {
		if n.ChannelType() != "session" {
			n.Reject(ssh.UnknownChannelType, "")
			continue
		}
		ch, reqs, err := n.Accept()
		if err != nil {
			return
		}
		go func() {
			for r := range reqs {
				if r.Type != "exec" {
					r.Reply(false, nil)
					continue
				}
				var in struct{ Command string }
				ssh.Unmarshal(r.Payload, &in)
				r.Reply(true, nil)
				cmd := exec.Command("sh", "-c", in.Command)
				cmd.Stdout, cmd.Stderr = ch, ch.Stderr()
				stdin, _ := cmd.StdinPipe()
				go func() { io.Copy(stdin, ch); stdin.Close() }()
				code := 0
				if err := cmd.Run(); err != nil {
					code = cmd.ProcessState.ExitCode()
				}
				ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Code uint32 }{uint32(code)}))
				ch.Close()
			}
		}()
	}
}

func TestConnection(t *testing.T) {
	h := server(t)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	c, err := Dial(ctx, h)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	var log []string
	out, err := c.Run(ctx, `printf '%s|' "$0" 'a  "b" $HOME'; echo problem >&2; cat`, strings.NewReader("input\n"), func(l string) { log = append(log, l) })
	if err != nil || !strings.Contains(out, `|a  "b" $HOME|input`) || strings.Join(log, "") != "problem" {
		t.Errorf("%q %q %v", out, log, err)
	}
	if _, err := c.Run(ctx, "exit 3", nil, nil); err == nil {
		t.Error("a failed command succeeded")
	} else {
		var x *exec.ExitError
		if !errors.As(err, &x) || x.ExitCode() != 3 {
			t.Errorf("%v", err)
		}
	}

	f, err := c.Facts(ctx)
	if err != nil || f.Kernel == "" || f.Machine == "" || f.Sudo == "" || !strings.Contains(f.System(), "-") {
		t.Errorf("%+v %v", f, err)
	}

	var archive bytes.Buffer
	z := gzip.NewWriter(&archive)
	w := tar.NewWriter(z)
	w.WriteHeader(&tar.Header{Name: "sub/file", Mode: 0o644, Size: 2})
	w.Write([]byte("hi"))
	w.Close()
	z.Close()
	dir := filepath.Join(t.TempDir(), "it's a folder")
	if err := c.Upload(ctx, dir, &archive); err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(filepath.Join(dir, "sub/file")); string(data) != "hi" {
		t.Errorf("uploaded %q", data)
	}

	limited, stop := context.WithTimeout(ctx, 300*time.Millisecond)
	defer stop()
	if _, err := c.Run(limited, "sleep 20", nil, nil); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("not stopped: %v", err)
	}
	c.Close()
	if _, err := os.Stat(c.dir); err == nil {
		t.Error("files are left behind")
	}
}

func TestLogin(t *testing.T) {
	h := server(t)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	other, _, _ := repo.NewKey("other")
	wrong := filepath.Join(t.TempDir(), "key")
	os.WriteFile(wrong, []byte(other), 0o600)

	try := func(change func(*Host)) error {
		x := h
		change(&x)
		c, err := Dial(ctx, x)
		if err == nil {
			c.Close()
		}
		return err
	}
	for name, c := range map[string]struct {
		change func(*Host)
		field  string // of the expected error
		text   string
	}{
		"key":            {func(h *Host) {}, "", ""},
		"password":       {func(h *Host) { h.Key, h.Password = wrong, `it's "secret" $HOME` }, "", ""},
		"wrong key":      {func(h *Host) { h.Key = wrong }, "ssh_password", "does not accept the key"},
		"wrong password": {func(h *Host) { h.Key, h.Password = wrong, "nope" }, "ssh_password", "the password is wrong"},
		"port":           {func(h *Host) { h.Port = 1 }, "host", "refuses the connection"},
		"name":           {func(h *Host) { h.Address = "root@nowhere.invalid" }, "host", "cannot be found"},
		"option":         {func(h *Host) { h.Address = "-oProxyCommand=id" }, "host", "not a valid address"},
	} {
		err := try(c.change)
		var e *Error
		switch {
		case c.field == "" && err != nil:
			t.Errorf("%s: %v", name, err)
		case c.field != "" && (!errors.As(err, &e) || e.Field != c.field || !strings.Contains(e.Message, c.text)):
			t.Errorf("%s: %v", name, err)
		}
	}

	// Another machine answers at the same address.
	again := server(t)
	known, _ := os.ReadFile(h.KnownHosts)
	line := strings.ReplaceAll(string(known), strconv.Itoa(h.Port), strconv.Itoa(again.Port))
	os.WriteFile(again.KnownHosts, []byte(line), 0o600)
	_, err := Dial(ctx, again)
	if err == nil || !strings.Contains(err.Error(), "another key than last time") || !strings.Contains(err.Error(), "ssh-keygen -R") {
		t.Errorf("changed host key: %v", err)
	}
}

func TestSplit(t *testing.T) {
	for in, want := range map[string][2]string{
		"box": {"", "box"}, "root@192.0.2.1": {"root", "192.0.2.1"}, "sam@host.example.org": {"sam", "host.example.org"},
		"root@2001:db8::1": {"root", "2001:db8::1"}, "root@[2001:db8::1]": {"root", "2001:db8::1"}, "my-server_1": {"", "my-server_1"},
	} {
		if user, host, err := Split(in); err != nil || user != want[0] || host != want[1] {
			t.Errorf("%s: %q %q %v", in, user, host, err)
		}
	}
	for _, in := range []string{"", "-x", "a b", "root@", "root@-x", "a@b@c", "host;id", "$(id)", "root@host:22"} {
		if _, _, err := Split(in); err == nil {
			t.Errorf("%q was accepted", in)
		}
	}
}

func TestParseFacts(t *testing.T) {
	f, err := parseFacts("kernel=Linux\nmachine=aarch64\nos=debian\nvariant=\nsudo=password\ncontainer=none\ntrusted=yes\ndisk=/dev/sda 500107862016 Samsung SSD\ndisk=/dev/sr0 0 QEMU\nlink=/dev/sda /dev/disk/by-id/ata-x\n")
	if err != nil || f.System() != "aarch64-linux" || f.Container || f.Installer || !f.Trusted || len(f.Disks) != 1 || f.Disk("/dev/sda").Stable() != "/dev/disk/by-id/ata-x" || f.Disk("/dev/disk/by-id/ata-x") != f.Disk("/dev/sda") || f.Disk("/dev/sdb") != nil {
		t.Errorf("%+v %v", f, err)
	}
	if f, _ := parseFacts("kernel=Darwin\nmachine=arm64"); f.System() != "aarch64-darwin" {
		t.Error(f.System())
	}
	if _, err := parseFacts("command not found"); err == nil {
		t.Error("nonsense was accepted")
	}
}

func TestScript(t *testing.T) {
	s := Script(Settings{Flake: "https://h/i/code/flake.tar.gz", Unit: "nixos/it's", Report: "https://h/i/code"})
	for _, want := range []string{"\nflake='https://h/i/code/flake.tar.gz'\n", "\nunit='nixos/it'\\''s'\n", "\nreport='https://h/i/code'\n"} {
		if !strings.Contains(s, want) {
			t.Errorf("%q is missing", want)
		}
	}
	for _, sh := range []string{"sh", "dash", "busybox"} {
		if _, err := exec.LookPath(sh); err != nil {
			continue
		}
		args := []string{"-s", "--", "--help"}
		if sh == "busybox" {
			args = append([]string{"sh"}, args...)
		}
		cmd := exec.Command(sh, args...)
		cmd.Stdin = strings.NewReader(s)
		if out, err := cmd.CombinedOutput(); err != nil || !strings.HasPrefix(string(out), "Usage: install.sh") {
			t.Errorf("%s: %v\n%s", sh, err, out)
		}
	}
}
