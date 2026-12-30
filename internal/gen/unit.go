package gen

import (
	"fmt"
	"slices"
	"sort"
	"strings"

	"nixplore/internal/known"
	"nixplore/internal/model"
	nx "nixplore/internal/nixexpr"
)

// order ranks the top-level sections of a module so that files read from the
// machine's foundations up to its applications.
var order = map[string]int{
	"imports": 0, "home": 5, "wsl": 8, "boot": 10, "fileSystems": 12, "swapDevices": 13, "zramSwap": 14, "hardware": 15,
	"networking": 20, "time": 25, "i18n": 26, "console": 27, "location": 28, "fonts": 30, "stylix": 31, "catppuccin": 31,
	"security": 35, "sops": 36, "age": 36, "users": 40, "xdg": 45, "gtk": 46, "qt": 46, "wayland": 47, "xsession": 47,
	"services": 50, "programs": 55, "virtualisation": 60, "homebrew": 62, "systemd": 65, "launchd": 65, "environment": 70,
	"home-manager": 80, "nixpkgs": 90, "nix": 91, "system": 95,
}

func rank(path []string) int {
	if r, ok := order[path[0]]; ok {
		return r
	}
	return 58
}

func (g *generator) unit(u *model.Unit) error {
	switch u.Kind {
	case model.Shell:
		return g.shell(u)
	case model.Package:
		return g.pkg(u)
	}
	return g.module(u)
}

// Defaults lists the options nixplore adds to a unit unless the user has set
// them: host name, state version, boot loader and the like.
func Defaults(f *model.Flake, u *model.Unit) []Derived {
	g := &generator{Flake: f, files: map[string]File{}, used: map[string]bool{}, embedded: map[string]bool{}}
	for _, x := range f.Units {
		for _, h := range x.Homes {
			g.embedded[h] = true
		}
	}
	return g.defaults(u)
}

