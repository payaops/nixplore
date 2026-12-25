package app

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"nixplore/internal/deploy"
	"nixplore/internal/gen"
	"nixplore/internal/model"
	"nixplore/internal/nixexpr"
	"nixplore/internal/secret"
	"nixplore/internal/store"
)

func init() {
	register(Op{Name: "create_install_link", Title: "Create an install link", Group: "Deployment", Use: "link create FLAKE [UNIT]", Scope: store.WriteScope,
		Description: "Creates a secret address for one machine. The command it returns, run on the machine, installs Nix if necessary and then the unit, also from a " +
			"private flake. The machine reports its progress and its hardware back, see list_install_links."}, (*App).CreateLink)
	register(Op{Name: "list_install_links", Title: "List install links", Group: "Deployment", Use: "link list FLAKE", Idempotent: true,
		Description: "Lists the install links of a flake and how far the installations are."}, (*App).ListLinks)
	register(Op{Name: "revoke_install_link", Title: "Revoke an install link", Group: "Deployment", Use: "link revoke FLAKE ID", Scope: store.WriteScope, Destructive: true,
		Description: "Makes an install link useless."}, (*App).RevokeLink)
}

// LinkRequest describes an install link.
type LinkRequest struct {
	Flake   string `json:"flake" jsonschema:"name of the flake"`
	Unit    string `json:"unit,omitempty" jsonschema:"what to install, as kind/name; may be left out when there is only one"`
	Release string `json:"release,omitempty" jsonschema:"release such as v3; by default whatever is the latest when the link is used"`
	Hours   int    `json:"hours,omitempty" jsonschema:"how long the link works, 24 by default and at most 720"`
}

// LinkView is a new install link. The address is shown only once.
type LinkView struct {
	Flake string `json:"flake"`
	store.Link
	URL     string `json:"url"`
	Command string `json:"command" jsonschema:"run this on the machine"`
	Note    string `json:"note,omitempty"`
}

// letters of codes that somebody may have to type on a console.
const letters = "abcdefghjkmnpqrstuvwxyz23456789"

func linkCode() string {
	var b strings.Builder
	for i := range 12 {
		if i > 0 && i%4 == 0 {
			b.WriteByte('-')
		}
		n, err := rand.Int(rand.Reader, big.NewInt(int64(len(letters))))
		if err != nil {
			panic(err) // no source of randomness
		}
		b.WriteByte(letters[n.Int64()])
	}
	return b.String()
}

// CreateLink creates an install link.
func (a *App) CreateLink(ctx context.Context, in LinkRequest) (*LinkView, error) {
	f, err := a.own(ctx, in.Flake)
	if err != nil {
		return nil, err
	}
	if in.Release == "draft" {
		if unsaved(f) {
			return nil, problem(Invalid, "install links use releases, and %s was changed after v%d; create a release first to install the changes", f.Ref(), f.Releases)
		}
		in.Release = "" // the same as the latest release
	}
	number, tag := 0, "draft"
	doc := f.Doc
	if f.Releases > 0 || in.Release != "" {
		r, err := a.release(ctx, f, in.Release)
		if err != nil {
			return nil, err
		}
		if in.Release != "" && in.Release != "latest" {
			number = r.Number
		}
		tag = r.Tag()
		if doc, err = a.released(ctx, f, r); err != nil {
			return nil, err
		}
	}
	u, err := pick(doc, in.Unit, useful)
	if err != nil {
		return nil, notReleased(err, f, in.Unit, tag, true)
	}
	if u.Kind == model.Module {
		return nil, problem(Invalid, "modules cannot be installed, they are imported by other configurations")
	}
	if in.Hours == 0 {
		in.Hours = 24
	}
	if in.Hours < 0 || in.Hours > 720 {
		return nil, problem(Invalid, "hours has to be between 1 and 720")
	}
	code := linkCode()
	l, err := a.Store.AddLink(ctx, store.Link{FlakeID: f.ID, UserID: ActorFrom(ctx).User.ID, Unit: u.Ref(), Release: number, Expires: time.Now().Add(time.Duration(in.Hours) * time.Hour)}, secret.Digest(code))
	if err != nil {
		return nil, err
	}
	v := &LinkView{Flake: f.Ref(), Link: l, URL: a.base(ctx) + "/i/" + code}
	v.Command = "curl -fsSL " + v.URL + " | sh"
	if f.Releases == 0 {
		v.Note = "There is no release yet, so the machine gets the state the flake has when the command runs."
	}
	if b, err := url.Parse(v.URL); err == nil && slices.Contains([]string{"localhost", "127.0.0.1", "::1"}, b.Hostname()) {
		v.Note = strings.TrimSpace(v.Note + " Only this computer can reach the address. For other machines, let the server listen on the network, or deploy over SSH.")
	}
	return v, nil
}

