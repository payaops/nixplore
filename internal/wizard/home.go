package wizard

import (
	"slices"

	"nixplore/internal/model"
)

// program is a command-line tool that Home Manager can configure.
type program struct {
	Choice
	setup func(h *model.Unit)
}

func enable(paths ...string) func(*model.Unit) {
	return func(h *model.Unit) { on(h, paths...) }
}

func prog(value, label, group, help string, setup func(*model.Unit)) program {
	return program{Choice{Value: value, Label: label, Group: group, Help: help}, setup}
}

const (
	pFind  = "Find and look around"
	pGit   = "Version control"
	pShell = "Shell"
	pMore  = "More"
)

var programs = []program{
	prog("ripgrep", "ripgrep", pFind, "Searches in files, very fast", enable("programs.ripgrep.enable")),
	prog("fd", "fd", pFind, "A simpler find", enable("programs.fd.enable")),
	prog("fzf", "fzf", pFind, "Fuzzy search for files and history, on Ctrl-T and Ctrl-R", enable("programs.fzf.enable")),
	prog("bat", "bat", pFind, "cat with colors", enable("programs.bat.enable")),
	prog("eza", "eza", pFind, "ls with icons and Git status", func(h *model.Unit) {
		on(h, "programs.eza.enable", "programs.eza.git")
		h.Set("programs.eza.icons", "auto")
	}),
	prog("zoxide", "zoxide", pFind, "cd that remembers where you have been", enable("programs.zoxide.enable")),
	prog("yazi", "Yazi", pFind, "File manager for the terminal", enable("programs.yazi.enable")),
	prog("btop", "btop", pFind, "Shows what your computer is doing", enable("programs.btop.enable")),

	prog("gh", "GitHub CLI", pGit, "Also logs Git in to GitHub", enable("programs.gh.enable")),
	prog("lazygit", "Lazygit", pGit, "Git in the terminal, with menus", enable("programs.lazygit.enable")),
	prog("delta", "delta", pGit, "Readable diffs", enable("programs.delta.enable", "programs.delta.enableGitIntegration")),
	prog("jujutsu", "Jujutsu", pGit, "Git-compatible version control", enable("programs.jujutsu.enable")),

	prog("direnv", "direnv", pShell, "Enters development shells when you change directory", enable("programs.direnv.enable", "programs.direnv.nix-direnv.enable")),
	prog("tmux", "tmux", pShell, "Keeps terminal sessions running", func(h *model.Unit) {
		on(h, "programs.tmux.enable", "programs.tmux.mouse", "programs.tmux.focusEvents")
		h.Set("programs.tmux.terminal", "tmux-256color")
		h.Set("programs.tmux.baseIndex", 1)
		h.Set("programs.tmux.historyLimit", 50000)
	}),
	prog("zellij", "Zellij", pShell, "Like tmux, with hints on the screen", enable("programs.zellij.enable")),
	prog("atuin", "Atuin", pShell, "Searchable shell history", enable("programs.atuin.enable")),
	prog("tealdeer", "tealdeer", pShell, "Short examples for commands, with tldr", func(h *model.Unit) {
		on(h, "programs.tealdeer.enable", "programs.tealdeer.settings.updates.auto_update")
	}),
	prog("jq", "jq", pMore, "Works with JSON", enable("programs.jq.enable")),
	prog("fastfetch", "Fastfetch", pMore, "Shows your system next to its logo", enable("programs.fastfetch.enable")),
	prog("nh", "nh", pMore, "Friendlier commands for rebuilding and cleaning up", enable("programs.nh.enable")),
}

func programChoices() []Choice {
	var out []Choice
	for _, p := range programs {
		out = append(out, p.Choice)
	}
	return out
}

// Applications that need more than a package and therefore a system
// configuration, and those that do not exist for macOS.
var (
	systemApps = []string{"docker", "podman", "virt-manager", "direnv", "nix-ld", "steam", "1password", "flatpak", "tailscale", "neovim", "vscode", "vscodium", "zed", "emacs"}
	linuxApps  = []string{"chromium", "vivaldi", "tor", "vlc", "obs", "easyeffects", "gimp", "krita", "kdenlive", "freecad", "libreoffice", "onlyoffice", "lutris", "heroic", "localsend", "calibre", "retroarch"}
)

func homeApps() []Choice {
	var out []Choice
	for _, a := range applications {
		if slices.Contains(systemApps, a.Value) {
			continue
		}
		c := a.Choice
		if slices.Contains(linuxApps, a.Value) {
			c.ShowIf = unless("platform", "darwin")
		}
		out = append(out, c)
	}
	return out
}

