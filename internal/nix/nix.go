// Package nix runs the Nix command line and makes sense of its errors.
package nix

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
)

// ErrMissing is returned when Nix is not installed.
var ErrMissing = errors.New("Nix is not installed on this machine")

// Nix is an installation of Nix. The zero value has none.
type Nix struct {
	Bin string
	// Exec runs the commands somewhere else, on a machine that has the same
	// folders. Without it they run here.
	Exec func(ctx context.Context, bin string, args []string, c Command) ([]byte, error)
}

// Find looks for Nix in PATH and in the usual places.
func Find() *Nix {
	if p, err := exec.LookPath("nix"); err == nil {
		return &Nix{Bin: p}
	}
	home, _ := os.UserHomeDir()
	for _, p := range []string{"/nix/var/nix/profiles/default/bin/nix", "/run/current-system/sw/bin/nix", filepath.Join(home, ".nix-profile/bin/nix")} {
		if _, err := os.Stat(p); err == nil {
			return &Nix{Bin: p}
		}
	}
	return &Nix{}
}

// Available reports whether Nix is installed.
func (n *Nix) Available() bool { return n != nil && n.Bin != "" }

// Version returns the version number, or an empty string.
func (n *Nix) Version(ctx context.Context) string {
	out, err := n.Run(ctx, Command{Args: []string{"--version"}})
	if err != nil {
		return ""
	}
	fields := strings.Fields(string(out))
	return fields[len(fields)-1]
}

// Command is one invocation.
type Command struct {
	Name  string // program next to nix, such as nix-store; empty for nix itself
	Args  []string
	Dir   string
	Env   []string // added to the environment
	Stdin io.Reader
	Log   func(line string) // receives what the command prints to stderr
	Out   io.Writer         // receives the standard output, nothing is returned then
	All   bool              // the log gets the standard output as well, nothing is returned
}

// flags make every installation behave the same: flakes are on, and settings
// that a flake suggests are not applied.
var flags = []string{
	"--extra-experimental-features", "nix-command flakes",
	"--option", "accept-flake-config", "false",
	"--option", "warn-dirty", "false",
}

// Run executes a command and returns its standard output.
func (n *Nix) Run(ctx context.Context, c Command) ([]byte, error) {
	if !n.Available() {
		return nil, ErrMissing
	}
	bin, args := n.Bin, c.Args
	switch {
	case c.Name != "":
		bin = filepath.Join(filepath.Dir(n.Bin), c.Name)
	case len(args) > 0 && !strings.HasPrefix(args[0], "-"):
		args = append(append([]string{}, flags...), args...)
	}
	if n.Exec != nil {
		return n.Exec(ctx, bin, args, c)
	}
	return Exec(ctx, bin, args, c)
}

// Exec runs any program the way Run does. Name and Args of c are ignored.
func Exec(ctx context.Context, bin string, args []string, c Command) ([]byte, error) {
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Dir, cmd.Stdin = c.Dir, c.Stdin
	cmd.Env = append(append(os.Environ(), "NO_COLOR=1", "TERM=dumb"), c.Env...)
	// Nix starts helpers of its own, end them together.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM) }
	cmd.WaitDelay = 10 * time.Second
	var out bytes.Buffer
	cmd.Stdout = &out
	if c.Out != nil {
		cmd.Stdout = c.Out
	}
	log := &lines{each: c.Log}
	cmd.Stderr = log
	if c.All {
		cmd.Stdout = log // one pipe for both, so the order stays right
	}
	err := cmd.Run()
	log.flush()
	if ctx.Err() != nil {
		return nil, context.Cause(ctx)
	}
	if err != nil {
		return out.Bytes(), &Error{Command: append([]string{filepath.Base(bin)}, args...), Output: log.tail.String(), Err: err}
	}
	return out.Bytes(), nil
}

// lines passes complete lines on and remembers the last ones for errors.
type lines struct {
	mu   sync.Mutex
	part []byte
	tail strings.Builder
	each func(string)
}

var escapes = regexp.MustCompile(`\x1b\[[0-9;?]*[A-Za-z]|\x1b\][^\a]*\a|[\x00-\x08\x0b-\x1f]`)

func (l *lines) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.part = append(l.part, p...)
	for {
		i := bytes.IndexByte(l.part, '\n')
		if i < 0 {
			return len(p), nil
		}
		l.line(string(l.part[:i]))
		l.part = l.part[i+1:]
	}
}

func (l *lines) line(s string) {
	s = strings.TrimRight(escapes.ReplaceAllString(s, ""), " \t")
	if l.tail.Len() > 1<<18 { // keep the end
		rest := l.tail.String()[1<<17:]
		l.tail.Reset()
		l.tail.WriteString(rest)
	}
	l.tail.WriteString(s + "\n")
	if l.each != nil {
		l.each(s)
	}
}

func (l *lines) flush() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.part) > 0 {
		l.line(string(l.part))
		l.part = nil
	}
}

// Error is a failed command.
type Error struct {
	Command []string
	Output  string
	Err     error
}

func (e *Error) Unwrap() error { return e.Err }

// Error returns the message without the stack trace that precedes it.
func (e *Error) Error() string {
	if m := Message(e.Output); m != "" {
		return m
	}
	return fmt.Sprintf("%s: %v", strings.Join(e.Command[:min(3, len(e.Command))], " "), e.Err)
}

// Message extracts the actual error from the output of Nix.
func Message(output string) string {
	i := strings.LastIndex(output, "error:")
	if i < 0 {
		// Other programs do not follow the format, show how they ended.
		out := strings.Split(strings.TrimSpace(output), "\n")
		return strings.TrimSpace(strings.Join(out[max(0, len(out)-5):], "\n"))
	}
	var msg []string
	s := bufio.NewScanner(strings.NewReader(output[i:]))
	s.Buffer(nil, 1<<20)
	for s.Scan() {
		msg = append(msg, strings.TrimPrefix(s.Text(), "       "))
	}
	text := strings.TrimSpace(strings.TrimPrefix(strings.Join(msg, "\n"), "error:"))
	return storeSource.ReplaceAllString(text, "")
}

// storeSource is the copy of a flake in the Nix store. What follows it is the
// path inside of the repository.
var storeSource = regexp.MustCompile(`(path:)?/nix/store/[a-z0-9]{32}-source/`)

// Warnings lists what Nix warned about.
func Warnings(output string) []string {
	var out []string
	for _, l := range strings.Split(output, "\n") {
		if _, w, ok := strings.Cut(l, "warning: "); ok && !strings.Contains(w, "Git tree") && !strings.Contains(w, "is busy") && !strings.Contains(w, "creating lock file") && !strings.Contains(w, "updating lock file") {
			out = append(out, strings.TrimSpace(w))
		}
	}
	return out
}

// Eval evaluates an installable to JSON and decodes it into v.
func (n *Nix) Eval(ctx context.Context, dir, installable string, v any, log func(string)) error {
	out, err := n.Run(ctx, Command{Args: []string{"eval", "--json", installable}, Dir: dir, Log: log})
	if err != nil {
		return err
	}
	return json.Unmarshal(out, v)
}

// Drv evaluates an installable to its derivation without building anything.
func (n *Nix) Drv(ctx context.Context, dir, attr string, log func(string)) (string, error) {
	args := []string{"eval", "--raw", "path:" + dir + "#" + attr + ".drvPath"}
	// Not writing derivations to the store makes this several times faster.
	out, err := n.Run(ctx, Command{Args: append([]string{"eval", "--read-only"}, args[1:]...), Log: log})
	var e *Error
	if errors.As(err, &e) && strings.Contains(e.Output, ".drv' is not valid") {
		// Something has to be built to finish the evaluation.
		out, err = n.Run(ctx, Command{Args: args, Log: log})
	}
	return string(out), err
}

// Lock completes flake.lock in dir. Pins are the commits to use for some of the
// inputs, as flake references. The file keeps the branch or tag they come from.
func (n *Nix) Lock(ctx context.Context, dir string, pins map[string]string, log func(string)) error {
	args := []string{"flake", "lock", "path:" + dir}
	for _, name := range slices.Sorted(maps.Keys(pins)) {
		args = append(args, "--override-input", name, pins[name])
	}
	_, err := n.Run(ctx, Command{Args: args, Log: log})
	return err
}

// Update moves the given inputs in the flake.lock in dir to their newest
// version.
func (n *Nix) Update(ctx context.Context, dir string, inputs []string, log func(string)) error {
	args := append([]string{"flake", "update"}, inputs...)
	_, err := n.Run(ctx, Command{Args: append(args, "--flake", "path:"+dir), Log: log})
	return err
}

// Plan is what a build would do.
type Plan struct {
	Build        []string `json:"build,omitempty" jsonschema:"derivations that have to be built on this machine"`
	Fetch        int      `json:"fetch" jsonschema:"number of store paths to download"`
	DownloadMiB  float64  `json:"download_mib"`
	UnpackedMiB  float64  `json:"unpacked_mib"`
	Unnecessary  bool     `json:"up_to_date" jsonschema:"whether everything is built already"`
	Installables []string `json:"-"`
}

var (
	fetched = regexp.MustCompile(`(\d+) paths? will be fetched \(([\d.]+) ([KMG]iB) download, ([\d.]+) ([KMG]iB) unpacked\)`)
	drvName = regexp.MustCompile(`/nix/store/[a-z0-9]{32}-(.+)\.drv$`)
)

func mib(number, unit string) float64 {
	var v float64
	fmt.Sscan(number, &v)
	switch unit {
	case "KiB":
		return v / 1024
	case "GiB":
		return v * 1024
	}
	return v
}

// DryRun finds out what has to be built and downloaded.
func (n *Nix) DryRun(ctx context.Context, dir string, attrs []string) (Plan, error) {
	args := []string{"build", "--dry-run", "--no-link"}
	for _, a := range attrs {
		args = append(args, "path:"+dir+"#"+a)
	}
	var p Plan
	_, err := n.Run(ctx, Command{Args: args, Log: func(l string) {
		if m := fetched.FindStringSubmatch(l); m != nil {
			fmt.Sscan(m[1], &p.Fetch)
			p.DownloadMiB, p.UnpackedMiB = mib(m[2], m[3]), mib(m[4], m[5])
		} else if m := drvName.FindStringSubmatch(strings.TrimSpace(l)); m != nil {
			p.Build = append(p.Build, m[1])
		}
	}})
	p.Unnecessary = len(p.Build) == 0 && p.Fetch == 0
	return p, err
}

// Build builds installables and returns the paths of their outputs.
func (n *Nix) Build(ctx context.Context, dir string, attrs []string, log func(string)) ([]string, error) {
	args := []string{"build", "--no-link", "--print-out-paths", "--print-build-logs"}
	for _, a := range attrs {
		args = append(args, "path:"+dir+"#"+a)
	}
	out, err := n.Run(ctx, Command{Args: args, Log: log})
	return strings.Fields(string(out)), err
}

// BuildLink builds one installable and points link at its first output, which
// keeps it from being collected as garbage.
func (n *Nix) BuildLink(ctx context.Context, dir, attr, link string, log func(string)) (string, error) {
	out, err := n.Run(ctx, Command{Args: []string{"build", "--out-link", link, "--print-out-paths", "--print-build-logs", "path:" + dir + "#" + attr}, Log: log})
	if err != nil {
		return "", err
	}
	paths := strings.Fields(string(out))
	if len(paths) == 0 {
		return "", errors.New("Nix built nothing")
	}
	return paths[0], nil
}

// settings are the parts of nix.conf that matter here.
type settings struct {
	System struct{ Value string }   `json:"system"`
	Extra  struct{ Value []string } `json:"extra-platforms"`
	Remote struct{ Value string }   `json:"builders"`
}

func (n *Nix) settings(ctx context.Context) settings {
	var s settings
	if out, err := n.Run(ctx, Command{Args: []string{"config", "show", "--json"}}); err == nil {
		json.Unmarshal(out, &s)
	}
	return s
}

// System is the platform of this machine, such as x86_64-linux.
func (n *Nix) System(ctx context.Context) string { return n.settings(ctx).System.Value }

// Platforms returns what this machine can build for, by emulation or with the
// help of other machines too.
func (n *Nix) Platforms(ctx context.Context) map[string]bool {
	s := n.settings(ctx)
	out := map[string]bool{s.System.Value: true}
	for _, p := range s.Extra.Value {
		out[p] = true
	}
	remote := s.Remote.Value
	if file, ok := strings.CutPrefix(remote, "@"); ok {
		data, _ := os.ReadFile(file)
		remote = string(data)
	}
	for _, line := range strings.FieldsFunc(remote, func(r rune) bool { return r == '\n' || r == ';' }) {
		if f := strings.Fields(line); len(f) > 1 && !strings.HasPrefix(f[0], "#") {
			for _, p := range strings.Split(f[1], ",") {
				out[p] = true
			}
		}
	}
	return out
}

// ClosureSize returns how much a store path and everything it needs takes,
// in bytes.
func (n *Nix) ClosureSize(ctx context.Context, path string) (int64, error) {
	out, err := n.Run(ctx, Command{Args: []string{"path-info", "--closure-size", path}})
	if err != nil {
		return 0, err
	}
	fields := strings.Fields(string(out))
	var size int64
	if len(fields) > 1 {
		fmt.Sscan(fields[len(fields)-1], &size)
	}
	return size, nil
}

// Delete removes a path from the Nix store. It fails when something still needs
// the path.
func (n *Nix) Delete(ctx context.Context, path string) error {
	_, err := n.Run(ctx, Command{Args: []string{"store", "delete", path}})
	return err
}

// Verify compares the contents of a closure with their recorded hashes.
func (n *Nix) Verify(ctx context.Context, path string, log func(string)) error {
	_, err := n.Run(ctx, Command{Args: []string{"store", "verify", "--recursive", "--no-trust", path}, Log: log})
	return err
}