func (g *generator) defaults(u *model.Unit) []Derived {
	var out []Derived
	set := func(p string, v nx.Expr, why string) {
		if u.Option(p) == nil {
			out = append(out, Derived{p, v, why})
		}
	}
	setsAny := func(prefix string) bool {
		return slices.ContainsFunc(u.Options, func(o model.Option) bool { return strings.HasPrefix(o.Path, prefix) })
	}
	release := known.Release(g.Channel)
	switch u.Kind {
	case model.NixOS:
		set("networking.hostName", nx.Str(u.Name), "the name of this configuration")
		for _, h := range u.Homes {
			if home := g.Unit(model.Home, h); home != nil && !setsAny("users.users."+nx.AttrName(home.User())+".") {
				set("users.users."+nx.AttrName(home.User())+".isNormalUser", nx.Bool(true), "the home configuration needs this account")
			}
		}
		for _, id := range u.Images {
			if im, _ := known.ImageByID(id); im.NeedsVirtio() {
				set("image.modules."+nx.AttrName(id)+".boot.initrd.availableKernelModules", nx.Strings([]string{"virtio_blk", "virtio_pci", "virtio_scsi"}), "finds the disks of virtual machines")
			}
		}
		if d := u.Disk; d != nil && d.Custom == "" {
			if !setsAny("boot.loader.") {
				for _, x := range bootLoader(d) {
					set(x.Path, x.Value, x.Why)
				}
				if d.Mirror && d.Firmware != "uefi" {
					set("boot.loader.grub.devices", nx.Call{Fn: "lib.mkForce", Args: []nx.Expr{nx.List{}}}, "GRUB is installed through mirroredBoots")
				}
			}
			if d.Mirror && d.Filesystem != "zfs" {
				set("boot.swraid.mdadmConf", nx.Str("MAILADDR root\n"), "reports a failed disk to root")
			}
			if d.Filesystem == "zfs" {
				set("networking.hostId", nx.Str(HostID(u.Name)), "ZFS needs a stable host identifier")
			}
			if d.Ephemeral {
				root := persistRoot(d)
				dirs := []string{"/var/log", "/var/lib/nixos", "/var/lib/systemd", "/etc/NetworkManager/system-connections"}
				if root != "/persist" {
					dirs = append([]string{"/home"}, dirs...)
				} else {
					set(`fileSystems."/persist".neededForBoot`, nx.Bool(true), "persistent files are needed early")
				}
				p := `environment.persistence.` + nx.Quote(root)
				set(p, nx.Set(
					attr("hideMounts", nx.Bool(true)),
					attr("directories", nx.Strings(dirs)),
					attr("files", nx.Strings([]string{
						"/etc/machine-id",
						"/etc/ssh/ssh_host_ed25519_key",
						"/etc/ssh/ssh_host_ed25519_key.pub",
					})),
				), "/ is emptied on every boot, these paths are kept")
			}
		}
	case model.Home:
		user := u.User()
		home := "/home/" + user
		if strings.HasSuffix(System(g.Flake, u), "-darwin") {
			home = "/Users/" + user
		} else if user == "root" {
			home = "/root"
		}
		if !g.embedded[u.Name] { // otherwise the system configuration provides them
			set("home.username", nx.Str(user), "the account this configuration belongs to")
			set("home.homeDirectory", nx.Str(home), "the default location for this platform")
			set("programs.home-manager.enable", nx.Bool(true), "installs the home-manager command")
		}
		set("home.stateVersion", nx.Str(release), "release this configuration was created with; do not change it later")
		return out
	}

	if u.Kind != model.Module {
		if g.AllowUnfree {
			set("nixpkgs.config.allowUnfree", nx.Bool(true), "non-free packages are allowed in this flake")
		}
		if len(g.Insecure) > 0 {
			set("nixpkgs.config.permittedInsecurePackages", nx.Strings(g.Insecure), "explicitly allowed in this flake")
		}
		set("nixpkgs.hostPlatform", nx.Str(System(g.Flake, u)), "the platform of this machine")
	}
	switch u.Kind {
	case model.NixOS:
		set("nix.settings.experimental-features", nx.Strings([]string{"nix-command", "flakes"}), "this configuration is a flake")
		set("system.stateVersion", nx.Str(release), "release this machine was installed with; do not change it later")
	case model.Darwin:
		set("nix.settings.experimental-features", nx.Strings([]string{"nix-command", "flakes"}), "this configuration is a flake")
		set("system.stateVersion", nx.Int(darwinState(release)), "do not change it after the first activation")
	}
	return out
}

// darwinState maps a nixpkgs release to nix-darwin's own version counter.
func darwinState(release string) int64 {
	if release < "26.05" {
		return 6
	}
	return 7
}

