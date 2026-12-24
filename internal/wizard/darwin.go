package wizard

import (
	"nixplore/internal/model"
)

// preference is a group of macOS settings.
type preference struct {
	Choice
	set map[string]any
}

const (
	mLook     = "Look"
	mDock     = "Dock"
	mFinder   = "Finder"
	mInput    = "Keyboard and trackpad"
	mSecurity = "Security"
)

func pref(value, label, group string, set map[string]any) preference {
	return preference{Choice{Value: value, Label: label, Group: group}, set}
}

var preferences = []preference{
	pref("dark", "Dark mode", mLook, map[string]any{"NSGlobalDomain.AppleInterfaceStyle": "Dark"}),
	pref("clock24", "24-hour clock in the menu bar", mLook, map[string]any{"menuExtraClock.Show24Hour": true}),
	pref("autohide", "Hide it when it is not used", mDock, map[string]any{"dock.autohide": true}),
	pref("no-recents", "Only applications you have pinned or opened", mDock, map[string]any{"dock.show-recents": false}),
	pref("fixed-spaces", "Keep desktops in their order", mDock, map[string]any{"dock.mru-spaces": false}),
	pref("small-dock", "Smaller icons", mDock, map[string]any{"dock.tilesize": 40}),
	pref("extensions", "Show file extensions", mFinder, map[string]any{"finder.AppleShowAllExtensions": true, "finder.FXEnableExtensionChangeWarning": false}),
	pref("path-bar", "Show the path and status bars", mFinder, map[string]any{"finder.ShowPathbar": true, "finder.ShowStatusBar": true}),
	pref("folders-first", "Folders before files", mFinder, map[string]any{"finder._FXSortFoldersFirst": true}),
	pref("list-view", "List view", mFinder, map[string]any{"finder.FXPreferredViewStyle": "Nlsv"}),
	pref("fast-keys", "Fast key repeat", mInput, map[string]any{"NSGlobalDomain.KeyRepeat": 2, "NSGlobalDomain.InitialKeyRepeat": 15, "NSGlobalDomain.ApplePressAndHoldEnabled": false}),
	pref("caps-control", "Caps Lock as Control", mInput, nil),
	pref("tap-click", "Tap to click", mInput, map[string]any{"trackpad.Clicking": true}),
	pref("three-finger", "Drag with three fingers", mInput, map[string]any{"trackpad.TrackpadThreeFingerDrag": true}),
	pref("touch-id", "Touch ID for sudo", mSecurity, nil),
	pref("firewall", "Turn on the firewall", mSecurity, nil),
	pref("no-guest", "No guest account", mSecurity, map[string]any{"loginwindow.GuestEnabled": false}),
}

func cask(value, label, group string) Choice { return Choice{Value: value, Label: label, Group: group} }

// casks are applications from Homebrew, where Mac applications are newest and
// update themselves.
var casks = []Choice{
	cask("firefox", "Firefox", aWeb), cask("google-chrome", "Google Chrome", aWeb), cask("brave-browser", "Brave", aWeb), cask("arc", "Arc", aWeb),
	cask("signal", "Signal", aTalk), cask("telegram", "Telegram", aTalk), cask("whatsapp", "WhatsApp", aTalk), cask("slack", "Slack", aTalk),
	cask("discord", "Discord", aTalk), cask("zoom", "Zoom", aTalk), cask("microsoft-teams", "Microsoft Teams", aTalk),
	cask("spotify", "Spotify", aMedia), cask("vlc", "VLC", aMedia), cask("iina", "IINA", aMedia),
	cask("figma", "Figma", aCreate),
	cask("microsoft-office", "Microsoft Office", aOffice), cask("libreoffice", "LibreOffice", aOffice), cask("notion", "Notion", aOffice),
	cask("obsidian", "Obsidian", aOffice), cask("anki", "Anki", aOffice), cask("linear", "Linear", aOffice),
	cask("visual-studio-code", "Visual Studio Code", aDev), cask("zed", "Zed", aDev), cask("jetbrains-toolbox", "JetBrains Toolbox", aDev),
	cask("iterm2", "iTerm2", aDev), cask("ghostty", "Ghostty", aDev), cask("docker-desktop", "Docker Desktop", aDev), cask("orbstack", "OrbStack", aDev),
	cask("utm", "UTM", aDev), cask("postman", "Postman", aDev), cask("insomnia", "Insomnia", aDev), cask("tableplus", "TablePlus", aDev),
	cask("steam", "Steam", aGames),
	cask("raycast", "Raycast", aTools), cask("alfred", "Alfred", aTools), cask("rectangle", "Rectangle", aTools), cask("1password", "1Password", aTools),
	cask("bitwarden", "Bitwarden", aTools), cask("keepassxc", "KeePassXC", aTools), cask("tailscale-app", "Tailscale", aTools),
	cask("karabiner-elements", "Karabiner-Elements", aTools), cask("stats", "Stats", aTools), cask("maccy", "Maccy", aTools),
	cask("appcleaner", "AppCleaner", aTools), cask("the-unarchiver", "The Unarchiver", aTools),
}

