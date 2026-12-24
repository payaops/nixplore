package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"nixplore/internal/cloud"
	"nixplore/internal/deploy"
	"nixplore/internal/gen"
	"nixplore/internal/jobs"
	"nixplore/internal/model"
	"nixplore/internal/repo"
	"nixplore/internal/runner"
	"nixplore/internal/secret"
	"nixplore/internal/store"
)

func init() {
	register(Op{Name: "list_clouds", Title: "List cloud providers", Group: "Accounts", Use: "cloud list", Account: true, Idempotent: true,
		Description: "Lists the cloud providers where nixplore can create servers, and which of them are connected."}, (*App).ListClouds)
	register(Op{Name: "connect_cloud", Title: "Connect a cloud provider", Group: "Accounts", Use: "cloud connect PROVIDER", Scope: store.WriteScope, Account: true, Open: true,
		Description: "Connects your account at a cloud provider with an API token from there, so that nixplore can create servers in it when you ask for one. You pay the provider."}, (*App).ConnectCloud)
	register(Op{Name: "disconnect_cloud", Title: "Disconnect a cloud provider", Group: "Accounts", Use: "cloud disconnect PROVIDER", Scope: store.WriteScope, Account: true, Destructive: true,
		Description: "Forgets the token of a cloud provider. Servers there keep running and cost money until you delete them."}, (*App).DisconnectCloud)
	register(Op{Name: "list_server_sizes", Title: "List sizes of servers", Group: "Deployment", Use: "cloud sizes PROVIDER", Scope: store.BuildScope, Idempotent: true, Open: true,
		Description: "Lists the servers that a connected cloud provider offers right now, with their locations and prices, the cheapest first."}, (*App).ListServerSizes)
	register(Op{Name: "create_server", Title: "Create a server in the cloud", Group: "Deployment", Use: "cloud create FLAKE [UNIT]", Scope: store.BuildScope, Open: true,
		Description: "Rents a new server in the connected account of a cloud provider and installs a NixOS system from the current state of the flake on it. This costs money every month until the " +
			"server is deleted: without confirm nothing is created and the message says the price. Ask the person before you confirm. The flake is adapted to the provider when " +
			"that is necessary. When the installation fails, the server is deleted again. Returns a job."}, (*App).CreateServer)
	register(Op{Name: "list_servers", Title: "List your servers", Group: "Deployment", Use: "cloud servers", Scope: store.WriteScope, Idempotent: true,
		Description: "Lists the servers that were created for you at cloud providers, with their addresses and prices. Changes are deployed to them with the method ssh."}, (*App).ListServers)
	register(Op{Name: "delete_server", Title: "Delete a server", Group: "Deployment", Use: "cloud delete NAME", Scope: store.BuildScope, Destructive: true, Open: true,
		Description: "Deletes a server at its cloud provider with everything on it."}, (*App).DeleteServer)
}

// Cloud is a provider and whether it is connected.
type Cloud struct {
	Provider    cloud.ID `json:"provider"`
	Title       string   `json:"title"`
	Connected   bool     `json:"connected"`
	TokenPage   string   `json:"token_page" jsonschema:"where to create a token"`
	TokenRights string   `json:"token_rights" jsonschema:"what the token has to allow"`
}

// CloudList has an entry for every provider.
type CloudList struct {
	Clouds []Cloud `json:"clouds"`
}

func (a *App) cloud(id cloud.ID) (cloud.Provider, error) {
	if p, ok := cloud.Find(a.Clouds, id); ok {
		return p, nil
	}
	return nil, &Problem{Code: Invalid, Message: "the provider has to be hetzner or digitalocean", Fields: map[string]string{"provider": "hetzner or digitalocean"}}
}

// ListClouds lists the providers.
func (a *App) ListClouds(ctx context.Context, _ none) (*CloudList, error) {
	out := &CloudList{}
	for _, p := range a.Clouds {
		x := p.About()
		_, err := a.Store.CloudToken(ctx, ActorFrom(ctx).User.ID, string(x.ID))
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return nil, err
		}
		out.Clouds = append(out.Clouds, Cloud{x.ID, x.Title, err == nil, x.TokenPage, x.TokenRights})
	}
	return out, nil
}

