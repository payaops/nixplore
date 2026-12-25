package cli

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/spf13/cobra"

	"nixplore/internal/agent"
	"nixplore/internal/app"
	"nixplore/internal/deploy"
	"nixplore/internal/hosting"
	"nixplore/internal/mail"
	"nixplore/internal/server"
	"nixplore/internal/store"
)

// extras adds the commands that are not operations.
func (c *cli) extras(root *cobra.Command) {
	const group = "Server"
	c.buildMachine(root)

	var cfg server.Config
	var opts serveOptions
	serve := c.command(root, command{use: "serve", short: "Start the web server", group: group, min: 0, max: 0,
		long: "Starts the web pages, the REST API, the MCP endpoint and the git server.\n\n" +
			"Without --accounts everything belongs to you, and only you can log in, from this computer. With --listen 0.0.0.0:7474 other machines in the " +
			"network reach your published flakes and the install links, but nothing else.\n\n" +
			"With --accounts people log in with a name and a password. Put a web server with a certificate in front of it when it can be reached from the internet.\n\n" +
			"--mail-server lets them log in with a link that is sent to their address, and --github-client-id, --google-client-id and --microsoft-client-id with an account there. Accounts are still created by an administrator, unless " +
			"--sign-up lets everybody create one, with the role member or the one of --sign-up-role. The role builder also runs Nix, " +
			"and with it the code of a flake.\n\n" +
			"--build-on gives each job a machine of its own, which disappears afterwards: a virtual machine on this computer, or a server at a cloud provider. " +
			"--sign-up-role builder needs that, and gets limits for each account, see the options --limit-….\n\n" +
			"With a client ID for GitHub, GitLab or Codeberg people connect their account there with one click, and nixplore creates mirrors in it. Without one they enter an " +
			"access token instead. To get an ID, register an OAuth application there, with the callback address URL/login/SERVICE/callback, such as " +
			"https://nix.example.org/login/github/callback. GitLab also asks for scopes: choose api and read_user.",
		run: func(cmd *cobra.Command, args []string) error { return c.serve(cmd.Context(), cfg, opts) }})
	serve.Example = `  nixplore serve
  nixplore serve --listen 0.0.0.0:7474
  nixplore serve --accounts --url https://nix.example.org
  nixplore serve --accounts --url https://nix.example.org --github-client-id ID --github-client-secret-file FILE
  nixplore serve --accounts --url https://nix.example.org --github-client-id ID --github-client-secret-file FILE --sign-up --sign-up-role builder --build-on hetzner --build-token-file FILE
  nixplore serve --accounts --url https://nix.example.org --mail-server smtp://user@mail.example.org --mail-password-file FILE --mail-from nixplore@example.org`
	f := serve.Flags()
	f.StringVar(&cfg.Listen, "listen", "127.0.0.1:7474", "address and port to listen on")
	f.StringVar(&cfg.URL, "url", "", "public address, when it is different; used in links")
	f.StringVar(&cfg.Contact, "contact", "", "with --accounts: who runs the website, for its privacy policy and terms of use; an email address, such as \"Jane Doe <jane@example.org>\", or the address of a page")
	f.BoolVar(&opts.accounts, "accounts", false, "people log in with a name and a password")
	f.StringVar(&opts.admin, "admin", "", "with --accounts: create this administrator when the account does not exist")
	f.StringVar(&opts.passwordFile, "admin-password-file", "", "file with the password for --admin")
	f.BoolVar(&opts.signUp, "sign-up", false, "with --accounts: everybody can create an account, by email or with an account at GitHub, Google or Microsoft")
	f.StringVar(&opts.signUpRole, "sign-up-role", string(store.Member), "with --sign-up: role of the new accounts, member or builder")
	f.StringVar(&opts.mailServer, "mail-server", "", "server that sends login links, such as smtp://user@mail.example.org:587 or smtps://…")
	f.StringVar(&opts.mailPasswordFile, "mail-password-file", "", "file with the password for the user of --mail-server")
	f.StringVar(&opts.mailFrom, "mail-from", "", "sender of the messages, such as nixplore@example.org")
	opts.clients = map[hosting.ID]*clientOptions{}
	for _, s := range hosting.Services() {
		x := &clientOptions{}
		opts.clients[s.ID] = x
		f.StringVar(&x.id, string(s.ID)+"-client-id", "", "client ID of the OAuth application at "+s.Apps)
		f.StringVar(&x.secretFile, string(s.ID)+"-client-secret-file", "", "file with the client secret for --"+string(s.ID)+"-client-id")
	}
	opts.builds.flags(f)
	f.IntVar(&opts.jobs, "jobs", 0, "number of jobs that run Nix at the same time, 2 by default; quick jobs do not wait for them")
	f.BoolVar(&cfg.NoSync, "no-sync", false, "do not refresh the search index every week")
	f.BoolVar(&opts.noOpen, "no-open", false, "do not open the browser")

	c.command(root, command{use: "open", short: "Open nixplore in the browser", group: group, min: 0, max: 0,
		long: "Opens the pages of a running \"nixplore serve\" in the browser and logs you in. The address is printed as well; do not give it to others.",
		run: func(cmd *cobra.Command, args []string) error {
			a, err := app.Open(app.Config{Dir: c.dir})
			if err != nil {
				return err
			}
			defer a.Close()
			address, err := server.LoginURL(a, a.Local)
			if err != nil {
				return err
			}
			if c.json {
				return c.print(map[string]string{"url": address})
			}
			c.printf("%s\n", address)
			browse(address)
			return nil
		}})

	c.command(root, command{use: "mcp", short: "Serve AI agents over standard input and output", group: group, min: 0, max: 0,
		long: "Speaks the Model Context Protocol on standard input and output. Agents start this command themselves, for example:\n\n" +
			"  claude mcp add nixplore -- nixplore mcp\n\nA running server offers the same tools at the address /mcp.",
		run: func(cmd *cobra.Command, args []string) error { return c.mcp(cmd.Context()) }})

	var user, name string
	login := c.command(root, command{use: "login URL", short: "Use a nixplore server from the command line", group: group, min: 1, max: 1,
		long: "Remembers a server and an access token for it, so that all commands work there. Enter your name and password, or use --server-token with a token " +
			"from the settings of your account. Scripts can also give --user and send the password to standard input.",
		run: func(cmd *cobra.Command, args []string) error { return c.login(cmd.Context(), args[0], user, name) }})
	login.Flags().StringVar(&user, "user", "", "name of your account")
	login.Flags().StringVar(&name, "name", "", "name for the access token, this computer by default")

	c.command(root, command{use: "logout", short: "Go back to the files of this account", group: group, min: 0, max: 0,
		long: "Forgets the server and deletes the access token that login created.",
		run:  func(cmd *cobra.Command, args []string) error { return c.logout(cmd.Context()) }})

	c.command(root, command{use: "api [OPERATION] [JSON]", short: "List the operations, or call one", group: group, min: 0, max: 2,
		long: "Without arguments it lists all operations with the JSON schema of their input. With a name and a JSON object it performs the operation. " +
			"The REST API and the MCP server use the same names and parameters.",
		run: func(cmd *cobra.Command, args []string) error {
			if len(args) == 0 {
				if c.json {
					return c.print(server.Operations(app.Ops()))
				}
				for _, g := range app.Groups {
					c.section(g)
					var rows [][]string
					for _, o := range app.Ops() {
						if o.Group == g {
							rows = append(rows, []string{o.Name, o.Title})
						}
					}
					c.table(rows, c.style.bold)
				}
				c.printf("\nSee the parameters with: nixplore api --json, or nixplore api NAME --help\n")
				return nil
			}
			o := app.Lookup(args[0])
			if o == nil {
				return &app.Problem{Code: app.NotFound, Message: fmt.Sprintf("there is no operation %q, list them with: nixplore api", args[0])}
			}
			in := map[string]any{}
			if len(args) == 2 {
				if err := c.decode("JSON", args[1], &in); err != nil {
					return err
				}
			}
			c.json = true
			return c.run(cmd.Context(), o, in)
		}})

	c.command(root, command{use: "guide", short: "Explain nixplore to agents and scripts", group: group, min: 0, max: 0,
		run: func(cmd *cobra.Command, args []string) error {
			fmt.Fprint(c.out, agent.Guide())
			return nil
		}})

	c.command(root, command{use: "script", short: "Print the script that installs Nix and a configuration", group: group, min: 0, max: 0,
		long: "Prints a shell script that installs Nix when it is missing, and then a configuration made with nixplore. It works on NixOS, in the NixOS live " +
			"system, on other Linux distributions and on macOS:\n\n  nixplore script > install.sh\n  sh install.sh --help",
		run: func(cmd *cobra.Command, args []string) error {
			fmt.Fprint(c.out, deploy.Script(deploy.Settings{}))
			return nil
		}})

	c.command(root, command{use: "version", short: "Show the version", group: group, min: 0, max: 0,
		run: func(cmd *cobra.Command, args []string) error {
			if c.json {
				return c.print(map[string]string{"version": app.Version})
			}
			c.printf("nixplore %s\n", app.Version)
			return nil
		}})

	completion := c.command(root, command{use: "completion SHELL", short: "Print the completions for bash, zsh or fish", group: group, min: 1, max: 1,
		run: func(cmd *cobra.Command, args []string) error {
			switch args[0] {
			case "bash":
				return root.GenBashCompletionV2(c.out, true)
			case "zsh":
				return root.GenZshCompletion(c.out)
			case "fish":
				return root.GenFishCompletion(c.out, true)
			}
			return &app.Problem{Code: app.Invalid, Message: "completions are available for bash, zsh and fish"}
		}})
	completion.ValidArgs = []string{"bash", "zsh", "fish"}
}

