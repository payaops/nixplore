package wizard

import (
	"fmt"

	nx "nixplore/internal/nixexpr"
)

// webApp is an application that is used in a browser.
type webApp struct {
	Choice
	port      int      // local port, unique so that applications can share a machine
	databases []string // that it can store its data in, best first; none if it brings its own storage
	servers   []string // web servers it works with, all if empty
	uploads   string   // largest upload, empty for the default
	unfree    bool
	module    bool                // the NixOS module configures the web server
	vhost     func(s site) string // option of that module for the virtual host, if it has one
	setup     func(b *build, s site, db string)
	start     string // what to do after the first start
}

const (
	wFiles   = "Files & photos"
	wNotes   = "Notes & knowledge"
	wPlan    = "Planning & money"
	wPublish = "Publishing & reading"
	wAccount = "Passwords & accounts"
	wMedia   = "Media"
	wDev     = "Development & automation"
	wWatch   = "Statistics & monitoring"
	wHome    = "Home"
	wTalk    = "Chat & AI"
	wOwn     = "Your own"
)

var (
	postgres    = []string{"postgresql"}
	anySQL      = []string{"postgresql", "mysql", "sqlite"}
	pgOrFile    = []string{"postgresql", "sqlite"}
	mysqlOnly   = []string{"mysql"}
	nginxOnly   = []string{"nginx"}
	pgSocket    = "/run/postgresql"
	mysqlSocket = "/run/mysqld/mysqld.sock"
)

// credential is an environment file with a generated password.
func credential(user, userKey, passwordKey string) string {
	return fmt.Sprintf(`echo "%s=%s"; echo "%s=$(%s)"`, userKey, user, passwordKey, randomWord)
}

func envSecret(key string) string { return fmt.Sprintf(`echo "%s=$(%s)"`, key, randomHex) }

func show(file string) string { return "`sudo cat " + secretDir + file + "`" }