// CloudRequest connects a provider.
type CloudRequest struct {
	Provider cloud.ID `json:"provider" jsonschema:"hetzner or digitalocean"`
	Token    string   `json:"token,omitempty" jsonschema:"API token of the provider that may create and delete servers; @file or @- keeps it out of the history of the shell"`
}

// ConnectCloud connects a provider.
func (a *App) ConnectCloud(ctx context.Context, in CloudRequest) (*Cloud, error) {
	p, err := a.cloud(in.Provider)
	if err != nil {
		return nil, err
	}
	x := p.About()
	in.Token = strings.TrimSpace(in.Token)
	if in.Token == "" || strings.ContainsFunc(in.Token, func(r rune) bool { return r <= ' ' || r > '~' }) {
		return nil, &Problem{Code: Invalid, Message: "an API token of " + x.Title + " is needed. Create one with " + x.TokenRights + " at " + x.TokenPage, Fields: map[string]string{"token": "required"}}
	}
	if _, err := p.Sizes(ctx, in.Token); err != nil {
		return nil, cloudError(p, err)
	}
	if err := a.Store.ConnectCloud(ctx, ActorFrom(ctx).User.ID, string(x.ID), in.Token); err != nil {
		return nil, err
	}
	return &Cloud{x.ID, x.Title, true, x.TokenPage, x.TokenRights}, nil
}

// CloudRef names a provider.
type CloudRef struct {
	Provider cloud.ID `json:"provider" jsonschema:"hetzner or digitalocean"`
}

// DisconnectCloud forgets a provider.
func (a *App) DisconnectCloud(ctx context.Context, in CloudRef) (Done, error) {
	p, err := a.cloud(in.Provider)
	if err != nil {
		return Done{}, err
	}
	user := ActorFrom(ctx).User.ID
	err = a.Store.DisconnectCloud(ctx, user, string(in.Provider))
	if errors.Is(err, store.ErrNotFound) {
		return Done{}, problem(NotFound, "%s is not connected", p.About().Title)
	} else if err != nil {
		return Done{}, err
	}
	text := "Disconnected " + p.About().Title
	l, err := a.Store.Servers(ctx, user)
	if slices.ContainsFunc(l, func(s store.Server) bool { return s.Provider == string(in.Provider) }) {
		text += ". Your servers there keep running and cost money, delete them on the website of the provider when you do not need them"
	}
	return Done{text}, err
}

func cloudError(p cloud.Provider, err error) error {
	x := p.About()
	switch {
	case err == nil, errors.Is(err, context.Canceled):
		return err
	case errors.Is(err, cloud.ErrLogin):
		return problem(Failed, "%s refuses the token: it is wrong, or was deleted there. It needs %s. Connect the provider again with a new one", x.Title, x.TokenRights)
	}
	return problem(Failed, "%s", err)
}

// provider returns a connected provider with the token of the actor.
func (a *App) provider(ctx context.Context, id cloud.ID) (cloud.Provider, string, error) {
	p, err := a.cloud(id)
	if err != nil {
		return nil, "", err
	}
	token, err := a.Store.CloudToken(ctx, ActorFrom(ctx).User.ID, string(id))
	if errors.Is(err, store.ErrNotFound) {
		return nil, "", problem(Rejected, "%s is not connected. Connect it in the settings of the website, or with: nixplore cloud connect %s", p.About().Title, id)
	}
	return p, token, err
}

// SizesRequest selects sizes.
type SizesRequest struct {
	Provider cloud.ID `json:"provider" jsonschema:"hetzner or digitalocean"`
	System   string   `json:"system,omitempty" jsonschema:"only for this platform, such as x86_64-linux"`
	Location string   `json:"location,omitempty" jsonschema:"only in this location"`
	Limit    int      `json:"limit,omitempty" jsonschema:"at most this many, 30 by default"`
}

// SizeList lists sizes.
type SizeList struct {
	Provider cloud.ID     `json:"provider"`
	Sizes    []cloud.Size `json:"sizes"`
}