type serveOptions struct {
	accounts, noOpen    bool
	admin, passwordFile string
	jobs                int

	signUp                                 bool
	signUpRole                             string
	mailServer, mailPasswordFile, mailFrom string
	clients                                map[hosting.ID]*clientOptions

	builds buildOptions
}

type clientOptions struct{ id, secretFile string }

// secretFrom reads a file with a password.
func secretFrom(option, file string) (string, error) {
	data, err := os.ReadFile(file)
	if err != nil {
		return "", err
	}
	s := strings.TrimSpace(string(data))
	if s == "" {
		return "", &app.Problem{Code: app.Invalid, Message: fmt.Sprintf("the file %s for --%s is empty", file, option)}
	}
	return s, nil
}

// config turns the options into the settings of the application.
func (o *serveOptions) config(dir, url string) (app.Config, error) {
	cfg := app.Config{Dir: dir, URL: url, Accounts: o.accounts, Parallel: o.jobs, SignUp: o.signUp, NewRole: store.Role(o.signUpRole), Clients: map[hosting.ID]hosting.Client{}}
	invalid := func(format string, args ...any) (app.Config, error) {
		return cfg, &app.Problem{Code: app.Invalid, Message: fmt.Sprintf(format, args...)}
	}
	for id, x := range o.clients {
		if (x.id == "") != (x.secretFile == "") {
			return invalid("--%s-client-id and --%s-client-secret-file belong together", id, id)
		}
		if x.id == "" {
			continue
		}
		s, err := secretFrom(string(id)+"-client-secret-file", x.secretFile)
		if err != nil {
			return cfg, err
		}
		cfg.Clients[id] = hosting.Client{ID: x.id, Secret: s}
	}
	if o.mailServer != "" {
		switch {
		case !o.accounts:
			return invalid("--mail-server is for logging in, it needs --accounts")
		case url == "":
			// Links in messages must not depend on what a request claims.
			return invalid("--mail-server needs --url, the messages contain links to it")
		case o.mailFrom == "":
			return invalid("--mail-server needs --mail-from, the sender of the messages")
		}
		password := ""
		var err error
		if o.mailPasswordFile != "" {
			if password, err = secretFrom("mail-password-file", o.mailPasswordFile); err != nil {
				return cfg, err
			}
		}
		if cfg.Mail, err = mail.New(o.mailServer, password, o.mailFrom); err != nil {
			return invalid("%s", err)
		}
	} else if o.mailFrom != "" || o.mailPasswordFile != "" {
		return invalid("--mail-from and --mail-password-file need --mail-server")
	}
	login := slices.ContainsFunc(hosting.Services(), func(s *hosting.Service) bool { _, ok := cfg.Clients[s.ID]; return ok && s.Login })
	if o.signUp && (!o.accounts || !login && cfg.Mail == nil) {
		return invalid("--sign-up needs --accounts, and --mail-server, --github-client-id, --google-client-id or --microsoft-client-id to know who somebody is")
	}
	switch cfg.NewRole {
	case "", store.Member:
	case store.Builder:
		if !o.signUp {
			return invalid("--sign-up-role needs --sign-up")
		}
	default:
		return invalid("--sign-up-role is member or builder, not %q", o.signUpRole)
	}
	return cfg, o.builds.config(&cfg)
}

