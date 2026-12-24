package wizard

import (
	"embed"
	"encoding/json"
	"fmt"
	"strings"
	"text/template"

	"nixplore/internal/model"
)

//go:embed tiling
var tilingFiles embed.FS

var tilingTemplates = template.Must(template.ParseFS(tilingFiles, "tiling/*"))

// keys holds the commands behind the shortcuts of a window manager.
type keys struct {
	Layout, Variant                                    string
	Terminal, Launcher, Clipboard, Screenshot          string
	Lock, Session                                      string
	VolumeUp, VolumeDown, Mute, MicMute                string
	BrightnessUp, BrightnessDown, Play, Next, Previous string
	Noctalia                                           bool
}

// Directions maps keys of i3 and Sway to where they lead.
func (keys) Directions() map[string]string {
	return map[string]string{"Left": "left", "Down": "down", "Up": "up", "Right": "right", "h": "left", "j": "down", "k": "up", "l": "right"}
}

// Numbers are the workspaces that have a key.
func (keys) Numbers() []int { return []int{1, 2, 3, 4, 5, 6, 7, 8, 9} }

const codeFont = "JetBrainsMono Nerd Font"

// tiling configures a window manager and the programs around it.
func (b *build) tiling(d desktop) {
	u, h := b.u, b.home
	wm, style := d.Value, b.Str("style")
	k := keys{
		Terminal:       b.Str("terminal"),
		Launcher:       "fuzzel",
		Clipboard:      "cliphist list | fuzzel --dmenu | cliphist decode | wl-copy",
		Screenshot:     `grim -g "$(slurp)" - | wl-copy`,
		Lock:           "loginctl lock-session",
		VolumeUp:       "wpctl set-volume -l 1 @DEFAULT_AUDIO_SINK@ 5%+",
		VolumeDown:     "wpctl set-volume @DEFAULT_AUDIO_SINK@ 5%-",
		Mute:           "wpctl set-mute @DEFAULT_AUDIO_SINK@ toggle",
		MicMute:        "wpctl set-mute @DEFAULT_AUDIO_SOURCE@ toggle",
		BrightnessUp:   "brightnessctl --class=backlight set 5%+",
		BrightnessDown: "brightnessctl --class=backlight set 5%-",
		Play:           "playerctl play-pause",
		Next:           "playerctl next",
		Previous:       "playerctl previous",
	}
	k.Layout, k.Variant = b.keyboard()

	b.terminal(k.Terminal)
	on(u, "services.gvfs.enable")
	h.AddPackages("nautilus", "loupe", "playerctl", "brightnessctl")
	on(h, "services.polkit-gnome.enable", "gtk.enable", "home.pointerCursor.enable", "home.pointerCursor.gtk.enable")
	h.Set("gtk.colorScheme", "dark")
	h.Set("dconf.settings", map[string]any{"org/gnome/desktop/interface": map[string]any{"color-scheme": "prefer-dark"}})
	h.Set("home.pointerCursor.package", pkg("adwaita-icon-theme"))
	h.Set("home.pointerCursor.name", "Adwaita")
	h.Set("home.pointerCursor.size", 24)

	switch style {
	case "classic":
		b.waybar(wm)
		b.lockAndIdle(wm)
		h.AddPackages("wl-clipboard", "grim", "slurp", "pavucontrol")
		on(h, "programs.fuzzel.enable", "services.mako.enable", "services.cliphist.enable")
		launcher := map[string]any{"font": "Noto Sans:size=12", "terminal": k.Terminal, "width": 40}
		if wm == "hyprland" {
			launcher["launch-prefix"] = "uwsm app --"
		}
		h.Set("programs.fuzzel.settings", map[string]any{
			"main": launcher,
			"colors": map[string]any{"background": "161b22ff", "text": "e6edf3ff", "input": "e6edf3ff", "prompt": "7d8590ff",
				"match": "2f81f7ff", "selection": "2f81f7ff", "selection-text": "ffffffff", "selection-match": "ffffffff", "border": "30363dff"},
			"border": map[string]any{"width": 1, "radius": 6},
		})
		h.Set("services.mako.settings", map[string]any{"font": "Noto Sans 11", "background-color": "#161b22", "text-color": "#e6edf3",
			"border-color": "#30363d", "border-size": 1, "border-radius": 6, "default-timeout": 6000})
	case "noctalia":
		msg := func(s string) string { return "noctalia msg " + s }
		k.Noctalia = true
		k.Launcher, k.Clipboard = msg("panel-toggle launcher"), msg("panel-toggle launcher /clip")
		k.Lock, k.Session = msg("session lock"), msg("panel-toggle session")
		k.Screenshot = msg("screenshot-region")
		k.VolumeUp, k.VolumeDown, k.Mute, k.MicMute = msg("volume-up"), msg("volume-down"), msg("volume-mute"), msg("mic-mute")
		k.BrightnessUp, k.BrightnessDown = msg("brightness-up"), msg("brightness-down")
		k.Play, k.Next, k.Previous = msg("media toggle"), msg("media next"), msg("media previous")
		h.Unset("services.polkit-gnome.enable") // comes with its own
		on(u, "programs.noctalia.enable", "programs.noctalia.systemd.enable", "programs.noctalia.recommendedServices.enable")
	case "i3status":
		k.Launcher, k.Clipboard = "rofi -show drun", ""
		k.Screenshot = "maim --select | xclip -selection clipboard -t image/png"
		h.AddPackages("maim", "xclip", "xsetroot", "networkmanagerapplet", "pavucontrol")
		on(h, "programs.rofi.enable", "services.dunst.enable", "programs.i3status.enable", "services.screen-locker.enable")
		h.Set("programs.rofi.theme", "Arc-Dark")
		h.Set("programs.rofi.settings.font", "Noto Sans 12")
		h.Set("services.screen-locker.lockCmd", raw(`"${lib.getExe pkgs.i3lock} --nofork --color=0d1117"`))
		h.Set("services.dunst.settings.global", map[string]any{"font": "Noto Sans 11", "frame_width": 1, "frame_color": "#30363d", "corner_radius": 6})
		h.Set("services.dunst.settings.urgency_normal", map[string]any{"background": "#161b22", "foreground": "#e6edf3"})
		h.Set("programs.i3status.modules", map[string]any{"ipv6": map[string]any{"enable": false}})
	}

	config := map[string][2]string{
		"hyprland": {"hyprland.lua", "~/.config/hypr/hyprland.lua"},
		"niri":     {"niri.kdl", "~/.config/niri/config.kdl"},
		"sway":     {"sway.conf", "~/.config/sway/config"},
		"i3":       {"i3.conf", "~/.config/i3/config"},
	}[wm]
	file, path := config[0], config[1]
	var out strings.Builder
	if err := tilingTemplates.ExecuteTemplate(&out, file, k); err != nil {
		panic(err) // templates are embedded and covered by tests
	}
	h.Files = append(withoutFile(h.Files, path), model.File{Path: path, Content: out.String()})
	note(h, `**%s shortcuts.** Super+Enter opens a terminal, Super+D the launcher, Super+E the file manager. Super+Q closes a window,
Super+arrow keys move between windows and Super+Shift+arrow keys move the window itself. Super+1 to 9 switch workspaces, Super+Alt+L locks the screen
and Super+Shift+E logs out. The configuration is in `+"`%s`.", d.Label, path)
}