// minServer is the memory that the installer needs.
const minServer = 1800

// ListServerSizes lists what a provider offers.
func (a *App) ListServerSizes(ctx context.Context, in SizesRequest) (*SizeList, error) {
	p, token, err := a.provider(ctx, in.Provider)
	if err != nil {
		return nil, err
	}
	l, err := p.Sizes(ctx, token)
	if err != nil {
		return nil, cloudError(p, err)
	}
	l = slices.DeleteFunc(l, func(s cloud.Size) bool {
		_, here := s.Offer(in.Location)
		return s.MemoryMiB < minServer || !here || in.System != "" && s.System != in.System
	})
	if in.Limit <= 0 {
		in.Limit = 30
	}
	return &SizeList{in.Provider, l[:min(len(l), in.Limit)]}, nil
}

// ServerRequest describes a server to create.
type ServerRequest struct {
	Flake    string   `json:"flake" jsonschema:"name of the flake"`
	Unit     string   `json:"unit,omitempty" jsonschema:"NixOS system, such as nixos/web; may be left out when there is only one"`
	Provider cloud.ID `json:"provider" jsonschema:"hetzner or digitalocean"`
	Size     string   `json:"size,omitempty" jsonschema:"size of the server, see list_server_sizes; the cheapest one that fits by default"`
	Location string   `json:"location,omitempty" jsonschema:"where the server is; the cheapest location by default"`
	Confirm  string   `json:"confirm,omitempty" jsonschema:"repeat the size to confirm that you will pay for the server"`
}

var notInNames = regexp.MustCompile(`[^a-z0-9]+`)

// CreateServer rents a server and installs a system on it.
func (a *App) CreateServer(ctx context.Context, in ServerRequest) (*JobView, error) {
	f, err := a.own(ctx, in.Flake)
	if err != nil {
		return nil, err
	}
	u, err := pick(f.Doc, in.Unit, func(u *model.Unit) bool { return u.Kind == model.NixOS })
	if err != nil {
		return nil, err
	}
	if err := a.rentable(ctx, f.Doc, u); err != nil {
		return nil, err
	}
	p, token, err := a.provider(ctx, in.Provider)
	if err != nil {
		return nil, err
	}
	about := p.About()
	sizes, err := p.Sizes(ctx, token)
	if err != nil {
		return nil, cloudError(p, err)
	}
	size, offer, err := chooseSize(about, sizes, gen.System(f.Doc, u), in.Size, in.Location)
	if err != nil {
		return nil, err
	}
	changes := cloudChanges(u, about)
	if in.Confirm != size.ID {
		text := fmt.Sprintf("This rents the server %s at %s in %s, with %d cores, %.0f GiB of memory and %d GB of disk, for about %s until you delete it.",
			size.ID, about.Title, offer.Location, size.Cores, float64(size.MemoryMiB)/1024, size.DiskGB, offer.Price())
		if len(changes) > 0 {
			text += " The disk, hardware and network settings of " + u.Ref() + " are adapted to it."
		}
		return nil, &Problem{Code: Invalid, Message: text + fmt.Sprintf(" Repeat %q in confirm to go on", size.ID), Fields: map[string]string{"confirm": "required"}}
	}
	if len(changes) > 0 {
		next, _, err := f.Doc.Apply(changes)
		if err != nil {
			return nil, err
		}
		if _, err := a.save(ctx, f, next, "Prepared "+u.Ref()+" for a server at "+about.Title, false); err != nil {
			return nil, err
		}
		if f, err = a.own(ctx, in.Flake); err != nil {
			return nil, err
		}
	}
	line, err := a.pipeline(ctx, f, LevelEval, []string{u.Ref()})
	if err != nil {
		return nil, err
	}
	base := strings.Trim(notInNames.ReplaceAllString(strings.ToLower(u.Name), "-"), "-")
	s := store.Server{UserID: ActorFrom(ctx).User.ID, FlakeID: f.ID, Unit: u.Ref(), Provider: string(in.Provider), Size: size.ID, Location: offer.Location, Price: offer.Price(), State: "creating",
		Name: strings.Trim(base[:min(len(base), 40)]+"-"+secret.Digest(secret.Token(""))[:6], "-")}
	line.rented = true
	steps := append(line.steps(), store.Step{ID: "rent", Title: "Create the server " + s.Name}, store.Step{ID: "install", Title: "Install NixOS"}, store.Step{ID: "confirm", Title: "Wait for the first start"})
	return a.start(ctx, jobs.Spec{Flake: f.ID, Builds: true, Kind: "deploy", Title: fmt.Sprintf("Create a server for %s at %s", u.Name, about.Title), Steps: steps}, func(ctx context.Context, r *jobs.Run) (any, error) {
		defer line.close()
		// A flake with mistakes must not cost anything.
		if err := line.do(ctx, r); err != nil {
			return nil, err
		}
		n := &rental{a: a, p: p, token: token, line: line, server: s}
		return n.install(ctx, r)
	})
}

