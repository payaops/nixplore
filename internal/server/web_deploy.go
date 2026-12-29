package server

import (
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"nixplore/internal/app"
	"nixplore/internal/deploy"
	"nixplore/internal/known"
	"nixplore/internal/model"
	"nixplore/internal/store"
)

func (s *Server) deployRoutes(m *http.ServeMux) {
	const d = "/{owner}/{flake}/deploy"
	s.on(m, "GET "+d, s.deployFirst)
	s.on(m, "GET "+d+"/{kind}/{name}", s.deployPage)
	s.on(m, "POST "+d+"/{kind}/{name}", s.deploy)
	s.on(m, "POST "+d+"/{kind}/{name}/look", s.deployLook)
	s.on(m, "POST "+d+"/{kind}/{name}/sizes", s.deploySizes)
	s.on(m, "POST "+d+"/{kind}/{name}/server", s.deployServer)
	s.on(m, "POST "+d+"/{kind}/{name}/link", s.deployLink)
	s.on(m, "POST "+d+"/{kind}/{name}/revoke", s.deployRevoke)
	s.on(m, "GET "+d+"/{kind}/{name}/links", s.deployLinks)
}

// unitRef is the unit that the address names.
func unitRef(r *http.Request) string { return r.PathValue("kind") + "/" + r.PathValue("name") }

// deployFirst picks a unit: the one people most likely want to install.
func (s *Server) deployFirst(w http.ResponseWriter, r *http.Request) error {
	f, err := s.flake(r, "deploy")
	if err != nil {
		return err
	}
	if len(f.Units) == 0 {
		s.flakeView(w, r, "deploy", "Deploy · "+f.Ref(), f, nil)
		return nil
	}
	first := f.Units[0].Ref
	for _, k := range model.Kinds {
		if i := slices.IndexFunc(f.Units, func(u app.UnitView) bool { return strings.HasPrefix(u.Ref, string(k)+"/") }); i >= 0 {
			first = f.Units[i].Ref
			break
		}
	}
	to := f.Base + "/deploy/" + first
	if v := r.FormValue("release"); v != "" {
		to += "?release=" + url.QueryEscape(v)
	}
	http.Redirect(w, r, to, http.StatusSeeOther)
	return nil
}

// linkBox is the list of install links. It refreshes itself while one of the
// machines may still report something.
type linkBox struct {
	At     string
	Links  []store.Link
	Active bool
}

func (s *Server) links(r *http.Request) (*linkBox, error) {
	l, err := run[*app.LinkList](s, r, "list_install_links", app.FlakeRef{Flake: ref(r)})
	if err != nil {
		return nil, err
	}
	b := &linkBox{At: "/" + ref(r) + "/deploy/" + unitRef(r), Links: l.Links}
	for _, x := range l.Links {
		b.Active = b.Active || time.Now().Before(x.Expires) && (x.State == "new" || x.State == "running")
	}
	return b, nil
}

func (s *Server) deployPage(w http.ResponseWriter, r *http.Request) error {
	f, err := s.flake(r, "deploy")
	if err != nil {
		return err
	}
	release := r.FormValue("release")
	p, err := run[*app.Plan](s, r, "plan_deployment", app.PlanRequest{Flake: ref(r), Unit: unitRef(r), Release: release})
	if x := app.Describe(err); x != nil && x.Code == app.NotFound && release != "draft" && f.Editable && slices.ContainsFunc(f.Units, func(u app.UnitView) bool { return u.Ref == unitRef(r) }) {
		// The unit is newer than the release, but nixplore can deploy it.
		q := r.URL.Query()
		q.Set("release", "draft")
		http.Redirect(w, r, f.Base+"/deploy/"+unitRef(r)+"?"+q.Encode(), http.StatusSeeOther)
		return nil
	}
	if err != nil {
		return err
	}
	d := data{"P": p, "NoLinks": release == "draft" && f.Unsaved, "At": f.Base + "/deploy/" + p.Unit, "Release": release, "Pinned": p.Release, "Images": known.Images, "Open": r.FormValue("way"), "Kind": model.Kind(r.PathValue("kind")), "Apart": s.app.Builds != nil}
	var tags []string
	for i := f.Releases; i > 0; i-- {
		tags = append(tags, fmt.Sprintf("v%d", i))
	}
	d["Tags"] = tags
	if d["Open"] == "" {
		d["Open"] = p.Best
	}
	if f.Editable && d["Kind"] == model.NixOS && app.ActorFrom(r.Context()).Allowed(store.WriteScope) {
		l, err := run[*app.CloudList](s, r, "list_clouds", data{})
		if err != nil {
			return err
		}
		d["Clouds"] = slices.DeleteFunc(l.Clouds, func(c app.Cloud) bool { return !c.Connected })
	}
	if f.Editable && r.PathValue("kind") != string(model.Module) {
		if d["Links"], err = s.links(r); err != nil {
			return err
		}
	}
	s.flakeView(w, r, "deploy", "Use "+p.Unit+" · "+f.Ref(), f, d)
	return nil
}

func login(r *http.Request) app.Login {
	return app.Login{Host: strings.TrimSpace(r.FormValue("host")), Port: number(r, "port"), SSHPassword: r.FormValue("ssh_password"), SudoPassword: r.FormValue("sudo_password")}
}

