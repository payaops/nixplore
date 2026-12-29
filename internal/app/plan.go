package app

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"slices"
	"strings"

	"nixplore/internal/deploy"
	"nixplore/internal/gen"
	"nixplore/internal/known"
	"nixplore/internal/model"
	"nixplore/internal/store"
	"nixplore/internal/vet"
)

// PlanRequest names what should be deployed.
type PlanRequest struct {
	Flake   string `json:"flake" jsonschema:"name of the flake, or owner/name"`
	Unit    string `json:"unit,omitempty" jsonschema:"what to deploy, as kind/name; may be left out when there is only one"`
	Release string `json:"release,omitempty" jsonschema:"release such as v3, or draft for the current state; by default the latest release"`
}

// Plan lists the ways to put a unit to use.
type Plan struct {
	Flake   string     `json:"flake"`
	Release string     `json:"release" jsonschema:"what is deployed, draft means the current state"`
	Unit    string     `json:"unit"`
	System  string     `json:"system" jsonschema:"platform, such as x86_64-linux"`
	Notes   []string   `json:"notes,omitempty" jsonschema:"what to know or fix before"`
	Ways    []Way      `json:"ways"`
	Best    string     `json:"recommended,omitempty" jsonschema:"id of the way that takes the least effort in this situation"`
	Why     string     `json:"why,omitempty" jsonschema:"why it is recommended"`
	Save    bool       `json:"release_first,omitempty" jsonschema:"the recommended way installs releases, so create a release with the latest changes first"`
	Disks   []PlanDisk `json:"disks,omitempty" jsonschema:"disks of the layout, for the parameter disks of the deploy operation"`
}

// PlanDisk is a disk of a layout.
type PlanDisk struct {
	Name   string `json:"name"`
	Device string `json:"device" jsonschema:"device in the configuration"`
}

// Way is one way to put a unit to use.
type Way struct {
	ID      string         `json:"id"`
	Title   string         `json:"title"`
	When    string         `json:"when" jsonschema:"which situation this is for"`
	Method  Method         `json:"method,omitempty" jsonschema:"method for the deploy operation; without it, run the commands yourself"`
	Needs   []string       `json:"needs,omitempty" jsonschema:"parameters that the deploy operation needs for this"`
	Erases  bool           `json:"erases,omitempty" jsonschema:"deletes the data on the target"`
	Blocked string         `json:"blocked,omitempty" jsonschema:"why this is not possible right now"`
	Steps   []PlanStep     `json:"steps"`
	Changes []model.Change `json:"changes,omitempty" jsonschema:"changes for edit_flake that set this up"`
}

// PlanStep is a step, often with a command.
type PlanStep struct {
	Text    string `json:"text"`
	Command string `json:"command,omitempty"`
}

// pick finds a unit. Without a name it is the only one that suits.
func pick(doc *model.Flake, ref string, suits func(*model.Unit) bool) (*model.Unit, error) {
	if ref == "" {
		var found []string
		for _, u := range doc.Units {
			if suits(u) {
				found = append(found, u.Ref())
			}
		}
		if len(found) > 1 {
			return nil, &Problem{Code: Invalid, Message: "say which unit, one of: " + strings.Join(found, ", "), Fields: map[string]string{"unit": "required"}}
		}
		if len(found) == 1 {
			ref = found[0]
		}
	}
	u, err := doc.Find(ref)
	if err != nil {
		return nil, problem(NotFound, "%s", err)
	}
	return u, nil
}

// unsaved reports whether a flake was changed after its latest release.
func unsaved(f *store.Flake) bool { return f.Releases > 0 && f.Rev != f.ReleaseRev }

// notReleased explains why a release lacks a unit that the flake has by now.
func notReleased(err error, f *store.Flake, unit, tag string, mine bool) error {
	if tag == "draft" || !mine || unit == "" {
		return err
	}
	u, missing := f.Doc.Find(unit)
	if missing != nil {
		return err
	}
	return problem(NotFound, "%s is not in %s; create a release with it, or use the release draft for the current state", u.Ref(), tag)
}

