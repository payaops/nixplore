package catalog

import (
	"regexp"
	"strings"
)

// Category groups packages for browsing.
type Category struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	Icon  string `json:"-"`
	Count int    `json:"count"`
}

// PackageCategories in display order.
var PackageCategories = []Category{
	{ID: "browsers", Title: "Web browsers", Icon: "globe"},
	{ID: "editors", Title: "Editors & IDEs", Icon: "pencil"},
	{ID: "terminals", Title: "Terminals & shells", Icon: "terminal"},
	{ID: "development", Title: "Development tools", Icon: "tools"},
	{ID: "languages", Title: "Languages & compilers", Icon: "code"},
	{ID: "databases", Title: "Databases", Icon: "database"},
	{ID: "servers", Title: "Servers & networking", Icon: "server"},
	{ID: "cloud", Title: "Containers & cloud", Icon: "container"},
	{ID: "security", Title: "Security & privacy", Icon: "shield"},
	{ID: "system", Title: "System & hardware", Icon: "cpu"},
	{ID: "files", Title: "Files, backup & sync", Icon: "file-directory"},
	{ID: "multimedia", Title: "Audio & video", Icon: "play"},
	{ID: "graphics", Title: "Graphics & photo", Icon: "image"},
	{ID: "office", Title: "Office & documents", Icon: "file"},
	{ID: "communication", Title: "Chat & mail", Icon: "comment-discussion"},
	{ID: "games", Title: "Games & emulators", Icon: "rocket"},
	{ID: "desktop", Title: "Desktops & window managers", Icon: "browser"},
	{ID: "themes", Title: "Fonts & themes", Icon: "paintbrush"},
	{ID: "ai", Title: "AI & machine learning", Icon: "sparkle"},
	{ID: "science", Title: "Science & maths", Icon: "beaker"},
	{ID: "plugins", Title: "Plugins & extensions", Icon: "plug"},
	{ID: "libraries", Title: "Libraries", Icon: "package"},
	{ID: "other", Title: "Everything else", Icon: "three-bars"},
}

