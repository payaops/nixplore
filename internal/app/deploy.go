package app

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"nixplore/internal/deploy"
	"nixplore/internal/gen"
	"nixplore/internal/jobs"
	"nixplore/internal/model"
	"nixplore/internal/nix"
	"nixplore/internal/repo"
	"nixplore/internal/store"
)

func init() {
	register(Op{Name: "plan_deployment", Title: "Plan a deployment", Group: "Deployment", Use: "deploy plan FLAKE [UNIT]", Idempotent: true,
		Description: "Lists the ways to put a unit to use, with the commands for each: on this machine, on another machine over SSH, with a command that is run " +
			"there, as an image or in a virtual machine. Says which of them the deploy operation can do."}, (*App).PlanDeployment)
	register(Op{Name: "inspect_machine", Title: "Look at a machine", Group: "Deployment", Use: "deploy inspect HOST", Scope: store.BuildScope, Idempotent: true, Open: true,
		Description: "Connects to a machine over SSH and reports its system, disks, memory and whether Nix is installed. Changes nothing."}, (*App).InspectMachine)
	register(Op{Name: "deploy", Title: "Deploy", Group: "Deployment", Use: "deploy run FLAKE [UNIT]", Scope: store.BuildScope, Destructive: true, Open: true,
		Description: "Installs a unit on a computer. Returns a job. plan_deployment lists the methods that fit.\n" +
			"- ssh: switches another machine over SSH, and installs Nix there if it is missing. A NixOS machine that cannot be reached afterwards goes back to its old configuration.\n" +
			"- erase: replaces the system of another Linux machine with NixOS. This deletes all of its data, so confirm has to repeat the host.\n" +
			"- this-machine: switches the computer that nixplore runs on. Only with nixplore on your own computer, not on a website.\n" +
			"- vm: tries a NixOS system in a virtual machine. Also only with nixplore on your own computer."}, (*App).Deploy)
}

// Method is a way to deploy.
type Method string

// Methods that nixplore can carry out.
const (
	OverSSH     Method = "ssh"
	Erase       Method = "erase"
	ThisMachine Method = "this-machine"
	InVM        Method = "vm"
)

// Login says how to reach a machine.
type Login struct {
	Host         string `json:"host,omitempty" jsonschema:"machine to connect to, such as root@192.0.2.10 or a name from your SSH configuration"`
	Port         int    `json:"port,omitempty" jsonschema:"SSH port, 22 by default"`
	SSHPassword  string `json:"ssh_password,omitempty" jsonschema:"password of the account, when the machine does not know the key; used once and never stored"`
	SudoPassword string `json:"sudo_password,omitempty" jsonschema:"password for sudo, when it asks for one; used once and never stored"`
}

// DeployRequest says what to deploy, and where.
type DeployRequest struct {
	Flake   string `json:"flake" jsonschema:"name of the flake"`
	Unit    string `json:"unit,omitempty" jsonschema:"what to deploy, as kind/name; may be left out when there is only one"`
	Method  Method `json:"method,omitempty" jsonschema:"ssh when a host is given, otherwise this-machine"`
	Release string `json:"release,omitempty" jsonschema:"release such as v3; draft for the current state; by default the latest release, or the current state when there is none"`
	Login
	Action     string            `json:"action,omitempty" jsonschema:"switch: now and after every start; boot: from the next start on; test: until the next start; dry-run: only show what would change"`
	BuildOn    string            `json:"build_on,omitempty" jsonschema:"where to build: here, there (on the target), or auto"`
	Disks      map[string]string `json:"disks,omitempty" jsonschema:"erase: device for each disk of the layout, such as {\"main\": \"/dev/sda\"}, when it differs from the configuration"`
	Passphrase string            `json:"passphrase,omitempty" jsonschema:"erase: passphrase for encrypted disks"`
	Confirm    string            `json:"confirm,omitempty" jsonschema:"erase: repeat the host to confirm that everything on it will be deleted"`
	NoRollback bool              `json:"no_rollback,omitempty" jsonschema:"ssh: keep the new configuration even when the machine cannot be reached any more"`
	Force      bool              `json:"force,omitempty" jsonschema:"ssh: switch although the disks of the machine do not fit the configuration"`
}

// Deployment is the result of a deploy job.
type Deployment struct {
	Flake   string `json:"flake"`
	Release string `json:"release"`
	Unit    string `json:"unit"`
	Host    string `json:"host,omitempty"`
	Out     string `json:"out,omitempty"`
	Note    string `json:"note,omitempty"`
}

// rollbackAfter is how long a machine waits to hear from nixplore before it
// returns to its old configuration.
const rollbackAfter = 120 * time.Second

func sudoField(message string) *Problem {
	return &Problem{Code: Invalid, Message: message, Fields: map[string]string{"sudo_password": "required"}}
}

func (a *App) keyFile(u *store.User) string {
	return filepath.Join(a.Dir, "keys", strconv.FormatInt(u.ID, 10))
}

// identity returns the key nixplore uses to log in to other machines on
// behalf of an account.
func (a *App) identity(u *store.User) (file, public string, err error) {
	a.keys.Lock() // two pages at once must not make two keys
	defer a.keys.Unlock()
	file = a.keyFile(u)
	if data, err := os.ReadFile(file + ".pub"); err == nil {
		return file, strings.TrimSpace(string(data)), nil
	}
	private, public, err := repo.NewKey("nixplore " + u.Name)
	if err != nil {
		return "", "", err
	}
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		return "", "", err
	}
	return file, public, errors.Join(os.WriteFile(file, []byte(private), 0o600), os.WriteFile(file+".pub", []byte(public+"\n"), 0o600))
}

// dial connects to a machine and looks around.
func (a *App) dial(ctx context.Context, l Login) (*deploy.Conn, *deploy.Facts, error) {
	l.Host = strings.TrimSpace(l.Host)
	if l.Host == "" {
		return nil, nil, &Problem{Code: Invalid, Message: "which machine? Enter its address", Fields: map[string]string{"host": "required"}}
	}
	h := deploy.Host{Address: l.Host, Port: l.Port, Password: l.SSHPassword}
	x := ActorFrom(ctx)
	public := ""
	if !x.Local {
		var err error
		if h.Key, public, err = a.identity(x.User); err != nil {
			return nil, nil, err
		}
		h.KnownHosts = filepath.Join(a.Dir, "known_hosts")
		if h.IP, err = a.outside(ctx, l.Host); err != nil {
			return nil, nil, err
		}
	}
	c, err := deploy.Dial(ctx, h)
	var e *deploy.Error
	if errors.As(err, &e) {
		p := &Problem{Code: Failed, Message: e.Message, Fields: map[string]string{e.Field: e.Message}}
		if e.Field == "ssh_password" && l.SSHPassword == "" && public != "" {
			p.Message += ". Your public key on this server is: " + public
		}
		return nil, nil, p
	}
	if err != nil {
		return nil, nil, problem(Failed, "%s", err)
	}
	f, err := c.Facts(ctx)
	if err != nil {
		c.Close()
		return nil, nil, problem(Failed, "%s", err)
	}
	return c, f, nil
}

