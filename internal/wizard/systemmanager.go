package wizard

import (
	"encoding/json"
	"fmt"

	"nixplore/internal/model"
	nx "nixplore/internal/nixexpr"
)

func unquote(value json.RawMessage) string {
	var s string
	json.Unmarshal(value, &s)
	return s
}

func init() {
	run := when("runs", "service")
	web := when("runs", "service", "static")
	register(&Wizard{
		ID: "system-manager", Title: "Other Linux", Icon: "server", Group: existing, Kind: model.SystemManager, Extends: true,
		Summary: "Packages, services and files in /etc for Ubuntu, Debian and others with system-manager, without replacing the distribution.",
		Steps: []Step{
			{ID: "computer", Title: "Computer", ShowIf: []Cond{newMachine}, Fields: []Field{
				hostField("server"),
				{ID: "distribution", Label: "Distribution", Type: Select, Default: "ubuntu", Choices: []Choice{
					{Value: "ubuntu", Label: "Ubuntu"}, {Value: "debian", Label: "Debian"},
					{Value: "other", Label: "Another one with systemd", Help: "system-manager is only tested with Ubuntu and Debian"}}},
				archField,
			}},
			{ID: "contents", Title: "Contents", Fields: []Field{
				{ID: "packages", Label: "Packages", Type: Packages, Default: []string{"git", "htop"}, Help: "Available to every user."},
				{ID: "runs", Label: "Service", Type: Select, Default: "none", Choices: []Choice{
					{Value: "none", Label: "None"},
					{Value: "service", Label: "A program", Help: "Starts with the computer and restarts when it fails"},
					{Value: "static", Label: "A static site", Help: "Files served by nginx"}}},
				{ID: "name", Label: "Short name", Type: Text, Check: "user", Default: "app", Required: true, ShowIf: run, Help: "Used for its service and its folder in /var/lib."},
				{ID: "program", Label: "Package", Type: Text, Check: "package", Required: true, ShowIf: run, Placeholder: "miniserve", Help: "A package from nixpkgs, or self#name for a package in this flake."},
				{ID: "arguments", Label: "Arguments", Type: Text, ShowIf: run, Placeholder: "--port 8000 /srv/app"},
				{ID: "port", Label: "Port it listens on", Type: Number, Check: "port", ShowIf: run, Placeholder: "8000", Help: "Leave it empty when it does not serve web pages."},
				{ID: "files", Label: "Folder", Type: Text, Check: "path", Required: true, Default: "/var/www/site", ShowIf: when("runs", "static")},
				{ID: "domain", Label: "Address", Type: Text, Check: "domain", ShowIf: web, Placeholder: "app.example.org", Help: "nginx answers requests for this name on port 80. Leave it empty to do without nginx."},
				{ID: "motd", Label: "Message after logging in", Type: Long, Advanced: true, Help: "Written to /etc/motd."},
			}},
		},
		build: buildSystemManager,
	})
}

func buildSystemManager(b *build) error {
	if !b.existing {
		b.u = b.add(model.SystemManager, b.Str("host"))
		names := map[string]string{"ubuntu": "Ubuntu", "debian": "Debian", "other": "Linux"}
		b.u.Description = names[b.Str("distribution")] + " machine"
		if arch := b.Str("arch"); arch != "" && arch != "x86_64-linux" {
			b.u.System = arch
		}
		if b.Str("distribution") == "other" {
			b.u.Set("system-manager.allowAnyDistro", true).Comment = "system-manager refuses distributions other than Ubuntu and Debian without this"
		}
	}
	u := b.u
	u.AddPackages(b.List("packages")...)
	if m := b.Str("motd"); m != "" {
		found := false
		for i := range u.Files {
			if u.Files[i].Path == "/etc/motd" {
				u.Files[i].Content, found = m+"\n", true
			}
		}
		if !found {
			u.Files = append(u.Files, model.File{Path: "/etc/motd", Content: m + "\n"})
		}
	}
	host := "services.nginx.virtualHosts." + nx.Quote(b.Str("domain"))
	switch b.Str("runs") {
	case "service":
		name := b.Str("name")
		command := "${lib.getExe " + string(b.packageRef(b.Str("program"))) + "}"
		if args := b.Str("arguments"); args != "" {
			quoted := nx.Quote(args)
			command += " " + quoted[1:len(quoted)-1]
		}
		unit := "systemd.services." + nx.AttrName(name)
		u.Set(unit+".description", name)
		u.Set(unit+".wantedBy", []string{"system-manager.target"})
		u.Set(unit+".after", []string{"network.target"})
		if p := b.Str("port"); p != "" {
			u.Set(unit+".environment.PORT", p)
		}
		u.Set(unit+".serviceConfig", raw(fmt.Sprintf(`{
  ExecStart = "%s";
  DynamicUser = true;
  StateDirectory = "%s";
  WorkingDirectory = "/var/lib/%s";
  Restart = "on-failure";
}`, command, name, name)))
		if b.Str("domain") != "" {
			if b.Str("port") == "" {
				return FieldErrors{"port": "nginx has to know the port of the program"}
			}
			u.Set(host+`.locations."/"`, map[string]any{"proxyPass": "http://127.0.0.1:" + b.Str("port"), "proxyWebsockets": true})
		}
	case "static":
		if b.Str("domain") == "" {
			return FieldErrors{"domain": "this is required"}
		}
		u.Set(host+".root", b.Str("files"))
		b.res.Next = append(b.res.Next, "Copy your files to "+b.Str("files")+" on the computer.")
	}
	if b.Str("domain") != "" {
		on(u, "services.nginx.enable", "services.nginx.recommendedProxySettings", "services.nginx.recommendedGzipSettings")
		b.res.Next = append(b.res.Next, "Stop other web servers on the computer first, only one can use port 80.")
	}
	return nil
}
