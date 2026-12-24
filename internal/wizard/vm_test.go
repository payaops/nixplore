package wizard

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"nixplore/internal/model"
	"nixplore/internal/nixtest"
)

// probe is how a test recognises that an application works.
type probe struct {
	path, text string // page to load and what it contains
	login      string // command that logs in with generated credentials; $url and $secrets are set
}

var probes = map[string]probe{
	"nextcloud":      {"/login", "nextcloud", `curl -fsSk -u "admin:$(cat $secrets/nextcloud-admin)" -H 'OCS-APIRequest: true' "$url/ocs/v2.php/cloud/user?format=json" | grep '"id":"admin"'`},
	"immich":         {"/api/server/ping", "pong", ""},
	"paperless":      {"/accounts/login/", "paperless", `curl -fsSk "$url/api/token/" --json "{\"username\":\"admin\",\"password\":\"$(cat $secrets/paperless-admin)\"}" | grep token`},
	"wikijs":         {"/", "wiki.js", ""},
	"bookstack":      {"/login", "bookstack", `(jar=$(mktemp); token=$(curl -fsSk -c $jar "$url/login" | grep -o 'name="_token" value="[^"]*"' | head -n1 | cut -d'"' -f4); curl -fsSk -b $jar -c $jar -o /dev/null --data-urlencode "_token=$token" -d email=admin@bookstack.example.org -d "password=$(cat $secrets/bookstack-admin)" "$url/login"; curl -fsSk -b $jar "$url/settings/users" | grep -i "admin@bookstack")`},
	"hedgedoc":       {"/", "hedgedoc", ""},
	"trilium":        {"/", "trilium", ""},
	"memos":          {"/", "memos", ""},
	"linkwarden":     {"/login", "linkwarden", ""},
	"karakeep":       {"/signin", "karakeep", ""},
	"vikunja":        {"/api/v1/info", "frontend_url", ""},
	"firefly":        {"/register", "firefly", ""},
	"actual":         {"/", "actual", ""},
	"wordpress":      {"/wp-admin/install.php", "wordpress", ""},
	"miniflux":       {"/", "miniflux", `(. $secrets/miniflux.env; curl -fsSk -u "$ADMIN_USERNAME:$ADMIN_PASSWORD" "$url/v1/me" | grep admin)`},
	"freshrss":       {"/i/", "freshrss", ""},
	"gotosocial":     {"/", "gotosocial", ""},
	"vaultwarden":    {"/", "vaultwarden", `(. $secrets/vaultwarden.env; curl -fsSk -c /tmp/vw -d "token=$ADMIN_TOKEN" "$url/admin" -o /dev/null; curl -fsSk -b /tmp/vw "$url/admin/users/overview" | grep -i users)`},
	"keycloak":       {"/realms/master", "public_key", `(. $secrets/keycloak.env; curl -fsSk "$url/realms/master/protocol/openid-connect/token" -d client_id=admin-cli -d grant_type=password -d "username=$KC_BOOTSTRAP_ADMIN_USERNAME" -d "password=$KC_BOOTSTRAP_ADMIN_PASSWORD" | grep access_token)`},
	"pocket-id":      {"/api/application-configuration", "appName", ""},
	"jellyfin":       {"/web/", "jellyfin", ""},
	"navidrome":      {"/app/", "navidrome", ""},
	"audiobookshelf": {"/", "audiobookshelf", ""},
	"forgejo":        {"/", "forgejo", `curl -fsSk -u "owner:$(cat $secrets/forgejo-owner)" "$url/api/v1/user" | grep '"is_admin":true'`},
	"n8n":            {"/", "n8n", ""},
	"stirling-pdf":   {"/", "stirling", ""},
	"docuseal":       {"/setup", "docuseal", ""},
	"grafana":        {"/login", "grafana", `curl -fsSk -u "admin:$(cat $secrets/grafana-admin)" "$url/api/datasources" | grep Prometheus`},
	"uptime-kuma":    {"/", "uptime kuma", ""},
	"plausible":      {"/", "plausible", ""},
	"healthchecks":   {"/accounts/login/", "healthchecks", ""},
	"ntfy":           {"/v1/health", "true", ""},
	"gotify":         {"/", "gotify", `(. $secrets/gotify.env; curl -fsSk -u "$GOTIFY_DEFAULTUSER_NAME:$GOTIFY_DEFAULTUSER_PASS" "$url/current/user" | grep admin)`},
	"home-assistant": {"/onboarding.html", "home assistant", ""},
	"tandoor":        {"/setup/", "create a superuser", ""},
	"homepage":       {"/", "homepage", ""},
	"glance":         {"/", "glance", ""},
	"mattermost":     {"/", "mattermost", ""},
	"matrix":         {"/_matrix/client/versions", "versions", ""},
	"open-webui":     {"/", "open webui", ""},
	"searxng":        {"/", "searxng", ""},
}

