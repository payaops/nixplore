package nix

import (
	"fmt"
	"regexp"
	"strings"
)

// Explanation says what an error means and what to do about it.
type Explanation struct {
	Code    string `json:"code" jsonschema:"stable identifier of the kind of problem"`
	Title   string `json:"title"`
	Advice  string `json:"advice,omitempty"`
	Subject string `json:"subject,omitempty" jsonschema:"option, package or address the error is about"`
	File    string `json:"file,omitempty" jsonschema:"file in the generated repository"`
	Line    int    `json:"line,omitempty"`
	Detail  string `json:"detail,omitempty" jsonschema:"the part of the output that matters"`
	// Got is the hash that Nix calculated for a source.
	Got string `json:"got,omitempty" jsonschema:"hash to use instead"`
}

type pattern struct {
	code string
	re   *regexp.Regexp
	make func(m []string) (title, advice string)
}

// quote matches the many ways Nix quotes names.
const quote = "[`'‘\"]"

func re(s string) *regexp.Regexp {
	return regexp.MustCompile(strings.ReplaceAll(s, "«", quote+`([^'’"`+"`"+`]+)['’"]`))
}

// The first pattern that matches wins, so specific ones come first.
var patterns = []pattern{
	{"hash-mismatch", regexp.MustCompile(`hash mismatch in fixed-output derivation[\s\S]*?specified:\s*(\S+)[\s\S]*?got:\s*(\S+)`), func(m []string) (string, string) {
		if strings.Contains(m[1], "AAAAAAAAAAAAAAAA") {
			return "The hash of the source is not known yet", "Use the hash below. nixplore does that on its own when it builds a package."
		}
		return "The download has changed", "The file is not the one the hash was made for. If you changed the version or the address, use the new hash below. Otherwise find out why the file is different."
	}},
	{"unfree", re(`(?i)package « in [^\n]*(?:because it has|has) an unfree license`), func(m []string) (string, string) {
		return m[1] + " is not free software", "Allow non-free packages for this flake, or remove the package."
	}},
	{"insecure", re(`(?i)package « in [^\n]*(?:is marked as|because it is) insecure`), func(m []string) (string, string) {
		return m[1] + " has known security problems", "Look for a newer version or an alternative. If you accept the risk, add it to the insecure packages of the flake."
	}},
	{"broken", re(`(?i)package « in [^\n]*(?:is marked as broken|because it has problems|because it is marked as broken)`), func(m []string) (string, string) {
		return m[1] + " is broken in this version of nixpkgs", "Remove the package, or try another channel."
	}},
	{"unsupported-system", re(`(?i)package « in [^\n]*(?:is not available on the requested hostPlatform|not supported on|because it is not available)`), func(m []string) (string, string) {
		return m[1] + " does not exist for this platform", "Remove the package, or use it only on platforms that support it."
	}},
	{"option-missing", re(`The option « does not exist`), func(m []string) (string, string) {
		return "There is no option " + m[1], "Check the spelling. The option may come from a module that is not imported, or it was renamed in this release."
	}},
	{"option-conflict", re(`The option « has conflicting definition values`), func(m []string) (string, string) {
		return m[1] + " is set to different values", "Two modules disagree. Give your value a higher priority with force, or remove one of the settings."
	}},
	{"option-type", re(`A definition for option « is not of type «`), func(m []string) (string, string) {
		return "The value of " + m[1] + " has the wrong type", "Expected: " + m[2] + "."
	}},
	{"option-required", re(`The option « (?:was accessed but has no value defined|is used but not defined)`), func(m []string) (string, string) {
		return m[1] + " needs a value", "Another setting depends on this option. Set it."
	}},
	{"assertion", regexp.MustCompile(`Failed assertions:\n((?:\s*- [^\n]*\n?(?:\s{2,}[^-\n][^\n]*\n?)*)+)`), func(m []string) (string, string) {
		return "The settings do not work together", ""
	}},
	{"platform", re(`(?i)(?:a|required) (?:system: )?«[^\n]*(?:is required to build|required system)`), func(m []string) (string, string) {
		return "This machine cannot build for " + m[1], "Build it on a computer of that kind, or set one up as a remote builder. For aarch64-linux, NixOS can also emulate it: boot.binfmt.emulatedSystems = [ \"aarch64-linux\" ];"
	}},
	{"platform", regexp.MustCompile(`Required system: '([^']+)'`), func(m []string) (string, string) {
		return "This machine cannot build for " + m[1], "Build it on a computer of that kind, or set one up as a remote builder. For aarch64-linux, NixOS can also emulate it: boot.binfmt.emulatedSystems = [ \"aarch64-linux\" ];"
	}},
	{"no-space", regexp.MustCompile(`No space left on device`), func([]string) (string, string) {
		return "The disk is full", "Free some space, for example with nix-collect-garbage, and try again."
	}},
	{"rate-limit", regexp.MustCompile(`API rate limit exceeded|HTTP error 429`), func([]string) (string, string) {
		return "The server refuses more downloads for now", "GitHub limits anonymous requests. Wait an hour, or add an access token to nix.conf: access-tokens = github.com=…"
	}},
	{"not-found", regexp.MustCompile(`unable to download '([^']+)': HTTP error 404`), func(m []string) (string, string) {
		return "The address does not exist: " + m[1], "Check the version, the tag and the spelling. Private repositories need an access token."
	}},
	{"network", regexp.MustCompile(`(?:unable to download '([^']+)'|Could not resolve host(?:name)?:? ?(\S*)|Failed to connect to|Connection timed out)`), func(m []string) (string, string) {
		return "A download failed", "Check the network connection of this machine and try again."
	}},
	{"daemon", regexp.MustCompile(`cannot connect to (?:socket|daemon)[^\n]*`), func([]string) (string, string) {
		return "The Nix daemon is not running", "Start it with: sudo systemctl start nix-daemon"
	}},
	{"permission", regexp.MustCompile(`(?i)(?:you are not (?:privileged|trusted)|is not allowed to connect to the Nix daemon|opening lock file [^\n]*Permission denied)`), func([]string) (string, string) {
		return "You are not allowed to use Nix on this machine", "Ask the administrator to add you to allowed-users in nix.conf."
	}},
	{"undefined", regexp.MustCompile(`undefined variable '([^']+)'`), func(m []string) (string, string) {
		return m[1] + " is not defined", "In a Nix expression, packages are written as pkgs." + m[1] + " and functions of the library as lib." + m[1] + "."
	}},
	{"attribute-missing", regexp.MustCompile(`attribute '([^']+)' missing`), func(m []string) (string, string) {
		return "There is no " + m[1], "Check the spelling. Names can change between releases of nixpkgs."
	}},
	{"recursion", regexp.MustCompile(`infinite recursion encountered`), func([]string) (string, string) {
		return "Settings depend on each other in a circle", "Look for an option or import that uses config to decide something about itself."
	}},
	{"syntax", regexp.MustCompile(`syntax error, ([^\n]+)`), func(m []string) (string, string) {
		return "The Nix code has a syntax error", "Look at the line below: " + m[1] + "."
	}},
	{"collision", regexp.MustCompile("(?:pkgs\\.buildEnv error: )?(?:two given paths contain a conflicting subpath|collision between [`'][^\n]+)"), func([]string) (string, string) {
		return "Two packages contain the same file", "Remove one of them, or give one a higher priority with lib.hiPrio."
	}},
	{"lock-missing", regexp.MustCompile(`cannot (?:update|write) (?:unlocked|lock file)`), func([]string) (string, string) {
		return "flake.lock does not match flake.nix", "Update the lock file."
	}},
	{"program-missing", regexp.MustCompile(`The archive has no program called (\S+), only: ([^\n]*)`), func(m []string) (string, string) {
		return "The archive has no program called " + m[1], "Set the name of the program (main_program) of the package. The archive has: " + strings.TrimSpace(m[2]) + "."
	}},
	{"build", regexp.MustCompile(`(?:Cannot build|builder for) '/nix/store/[a-z0-9]{32}-([^']+)\.drv'`), func(m []string) (string, string) {
		return m[1] + " does not build", "The last lines of the log usually say why."
	}},
}

