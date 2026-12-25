// Package runner makes the machines that build for people nobody knows. Each
// job gets a fresh one, which disappears together with everything on it. Code
// from a flake runs only there, never next to the data of this server.
package runner

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"nixplore/internal/deploy"
	"nixplore/internal/nix"
	"nixplore/internal/repo"
)

// Source makes machines.
type Source interface {
	// Title says what a job gets, such as "a new virtual machine".
	Title() string
	// Start makes a machine for a job.
	Start(ctx context.Context, job int64, log func(string)) (*Machine, error)
	// Sweep deletes machines that were left behind by jobs that do not run
	// any more. running is asked after the machines have been listed.
	Sweep(ctx context.Context, running func() []int64) error
}

// Machine is a machine for one job.
type Machine struct {
	Nix  *nix.Nix // runs there, with the same folders as here
	conn *deploy.Conn
	stop func()
	env  []string // for every program
}

// NewMachine uses a machine that answers already. stop runs when the machine
// is not needed any more, also when this fails.
func NewMachine(ctx context.Context, conn *deploy.Conn, stop func(), log func(string)) (*Machine, error) {
	m := &Machine{conn: conn, stop: stop}
	f, err := conn.Facts(ctx)
	if err == nil && f.Nix == "" {
		log("Installing Nix on the machine")
		if _, err = conn.Run(ctx, "cat >/root/install.sh && sh /root/install.sh --only-nix --yes >&2", strings.NewReader(deploy.Script(deploy.Settings{})), log); err == nil {
			f, err = conn.Facts(ctx)
		}
	}
	if err == nil && f.Nix == "" {
		err = errors.New("Nix is missing on the build machine")
	}
	if err != nil {
		m.Close()
		return nil, err
	}
	m.Nix = &nix.Nix{Bin: f.Nix, Exec: m.exec}
	return m, nil
}

// Close gets rid of the machine.
func (m *Machine) Close() {
	m.conn.Close()
	if m.stop != nil {
		m.stop()
	}
}

// exec runs a program on the machine the way nix.Exec does here. Nothing of
// the environment of this server is passed on.
func (m *Machine) exec(ctx context.Context, bin string, args []string, c nix.Command) ([]byte, error) {
	var b strings.Builder
	if c.Dir != "" {
		b.WriteString("cd " + deploy.Quote(c.Dir) + " && ")
	}
	b.WriteString("exec env NO_COLOR=1 TERM=dumb " + deploy.Quote("PATH="+filepath.Dir(m.Nix.Bin)) + `:"$PATH"`)
	for _, e := range append(m.env[:len(m.env):len(m.env)], c.Env...) {
		b.WriteString(" " + deploy.Quote(e))
	}
	for _, a := range append([]string{bin}, args...) {
		b.WriteString(" " + deploy.Quote(a))
	}
	if c.All {
		b.WriteString(" 1>&2")
	}
	out, err := m.conn.Exec(ctx, b.String(), nix.Command{Stdin: c.Stdin, Log: c.Log, Out: c.Out})
	var e *nix.Error
	if errors.As(err, &e) {
		var x *exec.ExitError
		if errors.As(err, &x) && x.ExitCode() == 255 {
			return nil, errors.New("the connection to the build machine was lost. Start the job again; when it happens again, the machine may be too small for this flake")
		}
		e.Command = append([]string{filepath.Base(bin)}, args...)
	}
	return out, err
}

// Push copies a folder to the same place on the machine.
func (m *Machine) Push(ctx context.Context, dir string) error {
	r, w := io.Pipe()
	go func() { w.CloseWithError(pack(w, dir)) }()
	defer r.Close()
	return m.conn.Upload(ctx, dir, r)
}