// popular lists packages people look for by category. They rank first, and the
// list settles the category of packages whose description is ambiguous.
var popular = map[string]string{
	"browsers":      "firefox chromium google-chrome brave vivaldi librewolf ungoogled-chromium microsoft-edge tor-browser qutebrowser epiphany floorp-bin ladybird falkon mullvad-browser",
	"editors":       "neovim vim emacs vscode vscodium zed-editor helix sublime4 kakoune micro nano jetbrains.idea jetbrains.pycharm jetbrains.webstorm jetbrains.goland jetbrains.clion jetbrains.rust-rover android-studio kdePackages.kate gedit lapce code-cursor obsidian",
	"terminals":     "alacritty kitty ghostty wezterm foot konsole gnome-terminal ptyxis tmux zellij zsh fish bash nushell starship oh-my-posh atuin fzf zoxide eza bat screen tilix rio",
	"development":   "git gh lazygit gitui delta jujutsu direnv nix-direnv just gnumake cmake meson ninja gdb lldb valgrind strace jq yq-go ripgrep fd hyperfine tokei shellcheck shfmt nixfmt nil nixd statix deadnix pre-commit postman insomnia bruno act glab httpie curl wget tree-sitter claude-code codex devenv cachix",
	"languages":     "go rustc cargo python3 nodejs ruby php jdk openjdk zig gcc clang ghc ocaml elixir erlang dotnet-sdk kotlin scala swift lua julia R deno bun typescript perl nim crystal dart flutter rustup uv pnpm yarn poetry",
	"databases":     "postgresql mariadb mysql84 sqlite redis valkey mongodb clickhouse influxdb2 dbeaver-bin pgadmin4 beekeeper-studio duckdb cassandra neo4j surrealdb meilisearch elasticsearch opensearch pgcli litecli",
	"servers":       "nginx caddy traefik haproxy apacheHttpd openssh tailscale wireguard-tools nmap wireshark mtr iperf3 dig bind dnsmasq unbound headscale cloudflared netbird ngrok rclone socat tcpdump grafana prometheus loki",
	"cloud":         "docker podman docker-compose podman-compose kubectl kubernetes-helm k9s k3s minikube kind terraform opentofu ansible pulumi awscli2 azure-cli google-cloud-sdk qemu virt-manager vagrant packer distrobox incus lazydocker dive nomad flyctl",
	"security":      "keepassxc bitwarden-desktop _1password-gui _1password-cli pass gnupg age sops yubikey-manager hashcat john metasploit burpsuite aircrack-ng clamav fail2ban lynis vault openssl veracrypt cryptsetup proton-pass ente-auth",
	"system":        "htop btop fastfetch neofetch lm_sensors pciutils usbutils smartmontools gparted powertop tlp lshw dmidecode nvtopPackages.full iotop lsof parted ncdu duf dust procs bottom killall file which psmisc pavucontrol brightnessctl",
	"files":         "restic borgbackup syncthing rsync nautilus kdePackages.dolphin thunar nemo ranger yazi nnn lf unzip zip p7zip unrar zstd localsend nextcloud-client dropbox filezilla timeshift pcmanfm vorta kopia",
	"multimedia":    "vlc mpv spotify obs-studio ffmpeg audacity kdePackages.kdenlive handbrake yt-dlp plex jellyfin-media-player strawberry rhythmbox ardour reaper davinci-resolve easyeffects playerctl shotcut tenacity cmus ncspot stremio lmms carla",
	"graphics":      "gimp inkscape blender krita darktable rawtherapee digikam imagemagick feh imv figma-linux freecad openscad kicad flameshot grim slurp swappy eog drawio pinta shotwell godot",
	"office":        "libreoffice onlyoffice-desktopeditors evince kdePackages.okular zathura pandoc typst texliveFull calibre xournalpp logseq joplin-desktop zotero anki simple-scan sioyek foliate hledger gnucash",
	"communication": "discord vesktop slack signal-desktop telegram-desktop element-desktop thunderbird zoom-us teams-for-linux whatsapp-for-linux weechat irssi mattermost-desktop fractal evolution geary neomutt mumble teamspeak6-client zulip halloy",
	"games":         "steam lutris heroic prismlauncher bottles mangohud gamemode gamescope protonup-qt protonplus wine winetricks retroarch dolphin-emu pcsx2 rpcs3 ppsspp ryubing cemu minetest luanti superTuxKart zeroad openttd wesnoth osu-lazer-bin r2modman",
	"desktop":       "hyprland niri sway waybar rofi wofi fuzzel dunst mako swaylock hyprlock hypridle hyprpaper swww eww swaynotificationcenter i3 bspwm picom polybar wl-clipboard cliphist nwg-look gnome-tweaks dconf-editor wlogout walker quickshell",
	"themes":        "nerd-fonts.jetbrains-mono nerd-fonts.fira-code nerd-fonts.hack jetbrains-mono fira-code inter noto-fonts noto-fonts-cjk-sans noto-fonts-color-emoji font-awesome roboto papirus-icon-theme adwaita-icon-theme catppuccin-gtk bibata-cursors dracula-theme gruvbox-gtk-theme nordic tela-icon-theme corefonts liberation_ttf",
	"ai":            "ollama llama-cpp whisper-cpp open-webui lmstudio python3Packages.torch python3Packages.transformers aider-chat opencode gemini-cli vllm",
	"plugins": "vimPlugins.telescope-nvim vimPlugins.nvim-treesitter vimPlugins.nvim-lspconfig vimPlugins.lazy-nvim vimPlugins.nvim-cmp vimPlugins.catppuccin-nvim " +
		"vimPlugins.lualine-nvim vimPlugins.gitsigns-nvim vimPlugins.which-key-nvim vimPlugins.oil-nvim vimPlugins.vim-fugitive vimPlugins.nvim-tree-lua vimPlugins.tokyonight-nvim " +
		"vscode-extensions.jnoortheen.nix-ide vscode-extensions.ms-python.python vscode-extensions.rust-lang.rust-analyzer vscode-extensions.golang.go vscode-extensions.esbenp.prettier-vscode " +
		"vscode-extensions.eamodio.gitlens vscode-extensions.vscodevim.vim gnomeExtensions.dash-to-dock gnomeExtensions.appindicator gnomeExtensions.blur-my-shell tmuxPlugins.resurrect tmuxPlugins.catppuccin " +
		"python3Packages.requests python3Packages.numpy python3Packages.pandas python3Packages.flask python3Packages.django python3Packages.fastapi",
	"science": "octave scilab maxima geogebra sage gnuplot qgis stellarium paraview rstudio jupyter root wxmaxima",
}

