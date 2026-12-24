package wizard

import (
	"slices"
	"strings"

	"nixplore/internal/model"
)

// language is what a development shell provides for one language.
type language struct {
	Choice
	packages []string
	tools    []string // editor support, formatters and linters
	setup    func(b *build)
}

func lang(value, label, group string, packages, tools []string) language {
	return language{Choice: Choice{Value: value, Label: label, Group: group}, packages: packages, tools: tools}
}

func (l language) with(f func(*build)) language { l.setup = f; return l }

func (l language) help(s string) language { l.Help = s; return l }

const (
	lCommon = "Popular"
	lMore   = "More languages"
	lInfra  = "Infrastructure & documents"
)

func list(names string) []string { return strings.Fields(names) }

var languages = []language{
	lang("python", "Python", lCommon, nil, list("ruff pyright")).with(func(b *build) {
		python := b.Str("python_version")
		b.u.AddPackages(python)
		sh := b.u.Shell
		switch b.Str("python_manager") {
		case "uv":
			b.u.AddPackages("uv")
			sh.Env["UV_PYTHON_DOWNLOADS"] = "never" // downloaded interpreters do not run on NixOS
			sh.Env["UV_PYTHON"] = strings.TrimPrefix(python, "python")[:1] + "." + strings.TrimPrefix(python, "python")[1:]
			b.hook("[ ! -f .venv/bin/activate ] || . .venv/bin/activate")
		case "pip":
			b.hook("[ -d .venv ] || python -m venv .venv\n. .venv/bin/activate")
		case "poetry":
			b.u.AddPackages("poetry")
		}
		if b.Bool("python_wheels") {
			for _, p := range list("stdenv.cc.cc.lib zlib") {
				if !slices.Contains(sh.Libs, p) {
					sh.Libs = append(sh.Libs, p)
				}
			}
		}
	}),
	lang("node", "JavaScript and TypeScript", lCommon, nil, list("typescript-language-server prettier eslint")).help("With Node.js").with(func(b *build) {
		b.u.AddPackages(b.Str("node_version"))
		if m := b.Str("node_manager"); m != "npm" { // comes with Node.js
			b.u.AddPackages(m)
		}
	}),
	lang("go", "Go", lCommon, list("go"), list("gopls gotools golangci-lint delve")),
	lang("rust", "Rust", lCommon, nil, nil).with(func(b *build) {
		switch b.Str("rust_toolchain") {
		case "stable":
			b.u.AddPackages("fenix#stable.toolchain")
		case "nightly":
			b.u.AddPackages("fenix#latest.toolchain")
		default:
			b.u.AddPackages("cargo", "rustc", "rustfmt", "clippy")
			if b.Bool("editor_tools") {
				b.u.AddPackages("rust-analyzer")
			}
		}
		b.u.AddPackages("pkg-config")
	}),
	lang("java", "Java", lCommon, nil, list("jdt-language-server")).with(func(b *build) {
		b.u.AddPackages(b.Str("java_version"), b.Str("java_build"))
	}),
	lang("c", "C and C++", lCommon, list("cmake ninja gnumake pkg-config"), list("clang-tools gdb")),
	lang("php", "PHP", lCommon, list("phpPackages.composer"), list("phpactor")).with(func(b *build) { b.u.AddPackages(b.Str("php_version")) }),
	lang("dotnet", ".NET", lCommon, nil, list("roslyn-ls")).help("C# and F#").with(func(b *build) {
		b.u.AddPackages(b.Str("dotnet_version"))
		b.u.Shell.Env["DOTNET_CLI_TELEMETRY_OPTOUT"] = "1"
	}),

	lang("bun", "Bun", lMore, list("bun"), list("typescript-language-server prettier")).help("JavaScript runtime and package manager"),
	lang("deno", "Deno", lMore, list("deno"), nil).help("JavaScript runtime with TypeScript built in"),
	lang("kotlin", "Kotlin", lMore, list("jdk25 kotlin gradle"), list("kotlin-language-server")),
	lang("scala", "Scala", lMore, list("jdk25 scala_3 sbt"), list("metals")),
	lang("ruby", "Ruby", lMore, list("ruby_4_0"), list("ruby-lsp")).with(func(b *build) {
		b.hook("export GEM_HOME=\"$PWD/.gems\"\nexport PATH=\"$GEM_HOME/bin:$PATH\"")
	}),
	lang("elixir", "Elixir and Erlang", lMore, list("beam28Packages.elixir beam28Packages.erlang"), list("beam28Packages.elixir-ls")),
	lang("gleam", "Gleam", lMore, list("gleam beam28Packages.erlang"), nil),
	lang("haskell", "Haskell", lMore, list("ghc cabal-install"), list("haskell-language-server")),
	lang("ocaml", "OCaml", lMore, list("ocaml dune ocamlPackages.findlib"), list("ocamlPackages.ocaml-lsp ocamlformat")),
	lang("zig", "Zig", lMore, list("zig"), list("zls")),
	lang("lua", "Lua", lMore, list("lua5_4"), list("lua-language-server stylua")),
	lang("flutter", "Flutter and Dart", lMore, list("flutter"), nil),
	lang("r", "R", lMore, list("R"), nil),
	lang("julia", "Julia", lMore, list("julia"), nil),
	lang("crystal", "Crystal", lMore, list("crystal shards"), nil),
	lang("nim", "Nim", lMore, list("nim nimble"), nil),

	lang("nix", "Nix", lInfra, list("nixfmt"), list("nixd statix deadnix")),
	lang("shell", "Shell scripts", lInfra, list("shellcheck shfmt"), list("bash-language-server")),
	lang("terraform", "OpenTofu", lInfra, list("opentofu"), list("terraform-ls tflint")).help("Terraform-compatible infrastructure as code"),
	lang("kubernetes", "Kubernetes", lInfra, list("kubectl kubernetes-helm k9s"), list("kind")),
	lang("latex", "LaTeX", lInfra, list("texliveMedium"), list("texlab")),
	lang("typst", "Typst", lInfra, list("typst"), list("tinymist")),
}

