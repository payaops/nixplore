package wizard

import (
	"cmp"
	"fmt"
	"strings"

	nx "nixplore/internal/nixexpr"
)

// site is one web address on the machine.
type site struct {
	domain string
	server string // nginx, caddy or apache
	tls    string // acme, self or none
	at     string // where a module takes virtual host options, if it has a place for them
}

func (s site) url() string {
	if s.tls == "none" {
		return "http://" + s.domain
	}
	return "https://" + s.domain
}

func (s site) secure() bool { return s.tls != "none" }

// siteFields asks for the address and how it is served.
func siteFields(servers func(server string) []Cond) []Field {
	// Two web servers cannot share the same ports.
	fits := func(server string) []Cond {
		return also(servers(server), Cond{Field: runningServer, Is: []string{"", server}})
	}
	return []Field{
		{ID: "domain", Label: "Address", Type: Text, Check: "domain", Required: true, Placeholder: "cloud.example.org",
			Help: "The name people type into their browser. Its DNS record must point to this server."},
		{ID: "https", Label: "HTTPS", Type: Select, Default: "acme", Choices: []Choice{
			{Value: "acme", Label: "Certificate from Let's Encrypt", Help: "For public addresses. The server must be reachable on ports 80 and 443"},
			{Value: "self", Label: "Self-signed certificate", Help: "For home networks and for trying things out. Browsers show a warning"},
			{Value: "none", Label: "No encryption", Help: "Only behind another proxy or inside a VPN"},
		}},
		{ID: "email", Label: "E-mail for Let's Encrypt", Type: Text, Check: "email", Required: true, ShowIf: when("https", "acme"), Placeholder: "you@example.org",
			Help: "Let's Encrypt writes to it when there is a problem with a certificate."},
		{ID: "webserver", Label: "Web server", Type: Select, Default: "nginx", Choices: []Choice{
			{Value: "nginx", Label: "nginx", Help: "The usual choice, most examples are written for it", ShowIf: fits("nginx")},
			{Value: "caddy", Label: "Caddy", Help: "Short configuration, renews certificates on its own", ShowIf: fits("caddy")},
			{Value: "apache", Label: "Apache", Help: "The classic", ShowIf: fits("apache")},
		}},
	}
}

func (b *build) site() site {
	return site{domain: strings.ToLower(b.Str("domain")), server: b.Str("webserver"), tls: b.Str("https")}
}

// vhost is the option path of the site's virtual host.
func (s site) vhost() string {
	if s.at != "" {
		return s.at
	}
	host := s.domain
	switch s.server {
	case "caddy":
		if s.tls == "none" {
			host = "http://" + host
		}
		return "services.caddy.virtualHosts." + nx.Quote(host)
	case "apache":
		return "services.httpd.virtualHosts." + nx.Quote(host)
	}
	return "services.nginx.virtualHosts." + nx.Quote(host)
}

// owner is the account the web server runs as.
func (s site) owner() string {
	return map[string]string{"nginx": "nginx", "caddy": "caddy", "apache": "wwwrun"}[s.server]
}

// web turns on the web server and certificates.
func (b *build) web(s site) {
	u := b.u
	if s.secure() {
		open(u, 80, 443)
	} else {
		open(u, 80)
	}
	switch s.server {
	case "nginx":
		on(u, "services.nginx.enable", "services.nginx.recommendedProxySettings", "services.nginx.recommendedOptimisation", "services.nginx.recommendedGzipSettings")
		if s.secure() {
			on(u, "services.nginx.recommendedTlsSettings")
		}
	case "caddy":
		on(u, "services.caddy.enable")
		if e := b.Str("email"); e != "" {
			u.Set("services.caddy.email", e)
		}
		if s.tls == "self" {
			u.Set("services.caddy.globalConfig", "skip_install_trust\n")
			u.Set(s.vhost()+".extraConfig", "tls internal\n")
		}
		return // manages its own certificates
	case "apache":
		on(u, "services.httpd.enable")
		if e := b.Str("email"); e != "" {
			u.Set("services.httpd.adminAddr", e)
		}
	}
	switch s.tls {
	case "acme":
		on(u, "security.acme.acceptTerms")
		u.Set("security.acme.defaults.email", b.Str("email"))
		on(u, s.vhost()+".forceSSL", s.vhost()+".enableACME")
	case "self":
		on(u, s.vhost()+".forceSSL")
		unit := map[string]string{"nginx": "nginx", "apache": "httpd"}[s.server]
		key := b.secret(s.domain+".key", "openssl genpkey -algorithm EC -pkeyopt ec_paramgen_curve:P-256", s.owner(), unit)
		cert := b.secret(s.domain+".crt", fmt.Sprintf(`openssl req -x509 -key %s -days 3650 -subj "/CN=%s" -addext "subjectAltName=DNS:%s"`, key, s.domain, s.domain), s.owner(), unit)
		if s.server == "nginx" {
			u.Set(s.vhost()+".sslCertificate", cert)
			u.Set(s.vhost()+".sslCertificateKey", key)
		} else {
			u.Set(s.vhost()+".sslServerCert", cert)
			u.Set(s.vhost()+".sslServerKey", key)
		}
	}
}

// caddyfile sets the contents of a Caddy virtual host.
func (b *build) caddyfile(s site, body string) {
	if s.tls == "self" {
		body = "tls internal\n" + body
	}
	b.u.Set(s.vhost()+".extraConfig", body+"\n")
}