var popularCategory = func() map[string]string {
	m := map[string]string{}
	for cat, names := range popular {
		for _, n := range strings.Fields(names) {
			m[n] = cat
		}
	}
	return m
}()

// commonOptions are the settings nearly every configuration has. They rank
// before thousands of similarly named options of single services.
var commonOptions = func() map[string]bool {
	m := map[string]bool{}
	for _, p := range strings.Fields(`
networking.hostName networking.firewall.enable networking.firewall.allowedTCPPorts networking.firewall.allowedUDPPorts networking.networkmanager.enable
networking.domain networking.useDHCP networking.nameservers networking.interfaces time.timeZone i18n.defaultLocale console.keyMap services.xserver.xkb.layout
users.users users.groups users.mutableUsers environment.systemPackages environment.variables environment.sessionVariables environment.etc environment.shellAliases
system.stateVersion system.autoUpgrade.enable nix.settings nix.gc.automatic nixpkgs.config.allowUnfree nixpkgs.overlays nixpkgs.hostPlatform
boot.loader.systemd-boot.enable boot.loader.grub.enable boot.loader.efi.canTouchEfiVariables boot.kernelPackages boot.kernelParams boot.kernelModules boot.kernel.sysctl
boot.initrd.luks.devices fileSystems swapDevices zramSwap.enable hardware.graphics.enable hardware.bluetooth.enable hardware.nvidia.open services.openssh.enable
services.pipewire.enable services.printing.enable services.tailscale.enable services.flatpak.enable services.fwupd.enable security.sudo.wheelNeedsPassword security.acme.certs security.acme.acceptTerms
virtualisation.docker.enable virtualisation.podman.enable virtualisation.libvirtd.enable virtualisation.oci-containers.containers systemd.services systemd.timers systemd.tmpfiles.rules
programs.fish.enable programs.zsh.enable programs.git.enable programs.steam.enable programs.nix-ld.enable programs.direnv.enable fonts.packages fonts.fontconfig.enable xdg.portal.enable
home.packages home.sessionVariables home.file home.username home.homeDirectory home.stateVersion home.shellAliases xdg.configFile xdg.mimeApps.enable gtk.enable qt.enable dconf.settings
programs.bash.enable programs.neovim.enable programs.vim.enable programs.vscode.enable programs.firefox.enable programs.tmux.enable programs.starship.enable programs.ssh.enable
homebrew.enable homebrew.casks homebrew.brews system.defaults.dock.autohide system.defaults.finder.AppleShowAllExtensions system.defaults.NSGlobalDomain.AppleInterfaceStyle
system.primaryUser security.pam.services.sudo_local.touchIdAuth services.nginx.virtualHosts services.nginx.enable services.postgresql.enable services.postgresql.ensureDatabases services.postgresql.ensureUsers`) {
		m[p] = true
	}
	return m
}()