// InspectMachine describes a machine.
func (a *App) InspectMachine(ctx context.Context, in Login) (*deploy.Facts, error) {
	c, f, err := a.dial(ctx, in)
	if err != nil {
		return nil, err
	}
	c.Close()
	return f, nil
}

// version selects what is deployed: a release or the current state.
func (a *App) version(ctx context.Context, p *pipeline, name string) error {
	if name == "draft" || name == "" && p.f.Releases == 0 {
		return nil
	}
	r, err := a.release(ctx, p.f, name)
	if err != nil {
		return err
	}
	return p.useRelease(ctx, r)
}

func (p *pipeline) tag() string {
	if p.release != nil {
		return p.release.Tag()
	}
	return "draft"
}

// Deploy starts a deployment.
func (a *App) Deploy(ctx context.Context, in DeployRequest) (*JobView, error) {
	f, err := a.own(ctx, in.Flake)
	if err != nil {
		return nil, err
	}
	if in.Method == "" {
		in.Method = ThisMachine
		if in.Host != "" {
			in.Method = OverSSH
		}
	}
	if in.Action == "" {
		in.Action = "switch"
	}
	if !slices.Contains([]string{"switch", "boot", "test", "dry-run"}, in.Action) {
		return nil, problem(Invalid, "unknown action %q, expected switch, boot, test or dry-run", in.Action)
	}
	if in.BuildOn == "" {
		in.BuildOn = "auto"
	}
	if !slices.Contains([]string{"auto", "here", "there"}, in.BuildOn) {
		return nil, problem(Invalid, "unknown value %q for build_on, expected auto, here or there", in.BuildOn)
	}
	u, err := pick(f.Doc, in.Unit, useful)
	if err != nil {
		return nil, err
	}
	p, err := a.pipeline(ctx, f, LevelBuild, []string{u.Ref()})
	if err != nil {
		return nil, err
	}
	if err := a.version(ctx, p, in.Release); err != nil {
		return nil, err
	}
	u = p.units[0]
	switch u.Kind {
	case model.Module:
		return nil, problem(Invalid, "modules are not deployed, they are imported by other configurations")
	case model.Shell:
		return nil, problem(Invalid, "a development shell is not deployed, open it with: %s", gen.Command(p.f.Doc, u, a.reference(ctx, p)))
	}
	if p.hidden(u) {
		return nil, problem(Invalid, "%s is part of a NixOS system or a Mac and is activated together with it", u.Ref())
	}
	switch in.Method {
	case OverSSH:
		return a.deploySSH(ctx, p, in)
	case Erase:
		return a.deployErase(ctx, p, in)
	case ThisMachine:
		return a.deployHere(ctx, p, in)
	case InVM:
		return a.deployVM(ctx, p, in)
	}
	return nil, problem(Invalid, "unknown method %q, expected ssh, erase, this-machine or vm", in.Method)
}

// reference is the flake reference of what a pipeline works on.
func (a *App) reference(ctx context.Context, p *pipeline) string {
	x := a.access(ctx, p.f)
	if p.release != nil {
		return strings.TrimSuffix(x.Git, ".git") + "/archive/" + p.release.Tag() + ".tar.gz"
	}
	return x.Flake
}

// needsRoot reports whether a kind changes the whole machine.
func needsRoot(k model.Kind) bool {
	return k == model.NixOS || k == model.Darwin || k == model.SystemManager
}

// fits reports why a unit cannot run on a machine.
func fits(f *deploy.Facts, doc *model.Flake, u *model.Unit, host string) error {
	want := []string{gen.System(doc, u)}
	if u.System == "" && (u.Kind == model.Package || u.Kind == model.Shell) {
		want = gen.Platforms(doc)
	}
	if got := f.System(); !slices.Contains(want, got) {
		return problem(Invalid, "%s is made for %s, but %s is %s. Change the platform first", u.Ref(), strings.Join(want, " and "), host, got)
	}
	switch u.Kind {
	case model.NixOS:
		if !f.NixOS {
			return problem(Invalid, "%s runs %s, not NixOS. Use the method erase to replace the whole system, or deploy a home or system-manager configuration", host, f.Name)
		}
		if f.Installer {
			return problem(Invalid, "%s runs the NixOS live system. Use the method erase to install NixOS on its disks", host)
		}
	case model.SystemManager:
		if f.NixOS {
			return problem(Invalid, "%s runs NixOS, which has its own configuration. system-manager is for other distributions", host)
		}
		if !f.Systemd {
			return problem(Invalid, "system-manager needs systemd, which does not run on %s", host)
		}
	case model.Home:
		if f.User != u.User() && f.Sudo == deploy.NoSudo {
			return problem(Invalid, "the configuration belongs to %s, log in as %s@…", u.User(), u.User())
		}
	}
	return nil
}

// placeholder is the file for the hardware when it was never detected.
func placeholder(f *model.Flake, u *model.Unit) string {
	if u.Kind != model.NixOS || !u.DetectHardware || u.HardwareConfig != "" {
		return ""
	}
	return gen.Dir(u) + "/hardware-configuration.nix"
}

// learn stores the hardware configuration of a machine in the flake, and
// uses it for what is being deployed.
func (p *pipeline) learn(ctx context.Context, u *model.Unit, text, host string) (bool, error) {
	file := placeholder(p.f.Doc, u)
	saved, err := p.a.saveHardware(ctx, p.f.ID, u.Ref(), text, host)
	if err != nil {
		return false, err
	}
	if p.release != nil {
		p.files = slices.Clone(p.files)
		for i := range p.files {
			if p.files[i].Path == file {
				p.files[i].Content = text
			}
		}
		return saved, nil
	}
	f, err := p.a.Store.FlakeByID(ctx, p.f.ID)
	if err != nil {
		return false, err
	}
	units := make([]*model.Unit, 0, len(p.units))
	for _, x := range p.units {
		if y := f.Doc.Unit(x.Kind, x.Name); y != nil {
			units = append(units, y)
		}
	}
	p.f, p.units = f, units
	return saved, nil
}