// group is a machine that runs several applications behind one web server.
type group struct {
	server, https string
	memory        int      // MiB
	apps          []string // id or id:database
}

var groups = map[string]group{
	"nextcloud":  {"nginx", "self", 3072, []string{"nextcloud", "paperless"}},
	"php":        {"nginx", "self", 3072, []string{"bookstack", "firefly:mysql", "freshrss", "wordpress"}},
	"wiki":       {"nginx", "self", 4096, []string{"wikijs", "hedgedoc", "trilium", "memos", "vikunja", "actual", "linkwarden"}},
	"accounts":   {"nginx", "self", 4096, []string{"keycloak", "vaultwarden", "pocket-id", "miniflux", "gotosocial"}},
	"watch":      {"nginx", "none", 4096, []string{"grafana", "uptime-kuma", "healthchecks", "ntfy", "gotify", "homepage", "glance", "searxng"}},
	"dev":        {"nginx", "self", 6144, []string{"forgejo", "stirling-pdf", "docuseal", "mattermost"}},
	"media":      {"nginx", "self", 6144, []string{"jellyfin", "navidrome", "audiobookshelf", "immich"}},
	"home":       {"nginx", "self", 4096, []string{"home-assistant", "tandoor", "matrix", "karakeep"}},
	"analytics":  {"nginx", "self", 4096, []string{"plausible"}},
	"ai":         {"nginx", "self", 6144, []string{"open-webui"}},
	"n8n":        {"nginx", "self", 3072, []string{"n8n"}}, // not in the binary cache, takes a while to compile
	"caddy":      {"caddy", "self", 3072, []string{"forgejo:sqlite", "vaultwarden:sqlite", "freshrss:sqlite", "wordpress", "grafana:sqlite", "gotify", "glance"}},
	"caddy-http": {"caddy", "none", 2048, []string{"miniflux", "freshrss", "ntfy"}},
	"apache":     {"apache", "self", 3072, []string{"forgejo:mysql", "vaultwarden", "wordpress", "grafana", "gotify", "actual"}},
}

// machine applies several recipes to one host.
func (g group) machine(t *testing.T, channel string) *model.Flake {
	t.Helper()
	w, _ := Get("webapp")
	f, target := &model.Flake{Name: "vm", Channel: channel}, ""
	for _, a := range g.apps {
		id, db, _ := strings.Cut(a, ":")
		answers := Answers{"app": id, "domain": id + ".example.org", "webserver": g.server, "https": g.https}
		if db != "" {
			answers["database"] = db
		}
		if target == "" {
			maps.Copy(answers, Answers{"host": "machine", "user": "ops", "password": "x"})
		}
		next, res, err := w.Run(f, target, answers)
		if err != nil {
			t.Fatalf("%s: %v", a, err)
		}
		f, target = next, res.Unit
	}
	return f
}