// Package sets hold thousands of entries that would drown applications.
var collections = map[string]string{
	"vimPlugins": "plugins", "vscode-extensions": "plugins", "emacsPackages": "plugins", "gnomeExtensions": "plugins",
	"kakounePlugins": "plugins", "tmuxPlugins": "plugins", "fishPlugins": "plugins", "obs-studio-plugins": "plugins", "gimpPlugins": "plugins",
	"yaziPlugins": "plugins", "wordpressPackages": "plugins", "azure-cli-extensions": "plugins", "terraform-providers": "plugins",
	"home-assistant-custom-components": "plugins", "home-assistant-custom-lovelace-modules": "plugins", "kodiPackages": "plugins",
	"libretro": "games", "hyprlandPlugins": "plugins", "postgresqlPackages": "databases", "nerd-fonts": "themes", "jetbrains": "editors",
	"kdePackages": "", "xfce": "desktop", "mate": "desktop", "cinnamon": "desktop", "pantheon": "desktop", "lxqt": "desktop",
	"hunspellDicts": "office", "aspellDicts": "office", "hyphenDicts": "office", "tree-sitter-grammars": "plugins", "rofi-plugins": "plugins",
	"linuxPackages": "system", "nvtopPackages": "system", "typstPackages": "plugins", "texlivePackages": "plugins", "nltk-data": "ai",
	"androidenv": "development", "dotnetCorePackages": "languages", "haskell": "languages", "beamPackages": "libraries",
}

type rule struct {
	re  *regexp.Regexp
	cat string
}

func rules(kv ...string) []rule {
	var out []rule
	for i := 0; i < len(kv); i += 2 {
		out = append(out, rule{regexp.MustCompile("(?i)" + kv[i]), kv[i+1]})
	}
	return out
}

// byPosition classifies packages that still live in nixpkgs' topic folders.
var byPosition = rules(
	`^pkgs/applications/networking/browsers/`, "browsers",
	`^pkgs/applications/editors/`, "editors",
	`^pkgs/(applications/terminal-emulators|shells)/`, "terminals",
	`^pkgs/applications/version-management/`, "development",
	`^pkgs/development/(compilers|interpreters)/`, "languages",
	`^pkgs/development/tools/`, "development",
	`^pkgs/servers/(sql|nosql)/`, "databases",
	`^pkgs/(servers|applications/networking/cluster)/.*(kube|k3s|docker)`, "cloud",
	`^pkgs/applications/networking/cluster/`, "cloud",
	`^pkgs/applications/networking/(instant-messengers|mailreaders|irc)/`, "communication",
	`^pkgs/(servers|applications/networking|tools/networking)/`, "servers",
	`^pkgs/applications/virtualization/`, "cloud",
	`^pkgs/tools/security/`, "security",
	`^pkgs/(tools/(archivers|backup|filesystems|compression)|applications/(backup|file-managers))/`, "files",
	`^pkgs/(applications/(audio|video)|tools/(audio|video))/`, "multimedia",
	`^pkgs/(applications|tools)/graphics/`, "graphics",
	`^pkgs/(applications/office|tools/typesetting|tools/text)/`, "office",
	`^pkgs/(games|applications/emulators)/`, "games",
	`^pkgs/(applications/window-managers|desktops|tools/wayland)/`, "desktop",
	`^pkgs/data/(fonts|icons|themes)/`, "themes",
	`^pkgs/applications/science/`, "science",
	`^pkgs/(os-specific|tools/(system|admin|misc))/`, "system",
	`^pkgs/development/libraries/`, "libraries",
)