// rentable reports why a system cannot be installed on a rented server.
func (a *App) rentable(ctx context.Context, doc *model.Flake, u *model.Unit) error {
	switch {
	case u.Kind != model.NixOS:
		return problem(Invalid, "only NixOS systems can be installed on a server, %s is something else", u.Ref())
	case !strings.HasSuffix(gen.System(doc, u), "-linux"):
		return problem(Invalid, "%s is made for %s, but servers run Linux", u.Ref(), gen.System(doc, u))
	case u.Disk != nil && len(u.Disk.Devices) > 1:
		return problem(Rejected, "%s has a layout for %d disks, but a rented server has one. Choose a layout with a single disk", u.Ref(), len(u.Disk.Devices))
	case u.Disk != nil && u.Disk.Encrypt:
		return problem(Rejected, "the disk of %s is encrypted, so somebody would have to enter the passphrase in the console of the provider after every start. Switch the encryption off, or create a server yourself and use the method erase", u.Ref())
	case u.HardwareConfig != "":
		return &Problem{Code: Rejected, Message: u.Ref() + " has the hardware of another machine. Make a copy of it for the new server, or let the hardware be detected again", Unit: u.Ref(),
			Changes: []model.Change{patchUnit(u, map[string]any{"hardware_config": "", "detect_hardware": true})}}
	}
	for _, x := range a.Findings(ctx, doc) {
		if x.Code == "no-login" && x.Unit == u.Ref() {
			return problem(Rejected, "nobody could log in to the server, because no account of %s has a password or an SSH key. Add your public key to users.users.NAME.openssh.authorizedKeys.keys first", u.Ref())
		}
	}
	return nil
}

func patchUnit(u *model.Unit, patch map[string]any) model.Change {
	data, _ := json.Marshal(patch)
	return model.Change{Do: "patch_unit", Unit: u.Ref(), Patch: data}
}

// cloudChanges adapts a system to a provider.
func cloudChanges(u *model.Unit, about cloud.About) []model.Change {
	var out []model.Change
	patch := map[string]any{}
	switch {
	case u.Disk == nil:
		patch["disk"] = map[string]any{"devices": []string{"/dev/sda"}, "filesystem": "ext4", "firmware": "hybrid"}
	case u.Disk.Custom == "" && u.Disk.Firmware != "hybrid":
		patch["disk"] = map[string]any{"firmware": "hybrid"} // providers differ
	}
	if !u.DetectHardware {
		patch["detect_hardware"] = true
	}
	if len(patch) > 0 {
		out = append(out, patchUnit(u, patch))
	}
	set := func(path string, value any) {
		if u.Option(path) == nil {
			data, _ := json.Marshal(value)
			out = append(out, model.Change{Do: "set_option", Unit: u.Ref(), Path: path, Value: data})
		}
	}
	if u.Option("services.openssh") == nil && !u.Enabled("services.openssh.enable") {
		set("services.openssh.enable", true)
	}
	if about.StaticNetwork {
		// The address comes from the provider with cloud-init, not over DHCP.
		set("networking.useDHCP", false)
		set("services.cloud-init.enable", true)
		set("services.cloud-init.network.enable", true)
		set("services.cloud-init.settings.datasource_list", []string{"ConfigDrive", "DigitalOcean"})
		set("services.cloud-init.settings.preserve_hostname", true)
	}
	return out
}