// hook adds lines that run when the shell starts.
func (b *build) hook(lines string) {
	sh := b.u.Shell
	if !strings.Contains(sh.Hook, lines) {
		sh.Hook = strings.TrimSpace(sh.Hook + "\n" + lines)
	}
}

// devService is a server that runs from a development shell, without root
// and with its data in the project folder.
type devService struct {
	Choice
	packages    []string
	hook        string
	start, stop []string // parts of the scripts, helpers are added once
}

// Helpers of the scripts services-start and services-stop.
const (
	running = `# Reports whether the server NAME of this project is at work.
running() {
  [ -f "$DATA_DIR/$1.pid" ] && ps -o comm= -p "$(cat "$DATA_DIR/$1.pid")" 2> /dev/null | grep -q "$1"
}`
	launch = `# launch NAME PORT_VARIABLE COMMAND... starts a server and waits until it answers.
launch() {
  local name="$1" variable="$2" port="${!2}"
  shift 2
  if (: < "/dev/tcp/127.0.0.1/$port") 2> /dev/null; then
    echo "Another program uses port $port already. Set $variable to a free one." >&2
    return 1
  fi
  nohup "$@" > "$DATA_DIR/$name.log" 2>&1 < /dev/null &
  echo $! > "$DATA_DIR/$name.pid"
  for _ in $(seq 300); do
    ! (: < "/dev/tcp/127.0.0.1/$port") 2> /dev/null || return 0
    kill -0 $! 2> /dev/null || break
    sleep 0.1
  done
  tail -n 5 "$DATA_DIR/$name.log" >&2
  return 1
}`
	halt = `# halt NAME stops a server and waits until it is gone.
halt() {
  running "$1" || return 0
  kill "$(cat "$DATA_DIR/$1.pid")"
  for _ in $(seq 100); do
    running "$1" || return 0
    sleep 0.1
  done
  echo "$1 does not stop" >&2
}`
)