// script is the Python program that drives the virtual machine.
func (g group) script() string {
	var s strings.Builder
	s.WriteString("start_all()\nmachine.wait_for_unit(\"basic.target\")\nproblems = []\n")
	for _, a := range g.apps {
		id, _, _ := strings.Cut(a, ":")
		p := probes[id]
		url := map[bool]string{true: "http://", false: "https://"}[g.https == "none"] + id + ".example.org"
		fmt.Fprintf(&s, "with subtest(%q):\n    try:\n", id)
		fmt.Fprintf(&s, "        machine.wait_until_succeeds(%q, timeout=240)\n", fmt.Sprintf("curl -fskL --max-time 30 %s%s | grep -i %q > /dev/null", url, p.path, p.text))
		if p.login != "" {
			fmt.Fprintf(&s, "        machine.wait_until_succeeds(%q, timeout=60)\n", "url="+url+"; secrets=/var/lib/secrets; "+p.login)
		}
		fmt.Fprintf(&s, "        print(\"WORKS %s\")\n", id)
		fmt.Fprintf(&s, "    except Exception as e:\n        problems.append(%q)\n        print(\"BROKEN %s\", e)\n", id, id)
		fmt.Fprintf(&s, "        print(machine.execute(%q)[1])\n", fmt.Sprintf("curl -sSkiL --max-time 20 %s%s | head -c 1500; systemctl --failed --no-pager; journalctl -b --no-pager -p err -n 40 | cut -c1-250", url, p.path))
	}
	s.WriteString("print(machine.execute(\"systemctl --failed --no-pager; free -m\")[1])\nassert not problems, problems\n")
	return s.String()
}

// vmTest builds a test that boots the only system of f. extra is added to its
// configuration.
func vmTest(t *testing.T, f *model.Flake, memory int, extra, script string) (string, string, error) {
	t.Helper()
	dir := write(t, f)
	nixtest.Lock(t, dir)
	os.WriteFile(filepath.Join(dir, "script.py"), []byte(script), 0o644)
	expr := fmt.Sprintf(`let
  flake = builtins.getFlake "path:%s";
  pkgs = import flake.inputs.nixpkgs { system = "x86_64-linux"; config.allowUnfree = true; };
in
pkgs.testers.runNixOSTest {
  name = "nixplore";
  node.specialArgs.inputs = flake.inputs // { self = flake; };
  node.pkgsReadOnly = false;
  nodes.machine = { lib, ... }: {
    imports = [ (flake + "/hosts/machine") ];
    virtualisation = { memorySize = %d; cores = 4; diskSize = 8192; };
    networking.hosts."127.0.0.1" = [ %s ];
    services.fail2ban.enable = lib.mkForce false;
    boot.loader.systemd-boot.enable = lib.mkForce false;
    documentation.enable = lib.mkForce false;
    %s
  };
  testScript = builtins.readFile (flake + "/script.py");
}`, dir, memory, strings.Join(quoteAll(hosts(f)), " "), extra)
	args := []string{"build", "--impure", "--no-link", "-L", "--expr", expr}
	if os.Getenv("NIXPLORE_DRY_RUN") != "" {
		args = append(args, "--dry-run")
	}
	return nixtest.RunFor(t, 25*time.Minute, args...)
}

func hosts(f *model.Flake) []string {
	var out []string
	for _, a := range webApps {
		out = append(out, a.Value+".example.org")
	}
	for name := range ownRecipes {
		out = append(out, name+".example.org")
	}
	return out
}

func quoteAll(names []string) []string {
	out := make([]string, len(names))
	for i, n := range names {
		out[i] = fmt.Sprintf("%q", n)
	}
	return out
}

func report(t *testing.T, name, out, errs string, err error) {
	t.Helper()
	if dir := os.Getenv("NIXPLORE_VM_LOGS"); dir != "" {
		os.WriteFile(filepath.Join(dir, name+".log"), []byte(out+errs), 0o644)
	}
	var lines []string
	for _, l := range strings.Split(errs, "\n") {
		if strings.Contains(l, "WORKS ") || strings.Contains(l, "BROKEN ") || strings.Contains(l, "will be fetched") || strings.Contains(l, "will be built") || (err != nil && strings.Contains(l, "error:")) {
			lines = append(lines, l)
		}
	}
	t.Log("\n" + strings.Join(lines, "\n"))
	if err != nil {
		t.Errorf("failed: %v", err)
	}
}