func (c *cli) serve(ctx context.Context, cfg server.Config, o serveOptions) error {
	if c.server != "" {
		return &app.Problem{Code: app.Invalid, Message: "--server is about using another server, leave it out"}
	}
	settings, err := o.config(c.dir, cfg.URL)
	if err != nil {
		return err
	}
	a, err := app.Open(settings)
	if err != nil {
		return err
	}
	defer a.Close()
	level := slog.LevelInfo
	if c.verbose {
		level = slog.LevelDebug
	}
	cfg.Log = slog.New(slog.NewTextHandler(c.err, &slog.HandlerOptions{Level: level}))
	if !o.accounts {
		if _, err := a.LocalActor(ctx); err != nil {
			return err
		}
	} else if o.admin != "" {
		if err := ensureAdmin(ctx, a, o.admin, o.passwordFile); err != nil {
			return err
		}
	}
	cfg.Ready = func(local, public string) {
		if o.accounts {
			fmt.Fprintf(c.err, "nixplore is running at %s\n", public)
			if fresh, err := withoutAdmin(ctx, a); err == nil && fresh {
				if k, err := server.Key(a); err == nil {
					fmt.Fprintf(c.err, "Create the first account at %s/setup?key=%s\n", public, k)
				}
			}
			return
		}
		// Only this computer can log in, whatever the address for others is.
		link, err := server.LoginURL(a, local)
		if err != nil {
			fmt.Fprintln(c.err, err)
			return
		}
		fmt.Fprintf(c.err, "nixplore is running. Open it with this link, it logs you in:\n\n  %s\n\n", link)
		if local != public {
			fmt.Fprintf(c.err, "Other machines reach install links and published flakes at %s\n", public)
		}
		fmt.Fprintln(c.err, "Stop it with Ctrl+C.")
		if !o.noOpen && isTerminal(c.out) && os.Getenv("SSH_CONNECTION") == "" {
			browse(link)
		}
	}
	return server.Run(ctx, a, cfg)
}

