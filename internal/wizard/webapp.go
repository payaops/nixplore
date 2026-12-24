package wizard

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"nixplore/internal/model"
	nx "nixplore/internal/nixexpr"
)

// Ways to run an application that is not in the list.
var ownApps = []Choice{
	{Value: "service", Label: "A program", Group: wOwn, Help: "A server from nixpkgs or from this flake, started by systemd"},
	{Value: "container", Label: "A container", Group: wOwn, Help: "An image from Docker Hub, GitHub or another registry"},
	{Value: "php", Label: "A PHP application", Group: wOwn, Help: "Laravel, Symfony or plain PHP files"},
	{Value: "static", Label: "A static site", Group: wOwn, Help: "HTML files, or a package that builds them"},
}

func isOwn(id string) bool {
	return slices.ContainsFunc(ownApps, func(c Choice) bool { return c.Value == id })
}

func findApp(id string) *webApp {
	for i := range webApps {
		if webApps[i].Value == id {
			return &webApps[i]
		}
	}
	return nil
}

// withServer lists the applications that work with a web server.
func withServer(server string) []Cond {
	ids := []string{}
	for _, c := range ownApps {
		ids = append(ids, c.Value)
	}
	for _, a := range webApps {
		if len(a.servers) == 0 || slices.Contains(a.servers, server) {
			ids = append(ids, a.Value)
		}
	}
	return when("app", ids...)
}

// withDatabase lists the applications that can use a database.
func withDatabase(db string) []Cond {
	var ids []string
	if db != "sqlite" {
		ids = append(ids, "service", "container", "php")
	}
	for _, a := range webApps {
		if slices.Contains(a.databases, db) {
			ids = append(ids, a.Value)
		}
	}
	return when("app", ids...)
}

func init() {
	var choices []Choice
	stores := []string{"service", "container", "php"} // applications that ask for a database
	for _, a := range webApps {
		choices = append(choices, a.Choice)
		if len(a.databases) > 0 {
			stores = append(stores, a.Value)
		}
	}
	choices = append(choices, ownApps...)
	run := when("app", "service", "container")
	register(&Wizard{
		ID: "webapp", Title: "Web application", Icon: "globe", Group: whole, Kind: model.NixOS, Extends: true,
		Summary: "Nextcloud, Forgejo, Immich or your own application behind nginx, Caddy or Apache, with a database and HTTPS.",
		Steps: []Step{
			{ID: "app", Title: "Application", Fields: []Field{
				{ID: "app", Label: "What do you want to host?", Type: Select, Default: "nextcloud", Choices: choices},
				{ID: "database", Label: "Database", Type: Select, Default: "postgresql", ShowIf: when("app", stores...), Choices: []Choice{
					{Value: "postgresql", Label: "PostgreSQL", Help: "Recommended", ShowIf: withDatabase("postgresql")},
					{Value: "mysql", Label: "MariaDB", Help: "Compatible with MySQL", ShowIf: withDatabase("mysql")},
					{Value: "sqlite", Label: "SQLite", Help: "A single file, fine for a few people", ShowIf: withDatabase("sqlite")},
					{Value: "none", Label: "None", ShowIf: when("app", "service", "container", "php")},
				}},
			}},
			{ID: "own", Title: "Your application", ShowIf: when("app", "service", "container", "php", "static"), Fields: []Field{
				{ID: "name", Label: "Short name", Type: Text, Check: "user", Default: "app", Required: true, Help: "Used for its account, database and service."},
				{ID: "program", Label: "Package", Type: Text, Check: "package", Required: true, ShowIf: when("app", "service"), Placeholder: "miniserve",
					Help: "A package from nixpkgs, or self#name for a package in this flake."},
				{ID: "arguments", Label: "Arguments", Type: Text, ShowIf: when("app", "service"), Placeholder: "--port 8000 /srv/app"},
				{ID: "image", Label: "Image", Type: Text, Check: "image", Required: true, ShowIf: when("app", "container"), Placeholder: "docker.io/library/httpd:2.4"},
				{ID: "port", Label: "Port it listens on", Type: Number, Check: "port", Default: 8000, Required: true, ShowIf: run,
					Help: "It is passed on as PORT and only reachable through the web server."},
				{ID: "data", Label: "Folder with its data", Type: Text, Check: "path", ShowIf: when("app", "container"), Placeholder: "/data",
					Help: "The path inside the container. It is kept in /var/lib on the server."},
				{ID: "env", Label: "Environment", Type: Lines, Check: "env", ShowIf: when("app", "service", "container", "php"), Placeholder: "LOG_LEVEL=info",
					Help: "One NAME=value per line. Do not put secrets here, they would be public in your flake."},
				{ID: "files", Label: "Files", Type: Text, Required: true, Default: "/var/www/app", ShowIf: when("app", "static", "php"),
					Help: "A folder on the server, or for static sites also a package such as self#website."},
				{ID: "public", Label: "Public folder", Type: Text, Default: "public", ShowIf: when("app", "php"), Advanced: true,
					Help: "Inside of the folder above. Laravel and Symfony use public. Leave it empty for plain PHP files."},
				{ID: "spa", Label: "Single-page application", Type: Bool, Default: false, ShowIf: when("app", "static"), Help: "Answers unknown addresses with index.html."},
				{ID: "redis", Label: "Add a Valkey cache", Type: Bool, Default: false, ShowIf: when("app", "service", "container", "php"), Advanced: true, Help: "Compatible with Redis."},
			}},
			{ID: "site", Title: "Address", Fields: append(siteFields(withServer), protection)},
			{ID: "computer", Title: "Server", ShowIf: []Cond{newMachine}, Fields: []Field{hostField("server"), archField}},
			userStep(true),
			addressStep(),
			regionStep(),
			diskStep(true),
		},
		build: buildWebApp,
	})
}