// TestWebAppsRun boots servers and asks every application for a page through
// the web server.
func TestWebAppsRun(t *testing.T) {
	if os.Getenv("NIXPLORE_VM_TESTS") == "" {
		t.Skip("set NIXPLORE_VM_TESTS=1 to boot virtual machines")
	}
	covered := map[string]bool{}
	for _, name := range slices.Sorted(maps.Keys(groups)) {
		g := groups[name]
		for _, a := range g.apps {
			id, _, _ := strings.Cut(a, ":")
			covered[id] = true
		}
		if only := os.Getenv("NIXPLORE_APPS"); only != "" { // while working on a recipe
			g.apps = slices.DeleteFunc(slices.Clone(g.apps), func(a string) bool {
				return !slices.Contains(strings.Split(only, ","), strings.Split(a, ":")[0])
			})
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			out, errs, err := vmTest(t, g.machine(t, "nixos-unstable"), g.memory, "", g.script())
			report(t, name, out, errs, err)
		})
	}
	for _, a := range webApps {
		if !covered[a.Value] || probes[a.Value].path == "" {
			t.Errorf("%s is not tested", a.Value)
		}
	}
}

// ownRecipes are applications of the user's own. Each of them answers with
// what it found in its database.
var ownRecipes = map[string]struct {
	answers Answers
	want    string
}{
	"svcpg":     {Answers{"app": "service", "program": "self#probe", "port": 8101, "database": "postgresql", "redis": true}, "postgresql rows 1 redis PONG"},
	"svcmysql":  {Answers{"app": "service", "program": "self#probe", "port": 8102, "database": "mysql"}, "mysql rows 1 redis -"},
	"ctrpg":     {Answers{"app": "container", "image": "localhost/probe:1", "port": 8103, "database": "postgresql", "redis": true, "data": "/data"}, "postgresql rows 1 redis PONG"},
	"ctr-mysql": {Answers{"app": "container", "image": "localhost/probe:1", "port": 80, "database": "mysql"}, "mysql rows 1 redis -"},
	"phppg":     {Answers{"app": "php", "database": "postgresql", "files": "/var/www/phppg"}, "pgsql rows 1"},
	"phpmysql":  {Answers{"app": "php", "database": "mysql", "files": "/var/www/phpmysql", "public": ""}, "mysql rows 1"},
	"static":    {Answers{"app": "static", "files": "/var/www/static", "spa": true}, "static page"},
}

const probeScript = `cat > "${TMPDIR:-/tmp}/probe.py" <<'PY'
import http.server, os, subprocess
from urllib.parse import urlparse, parse_qs

def run(*command):
    done = subprocess.run(command, capture_output=True, text=True)
    return (done.stdout or done.stderr).strip().splitlines()[-1]

def database():
    url = os.environ.get("DATABASE_URL", "")
    u = urlparse(url)
    if u.scheme == "postgresql":
        return "postgresql " + run("psql", url, "-qAtc", "create table if not exists t (x int); delete from t; insert into t values (1); select 'rows ' || count(*) from t")
    if u.scheme == "mysql":
        socket = parse_qs(u.query)["socket"][0]
        login = ["--user=" + u.username] + (["--password=" + u.password] if u.password else [])
        return "mysql " + run("mariadb", *login, "--socket=" + socket, "--batch", "--skip-column-names", u.path[1:], "--execute",
                              "create table if not exists t (x int); delete from t; insert into t values (1); select concat('rows ', count(*)) from t")
    return "none"

class Handler(http.server.BaseHTTPRequestHandler):
    def do_GET(self):
        redis = os.environ.get("REDIS_URL", "")
        answer = database() + " redis " + (run("valkey-cli", "-s", urlparse(redis).path, "ping") if redis else "-")
        self.send_response(200)
        self.end_headers()
        self.wfile.write(answer.encode())

http.server.HTTPServer(("0.0.0.0", int(os.environ["PORT"])), Handler).serve_forever()
PY
exec python3 "${TMPDIR:-/tmp}/probe.py"`