// saveHardware puts the hardware configuration of a machine into the flake,
// unless there is one already.
func (a *App) saveHardware(ctx context.Context, flake int64, ref, text, host string) (bool, error) {
	f, err := a.Store.FlakeByID(ctx, flake)
	if err != nil {
		return false, err
	}
	u, err := f.Doc.Find(ref)
	if err != nil || placeholder(f.Doc, u) == "" {
		return false, nil
	}
	patch, err := json.Marshal(map[string]string{"hardware_config": text})
	if err != nil {
		return false, err
	}
	next, _, err := f.Doc.Apply([]model.Change{{Do: "patch_unit", Unit: u.Ref(), Patch: patch}})
	if err != nil {
		return false, err
	}
	_, err = a.Store.SaveFlake(ctx, f.ID, f.Rev, next, "Added the hardware of "+host+" to "+u.Ref())
	return err == nil, err
}

// Archive packs files into a tar.gz archive with a single folder.
func Archive(w io.Writer, folder string, tree gen.Tree, extra ...gen.File) error {
	z := gzip.NewWriter(w)
	t := tar.NewWriter(z)
	when := time.Unix(1, 0)
	add := func(name string, f gen.File) error {
		mode := int64(0o644)
		if f.Executable {
			mode = 0o755
		}
		if err := t.WriteHeader(&tar.Header{Name: name, Mode: mode, Size: int64(len(f.Content)), ModTime: when, Format: tar.FormatPAX}); err != nil {
			return err
		}
		_, err := io.WriteString(t, f.Content)
		return err
	}
	for _, f := range tree {
		if err := add(folder+"/"+f.Path, f); err != nil {
			return err
		}
	}
	for _, f := range extra {
		if err := add(f.Path, f); err != nil {
			return err
		}
	}
	return errors.Join(t.Close(), z.Close())
}

// buildHere decides where to build for another machine.
func (p *pipeline) buildHere(ctx context.Context, in DeployRequest, f *deploy.Facts, u *model.Unit) (bool, error) {
	if p.a.Builds != nil {
		// The result is on a machine that is gone soon, and this server only
		// passes on what it can vouch for.
		if in.BuildOn == "here" {
			return false, problem(Unavailable, "this server does not keep what it builds, use build_on there")
		}
		return false, nil
	}
	can := p.a.Nix.Platforms(ctx)[f.System()]
	// Paths that were built here are not signed, only trusted people may add
	// them to the store of the other machine.
	accepts := f.Nix != "" && (f.Trusted || f.Sudo == deploy.IsRoot)
	switch {
	case in.BuildOn == "there":
		return false, nil
	case in.BuildOn == "auto":
		return can && accepts, nil
	case !can:
		return false, problem(Unavailable, "this machine cannot build for %s, use build_on there", f.System())
	case !accepts:
		return false, problem(Invalid, "%s on %s may not receive packages that were built elsewhere. Log in as root, add the account to nix.settings.trusted-users, or use build_on there", f.User, in.Host)
	}
	return true, nil
}

// deploySSH switches another machine to a unit.
func (a *App) deploySSH(ctx context.Context, p *pipeline, in DeployRequest) (*JobView, error) {
	u := p.units[0]
	host := strings.TrimSpace(in.Host)
	conn, facts, err := a.dial(ctx, in.Login)
	if err != nil {
		return nil, err
	}
	fail := func(err error) (*JobView, error) {
		conn.Close()
		return nil, err
	}
	if err := fits(facts, p.f.Doc, u, host); err != nil {
		return fail(err)
	}
	asRoot := needsRoot(u.Kind) || facts.Nix == "" || u.Kind == model.Home && u.User() != facts.User
	if asRoot {
		switch {
		case facts.Sudo == deploy.NoSudo:
			return fail(problem(Invalid, "%s has no administrator rights on %s, log in as root", facts.User, host))
		case facts.Sudo == deploy.WithPassword && in.SudoPassword == "":
			return fail(sudoField(fmt.Sprintf("sudo on %s asks for the password of %s", host, facts.User)))
		case facts.Sudo == deploy.WithPassword:
			if _, err := conn.Root(ctx, facts, in.SudoPassword, "true", nil); err != nil {
				return fail(&Problem{Code: Invalid, Message: "sudo does not accept the password", Fields: map[string]string{"sudo_password": "wrong"}})
			}
		}
	}
	here, err := p.buildHere(ctx, in, facts, u)
	if err != nil {
		return fail(err)
	}
	if !here {
		p.level = LevelEval
	}
	p.platform = facts.System()
	detect := placeholder(p.f.Doc, u) != ""
	reachable := u.Kind == model.NixOS && (in.Action == "switch" || in.Action == "test")
	rollback := reachable && !in.NoRollback

	steps := []store.Step{}
	if detect {
		steps = append(steps, store.Step{ID: "hardware", Title: "Detect the hardware"})
	}
	steps = append(steps, p.steps()...)
	steps = append(steps, store.Step{ID: "copy", Title: "Copy to " + host}, store.Step{ID: "activate", Title: map[string]string{
		"switch": "Activate", "boot": "Prepare for the next start", "test": "Try", "dry-run": "Compare"}[in.Action]})
	if reachable {
		steps = append(steps, store.Step{ID: "confirm", Title: "Check the connection"})
	}
	title := fmt.Sprintf("Deploy %s %s to %s", u.Ref(), p.tag(), host)
	job, err := a.start(ctx, jobs.Spec{Flake: p.f.ID, Builds: true, Kind: "deploy", Title: title, Steps: steps, Done: func() { conn.Close() }}, func(ctx context.Context, r *jobs.Run) (any, error) {
		defer p.close()
		if detect {
			if err := r.Do(ctx, "hardware", func(log func(string)) (string, error) {
				return p.detectHardware(ctx, conn, facts, in.SudoPassword, host, log)
			}); err != nil {
				return nil, err
			}
			u = p.units[0]
		}
		if err := p.do(ctx, r); err != nil {
			return nil, err
		}
		res := &Deployment{Flake: p.f.Ref(), Release: p.tag(), Unit: u.Ref(), Host: host}
		folder := ""
		if err := r.Do(ctx, "copy", func(log func(string)) (string, error) {
			var err error
			folder, err = p.send(ctx, conn, facts, here, log)
			if here {
				res.Out = p.results[u.Ref()].Out
				return res.Out, err
			}
			return "the machine builds the configuration itself", err
		}); err != nil {
			return nil, err
		}
		defer func() {
			limited, cancel := context.WithTimeout(context.WithoutCancel(ctx), 20*time.Second)
			defer cancel()
			conn.Run(limited, "rm -rf "+deploy.Quote(folder), nil, nil)
		}()
		partly := false
		if err := r.Do(ctx, "activate", func(log func(string)) (string, error) {
			args := []string{"sh", folder + "/install.sh", "--yes"}
			if in.Action != "switch" {
				args = append(args, "--"+in.Action)
			}
			if in.Force {
				args = append(args, "--force")
			}
			if rollback {
				args = append(args, "--rollback", strconv.Itoa(int(rollbackAfter.Seconds())))
			}
			if u.Kind == model.Home && asRoot {
				args = append(args, "--user", u.User())
			}
			if here {
				args = append(args, "--store-path", res.Out)
			}
			args = append(args, folder+"/flake", u.Ref())
			for i := range args {
				args[i] = deploy.Quote(args[i])
			}
			command := strings.Join(args, " ") + " >&2"
			var err error
			if asRoot {
				_, err = conn.Root(ctx, facts, in.SudoPassword, command, log)
			} else {
				_, err = conn.Run(ctx, command, nil, log)
			}
			var x *exec.ExitError
			if errors.As(err, &x) && x.ExitCode() == 4 {
				partly = true
				return "active, but some services did not start", nil
			}
			if errors.As(err, &x) && x.ExitCode() == 255 && reachable {
				// Changes of the network end the connection, the activation
				// goes on without it.
				return "the connection ended", nil
			}
			err = scriptError(err)
			if err != nil && rollback {
				err = problem(Failed, "%s. If anything was changed, the machine returns to its old configuration by itself", Describe(err).Message)
			}
			return "", err
		}); err != nil {
			return nil, err
		}
		if reachable {
			if err := r.Do(ctx, "confirm", func(log func(string)) (string, error) {
				return a.confirm(ctx, in, rollback, log)
			}); err != nil {
				return nil, err
			}
		}
		if partly {
			return res, problem(Failed, "the configuration is active on %s, but some services did not start. The log says which", host)
		}
		return res, nil
	})
	if err != nil {
		return fail(err)
	}
	return job, nil
}

// scriptError shortens the output of the install script to its last words.
func scriptError(err error) error {
	var e *nix.Error
	if err == nil || !errors.As(err, &e) {
		return err
	}
	if x := nix.Explain(e.Output); x != nil && x.Code != "" {
		return &Problem{Code: Failed, Message: x.Title, Explanation: x}
	}
	if i := strings.LastIndex(e.Output, "error: "); i >= 0 {
		line, _, _ := strings.Cut(e.Output[i+len("error: "):], "\n")
		return problem(Failed, "%s", strings.TrimSpace(line))
	}
	return err
}

// detectHardware asks a machine that runs NixOS for its hardware.
func (p *pipeline) detectHardware(ctx context.Context, conn *deploy.Conn, facts *deploy.Facts, password, host string, log func(string)) (string, error) {
	u := p.units[0]
	command := "nixos-generate-config --show-hardware-config"
	if u.Disk != nil {
		command += " --no-filesystems"
	}
	out, err := conn.Root(ctx, facts, password, "PATH=$PATH:/run/current-system/sw/bin; "+command, log)
	if err != nil {
		return "", err
	}
	saved, err := p.learn(ctx, u, out, host)
	if err != nil {
		return "", err
	}
	if !saved {
		return "used for this deployment", nil
	}
	return "added to the flake", nil
}

// send copies the install script to a machine, together with the result of
// the build or the files of the flake.
func (p *pipeline) send(ctx context.Context, conn *deploy.Conn, facts *deploy.Facts, built bool, log func(string)) (string, error) {
	u := p.units[0]
	if built {
		_, err := p.a.Nix.Run(ctx, nix.Command{Args: []string{"copy", "--substitute-on-destination", "--to", conn.Store(facts), p.results[u.Ref()].Out}, Env: conn.NixEnv(), Log: log})
		if err != nil {
			return "", err
		}
	}
	folder, err := conn.Run(ctx, `mktemp -d "${TMPDIR:-/tmp}/nixplore.XXXXXX"`, nil, log)
	if err != nil {
		return "", err
	}
	folder = strings.TrimSpace(folder)
	tree := gen.Tree{}
	if !built {
		if tree, err = p.tree(); err != nil {
			return "", err
		}
	}
	var buf bytes.Buffer
	if err := Archive(&buf, "flake", tree, gen.File{Path: "install.sh", Content: deploy.Script(deploy.Settings{})}); err != nil {
		return "", err
	}
	return folder, conn.Upload(ctx, folder, &buf)
}

// tree is what the pipeline checked: the files with the final lock file.
func (p *pipeline) tree() (gen.Tree, error) {
	if p.release != nil {
		return p.files, nil
	}
	return p.a.draft(p.f)
}

// confirm connects again after a switch and keeps the machine from returning
// to its old configuration.
func (a *App) confirm(ctx context.Context, in DeployRequest, rollback bool, log func(string)) (string, error) {
	deadline := time.Now().Add(rollbackAfter - 20*time.Second)
	var last error
	for time.Now().Before(deadline) {
		limited, cancel := context.WithDeadline(ctx, deadline)
		c, f, err := a.dial(limited, in.Login)
		cancel()
		if err == nil {
			if rollback {
				// Let the activation finish, then stop the clock.
				_, err = c.Root(ctx, f, in.SudoPassword, "PATH=$PATH:/run/current-system/sw/bin; while systemctl is-active --quiet nixplore-switch; do sleep 1; done; "+
					"systemctl stop nixplore-rollback.timer 2>/dev/null || ! systemctl is-active --quiet nixplore-rollback.timer", log)
			}
			c.Close()
			if err == nil {
				return "the machine can be reached", nil
			}
		}
		if ctx.Err() != nil {
			return "", context.Cause(ctx)
		}
		last = err
		log(Describe(err).Message)
		if sleep(ctx, 5*time.Second) != nil {
			return "", context.Cause(ctx)
		}
	}
	if !rollback {
		return "", problem(Failed, "the new configuration is active, but the machine cannot be reached any more: %s", Describe(last).Message)
	}
	log("Waiting until the machine is back at its old configuration")
	if err := sleep(ctx, 60*time.Second); err != nil {
		return "", err
	}
	back := "it could not be reached again either, look at its screen"
	for range 6 {
		if c, _, err := a.dial(ctx, in.Login); err == nil {
			c.Close()
			back = "it uses the old one again"
			break
		}
		if err := sleep(ctx, 10*time.Second); err != nil {
			return "", err
		}
	}
	return "", problem(Failed, "with the new configuration the machine cannot be managed over SSH any more, so it went back to the old one; %s. Reason: %s. "+
		"Check that the configuration enables SSH, opens its port and allows this login", back, Describe(last).Message)
}