func buildWebApp(b *build) error {
	s := b.site()
	id, db := b.Str("app"), b.Str("database")
	a := findApp(id)
	title := ""
	if a != nil {
		title = a.Label
	} else {
		title = b.Str("name")
	}
	if b.existing {
		if err := b.conflicts(s, a); err != nil {
			return err
		}
	}
	if id == "wordpress" && s.server == "caddy" && !s.secure() {
		return FieldErrors{"https": "WordPress on Caddy always uses HTTPS. Choose a certificate, or another web server"}
	}
	if id == "service" && b.Int("port") < 1024 {
		return FieldErrors{"port": "use a port above 1023, the web server needs the lower ones"}
	}
	u := b.serverBase(title + " on NixOS")
	b.network()
	if a != nil && a.vhost != nil {
		s.at = a.vhost(s)
	}
	b.web(s)
	if a != nil {
		if a.unfree {
			b.f.AllowUnfree = true
		}
		a.setup(b, s, db)
		if !a.module {
			b.proxy(s, a.port, a.uploads)
		}
		note(u, "**%s** runs at %s. %s", a.Label, s.url(), a.start)
	} else {
		b.own(s, db)
		note(u, "**%s** runs at %s.", title, s.url())
	}
	b.caretaking()

	switch s.tls {
	case "acme":
		b.res.Next = append(b.res.Next, "Point the DNS record of "+s.domain+" to the server before you install it, so that Let's Encrypt can issue the certificate.")
	case "self":
		b.res.Next = append(b.res.Next, "Your browser will warn about the self-signed certificate of "+s.domain+". That is expected.")
	}
	if a != nil {
		b.res.Next = append(b.res.Next, strings.TrimSpace(a.start))
	}
	return nil
}

// conflicts refuses combinations that cannot work on one machine.
func (b *build) conflicts(s site, a *webApp) error {
	enabled := map[string]string{"nginx": "services.nginx.enable", "caddy": "services.caddy.enable", "apache": "services.httpd.enable"}
	for server, option := range enabled {
		if server != s.server && b.u.Enabled(option) {
			return FieldErrors{"webserver": fmt.Sprintf("%s already uses %s, and only one web server can listen on port 80. Choose %s here too.", b.u.Name, server, server)}
		}
	}
	for _, o := range b.u.Options {
		if o.Path == s.vhost() || strings.HasPrefix(o.Path, s.vhost()+".") {
			return FieldErrors{"domain": s.domain + " is already used by another site on " + b.u.Name}
		}
	}
	return nil
}