// withoutAdmin reports whether nobody can log in as an administrator yet.
func withoutAdmin(ctx context.Context, a *app.App) (bool, error) {
	users, err := a.Store.Users(ctx)
	return !slices.ContainsFunc(users, func(u *store.User) bool { return u.IsAdmin() && u.Password != "" }), err
}

// ensureAdmin creates the administrator of a server that is set up by a
// configuration.
func ensureAdmin(ctx context.Context, a *app.App, name, passwordFile string) error {
	if _, err := a.Store.User(ctx, name); err == nil {
		return nil
	} else if !errors.Is(err, store.ErrNotFound) {
		return err
	}
	if passwordFile == "" {
		return &app.Problem{Code: app.Invalid, Message: "--admin needs --admin-password-file"}
	}
	password, err := os.ReadFile(passwordFile)
	if err != nil {
		return err
	}
	_, err = a.CreateUser(ctx, app.UserRequest{Name: name, Role: store.Admin, Password: strings.TrimRight(string(password), "\r\n")})
	return err
}

// browse opens an address in the browser, if there is one.
func browse(address string) {
	program := "xdg-open"
	if runtime.GOOS == "darwin" {
		program = "open"
	} else if os.Getenv("DISPLAY") == "" && os.Getenv("WAYLAND_DISPLAY") == "" {
		return
	}
	cmd := exec.Command(program, address)
	if cmd.Start() == nil {
		go cmd.Wait()
	}
}