func preferenceChoices() []Choice {
	var out []Choice
	for _, p := range preferences {
		out = append(out, p.Choice)
	}
	return out
}

func init() {
	steps := []Step{
		{ID: "mac", Title: "Mac", ShowIf: []Cond{newMachine}, Fields: []Field{
			{ID: "host", Label: "Computer name", Type: Text, Check: "host", Required: true, Default: "mac", Help: "`scutil --get LocalHostName` prints the current one. When both are the same, commands find this configuration on their own."},
			{ID: "user", Label: "User name", Type: Text, Check: "user", Required: true, Placeholder: "sam", Help: "The account you log in with. `whoami` prints it."},
			{ID: "fullname", Label: "Full name", Type: Text, Help: "For Git."},
			{ID: "email", Label: "E-mail", Type: Text, Check: "email", Help: "For Git. It becomes part of your commits, and of this flake."},
			{ID: "determinate", Label: "Nix was installed with the Determinate installer", Type: Bool, Default: false, Advanced: true,
				Help: "It manages Nix itself, so nix-darwin has to leave it alone."},
			{ID: "home_manager", Label: "Manage my settings with Home Manager", Type: Bool, Default: true, Advanced: true, Help: "Keeps programs and dotfiles of your account in this flake."},
		}},
		{ID: "macos", Title: "macOS", Fields: []Field{
			{ID: "preferences", Label: "Settings", Type: Multi, Choices: preferenceChoices(),
				Default: []string{"no-recents", "extensions", "path-bar", "folders-first", "touch-id", "firewall"}},
			{ID: "tiling", Label: "Tiling window manager", Type: Select, Default: "none", Choices: []Choice{
				{Value: "none", Label: "None"}, {Value: "aerospace", Label: "AeroSpace", Help: "Like i3, works without changing system protection"},
				{Value: "yabai", Label: "yabai with skhd", Help: "Scriptable, some features need system integrity protection turned off"}}},
		}},
		{ID: "apps", Title: "Applications", Fields: []Field{
			{ID: "casks", Label: "Applications", Type: Multi, Choices: casks, Help: "Installed with Homebrew, which keeps Mac applications up to date."},
			{ID: "packages", Label: "Packages from nixpkgs", Type: Packages, Help: "Command-line tools and anything else from nixpkgs."},
			{ID: "brews", Label: "Homebrew formulae", Type: Lines, Check: "package", Advanced: true, Help: "One per line. Only for what nixpkgs does not have."},
			{ID: "cleanup", Label: "Remove Homebrew packages that are not listed here", Type: Bool, Default: false, Advanced: true, Help: "Also those that you installed by hand."},
		}},
	}
	personalSteps := personal(newMachine, when("home_manager", "true")[0])
	for i := range personalSteps[0].Fields {
		if personalSteps[0].Fields[i].ID == "shell" {
			personalSteps[0].Fields[i].Default, personalSteps[0].Fields[i].Presets = "zsh", nil
		}
		if personalSteps[0].Fields[i].ID == "terminal" {
			f := &personalSteps[0].Fields[i]
			f.Choices = []Choice{f.Choices[0], f.Choices[1], f.Choices[2], f.Choices[4]} // Ghostty is not packaged for macOS
		}
	}
	register(&Wizard{
		ID: "darwin", Title: "Mac", Icon: "devices", Group: existing, Kind: model.Darwin, Extends: true,
		Summary: "macOS settings, applications from Homebrew and nixpkgs, and your home environment with nix-darwin.",
		Steps:   append(steps, personalSteps...),
		build:   buildDarwin,
	})
}