var devServices = []devService{
	{Choice: Choice{Value: "postgresql", Label: "PostgreSQL"}, packages: list("postgresql"),
		hook: `export PGDATA="$DATA_DIR/postgresql" PGHOST=127.0.0.1 PGPORT="${PGPORT:-5432}" PGUSER=postgres PGDATABASE=app
export DATABASE_URL="postgresql://$PGUSER@$PGHOST:$PGPORT/$PGDATABASE"`,
		start: []string{`if ! pg_ctl status > /dev/null 2>&1; then
  [ -d "$PGDATA" ] || initdb --username="$PGUSER" --auth=trust --encoding=UTF8 --no-locale > /dev/null
  pg_ctl start --wait --log="$DATA_DIR/postgresql.log" --options="-h $PGHOST -p $PGPORT -k ''" > /dev/null || {
    tail -n 5 "$DATA_DIR/postgresql.log"
    exit 1
  }
  createdb "$PGDATABASE" 2> /dev/null || true
fi
echo "PostgreSQL  $DATABASE_URL"`},
		stop: []string{`! pg_ctl status > /dev/null 2>&1 || pg_ctl stop --mode=fast > /dev/null`}},
	{Choice: Choice{Value: "mysql", Label: "MariaDB"}, packages: list("mariadb"),
		hook: `export MYSQL_HOST=127.0.0.1 MYSQL_TCP_PORT="${MYSQL_TCP_PORT:-3306}"
export MYSQL_URL="mysql://root@$MYSQL_HOST:$MYSQL_TCP_PORT/app"`,
		start: []string{running, launch, `if ! running mariadb; then
  [ -d "$DATA_DIR/mariadb" ] || mariadb-install-db --no-defaults --datadir="$DATA_DIR/mariadb" --auth-root-authentication-method=normal --skip-test-db > /dev/null
  # Paths of sockets are limited to about 100 characters.
  launch mariadb MYSQL_TCP_PORT mariadbd --no-defaults --datadir="$DATA_DIR/mariadb" --bind-address="$MYSQL_HOST" --port="$MYSQL_TCP_PORT" \
    --socket="$(mktemp --dry-run --tmpdir mariadb-XXXXXX.sock)"
  mariadb --no-defaults --skip-ssl --protocol=tcp --host="$MYSQL_HOST" --port="$MYSQL_TCP_PORT" --user=root --execute="CREATE DATABASE IF NOT EXISTS app"
fi
echo "MariaDB     $MYSQL_URL"`},
		stop: []string{running, halt, `halt mariadb`}},
	{Choice: Choice{Value: "redis", Label: "Valkey", Help: "Speaks the Redis protocol"}, packages: list("valkey"),
		hook: `export VALKEY_PORT="${VALKEY_PORT:-6379}"
export REDIS_URL="redis://127.0.0.1:$VALKEY_PORT"`,
		start: []string{running, launch, `mkdir -p "$DATA_DIR/valkey"
running valkey || launch valkey VALKEY_PORT valkey-server --bind 127.0.0.1 --port "$VALKEY_PORT" --dir "$DATA_DIR/valkey"
echo "Valkey      $REDIS_URL"`},
		stop: []string{running, halt, `halt valkey`}},
	{Choice: Choice{Value: "mail", Label: "Mailpit", Help: "Catches the mail your program sends and shows it in a browser"}, packages: list("mailpit"),
		hook: `export SMTP_PORT="${SMTP_PORT:-1025}" MAILPIT_PORT="${MAILPIT_PORT:-8025}"
export SMTP_URL="smtp://127.0.0.1:$SMTP_PORT"`,
		start: []string{running, launch, `running mailpit || launch mailpit SMTP_PORT mailpit --listen "127.0.0.1:$MAILPIT_PORT" --smtp "127.0.0.1:$SMTP_PORT" --database "$DATA_DIR/mailpit.db"
echo "Mailpit     http://127.0.0.1:$MAILPIT_PORT, SMTP on port $SMTP_PORT"`},
		stop: []string{running, halt, `halt mailpit`}},
}

const dataDir = `export DATA_DIR="${DATA_DIR:-$PWD/.data}"`

// devServices adds servers with one command to start and one to stop them.
func (b *build) devServices(ids []string) {
	sh := b.u.Shell
	script := func(name string) *model.File {
		for i := range sh.Scripts {
			if sh.Scripts[i].Path == name {
				return &sh.Scripts[i]
			}
		}
		return nil
	}
	for _, s := range devServices {
		if !slices.Contains(ids, s.Value) {
			continue
		}
		b.hook(dataDir)
		b.hook(s.hook)
		b.u.AddPackages(s.packages...)
		for _, x := range []struct {
			name, head string
			parts      []string
		}{
			{"services-start", "set -euo pipefail\nmkdir -p \"$DATA_DIR\"", s.start}, {"services-stop", "set -uo pipefail", s.stop}} {
			f := script(x.name)
			if f == nil {
				sh.Scripts = append(sh.Scripts, model.File{Path: x.name, Content: x.head + "\n"})
				f = &sh.Scripts[len(sh.Scripts)-1]
			}
			for _, part := range x.parts {
				if !strings.Contains(f.Content, part) {
					f.Content += "\n" + part + "\n"
				}
			}
		}
	}
	if len(ids) > 0 {
		note(b.u, "`services-start` starts the databases of this shell and `services-stop` stops them. Their data is kept in `.data`, delete the folder to begin again.")
		b.res.Next = append(b.res.Next, "Run `services-start` inside of the shell to start the databases.")
	}
}

