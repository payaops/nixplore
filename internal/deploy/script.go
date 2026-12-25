package deploy

import (
	_ "embed"
	"strings"
)

//go:embed install.sh
var script string

// Settings are filled into the install script.
type Settings struct {
	Flake  string // archive, folder or flake reference
	Unit   string // kind/name
	Report string // address of the install link that receives the progress
}

// Script returns the install script. Without settings they have to be given
// as arguments.
func Script(s Settings) string {
	r := strings.NewReplacer(
		"\nflake=''\n", "\nflake="+quoted(s.Flake)+"\n",
		"\nunit=''\n", "\nunit="+quoted(s.Unit)+"\n",
		"\nreport=''\n", "\nreport="+quoted(s.Report)+"\n",
	)
	// Neighbouring lines share a line break, so replace one after the other.
	return r.Replace(r.Replace(script))
}

// Usage is the help of the install script.
func Usage() string {
	_, text, _ := strings.Cut(script, "<<'USAGE'\n")
	text, _, _ = strings.Cut(text, "\nUSAGE\n")
	return text
}

func quoted(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }
