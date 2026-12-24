package wizard

import (
	"slices"

	"nixplore/internal/model"
)

type desktop struct {
	Choice
	tiling  bool // needs a bar, a launcher and so on
	wayland bool
	enable  func(b *build)
}

func options(paths ...string) func(*build) {
	return func(b *build) { on(b.u, paths...) }
}

// x11 desktops use LightDM, which NixOS picks on its own.
func x11(paths ...string) func(*build) {
	return func(b *build) { on(b.u, append([]string{"services.xserver.enable"}, paths...)...) }
}

const (
	full   = "Complete desktops"
	tiling = "Tiling window managers"
)

var desktops = []desktop{
	{Choice: Choice{Value: "gnome", Label: "GNOME", Group: full, Help: "Clean and focused, works well with touchpads"}, wayland: true,
		enable: func(b *build) {
			on(b.u, "services.desktopManager.gnome.enable", "services.displayManager.gdm.enable")
			b.u.Set("environment.gnome.excludePackages", pkgList("epiphany", "gnome-tour", "yelp")).Comment = "Applications that come with GNOME but are not needed here"
			b.u.AddPackages("gnome-tweaks", "gnomeExtensions.appindicator", "gnomeExtensions.dash-to-dock")
		}},
	{Choice: Choice{Value: "plasma", Label: "KDE Plasma", Group: full, Help: "Familiar layout, everything can be adjusted"}, wayland: true,
		enable: options("services.desktopManager.plasma6.enable", "services.displayManager.sddm.enable", "services.displayManager.sddm.wayland.enable")},
	{Choice: Choice{Value: "cosmic", Label: "COSMIC", Group: full, Help: "New, fast, with optional tiling"}, wayland: true,
		enable: options("services.desktopManager.cosmic.enable", "services.displayManager.cosmic-greeter.enable")},
	{Choice: Choice{Value: "cinnamon", Label: "Cinnamon", Group: full, Help: "Traditional, from Linux Mint"},
		enable: func(b *build) {
			if b.since("27.05") {
				on(b.u, "services.xserver.enable", "services.desktopManager.cinnamon.enable")
			} else {
				on(b.u, "services.xserver.enable", "services.xserver.desktopManager.cinnamon.enable")
			}
		}},
	{Choice: Choice{Value: "xfce", Label: "Xfce", Group: full, Help: "Light, good for older computers"}, enable: x11("services.xserver.desktopManager.xfce.enable")},
	{Choice: Choice{Value: "budgie", Label: "Budgie", Group: full, Help: "Simple and elegant"}, enable: x11("services.desktopManager.budgie.enable")},
	{Choice: Choice{Value: "mate", Label: "MATE", Group: full, Help: "The classic GNOME 2 experience"}, enable: x11("services.xserver.desktopManager.mate.enable")},
	{Choice: Choice{Value: "lxqt", Label: "LXQt", Group: full, Help: "Very light, based on Qt"}, enable: x11("services.xserver.desktopManager.lxqt.enable")},
	{Choice: Choice{Value: "pantheon", Label: "Pantheon", Group: full, Help: "Polished, from elementary OS"}, enable: x11("services.desktopManager.pantheon.enable")},

	{Choice: Choice{Value: "hyprland", Label: "Hyprland", Group: tiling, Help: "Dynamic tiling with animations"}, tiling: true, wayland: true,
		enable: options("programs.hyprland.enable", "programs.hyprland.withUWSM")},
	{Choice: Choice{Value: "niri", Label: "niri", Group: tiling, Help: "Windows on an endless, scrolling strip"}, tiling: true, wayland: true,
		enable: options("programs.niri.enable")},
	{Choice: Choice{Value: "sway", Label: "Sway", Group: tiling, Help: "i3 for Wayland, stable and simple"}, tiling: true, wayland: true,
		enable: func(b *build) {
			on(b.u, "programs.sway.enable", "programs.sway.wrapperFeatures.gtk")
			b.u.Set("programs.sway.extraPackages", []any{})
		}},
	{Choice: Choice{Value: "i3", Label: "i3", Group: tiling, Help: "The popular tiling window manager for X11"}, tiling: true, enable: x11("services.xserver.windowManager.i3.enable")},
	{Choice: Choice{Value: "awesome", Label: "awesome", Group: tiling, Help: "Configured in Lua, for X11"}, enable: x11("services.xserver.windowManager.awesome.enable")},
	{Choice: Choice{Value: "bspwm", Label: "bspwm", Group: tiling, Help: "Scriptable, for X11. Bring your own configuration"}, enable: x11("services.xserver.windowManager.bspwm.enable")},
	{Choice: Choice{Value: "qtile", Label: "Qtile", Group: tiling, Help: "Configured in Python, for X11"}, enable: x11("services.xserver.windowManager.qtile.enable")},
	{Choice: Choice{Value: "xmonad", Label: "xmonad", Group: tiling, Help: "Configured in Haskell, for X11"},
		enable: x11("services.xserver.windowManager.xmonad.enable", "services.xserver.windowManager.xmonad.enableContribAndExtras")},
}