var (
	position  = regexp.MustCompile(`at (?:path:)?/nix/store/[a-z0-9]{32}-source/([^\s:]+\.nix):(\d+)`)
	defined   = regexp.MustCompile("In `/nix/store/[a-z0-9]{32}-source/([^']+)'")
	generated = regexp.MustCompile(`^(flake\.nix|hosts/|home/|darwin/|systems/|shells/|packages/|modules/)`)
)

// Explain interprets the output of a failed command. It returns nil when the
// output contains no error.
func Explain(output string) *Explanation {
	i := strings.LastIndex(output, "error:")
	focus := output
	if i >= 0 {
		focus = output[i:]
	}
	var x *Explanation
	for _, text := range []string{focus, output} { // some errors are followed by a summary
		for _, p := range patterns {
			m := p.re.FindStringSubmatch(text)
			if m == nil {
				continue
			}
			x = &Explanation{Code: p.code}
			x.Title, x.Advice = p.make(m)
			switch p.code {
			case "hash-mismatch":
				x.Got = m[2]
			case "assertion":
				x.Detail = strings.TrimSpace(m[1])
			case "option-missing", "option-conflict", "option-type", "option-required", "unfree", "insecure", "broken", "unsupported-system", "undefined", "attribute-missing", "not-found":
				x.Subject = m[1]
			}
			break
		}
		if x != nil && x.Code != "build" {
			break // a more specific reason than that a build failed
		}
	}
	if x == nil {
		if i < 0 {
			return nil
		}
		x = &Explanation{Code: "unknown", Title: "Nix reported an error"}
	}
	for _, m := range position.FindAllStringSubmatch(output, -1) {
		if generated.MatchString(m[1]) { // the innermost place in the user's own files
			x.File = m[1]
			fmt.Sscan(m[2], &x.Line)
		}
	}
	if x.File == "" {
		if m := defined.FindStringSubmatch(focus); m != nil && generated.MatchString(m[1]) {
			x.File = m[1]
			if !strings.HasSuffix(x.File, ".nix") {
				x.File += "/default.nix"
			}
		}
	}
	if x.Detail == "" {
		x.Detail = clip(Message(output), 1500)
	}
	if x.Code == "build" {
		x.Detail = clip(lastLog(output), 1500)
	}
	return x
}

// lastLog returns the end of the log of the build that failed.
func lastLog(output string) string {
	if _, after, ok := strings.Cut(output, "Last "); ok {
		if _, log, ok := strings.Cut(after, "log lines:\n"); ok {
			log, _, _ = strings.Cut(log, "For full logs")
			var out []string
			for _, l := range strings.Split(log, "\n") {
				out = append(out, strings.TrimPrefix(strings.TrimSpace(l), "> "))
			}
			return strings.TrimSpace(strings.Join(out, "\n"))
		}
	}
	return Message(output)
}

func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return strings.ToValidUTF8(s[:n], "") + "…"
}