func sleep(ctx context.Context, d time.Duration) error {
	select {
	case <-ctx.Done():
		return context.Cause(ctx)
	case <-time.After(d):
		return nil
	}
}

// deployErase installs NixOS on another machine with nixos-anywhere.
func (a *App) deployErase(ctx context.Context, p *pipeline, in DeployRequest) (*JobView, error) {
	u := p.units[0]
	host := strings.TrimSpace(in.Host)
	if u.Kind != model.NixOS {
		return nil, problem(Invalid, "only NixOS can replace a whole system, %s is something else", u.Ref())
	}
	if u.Disk == nil {
		return nil, problem(Invalid, "%s has no disk layout, so nixplore does not know how to partition the disks. Choose one first", u.Ref())
	}
	conn, facts, err := a.dial(ctx, in.Login)
	if err != nil {
		return nil, err
	}
	conn.Close() // nixos-anywhere connects on its own
	switch {
	case facts.Kernel != "Linux":
		return nil, problem(Invalid, "%s runs %s, only Linux machines can be replaced from a distance", host, facts.Name)
	case facts.Container:
		return nil, problem(Invalid, "%s is a container, which has no disks and no kernel of its own", host)
	case facts.System() != gen.System(p.f.Doc, u):
		return nil, problem(Invalid, "%s is made for %s, but %s is %s. Change the platform of the unit first", u.Ref(), gen.System(p.f.Doc, u), host, facts.System())
	case facts.MemoryMiB < 1000:
		return nil, problem(Invalid, "%s has %d MiB of memory, the installation needs at least 1 GiB", host, facts.MemoryMiB)
	case facts.Sudo == deploy.NoSudo || facts.Sudo == deploy.WithPassword:
		return nil, problem(Invalid, "log in as root, or as an account that may use sudo without a password")
	}
	if err := boots(u.Disk, facts, host); err != nil {
		return nil, err
	}
	disks, err := chooseDisks(u, facts, in.Disks)
	if err != nil {
		return nil, err
	}
	encrypted := u.Disk.Encrypt || strings.Contains(u.Disk.Custom, gen.KeyFile)
	if encrypted && in.Passphrase == "" {
		return nil, &Problem{Code: Invalid, Message: "the disks are encrypted, choose a passphrase", Fields: map[string]string{"passphrase": "required"}}
	}
	if strings.TrimSpace(in.Confirm) != host {
		var list, lost []string
		for _, d := range facts.Disks {
			list = append(list, fmt.Sprintf("%s (%s)", d.Path, strings.TrimSpace(fmt.Sprintf("%.0f GB %s", float64(d.Bytes)/1e9, d.Model))))
		}
		for _, d := range sortedValues(disks) {
			lost = append(lost, facts.Disk(d).Path)
		}
		return nil, &Problem{Code: Invalid, Message: fmt.Sprintf("This deletes %s and everything on %s of %s. Repeat %q in confirm to go on. Its disks: %s",
			facts.Name, strings.Join(lost, ", "), facts.Host, host, strings.Join(list, ", ")), Fields: map[string]string{"confirm": "required"}}
	}
	p.level = LevelEval // nixos-anywhere builds where it is possible
	start, hint := "Wait for the first start", "Look at its screen, and check the network settings and the firewall of the configuration"
	if encrypted {
		start = "Enter the passphrase at the console of the machine, then it starts"
		hint = "It waits for the passphrase of its disks. Enter it at its screen, or in the console of the provider"
	}
	steps := append(p.steps(), store.Step{ID: "install", Title: "Install NixOS on " + host}, store.Step{ID: "confirm", Title: start})
	title := fmt.Sprintf("Install %s %s on %s", u.Name, p.tag(), host)
	address, port := in.address(ctx)
	login := ActorFrom(ctx)
	return a.start(ctx, jobs.Spec{Flake: p.f.ID, Builds: true, Kind: "deploy", Title: title, Steps: steps}, func(ctx context.Context, r *jobs.Run) (any, error) {
		defer p.close()
		if err := p.do(ctx, r); err != nil {
			return nil, err
		}
		if err := r.Do(ctx, "install", func(log func(string)) (string, error) {
			return p.anywhere(ctx, in, host, disks, encrypted, portFor(port, facts, 22), login, log)
		}); err != nil {
			return nil, err
		}
		err := r.Do(ctx, "confirm", func(log func(string)) (string, error) {
			return waitForSSH(ctx, address, portFor(port, facts, sshPort(u)), hint, log)
		})
		return &Deployment{Flake: p.f.Ref(), Release: p.tag(), Unit: u.Ref(), Host: host, Note: "NixOS is installed. The machine has a new SSH host key."}, err
	})
}

// boots reports whether a machine can start from a disk layout.
func boots(d *model.Disk, f *deploy.Facts, host string) error {
	if d.Custom != "" || d.Firmware == "hybrid" || f.Firmware == "" {
		return nil
	}
	names := map[string]string{"uefi": "UEFI", "bios": "a legacy BIOS"}
	if want := d.Firmware; want != f.Firmware {
		return problem(Invalid, "%s starts with %s, but the disk layout is made for %s, so it would not start again. Change the firmware of the layout to hybrid, which fits both", host, names[f.Firmware], names[want])
	}
	return nil
}

func sortedValues(m map[string]string) []string {
	var out []string
	for _, k := range sortedKeys(m) {
		out = append(out, m[k])
	}
	return out
}

// chooseDisks matches the disks of a layout with those of a machine.
func chooseDisks(u *model.Unit, f *deploy.Facts, given map[string]string) (map[string]string, error) {
	names := map[string]string{}
	for i, d := range u.Disk.Devices {
		names[gen.DiskName(u.Disk, i)] = d
	}
	var there []string
	for _, d := range f.Disks {
		there = append(there, d.Path)
	}
	for n := range given {
		if _, ok := names[n]; !ok {
			return nil, problem(Invalid, "the layout has no disk %q, only: %s", n, strings.Join(sortedKeys(names), ", "))
		}
	}
	out, taken := map[string]string{}, map[string]bool{}
	for _, n := range sortedKeys(names) {
		d, configured := names[n], f.Disk(names[n])
		if g := strings.TrimSpace(given[n]); g != "" {
			d = g
		}
		disk := f.Disk(d)
		if disk == nil {
			return nil, &Problem{Code: Invalid, Message: fmt.Sprintf("the machine has no disk %s for %q. Choose one of: %s", d, n, strings.Join(there, ", ")), Fields: map[string]string{"disks": "required"}}
		}
		if taken[disk.Path] {
			return nil, problem(Invalid, "%s is used twice", d)
		}
		taken[disk.Path] = true
		if disk == configured {
			d = names[n]
		} else if d == disk.Path {
			d = disk.Stable()
		}
		out[n] = d
	}
	return out, nil
}