// LinkList lists install links.
type LinkList struct {
	Links []store.Link `json:"links"`
}

// ListLinks lists install links.
func (a *App) ListLinks(ctx context.Context, in FlakeRef) (*LinkList, error) {
	f, err := a.own(ctx, in.Flake)
	if err != nil {
		return nil, err
	}
	l, err := a.Store.Links(ctx, f.ID)
	return &LinkList{l}, err
}

// LinkRef names an install link.
type LinkRef struct {
	Flake string `json:"flake" jsonschema:"name of the flake"`
	ID    int64  `json:"id" jsonschema:"number of the link, see list_install_links"`
}

// RevokeLink deletes an install link.
func (a *App) RevokeLink(ctx context.Context, in LinkRef) (Done, error) {
	f, err := a.own(ctx, in.Flake)
	if err != nil {
		return Done{}, err
	}
	err = a.Store.DeleteLink(ctx, f.ID, in.ID)
	if errors.Is(err, store.ErrNotFound) {
		return Done{}, problem(NotFound, "%s has no install link %d", f.Ref(), in.ID)
	}
	return Done{fmt.Sprintf("Revoked the install link %d", in.ID)}, err
}

// Machine is what the holder of an install link may use.
type Machine struct {
	a     *App
	link  store.Link
	flake *store.Flake
	url   string
}

// Machine opens an install link by its secret code.
func (a *App) Machine(ctx context.Context, code string) (*Machine, error) {
	l, err := a.Store.LinkByDigest(ctx, secret.Digest(code))
	if errors.Is(err, store.ErrNotFound) {
		return nil, problem(NotFound, "this install link does not exist, or it has expired")
	}
	if err != nil {
		return nil, err
	}
	f, err := a.Store.FlakeByID(ctx, l.FlakeID)
	if err != nil {
		return nil, err
	}
	return &Machine{a, l, f, a.base(ctx) + "/i/" + code}, nil
}

// Script is the install script for this machine.
func (m *Machine) Script() string {
	return deploy.Script(deploy.Settings{Flake: m.url + "/flake.tar.gz", Unit: m.link.Unit, Report: m.url})
}

// WriteArchive writes the files of the flake as a tar.gz archive.
func (m *Machine) WriteArchive(ctx context.Context, w io.Writer) error {
	if m.flake.Releases == 0 {
		tree, err := m.a.draft(m.flake)
		if err != nil {
			return err
		}
		return Archive(w, m.flake.Doc.Name, tree)
	}
	r, err := m.a.Store.Release(ctx, m.flake.ID, m.link.Release)
	if err != nil {
		return err
	}
	tree, err := m.a.releaseFiles(ctx, m.flake, r)
	if err != nil {
		return err
	}
	return Archive(w, m.flake.Doc.Name, tree)
}

