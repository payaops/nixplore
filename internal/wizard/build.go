package wizard

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"nixplore/internal/known"
	"nixplore/internal/model"
	nx "nixplore/internal/nixexpr"
)

// build is the state while a wizard assembles a configuration.
type build struct {
	Answers
	f        *model.Flake
	u        *model.Unit // the unit the wizard works on
	home     *model.Unit // home configuration that belongs to it, if any
	existing bool
	res      Result
	secrets  []secretFile
}

// add creates a unit. A name that is taken gets a number.
func (b *build) add(kind model.Kind, name string) *model.Unit {
	base := name
	for i := 2; b.f.Unit(kind, name) != nil; i++ {
		name = fmt.Sprintf("%s-%d", base, i)
	}
	u := &model.Unit{Kind: kind, Name: name}
	b.f.Units = append(b.f.Units, u)
	b.res.Added = append(b.res.Added, u.Ref())
	return u
}

func raw(code string) nx.Raw { return nx.Raw(code) }

func pkg(name string) nx.Raw { return nx.Raw("pkgs." + name) }

func pkgList(names ...string) []any {
	out := []any{}
	for _, n := range names {
		out = append(out, map[string]string{nx.RawKey: "pkgs." + n})
	}
	return out
}

// on enables boolean options.
func on(u *model.Unit, paths ...string) {
	for _, p := range paths {
		u.Set(p, true)
	}
}

// extend adds values to a list option.
func extend[T any](u *model.Unit, p string, values ...T) {
	var have []any
	if o := u.Option(p); o != nil {
		if json.Unmarshal(o.Value, &have) != nil {
			return // set by the user to an expression, leave it alone
		}
	}
	for _, v := range values {
		data, _ := json.Marshal(v)
		var x any
		json.Unmarshal(data, &x)
		if !slices.ContainsFunc(have, func(y any) bool { return fmt.Sprint(x) == fmt.Sprint(y) }) {
			have = append(have, x)
		}
	}
	u.Set(p, have)
}

// open allows ports through the firewall.
func open(u *model.Unit, ports ...int) { extend(u, "networking.firewall.allowedTCPPorts", ports...) }

func note(u *model.Unit, format string, args ...any) {
	s := strings.TrimSpace(fmt.Sprintf(format, args...))
	if !strings.Contains(u.Notes, s) {
		u.Notes = strings.TrimSpace(u.Notes + "\n\n" + s)
	}
}

// since reports whether the flake's nixpkgs is at least the given release.
func (b *build) since(release string) bool { return known.Release(b.channel()) >= release }

func (b *build) channel() string {
	if b.f.Channel != "" {
		return b.f.Channel
	}
	return known.DefaultChannel()
}

// user options below users.users.<name>.
func userPath(name, option string) string {
	return "users.users." + nx.AttrName(name) + "." + option
}

// groups adds the main user to groups.
func (b *build) groups(names ...string) {
	if user := b.Str("user"); user != "" {
		extend(b.u, userPath(user, "extraGroups"), names...)
	}
}

// secretFile is a random value created on the target machine, so that it
// never enters the repository or the Nix store.
type secretFile struct {
	name   string   // file below /var/lib/secrets
	format string   // shell command that prints the value
	owner  string   // user that may read it, empty for root
	units  []string // services that need it
}

const secretDir = "/var/lib/secrets/"

// Commands that create secret values.
const (
	randomHex    = "openssl rand -hex 32"
	randomBase64 = "openssl rand -base64 32"
	randomWord   = "openssl rand -hex 12"
	laravelKey   = `echo "base64:$(openssl rand -base64 32)"`
)

// secret declares a generated secret and returns its path on the machine.
func (b *build) secret(name, format, owner string, units ...string) string {
	b.secrets = append(b.secrets, secretFile{name, format, owner, units})
	return secretDir + name
}

// finish writes parts that several recipes contribute to.
func (b *build) finish() {
	if len(b.secrets) > 0 {
		b.writeSecrets()
	}
}

const secretService = "systemd.services.generate-secrets"

func (b *build) writeSecrets() {
	var before []string
	var lines strings.Builder
	if o := b.u.Option(secretService + ".script"); o != nil { // extend an earlier run
		var old string
		json.Unmarshal(o.Value, &old)
		_, rest, _ := strings.Cut(old, "\n}\n") // after the helper function
		lines.WriteString(rest)
	}
	for _, s := range b.secrets {
		owner := s.owner
		if owner == "" {
			owner = "root"
		}
		line := fmt.Sprintf("secret %s %s '%s'\n", s.name, owner, s.format)
		if !strings.Contains(lines.String(), line) {
			lines.WriteString(line)
		}
		for _, u := range s.units {
			if !strings.Contains(u, ".") {
				u += ".service"
			}
			if !slices.Contains(before, u) {
				before = append(before, u)
			}
		}
	}
	b.u.Set(secretService+".description", "Create secrets on first boot").Comment =
		"Secrets are generated on the machine itself. They live in " + strings.TrimSuffix(secretDir, "/") + "\nand never appear in this repository or in the Nix store."
	b.u.Set(secretService+".wantedBy", []string{"multi-user.target"})
	extend(b.u, secretService+".before", before...)
	extend(b.u, secretService+".requiredBy", before...)
	b.u.Set(secretService+".path", raw("[ pkgs.openssl ]"))
	b.u.Set(secretService+".serviceConfig.Type", "oneshot")
	b.u.Set(secretService+".serviceConfig.RemainAfterExit", true)
	b.u.Set(secretService+".script", `install -d -m 0711 /var/lib/secrets
secret() { # name, owner, command
  file=/var/lib/secrets/$1
  if [ ! -s "$file" ]; then
    (umask 077 && eval "$3" > "$file.tmp" && mv "$file.tmp" "$file")
  fi
  chown "$2:" "$file"
}
`+lines.String())
}