// byText classifies the flat pkgs/by-name packages from their description.
var byText = rules(
	`\b(web|internet) browser\b`, "browsers",
	`\b(text|code|source|markdown|hex) editor\b|\bIDE\b|integrated development environment`, "editors",
	`terminal emulator|terminal multiplexer|\bshell (prompt|history|plugin)|command[- ]line shell|\bterminal workspace`, "terminals",
	`\b(large language model|LLM|machine learning|neural network|deep learning|AI (agent|assistant|coding)|stable diffusion|text-to-speech|speech recognition)`, "ai",
	`\bfonts?\b|\btypeface\b|(icon|gtk|cursor|sddm|grub|plymouth|kde|plasma) themes?\b|\bcursors\b|\bwallpapers?\b`, "themes",
	`\bemulators?\b|\bvideo games?\b|\bgames?\b|\broguelike\b|\bRPG\b|\bplatformer\b|\bgame engine\b`, "games",
	`window manager|\bcompositor\b|\bwlroots\b|desktop (shell|environment)|\bwayland\b|\bstatus bar\b|notification daemon|application launcher|\bgnome shell\b`, "desktop",
	`\bkubernetes\b|\bdocker\b|\bcontainers?\b|\bterraform\b|\bAWS\b|\bAzure\b|\bcloud\b|\bhelm\b|virtual machines?\b|\bhypervisor\b`, "cloud",
	`\bdatabases?\b|\bSQL\b|\bpostgres|\bredis\b|\bkey-value store\b`, "databases",
	`password|\bencrypt|\bcrypto(graph|)|\bvulnerabilit|\bpenetration|\bmalware\b|\bfirewall\b|\bVPN\b|\bexploit|\bforensic|\bGPG\b|\bsecrets?\b|\bauthenticat`, "security",
	`\be-?mail\b|\bchat\b|\bmessenger\b|\bmessaging\b|\bIRC\b|\bdiscord\b|\bmatrix client\b|\btelegram\b|\bXMPP\b|\bSIP\b|\bmastodon\b`, "communication",
	`\baudio\b|\bmusic\b|\bvideo\b|\bmedia (player|server)\b|\bsynthesi[sz]er\b|\bMIDI\b|\bpodcast|\bstreaming\b|\bsubtitles?\b|\bMP3\b|\bLV2\b|\bVST\b`, "multimedia",
	`\bimages?\b|\bphotos?\b|\bdrawing\b|\bpainting\b|\b3D\b|\bCAD\b|\bscreenshots?\b|\bvector graphics\b|\bSVG\b`, "graphics",
	`\bPDF\b|\bspreadsheet|\bword processor|\bnote[- ]?taking\b|\bnotes\b|\be-?books?\b|\bdocuments?\b|\bLaTeX\b|\baccounting\b|\bcalendar\b|\bto-?do\b`, "office",
	`\bmath|\bphysics\b|\bchemi|\bbioinformatics\b|\bgenom|\bastronom|\bsimulat|\bstatistic|\bscientific\b|\bmolecular\b|\bsequenc`, "science",
	`programming language|\bcompiler\b|\binterpreter\b|\btranspiler\b`, "languages",
	`\bweb server\b|\bHTTP server\b|\bproxy\b|\bDNS\b|\bnetwork|\bSSH\b|\bload balancer\b|\bTCP\b|\bHTTP\b|\bRSS\b|\bself-hosted\b|\bdaemon\b|\bserver\b`, "servers",
	`\bbackups?\b|\bfile (manager|system|sync|transfer|sharing)|\bsynchroni[sz]|\barchiv|\bcompress|\bdownload`, "files",
	`\blanguage server\b|\blinter?\b|\bformatter\b|\bbuild (tool|system)\b|\bdebugg|\bprofil(er|ing)\b|\bgit\b|\bGitHub\b|\bcode generat|\bSDK\b|\bdeveloper|\bstatic analy|\btesting\b|\bpackage manager\b|\bAPI client\b|\bREST\b|\bJSON\b|\bYAML\b`, "development",
	`\bkernel\b|\bfirmware\b|\bdrivers?\b|\bhardware\b|\bsystem (monitor|information)|\bdisks?\b|\bpartition|\bbattery\b|\bCPU\b|\bGPU\b|\bUSB\b|\bbluetooth\b|\bprocess(es)?\b|\bbacklight\b|\bkeyboard\b|\bsystemd\b`, "system",
	`\blibrar(y|ies)\b|\bbindings?\b|\bframework\b|\bheaders\b|\bC\+\+\b`, "libraries",
)