// proxy passes requests on to an application. uploads is the largest request
// body, such as "10g"; empty keeps the default of the web server.
func (b *build) proxy(s site, port int, uploads string) {
	target := fmt.Sprintf("http://127.0.0.1:%d", port)
	switch s.server {
	case "nginx":
		b.u.Set(s.vhost()+`.locations."/"`, map[string]any{"proxyPass": target, "proxyWebsockets": true})
		if uploads != "" {
			b.u.Set(s.vhost()+".extraConfig", "client_max_body_size "+uploads+";\n")
		}
	case "caddy":
		b.caddyfile(s, "reverse_proxy 127.0.0.1:"+fmt.Sprint(port)) // no limit on uploads
	case "apache":
		b.u.Set(s.vhost()+".extraConfig", "AllowEncodedSlashes NoDecode\n")
		b.u.Set(s.vhost()+`.locations."/".extraConfig`, fmt.Sprintf(`ProxyPass %s/ nocanon upgrade=websocket
ProxyPassReverse %s/
ProxyPreserveHost On
RequestHeader set X-Forwarded-Proto expr=%%{REQUEST_SCHEME}
`, target, target))
	}
}

// files serves a directory. fallback sends unknown paths to /index.html, for
// applications that handle addresses in the browser.
func (b *build) files(s site, root any, fallback bool) {
	switch s.server {
	case "nginx":
		b.u.Set(s.vhost()+".root", root)
		try := "$uri $uri/ =404"
		if fallback {
			try = "$uri $uri/ /index.html"
		}
		b.u.Set(s.vhost()+`.locations."/".tryFiles`, try)
	case "caddy":
		body := fmt.Sprintf("root * %s\nencode zstd gzip\n", rootText(root))
		if fallback {
			body += "try_files {path} /index.html\n"
		}
		b.caddyfile(s, body+"file_server")
	case "apache":
		b.u.Set(s.vhost()+".documentRoot", root)
		conf := fmt.Sprintf("<Directory \"%s\">\n  Require all granted\n  Options FollowSymLinks\n  AllowOverride None\n", rootText(root))
		if fallback {
			conf += "  FallbackResource /index.html\n"
		}
		b.u.Set(s.vhost()+".extraConfig", conf+"</Directory>\n")
	}
}

// php serves a directory with PHP. The document root may differ from where
// the application lives.
func (b *build) php(s site, root, pool string) {
	socket := `${config.services.phpfpm.pools.` + nx.AttrName(pool) + `.socket}`
	switch s.server {
	case "nginx":
		b.u.Set(s.vhost()+".root", root)
		b.u.Set(s.vhost()+".locations", raw(fmt.Sprintf(`{
  "/" = {
    index = "index.php index.html";
    tryFiles = "$uri $uri/ /index.php?$query_string";
  };
  "~ \\.php$" = {
    tryFiles = "$uri =404";
    extraConfig = ''
      fastcgi_pass unix:%s;
      include ${config.services.nginx.package}/conf/fastcgi.conf;
    '';
  };
}`, socket)))
	case "caddy":
		body := fmt.Sprintf("root * %s\nencode zstd gzip\nphp_fastcgi unix/%s\nfile_server\n", root, socket)
		if s.tls == "self" {
			body = "tls internal\n" + body
		}
		b.u.Set(s.vhost()+".extraConfig", raw("''\n  "+strings.ReplaceAll(strings.TrimSpace(body), "\n", "\n  ")+"\n''"))
	case "apache":
		extend(b.u, "services.httpd.extraModules", "proxy_fcgi")
		b.u.Set(s.vhost()+".documentRoot", root)
		b.u.Set(s.vhost()+".extraConfig", raw(fmt.Sprintf(`''
  <Directory "%s">
    Require all granted
    Options FollowSymLinks
    AllowOverride All
    DirectoryIndex index.php index.html
    FallbackResource /index.php
  </Directory>
  <FilesMatch "\.php$">
    <If "-f %%{REQUEST_FILENAME}">
      SetHandler "proxy:unix:%s|fcgi://localhost/"
    </If>
  </FilesMatch>
''`, root, socket)))
	}
}

func rootText(root any) string {
	if r, ok := root.(nx.Raw); ok {
		return "${" + string(r) + "}"
	}
	return fmt.Sprint(root)
}

// database creates a database for a service account of the same name, which
// logs in through the local socket without a password. It returns the name of
// the database.
func (b *build) database(kind, user string) string {
	u, name := b.u, user
	switch kind {
	case "postgresql":
		on(u, "services.postgresql.enable")
		extend(u, "services.postgresql.ensureDatabases", name)
		extend(u, "services.postgresql.ensureUsers", map[string]any{"name": user, "ensureDBOwnership": true})
	case "mysql":
		name = strings.ReplaceAll(name, "-", "_") // a dash would need quotes in every query
		on(u, "services.mysql.enable")
		u.Set("services.mysql.package", pkg("mariadb"))
		extend(u, "services.mysql.ensureDatabases", name)
		extend(u, "services.mysql.ensureUsers", map[string]any{"name": user, "ensurePermissions": map[string]any{name + ".*": "ALL PRIVILEGES"}})
	}
	return name
}

// after makes a service wait for the database.
func (b *build) after(service, kind string) {
	unit := map[string]string{"postgresql": "postgresql.target", "mysql": "mysql.service"}[kind]
	if unit == "" {
		return
	}
	extend(b.u, "systemd.services."+nx.AttrName(service)+".after", unit)
	extend(b.u, "systemd.services."+nx.AttrName(service)+".requires", unit)
}

// folder creates a directory that has to exist before a service starts.
func (b *build) folder(path, owner, group, mode string) {
	b.u.Set("systemd.tmpfiles.settings.nixplore."+nx.Quote(path)+".d", map[string]any{"user": owner, "group": group, "mode": mode})
}

// shared creates a directory for the administrator to put files into.
func (b *build) shared(path, mode string) {
	b.folder(path, cmp.Or(b.Str("user"), "root"), "users", mode)
}