func (s *Server) deploy(w http.ResponseWriter, r *http.Request) error {
	in := app.DeployRequest{Flake: ref(r), Unit: unitRef(r), Release: r.FormValue("release"), Method: app.Method(r.FormValue("method")), Login: login(r),
		Action: r.FormValue("action"), BuildOn: r.FormValue("build_on"), Passphrase: r.FormValue("passphrase"), Confirm: r.FormValue("confirm"),
		NoRollback: r.FormValue("no_rollback") != "", Force: r.FormValue("force") != ""}
	if in.Passphrase != r.FormValue("passphrase_again") && in.Method == app.Erase {
		return &app.Problem{Code: app.Invalid, Message: "the two passphrases are different"}
	}
	for k, v := range r.PostForm {
		if name, ok := strings.CutPrefix(k, "disk."); ok && len(v) > 0 && v[0] != "" {
			if in.Disks == nil {
				in.Disks = map[string]string{}
			}
			in.Disks[name] = v[0]
		}
	}
	j, err := run[*app.JobView](s, r, "deploy", in)
	if err != nil {
		return err
	}
	return leave(w, r, fmt.Sprintf("/jobs/%d", j.ID))
}

// deploySizes shows what a provider offers for a system.
func (s *Server) deploySizes(w http.ResponseWriter, r *http.Request) error {
	p, err := run[*app.Plan](s, r, "plan_deployment", app.PlanRequest{Flake: ref(r), Unit: unitRef(r), Release: "draft"})
	if err != nil {
		return err
	}
	l, err := run[*app.SizeList](s, r, "list_server_sizes", data{"provider": r.FormValue("provider"), "system": p.System})
	if err != nil {
		return err
	}
	s.piece(w, l, "deploy-sizes")
	return nil
}

// deployServer rents a server. The box next to the price is the confirmation.
func (s *Server) deployServer(w http.ResponseWriter, r *http.Request) error {
	size, location, _ := strings.Cut(r.FormValue("size"), " ")
	if size == "" || r.FormValue("provider") != r.FormValue("sizes_of") {
		return &app.Problem{Code: app.Invalid, Message: "show the sizes and prices of the provider and choose one first"}
	}
	in := data{"flake": ref(r), "unit": unitRef(r), "provider": r.FormValue("provider"), "size": size, "location": location}
	if r.FormValue("pay") != "" {
		in["confirm"] = size
	}
	j, err := run[*app.JobView](s, r, "create_server", in)
	if err != nil {
		return err
	}
	return leave(w, r, fmt.Sprintf("/jobs/%d", j.ID))
}

// layoutDisk is a disk of a layout and the disk of the machine that fits.
type layoutDisk struct {
	app.PlanDisk
	Chosen string
}

// deployLook connects to a machine, shows what it is and asks for the rest.
func (s *Server) deployLook(w http.ResponseWriter, r *http.Request) error {
	l := login(r)
	m, err := run[*deploy.Facts](s, r, "inspect_machine", l)
	if err != nil {
		return err
	}
	p, err := run[*app.Plan](s, r, "plan_deployment", app.PlanRequest{Flake: ref(r), Unit: unitRef(r), Release: r.FormValue("release")})
	if err != nil {
		return err
	}
	d := data{"M": m, "Host": l.Host, "Password": m.Sudo == deploy.WithPassword}
	if r.FormValue("method") == string(app.Erase) {
		var disks []layoutDisk
		for _, x := range p.Disks {
			t := layoutDisk{PlanDisk: x}
			for _, there := range m.Disks {
				if there.Path == x.Device || slices.Contains(there.Links, x.Device) || len(m.Disks) == 1 {
					t.Chosen = there.Path
				}
			}
			disks = append(disks, t)
		}
		d["Erase"], d["Disks"] = true, disks
		for _, way := range p.Ways {
			if way.Method == app.Erase {
				d["Passphrase"] = slices.Contains(way.Needs, "passphrase")
			}
		}
	}
	s.piece(w, d, "deploy-machine")
	return nil
}

// deployLink creates an install link and shows its command, which is only
// possible once.
func (s *Server) deployLink(w http.ResponseWriter, r *http.Request) error {
	l, err := run[*app.LinkView](s, r, "create_install_link", app.LinkRequest{Flake: ref(r), Unit: unitRef(r), Release: r.FormValue("release"), Hours: number(r, "hours")})
	if err != nil {
		return err
	}
	box, err := s.links(r)
	if err != nil {
		return err
	}
	s.piece(w, data{"New": l, "Links": box}, "deploy-new-link")
	return nil
}

func (s *Server) deployRevoke(w http.ResponseWriter, r *http.Request) error {
	if _, err := run[app.Done](s, r, "revoke_install_link", data{"flake": ref(r), "id": number(r, "id")}); err != nil {
		return err
	}
	return s.deployLinks(w, r)
}

func (s *Server) deployLinks(w http.ResponseWriter, r *http.Request) error {
	box, err := s.links(r)
	if err != nil {
		return err
	}
	s.piece(w, box, "deploy-links")
	return nil
}