func categorize(attr, collection, program, position, description string) string {
	if c, ok := popularCategory[attr]; ok {
		return c
	}
	if collection != "" {
		if c, ok := collections[collection]; ok && c != "" {
			return c
		} else if !ok {
			if strings.HasSuffix(collection, "Packages") || strings.HasSuffix(collection, "Extensions") {
				return "libraries"
			}
		}
	}
	for _, r := range byPosition {
		if r.re.MatchString(position) {
			return r.cat
		}
	}
	if program == "" && strings.HasPrefix(attr, "lib") {
		return "libraries"
	}
	for _, r := range byText {
		if r.re.MatchString(description) {
			return r.cat
		}
	}
	if program == "" {
		return "libraries"
	}
	return "other"
}

// OptionCategories in display order.
var OptionCategories = []Category{
	{ID: "web-apps", Title: "Web applications", Icon: "browser"},
	{ID: "web-servers", Title: "Web servers & proxies", Icon: "globe"},
	{ID: "databases", Title: "Databases", Icon: "database"},
	{ID: "desktop", Title: "Desktops & displays", Icon: "device-desktop"},
	{ID: "programs", Title: "Programs", Icon: "apps"},
	{ID: "networking", Title: "Networking", Icon: "broadcast"},
	{ID: "monitoring", Title: "Monitoring & logging", Icon: "graph"},
	{ID: "mail", Title: "Mail & chat", Icon: "mail"},
	{ID: "media", Title: "Audio, video & games", Icon: "play"},
	{ID: "files", Title: "Files & backup", Icon: "file-directory"},
	{ID: "security", Title: "Security", Icon: "shield"},
	{ID: "virtualisation", Title: "Containers & virtual machines", Icon: "container"},
	{ID: "development", Title: "Development & CI", Icon: "tools"},
	{ID: "home-automation", Title: "Home automation", Icon: "home"},
	{ID: "hardware", Title: "Hardware", Icon: "cpu"},
	{ID: "boot", Title: "Boot & kernel", Icon: "zap"},
	{ID: "system", Title: "System basics", Icon: "gear"},
	{ID: "other", Title: "Other services", Icon: "server"},
}

var optionPaths = rules(
	`/services/web-apps/`, "web-apps",
	`/services/web-servers/`, "web-servers",
	`/services/databases/`, "databases",
	`/services/(desktops|desktop-managers|display-managers|x11|wayland|accessibility)/|/programs/wayland/|/window-managers/|/misc/(gtk|qt|xdg|dconf|fontconfig)`, "desktop",
	`/services/(networking|cluster)/|/tasks/network|/config/networking|/services/network-filesystems/`, "networking",
	`/services/(monitoring|logging|tracing)/`, "monitoring",
	`/services/(mail|matrix)/|/accounts/|/(email|mail)`, "mail",
	`/services/(audio|video|games|torrent)/`, "media",
	`/services/(backup|autotierfs)`, "files",
	`/services/security/|/security/`, "security",
	`/virtualisation/`, "virtualisation",
	`/services/(continuous-integration|development|editors)/`, "development",
	`/services/home-automation/`, "home-automation",
	`/hardware/|/services/(hardware|printing)/`, "hardware",
	`/system/boot/|/system/activation/`, "boot",
	`/programs/|/homebrew`, "programs",
	`/services/`, "other",
)

func optionCategory(declared string) string {
	for _, r := range optionPaths {
		if r.re.MatchString("/" + declared) {
			return r.cat
		}
	}
	return "system"
}

// CategoryTitle returns the display name of a package or option category.
func CategoryTitle(id string) string {
	for _, c := range append(PackageCategories[:len(PackageCategories):len(PackageCategories)], OptionCategories...) {
		if c.ID == id {
			return c.Title
		}
	}
	return id
}
