package store

import "slices"

// Theme is a set of colors of the website, for the light and the dark mode.
type Theme string

// Mode says when the dark colors of a theme are used.
type Mode string

// Themes are those of GitHub.
var Themes = []Theme{"default", "colorblind", "tritanopia", "dimmed"}

// Modes of the website. System is the mode of the computer.
const (
	System Mode = "system"
	Light  Mode = "light"
	Dark   Mode = "dark"
)

// Modes in the order in which they are shown.
var Modes = []Mode{System, Light, Dark}

// Valid reports whether there is such a theme.
func (t Theme) Valid() bool { return slices.Contains(Themes, t) }

// Valid reports whether there is such a mode.
func (m Mode) Valid() bool { return slices.Contains(Modes, m) }

// Title is the name for people.
func (t Theme) Title() string {
	return map[Theme]string{"default": "Default", "colorblind": "Protanopia & deuteranopia", "tritanopia": "Tritanopia", "dimmed": "Dimmed"}[t]
}

// Note says what is special about a theme.
func (t Theme) Note() string {
	return map[Theme]string{"default": "Green and red", "colorblind": "Blue and orange instead of green and red", "tritanopia": "Blue and red instead of green and red", "dimmed": "Softer colors in dark mode"}[t]
}

// Sheet is the name of the file with the colors of a theme for the light or
// the dark mode.
func (t Theme) Sheet(m Mode, contrast bool) string {
	name := string(m)
	// The light mode of dimmed is the one of the default theme.
	if t.Valid() && t != "default" && (t != "dimmed" || m == Dark) {
		name += "-" + string(t)
	}
	if contrast {
		name += "-high-contrast"
	}
	return name
}

// Appearance is how the website looks for an account. The empty one is the
// default theme in the mode of the computer.
type Appearance struct {
	Theme        Theme `json:"theme,omitempty" jsonschema:"colors of the website"`
	Mode         Mode  `json:"color_mode,omitempty" jsonschema:"light, dark or system for the mode of the computer"`
	HighContrast bool  `json:"high_contrast,omitempty" jsonschema:"whether the website has more contrast"`
}

// Sheets returns the files with the colors for a computer in light and in dark
// mode.
func (a Appearance) Sheets() (light, dark string) {
	light, dark = a.Theme.Sheet(Light, a.HighContrast), a.Theme.Sheet(Dark, a.HighContrast)
	switch a.Mode {
	case Light:
		return light, light
	case Dark:
		return dark, dark
	}
	return light, dark
}