func desktopChoices() []Choice {
	var out []Choice
	for _, d := range desktops {
		out = append(out, d.Choice)
	}
	return out
}

func tilingNames() []string {
	var out []string
	for _, d := range desktops {
		if d.tiling {
			out = append(out, d.Value)
		}
	}
	return out
}

// application is something the desktop and home wizards can install.
type application struct {
	Choice
	pkg    string
	unfree bool
	setup  func(b *build) // NixOS settings that go beyond installing it
}

func app(value, label, group, pkg string) application {
	return application{Choice: Choice{Value: value, Label: label, Group: group}, pkg: pkg}
}

func (a application) nonfree() application { a.unfree = true; return a }

func (a application) with(f func(*build)) application { a.setup = f; return a }

func (a application) help(s string) application { a.Help = s; return a }

const (
	aWeb    = "Browsers"
	aTalk   = "Chat & mail"
	aMedia  = "Music & video"
	aCreate = "Create"
	aOffice = "Office & notes"
	aDev    = "Development"
	aGames  = "Games"
	aTools  = "Tools"
)

var applications = []application{
	app("firefox", "Firefox", aWeb, "firefox").with(options("programs.firefox.enable")),
	app("chrome", "Google Chrome", aWeb, "google-chrome").nonfree(),
	app("chromium", "Chromium", aWeb, "chromium"),
	app("brave", "Brave", aWeb, "brave"),
	app("vivaldi", "Vivaldi", aWeb, "vivaldi").nonfree(),
	app("librewolf", "LibreWolf", aWeb, "librewolf"),
	app("tor", "Tor Browser", aWeb, "tor-browser"),

	app("thunderbird", "Thunderbird", aTalk, "thunderbird").with(options("programs.thunderbird.enable")),
	app("discord", "Discord", aTalk, "discord").nonfree(),
	app("signal", "Signal", aTalk, "signal-desktop"),
	app("telegram", "Telegram", aTalk, "telegram-desktop"),
	app("element", "Element", aTalk, "element-desktop"),
	app("slack", "Slack", aTalk, "slack").nonfree(),
	app("zoom", "Zoom", aTalk, "zoom-us").nonfree(),

	app("spotify", "Spotify", aMedia, "spotify").nonfree(),
	app("vlc", "VLC", aMedia, "vlc"),
	app("mpv", "mpv", aMedia, "mpv"),
	app("obs", "OBS Studio", aMedia, "obs-studio").with(options("programs.obs-studio.enable")),
	app("easyeffects", "Easy Effects", aMedia, "easyeffects"),

	app("gimp", "GIMP", aCreate, "gimp"),
	app("inkscape", "Inkscape", aCreate, "inkscape"),
	app("krita", "Krita", aCreate, "krita"),
	app("blender", "Blender", aCreate, "blender"),
	app("kdenlive", "Kdenlive", aCreate, "kdePackages.kdenlive"),
	app("audacity", "Audacity", aCreate, "audacity"),
	app("freecad", "FreeCAD", aCreate, "freecad"),

	app("libreoffice", "LibreOffice", aOffice, "libreoffice"),
	app("onlyoffice", "ONLYOFFICE", aOffice, "onlyoffice-desktopeditors"),
	app("obsidian", "Obsidian", aOffice, "obsidian").nonfree(),
	app("anki", "Anki", aOffice, "anki"),
	app("calibre", "calibre", aOffice, "calibre"),

	app("vscode", "Visual Studio Code", aDev, "vscode").nonfree(),
	app("vscodium", "VSCodium", aDev, "vscodium"),
	app("zed", "Zed", aDev, "zed-editor"),
	app("neovim", "Neovim", aDev, "neovim"),
	app("emacs", "Emacs", aDev, "emacs"),
	app("idea", "IntelliJ IDEA", aDev, "intellij-idea").nonfree(),
	app("docker", "Docker", aDev, "docker").help("Containers. Members of the docker group are effectively administrators.").with(func(b *build) {
		on(b.u, "virtualisation.docker.enable")
		b.groups("docker")
	}),
	app("podman", "Podman", aDev, "podman").help("Containers without a daemon, also answers to docker").with(func(b *build) {
		on(b.u, "virtualisation.podman.enable")
		if !b.u.Enabled("virtualisation.docker.enable") {
			on(b.u, "virtualisation.podman.dockerCompat")
		}
		b.u.Set("virtualisation.podman.defaultNetwork.settings.dns_enabled", true)
		b.u.AddPackages("podman-compose")
	}),
	app("virt-manager", "Virtual machines", aDev, "virt-manager").help("virt-manager with KVM").with(func(b *build) {
		on(b.u, "virtualisation.libvirtd.enable", "programs.virt-manager.enable")
		b.groups("libvirtd")
	}),
	app("direnv", "direnv", aDev, "direnv").help("Enters development shells when you change directory").with(options("programs.direnv.enable")),
	app("nix-ld", "Prebuilt programs", aDev, "").help("Lets downloaded binaries run on NixOS with nix-ld").with(options("programs.nix-ld.enable")),

	app("steam", "Steam", aGames, "steam").nonfree().help("With GameMode, Gamescope and controller support").with(func(b *build) {
		on(b.u, "programs.steam.enable", "programs.steam.remotePlay.openFirewall", "programs.steam.gamescopeSession.enable", "programs.gamemode.enable", "hardware.steam-hardware.enable")
	}),
	app("lutris", "Lutris", aGames, "lutris"),
	app("heroic", "Heroic Games Launcher", aGames, "heroic").help("Epic, GOG and Amazon"),
	app("prismlauncher", "Prism Launcher", aGames, "prismlauncher").help("Minecraft"),
	app("retroarch", "RetroArch", aGames, "retroarch"),

	app("keepassxc", "KeePassXC", aTools, "keepassxc"),
	app("bitwarden", "Bitwarden", aTools, "bitwarden-desktop"),
	app("1password", "1Password", aTools, "_1password-gui").nonfree().with(func(b *build) {
		on(b.u, "programs._1password.enable", "programs._1password-gui.enable")
		if user := b.Str("user"); user != "" {
			b.u.Set("programs._1password-gui.polkitPolicyOwners", []string{user})
		}
	}),
	app("localsend", "LocalSend", aTools, "localsend").help("Share files with nearby devices").with(options("programs.localsend.enable")),
	app("flatpak", "Flatpak", aTools, "flatpak").help("Applications from Flathub").with(options("services.flatpak.enable")),
	app("tailscale", "Tailscale", aTools, "tailscale").help("Private network between your devices").with(options("services.tailscale.enable")),
	app("syncthing", "Syncthing", aTools, "syncthing").help("Keeps folders in sync between devices").with(func(b *build) {
		on(b.u, "services.syncthing.enable", "services.syncthing.openDefaultPorts")
		if user := b.Str("user"); user != "" {
			b.u.Set("services.syncthing.user", user)
			b.u.Set("services.syncthing.group", "users")
			b.u.Set("services.syncthing.dataDir", "/home/"+user)
		}
	}),
	app("ollama", "Ollama", aTools, "ollama").help("Runs language models on your computer").with(options("services.ollama.enable")),
}

