package store

import "slices"

// Theme is a set of colors of the website.
type Theme string

// Themes are those of GitHub, each with a file theme-ID.css of the website. The
// name starts with light or dark.
var Themes = []Theme{Light, "light-high-contrast", "light-colorblind", "light-tritanopia", Dark, "dark-high-contrast", "dark-colorblind", "dark-tritanopia", "dark-dimmed"}

// The themes for the light and the dark mode of people who did not choose any.
const (
	Light Theme = "light"
	Dark  Theme = "dark"
)

// Title is the name for people.
func (t Theme) Title() string {
	return map[Theme]string{Light: "Light default", "light-high-contrast": "Light high contrast", "light-colorblind": "Light protanopia & deuteranopia", "light-tritanopia": "Light tritanopia",
		Dark: "Dark default", "dark-high-contrast": "Dark high contrast", "dark-colorblind": "Dark protanopia & deuteranopia", "dark-tritanopia": "Dark tritanopia", "dark-dimmed": "Dark dimmed"}[t]
}

// Valid reports whether there is such a theme.
func (t Theme) Valid() bool { return slices.Contains(Themes, t) }

// or replaces a theme that nobody chose, or that does not exist any more.
func (t Theme) or(other Theme) Theme {
	if t.Valid() {
		return t
	}
	return other
}

// Appearance is the choice of themes of an account. The empty one follows the
// system.
type Appearance struct {
	Theme Theme `json:"theme,omitempty" jsonschema:"theme of the website; empty when it follows the light or dark mode of the computer"`
	Day   Theme `json:"day_theme,omitempty" jsonschema:"theme for the light mode, when it follows the computer"`
	Night Theme `json:"night_theme,omitempty" jsonschema:"theme for the dark mode, when it follows the computer"`
}

// Single reports whether one theme is used all the time.
func (a Appearance) Single() bool { return a.Theme.Valid() }

// Pair returns the themes for the light and for the dark mode of a computer.
func (a Appearance) Pair() (day, night Theme) {
	if a.Single() {
		return a.Theme, a.Theme
	}
	return a.Day.or(Light), a.Night.or(Dark)
}