// env turns NAME=value lines into a set.
func (b *build) env() map[string]any {
	out := map[string]any{}
	for _, line := range b.List("env") {
		k, v, _ := strings.Cut(line, "=")
		out[k] = v
	}
	return out
}

// own sets up an application that is not in the list.
func (b *build) own(s site, db string) {
	u, name := b.u, b.Str("name")
	env := b.env()
	if b.Bool("redis") {
		redis := "services.redis.servers." + nx.AttrName(name)
		u.Set("services.redis.package", pkg("valkey"))
		on(u, redis+".enable")
		if b.Str("app") != "container" {
			u.Set(redis+".user", name)
		}
		env["REDIS_URL"] = "unix:///run/redis-" + name + "/redis.sock"
	}
	switch b.Str("app") {
	case "static":
		root := b.Str("files")
		if strings.HasPrefix(root, "/") {
			b.files(s, root, b.Bool("spa"))
			b.shared(root, "0755")
			b.res.Next = append(b.res.Next, "Copy your files to "+root+" on the server.")
			return
		}
		b.files(s, b.packageRef(root), b.Bool("spa"))

	case "php":
		root := b.Str("files")
		if !strings.HasPrefix(root, "/") {
			root = "/var/www/" + name
		}
		b.systemUser(name)
		b.folder(root, name, name, "0755")
		maps.Copy(env, socketEnv(db, name, b.database(db, name)))
		pool := "services.phpfpm.pools." + nx.AttrName(name)
		u.Set(pool+".user", name)
		u.Set(pool+".settings", map[string]any{"listen.owner": s.owner(), "listen.group": s.owner(), "pm": "dynamic", "pm.max_children": 32,
			"pm.start_servers": 2, "pm.min_spare_servers": 2, "pm.max_spare_servers": 4, "catch_workers_output": true})
		if len(env) > 0 {
			u.Set(pool+".phpEnv", env)
		}
		b.php(s, strings.TrimSuffix(root+"/"+strings.Trim(b.Str("public"), "/"), "/"), name)
		u.AddPackages("php", "phpPackages.composer")
		b.res.Next = append(b.res.Next, "Copy your application to "+root+" on the server.")

	case "service":
		b.systemUser(name)
		maps.Copy(env, socketEnv(db, name, b.database(db, name)))
		env["PORT"] = b.Str("port")
		unit := "systemd.services." + nx.AttrName(name)
		u.Set(unit+".description", name)
		u.Set(unit+".wantedBy", []string{"multi-user.target"})
		u.Set(unit+".after", []string{"network.target"})
		b.after(name, db)
		u.Set(unit+".environment", env)
		command := "${lib.getExe " + string(b.packageRef(b.Str("program"))) + "}"
		if args := b.Str("arguments"); args != "" {
			quoted := nx.Quote(strings.ReplaceAll(args, "%", "%%")) // % is special to systemd
			command += " " + quoted[1:len(quoted)-1]
		}
		u.Set(unit+".serviceConfig", raw(fmt.Sprintf(`{
  ExecStart = "%s";
  User = "%s";
  StateDirectory = "%s";
  WorkingDirectory = "/var/lib/%s";
  Restart = "on-failure";
  # The program can only write to its own folder.
  ProtectSystem = "strict";
  ProtectHome = true;
  PrivateTmp = true;
  NoNewPrivileges = true;
}`, command, name, name, name)))
		b.proxy(s, b.Int("port"), "")

	case "container":
		c := "virtualisation.oci-containers.containers." + nx.AttrName(name)
		u.Set("virtualisation.oci-containers.backend", "podman")
		u.Set(c+".image", b.Str("image"))
		env["PORT"] = b.Str("port")
		if data := b.Str("data"); data != "" {
			b.folder("/var/lib/"+name, "root", "root", "0750")
			u.Set(c+".volumes", []string{"/var/lib/" + name + ":" + data})
		}
		// The web server occupies the well-known ports.
		port := b.Int("port")
		if port < 1024 {
			port += 8000
		}
		u.Set(c+".ports", []string{fmt.Sprintf("127.0.0.1:%d:%d", port, b.Int("port"))})
		b.containerDatabase(c, db, name, env)
		if b.Bool("redis") {
			extend(u, c+".volumes", "/run/redis-"+name+":/run/redis-"+name)
		}
		u.Set(c+".environment", env)
		b.proxy(s, port, "")
	}
}