// useful units are of use on their own. Modules are parts of others.
func useful(u *model.Unit) bool { return u.Kind != model.Module }

// PlanDeployment lists the ways to deploy a unit.
func (a *App) PlanDeployment(ctx context.Context, in PlanRequest) (*Plan, error) {
	f, err := a.Find(ctx, in.Flake)
	if err != nil {
		return nil, err
	}
	doc, tag := f.Doc, "draft"
	older := "" // the release, when it is not the latest one
	base := strings.TrimSuffix(a.access(ctx, f).Git, ".git")
	ref := base + "/archive/main.tar.gz"
	if in.Release != "draft" && (in.Release != "" || f.Releases > 0) {
		r, err := a.release(ctx, f, in.Release)
		if err != nil {
			return nil, err
		}
		if doc, err = a.released(ctx, f, r); err != nil {
			return nil, err
		}
		if tag = r.Tag(); r.Number != f.Releases {
			ref, older = base+"/archive/"+tag+".tar.gz", tag
		}
	}
	u, err := pick(doc, in.Unit, useful)
	if err != nil {
		return nil, notReleased(err, f, in.Unit, tag, ActorFrom(ctx).CanEdit(f))
	}
	p := &Plan{Flake: f.Ref(), Release: tag, Unit: u.Ref()}
	note := func(format string, args ...any) { p.Notes = append(p.Notes, fmt.Sprintf(format, args...)) }
	mine := ActorFrom(ctx).CanEdit(f)
	switch {
	case f.Releases == 0:
		note("There is no release yet. nixplore can deploy the current state, but commands that download the flake work only after the first release. Create one first.")
	case tag != "draft" && f.Rev != f.ReleaseRev && mine:
		note("The flake was changed after %s. Create a release to deploy the changes.", tag)
	case tag == "draft" && unsaved(f) && mine:
		latest, err := a.release(ctx, f, "")
		if err != nil {
			return nil, err
		}
		old, err := a.released(ctx, f, latest)
		if err != nil {
			return nil, err
		}
		if _, err := old.Find(u.Ref()); err != nil {
			note("%s is not in %s, so commands that download the flake do not work for it yet. nixplore can deploy the current state. Create a release for everything else.", u.Ref(), latest.Tag())
		} else {
			note("The flake was changed after %s. nixplore can deploy the current state, but commands that download the flake use %[1]s. Create a release first to get the changes there.", latest.Tag())
		}
	}
	if f.Visibility == store.Private {
		note("The flake is private, so Nix needs an access token for the commands that download it. Create one at %s/settings#tokens, the next page says how Nix uses it. Or share the flake by a secret link, then Nix needs no token.", a.base(ctx))
	}
	if mine {
		n := 0
		for _, x := range a.Findings(ctx, doc) {
			if x.Severity == vet.Error && (x.Unit == u.Ref() || x.Unit == "") {
				n++
				note("Fix this first: %s", x.Message)
			} else if x.Code == "no-login" && x.Unit == u.Ref() {
				note("%s", x.Message)
			}
		}
	}
	if placeholder(doc, u) != "" {
		note("The hardware is not known yet. It is detected on the machine during the deployment and added to the flake.")
	}
	if u, err := url.Parse(base); err == nil && slices.Contains([]string{"localhost", "127.0.0.1", "::1"}, u.Hostname()) {
		note("Only this computer can reach %s. For other machines use SSH, a mirror, or let the server listen on the network.", u.Host)
	}
	if u.Disk != nil {
		for i, d := range u.Disk.Devices {
			p.Disks = append(p.Disks, PlanDisk{gen.DiskName(u.Disk, i), d})
		}
	}
	w := ways{a: a, ctx: ctx, f: f, doc: doc, u: u, ref: ref, base: base, older: older, draft: tag == "draft" && unsaved(f), mine: mine, canBuild: ActorFrom(ctx).Allowed(store.BuildScope) && mine && a.canNix()}
	p.Ways = w.list()
	p.Best, p.Why = w.recommend()
	if i := slices.IndexFunc(p.Ways, func(x Way) bool { return x.ID == p.Best }); i >= 0 {
		p.Save = mine && w.draft && p.Ways[i].Method == ""
	}
	return p, nil
}

