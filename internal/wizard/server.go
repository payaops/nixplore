package wizard

import (
	"cmp"
	"slices"

	"nixplore/internal/model"
)

// service is something the server wizard can set up.
type service struct {
	Choice
	enable func(b *build)
}

func svc(value, label, group, help string, enable func(*build)) service {
	return service{Choice{Value: value, Label: label, Group: group, Help: help}, enable}
}

const (
	sContainers = "Containers & virtual machines"
	sDatabases  = "Databases"
	sNetwork    = "Network"
	sFiles      = "Files"
	sWatch      = "Monitoring"
)

var services = []service{
	svc("docker", "Docker", sContainers, "", func(b *build) {
		on(b.u, "virtualisation.docker.enable", "virtualisation.docker.autoPrune.enable")
		b.groups("docker")
	}),
	svc("podman", "Podman", sContainers, "Containers without a daemon", func(b *build) {
		on(b.u, "virtualisation.podman.enable", "virtualisation.podman.autoPrune.enable", "virtualisation.podman.defaultNetwork.settings.dns_enabled")
		b.u.AddPackages("podman-compose")
	}),
	svc("k3s", "k3s", sContainers, "Small Kubernetes on one machine", func(b *build) {
		on(b.u, "services.k3s.enable")
		b.u.Set("services.k3s.role", "server")
		b.u.AddPackages("kubectl", "kubernetes-helm")
	}),
	svc("incus", "Incus", sContainers, "System containers and virtual machines", func(b *build) {
		on(b.u, "virtualisation.incus.enable", "networking.nftables.enable")
		extend(b.u, "networking.firewall.trustedInterfaces", "incusbr0")
		b.groups("incus-admin")
	}),
	svc("libvirt", "KVM with libvirt", sContainers, "", func(b *build) {
		on(b.u, "virtualisation.libvirtd.enable")
		b.groups("libvirtd")
	}),

	svc("postgresql", "PostgreSQL", sDatabases, "With daily dumps to /var/backup/postgresql", func(b *build) {
		on(b.u, "services.postgresql.enable", "services.postgresqlBackup.enable")
	}),
	svc("mysql", "MariaDB", sDatabases, "With daily dumps to /var/backup/mysql", func(b *build) {
		on(b.u, "services.mysql.enable")
		b.u.Set("services.mysql.package", pkg("mariadb"))
	}),
	svc("redis", "Valkey", sDatabases, "Fast key-value store, speaks the Redis protocol", func(b *build) {
		b.u.Set("services.redis.package", pkg("valkey"))
		on(b.u, "services.redis.servers.main.enable")
		b.u.Set("services.redis.servers.main.port", 6379)
	}),

	svc("tailscale", "Tailscale", sNetwork, "Reach the server from anywhere without opening ports", func(b *build) {
		on(b.u, "services.tailscale.enable")
		b.u.Set("services.tailscale.useRoutingFeatures", "server")
		b.res.Next = append(b.res.Next, "Run `sudo tailscale up` on the server to join your network.")
	}),
	svc("adguard", "AdGuard Home", sNetwork, "Blocks advertising for your whole network. Setup on port 3000", func(b *build) {
		on(b.u, "services.adguardhome.enable", "services.adguardhome.openFirewall")
		extend(b.u, "networking.firewall.allowedUDPPorts", 53)
		open(b.u, 53)
	}),

	svc("samba", "Samba", sFiles, "Shares /srv/share with Windows, macOS and Linux", func(b *build) {
		on(b.u, "services.samba.enable", "services.samba.openFirewall", "services.samba-wsdd.enable", "services.samba-wsdd.openFirewall")
		b.u.Set("services.samba.settings", map[string]any{
			"global": map[string]any{"security": "user", "map to guest": "never"},
			"share":  map[string]any{"path": "/srv/share", "browseable": "yes", "read only": "no", "valid users": "@users"},
		})
		b.shared("/srv/share", "2775")
		b.res.Next = append(b.res.Next, "Give everyone who may use the share a Samba password: `sudo smbpasswd -a "+cmp.Or(b.Str("user"), "NAME")+"` on the server.")
	}),
	svc("nfs", "NFS", sFiles, "Shares /srv/share with Linux computers in private networks", func(b *build) {
		on(b.u, "services.nfs.server.enable")
		b.u.Set("services.nfs.server.exports", "/srv/share 10.0.0.0/8(rw) 172.16.0.0/12(rw) 192.168.0.0/16(rw)\n")
		open(b.u, 2049)
		b.shared("/srv/share", "2775")
	}),
	svc("syncthing", "Syncthing", sFiles, "Keeps folders in sync between devices", func(b *build) {
		on(b.u, "services.syncthing.enable", "services.syncthing.openDefaultPorts")
	}),

	svc("cockpit", "Cockpit", sWatch, "Manage the server in a browser, on port 9090", func(b *build) {
		on(b.u, "services.cockpit.enable", "services.cockpit.openFirewall")
	}),
	svc("netdata", "Netdata", sWatch, "Live graphs of everything, on http://localhost:19999", func(b *build) {
		on(b.u, "services.netdata.enable")
	}),
	svc("prometheus", "Prometheus", sWatch, "Collects metrics of this machine on http://localhost:9095", func(b *build) { b.prometheus() }),
}