// anywhere runs nixos-anywhere and keeps what it learned about the hardware.
func (p *pipeline) anywhere(ctx context.Context, in DeployRequest, host string, disks map[string]string, encrypted bool, port int, x Actor, log func(string)) (string, error) {
	u := p.units[0]
	// Use the disks this machine has.
	for i, old := range u.Disk.Devices {
		if d := disks[gen.DiskName(u.Disk, i)]; d != old {
			if err := replaceIn(filepath.Join(p.dir, gen.Dir(u)), strconv.Quote(old), strconv.Quote(d)); err != nil {
				return "", err
			}
			log("Using " + d + " instead of " + old)
		}
	}
	// The machine keeps its SSH host keys, so nobody is warned about a stranger.
	args := []string{"run", "--inputs-from", "path:" + p.dir, "nixpkgs#nixos-anywhere", "--",
		"--flake", "path:" + p.dir + "#" + u.Name, "--target-host", host, "--print-build-logs", "--copy-host-keys"}
	if in.Port != 0 {
		args = append(args, "--ssh-port", strconv.Itoa(in.Port))
	}
	args = append(args, "--post-kexec-ssh-port", strconv.Itoa(port)) // of the installer
	var env []string
	var err error
	if p.secrets, err = p.folder(); err != nil {
		return "", err
	}
	own := x.Local && !p.rented // the person's own keys and known_hosts are used
	if !own {
		key, _, err := p.a.identity(x.User)
		if err != nil {
			return "", err
		}
		if p.machine != nil {
			data, err := os.ReadFile(key)
			key = filepath.Join(p.secrets, "key")
			if err := errors.Join(err, os.WriteFile(key, data, 0o600)); err != nil {
				return "", err
			}
		}
		args = append(args, "-i", key)
	}
	if in.SSHPassword != "" {
		args, env = append(args, "--env-password"), append(env, "SSHPASS="+in.SSHPassword)
	}
	hardware := ""
	if placeholder(p.f.Doc, u) != "" {
		hardware = filepath.Join(p.dir, placeholder(p.f.Doc, u))
		args = append(args, "--generate-hardware-config", "nixos-generate-config", hardware)
	}
	if encrypted {
		file := filepath.Join(p.secrets, "passphrase")
		if err := os.WriteFile(file, []byte(in.Passphrase), 0o600); err != nil {
			return "", err
		}
		args = append(args, "--disk-encryption-keys", gen.KeyFile, file)
	}
	if !p.nix().Platforms(ctx)[gen.System(p.f.Doc, u)] || in.BuildOn == "there" {
		args = append(args, "--build-on", "remote")
	}
	limited, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	wait := patience{limit: 15 * time.Minute}
	for _, d := range []string{p.dir, p.secrets} {
		if err := p.push(ctx, d); err != nil {
			return "", err
		}
	}
	_, err = p.nix().Run(limited, nix.Command{Args: args, Env: env, All: true, Log: func(line string) {
		log(line)
		if err := wait.over(line, time.Now()); err != nil {
			cancel(err)
		}
	}})
	if err != nil {
		return "", err
	}
	// Later updates have to know the machine.
	ctx = context.WithoutCancel(ctx)
	var notes []string
	if hardware != "" {
		p.pull(ctx, hardware)
		if data, err := os.ReadFile(hardware); err == nil {
			if ok, err := p.a.saveHardware(ctx, p.f.ID, u.Ref(), string(data), host); err != nil {
				log("The hardware configuration was not saved: " + err.Error())
			} else if ok {
				notes = append(notes, "added the hardware to the flake")
			}
		}
	}
	if ok, err := p.a.saveDisks(ctx, p.f.ID, u.Ref(), disks, host); err != nil {
		log("The names of the disks were not saved: " + err.Error())
	} else if ok {
		notes = append(notes, "changed the disks of the flake")
	}
	if u.Disk.Ephemeral {
		// The keys were copied to the part of the system that is thrown away.
		if at := (Login{Host: host, Port: in.Port}).knownAs(ctx); own {
			log("The machine makes new SSH host keys. Forget the old ones with: ssh-keygen -R " + shellWord(at))
		} else {
			exec.CommandContext(ctx, "ssh-keygen", "-R", at, "-f", filepath.Join(p.a.Dir, "known_hosts")).Run()
		}
	}
	return strings.Join(notes, ", "), nil
}

// patience notices when a machine does not come back during an installation.
// nixos-anywhere would wait for it forever.
type patience struct {
	limit     time.Duration
	since     time.Time // when the machine stopped to answer
	formatted bool
}

// What ssh says while it cannot connect.
var unreachable = regexp.MustCompile(`^(ssh: |kex_exchange_identification: |client_loop: |banner exchange: |Connection (to|closed|reset|timed out|refused)\b)`)

// over gets every line of the output and returns an error when it has been
// too long.
func (p *patience) over(line string, now time.Time) error {
	switch {
	case strings.TrimSpace(line) == "":
		return nil
	case !unreachable.MatchString(line):
		p.since = time.Time{}
		p.formatted = p.formatted || strings.Contains(line, "Formatting hard drive")
		return nil
	case p.since.IsZero():
		p.since = now
		return nil
	case now.Sub(p.since) < p.limit:
		return nil
	case p.formatted:
		return problem(Failed, "the connection to the machine was lost while NixOS was being installed. Its disks were formatted already, so start the deployment again when it answers, or use the console of the provider")
	}
	return problem(Failed, "the machine did not come back after the NixOS installer was started. Nothing was deleted: restart the machine, for example in the control panel of the provider, and it starts its old system. "+
		"Common reasons are too little memory and network settings that the installer could not take over")
}

// knownAs is the name of a machine in a known_hosts file.
func (l Login) knownAs(ctx context.Context) string {
	host, port := l.address(ctx)
	if port == 22 {
		return host
	}
	return fmt.Sprintf("[%s]:%d", host, port)
}