func pack(w io.Writer, dir string) error {
	z := gzip.NewWriter(w)
	t := tar.NewWriter(z)
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || path == dir || !d.IsDir() && !d.Type().IsRegular() {
			return err
		}
		i, err := d.Info()
		if err != nil {
			return err
		}
		h, err := tar.FileInfoHeader(i, "")
		if err != nil {
			return err
		}
		h.Name, _ = filepath.Rel(dir, path)
		h.Uid, h.Gid, h.Uname, h.Gname = 0, 0, "", ""
		if err := t.WriteHeader(h); err != nil || d.IsDir() {
			return err
		}
		f, err := os.Open(path)
		if err != nil {
			return err
		}
		defer f.Close()
		_, err = io.Copy(t, f)
		return err
	})
	return errors.Join(err, t.Close(), z.Close())
}

// missing is the exit code of scripts for a file that does not exist.
const missing = 44

// Pull copies a file from the machine to the same place here. The error is
// fs.ErrNotExist when there is none.
func (m *Machine) Pull(ctx context.Context, file string) error {
	q := deploy.Quote(file)
	text, err := m.conn.Run(ctx, fmt.Sprintf("[ -f %s ] || exit %d; head -c 8388608 %s", q, missing, q), nil, nil)
	var x *exec.ExitError
	if errors.As(err, &x) && x.ExitCode() == missing {
		return fs.ErrNotExist
	}
	if err != nil {
		return err
	}
	return os.WriteFile(file, []byte(text), 0o600)
}

// Do runs a command line on the machine, and reports whether it succeeded.
func (m *Machine) Do(ctx context.Context, command string) error {
	_, err := m.conn.Run(ctx, command, nil, nil)
	return err
}

// ErrSize is returned when a result is larger than what is left for it.
var ErrSize = errors.New("the result is too large")

// Fetch copies the files of a result from the machine into a new folder here.
// Links become files, and nothing else than files is accepted.
func (m *Machine) Fetch(ctx context.Context, path, dir string, limit int64) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	r, w := io.Pipe()
	done := make(chan error, 1)
	go func() {
		err := m.conn.Stream(ctx, "cd "+deploy.Quote(path)+" && tar -chf - --hard-dereference --exclude=./nix-support .", w)
		w.CloseWithError(err)
		done <- err
	}()
	err := unpack(r, dir, limit)
	if err != nil {
		cancel()
	} else {
		_, err = io.Copy(io.Discard, r) // what tar puts after the end
	}
	r.Close()
	if sent := <-done; err == nil {
		err = sent
	}
	return err
}

func unpack(r io.Reader, dir string, limit int64) error {
	t := tar.NewReader(r)
	for n := 0; ; n++ {
		h, err := t.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		if h.Typeflag == tar.TypeDir {
			continue
		}
		name := filepath.Clean(h.Name)
		if h.Typeflag != tar.TypeReg || !filepath.IsLocal(name) || n > 100000 {
			return fmt.Errorf("the result has an unexpected file %q", h.Name)
		}
		if limit -= h.Size; h.Size < 0 || limit < 0 {
			return ErrSize
		}
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			return err
		}
		f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err != nil {
			return err
		}
		_, err = io.Copy(f, t)
		if err := errors.Join(err, f.Close()); err != nil {
			return err
		}
	}
}

// identity is a fresh key to log in to a machine with, in a folder that also
// has the file with its host key.
type identity struct{ dir, public string }

func newIdentity() (*identity, error) {
	private, public, err := repo.NewKey("nixplore")
	if err != nil {
		return nil, err
	}
	dir, err := os.MkdirTemp("", "nxr")
	if err != nil {
		return nil, err
	}
	i := &identity{dir, public}
	if err := errors.Join(os.WriteFile(i.key(), []byte(private), 0o600), os.WriteFile(i.key()+".pub", []byte(public+"\n"), 0o600)); err != nil {
		i.remove()
		return nil, err
	}
	return i, nil
}

func (i *identity) key() string        { return filepath.Join(i.dir, "key") }
func (i *identity) knownHosts() string { return filepath.Join(i.dir, "known_hosts") }
func (i *identity) remove()            { os.RemoveAll(i.dir) }

func pause(ctx context.Context, d time.Duration) error {
	select {
	case <-ctx.Done():
		return context.Cause(ctx)
	case <-time.After(d):
		return nil
	}
}
