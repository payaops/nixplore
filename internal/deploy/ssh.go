// Package deploy puts configurations to use on other machines: it contains
// the install script and connects to machines over SSH.
package deploy

import (
	"cmp"
	"context"
	_ "embed"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"nixplore/internal/nix"
)

// Host is a machine to connect to.
type Host struct {
	Address string // host, user@host, or a name from the SSH configuration
	Port    int
	// Key is a private key file. Without it the configuration, the agent and
	// the keys of the person who runs nixplore are used.
	Key        string
	KnownHosts string        // file that remembers the keys of servers, together with Key
	Password   string        // of the account, for machines that do not know a key yet
	IP         string        // connect to this address instead of looking the name up
	Proxy      string        // command whose input and output are the connection
	Strict     bool          // KnownHosts has the key of the machine, an ed25519 one, already
	Patience   time.Duration // for the machine to answer, 20 seconds by default
}

var address = regexp.MustCompile(`^(?:([A-Za-z0-9_][A-Za-z0-9_.-]*\$?)@)?([A-Za-z0-9_][A-Za-z0-9_.-]*|\[?[0-9A-Fa-f:]*:[0-9A-Fa-f:.]*\]?)$`)

// Split checks an address and returns the account, which may be empty, and
// the host.
func Split(s string) (user, host string, err error) {
	m := address.FindStringSubmatch(s)
	if m == nil {
		return "", "", fmt.Errorf("%q is not a valid address, expected something like root@192.0.2.10", s)
	}
	return m[1], strings.Trim(m[2], "[]"), nil
}

// Error is a connection that failed for a reason people can do something
// about.
type Error struct {
	Field   string // input the error belongs to: host, port or ssh_password
	Message string
}

func (e *Error) Error() string { return e.Message }

// Conn is an open connection. All commands share it, so a password is needed
// only once.
type Conn struct {
	Host   Host
	target string // for ssh
	dir    string
	master *exec.Cmd
	done   chan struct{}
}

// Dial connects to a machine.
func Dial(ctx context.Context, h Host) (*Conn, error) {
	user, host, err := Split(h.Address)
	if err != nil {
		return nil, &Error{"host", err.Error()}
	}
	if h.Port < 0 || h.Port > 65535 {
		return nil, &Error{"port", fmt.Sprintf("%d is not a port", h.Port)}
	}
	if _, err := exec.LookPath("ssh"); err != nil {
		return nil, errors.New("ssh is not installed on this machine")
	}
	// The path of a socket has to be short.
	dir, err := os.MkdirTemp("", "nxp")
	if err != nil {
		return nil, err
	}
	c := &Conn{Host: h, target: host, dir: dir, done: make(chan struct{})}
	if user != "" {
		c.target = user + "@" + host
	}
	args := append(c.optionsWith(h.Proxy), "-o", "ClearAllForwardings=yes", "-o", "ControlMaster=yes", "-N")
	env := []string{"LC_ALL=C", "SHELL=/bin/sh"} // for Host.Proxy, services often have none
	if h.Password != "" {
		askpass := filepath.Join(dir, "askpass")
		if err := os.WriteFile(askpass, []byte("#!/bin/sh\nprintf '%s\\n' \"$NIXPLORE_PASSWORD\"\n"), 0o700); err != nil {
			os.RemoveAll(dir)
			return nil, err
		}
		args = append(args, "-o", "BatchMode=no", "-o", "NumberOfPasswordPrompts=1")
		env = append(env, "SSH_ASKPASS="+askpass, "SSH_ASKPASS_REQUIRE=force", "NIXPLORE_PASSWORD="+h.Password)
	} else {
		args = append(args, "-o", "BatchMode=yes")
	}
	c.master = exec.Command("ssh", append(args, "--", c.target)...)
	c.master.Env = append(os.Environ(), env...)
	var output strings.Builder
	c.master.Stderr = &output
	if err := c.master.Start(); err != nil {
		os.RemoveAll(dir)
		return nil, err
	}
	go func() { c.master.Wait(); close(c.done) }()
	// The socket exists as soon as the login has succeeded.
	for {
		if _, err := os.Stat(c.socket()); err == nil {
			return c, nil
		}
		select {
		case <-c.done:
			c.Close()
			return nil, c.explain(output.String())
		case <-ctx.Done():
			c.Close()
			return nil, context.Cause(ctx)
		case <-time.After(50 * time.Millisecond):
		}
	}
}