// Recommended is the way that takes the least effort, or nil.
func (p *Plan) Recommended() *Way {
	for i := range p.Ways {
		if p.Ways[i].ID == p.Best {
			return &p.Ways[i]
		}
	}
	return nil
}

type ways struct {
	a              *App
	ctx            context.Context
	f              *store.Flake
	doc            *model.Flake
	u              *model.Unit
	ref, base      string
	older          string // the release, when it is not the latest one
	draft          bool   // the current state, which differs from the latest release
	mine, canBuild bool
	here           *deploy.Facts // this computer, when nixplore may change it
	out            []Way
}

// recommend picks the way that takes the least effort and still leaves the
// person with something that works. The other ways stay available.
func (w *ways) recommend() (id, why string) {
	usable := func(id string) bool {
		return slices.ContainsFunc(w.out, func(x Way) bool { return x.ID == id && x.Blocked == "" })
	}
	does := func(id string) bool { // nixplore does it, not only commands to copy
		return slices.ContainsFunc(w.out, func(x Way) bool { return x.ID == id && x.Blocked == "" && x.Method != "" })
	}
	first := func(ids ...string) string {
		for _, id := range ids {
			if usable(id) {
				return id
			}
		}
		return ""
	}
	switch w.u.Kind {
	case model.NixOS:
		if gen.ImageOnly(w.u) {
			return first("image"), "This configuration is made for an image, so build it and start it from there."
		}
		// Another configuration on this computer would lock people out, so the
		// names have to be the same.
		if does("this-machine") && w.here != nil && w.here.Host == hostName(w.u) {
			return "this-machine", "This computer has the name of the configuration, " + w.here.Host + ". One click builds and activates it, and you can go back at any time."
		}
		if w.u.Disk == nil {
			if w.loopback() && does("ssh") {
				return "ssh", "The configuration keeps the disks as they are, so it is for a machine that runs NixOS already. nixplore does everything over SSH and goes back by itself when the machine cannot be reached afterwards."
			}
			return first("command", "ssh"), "The configuration keeps the disks as they are, so it is for a machine that runs NixOS already. One command there does everything."
		}
		if does("erase") && (w.loopback() || !graphical(w.u)) {
			return "erase", "The machine can run any Linux, or the NixOS installer from a USB stick as explained below. nixplore installs everything over SSH, and you confirm which disk is erased."
		}
		return first("live-system", "erase"), "Start the new machine from a USB stick and run one command. The script finds the hardware, asks which disk to use and installs everything."
	case model.Home, model.Darwin, model.SystemManager:
		if does("this-machine") {
			return "this-machine", "It fits the computer you are using right now. One click builds and activates it, and the old state stays available."
		}
		if w.loopback() && does("ssh") {
			return "ssh", "nixplore connects to the machine, installs Nix if it is missing and activates everything."
		}
		return first("system", "command", "ssh"), "One command on the machine does everything. It installs Nix if it is missing and asks before it changes something."
	case model.Shell, model.Package:
		id := "open"
		if w.u.Kind == model.Package {
			id = "run"
		}
		if w.mine && (w.f.Releases == 0 || w.f.Visibility == store.Private) { // others cannot download it
			return first("command", id), "One command is enough, also on a computer without Nix. It needs no access token and no release."
		}
		return first(id, "command"), "One command is enough on a computer with Nix, and nothing is installed permanently."
	case model.Module:
		return first("import"), "A module is a part of other configurations, so import it there."
	}
	return "", ""
}