func replaceIn(dir, old, new string) error {
	found := false
	err := filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".nix") {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil || !bytes.Contains(data, []byte(old)) {
			return err
		}
		found = true
		return os.WriteFile(path, bytes.ReplaceAll(data, []byte(old), []byte(new)), 0o644)
	})
	if err == nil && !found {
		return problem(Failed, "cannot find %s in the disk layout", old)
	}
	return err
}

// saveDisks remembers which disks were used.
func (a *App) saveDisks(ctx context.Context, flake int64, ref string, disks map[string]string, host string) (bool, error) {
	f, err := a.Store.FlakeByID(ctx, flake)
	if err != nil {
		return false, err
	}
	u, err := f.Doc.Find(ref)
	if err != nil || u.Disk == nil {
		return false, nil
	}
	devices := slices.Clone(u.Disk.Devices)
	for i := range devices {
		if d := disks[gen.DiskName(u.Disk, i)]; d != "" {
			devices[i] = d
		}
	}
	if slices.Equal(devices, u.Disk.Devices) {
		return false, nil
	}
	patch, err := json.Marshal(map[string]any{"disk": map[string]any{"devices": devices}})
	if err != nil {
		return false, err
	}
	next, _, err := f.Doc.Apply([]model.Change{{Do: "patch_unit", Unit: u.Ref(), Patch: patch}})
	if err != nil {
		return false, err
	}
	_, err = a.Store.SaveFlake(ctx, f.ID, f.Rev, next, "Using the disks of "+host+" in "+u.Ref())
	return err == nil, err
}

// address is where ssh connects to for a host, which can be a name from the
// SSH configuration.
func (l Login) address(ctx context.Context) (host string, port int) {
	_, host, err := deploy.Split(strings.TrimSpace(l.Host))
	if err != nil {
		return l.Host, l.Port
	}
	port = l.Port
	if out, err := exec.CommandContext(ctx, "ssh", "-G", "--", host).Output(); err == nil {
		for _, line := range strings.Split(string(out), "\n") {
			if v, ok := strings.CutPrefix(line, "hostname "); ok {
				host = v
			}
			if v, ok := strings.CutPrefix(line, "port "); ok && port == 0 {
				port, _ = strconv.Atoi(v)
			}
		}
	}
	if port == 0 {
		port = 22
	}
	return host, port
}

// portFor is the port to use when the machine runs another SSH server that
// listens on inside. A forwarded port stays the same.
func portFor(used int, f *deploy.Facts, inside int) int {
	if f.SSHPort != 0 && f.SSHPort != used {
		return used
	}
	return inside
}

// sshPort is where the SSH server of a configuration listens.
func sshPort(u *model.Unit) int {
	for _, o := range u.Options {
		var ports []int
		if o.Path == "services.openssh.ports" && json.Unmarshal(o.Value, &ports) == nil && len(ports) > 0 {
			return ports[0]
		}
	}
	return 22
}

// waitForSSH waits until a restarted machine answers. Whether the login works
// depends on the new configuration. The hint says what to do when it does not.
func waitForSSH(ctx context.Context, host string, port int, hint string, log func(string)) (string, error) {
	log("Waiting for the machine to restart")
	if err := sleep(ctx, 15*time.Second); err != nil {
		return "", err
	}
	for range 60 {
		if c, err := net.DialTimeout("tcp", net.JoinHostPort(host, strconv.Itoa(port)), 5*time.Second); err == nil {
			c.SetReadDeadline(time.Now().Add(5 * time.Second))
			banner := make([]byte, 4)
			_, err := io.ReadFull(c, banner)
			c.Close()
			if err == nil && string(banner) == "SSH-" {
				return "the machine answers", nil
			}
		}
		if err := sleep(ctx, 5*time.Second); err != nil {
			return "", err
		}
	}
	return "", problem(Failed, "NixOS is installed, but the machine does not answer on port %d of %s. %s", port, host, hint)
}

// deployHere switches the machine that nixplore runs on.
func (a *App) deployHere(ctx context.Context, p *pipeline, in DeployRequest) (*JobView, error) {
	u := p.units[0]
	if !ActorFrom(ctx).Local {
		return nil, problem(Forbidden, "nixplore runs on a server that is not yours to change. Give a host to deploy over SSH, or run the command from plan_deployment on your machine")
	}
	facts, err := thisMachine(ctx)
	if err != nil {
		return nil, err
	}
	if err := fits(facts, p.f.Doc, u, "this machine"); err != nil {
		return nil, err
	}
	if u.Kind == model.Home && u.User() != facts.User {
		return nil, problem(Invalid, "the configuration belongs to %s, but you are %s", u.User(), facts.User)
	}
	asRoot := needsRoot(u.Kind)
	if asRoot && facts.Sudo == deploy.WithPassword {
		if in.SudoPassword == "" {
			return nil, sudoField("sudo asks for your password. Enter it, or run the command from plan_deployment in a terminal")
		}
		if _, err := hereAsRoot(ctx, facts, in.SudoPassword, "true", nil); err != nil {
			return nil, &Problem{Code: Invalid, Message: "sudo does not accept the password", Fields: map[string]string{"sudo_password": "wrong"}}
		}
	} else if asRoot && facts.Sudo == deploy.NoSudo {
		return nil, problem(Unavailable, "this needs administrator rights, but there is no sudo. Start nixplore as root, or run the command from plan_deployment")
	}
	detect := placeholder(p.f.Doc, u) != ""
	steps := []store.Step{}
	if detect {
		steps = append(steps, store.Step{ID: "hardware", Title: "Detect the hardware"})
	}
	steps = append(append(steps, p.steps()...), store.Step{ID: "activate", Title: "Activate"})
	return a.start(ctx, jobs.Spec{Flake: p.f.ID, Builds: true, Kind: "deploy", Title: fmt.Sprintf("Use %s %s on this machine", u.Ref(), p.tag()), Steps: steps}, func(ctx context.Context, r *jobs.Run) (any, error) {
		defer p.close()
		if detect {
			if err := r.Do(ctx, "hardware", func(log func(string)) (string, error) {
				command := "nixos-generate-config --show-hardware-config"
				if u.Disk != nil {
					command += " --no-filesystems"
				}
				out, err := hereAsRoot(ctx, facts, in.SudoPassword, command, log)
				if err != nil {
					return "", err
				}
				if saved, err := p.learn(ctx, u, out, facts.Host); err != nil || !saved {
					return "used for this deployment", err
				}
				return "added to the flake", nil
			}); err != nil {
				return nil, err
			}
			u = p.units[0]
		}
		if err := p.do(ctx, r); err != nil {
			return nil, err
		}
		res := &Deployment{Flake: p.f.Ref(), Release: p.tag(), Unit: u.Ref(), Out: p.results[u.Ref()].Out}
		partly := false
		err := r.Do(ctx, "activate", func(log func(string)) (string, error) {
			file := filepath.Join(p.dir, ".install.sh")
			if err := os.WriteFile(file, []byte(deploy.Script(deploy.Settings{})), 0o600); err != nil {
				return "", err
			}
			args := []string{"sh", file, "--yes", "--store-path", res.Out}
			if in.Action != "switch" {
				args = append(args, "--"+in.Action)
			}
			if in.Force {
				args = append(args, "--force")
			}
			flake := p.dir
			if u.Kind == model.Package && p.release != nil {
				flake = a.reference(ctx, p) // so that it can be updated later
			}
			args = append(args, flake, u.Ref())
			for i := range args {
				args[i] = deploy.Quote(args[i])
			}
			command := strings.Join(args, " ") + " >&2"
			var err error
			if asRoot {
				_, err = hereAsRoot(ctx, facts, in.SudoPassword, command, log)
			} else {
				_, err = nix.Exec(ctx, "sh", []string{"-c", command}, nix.Command{Log: log})
			}
			var x *exec.ExitError
			if errors.As(err, &x) && x.ExitCode() == 4 {
				partly = true
				return "active, but some services did not start", nil
			}
			return "", scriptError(err)
		})
		if err == nil && partly {
			err = problem(Failed, "the configuration is active, but some services did not start. The log says which")
		}
		return res, err
	})
}