// Close ends the connection.
func (c *Conn) Close() {
	if c.master.ProcessState == nil {
		c.master.Process.Signal(os.Interrupt)
		select {
		case <-c.done:
		case <-time.After(3 * time.Second):
			c.master.Process.Kill()
			<-c.done
		}
	}
	os.RemoveAll(c.dir)
}

func (c *Conn) socket() string { return filepath.Join(c.dir, "s") }

func (c *Conn) options() []string { return c.optionsWith("false") }

func (c *Conn) optionsWith(proxy string) []string {
	wait, check := cmp.Or(c.Host.Patience, 20*time.Second), "accept-new"
	if c.Host.Strict {
		check = "yes"
	}
	o := []string{"-o", "ControlPath=" + c.socket(), "-o", "ConnectTimeout=" + strconv.Itoa(int(wait.Seconds())), "-o", "ServerAliveInterval=15",
		"-o", "ServerAliveCountMax=4", "-o", "StrictHostKeyChecking=" + check, "-o", "ForwardAgent=no", "-x", "-T"}
	if c.Host.Port != 0 {
		o = append(o, "-p", strconv.Itoa(c.Host.Port))
	}
	if c.Host.Strict {
		o = append(o, "-o", "HostKeyAlgorithms=ssh-ed25519")
	}
	if c.Host.IP != "" {
		o = append(o, "-o", "HostName="+c.Host.IP, "-o", "HostKeyAlias="+c.alias())
	}
	if c.Host.Proxy != "" { // for the first connection; the others must not make a second one
		o = append(o, "-o", "ProxyCommand="+proxy)
	}
	if c.Host.Key != "" {
		o = append(o, "-F", "none", "-i", c.Host.Key, "-o", "IdentitiesOnly=yes", "-o", "UserKnownHostsFile="+strconv.Quote(c.Host.KnownHosts))
	}
	return o
}

// alias is the name of the machine in known_hosts, the same as without IP.
func (c *Conn) alias() string {
	_, host, _ := Split(c.Host.Address)
	if c.Host.Port != 0 && c.Host.Port != 22 {
		return fmt.Sprintf("[%s]:%d", host, c.Host.Port)
	}
	return host
}

func (c *Conn) explain(output string) error {
	has := func(s string) bool { return strings.Contains(output, s) }
	_, host, _ := Split(c.Host.Address)
	switch {
	case has("Could not resolve hostname"):
		return &Error{"host", fmt.Sprintf("%s cannot be found, check the name", host)}
	case has("Connection refused"):
		return &Error{"host", fmt.Sprintf("%s refuses the connection. Is an SSH server running there, and is the port right?", host)}
	case has("timed out") || has("No route to host") || has("Network is unreachable"):
		return &Error{"host", fmt.Sprintf("%s does not answer. Is it switched on and in reach?", host)}
	case has("REMOTE HOST IDENTIFICATION HAS CHANGED") || has("Host key verification failed"):
		return &Error{"host", fmt.Sprintf("%s has another key than last time. That happens after a new installation, or when somebody else answers. If it is fine, run: ssh-keygen -R %s", host, c.knownAs(host))}
	case has("Permission denied") && c.Host.Password != "":
		return &Error{"ssh_password", "the password is wrong, or the machine does not allow logins with a password"}
	case has("Permission denied"):
		return &Error{"ssh_password", fmt.Sprintf("%s does not accept the key. Add the public key to ~/.ssh/authorized_keys there, or enter the password", c.target)}
	}
	lines := strings.Split(strings.TrimSpace(output), "\n")
	return &Error{"host", "the connection failed: " + lines[len(lines)-1]}
}

func (c *Conn) knownAs(host string) string {
	name := host
	if c.Host.Port != 0 && c.Host.Port != 22 {
		name = fmt.Sprintf("'[%s]:%d'", host, c.Host.Port)
	}
	if c.Host.Key != "" {
		name = "-f " + Quote(c.Host.KnownHosts) + " " + name
	}
	return name
}