func (c *cli) mcp(ctx context.Context) error {
	if err := c.connect(ctx); err != nil {
		return err
	}
	me, err := c.backend.call(ctx, app.Lookup("whoami"), nil)
	if err != nil {
		return err
	}
	who := app.Actor{User: me.(*app.Me).User, Scope: me.(*app.Me).Scope}
	s := agent.New(agent.Tools(who), c.backend.call)
	err = s.Run(ctx, &mcp.IOTransport{Reader: readCloser{c.reader}, Writer: writeCloser{c}})
	if ctx.Err() != nil {
		return nil
	}
	return err
}

type readCloser struct{ *bufio.Reader }

func (readCloser) Close() error { return nil }

type writeCloser struct{ c *cli }

func (w writeCloser) Write(p []byte) (int, error) { return w.c.out.Write(p) }
func (w writeCloser) Close() error                { return nil }

func (c *cli) login(ctx context.Context, address, user, name string) error {
	base, err := serverAddress(address)
	if err != nil {
		return err
	}
	if name == "" {
		name, _ = os.Hostname()
	}
	b := &remoteBackend{base: base, token: c.serverToken}
	l := login{Server: base, Token: c.serverToken}
	if b.token == "" {
		b.token = os.Getenv("NIXPLORE_TOKEN")
		l.Token = b.token
	}
	if b.token == "" {
		password := ""
		if c.person {
			if user == "" {
				if user, err = c.ask("User name:"); err != nil {
					return err
				}
			}
			if password, err = c.askSecret("Password:"); err != nil {
				return err
			}
		} else if user != "" && !isTerminal(c.in) {
			line, _ := c.reader.ReadString('\n')
			password = strings.TrimRight(line, "\r\n")
		}
		if password == "" {
			return &app.Problem{Code: app.Invalid, Message: "without a terminal, use --server-token or NIXPLORE_TOKEN, or --user NAME with the password on standard input"}
		}
		in, _ := json.Marshal(map[string]string{"name": user, "password": password, "client": name})
		body, err := b.post(ctx, "/api/login", in)
		if err != nil {
			return err
		}
		var t app.NewToken
		if err := json.Unmarshal(body, &t); err != nil {
			return err
		}
		b.token, l.Token, l.ID = t.Secret, t.Secret, t.ID
	}
	me, err := b.call(ctx, app.Lookup("whoami"), nil)
	if err != nil {
		return err
	}
	file, err := loginFile()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		return err
	}
	data, _ := json.MarshalIndent(l, "", "  ")
	if err := os.WriteFile(file, append(data, '\n'), 0o600); err != nil {
		return err
	}
	if c.json {
		return c.print(me)
	}
	c.printf("Logged in to %s as %s. All commands use this server now.\n", base, me.(*app.Me).Name)
	return nil
}

func (c *cli) logout(ctx context.Context) error {
	l := readLogin()
	if l.Server == "" {
		return &app.Problem{Code: app.NotFound, Message: "you are not logged in to a server"}
	}
	if l.ID != 0 {
		in, _ := json.Marshal(app.TokenRef{ID: l.ID})
		b := &remoteBackend{base: l.Server, token: l.Token}
		if _, err := b.call(ctx, app.Lookup("revoke_token"), in); err != nil {
			fmt.Fprintf(c.err, "The access token could not be deleted on the server: %s\n", err)
		}
	}
	file, err := loginFile()
	if err != nil {
		return err
	}
	if err := os.Remove(file); err != nil {
		return err
	}
	return c.print(app.Done{Done: "Logged out of " + l.Server + ". Commands work on the files of this account again."})
}