var devTools = []Choice{
	{Value: "git", Label: "Git"},
	{Value: "gh", Label: "GitHub CLI"},
	{Value: "just", Label: "just", Help: "Runs the commands of a project"},
	{Value: "go-task", Label: "Task", Help: "Like make, in YAML"},
	{Value: "gnumake", Label: "GNU Make"},
	{Value: "pre-commit", Label: "pre-commit", Help: "Checks before every commit"},
	{Value: "lefthook", Label: "Lefthook", Help: "Fast Git hooks"},
	{Value: "docker-compose", Label: "Docker Compose", Help: "Needs Docker or Podman on your system"},
	{Value: "jq", Label: "jq", Help: "Works with JSON"},
	{Value: "httpie", Label: "HTTPie", Help: "Talks to web APIs"},
	{Value: "hurl", Label: "Hurl", Help: "Tests web APIs from plain text files"},
	{Value: "watchexec", Label: "watchexec", Help: "Runs a command when files change"},
	{Value: "act", Label: "act", Help: "Runs GitHub Actions on your computer"},
	{Value: "awscli2", Label: "AWS CLI"},
	{Value: "google-cloud-sdk", Label: "Google Cloud CLI"},
	{Value: "azure-cli", Label: "Azure CLI"},
}

func init() {
	var langs, servers []Choice
	for _, l := range languages {
		langs = append(langs, l.Choice)
	}
	for _, s := range devServices {
		servers = append(servers, s.Choice)
	}
	is := func(l string) []Cond { return when("languages", l) }
	register(&Wizard{
		ID: "devshell", Title: "Development shell", Icon: "terminal", Group: develop, Kind: model.Shell, Extends: true,
		Summary: "Compilers, tools and databases for a project, the same for everyone who works on it.",
		Steps: []Step{
			{ID: "languages", Title: "Languages", Fields: []Field{
				{ID: "languages", Label: "What do you work with?", Type: Multi, Choices: langs},
				{ID: "python_version", Label: "Python version", Type: Select, Default: "python314", ShowIf: is("python"), Choices: []Choice{
					{Value: "python314", Label: "3.14"}, {Value: "python315", Label: "3.15", Help: "Newest, some packages may not support it yet"}, {Value: "python313", Label: "3.13"}, {Value: "python312", Label: "3.12"}}},
				{ID: "python_manager", Label: "Python packages with", Type: Select, Default: "uv", ShowIf: is("python"), Choices: []Choice{
					{Value: "uv", Label: "uv", Help: "Fast, manages versions and environments"}, {Value: "pip", Label: "pip and venv", Help: "Creates .venv on its own"}, {Value: "poetry", Label: "Poetry"}}},
				{ID: "python_wheels", Label: "Run prebuilt Python packages", Type: Bool, Default: true, Advanced: true, ShowIf: is("python"),
					Help: "Packages such as NumPy bring compiled code that looks for system libraries. This makes them visible."},
				{ID: "node_version", Label: "Node.js version", Type: Select, Default: "nodejs_24", ShowIf: is("node"), Choices: []Choice{
					{Value: "nodejs_24", Label: "24", Help: "Long-term support"}, {Value: "nodejs_26", Label: "26", Help: "Newest"}, {Value: "nodejs_22", Label: "22", Help: "Older long-term support"}}},
				{ID: "node_manager", Label: "JavaScript packages with", Type: Select, Default: "npm", ShowIf: is("node"), Choices: []Choice{
					{Value: "npm", Label: "npm"}, {Value: "pnpm", Label: "pnpm"}, {Value: "yarn", Label: "Yarn"}, {Value: "bun", Label: "Bun"}}},
				{ID: "rust_toolchain", Label: "Rust toolchain", Type: Select, Default: "nixpkgs", ShowIf: is("rust"), Choices: []Choice{
					{Value: "nixpkgs", Label: "From nixpkgs", Help: "The version that nixpkgs builds its packages with"}, {Value: "stable", Label: "Latest stable", Help: "From the fenix flake"}, {Value: "nightly", Label: "Nightly", Help: "From the fenix flake"}}},
				{ID: "java_version", Label: "Java version", Type: Select, Default: "jdk25", ShowIf: is("java"), Choices: []Choice{
					{Value: "jdk25", Label: "25", Help: "Long-term support"}, {Value: "jdk21", Label: "21", Help: "Long-term support"}, {Value: "jdk17", Label: "17", Help: "Long-term support"}}},
				{ID: "java_build", Label: "Build tool", Type: Select, Default: "maven", ShowIf: is("java"), Choices: []Choice{{Value: "maven", Label: "Maven"}, {Value: "gradle", Label: "Gradle"}}},
				{ID: "php_version", Label: "PHP version", Type: Select, Default: "php85", ShowIf: is("php"), Choices: []Choice{{Value: "php85", Label: "8.5"}, {Value: "php84", Label: "8.4"}, {Value: "php83", Label: "8.3"}}},
				{ID: "dotnet_version", Label: ".NET version", Type: Select, Default: "dotnet-sdk_10", ShowIf: is("dotnet"), Choices: []Choice{
					{Value: "dotnet-sdk_10", Label: "10", Help: "Long-term support"}, {Value: "dotnet-sdk_11", Label: "11", Help: "Newest"}}},
				{ID: "editor_tools", Label: "Add language servers, formatters and linters", Type: Bool, Default: true, Help: "Editors use them for completion and hints."},
			}},
			{ID: "services", Title: "Databases and tools", Fields: []Field{
				{ID: "services", Label: "Start with the project", Type: Multi, Choices: servers, Help: "They run without root, listen only on your computer and keep their data in the project folder."},
				{ID: "tools", Label: "Tools", Type: Multi, Default: []string{"git"}, Choices: devTools},
				{ID: "packages", Label: "More packages", Type: Packages, Help: "Anything from nixpkgs."},
			}},
			{ID: "details", Title: "Details", Fields: []Field{
				{ID: "name", Label: "Name", Type: Text, Check: "flake", Required: true, Default: "default", ShowIf: []Cond{newMachine},
					Help: "`nix develop` starts the shell called default. Others are started by name."},
				{ID: "env", Label: "Environment variables", Type: Lines, Check: "env", Placeholder: "LOG_LEVEL=debug", Help: "One NAME=value per line. Do not put secrets here, they would be public in your flake."},
				{ID: "hook", Label: "Commands to run when the shell starts", Type: Long, Advanced: true, Placeholder: "npm install"},
			}},
		},
		build: buildShell,
	})
}