func (g *generator) module(u *model.Unit) error {
	dir := Dir(u)
	target := u.OptionKind()
	var leaves []nx.Leaf
	leaf := func(p string, v nx.Expr, comment string) error {
		parts, err := nx.SplitPath(p)
		if err != nil {
			return err
		}
		leaves = append(leaves, nx.Leaf{Path: parts, Value: v, Comment: comment})
		return nil
	}

	var imports, sources nx.List
	if u.DetectHardware || u.HardwareConfig != "" {
		imports = append(imports, nx.Path("./hardware-configuration.nix"))
		content := u.HardwareConfig
		if strings.TrimSpace(content) == "" {
			content = hardwarePlaceholder(u.Disk != nil)
		}
		g.add(dir+"/hardware-configuration.nix", strings.TrimRight(content, "\n")+"\n")
	}
	if u.Disk != nil {
		sources = append(sources, g.moduleRef(model.NixOS, dir, "disko"))
		imports = append(imports, nx.Path("./disko.nix"))
		g.add(dir+"/disko.nix", nx.Print(diskConfig(u.Disk)))
		if u.Disk.Ephemeral && u.Disk.Custom == "" {
			sources = append(sources, g.moduleRef(model.NixOS, dir, "impermanence"))
		}
	}
	if len(u.Homes) > 0 {
		sources = append(sources, g.moduleRef(target, dir, "home-manager"))
	}
	for _, s := range u.Imports {
		if e := g.moduleRef(target, dir, s); !slices.Contains(append(slices.Clone(sources), imports...), e) {
			if _, local := e.(nx.Path); local {
				imports = append(imports, e)
			} else {
				sources = append(sources, e)
			}
		}
	}

	// Files of the user's own may set the same options, and they win.
	own := slices.ContainsFunc(u.Imports, func(s string) bool { return strings.HasPrefix(s, "./") })
	for _, d := range g.defaults(u) {
		if _, list := d.Value.(nx.List); own && !list && !strings.HasPrefix(d.Path, "nixpkgs.config.") && u.Disk == nil {
			d.Value = nx.Call{Fn: "lib.mkDefault", Args: []nx.Expr{d.Value}}
		}
		comment := ""
		if strings.HasSuffix(d.Path, "stateVersion") {
			comment = "The release this was first set up with. Keep it, even when you upgrade."
		}
		if err := leaf(d.Path, d.Value, comment); err != nil {
			return err
		}
	}
	for _, o := range u.Options {
		v, err := nx.ParseJSON(o.Value)
		if err != nil {
			return fmt.Errorf("option %s: %w", o.Path, err)
		}
		switch o.Priority {
		case "default":
			v = nx.Call{Fn: "lib.mkDefault", Args: []nx.Expr{v}}
		case "force":
			v = nx.Call{Fn: "lib.mkForce", Args: []nx.Expr{v}}
		}
		if err := leaf(o.Path, v, o.Comment); err != nil {
			return err
		}
	}

	if len(u.Packages) > 0 {
		p := "environment.systemPackages"
		if target == model.Home {
			p = "home.packages"
		}
		if err := leaf(p, g.packageList(u.Packages), ""); err != nil {
			return err
		}
	}
	overlays := slices.Clone(u.Overlays)
	for _, h := range u.Homes {
		if home := g.Unit(model.Home, h); home != nil {
			for _, o := range home.Overlays {
				if !slices.Contains(overlays, o) {
					overlays = append(overlays, o)
				}
			}
		}
	}
	if len(overlays) > 0 && u.Kind != model.Module && u.Kind != model.Home {
		if err := leaf("nixpkgs.overlays", g.overlays(overlays), ""); err != nil {
			return err
		}
	}
	for _, d := range g.homeDefaults(u) {
		if err := leaf(d.Path, d.Value, ""); err != nil {
			return err
		}
	}
	if err := g.unitFiles(u, dir, target, leaf); err != nil {
		return err
	}

	sort.SliceStable(leaves, func(i, j int) bool { return rank(leaves[i].Path) < rank(leaves[j].Path) })
	set, rest := nx.Merge(leaves)
	imports = append(sources, imports...)
	for len(rest) > 0 {
		// Two assignments that cannot share one literal are merged by the
		// module system instead.
		var extra nx.Attrs
		extra, rest = nx.Merge(rest)
		imports = append(imports, extra)
	}

	args := []string{"config", "inputs", "lib", "modulesPath", "pkgs"}
	var root nx.Expr = set
	if len(imports) > 0 {
		set.Bindings = append([]nx.Binding{attr("imports", imports)}, set.Bindings...)
		if len(set.Bindings) > 1 {
			set.Bindings[1].Gap = true
		}
		root = set
	}
	if u.Kind == model.Module && u.Module.Enable != "" {
		root = enableWrapper(u, set)
	}
	src := nx.Print(root)
	usedNames := nx.FreeNames(src, args...)
	lambda := nx.Lambda{Ellipsis: true}
	for _, a := range args {
		if usedNames[a] && !(a == "inputs" && u.Kind == model.Module) {
			lambda.Args = append(lambda.Args, a)
		}
	}
	lambda.Body = root
	var file nx.Expr = lambda
	if len(lambda.Args) == 0 {
		file = root
	}
	if u.Kind == model.Module && usedNames["inputs"] {
		file = nx.Lambda{Args: []string{"inputs"}, Body: file}
	}
	g.add(dir+"/default.nix", header(u)+nx.Print(file))
	return nil
}

func header(u *model.Unit) string {
	if u.Description == "" {
		return ""
	}
	return "# " + strings.ReplaceAll(strings.TrimSpace(u.Description), "\n", "\n# ") + "\n"
}