func buildDarwin(b *build) error {
	if !b.existing {
		b.u = b.add(model.Darwin, b.Str("host"))
		b.u.Description = "Mac of " + b.Str("user")
		if n := b.Str("fullname"); n != "" {
			b.u.Description = "Mac of " + n
		}
		b.u.Set("networking.hostName", b.Str("host"))
		b.u.Set("system.primaryUser", b.Str("user"))
		b.u.Set(userPath(b.Str("user"), "home"), "/Users/"+b.Str("user"))
		if b.Bool("determinate") {
			b.u.Set("nix.enable", false).Comment = "Determinate Nix manages itself"
		} else {
			on(b.u, "nix.optimise.automatic")
			b.u.Set("nix.gc.automatic", true).Comment = "Delete old generations and unused packages every week"
			b.u.Set("nix.gc.options", "--delete-older-than 30d")
		}
		if b.Bool("home_manager") {
			b.home = b.add(model.Home, b.Str("user"))
			b.home.System = "aarch64-darwin"
			b.u.Homes = append(b.u.Homes, b.home.Name)
			b.personalize()
		}
		switch b.Str("shell") {
		case "fish":
			on(b.u, "programs.fish.enable")
			b.res.Next = append(b.res.Next, "To log in with fish, run: chsh -s /run/current-system/sw/bin/fish")
			extend(b.u, "environment.shells", pkgList("fish")...)
		}
	}
	u := b.u
	for _, p := range preferences {
		if !b.Has("preferences", p.Value) {
			continue
		}
		for path, v := range p.set {
			u.Set("system.defaults."+path, v)
		}
		switch p.Value {
		case "caps-control":
			on(u, "system.keyboard.enableKeyMapping", "system.keyboard.remapCapsLockToControl")
		case "touch-id":
			on(u, "security.pam.services.sudo_local.touchIdAuth")
		case "firewall":
			on(u, "networking.applicationFirewall.enable")
		}
	}
	switch b.Str("tiling") {
	case "aerospace":
		on(u, "services.aerospace.enable")
		u.Set("services.aerospace.settings", map[string]any{
			"gaps": map[string]any{"inner": map[string]any{"horizontal": 8, "vertical": 8}, "outer": map[string]any{"left": 8, "right": 8, "top": 8, "bottom": 8}},
			"mode": map[string]any{"main": map[string]any{"binding": aerospaceKeys()}},
		})
		b.res.Next = append(b.res.Next, "Allow AeroSpace to control your computer in System Settings, Privacy & Security, Accessibility.")
	case "yabai":
		on(u, "services.yabai.enable", "services.skhd.enable")
		u.Set("services.yabai.config", map[string]any{"layout": "bsp", "window_gap": 8, "top_padding": 8, "bottom_padding": 8, "left_padding": 8, "right_padding": 8})
		u.Set("services.skhd.skhdConfig", "alt - h : yabai -m window --focus west\nalt - j : yabai -m window --focus south\nalt - k : yabai -m window --focus north\nalt - l : yabai -m window --focus east\n"+
			"shift + alt - h : yabai -m window --swap west\nshift + alt - j : yabai -m window --swap south\nshift + alt - k : yabai -m window --swap north\nshift + alt - l : yabai -m window --swap east\n"+
			"alt - f : yabai -m window --toggle zoom-fullscreen\n")
		b.res.Next = append(b.res.Next, "Allow yabai and skhd to control your computer in System Settings, Privacy & Security, Accessibility.")
	}
	if apps, brews := b.List("casks"), b.List("brews"); len(apps)+len(brews) > 0 {
		user := b.Str("user")
		if o := u.Option("system.primaryUser"); user == "" && o != nil {
			user = unquote(o.Value)
		}
		u.AddImport("nix-homebrew")
		on(u, "nix-homebrew.enable", "nix-homebrew.autoMigrate", "homebrew.enable")
		u.Set("nix-homebrew.user", user)
		extend(u, "homebrew.casks", apps...)
		if len(brews) > 0 {
			extend(u, "homebrew.brews", brews...)
		}
		if b.Bool("cleanup") {
			u.Set("homebrew.onActivation.cleanup", "zap")
		}
	}
	u.AddPackages(b.List("packages")...)
	return nil
}

func aerospaceKeys() map[string]any {
	keys := map[string]any{
		"alt-slash": "layout tiles horizontal vertical", "alt-comma": "layout accordion horizontal vertical", "alt-f": "fullscreen", "alt-shift-space": "layout floating tiling",
		"alt-minus": "resize smart -50", "alt-equal": "resize smart +50", "alt-tab": "workspace-back-and-forth",
	}
	for key, side := range map[string]string{"h": "left", "j": "down", "k": "up", "l": "right"} {
		keys["alt-"+key], keys["alt-shift-"+key] = "focus "+side, "move "+side
	}
	for _, n := range "123456789" {
		keys["alt-"+string(n)], keys["alt-shift-"+string(n)] = "workspace "+string(n), "move-node-to-workspace "+string(n)
	}
	return keys
}