func chooseSize(about cloud.About, sizes []cloud.Size, system, size, location string) (cloud.Size, cloud.Offer, error) {
	var best cloud.Size
	var offer cloud.Offer
	known := false
	for _, s := range sizes {
		if size != "" && s.ID != size {
			continue
		}
		known = true
		if s.System != system || s.MemoryMiB < minServer {
			if size == "" {
				continue
			}
			if s.System != system {
				return s, offer, problem(Invalid, "%s is a server for %s, but the configuration is made for %s", size, s.System, system)
			}
			return s, offer, problem(Invalid, "%s has too little memory, the installation needs 2 GiB", size)
		}
		if o, ok := s.Offer(location); ok && (best.ID == "" || o.Monthly < offer.Monthly) {
			best, offer = s, o
		}
	}
	switch {
	case best.ID != "":
		return best, offer, nil
	case size != "" && !known:
		return best, offer, &Problem{Code: Invalid, Message: fmt.Sprintf("%s does not offer the size %q right now, see: nixplore cloud sizes %s", about.Title, size, about.ID), Fields: map[string]string{"size": "not available"}}
	case location != "":
		return best, offer, &Problem{Code: Invalid, Message: fmt.Sprintf("%s has no such server in %q right now", about.Title, location), Fields: map[string]string{"location": "not available"}}
	}
	return best, offer, problem(Failed, "%s has no server for %s right now", about.Title, system)
}

// rental is a server while it is being set up.
type rental struct {
	a      *App
	p      cloud.Provider
	token  string
	line   *pipeline
	server store.Server
}

func (n *rental) save(ctx context.Context, state string) error {
	n.server.State = state
	return n.a.Store.UpdateServer(context.WithoutCancel(ctx), n.server)
}

func (n *rental) install(ctx context.Context, r *jobs.Run) (any, error) {
	var conn *deploy.Conn
	var facts *deploy.Facts
	installed := false
	defer func() {
		if conn != nil {
			conn.Close()
		}
	}()
	err := r.Do(ctx, "rent", func(log func(string)) (string, error) {
		var err error
		if conn, err = n.rent(ctx, log); err != nil {
			return "", err
		}
		if facts, err = conn.Facts(ctx); err != nil {
			return "", err
		}
		return n.server.Address, nil
	})
	host := "root@" + n.server.Address
	u := n.line.units[0]
	if err == nil {
		err = r.Do(ctx, "install", func(log func(string)) (string, error) {
			if err := boots(u.Disk, facts, host); err != nil {
				return "", err
			}
			given := map[string]string{}
			if len(facts.Disks) == 1 && len(u.Disk.Devices) == 1 {
				given[gen.DiskName(u.Disk, 0)] = facts.Disks[0].Path
			}
			disks, err := chooseDisks(u, facts, given)
			if err != nil {
				return "", err
			}
			n.save(ctx, "installing")
			note, err := n.line.anywhere(ctx, DeployRequest{Login: Login{Host: host}}, host, disks, false, 22, ActorFrom(ctx), log)
			installed = err == nil
			return note, err
		})
	}
	if err != nil && !installed {
		if gone := n.giveBack(); gone != nil {
			d := *Describe(err)
			d.Message += ". The server " + n.server.Name + " could not be deleted and may cost money, delete it at " + n.p.About().Title
			return nil, &d
		}
		return nil, err
	}
	err = r.Do(ctx, "confirm", func(log func(string)) (string, error) {
		return waitForSSH(ctx, n.server.Address, sshPort(u), "The server still exists and costs money. Look at it in the console of the provider, or delete it with: nixplore cloud delete "+n.server.Name, log)
	})
	if err != nil {
		n.save(ctx, "failed")
		return nil, err
	}
	return &Deployment{Flake: n.line.f.Ref(), Release: n.line.tag(), Unit: u.Ref(), Host: n.server.Address,
		Note: fmt.Sprintf("The server %s costs about %s until you delete it.", n.server.Name, n.server.Price)}, n.save(ctx, "ready")
}