// Run executes a command line for a POSIX shell on the machine and returns
// what it prints. Lines on stderr go to log.
func (c *Conn) Run(ctx context.Context, command string, stdin io.Reader, log func(string)) (string, error) {
	out, err := c.Exec(ctx, command, nix.Command{Stdin: stdin, Log: log})
	return string(out), err
}

// Exec is Run with all settings of nix.Exec that fit another machine.
func (c *Conn) Exec(ctx context.Context, command string, x nix.Command) ([]byte, error) {
	// The login shell does not have to be a POSIX shell.
	args := append(c.options(), "-o", "ClearAllForwardings=yes", "-o", "ControlMaster=no", "-o", "BatchMode=yes", "--", c.target, "exec sh -c "+Quote(command))
	return nix.Exec(ctx, "ssh", args, x)
}

// Stream is like Run, but passes on what the command prints.
func (c *Conn) Stream(ctx context.Context, command string, out io.Writer) error {
	_, err := c.Exec(ctx, command, nix.Command{Out: out})
	return err
}

// NixEnv makes nix use the connection.
func (c *Conn) NixEnv() []string {
	return []string{"NIX_SSHOPTS=-o ControlPath=" + c.socket() + " -o ControlMaster=no -o BatchMode=yes"}
}

// Store is the address of the Nix store on the machine.
func (c *Conn) Store(f *Facts) string {
	q := url.Values{}
	if f.Nix != "" {
		// Nix is often missing in the search path of commands run by SSH.
		q.Set("remote-program", filepath.Join(filepath.Dir(f.Nix), "nix-daemon"))
	}
	host := c.target
	if user, h, _ := Split(c.target); strings.Contains(h, ":") {
		host = "[" + h + "]"
		if user != "" {
			host = user + "@" + host
		}
	}
	return "ssh-ng://" + host + "?" + q.Encode()
}

// Forward lets programs on the machine reach a socket of this computer at a port
// of their localhost, for as long as the connection exists.
func (c *Conn) Forward(ctx context.Context, port int, socket string) error {
	_, err := nix.Exec(ctx, "ssh", append(c.options(), "-o", "BatchMode=yes", "-O", "forward", "-R", fmt.Sprintf("127.0.0.1:%d:%s", port, socket), "--", c.target), nix.Command{})
	return err
}

// Upload unpacks a tar.gz archive in a folder on the machine.
func (c *Conn) Upload(ctx context.Context, dir string, archive io.Reader) error {
	_, err := c.Run(ctx, "umask 077 && mkdir -p "+Quote(dir)+" && tar -xzf - -C "+Quote(dir), archive, nil)
	return err
}

// Sudo is how a command gets administrator rights.
type Sudo string

// Ways to get administrator rights.
const (
	IsRoot       Sudo = "root"     // logged in as root
	Free         Sudo = "free"     // sudo asks for nothing
	WithPassword Sudo = "password" // sudo asks for the password
	NoSudo       Sudo = "none"
)

// Root executes a command as root. The password is only used when sudo asks
// for one.
func (c *Conn) Root(ctx context.Context, f *Facts, password, command string, log func(string)) (string, error) {
	switch f.Sudo {
	case IsRoot:
		return c.Run(ctx, command, nil, log)
	case Free:
		return c.Run(ctx, "exec sudo -n sh -c "+Quote(command), nil, log)
	case WithPassword:
		return c.Run(ctx, "exec sudo -S -p '' sh -c "+Quote(command), strings.NewReader(password+"\n"), log)
	}
	return "", errors.New("the account has no administrator rights on this machine")
}

// Disk is a disk of a machine.
type Disk struct {
	Path  string   `json:"path"`
	Bytes int64    `json:"bytes"`
	Model string   `json:"model,omitempty"`
	Links []string `json:"links,omitempty" jsonschema:"names that stay the same"`
}

