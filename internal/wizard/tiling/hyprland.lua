-- Hyprland configuration. Everything here is yours to change.
-- Reference: https://wiki.hypr.land/Configuring/

-- "uwsm app" gives each program its own scope, so that one crash or
-- runaway program does not take the session with it.
local function run(command)
    return hl.dsp.exec_cmd("uwsm app -- " .. command)
end

hl.monitor({ output = "", mode = "preferred", position = "auto", scale = "auto" })

hl.config({
    general = {
        gaps_in = 4,
        gaps_out = 8,
        border_size = 2,
        col = { active_border = "rgba(2f81f7ff)", inactive_border = "rgba(30363dff)" },
        layout = "dwindle",
    },
    decoration = { rounding = 6 },
    dwindle = { preserve_split = true },
    input = {
        kb_layout = "{{.Layout}}",
        kb_variant = "{{.Variant}}",
        touchpad = { natural_scroll = true },
    },
    misc = {
        disable_hyprland_logo = true,
        force_default_wallpaper = 0,
        background_color = "rgb(0d1117)",
    },
})

hl.gesture({ fingers = 3, direction = "horizontal", action = "workspace" })

-- Programs
hl.bind("SUPER + Return", run("{{.Terminal}}"))
hl.bind("SUPER + D", {{if .Noctalia}}hl.dsp.exec_cmd{{else}}run{{end}}("{{.Launcher}}"))
hl.bind("SUPER + E", run("nautilus"))
{{- if .Clipboard}}
hl.bind("SUPER + SHIFT + V", hl.dsp.exec_cmd("{{.Clipboard}}"))
{{- end}}
hl.bind("Print", hl.dsp.exec_cmd([[{{.Screenshot}}]]))

-- Session
hl.bind("SUPER + ALT + L", hl.dsp.exec_cmd("{{.Lock}}"))
{{- if .Session}}
hl.bind("SUPER + Escape", hl.dsp.exec_cmd("{{.Session}}"))
{{- end}}
hl.bind("SUPER + SHIFT + E", hl.dsp.exec_cmd("uwsm stop"))

-- Windows
hl.bind("SUPER + Q", hl.dsp.window.close())
hl.bind("SUPER + F", hl.dsp.window.fullscreen())
hl.bind("SUPER + V", hl.dsp.window.float({ action = "toggle" }))
hl.bind("SUPER + T", hl.dsp.layout("togglesplit"))

local directions = {
    left = { "left", "H" },
    down = { "down", "J" },
    up = { "up", "K" },
    right = { "right", "L" },
}
for direction, keys in pairs(directions) do
    for _, key in ipairs(keys) do
        hl.bind("SUPER + " .. key, hl.dsp.focus({ direction = direction }))
        hl.bind("SUPER + SHIFT + " .. key, hl.dsp.window.move({ direction = direction }))
    end
end

-- Hold Super and drag with the left or right mouse button
hl.bind("SUPER + mouse:272", hl.dsp.window.drag(), { mouse = true })
hl.bind("SUPER + mouse:273", hl.dsp.window.resize(), { mouse = true })

-- Workspaces 1 to 10, where 10 is on the 0 key
for i = 1, 10 do
    local key = i % 10
    hl.bind("SUPER + " .. key, hl.dsp.focus({ workspace = i }))
    hl.bind("SUPER + SHIFT + " .. key, hl.dsp.window.move({ workspace = i }))
end
hl.bind("SUPER + mouse_down", hl.dsp.focus({ workspace = "e+1" }))
hl.bind("SUPER + mouse_up", hl.dsp.focus({ workspace = "e-1" }))

-- Media keys
local media = {
    XF86AudioRaiseVolume = "{{.VolumeUp}}",
    XF86AudioLowerVolume = "{{.VolumeDown}}",
    XF86AudioMute = "{{.Mute}}",
    XF86AudioMicMute = "{{.MicMute}}",
    XF86MonBrightnessUp = "{{.BrightnessUp}}",
    XF86MonBrightnessDown = "{{.BrightnessDown}}",
    XF86AudioPlay = "{{.Play}}",
    XF86AudioPause = "{{.Play}}",
    XF86AudioNext = "{{.Next}}",
    XF86AudioPrev = "{{.Previous}}",
}
for key, command in pairs(media) do
    hl.bind(key, hl.dsp.exec_cmd(command), { locked = true, repeating = true })
end