// prometheus records metrics of the machine.
func (b *build) prometheus() {
	on(b.u, "services.prometheus.enable", "services.prometheus.exporters.node.enable")
	b.u.Set("services.prometheus.listenAddress", "127.0.0.1")
	b.u.Set("services.prometheus.port", 9095)
	b.u.Set("services.prometheus.exporters.node.listenAddress", "127.0.0.1")
	b.u.Set("services.prometheus.scrapeConfigs", []any{map[string]any{
		"job_name": "node", "static_configs": []any{map[string]any{"targets": []string{"127.0.0.1:9100"}}}}})
}

func serviceChoices() []Choice {
	var out []Choice
	for _, s := range services {
		out = append(out, s.Choice)
	}
	return out
}

// protection lists what keeps a server healthy.
var protection = Field{ID: "care", Label: "Upkeep", Type: Multi, Default: []string{"fail2ban", "backup"}, Choices: []Choice{
	{Value: "fail2ban", Label: "Block attackers", Help: "Bans addresses that keep guessing passwords, with fail2ban"},
	{Value: "backup", Label: "Dump databases every night", Help: "To /var/backup. Copy them to another machine"},
	{Value: "firmware", Label: "Firmware updates", Help: "For physical servers, through the Linux Vendor Firmware Service"},
}}

// caretaking applies the upkeep answers. It runs last, when the databases are
// known.
func (b *build) caretaking() {
	u := b.u
	if b.Has("care", "fail2ban") {
		on(u, "services.fail2ban.enable", "services.fail2ban.bantime-increment.enable")
	}
	if b.Has("care", "firmware") {
		on(u, "services.fwupd.enable")
	}
	if b.Has("care", "backup") {
		if u.Enabled("services.postgresql.enable") {
			on(u, "services.postgresqlBackup.enable")
		}
		if o := u.Option("services.mysql.ensureDatabases"); o != nil && u.Enabled("services.mysql.enable") {
			on(u, "services.mysqlBackup.enable")
			u.Set("services.mysqlBackup.databases", o.Value)
		}
	}
}

// serverBase creates a machine that is managed over the network.
func (b *build) serverBase(description string) *model.Unit {
	u := b.machine()
	if b.existing {
		return u
	}
	u.Description = description
	b.sshd()
	b.maintenance()
	u.AddPackages("git", "htop")
	switch {
	case len(b.List("ssh_keys")) == 0 && b.Str("password") == "":
		b.res.Next = append(b.res.Next, "Nobody can log in yet. Add an SSH key or a password to the account "+b.Str("user")+".")
	case b.Str("password") == "":
		// With only a key there is no password to type for sudo.
		b.u.Set("security.sudo.wheelNeedsPassword", false).Comment = "The administrator logs in with an SSH key and has no password"
	}
	return u
}

func addressStep() Step {
	fixed := when("network", "static")
	return Step{ID: "network", Title: "Network", ShowIf: []Cond{newMachine}, Fields: []Field{
		{ID: "network", Label: "IP address", Type: Select, Default: "dhcp", Advanced: true, Choices: []Choice{
			{Value: "dhcp", Label: "Automatic", Help: "From your router or cloud provider"},
			{Value: "static", Label: "Fixed address"},
		}},
		{ID: "address", Label: "Address", Type: Text, Check: "cidr", Required: true, Placeholder: "192.0.2.10/24", ShowIf: fixed},
		{ID: "gateway", Label: "Gateway", Type: Text, Check: "ip", Required: true, Placeholder: "192.0.2.1", ShowIf: fixed},
		{ID: "dns", Label: "DNS servers", Type: Lines, Check: "ip", Default: []string{"9.9.9.9", "1.1.1.1"}, ShowIf: fixed},
	}}
}

func (b *build) network() {
	if b.existing || b.Str("network") != "static" {
		return
	}
	u := b.u
	on(u, "systemd.network.enable")
	u.Set("networking.useDHCP", false)
	u.Set("systemd.network.networks.\"10-lan\"", map[string]any{
		"matchConfig": map[string]any{"Type": "ether"},
		"address":     []string{b.Str("address")},
		"gateway":     []string{b.Str("gateway")},
		"dns":         b.List("dns"),
		"linkConfig":  map[string]any{"RequiredForOnline": "routable"},
	})
}

func init() {
	register(&Wizard{
		ID: "server", Title: "Server", Icon: "server", Group: whole, Kind: model.NixOS, Extends: true,
		Summary: "NixOS without a desktop: SSH, containers, databases, file sharing and monitoring.",
		Steps: []Step{
			{ID: "server", Title: "Server", Fields: []Field{
				{ID: "services", Label: "What should it run?", Type: Multi, Choices: serviceChoices(),
					Help: "Choose nothing for a minimal server. The web application wizard adds sites to it later."},
				{ID: "packages", Label: "More packages", Type: Packages, Help: "Anything from nixpkgs."},
				protection,
			}},
			{ID: "computer", Title: "Computer", ShowIf: []Cond{newMachine}, Fields: []Field{
				hostField("server"),
				{ID: "hardware", Label: "Model", Type: Hardware, Advanced: true, Help: "Optional settings from nixos-hardware."},
				archField,
			}},
			userStep(true),
			addressStep(),
			regionStep(),
			diskStep(true),
		},
		build: func(b *build) error {
			u := b.serverBase("Server")
			b.network()
			if h := b.Str("hardware"); h != "" {
				u.AddImport("nixos-hardware#" + h)
			}
			for _, s := range services {
				if slices.Contains(b.List("services"), s.Value) {
					s.enable(b)
				}
			}
			u.AddPackages(b.List("packages")...)
			b.caretaking()
			return nil
		},
	})
}