// Report notes how far the installation is.
func (m *Machine) Report(ctx context.Context, state, message, address string) error {
	if !slices.Contains([]string{"running", "succeeded", "failed"}, state) {
		return problem(Invalid, "unknown state %q", state)
	}
	message = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || r == utf8.RuneError {
			return ' '
		}
		return r
	}, message)
	if r := []rune(message); len(r) > 500 {
		message = string(r[:500]) + "…"
	}
	return m.a.Store.LinkProgress(ctx, m.link.ID, state, strings.TrimSpace(message), address)
}

// maxHardware is more than any hardware configuration needs.
const maxHardware = 64 << 10

// Hardware stores the hardware configuration that a machine detected. It is
// only accepted where nixplore still has a placeholder.
func (m *Machine) Hardware(ctx context.Context, text, address string) error {
	if len(text) > maxHardware || !utf8.ValidString(text) || !strings.Contains(text, "{") {
		return problem(Invalid, "this is not a hardware configuration")
	}
	if err := nixexpr.CheckExpr(text); err != nil {
		return problem(Invalid, "this is not Nix code: %s", err)
	}
	saved, err := m.a.saveHardware(ctx, m.flake.ID, m.link.Unit, text, address)
	if err == nil && !saved {
		return problem(Conflict, "the flake knows the hardware already")
	}
	return err
}

// Disks stores the names of the disks that NixOS was installed on, so that
// later updates write the boot loader to the right ones. The text has a line
// with the name in the layout and the device for each disk that changed.
func (m *Machine) Disks(ctx context.Context, text, address string) error {
	now, err := m.flake.Doc.Find(m.link.Unit)
	if err != nil || now.Disk == nil {
		return problem(Conflict, "the flake has no disk layout any more")
	}
	disks := map[string]string{}
	for i := range now.Disk.Devices {
		disks[gen.DiskName(now.Disk, i)] = ""
	}
	for _, line := range strings.Split(strings.TrimSpace(text), "\n") {
		f := strings.Fields(line)
		if len(f) != 2 {
			return problem(Invalid, "every line needs the name of a disk and its device")
		}
		if _, ok := disks[f[0]]; !ok {
			return problem(Invalid, "the layout has no disk %q", f[0])
		}
		if !strings.HasPrefix(f[1], "/dev/") {
			return problem(Invalid, "%q is not a device path", f[1])
		}
		disks[f[0]] = f[1]
	}
	if m.flake.Releases > 0 {
		// Somebody may have changed the layout, or used the link for a second
		// machine.
		r, err := m.a.Store.Release(ctx, m.flake.ID, m.link.Release)
		if err != nil {
			return err
		}
		doc, err := m.a.released(ctx, m.flake, r)
		if err != nil {
			return err
		}
		if then, err := doc.Find(m.link.Unit); err != nil || then.Disk == nil || !slices.Equal(then.Disk.Devices, now.Disk.Devices) {
			return problem(Conflict, "the disks were changed in the meantime")
		}
	}
	_, err = m.a.saveDisks(ctx, m.flake.ID, m.link.Unit, disks, address)
	return err
}

// InstallScript is the install script for a unit of a flake that everybody
// with the address can see. Without a release it follows the latest one.
func (a *App) InstallScript(ctx context.Context, f *store.Flake, unit, release string) (string, error) {
	if f.Releases == 0 {
		return "", problem(NotFound, "%s has no releases yet", f.Ref())
	}
	r, err := a.release(ctx, f, release)
	if err != nil {
		return "", err
	}
	doc, err := a.released(ctx, f, r)
	if err != nil {
		return "", err
	}
	u, err := doc.Find(unit)
	if err != nil {
		return "", problem(NotFound, "%s", err.Error())
	}
	if gen.OutputAttr(u) == "" || u.Kind == model.Module {
		return "", problem(Invalid, "%s cannot be installed", u.Ref())
	}
	x := a.access(ctx, f)
	if release != "" && release != "latest" {
		x.Flake = strings.TrimSuffix(x.Git, ".git") + "/archive/" + r.Tag() + ".tar.gz"
	}
	return deploy.Script(deploy.Settings{Flake: x.Flake, Unit: u.Ref()}), nil
}