func appChoices() []Choice {
	var out []Choice
	for _, a := range applications {
		out = append(out, a.Choice)
	}
	return out
}

// install adds the chosen applications to the system.
func (b *build) install(ids []string) {
	for _, a := range applications {
		if !slices.Contains(ids, a.Value) {
			continue
		}
		if a.unfree {
			b.f.AllowUnfree = true
		}
		if a.setup != nil {
			a.setup(b)
		} else {
			b.u.AddPackages(a.pkg)
		}
	}
}

func init() {
	tile := tilingNames()
	register(&Wizard{
		ID: "desktop", Title: "Desktop or laptop", Icon: "device-desktop", Group: whole, Kind: model.NixOS, Extends: true,
		Summary: "NixOS with GNOME, Plasma, Hyprland or another desktop, your applications and drivers.",
		Steps: []Step{
			{ID: "desktop", Title: "Desktop", Fields: []Field{
				{ID: "desktop", Label: "Which desktop do you want?", Type: Select, Default: "gnome", Choices: desktopChoices()},
				{ID: "style", Label: "Configuration", Type: Select, Default: "classic", ShowIf: when("desktop", tile...),
					Help: "Window managers come without panels or menus. nixplore can set them up through Home Manager.", Choices: []Choice{
						{Value: "classic", Label: "Waybar, Fuzzel and Mako", Help: "Small, separate tools that are easy to replace", ShowIf: when("desktop", "hyprland", "niri", "sway")},
						{Value: "noctalia", Label: "Noctalia", Help: "One shell with bar, launcher, notifications, lock screen and settings", ShowIf: when("desktop", "hyprland", "niri", "sway")},
						{Value: "i3status", Label: "i3status and Rofi", Help: "The usual companions of i3", ShowIf: when("desktop", "i3")},
						{Value: "none", Label: "Only the window manager", Help: "I bring my own configuration"},
					}},
				{ID: "terminal", Label: "Terminal", Type: Select, Default: "alacritty", ShowIf: also(when("desktop", tile...), unless("style", "none")...), Choices: []Choice{
					{Value: "alacritty", Label: "Alacritty"}, {Value: "kitty", Label: "kitty"}, {Value: "ghostty", Label: "Ghostty"},
					{Value: "foot", Label: "foot", ShowIf: unless("desktop", "i3")}, {Value: "wezterm", Label: "WezTerm"}}},
			}},
			{ID: "computer", Title: "Computer", ShowIf: []Cond{newMachine}, Fields: []Field{
				hostField("nixos"),
				{ID: "laptop", Label: "This is a laptop", Type: Bool, Default: false, Help: "Adds battery and power management."},
				{ID: "hardware", Label: "Model", Type: Hardware, Placeholder: "Search for a model, such as framework 13",
					Help: "Optional. Applies tuned settings from nixos-hardware."},
				{ID: "gpu", Label: "Graphics", Type: Select, Default: "auto", Choices: []Choice{
					{Value: "auto", Label: "Intel or AMD", Help: "Works with the drivers that come with Linux"},
					{Value: "nvidia", Label: "NVIDIA", Help: "GTX 16xx, RTX and newer"},
					{Value: "nvidia-old", Label: "NVIDIA, older", Help: "GTX 9xx and 10xx"},
				}},
				archField,
			}},
			userStep(false),
			regionStep(),
			{ID: "apps", Title: "Applications", Fields: []Field{
				{ID: "apps", Label: "Applications", Type: Multi, Default: []string{"firefox"}, Choices: appChoices()},
				{ID: "packages", Label: "More packages", Type: Packages, Help: "Anything from nixpkgs."},
				{ID: "features", Label: "Hardware support", Type: Multi, Default: []string{"bluetooth", "printing", "firmware"}, Choices: []Choice{
					{Value: "bluetooth", Label: "Bluetooth"},
					{Value: "printing", Label: "Printing", Help: "Finds network printers on its own"},
					{Value: "scanning", Label: "Scanning"},
					{Value: "firmware", Label: "Firmware updates", Help: "Through the Linux Vendor Firmware Service"},
					{Value: "fingerprint", Label: "Fingerprint reader"},
					{Value: "ssh", Label: "Remote login with SSH"},
				}},
				{ID: "autologin", Label: "Log in without asking for the password", Type: Bool, Default: false, Advanced: true, ShowIf: []Cond{newMachine}},
				{ID: "home_manager", Label: "Manage my settings with Home Manager", Type: Bool, Default: true, Advanced: true, ShowIf: []Cond{newMachine},
					Help: "Keeps programs and dotfiles of your account in this flake."},
			}},
			diskStep(false),
		},
		build: buildDesktop,
	})
}