// loopback reports whether only this computer can reach the server.
func (w *ways) loopback() bool {
	u, err := url.Parse(w.base)
	return err == nil && slices.Contains([]string{"localhost", "127.0.0.1", "::1"}, u.Hostname())
}

// hostName is the name of the machine that a system is for.
func hostName(u *model.Unit) string {
	name := u.Name
	if o := u.Option("networking.hostName"); o != nil {
		json.Unmarshal(o.Value, &name)
	}
	return name
}

// graphical reports whether people sit in front of a system.
func graphical(u *model.Unit) bool {
	return slices.ContainsFunc(u.Options, func(o model.Option) bool {
		if string(o.Value) != "true" {
			return false
		}
		for _, p := range []string{"services.desktopManager.", "services.xserver.", "services.displayManager.", "programs.hyprland.", "programs.niri.", "programs.sway."} {
			if strings.HasPrefix(o.Path, p) {
				return true
			}
		}
		return false
	})
}

func (w *ways) add(x Way) {
	if !w.canBuild {
		x.Method, x.Needs = "", nil
	}
	w.out = append(w.out, x)
}

// target is the flake reference with the name of the unit.
func (w *ways) target() string { return shellWord(w.ref + "#" + w.u.Name) }

func shellWord(s string) string {
	if strings.Trim(s, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789._-/:#@+=,%") == "" {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// script is the command that downloads and runs the install script.
func (w *ways) script(options string) []PlanStep {
	if w.mine && (w.f.Visibility == store.Private || w.f.Releases == 0) {
		if w.draft {
			return []PlanStep{{Text: "The flake is private, so the machine needs an install link. Links install releases: create a release with the changes first, then make a link for it."}}
		}
		cmd := "nixplore link create " + w.f.Doc.Name + " " + w.u.Ref()
		if w.older != "" {
			cmd += " --release " + w.older
		}
		return []PlanStep{{Text: "Make an install link and run its command on the machine. Whoever knows the link can use it, so keep it to yourself. It expires after a day.", Command: cmd}}
	}
	address := w.base + "/install/" + w.u.Ref()
	if w.older != "" {
		address += "?release=" + w.older
	}
	run := "sh"
	if options != "" {
		run += " -s -- " + options
	}
	return []PlanStep{{Text: "Run this on the machine. It installs Nix if necessary, shows what it is going to do and asks before it changes anything.",
		Command: "curl -fsSL " + shellWord(address) + " | " + run}}
}

// sudo is what this machine needs to change the system.
func sudo(f *deploy.Facts) []string {
	if f.Sudo == deploy.WithPassword {
		return []string{"sudo_password"}
	}
	return nil
}

func (w *ways) list() []Way {
	local := ActorFrom(w.ctx).Local
	cmd := gen.Command(w.doc, w.u, w.ref)
	sshNote := PlanStep{Text: "nixplore connects over SSH, installs Nix if it is missing, builds the configuration and activates it."}
	switch w.u.Kind {
	case model.NixOS:
		if gen.ImageOnly(w.u) {
			w.images()
			w.vm()
			break
		}
		if local {
			if f, err := thisMachine(w.ctx); err == nil && f.NixOS && !f.Installer {
				w.here = f
				w.add(Way{ID: "this-machine", Title: "This computer", When: "This computer runs NixOS and should use the configuration.", Method: ThisMachine, Needs: sudo(f), Steps: []PlanStep{
					{"Build and activate the configuration.", cmd}, {"Go back to the configuration before, if something is wrong.", "sudo nixos-rebuild switch --rollback"}}})
			}
		}
		w.vm()
		w.add(Way{ID: "ssh", Title: "Another NixOS machine, over SSH", When: "The machine runs NixOS already and you can log in to it.", Method: OverSSH, Needs: []string{"host"}, Steps: []PlanStep{
			{"nixplore builds the configuration, copies it over and activates it. When the machine cannot be reached afterwards, it returns to its old configuration by itself.", ""},
			{"The same by hand, on a computer with Nix:", "nixos-rebuild switch --flake " + w.target() + " --target-host root@HOST"}}})
		w.add(Way{ID: "command", Title: "One command on the machine", When: "The machine runs NixOS already and you sit in front of it.", Steps: append(w.script(""), PlanStep{"Or by hand:", cmd})})
		live := Way{ID: "live-system", Title: "A new machine, with a USB stick", When: "The machine has no system yet, or one that can be deleted.", Erases: true, Steps: append([]PlanStep{
			{"Download the minimal ISO image from https://nixos.org/download and write it to a USB stick.", "sudo dd if=nixos-minimal.iso of=/dev/sdX bs=4M status=progress oflag=sync"},
			{"Start the machine from the stick and connect it to the network. A cable works on its own, for Wi-Fi run nmtui.", ""}}, w.script("")...)}
		erase := Way{ID: "erase", Title: "Erase a machine and install NixOS, over SSH", When: "A rented server, or any machine that runs Linux or was started from a USB stick. Everything on it will be deleted.", Method: Erase, Erases: true,
			Needs: []string{"host", "confirm"}, Steps: []PlanStep{
				{"Does the machine run no Linux yet? Write the minimal ISO image from https://nixos.org/download to a USB stick, start the machine from it, and connect it to the network. Then choose a password for root there and look up the address:", "sudo passwd root; ip -brief address"},
				{"After you confirm, nixplore starts the NixOS installer if it does not run already, partitions the disks and installs the configuration.", ""},
				{"The same by hand, on a computer with Nix:", "nix run nixpkgs#nixos-anywhere -- --flake " + w.target() + " --target-host root@HOST"}}}
		if w.u.Disk == nil {
			erase.Blocked = "The configuration does not say how to partition the disks. Choose a disk layout first."
			live.Steps = slices.Insert(live.Steps, 2, PlanStep{"The configuration has no disk layout. Partition the disks yourself and mount them below /mnt, or choose a layout in nixplore first.", ""})
		} else if w.u.Disk.Encrypt {
			erase.Needs = append(erase.Needs, "passphrase")
		}
		w.add(live)
		w.add(erase)
		w.cloud()
		w.images()
		w.upgrade()
	case model.Home:
		if cmd == "" { // embedded in a system
			for _, x := range w.doc.Units {
				if slices.Contains(x.Homes, w.u.Name) {
					w.add(Way{ID: "system", Title: "Together with " + x.Name, When: "This home is part of " + x.Ref() + ".", Steps: []PlanStep{{"Deploy " + x.Ref() + ", it activates the home as well.", gen.Command(w.doc, x, w.ref)}}})
				}
			}
			break
		}
		if local {
			if f, err := thisMachine(w.ctx); err == nil && f.User == w.u.User() && f.System() == gen.System(w.doc, w.u) {
				w.add(Way{ID: "this-machine", Title: "This computer", When: "Your account " + f.User + " should use the configuration.", Method: ThisMachine, Steps: []PlanStep{
					{"Build and activate the configuration. Files that are in the way get the ending .backup.", cmd}, {"Show earlier generations. Each has a script called activate that goes back to it.", "home-manager generations"}}})
			}
		}
		w.add(Way{ID: "ssh", Title: "Another machine, over SSH", When: "You can log in to the machine as " + w.u.User() + ".", Method: OverSSH, Needs: []string{"host"}, Steps: []PlanStep{sshNote}})
		w.add(Way{ID: "command", Title: "One command on the machine", When: "You sit in front of the machine.", Steps: append(w.script(""), PlanStep{"Or, if it has Nix:", cmd})})
	case model.Darwin:
		if local {
			if f, err := thisMachine(w.ctx); err == nil && f.Kernel == "Darwin" {
				w.add(Way{ID: "this-machine", Title: "This Mac", When: "This Mac should use the configuration.", Method: ThisMachine, Needs: sudo(f), Steps: []PlanStep{
					{"Build and activate the configuration.", cmd}, {"Go back to the configuration before.", "sudo darwin-rebuild --rollback"}}})
			}
		}
		w.add(Way{ID: "ssh", Title: "Another Mac, over SSH", When: "Remote Login is switched on in the system settings of the Mac.", Method: OverSSH, Needs: []string{"host"}, Steps: []PlanStep{sshNote}})
		w.add(Way{ID: "command", Title: "One command on the Mac", When: "You sit in front of the Mac.", Steps: append(w.script(""), PlanStep{"Or, if it has Nix:", cmd})})
	case model.SystemManager:
		if local {
			if f, err := thisMachine(w.ctx); err == nil && f.Systemd && !f.NixOS && f.System() == gen.System(w.doc, w.u) {
				w.add(Way{ID: "this-machine", Title: "This computer", When: "This computer runs " + f.Name + " and should use the configuration.", Method: ThisMachine, Needs: sudo(f), Steps: []PlanStep{{"Build and activate the configuration.", cmd}}})
			}
		}
		w.add(Way{ID: "ssh", Title: "Another machine, over SSH", When: "A machine with Ubuntu, Debian or another distribution with systemd.", Method: OverSSH, Needs: []string{"host"}, Steps: []PlanStep{sshNote}})
		w.add(Way{ID: "command", Title: "One command on the machine", When: "You sit in front of the machine.", Steps: append(w.script(""), PlanStep{"Or, if it has Nix:", cmd})})
	case model.Shell:
		w.add(Way{ID: "open", Title: "Open the shell", When: "You want the tools for a while. Nothing is installed permanently.", Steps: []PlanStep{{"Opens a shell with everything in it, exit leaves it again.", cmd}}})
		w.add(Way{ID: "direnv", Title: "Open it by itself in a folder", When: "You want the tools whenever you work on a project. This needs direnv with nix-direnv.", Steps: []PlanStep{
			{"Run this in the folder of the project.", "echo 'use flake " + strings.Trim(w.target(), "'") + "' > .envrc && direnv allow"}}})
		w.add(Way{ID: "command", Title: "One command on any machine", When: "With or without Nix. The script installs Nix when it is missing.", Steps: w.script("")})
	case model.Package:
		w.add(Way{ID: "run", Title: "Run it once", When: "You want to try the package.", Steps: []PlanStep{{"Builds and starts it, nothing is installed permanently.", cmd}}})
		install := Way{ID: "this-machine", Title: "Install it for your account", When: "You want to use the package from the terminal.", Steps: []PlanStep{
			{"Add it to your profile.", "nix profile add " + w.target()}, {"Update it later.", "nix profile upgrade " + w.u.Name}, {"Remove it again.", "nix profile remove " + w.u.Name}}}
		if local {
			install.Method = ThisMachine
		}
		w.add(install)
		w.add(Way{ID: "ssh", Title: "Install it on another machine, over SSH", When: "You can log in to the machine.", Method: OverSSH, Needs: []string{"host"}, Steps: []PlanStep{sshNote}})
		w.add(Way{ID: "input", Title: "Use it in another flake", When: "You have a flake with systems, homes or shells.", Steps: []PlanStep{
			{"Add this flake as an input.", "inputs." + inputName(w.doc.Name) + ".url = \"" + w.ref + "\";"},
			{"Use the package in a list of packages.", "inputs." + inputName(w.doc.Name) + ".packages.${pkgs.stdenv.hostPlatform.system}." + quoteAttr(w.u.Name)}}})
		w.add(Way{ID: "command", Title: "One command on any machine", When: "With or without Nix. The script installs Nix when it is missing.", Steps: w.script("")})
	case model.Module:
		name := inputName(w.doc.Name)
		steps := []PlanStep{{"Add this flake as an input of the other flake.", "inputs." + name + ".url = \"" + w.ref + "\";"},
			{"Import the module in the configuration.", "imports = [ inputs." + name + "." + gen.OutputAttr(w.u) + " ];"}}
		if e := w.u.Module.Enable; e != "" {
			steps = append(steps, PlanStep{"Switch it on.", strings.TrimSuffix(e, ".enable") + ".enable = true;"})
		}
		w.add(Way{ID: "import", Title: "Import it in another configuration", When: "A module is a building block for other configurations.", Steps: steps})
	}
	return w.out
}

// inputName turns the name of a flake into one that needs no quotes.
func inputName(s string) string {
	s = strings.NewReplacer(".", "-").Replace(s)
	if s != "" && s[0] >= '0' && s[0] <= '9' {
		s = "flake-" + s
	}
	return s
}

func (w *ways) vm() {
	if w.u.System != "" && !strings.HasSuffix(gen.System(w.doc, w.u), "-linux") {
		return
	}
	x := Way{ID: "vm", Title: "Try it in a virtual machine", When: "You want to look at the system first. Nothing on this computer is changed.", Steps: []PlanStep{
		{"Builds the system and starts it in a window. It uses the users and passwords of the configuration.", "nix run " + shellWord(w.ref+"#nixosConfigurations."+quoteAttr(w.u.Name)+".config.system.build.vm")}}}
	if ActorFrom(w.ctx).Local && gen.System(w.doc, w.u) == w.a.Nix.System(w.ctx) {
		x.Method = InVM
	}
	w.add(x)
}

// cloud creates a server in the account of the person at a provider.
func (w *ways) cloud() {
	x := Way{ID: "cloud", Title: "A new server in your cloud account", When: "You have an account at Hetzner Cloud or DigitalOcean. A server is rented there, and the configuration is installed on it.", Steps: []PlanStep{
		{"Connect your account at the provider once, with a token from there.", "nixplore cloud connect hetzner --token @token.txt"},
		{"Look at the sizes and prices.", "nixplore cloud sizes hetzner"},
		{"Create the server. It says what it costs and asks before it rents anything.", "nixplore cloud create " + w.f.Doc.Name + " " + w.u.Ref() + " --provider hetzner"}}}
	if p := Describe(w.a.rentable(w.ctx, w.doc, w.u)); p != nil {
		x.Blocked = Sentence(p.Message) + "."
	}
	w.add(x)
}

func (w *ways) images() {
	formats := w.u.Images
	x := Way{ID: "image", Title: "Build an image", When: "For a USB stick, a virtual machine or a cloud provider.", Steps: []PlanStep{}}
	for _, id := range formats {
		im, ok := known.ImageByID(id)
		if !ok {
			continue
		}
		x.Steps = append(x.Steps, PlanStep{im.Title + ": " + im.Summary + ".", "nix build " + shellWord(w.ref+"#"+w.u.Name+"-"+id)})
	}
	if len(formats) == 0 {
		x.Steps = append(x.Steps, PlanStep{"nixplore builds an installer, a disk for a virtual machine or cloud, or another format.", "nixplore image " + w.f.Doc.Name + " iso " + w.u.Ref()})
	}
	w.add(x)
}

// upgrade lets a machine follow the releases on its own.
func (w *ways) upgrade() {
	if !w.mine || w.f.Visibility == store.Private {
		return
	}
	value, _ := json.Marshal(map[string]any{"enable": true, "flake": w.ref + "#" + w.u.Name, "dates": "04:40", "allowReboot": false})
	x := Way{ID: "upgrade", Title: "Let the machine update itself", When: "The machine should use new releases without your help.", Steps: []PlanStep{
		{"With this setting the machine looks for a new release every night and switches to it. Deploy it once, everything after that happens by itself.", ""}},
		Changes: []model.Change{{Do: "set_option", Unit: w.u.Ref(), Path: "system.autoUpgrade", Value: value}}}
	if w.u.Option("system.autoUpgrade") != nil || w.u.Option("system.autoUpgrade.enable") != nil {
		x.Blocked = "This is set up already."
	}
	w.add(x)
}