var editors = []Choice{
	{Value: "none", Label: "Do not change it"},
	{Value: "neovim", Label: "Neovim"},
	{Value: "vim", Label: "Vim"},
	{Value: "helix", Label: "Helix", Help: "Modal editing that works without configuration"},
	{Value: "emacs", Label: "Emacs"},
	{Value: "vscode", Label: "Visual Studio Code"},
	{Value: "vscodium", Label: "VSCodium", Help: "Visual Studio Code without telemetry"},
	{Value: "zed", Label: "Zed"},
}

// personal are the questions about a shell and its tools, shared with macOS.
func personal(more ...Cond) []Step {
	return []Step{
		{ID: "terminal", Title: "Shell and editor", ShowIf: more, Fields: []Field{
			{ID: "shell", Label: "Shell", Type: Select, Default: "bash", Choices: shells, Presets: []Preset{{If: when("platform", "darwin"), Value: "zsh"}}},
			{ID: "prompt", Label: "Prompt", Type: Select, Default: "starship", Choices: []Choice{
				{Value: "starship", Label: "Starship", Help: "Shows Git branches, versions and how long a command took"},
				{Value: "none", Label: "Do not change it"},
			}},
			{ID: "terminal", Label: "Terminal", Type: Select, Default: "none", Choices: []Choice{
				{Value: "none", Label: "Do not change it"}, {Value: "alacritty", Label: "Alacritty"}, {Value: "kitty", Label: "kitty"},
				{Value: "ghostty", Label: "Ghostty", ShowIf: unless("platform", "darwin")}, {Value: "wezterm", Label: "WezTerm"}}},
			{ID: "editor", Label: "Editor", Type: Select, Default: "none", Choices: editors},
			{ID: "theme", Label: "Colors", Type: Select, Default: "none", Choices: []Choice{
				{Value: "none", Label: "Do not change them"},
				{Value: "mocha", Label: "Catppuccin Mocha", Help: "Dark"}, {Value: "macchiato", Label: "Catppuccin Macchiato", Help: "Dark"},
				{Value: "frappe", Label: "Catppuccin Frappé", Help: "Dark, softer"}, {Value: "latte", Label: "Catppuccin Latte", Help: "Light"}},
				Help: "The same colors in the terminal, the editor and the tools below."},
		}},
		{ID: "tools", Title: "Tools", ShowIf: more, Fields: []Field{
			{ID: "tools", Label: "Command-line tools", Type: Multi, Default: []string{"ripgrep", "fd", "fzf", "bat", "eza", "zoxide", "direnv"}, Choices: programChoices()},
		}},
	}
}

func init() {
	steps := []Step{
		{ID: "account", Title: "Account", ShowIf: []Cond{newMachine}, Fields: []Field{
			{ID: "platform", Label: "Where do you use it?", Type: Select, Default: "linux", Choices: []Choice{
				{Value: "linux", Label: "Ubuntu, Fedora, Arch or another Linux", Icon: "terminal"},
				{Value: "nixos", Label: "NixOS", Icon: "server"},
				{Value: "darwin", Label: "macOS", Icon: "device-desktop"},
			}},
			func() Field { f := archField; f.ShowIf = unless("platform", "darwin"); return f }(),
			{ID: "user", Label: "User name", Type: Text, Check: "user", Required: true, Placeholder: "sam", Help: "The account you log in with."},
			{ID: "fullname", Label: "Full name", Type: Text, Help: "For Git."},
			{ID: "email", Label: "E-mail", Type: Text, Check: "email", Help: "For Git. It becomes part of your commits, and of this flake."},
		}},
	}
	steps = append(steps, personal()...)
	apps := &steps[len(steps)-1]
	apps.Title = "Tools and applications"
	apps.Fields = append(apps.Fields,
		Field{ID: "apps", Label: "Applications", Type: Multi, Choices: homeApps()},
		Field{ID: "packages", Label: "More packages", Type: Packages, Help: "Anything from nixpkgs."})
	register(&Wizard{
		ID: "home", Title: "Home environment", Icon: "home", Group: existing, Kind: model.Home, Extends: true,
		Summary: "Your shell, editor, Git and tools with Home Manager, on any Linux or macOS.",
		Steps:   steps,
		build:   buildHome,
	})
}

