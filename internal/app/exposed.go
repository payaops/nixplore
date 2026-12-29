package app

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"nixplore/internal/catalog"
	"nixplore/internal/model"
	"nixplore/internal/store"
	"nixplore/internal/vet"
)

var (
	// passwordHash is what mkpasswd, htpasswd and argon2 print.
	passwordHash = regexp.MustCompile(`\$(?:y|gy|7|6|5|1|2[abxy]|argon2(?:id|i|d))\$[^\s"'\\]{8,}`)
	// passwordNames are the options of accounts that hold a password.
	passwordNames = []string{"password", "initialPassword", "hashedPassword", "initialHashedPassword"}
)

// secretsIn lists where a flake holds passwords or their hashes. People who
// can read the flake can try to guess the password behind a hash.
func secretsIn(doc *model.Flake) []string {
	var out []string
	add := func(place string) {
		if !slices.Contains(out, place) {
			out = append(out, place)
		}
	}
	for _, u := range doc.Units {
		rest := *u
		rest.Options = nil
		for _, o := range u.Options {
			names := catalog.Segments(o.Path)
			var text string
			literal := json.Unmarshal(o.Value, &text) == nil && text != ""
			if literal && slices.Contains(passwordNames, names[len(names)-1]) || passwordHash.Match(o.Value) {
				add(u.Ref() + ": " + o.Path)
			}
		}
		if data, err := json.Marshal(rest); err == nil && passwordHash.Match(data) {
			add(u.Ref())
		}
	}
	for _, f := range doc.Files {
		if passwordHash.MatchString(f.Content) {
			add(f.Path)
		}
	}
	for _, x := range vet.Run(context.Background(), nil, doc) { // without the index, which it does not need for this
		if x.Code == "secret-plain" || x.Code == "password-plain" {
			add(x.Unit + ": " + x.Where)
		}
	}
	return out
}

// Exposed lists the passwords and hashes that others can read when they can
// see a flake. Older releases count, because git still has them.
func (a *App) Exposed(ctx context.Context, f *store.Flake) ([]string, error) {
	out := secretsIn(f.Doc)
	l, err := a.Store.Releases(ctx, f.ID)
	if err != nil {
		return nil, err
	}
	for _, r := range l {
		doc, err := a.released(ctx, f, r)
		if err != nil {
			return nil, err
		}
		for _, x := range secretsIn(doc) {
			if old := x + " (in v" + fmt.Sprint(r.Number) + ")"; !slices.ContainsFunc(out, func(y string) bool { return y == x || strings.HasPrefix(y, x+" (in v") }) {
				out = append(out, old)
			}
		}
	}
	return out, nil
}

// sharedSecrets warns the owner of a flake that others can see.
func sharedSecrets(ctx context.Context, f *store.Flake) []vet.Finding {
	if f.Visibility == store.Private || !ActorFrom(ctx).owns(f) {
		return nil
	}
	var out []vet.Finding
	for _, x := range secretsIn(f.Doc) {
		unit, where, ok := strings.Cut(x, ": ")
		if !ok {
			unit, where = "", x
			if u, err := f.Doc.Find(x); err == nil {
				unit, where = u.Ref(), ""
			}
		}
		out = append(out, vet.Finding{Severity: vet.Warning, Code: "secret-shared", Unit: unit, Where: where,
			Message: strings.TrimSpace("Others can see this flake, and with its next release also the password or hash in "+strings.TrimSpace(x)) + ". Weak passwords can be guessed from their hash. Keep it out of the flake, for example with `hashedPasswordFile`, or make the flake private."})
	}
	return out
}