// enableWrapper hides a module's settings behind an enable option.
func enableWrapper(u *model.Unit, set nx.Attrs) nx.Expr {
	parts, _ := nx.SplitPath(u.Module.Enable)
	if parts[len(parts)-1] == "enable" && len(parts) > 1 {
		parts = parts[:len(parts)-1]
	}
	title := u.Description
	if title == "" {
		title = u.Name
	}
	out := nx.Attrs{}
	body := set
	if len(body.Bindings) > 0 && len(body.Bindings[0].Path) == 1 && body.Bindings[0].Path[0] == "imports" {
		out.Bindings = append(out.Bindings, body.Bindings[0])
		body.Bindings = slices.Clone(body.Bindings[1:])
	}
	if len(body.Bindings) > 0 {
		body.Bindings[0].Gap = false
	}
	out.Bindings = append(out.Bindings,
		nx.Binding{Gap: true, Path: append(append([]string{"options"}, parts...), "enable"),
			Value: nx.Call{Fn: "lib.mkEnableOption", Args: []nx.Expr{nx.Str(title)}}},
		nx.Binding{Gap: true, Path: []string{"config"},
			Value: nx.Call{Fn: "lib.mkIf", Args: []nx.Expr{nx.Raw("cfg.enable"), body}}})
	return nx.Let{Bindings: []nx.Binding{attr("cfg", nx.Raw("config."+nx.AttrPath(parts)))}, Body: out}
}

// homeDefaults lists what embeds home configurations in a system.
func (g *generator) homeDefaults(u *model.Unit) []Derived {
	if len(u.Homes) == 0 {
		return nil
	}
	var out []Derived
	set := func(p string, v nx.Expr, why string) {
		if u.Option(p) == nil {
			out = append(out, Derived{p, v, why})
		}
	}
	const how = "how home configurations become part of the system"
	set("home-manager.useGlobalPkgs", nx.Bool(true), how)
	set("home-manager.useUserPackages", nx.Bool(true), how)
	set("home-manager.backupFileExtension", nx.Str("hm-backup"), how)
	set("home-manager.extraSpecialArgs", nx.Set(nx.Inherit("inputs")), how)
	for _, h := range u.Homes {
		home := g.Unit(model.Home, h)
		if home == nil {
			continue
		}
		rel, _ := relative(Dir(u), Dir(home))
		set("home-manager.users."+nx.AttrName(home.User()), nx.Path(rel), "the unit "+home.Ref()+" is part of this system")
		if u.Kind == model.Darwin {
			set("users.users."+nx.AttrName(home.User())+".home", nx.Str("/Users/"+home.User()), "the home configuration needs this account")
		}
	}
	return out
}

// repoPaths are the places in the repository for the files of a unit.
func repoPaths(u *model.Unit) []string {
	var out []string
	for _, f := range u.Files {
		name := "files/" + safe(strings.TrimPrefix(strings.TrimPrefix(f.Path, "~/"), "/"))
		at := name
		for i := 2; slices.Contains(out, at); i++ {
			at = fmt.Sprintf("%s-%d", name, i)
		}
		out = append(out, at)
	}
	return out
}

// fileOption is the option that installs a file, without its last part.
func fileOption(target model.Kind, f model.File) string {
	switch {
	case target == model.Home:
		return "home.file." + nx.Quote(strings.TrimPrefix(strings.TrimPrefix(f.Path, "~/"), "/"))
	case strings.HasPrefix(f.Path, "/etc/"):
		return "environment.etc." + nx.Quote(strings.TrimPrefix(f.Path, "/etc/"))
	}
	// Outside /etc, let systemd-tmpfiles link the file into place.
	return "systemd.tmpfiles.settings.nixplore." + nx.Quote(f.Path) + `."L+"`
}