func buildHome(b *build) error {
	if !b.existing {
		b.u = b.add(model.Home, b.Str("user"))
		b.u.Description = "Home of " + b.Str("user")
		if n := b.Str("fullname"); n != "" {
			b.u.Description = "Home of " + n
		}
		switch arch := b.Str("arch"); {
		case b.Str("platform") == "darwin":
			b.u.System = "aarch64-darwin"
		case arch != "" && arch != "x86_64-linux":
			b.u.System = arch
		}
		if b.Str("platform") == "linux" {
			b.u.Set("targets.genericLinux.enable", true).Comment = "Makes programs from Nix fit into other distributions"
		}
	}
	b.home = b.u
	b.personalize()
	for _, a := range applications {
		if !b.Has("apps", a.Value) {
			continue
		}
		if a.unfree {
			b.f.AllowUnfree = true
		}
		switch a.Value {
		case "syncthing", "ollama":
			on(b.u, "services."+a.Value+".enable")
		default:
			b.u.AddPackages(a.pkg)
		}
	}
	b.u.AddPackages(b.List("packages")...)
	if s := b.Str("shell"); s == "zsh" || s == "fish" {
		if b.Str("platform") == "linux" {
			b.res.Next = append(b.res.Next, "To log in with "+s+", run: command -v "+s+" | sudo tee -a /etc/shells && chsh -s \"$(command -v "+s+")\"")
		}
	}
	return nil
}

// personalize sets up the shell, the editor and tools of a home.
func (b *build) personalize() {
	h := b.home
	on(h, "programs.git.enable")
	if n := b.Str("fullname"); n != "" {
		h.Set("programs.git.settings.user.name", n)
	}
	if e := b.Str("email"); e != "" {
		h.Set("programs.git.settings.user.email", e)
	}
	if h.Option("programs.git.settings.init.defaultBranch") == nil {
		h.Set("programs.git.settings.init.defaultBranch", "main")
	}
	on(h, "programs.bash.enable")
	switch b.Str("shell") {
	case "zsh":
		on(h, "programs.zsh.enable", "programs.zsh.autosuggestion.enable", "programs.zsh.syntaxHighlighting.enable")
	case "fish":
		on(h, "programs.fish.enable")
	}
	if b.Str("prompt") == "starship" {
		on(h, "programs.starship.enable")
	}
	switch t := b.Str("terminal"); t {
	case "alacritty":
		on(h, "programs.alacritty.enable")
		h.Set("programs.alacritty.settings.font.normal.family", "JetBrainsMono Nerd Font")
	case "kitty":
		on(h, "programs.kitty.enable")
		h.Set("programs.kitty.font.name", "JetBrainsMono Nerd Font")
	case "ghostty":
		on(h, "programs.ghostty.enable")
		h.Set("programs.ghostty.settings.font-family", "JetBrainsMono Nerd Font")
	case "wezterm":
		on(h, "programs.wezterm.enable")
		h.Set("programs.wezterm.extraConfig", "return {\n  font = wezterm.font(\"JetBrainsMono Nerd Font\"),\n}\n")
	}
	if t := b.Str("terminal"); t != "" && t != "none" || b.Has("tools", "eza") {
		on(h, "fonts.fontconfig.enable")
		h.AddPackages("nerd-fonts.jetbrains-mono")
	}
	switch b.Str("editor") {
	case "neovim":
		on(h, "programs.neovim.enable", "programs.neovim.defaultEditor", "programs.neovim.viAlias", "programs.neovim.vimAlias")
	case "vim":
		on(h, "programs.vim.enable", "programs.vim.defaultEditor")
	case "helix":
		on(h, "programs.helix.enable", "programs.helix.defaultEditor")
	case "emacs":
		on(h, "programs.emacs.enable")
		h.Set("home.sessionVariables.EDITOR", "emacs -nw")
	case "vscode":
		b.f.AllowUnfree = true
		on(h, "programs.vscode.enable")
		h.Set("home.sessionVariables.EDITOR", "code --wait")
	case "vscodium":
		on(h, "programs.vscodium.enable")
		h.Set("home.sessionVariables.EDITOR", "codium --wait")
	case "zed":
		on(h, "programs.zed-editor.enable")
		h.Set("home.sessionVariables.EDITOR", "zeditor --wait")
	}
	if t := b.Str("theme"); t != "" && t != "none" {
		h.AddImport("catppuccin")
		on(h, "catppuccin.enable", "catppuccin.autoEnable")
		h.Set("catppuccin.flavor", t)
	}
	for _, p := range programs {
		if b.Has("tools", p.Value) {
			p.setup(h)
		}
	}
	if h.Enabled("programs.fzf.enable") && h.Enabled("programs.atuin.enable") {
		h.Set("programs.fzf.historyWidget.command", "").Comment = "Atuin answers to Ctrl-R"
	}
}