// rent creates the server and logs in to it.
func (n *rental) rent(ctx context.Context, log func(string)) (*deploy.Conn, error) {
	key, public, err := n.a.identity(ActorFrom(ctx).User)
	if err != nil {
		return nil, err
	}
	hostKey, hostPublic, err := repo.NewKey("nixplore")
	if err != nil {
		return nil, err
	}
	if n.server, err = n.a.Store.AddServer(ctx, n.server); err != nil {
		return nil, err
	}
	// The answer matters even when the job is cancelled meanwhile.
	limited, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
	s, err := n.p.Create(limited, n.token, cloud.Request{Name: n.server.Name, Size: n.server.Size, Location: n.server.Location, Script: cloud.Script(hostKey, hostPublic, public), Tag: n.server.Name})
	cancel()
	if err != nil {
		return nil, cloudError(n.p, err)
	}
	n.server.External = s.ID
	if err := n.save(ctx, "creating"); err != nil {
		return nil, err
	}
	conn, err := runner.Reach(ctx, n.p, n.token, s, hostPublic, deploy.Host{Key: key, KnownHosts: filepath.Join(n.a.Dir, "known_hosts")}, log)
	if err != nil {
		return nil, err
	}
	_, n.server.Address, _ = deploy.Split(conn.Host.Address)
	return conn, n.save(ctx, "creating")
}

// giveBack deletes a server that is of no use.
func (n *rental) giveBack() error {
	if n.server.ID == 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	err := n.a.removeServer(ctx, n.p, n.token, n.server)
	for err != nil && sleep(ctx, 5*time.Second) == nil {
		err = n.a.removeServer(ctx, n.p, n.token, n.server)
	}
	if err != nil {
		n.save(context.Background(), "failed")
	}
	return err
}

// removeServer deletes a server at the provider and here. When its number is
// not known, because nixplore was stopped at the wrong moment, it is found by
// its tag.
func (a *App) removeServer(ctx context.Context, p cloud.Provider, token string, s store.Server) error {
	ids := []string{s.External}
	if s.External == "" {
		l, err := p.List(ctx, token, s.Name)
		if err != nil {
			return err
		}
		ids = nil
		for _, x := range l {
			ids = append(ids, x.ID)
		}
	}
	for _, id := range ids {
		if err := p.Delete(ctx, token, id); err != nil {
			return err
		}
	}
	return a.Store.DeleteServer(ctx, s.ID)
}

// ServerList lists servers.
type ServerList struct {
	Servers []store.Server `json:"servers"`
}

// ListServers lists the servers of the account.
func (a *App) ListServers(ctx context.Context, _ none) (*ServerList, error) {
	l, err := a.Store.Servers(ctx, ActorFrom(ctx).User.ID)
	return &ServerList{l}, err
}

// ServerRef names a server.
type ServerRef struct {
	Name string `json:"name" jsonschema:"name of the server, see list_servers"`
	Keep bool   `json:"keep,omitempty" jsonschema:"only forget the server here; it keeps running at the provider"`
}

// DeleteServer deletes a server.
func (a *App) DeleteServer(ctx context.Context, in ServerRef) (Done, error) {
	s, err := a.Store.Server(ctx, ActorFrom(ctx).User.ID, in.Name)
	if errors.Is(err, store.ErrNotFound) {
		return Done{}, problem(NotFound, "you have no server %s", in.Name)
	} else if err != nil {
		return Done{}, err
	}
	if in.Keep {
		return Done{"Forgot " + s.Name + ". It keeps running and costs money"}, a.Store.DeleteServer(ctx, s.ID)
	}
	p, token, err := a.provider(ctx, cloud.ID(s.Provider))
	if err != nil {
		return Done{}, err
	}
	return Done{"Deleted " + s.Name}, cloudError(p, a.removeServer(ctx, p, token, s))
}