var here struct {
	sync.Mutex
	facts *deploy.Facts
	when  time.Time
}

// thisMachine describes the machine nixplore runs on.
func thisMachine(ctx context.Context) (*deploy.Facts, error) {
	here.Lock()
	defer here.Unlock()
	if here.facts == nil || time.Since(here.when) > time.Minute {
		f, err := deploy.Here(ctx)
		if err != nil {
			return nil, err
		}
		here.facts, here.when = f, time.Now()
	}
	return here.facts, nil
}

func hereAsRoot(ctx context.Context, f *deploy.Facts, password, command string, log func(string)) (string, error) {
	c := nix.Command{Log: log}
	bin, args := "sudo", []string{"-n", "sh", "-c", command}
	switch f.Sudo {
	case deploy.IsRoot:
		bin, args = "sh", []string{"-c", command}
	case deploy.WithPassword:
		args = []string{"-S", "-p", "", "sh", "-c", command}
		c.Stdin = strings.NewReader(password + "\n")
	}
	out, err := nix.Exec(ctx, bin, args, c)
	return string(out), err
}

// deployVM starts a NixOS system in a virtual machine.
func (a *App) deployVM(ctx context.Context, p *pipeline, in DeployRequest) (*JobView, error) {
	u := p.units[0]
	if u.Kind != model.NixOS {
		return nil, problem(Invalid, "only NixOS systems run in a virtual machine, %s is something else", u.Ref())
	}
	if !ActorFrom(ctx).Local {
		return nil, problem(Forbidden, "virtual machines only start on your own computer. Run the command from plan_deployment there")
	}
	if s := gen.System(p.f.Doc, u); s != a.Nix.System(ctx) {
		return nil, problem(Invalid, "%s is made for %s, but this machine is %s", u.Ref(), s, a.Nix.System(ctx))
	}
	p.attrs[u.Ref()] = `nixosConfigurations.` + quoteAttr(u.Name) + `.config.system.build.vm`
	steps := append(p.steps(), store.Step{ID: "run", Title: "Run the virtual machine"})
	return a.start(ctx, jobs.Spec{Flake: p.f.ID, Builds: true, Kind: "vm", Title: fmt.Sprintf("Try %s %s in a virtual machine", u.Name, p.tag()), Steps: steps}, func(ctx context.Context, r *jobs.Run) (any, error) {
		defer p.close()
		if err := p.do(ctx, r); err != nil {
			return nil, err
		}
		return nil, r.Do(ctx, "run", func(log func(string)) (string, error) { return p.runVM(ctx, u, log) })
	})
}

// runVM runs until the virtual machine is switched off or the job cancelled.
func (p *pipeline) runVM(ctx context.Context, u *model.Unit, log func(string)) (string, error) {
	out := p.results[u.Ref()].Out
	found, err := filepath.Glob(filepath.Join(out, "bin", "run-*-vm"))
	if err != nil || len(found) != 1 {
		return "", problem(Failed, "%s contains no virtual machine", out)
	}
	disks := filepath.Join(p.a.Dir, "vm")
	if err := os.MkdirAll(disks, 0o700); err != nil {
		return "", err
	}
	disk := filepath.Join(disks, fmt.Sprintf("%d-%s.qcow2", p.f.ID, u.Name))
	var forwards []string
	for _, x := range []struct {
		guest, first int
		text         string
	}{{22, 2222, "SSH: ssh -p %d %s@localhost"}, {80, 8080, "Web server: http://localhost:%d"}, {443, 8443, "Web server with TLS: https://localhost:%d"}} {
		port, err := freePort(x.first)
		if err != nil {
			return "", err
		}
		forwards = append(forwards, fmt.Sprintf("hostfwd=tcp:127.0.0.1:%d-:%d", port, x.guest))
		if x.guest == 22 {
			log(fmt.Sprintf(x.text, port, "USER"))
		} else {
			log(fmt.Sprintf(x.text, port))
		}
	}
	options := "-m 4096 -smp " + strconv.Itoa(max(1, min(4, evaluations())))
	if os.Getenv("DISPLAY") == "" && os.Getenv("WAYLAND_DISPLAY") == "" {
		options += " -display none"
		log("There is no screen, so the machine runs without a window.")
	}
	log("The disk is kept in " + disk + ". Delete the file to start over.")
	log("Switch the machine off or cancel this job to stop it.")
	_, err = nix.Exec(ctx, found[0], nil, nix.Command{Dir: disks, Log: log, Env: []string{
		"NIX_DISK_IMAGE=" + disk, "QEMU_OPTS=" + options, "QEMU_NET_OPTS=" + strings.Join(forwards, ",")}})
	return "switched off", err
}

// freePort returns the first port from a number on that nobody listens on.
func freePort(from int) (int, error) {
	for p := from; p < from+100; p++ {
		if l, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(p))); err == nil {
			return p, l.Close()
		}
	}
	return 0, problem(Unavailable, "no port is free near %d", from)
}