func buildShell(b *build) error {
	if !b.existing {
		b.u = b.add(model.Shell, b.Str("name"))
	}
	u := b.u
	if u.Shell == nil {
		u.Shell = &model.ShellSpec{}
	}
	if u.Shell.Env == nil {
		u.Shell.Env = map[string]string{}
	}
	var titles []string
	for _, l := range languages {
		if !b.Has("languages", l.Value) {
			continue
		}
		titles = append(titles, l.Label)
		if l.setup != nil {
			l.setup(b)
		}
		u.AddPackages(l.packages...)
		if b.Bool("editor_tools") {
			u.AddPackages(l.tools...)
		}
	}
	if u.Description == "" && len(titles) > 0 {
		u.Description = "Development shell for " + sentence(titles)
	}
	b.devServices(b.List("services"))
	u.AddPackages(b.List("tools")...)
	u.AddPackages(b.List("packages")...)
	for k, v := range b.env() {
		u.Shell.Env[k] = v.(string)
	}
	if h := b.Str("hook"); h != "" {
		b.hook(h)
	}
	if len(u.Shell.Env) == 0 {
		u.Shell.Env = nil
	}
	b.res.Next = append(b.res.Next, "Start the shell with `nix develop` in the folder of your project. With direnv it starts on its own when you enter the folder.")
	return nil
}

// sentence joins names the way people write them.
func sentence(names []string) string {
	switch n := len(names); n {
	case 0:
		return ""
	case 1:
		return names[0]
	default:
		return strings.Join(names[:n-1], ", ") + " and " + names[n-1]
	}
}