func withoutFile(files []model.File, path string) []model.File {
	var out []model.File
	for _, f := range files {
		if f.Path != path {
			out = append(out, f)
		}
	}
	return out
}

// keyboard returns the layout and variant of the system.
func (b *build) keyboard() (layout, variant string) {
	get := func(p string) string {
		var s string
		if o := b.u.Option(p); o != nil {
			json.Unmarshal(o.Value, &s)
		}
		return s
	}
	layout, variant = get("services.xserver.xkb.layout"), get("services.xserver.xkb.variant")
	if layout == "" {
		layout = "us"
	}
	return layout, variant
}

func (b *build) terminal(name string) {
	h := b.home
	on(h, "programs."+name+".enable")
	switch name {
	case "alacritty":
		h.Set("programs.alacritty.settings.font", map[string]any{"size": 11, "normal": map[string]any{"family": codeFont}})
	case "kitty":
		h.Set("programs.kitty.font", map[string]any{"name": codeFont, "size": 11})
	case "ghostty":
		h.Set("programs.ghostty.settings", map[string]any{"font-family": codeFont, "font-size": 11})
	case "foot":
		h.Set("programs.foot.settings.main.font", codeFont+":size=11")
	case "wezterm":
		h.Set("programs.wezterm.settings", map[string]any{"font_size": 11, "hide_tab_bar_if_only_one_tab": true})
	}
}