func buildDesktop(b *build) error {
	u := b.machine()
	var d desktop
	for _, x := range desktops {
		if x.Value == b.Str("desktop") {
			d = x
		}
	}
	if !b.existing {
		u.Description = d.Label + " desktop"
		on(u, "networking.networkmanager.enable")
		b.groups("networkmanager", "video")
		b.maintenance()
	}
	d.enable(b)
	b.graphics()
	b.sound()
	b.fonts()

	if b.Bool("laptop") {
		if d.tiling || !d.wayland {
			on(u, "services.power-profiles-daemon.enable", "services.upower.enable")
		}
		on(u, "services.libinput.enable")
	}
	if h := b.Str("hardware"); h != "" {
		u.AddImport("nixos-hardware#" + h)
	}
	features := []struct {
		id     string
		enable func()
	}{
		{"bluetooth", func() {
			on(u, "hardware.bluetooth.enable")
			if d.tiling || b.Str("desktop") == "xfce" {
				on(u, "services.blueman.enable")
			}
		}},
		{"printing", func() { on(u, "services.printing.enable", "services.avahi.enable", "services.avahi.nssmdns4") }},
		{"scanning", func() { on(u, "hardware.sane.enable"); b.groups("scanner", "lp") }},
		{"firmware", func() { on(u, "services.fwupd.enable") }},
		{"fingerprint", func() { on(u, "services.fprintd.enable") }},
		{"ssh", b.sshd},
	}
	for _, f := range features {
		if b.Has("features", f.id) {
			f.enable()
		}
	}
	b.install(b.List("apps"))
	u.AddPackages(b.List("packages")...)

	if b.Bool("home_manager") && b.Str("user") != "" {
		b.home = b.add(model.Home, b.Str("user"))
		u.Homes = append(u.Homes, b.home.Name)
		b.homeBasics()
	}
	b.login(d)
	if d.tiling && b.Str("style") != "none" {
		if b.home == nil {
			b.useHome()
		}
		if b.home != nil {
			b.tiling(d)
		} else {
			b.res.Next = append(b.res.Next, "Add a Home Manager configuration to set up "+d.Label+" for your account.")
		}
	}
	return nil
}