// Facts describe a machine.
type Facts struct {
	Kernel     string `json:"kernel"`
	Machine    string `json:"machine"`
	Host       string `json:"host"`
	User       string `json:"user"`
	Home       string `json:"home"`
	Sudo       Sudo   `json:"sudo"`
	OS         string `json:"os"`
	Name       string `json:"name"`
	NixOS      bool   `json:"nixos"`
	Installer  bool   `json:"installer"`
	Container  bool   `json:"container"`
	Systemd    bool   `json:"systemd"`
	Firmware   string `json:"firmware"`
	MemoryMiB  int    `json:"memory_mib"`
	Nix        string `json:"nix,omitempty"`
	NixVersion string `json:"nix_version,omitempty"`
	Trusted    bool   `json:"trusted"`
	Current    string `json:"current,omitempty"`
	SSHPort    int    `json:"ssh_port,omitempty" jsonschema:"port of the SSH server, as the machine itself sees it"`
	Disks      []Disk `json:"disks,omitempty"`
}

// System is the name Nix has for the platform.
func (f *Facts) System() string {
	m := map[string]string{"arm64": "aarch64", "amd64": "x86_64"}[f.Machine]
	if m == "" {
		m = f.Machine
	}
	return m + "-" + strings.ToLower(f.Kernel)
}

//go:embed facts.sh
var factsScript string

// Facts asks the machine about itself.
func (c *Conn) Facts(ctx context.Context) (*Facts, error) {
	out, err := c.Run(ctx, "exec sh -s", strings.NewReader(factsScript), nil)
	if err != nil {
		return nil, fmt.Errorf("cannot run commands on %s: %w", c.target, err)
	}
	return parseFacts(out)
}

// Here describes the machine nixplore runs on.
func Here(ctx context.Context) (*Facts, error) {
	out, err := nix.Exec(ctx, "sh", []string{"-s"}, nix.Command{Stdin: strings.NewReader(factsScript)})
	if err != nil {
		return nil, err
	}
	return parseFacts(string(out))
}

func parseFacts(out string) (*Facts, error) {
	f := &Facts{}
	for _, l := range strings.Split(out, "\n") {
		k, v, _ := strings.Cut(l, "=")
		switch k {
		case "kernel":
			f.Kernel = v
		case "machine":
			f.Machine = v
		case "host":
			f.Host = v
		case "user":
			f.User = v
		case "home":
			f.Home = v
		case "sudo":
			f.Sudo = Sudo(v)
		case "os":
			f.OS = v
		case "name":
			f.Name = v
		case "nixos":
			f.NixOS = true
		case "variant":
			f.Installer = v == "installer"
		case "container":
			f.Container = v != "" && v != "none"
		case "systemd":
			f.Systemd = true
		case "firmware":
			f.Firmware = v
		case "memory":
			f.MemoryMiB, _ = strconv.Atoi(v)
		case "ssh_port":
			f.SSHPort, _ = strconv.Atoi(v)
		case "nix":
			f.Nix = v
		case "nix_version":
			f.NixVersion = v
		case "trusted":
			f.Trusted = true
		case "current":
			f.Current = v
		case "disk":
			path, rest, _ := strings.Cut(v, " ")
			size, model, _ := strings.Cut(rest, " ")
			n, _ := strconv.ParseInt(size, 10, 64)
			if n > 0 {
				f.Disks = append(f.Disks, Disk{Path: path, Bytes: n, Model: strings.TrimSpace(model)})
			}
		case "link":
			path, link, _ := strings.Cut(v, " ")
			for i := range f.Disks {
				if f.Disks[i].Path == path {
					f.Disks[i].Links = append(f.Disks[i].Links, link)
				}
			}
		}
	}
	if f.Kernel == "" {
		return nil, errors.New("the machine did not describe itself, does it have a POSIX shell?")
	}
	return f, nil
}

// Disk finds a disk by one of its names.
func (f *Facts) Disk(name string) *Disk {
	for i, d := range f.Disks {
		if d.Path == name || slices.Contains(d.Links, name) {
			return &f.Disks[i]
		}
	}
	return nil
}

// Stable is a name that stays the same when other disks are added.
func (d *Disk) Stable() string {
	if len(d.Links) > 0 {
		return d.Links[0]
	}
	return d.Path
}

// Quote quotes s for a POSIX shell. The result also means the same to fish.
func Quote(s string) string {
	if s != "" && strings.Trim(s, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789._-/:@+=,%") == "" {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