func (b *build) waybar(wm string) {
	h := b.home
	on(h, "programs.waybar.enable", "programs.waybar.systemd.enable")
	left := []string{wm + "/workspaces"}
	if wm == "sway" {
		left = append(left, "sway/mode")
	}
	h.Set("programs.waybar.settings.main", map[string]any{
		"layer": "top", "position": "top", "height": 30,
		"modules-left":   left,
		"modules-center": []string{wm + "/window"},
		"modules-right":  []string{"tray", "idle_inhibitor", "pulseaudio", "network", "battery", "clock"},
		wm + "/window":   map[string]any{"max-length": 80},
		"idle_inhibitor": map[string]any{"format": "{icon}", "format-icons": map[string]any{"activated": "󰅶", "deactivated": "󰾪"}},
		"pulseaudio": map[string]any{"format": "{icon} {volume}%", "format-muted": "󰝟", "on-click": "pavucontrol",
			"format-icons": map[string]any{"default": []string{"󰕿", "󰖀", "󰕾"}}},
		"network": map[string]any{"format-wifi": "󰖩 {essid}", "format-ethernet": "󰈀 {ifname}", "format-disconnected": "󰖪", "tooltip-format": "{ipaddr}"},
		"battery": map[string]any{"format": "{icon} {capacity}%", "format-charging": "󰂄 {capacity}%", "states": map[string]any{"warning": 25, "critical": 10},
			"format-icons": []string{"󰁺", "󰁼", "󰁾", "󰂀", "󰁹"}},
		"clock": map[string]any{"format": "{:%a %d %b  %H:%M}", "tooltip-format": "<tt>{calendar}</tt>"},
	})
	css, _ := tilingFiles.ReadFile("tiling/waybar.css")
	h.Set("programs.waybar.style", string(css))
}

// lockAndIdle locks the screen after five minutes and before suspending, and
// turns the monitors off after ten.
func (b *build) lockAndIdle(wm string) {
	h := b.home
	const lockAfter, offAfter = 300, 600
	if wm == "hyprland" {
		on(b.u, "programs.hyprlock.enable")
		on(h, "programs.hyprlock.enable", "services.hypridle.enable")
		h.Set("programs.hyprlock.settings", map[string]any{
			"general":     map[string]any{"hide_cursor": true},
			"background":  []any{map[string]any{"color": "rgb(0d1117)"}},
			"input-field": []any{map[string]any{"size": "280, 48", "outline_thickness": 1, "outer_color": "rgb(30363d)", "inner_color": "rgb(161b22)", "font_color": "rgb(e6edf3)", "placeholder_text": "Password"}},
			"label":       []any{map[string]any{"text": "$TIME", "font_size": 64, "color": "rgb(e6edf3)", "position": "0, 120", "halign": "center", "valign": "center"}},
		})
		dpms := func(state string) string {
			return fmt.Sprintf(`hyprctl dispatch 'hl.dsp.dpms({ action = "%s" })'`, state)
		}
		h.Set("services.hypridle.settings", map[string]any{
			"general": map[string]any{"lock_cmd": "pidof hyprlock || hyprlock", "before_sleep_cmd": "loginctl lock-session", "after_sleep_cmd": dpms("on")},
			"listener": []any{
				map[string]any{"timeout": lockAfter, "on-timeout": "loginctl lock-session"},
				map[string]any{"timeout": offAfter, "on-timeout": dpms("off"), "on-resume": dpms("on")},
			},
		})
		return
	}
	off, resume := "${lib.getExe pkgs.niri} msg action power-off-monitors", "${lib.getExe pkgs.niri} msg action power-on-monitors"
	if wm == "sway" {
		off, resume = "${pkgs.sway}/bin/swaymsg 'output * power off'", "${pkgs.sway}/bin/swaymsg 'output * power on'"
	}
	lock := "${pkgs.systemd}/bin/loginctl lock-session"
	on(h, "programs.swaylock.enable", "services.swayidle.enable")
	h.Set("programs.swaylock.settings", map[string]any{"color": "0d1117", "font": "Noto Sans", "show-failed-attempts": true, "ignore-empty-password": true,
		"ring-color": "30363d", "key-hl-color": "2f81f7", "inside-color": "161b22", "line-uses-ring": true})
	h.Set("services.swayidle.events", raw(`{
  lock = "${lib.getExe pkgs.swaylock} --daemonize";
  before-sleep = "`+lock+`";
}`))
	h.Set("services.swayidle.timeouts", raw(fmt.Sprintf(`[
  {
    timeout = %d;
    command = "%s";
  }
  {
    timeout = %d;
    command = "%s";
    resumeCommand = "%s";
  }
]`, lockAfter, lock, offAfter, off, resume)))
}