func (g *generator) unitFiles(u *model.Unit, dir string, target model.Kind, leaf func(string, nx.Expr, string) error) error {
	paths := repoPaths(u)
	for i, f := range u.Files {
		repo := paths[i]
		content := f.Content
		if content != "" && !strings.HasSuffix(content, "\n") {
			content += "\n"
		}
		g.files[dir+"/"+repo] = File{Path: dir + "/" + repo, Content: content, Executable: f.Executable, Blob: f.Blob, Size: f.Size}
		src := nx.Path("./" + repo)

		var err error
		switch option := fileOption(target, f); {
		case strings.HasPrefix(option, "systemd."):
			err = leaf(option+".argument", nx.Raw(`"${./`+repo+`}"`), "")
		case f.Executable && target == model.Home:
			err = leaf(option, nx.Set(attr("source", src), attr("executable", nx.Bool(true))), "")
		case f.Executable && target != model.Darwin:
			err = leaf(option, nx.Set(attr("source", src), attr("mode", nx.Str("0755"))), "")
		default:
			err = leaf(option+".source", src, "")
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func (g *generator) shell(u *model.Unit) error {
	spec := u.Shell
	if spec == nil {
		spec = &model.ShellSpec{}
	}
	var scripts []nx.Expr
	for _, s := range spec.Scripts {
		body := s.Content
		if !strings.HasSuffix(body, "\n") {
			body += "\n"
		}
		scripts = append(scripts, nx.Call{Fn: "pkgs.writeShellScriptBin", Args: []nx.Expr{nx.Str(s.Path), nx.Str(body)}})
	}
	set := nx.Attrs{}
	if u.Name != "default" {
		set.Bindings = append(set.Bindings, attr("name", nx.Str(u.Name)))
	}
	set.Bindings = append(set.Bindings, attr("packages", g.packageList(u.Packages, scripts...)))
	env := nx.Attrs{}
	for _, k := range sortedKeys(spec.Env) {
		env.Bindings = append(env.Bindings, attr(k, nx.Str(spec.Env[k])))
	}
	if len(spec.Libs) > 0 && spec.Env["LD_LIBRARY_PATH"] == "" {
		var libs nx.List
		for _, p := range spec.Libs {
			libs = append(libs, g.packageExpr(p, false))
		}
		env.Bindings = append(env.Bindings, nx.Binding{Path: []string{"LD_LIBRARY_PATH"},
			Comment: "Lets prebuilt binaries find these libraries",
			Value:   nx.Call{Fn: "pkgs.lib.makeLibraryPath", Args: []nx.Expr{libs}}})
	}
	if len(env.Bindings) > 0 {
		set.Bindings = append(set.Bindings, nx.Binding{Path: []string{"env"}, Value: env, Gap: true})
	}
	if hook := strings.TrimSpace(spec.Hook); hook != "" {
		set.Bindings = append(set.Bindings, nx.Binding{Path: []string{"shellHook"}, Value: nx.Str(hook + "\n"), Gap: true})
	}
	body := nx.Call{Fn: "pkgs.mkShell", Args: []nx.Expr{set}}
	lambda := nx.Lambda{Args: []string{"pkgs"}, Body: body}
	if nx.FreeNames(nx.Print(body), "inputs")["inputs"] {
		lambda.Args = []string{"inputs", "pkgs"}
	}
	g.add(Dir(u)+"/default.nix", header(u)+nx.Print(lambda))
	return nil
}

func hardwarePlaceholder(disko bool) string {
	fs := `
  # Matches the partition label used in the NixOS manual.
  fileSystems."/" = lib.mkDefault {
    device = "/dev/disk/by-label/nixos";
    fsType = "ext4";
  };
`
	args := "{\n  lib,\n  modulesPath,\n  ...\n}:"
	if disko {
		fs, args = "", "{ modulesPath, ... }:"
	}
	return `# Placeholder. The install script replaces this file with the output of
# nixos-generate-config on the target machine. To do it by hand, run:
#
#   nixos-generate-config --show-hardware-config` + map[bool]string{true: " --no-filesystems", false: ""}[disko] + `
` + args + `
{
  imports = [ (modulesPath + "/installer/scan/not-detected.nix") ];

  boot.initrd.availableKernelModules = [
    "ahci"
    "nvme"
    "sd_mod"
    "usb_storage"
    "virtio_blk"
    "virtio_pci"
    "virtio_scsi"
    "xhci_pci"
  ];
` + fs + `
  warnings = [
    "hardware-configuration.nix is still the placeholder, generate it on the target machine"
  ];
}`
}