var webApps = []webApp{
	// Files & photos
	{Choice: Choice{Value: "nextcloud", Label: "Nextcloud", Group: wFiles, Help: "Files, calendar and contacts, like Google Workspace"},
		databases: anySQL, servers: nginxOnly, module: true,
		start: "Log in as `admin`. The password was generated on the server: " + show("nextcloud-admin") + ".",
		setup: func(b *build, s site, db string) {
			u := b.u
			on(u, "services.nextcloud.enable")
			u.Set("services.nextcloud.hostName", s.domain)
			u.Set("services.nextcloud.https", s.secure())
			u.Set("services.nextcloud.maxUploadSize", "10G")
			u.Set("services.nextcloud.config.dbtype", map[string]string{"postgresql": "pgsql", "mysql": "mysql", "sqlite": "sqlite"}[db])
			if db != "sqlite" {
				on(u, "services.nextcloud.database.createLocally")
			}
			u.Set("services.nextcloud.extraApps", raw("{\n  inherit (config.services.nextcloud.package.packages.apps) calendar contacts tasks;\n}"))
			password := b.secret("nextcloud-admin", randomWord, "nextcloud", "nextcloud-admin")
			u.Set("systemd.services.nextcloud-admin", raw(`{
  description = "Create the first Nextcloud account";
  wantedBy = [ "multi-user.target" ];
  requires = [ "nextcloud-setup.service" ];
  after = [ "nextcloud-setup.service" ];
  path = [ config.services.nextcloud.occ ];
  serviceConfig = {
    Type = "oneshot";
    RemainAfterExit = true;
    User = "nextcloud";
  };
  script = ''
    if ! nextcloud-occ user:info admin > /dev/null 2>&1; then
      OC_PASS="$(cat `+password+`)" nextcloud-occ user:add --password-from-env --group=admin admin
    fi
  '';
}`))
		}},
	{Choice: Choice{Value: "immich", Label: "Immich", Group: wFiles, Help: "Photo and video backup from your phone, like Google Photos"},
		port: 2283, databases: postgres, uploads: "50g", start: "The first account you create is the administrator.",
		setup: func(b *build, s site, db string) {
			on(b.u, "services.immich.enable")
			b.u.Set("services.immich.host", "127.0.0.1")
			b.u.Set("services.immich.port", 2283)
		}},
	{Choice: Choice{Value: "paperless", Label: "Paperless-ngx", Group: wFiles, Help: "Archive for scanned documents with full-text search"},
		port: 28981, databases: pgOrFile, uploads: "200m",
		start: "Log in as `admin` with the generated password: " + show("paperless-admin") + ".",
		setup: func(b *build, s site, db string) {
			on(b.u, "services.paperless.enable")
			b.u.Set("services.paperless.passwordFile", b.secret("paperless-admin", randomWord, "", "paperless-scheduler"))
			b.u.Set("services.paperless.settings.PAPERLESS_URL", s.url())
			b.u.Set("services.paperless.settings.PAPERLESS_TIME_ZONE", raw(`if config.time.timeZone == null then "UTC" else config.time.timeZone`))
			if db == "postgresql" {
				on(b.u, "services.paperless.database.createLocally")
			}
		}},

	// Notes & knowledge
	{Choice: Choice{Value: "wikijs", Label: "Wiki.js", Group: wNotes, Help: "Wiki for teams"},
		port: 3010, databases: postgres, start: "Open the site to create the administrator account.",
		setup: func(b *build, s site, db string) {
			on(b.u, "services.wiki-js.enable")
			b.u.Set("services.wiki-js.settings", map[string]any{"bindIP": "127.0.0.1", "port": 3010,
				"db": map[string]any{"type": "postgres", "host": pgSocket, "db": "wiki-js", "user": "wiki-js"}})
			b.database(db, "wiki-js")
			b.after("wiki-js", db)
		}},
	{Choice: Choice{Value: "bookstack", Label: "BookStack", Group: wNotes, Help: "Documentation in books, chapters and pages"},
		databases: mysqlOnly, servers: nginxOnly, module: true,
		vhost: func(site) string { return "services.bookstack.nginx" },
		start: "Log in with the address `admin@` followed by your domain, and the generated password: " + show("bookstack-admin") + ".",
		setup: func(b *build, s site, db string) {
			u := b.u
			on(u, "services.bookstack.enable")
			u.Set("services.bookstack.hostname", s.domain)
			if !s.secure() {
				u.Set("services.bookstack.nginx", map[string]any{}) // anything but null enables nginx
			}
			u.Set("services.bookstack.settings", map[string]any{
				"APP_KEY_FILE": b.secret("bookstack-key", laravelKey, "bookstack", "bookstack-setup"), "APP_URL": s.url(),
				"DB_HOST": "localhost", "DB_SOCKET": mysqlSocket, "DB_DATABASE": "bookstack", "DB_USERNAME": "bookstack"})
			b.database(db, "bookstack")
			b.after("bookstack-setup", db)
			password := b.secret("bookstack-admin", randomWord, "bookstack", "bookstack-admin")
			u.Set("systemd.services.bookstack-admin", raw(`{
  description = "Replace the well-known password of the first BookStack account";
  requiredBy = [ "phpfpm-bookstack.service" ];
  before = [ "phpfpm-bookstack.service" ];
  requires = [ "bookstack-setup.service" ];
  after = [ "bookstack-setup.service" ];
  serviceConfig = {
    Type = "oneshot";
    RemainAfterExit = true;
    User = "bookstack";
    SuccessExitStatus = 2; # there is another administrator already
  };
  script = ''
    ${config.services.bookstack.package}/artisan bookstack:create-admin --initial \
      --name=Admin --email=admin@`+s.domain+` --password="$(cat `+password+`)"
  '';
}`))
		}},
	{Choice: Choice{Value: "hedgedoc", Label: "HedgeDoc", Group: wNotes, Help: "Write Markdown together in real time"},
		port: 3020, databases: pgOrFile, start: "Register with any e-mail address. Set `services.hedgedoc.settings.allowEmailRegister` to `false` once everybody has an account.",
		setup: func(b *build, s site, db string) {
			on(b.u, "services.hedgedoc.enable")
			settings := map[string]any{"domain": s.domain, "host": "127.0.0.1", "port": 3020, "protocolUseSSL": s.secure(), "allowAnonymous": false}
			if db == "postgresql" {
				settings["db"] = map[string]any{"dialect": "postgresql", "host": pgSocket, "username": "hedgedoc", "database": "hedgedoc"}
				b.database(db, "hedgedoc")
				b.after("hedgedoc", db)
			}
			b.u.Set("services.hedgedoc.settings", settings)
			b.u.Set("services.hedgedoc.environmentFile", b.secret("hedgedoc.env", envSecret("CMD_SESSION_SECRET"), "", "hedgedoc"))
		}},
	{Choice: Choice{Value: "trilium", Label: "Trilium Notes", Group: wNotes, Help: "Personal knowledge base with nested notes"},
		port: 8110, uploads: "1g", start: "Open the site and choose a password.",
		setup: func(b *build, s site, db string) {
			on(b.u, "services.trilium-server.enable")
			b.u.Set("services.trilium-server.port", 8110)
		}},
	{Choice: Choice{Value: "memos", Label: "Memos", Group: wNotes, Help: "Quick notes in a timeline"},
		port: 5230, start: "The first account you create is the administrator.",
		setup: func(b *build, s site, db string) { on(b.u, "services.memos.enable") }},
	{Choice: Choice{Value: "linkwarden", Label: "Linkwarden", Group: wNotes, Help: "Bookmarks with saved copies of the pages"},
		port: 3030, databases: postgres, start: "Create your account, then set `services.linkwarden.enableRegistration` to `false`.",
		setup: func(b *build, s site, db string) {
			on(b.u, "services.linkwarden.enable", "services.linkwarden.enableRegistration")
			b.u.Set("services.linkwarden.host", "127.0.0.1")
			b.u.Set("services.linkwarden.port", 3030)
			b.u.Set("services.linkwarden.environment.NEXTAUTH_URL", s.url()+"/api/v1/auth")
			b.u.Set("services.linkwarden.secretFiles.NEXTAUTH_SECRET", b.secret("linkwarden", randomHex, "linkwarden", "linkwarden"))
		}},
	{Choice: Choice{Value: "karakeep", Label: "Karakeep", Group: wNotes, Help: "Save links, notes and images, with search"},
		port: 3040, start: "Create your account, then add `DISABLE_SIGNUPS = \"true\"` to `services.karakeep.extraEnvironment`.",
		setup: func(b *build, s site, db string) {
			on(b.u, "services.karakeep.enable")
			b.u.Set("services.karakeep.extraEnvironment", map[string]any{"PORT": "3040", "NEXTAUTH_URL": s.url()})
		}},

	// Planning & money
	{Choice: Choice{Value: "vikunja", Label: "Vikunja", Group: wPlan, Help: "Tasks and projects, like Todoist or Trello"},
		port: 3456, databases: pgOrFile, start: "Register an account, then set `services.vikunja.settings.service.enableregistration` to `false`.",
		setup: func(b *build, s site, db string) {
			on(b.u, "services.vikunja.enable")
			b.u.Set("services.vikunja.address", "127.0.0.1")
			b.u.Set("services.vikunja.frontendScheme", map[bool]string{true: "https", false: "http"}[s.secure()])
			b.u.Set("services.vikunja.frontendHostname", s.domain)
			if db == "postgresql" {
				b.u.Set("services.vikunja.database", map[string]any{"type": "postgres", "host": pgSocket})
				b.database(db, "vikunja")
				b.after("vikunja", db)
			}
		}},
	{Choice: Choice{Value: "firefly", Label: "Firefly III", Group: wPlan, Help: "Personal finances with budgets and reports"},
		databases: anySQL, servers: nginxOnly, module: true, start: "The first account you register is the administrator.",
		setup: func(b *build, s site, db string) {
			u := b.u
			on(u, "services.firefly-iii.enable", "services.firefly-iii.enableNginx")
			u.Set("services.firefly-iii.virtualHost", s.domain)
			settings := map[string]any{"APP_ENV": "production", "APP_URL": s.url(),
				"APP_KEY_FILE": b.secret("firefly-key", laravelKey, "firefly-iii", "firefly-iii-setup")}
			switch db {
			case "postgresql":
				settings["DB_CONNECTION"], settings["DB_HOST"] = "pgsql", pgSocket
			case "mysql":
				settings["DB_CONNECTION"], settings["DB_SOCKET"] = "mysql", mysqlSocket
			default:
				settings["DB_CONNECTION"] = "sqlite"
			}
			if db != "sqlite" {
				settings["DB_DATABASE"], settings["DB_USERNAME"] = b.database(db, "firefly-iii"), "firefly-iii"
				b.after("firefly-iii-setup", db)
			}
			u.Set("services.firefly-iii.settings", settings)
		}},
	{Choice: Choice{Value: "actual", Label: "Actual Budget", Group: wPlan, Help: "Envelope budgeting that syncs between devices"},
		port: 3050, uploads: "100m", start: "Open the site and choose a password.",
		setup: func(b *build, s site, db string) {
			on(b.u, "services.actual.enable")
			b.u.Set("services.actual.settings", map[string]any{"hostname": "127.0.0.1", "port": 3050})
		}},

	// Publishing & reading
	{Choice: Choice{Value: "wordpress", Label: "WordPress", Group: wPublish, Help: "Blog and web site"},
		databases: mysqlOnly, module: true, start: "Open the site to choose a title and create the administrator account.",
		vhost: func(s site) string {
			if s.server == "apache" {
				return "services.wordpress.sites." + nx.Quote(s.domain) + ".virtualHost"
			}
			return ""
		},
		setup: func(b *build, s site, db string) {
			b.u.Set("services.wordpress.webserver", map[string]string{"nginx": "nginx", "caddy": "caddy", "apache": "httpd"}[s.server])
			site := "services.wordpress.sites." + nx.Quote(s.domain)
			b.u.Set(site+".settings.FORCE_SSL_ADMIN", s.secure())
			b.u.Set(site+".poolConfig", map[string]any{"pm": "dynamic", "pm.max_children": 32, "pm.start_servers": 2, "pm.min_spare_servers": 2, "pm.max_spare_servers": 4, "pm.max_requests": 500})
		}},
	{Choice: Choice{Value: "miniflux", Label: "Miniflux", Group: wPublish, Help: "Minimal feed reader"},
		port: 8095, databases: postgres, start: "Log in as `admin` with the generated password: " + show("miniflux.env") + ".",
		setup: func(b *build, s site, db string) {
			on(b.u, "services.miniflux.enable")
			b.u.Set("services.miniflux.adminCredentialsFile", b.secret("miniflux.env", credential("admin", "ADMIN_USERNAME", "ADMIN_PASSWORD"), "", "miniflux"))
			b.u.Set("services.miniflux.config", map[string]any{"LISTEN_ADDR": "127.0.0.1:8095", "BASE_URL": s.url()})
		}},
	{Choice: Choice{Value: "freshrss", Label: "FreshRSS", Group: wPublish, Help: "Feed reader with many extensions"},
		databases: pgOrFile, servers: []string{"nginx", "caddy"}, module: true,
		start: "Log in as `admin` with the generated password: " + show("freshrss-admin") + ".",
		setup: func(b *build, s site, db string) {
			on(b.u, "services.freshrss.enable")
			b.u.Set("services.freshrss.webserver", s.server)
			host := s.domain
			if s.server == "caddy" && !s.secure() {
				host = "http://" + host
			}
			b.u.Set("services.freshrss.virtualHost", host)
			b.u.Set("services.freshrss.baseUrl", s.url())
			b.u.Set("services.freshrss.passwordFile", b.secret("freshrss-admin", randomWord, "freshrss", "freshrss-config"))
			if db == "postgresql" {
				b.u.Set("services.freshrss.database", map[string]any{"type": "pgsql", "host": pgSocket})
				b.database(db, "freshrss")
				b.after("freshrss-config", db)
			}
		}},
	{Choice: Choice{Value: "gotosocial", Label: "GoToSocial", Group: wPublish, Help: "Small server for Mastodon and the fediverse"},
		port: 8130, databases: pgOrFile, uploads: "100m",
		start: "Create your account on the server: `sudo gotosocial-admin account create --username you --email you@example.org --password …`, then `account promote --username you`.",
		setup: func(b *build, s site, db string) {
			on(b.u, "services.gotosocial.enable")
			if db == "postgresql" {
				on(b.u, "services.gotosocial.setupPostgresqlDB")
			}
			b.u.Set("services.gotosocial.settings", map[string]any{"application-name": "GoToSocial", "host": s.domain, "bind-address": "127.0.0.1", "port": 8130,
				"protocol": map[bool]string{true: "https", false: "http"}[s.secure()]})
		}},

	// Passwords & accounts
	{Choice: Choice{Value: "vaultwarden", Label: "Vaultwarden", Group: wAccount, Help: "Password manager for the Bitwarden apps"},
		port: 8222, databases: pgOrFile, uploads: "525m",
		start: "Open `/admin` with the generated token (" + show("vaultwarden.env") + ") and invite yourself. Open registration is turned off.",
		setup: func(b *build, s site, db string) {
			on(b.u, "services.vaultwarden.enable")
			if db == "postgresql" {
				b.u.Set("services.vaultwarden.dbBackend", "postgresql")
				on(b.u, "services.vaultwarden.configurePostgres")
			}
			b.u.Set("services.vaultwarden.config", map[string]any{"DOMAIN": s.url(), "ROCKET_ADDRESS": "127.0.0.1", "ROCKET_PORT": 8222, "SIGNUPS_ALLOWED": false})
			b.u.Set("services.vaultwarden.environmentFile", b.secret("vaultwarden.env", envSecret("ADMIN_TOKEN"), "", "vaultwarden"))
		}},
	{Choice: Choice{Value: "keycloak", Label: "Keycloak", Group: wAccount, Help: "Single sign-on for organisations"},
		port: 8160, databases: []string{"postgresql", "mysql"}, start: "Log in as `admin` with the generated password (" + show("keycloak.env") + "), then create a permanent administrator.",
		setup: func(b *build, s site, db string) {
			u := b.u
			on(u, "services.keycloak.enable")
			if db == "mysql" {
				u.Set("services.keycloak.database.type", "mariadb")
				u.Set("services.mysql.package", pkg("mariadb"))
			}
			u.Set("services.keycloak.settings", map[string]any{"hostname": s.url(), "http-enabled": true, "http-host": "127.0.0.1", "http-port": 8160, "proxy-headers": "xforwarded"})
			u.Set("systemd.services.keycloak.serviceConfig.EnvironmentFile",
				b.secret("keycloak.env", credential("admin", "KC_BOOTSTRAP_ADMIN_USERNAME", "KC_BOOTSTRAP_ADMIN_PASSWORD"), "", "keycloak"))
		}},
	{Choice: Choice{Value: "pocket-id", Label: "Pocket ID", Group: wAccount, Help: "Log in to your services with passkeys. Needs HTTPS"},
		port: 1411, start: "Open `/setup` to create the administrator account with a passkey.",
		setup: func(b *build, s site, db string) {
			on(b.u, "services.pocket-id.enable")
			b.u.Set("services.pocket-id.settings", map[string]any{"APP_URL": s.url(), "TRUST_PROXY": true, "HOST": "127.0.0.1", "PORT": 1411, "ANALYTICS_DISABLED": true})
			b.u.Set("services.pocket-id.credentials.ENCRYPTION_KEY", b.secret("pocket-id", randomBase64, "", "pocket-id"))
		}},

	// Media
	{Choice: Choice{Value: "jellyfin", Label: "Jellyfin", Group: wMedia, Help: "Films, series and music on all your screens"},
		port: 8096, uploads: "20m", start: "Open the site to create the administrator account and add your libraries, for example from /srv/media.",
		setup: func(b *build, s site, db string) {
			on(b.u, "services.jellyfin.enable")
			b.folder("/srv/media", "jellyfin", "jellyfin", "0755")
			b.groupsOf("jellyfin", "video", "render")
		}},
	{Choice: Choice{Value: "navidrome", Label: "Navidrome", Group: wMedia, Help: "Your music collection, works with Subsonic apps"},
		port: 4533, start: "Put music into /srv/music. The first account you create is the administrator.",
		setup: func(b *build, s site, db string) {
			on(b.u, "services.navidrome.enable")
			b.u.Set("services.navidrome.settings.MusicFolder", "/srv/music")
			b.u.Set("services.navidrome.settings.BaseUrl", s.url())
			b.folder("/srv/music", "navidrome", "navidrome", "0755")
		}},
	{Choice: Choice{Value: "audiobookshelf", Label: "Audiobookshelf", Group: wMedia, Help: "Audiobooks and podcasts"},
		port: 8170, uploads: "10g", start: "Open the site to create the administrator account, then add a library, for example /srv/audiobooks.",
		setup: func(b *build, s site, db string) {
			on(b.u, "services.audiobookshelf.enable")
			b.u.Set("services.audiobookshelf.port", 8170)
			b.folder("/srv/audiobooks", "audiobookshelf", "audiobookshelf", "0755")
		}},

	// Development & automation
	{Choice: Choice{Value: "forgejo", Label: "Forgejo", Group: wDev, Help: "Git hosting with issues and pull requests, like GitHub"},
		port: 3000, databases: anySQL, uploads: "1g", start: "Log in as `owner` with the generated password: " + show("forgejo-owner") + ". Registration is turned off.",
		setup: func(b *build, s site, db string) {
			u := b.u
			on(u, "services.forgejo.enable", "services.forgejo.lfs.enable")
			u.Set("services.forgejo.database.type", map[string]string{"postgresql": "postgres", "mysql": "mysql", "sqlite": "sqlite3"}[db])
			if db == "mysql" {
				u.Set("services.mysql.package", pkg("mariadb"))
			}
			u.Set("services.forgejo.settings", map[string]any{
				"server":  map[string]any{"DOMAIN": s.domain, "ROOT_URL": s.url() + "/", "HTTP_ADDR": "127.0.0.1", "HTTP_PORT": 3000},
				"service": map[string]any{"DISABLE_REGISTRATION": true},
				"session": map[string]any{"COOKIE_SECURE": s.secure()},
			})
			password := b.secret("forgejo-owner", randomWord, "forgejo", "forgejo")
			u.Set("systemd.services.forgejo.preStart", raw(`lib.mkAfter ''
  admin="${lib.getExe config.services.forgejo.package} admin user"
  if ! $admin list --admin | grep -qw owner; then
    $admin create --admin --username owner --email owner@localhost --password "$(cat `+password+`)" --must-change-password=false
  fi
''`)).Comment = "Create the first account"
		}},
	{Choice: Choice{Value: "n8n", Label: "n8n", Group: wDev, Help: "Connect services and automate tasks. Its license keeps it out of the binary cache: the first build takes ten minutes or more and 12 GB of space"},
		port: 5678, databases: pgOrFile, uploads: "100m", unfree: true, start: "Open the site to create the owner account.",
		setup: func(b *build, s site, db string) {
			on(b.u, "services.n8n.enable")
			env := map[string]any{"N8N_PORT": 5678, "N8N_LISTEN_ADDRESS": "127.0.0.1", "N8N_EDITOR_BASE_URL": s.url(), "WEBHOOK_URL": s.url() + "/", "N8N_PROXY_HOPS": 1, "N8N_SECURE_COOKIE": s.secure()}
			if db == "postgresql" {
				env["DB_TYPE"], env["DB_POSTGRESDB_HOST"] = "postgresdb", pgSocket
				env["DB_POSTGRESDB_DATABASE"], env["DB_POSTGRESDB_USER"] = "n8n", "n8n"
				b.database(db, "n8n")
				b.after("n8n", db)
			}
			b.u.Set("services.n8n.environment", env)
		}},
	{Choice: Choice{Value: "stirling-pdf", Label: "Stirling PDF", Group: wDev, Help: "Merge, split, convert and sign PDF files"},
		port: 8250, uploads: "2g", unfree: true, start: "Everybody who can reach the site can use it.",
		setup: func(b *build, s site, db string) {
			on(b.u, "services.stirling-pdf.enable")
			b.u.Set("services.stirling-pdf.environment", map[string]any{"SERVER_PORT": 8250, "SERVER_ADDRESS": "127.0.0.1", "SYSTEM_ENABLEANALYTICS": "false"})
		}},
	{Choice: Choice{Value: "docuseal", Label: "DocuSeal", Group: wDev, Help: "Fill in and sign documents, like DocuSign"},
		port: 3090, uploads: "100m", start: "Open the site to create the administrator account.",
		setup: func(b *build, s site, db string) {
			on(b.u, "services.docuseal.enable")
			b.u.Set("services.docuseal.port", 3090)
			b.u.Set("services.docuseal.extraConfig", map[string]any{"HOST": s.domain})
			// The service has no fixed account that could own the key.
			extend(b.u, "systemd.services.docuseal.serviceConfig.LoadCredential", "key:"+b.secret("docuseal-key", randomHex, "root", "docuseal"))
			b.u.Set("services.docuseal.secretKeyBaseFile", "/run/credentials/docuseal.service/key")
		}},

	// Statistics & monitoring
	{Choice: Choice{Value: "grafana", Label: "Grafana", Group: wWatch, Help: "Dashboards, with Prometheus collecting metrics of this server"},
		port: 3070, databases: pgOrFile, start: "Log in as `admin` with the generated password: " + show("grafana-admin") + ". Import dashboard 1860 for an overview of the server.",
		setup: func(b *build, s site, db string) {
			on(b.u, "services.grafana.enable", "services.grafana.provision.enable")
			settings := map[string]any{
				"server": map[string]any{"domain": s.domain, "root_url": s.url(), "http_addr": "127.0.0.1", "http_port": 3070},
				"security": map[string]any{
					"admin_password": "$__file{" + b.secret("grafana-admin", randomWord, "grafana", "grafana") + "}",
					"secret_key":     "$__file{" + b.secret("grafana-key", randomHex, "grafana", "grafana") + "}",
				}}
			if db == "postgresql" {
				settings["database"] = map[string]any{"type": "postgres", "host": pgSocket, "name": "grafana", "user": "grafana"}
				b.database(db, "grafana")
				b.after("grafana", db)
			}
			b.u.Set("services.grafana.settings", settings)
			b.prometheus()
			b.u.Set("services.grafana.provision.datasources.settings.datasources", []any{map[string]any{
				"name": "Prometheus", "type": "prometheus", "url": "http://127.0.0.1:9095", "isDefault": true}})
		}},
	{Choice: Choice{Value: "uptime-kuma", Label: "Uptime Kuma", Group: wWatch, Help: "Tells you when a site or service is down"},
		port: 3001, start: "Open the site to create the administrator account.",
		setup: func(b *build, s site, db string) {
			on(b.u, "services.uptime-kuma.enable")
			b.u.Set("services.uptime-kuma.settings", map[string]any{"HOST": "127.0.0.1", "PORT": "3001"})
		}},
	{Choice: Choice{Value: "plausible", Label: "Plausible", Group: wWatch, Help: "Web analytics without cookies. Also runs ClickHouse, plan for 2 GB of memory"},
		port: 8180, databases: postgres, start: "Open the site to create the first account.",
		setup: func(b *build, s site, db string) {
			on(b.u, "services.plausible.enable")
			b.u.Set("services.plausible.server", map[string]any{"baseUrl": s.url(), "port": 8180,
				"secretKeybaseFile": b.secret("plausible", "openssl rand -base64 64 | tr -d \"\\n\"", "", "plausible")})
		}},
	{Choice: Choice{Value: "healthchecks", Label: "Healthchecks", Group: wWatch, Help: "Notices when a cron job did not run"},
		port: 8190, databases: anySQL, start: "Create the administrator with `sudo -u healthchecks healthchecks-manage createsuperuser`.",
		setup: func(b *build, s site, db string) {
			on(b.u, "services.healthchecks.enable")
			b.u.Set("services.healthchecks.port", 8190)
			settings := map[string]any{"SITE_ROOT": s.url(), "SITE_NAME": "Healthchecks", "ALLOWED_HOSTS": []string{s.domain}, "REGISTRATION_OPEN": false,
				"SECRET_KEY_FILE": b.secret("healthchecks", randomHex, "healthchecks", "healthchecks-migration"), "DB": map[string]string{"postgresql": "postgres", "mysql": "mysql", "sqlite": "sqlite"}[db]}
			if db != "sqlite" {
				settings["DB_NAME"], settings["DB_USER"] = "healthchecks", "healthchecks"
				settings["DB_HOST"] = map[string]string{"postgresql": pgSocket, "mysql": mysqlSocket}[db]
				b.database(db, "healthchecks")
				b.after("healthchecks-migration", db)
			}
			b.u.Set("services.healthchecks.settings", settings)
		}},
	{Choice: Choice{Value: "ntfy", Label: "ntfy", Group: wWatch, Help: "Push notifications to your phone from scripts"},
		port: 2586, uploads: "20m", start: "Create your account on the server: `sudo ntfy user add --role=admin you`. Without an account nobody can read or write topics.",
		setup: func(b *build, s site, db string) {
			on(b.u, "services.ntfy-sh.enable")
			b.u.Set("services.ntfy-sh.settings", map[string]any{"base-url": s.url(), "listen-http": "127.0.0.1:2586", "behind-proxy": true, "auth-default-access": "deny-all"})
		}},
	{Choice: Choice{Value: "gotify", Label: "Gotify", Group: wWatch, Help: "Simple push notifications"},
		port: 8200, start: "Log in as `admin` with the generated password: " + show("gotify.env") + ".",
		setup: func(b *build, s site, db string) {
			on(b.u, "services.gotify.enable")
			b.u.Set("services.gotify.environment", map[string]any{"GOTIFY_SERVER_LISTENADDR": "127.0.0.1", "GOTIFY_SERVER_PORT": 8200})
			b.u.Set("services.gotify.environmentFiles", []string{b.secret("gotify.env", credential("admin", "GOTIFY_DEFAULTUSER_NAME", "GOTIFY_DEFAULTUSER_PASS"), "", "gotify-server")})
		}},

	// Home
	{Choice: Choice{Value: "home-assistant", Label: "Home Assistant", Group: wHome, Help: "Home automation"},
		port: 8123, databases: []string{"sqlite", "postgresql"}, start: "Open the site to create the administrator account.",
		setup: func(b *build, s site, db string) {
			on(b.u, "services.home-assistant.enable")
			b.u.Set("services.home-assistant.extraComponents", []string{"default_config", "met", "esphome", "shelly", "mqtt", "zha"})
			b.u.Set("services.home-assistant.config.default_config", map[string]any{})
			b.u.Set("services.home-assistant.config.homeassistant.external_url", s.url())
			b.u.Set("services.home-assistant.config.http", map[string]any{"server_host": []string{"127.0.0.1"}, "trusted_proxies": []string{"127.0.0.1"}, "use_x_forwarded_for": true})
			if db == "postgresql" {
				b.u.Set("services.home-assistant.extraPackages", raw("ps: [ ps.psycopg2 ]"))
				b.u.Set("services.home-assistant.config.recorder.db_url", "postgresql://@/hass")
				b.database(db, "hass")
				b.after("home-assistant", db)
			}
		}},
	{Choice: Choice{Value: "tandoor", Label: "Tandoor Recipes", Group: wHome, Help: "Recipes, meal plans and shopping lists"},
		port: 8210, databases: pgOrFile, uploads: "128m", start: "Open the site to create the administrator account.",
		setup: func(b *build, s site, db string) {
			on(b.u, "services.tandoor-recipes.enable")
			b.u.Set("services.tandoor-recipes.port", 8210)
			b.u.Set("services.tandoor-recipes.extraConfig", map[string]any{"ALLOWED_HOSTS": s.domain, "CSRF_TRUSTED_ORIGINS": s.url(), "GUNICORN_MEDIA": "1"})
			if db == "postgresql" {
				on(b.u, "services.tandoor-recipes.database.createLocally")
			}
		}},
	{Choice: Choice{Value: "homepage", Label: "Homepage", Group: wHome, Help: "Start page with links to your services"},
		port: 8082, start: "Add your links to `services.homepage-dashboard.services`.",
		setup: func(b *build, s site, db string) {
			on(b.u, "services.homepage-dashboard.enable")
			b.u.Set("services.homepage-dashboard.allowedHosts", s.domain)
			b.u.Set("services.homepage-dashboard.settings", map[string]any{"title": s.domain, "theme": "dark", "color": "slate"})
			b.u.Set("services.homepage-dashboard.widgets", []any{map[string]any{"resources": map[string]any{"cpu": true, "memory": true, "disk": "/"}}})
		}},
	{Choice: Choice{Value: "glance", Label: "Glance", Group: wHome, Help: "Dashboard with feeds, weather and more"},
		port: 8220, start: "Change the pages in `services.glance.settings.pages`.",
		setup: func(b *build, s site, db string) {
			on(b.u, "services.glance.enable")
			b.u.Set("services.glance.settings.server", map[string]any{"host": "127.0.0.1", "port": 8220, "proxied": true})
		}},

	// Chat & AI
	{Choice: Choice{Value: "mattermost", Label: "Mattermost", Group: wTalk, Help: "Team chat, like Slack"},
		port: 8065, databases: postgres, uploads: "100m", start: "The first account you create is the administrator.",
		setup: func(b *build, s site, db string) {
			on(b.u, "services.mattermost.enable")
			b.u.Set("services.mattermost.siteUrl", s.url())
			b.u.Set("services.mattermost.port", 8065)
		}},
	{Choice: Choice{Value: "matrix", Label: "Matrix (Continuwuity)", Group: wTalk, Help: "Chat server that talks to other Matrix servers"},
		port: 6167, uploads: "20m", start: "Create your account in a client such as Element, with the registration token " + show("matrix-token") + ". Then set `allow_registration` to `false`.",
		setup: func(b *build, s site, db string) {
			on(b.u, "services.matrix-continuwuity.enable")
			b.u.Set("services.matrix-continuwuity.settings.global", map[string]any{"server_name": s.domain, "address": []string{"127.0.0.1"}, "port": []int{6167},
				"allow_registration": true, "registration_token_file": b.secret("matrix-token", randomHex, "continuwuity", "continuwuity"),
				"well_known": map[string]any{"client": s.url(), "server": s.domain + ":443"}})
		}},
	{Choice: Choice{Value: "open-webui", Label: "Open WebUI", Group: wTalk, Help: "Chat with language models that run on your server, through Ollama"},
		port: 8230, uploads: "1g", unfree: true, start: "The first account you create is the administrator. Download a model with `ollama pull`.",
		setup: func(b *build, s site, db string) {
			on(b.u, "services.open-webui.enable", "services.ollama.enable")
			b.u.Set("services.open-webui.port", 8230)
			b.u.Set("services.open-webui.environment", map[string]any{"WEBUI_URL": s.url(), "OLLAMA_API_BASE_URL": "http://127.0.0.1:11434",
				"ANONYMIZED_TELEMETRY": "False", "DO_NOT_TRACK": "True", "SCARF_NO_ANALYTICS": "True"})
		}},
	{Choice: Choice{Value: "searxng", Label: "SearXNG", Group: wTalk, Help: "Search engine that asks other engines without tracking you"},
		port: 8240, start: "Everybody who can reach the site can use it.",
		setup: func(b *build, s site, db string) {
			on(b.u, "services.searx.enable", "services.searx.redisCreateLocally")
			b.u.Set("services.searx.environmentFile", b.secret("searxng.env", envSecret("SEARX_SECRET_KEY"), "searx", "searx-init"))
			b.u.Set("services.searx.settings.server", map[string]any{"port": 8240, "bind_address": "127.0.0.1", "base_url": s.url(), "secret_key": "$SEARX_SECRET_KEY"})
		}},
}

// groupsOf adds a service account to groups.
func (b *build) groupsOf(user string, names ...string) {
	extend(b.u, userPath(user, "extraGroups"), names...)
}