// containerDatabase lets a container use a database on the host. The socket
// is shared with it, and because accounts inside of the container do not
// match those outside, it logs in with a generated password.
func (b *build) containerDatabase(container, db, name string, env map[string]any) {
	u := b.u
	if db != "postgresql" && db != "mysql" {
		return
	}
	schema := b.database(db, name)
	unit := "podman-" + name
	setup := name + "-database"
	password := b.secret(name+"-database", randomHex, "root", setup)
	extend(u, "systemd.services."+nx.AttrName(unit)+".after", setup+".service")
	extend(u, "systemd.services."+nx.AttrName(unit)+".requires", setup+".service")
	var script, url, socket string
	if db == "postgresql" {
		u.Set("services.postgresql.authentication", "local "+name+" "+name+" scram-sha-256\n").Comment = "The container logs in with a password"
		script = `  password="$(cat ` + password + `)"
  runuser -u postgres -- psql -v ON_ERROR_STOP=1 -c "ALTER USER \"` + name + `\" PASSWORD '$password'"
  (umask 077 && echo "DATABASE_URL=postgresql://` + name + `:$password@localhost/` + name + `?host=/run/postgresql" > /run/` + name + `-database.env)`
		url, socket = "config.services.postgresql.finalPackage", "/run/postgresql"
	} else {
		script = `  password="$(cat ` + password + `)"
  mariadb -e "ALTER USER '` + name + `'@'localhost' IDENTIFIED VIA mysql_native_password USING PASSWORD('$password')"
  (umask 077 && echo "DATABASE_URL=mysql://` + name + `:$password@localhost/` + schema + `?socket=/run/mysqld/mysqld.sock" > /run/` + name + `-database.env)`
		url, socket = "config.services.mysql.package", "/run/mysqld"
	}
	after := map[string]string{"postgresql": "postgresql.target", "mysql": "mysql.service"}[db]
	u.Set("systemd.services."+nx.AttrName(setup), raw(`{
  description = "Give the `+name+` container access to its database";
  requires = [ "`+after+`" ];
  after = [ "`+after+`" ];
  path = [
    `+url+`
    pkgs.util-linux
  ];
  serviceConfig = {
    Type = "oneshot";
    RemainAfterExit = true;
  };
  script = ''
  `+strings.ReplaceAll(script, "\n", "\n  ")+`
  '';
}`))
	extend(u, container+".volumes", socket+":"+socket)
	u.Set(container+".environmentFiles", []string{"/run/" + name + "-database.env"})
}

// packageRef is the Nix expression for a package reference.
func (b *build) packageRef(ref string) nx.Raw {
	input, attr, ok := strings.Cut(ref, "#")
	if !ok {
		return pkg(ref)
	}
	if input == "self" {
		return raw("inputs.self.packages.${pkgs.stdenv.hostPlatform.system}." + attr)
	}
	return raw("inputs." + nx.AttrName(input) + ".packages.${pkgs.stdenv.hostPlatform.system}." + attr)
}

// socketEnv tells an application how to reach its database.
func socketEnv(kind, user, name string) map[string]any {
	switch kind {
	case "postgresql":
		// The host in front is ignored, but many parsers insist on one.
		return map[string]any{"DATABASE_URL": "postgresql://" + user + "@localhost/" + name + "?host=" + pgSocket}
	case "mysql":
		return map[string]any{"DATABASE_URL": "mysql://" + user + "@localhost/" + name + "?socket=" + mysqlSocket}
	}
	return nil
}

func (b *build) systemUser(name string) {
	b.u.Set(userPath(name, "isSystemUser"), true)
	b.u.Set(userPath(name, "group"), name)
	b.u.Set("users.groups."+nx.AttrName(name), map[string]any{})
}