const probePHP = `<?php
$u = parse_url(getenv("DATABASE_URL"));
parse_str($u["query"], $q);
$name = ltrim($u["path"], "/");
$db = $u["scheme"] == "mysql" ? new PDO("mysql:unix_socket={$q["socket"]};dbname=$name", $u["user"]) : new PDO("pgsql:host={$q["host"]};dbname=$name");
$db->exec("create table if not exists t (x int)");
$db->exec("delete from t");
$db->exec("insert into t values (1)");
echo $db->getAttribute(PDO::ATTR_DRIVER_NAME) . " rows " . $db->query("select count(*) from t")->fetchColumn();
`

// TestOwnAppsRun runs applications that are not in the list behind each web
// server.
func TestOwnAppsRun(t *testing.T) {
	if os.Getenv("NIXPLORE_VM_TESTS") == "" {
		t.Skip("set NIXPLORE_VM_TESTS=1 to boot virtual machines")
	}
	w, _ := Get("webapp")
	for _, server := range []string{"nginx", "caddy", "apache"} {
		t.Run(server, func(t *testing.T) {
			t.Parallel()
			f, target := &model.Flake{Name: "vm", Channel: "nixos-unstable"}, ""
			f.Units = []*model.Unit{{Kind: model.Package, Name: "probe", Package: &model.PackageSpec{Builder: "script", Script: probeScript, Inputs: []string{"python3", "postgresql", "mariadb.client", "valkey"}}}}
			names := slices.Sorted(maps.Keys(ownRecipes))
			for _, name := range names {
				answers := ownRecipes[name].answers.merge(Answers{"name": name, "domain": name + ".example.org", "webserver": server, "https": "self"})
				if target == "" {
					answers = answers.merge(Answers{"host": "machine", "user": "ops", "password": "x"})
				}
				next, res, err := w.Run(f, target, answers)
				if err != nil {
					t.Fatalf("%s: %v", name, err)
				}
				f, target = next, res.Unit
			}
			extra := `virtualisation.oci-containers.containers = lib.genAttrs [ "ctrpg" "ctr-mysql" ] (_: {
      imageFile = pkgs.dockerTools.buildLayeredImage {
        name = "localhost/probe";
        tag = "1";
        contents = [ pkgs.bashInteractive pkgs.coreutils ];
        extraCommands = "mkdir -m 1777 tmp";
        config.Cmd = [ (lib.getExe flake.packages.x86_64-linux.probe) ];
      };
    });
    environment.etc."probe.php".text = ''` + strings.ReplaceAll(probePHP, "${", "''${") + `'';`
			var s strings.Builder
			s.WriteString(`start_all()
machine.wait_for_unit("multi-user.target")
machine.succeed("mkdir -p /var/www/phppg/public && cp /etc/probe.php /var/www/phppg/public/index.php && cp /etc/probe.php /var/www/phpmysql/index.php && echo static page > /var/www/static/index.html")
problems = []
`)
			for _, name := range names {
				url, want := "https://"+name+".example.org/", ownRecipes[name].want
				if name == "static" {
					url += "some/route" // answered by the application itself
				}
				fmt.Fprintf(&s, "try:\n    machine.wait_until_succeeds(%q, timeout=60)\n    print(\"WORKS %s\")\nexcept Exception as e:\n    problems.append(%q)\n    print(\"BROKEN %s\", e)\n    print(machine.execute(%q)[1])\n",
					fmt.Sprintf("curl -fsSk --max-time 20 %s | grep -F '%s'", url, want), name, name, name,
					fmt.Sprintf("curl -sSik --max-time 20 %s | head -c 1500; systemctl --failed --no-pager; journalctl -b --no-pager -u %s -u podman-%s -u %s-database -u phpfpm-%s -n 30 | cut -c1-300", url, name, name, name, name))
			}
			s.WriteString("assert not problems, problems\n")
			out, errs, err := vmTest(t, f, 3072, extra, s.String())
			report(t, "own-"+server, out, errs, err)
		})
	}
}