// useHome finds the home configuration of an existing system.
func (b *build) useHome() {
	for _, h := range b.u.Homes {
		if home := b.f.Unit(model.Home, h); home != nil {
			b.home = home
			return
		}
	}
}

func (b *build) graphics() {
	on(b.u, "hardware.graphics.enable")
	if b.Has("apps", "steam") {
		on(b.u, "hardware.graphics.enable32Bit")
	}
	switch b.Str("gpu") {
	case "nvidia":
		b.f.AllowUnfree = true
		b.u.Set("services.xserver.videoDrivers", []string{"nvidia"})
		on(b.u, "hardware.nvidia.modesetting.enable", "hardware.nvidia.powerManagement.enable")
		b.u.Set("hardware.nvidia.open", true).Comment = "The open kernel modules are recommended from the GTX 16xx on"
	case "nvidia-old":
		b.f.AllowUnfree = true
		b.u.Set("services.xserver.videoDrivers", []string{"nvidia"})
		on(b.u, "hardware.nvidia.modesetting.enable")
		b.u.Set("hardware.nvidia.open", false)
		b.u.Set("hardware.nvidia.branch", "legacy_580").Comment = "The last driver branch for the GTX 9xx and 10xx"
	}
}

func (b *build) sound() {
	on(b.u, "services.pipewire.enable", "services.pipewire.pulse.enable", "services.pipewire.alsa.enable", "security.rtkit.enable")
}

func (b *build) fonts() {
	on(b.u, "fonts.enableDefaultPackages")
	extend(b.u, "fonts.packages", pkgList("noto-fonts", "noto-fonts-cjk-sans", "noto-fonts-color-emoji", "nerd-fonts.jetbrains-mono")...)
}

// session is the name display managers know a desktop by.
var session = map[string]string{"hyprland": "hyprland-uwsm", "niri": "niri", "sway": "sway"}

// login sets up the login screen and automatic login.
func (b *build) login(d desktop) {
	u := b.u
	if s := session[d.Value]; s != "" && !u.Enabled("services.displayManager.gdm.enable") && !u.Enabled("services.displayManager.sddm.enable") {
		command := map[string]string{"hyprland": "uwsm start hyprland-uwsm.desktop", "niri": "niri-session", "sway": "sway"}[d.Value]
		on(u, "services.greetd.enable", "services.greetd.useTextGreeter")
		u.Set("services.greetd.settings.default_session.command", raw(
			`"${lib.getExe pkgs.tuigreet} --time --remember --remember-session --asterisks --cmd '`+command+`'"`))
		if b.Bool("autologin") {
			u.Set("services.greetd.settings.initial_session", map[string]any{"command": command, "user": b.Str("user")})
		}
		return
	}
	if b.Bool("autologin") {
		on(u, "services.displayManager.autoLogin.enable")
		u.Set("services.displayManager.autoLogin.user", b.Str("user"))
	}
}

// homeBasics is the starting point of a new home configuration.
func (b *build) homeBasics() {
	h := b.home
	on(h, "programs.git.enable", "programs.bash.enable")
	if n := b.Str("fullname"); n != "" {
		h.Set("programs.git.settings.user.name", n)
	}
	switch b.Str("shell") {
	case "zsh":
		on(h, "programs.zsh.enable")
	case "fish":
		on(h, "programs.fish.enable")
	}
	if b.Str("desktop") == "gnome" {
		h.Set("dconf.settings", map[string]any{
			"org/gnome/desktop/interface": map[string]any{"color-scheme": "prefer-dark"},
			"org/gnome/shell": map[string]any{"enabled-extensions": []string{
				"appindicatorsupport@rgcjonas.gmail.com", "dash-to-dock@micxgx.gmail.com"}},
		})
	}
}
