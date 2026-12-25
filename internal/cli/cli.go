// Package cli is the command line of nixplore. Most commands are generated
// from the operations of the application, so whatever the browser and the
// MCP server can do is possible here as well.
package cli

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"slices"
	"strings"
	"syscall"

	"github.com/spf13/cobra"
	"golang.org/x/term"

	"nixplore/internal/app"
	"nixplore/internal/store"
	"nixplore/internal/strict"
	"nixplore/internal/vet"
)

// Exit codes. They are documented for scripts and agents.
const (
	exitOK          = 0
	exitFailed      = 1
	exitInvalid     = 2
	exitNotFound    = 3
	exitNotAllowed  = 4
	exitConflict    = 5
	exitRejected    = 6 // the flake has errors
	exitUnavailable = 7
	exitLimited     = 8
	exitInterrupted = 130
)

func exitCode(p *app.Problem) int {
	switch p.Code {
	case app.Invalid:
		return exitInvalid
	case app.NotFound:
		return exitNotFound
	case app.Unauthorized, app.Forbidden:
		return exitNotAllowed
	case app.Conflict:
		return exitConflict
	case app.Rejected:
		return exitRejected
	case app.Unavailable:
		return exitUnavailable
	case app.Limited:
		return exitLimited
	}
	return exitFailed
}

// exit ends a command with a code after everything has been printed.
type exit int

func (e exit) Error() string { return fmt.Sprintf("exit code %d", int(e)) }

type cli struct {
	in       io.Reader
	out, err io.Writer
	reader   *bufio.Reader // of in, for questions
	person   bool          // somebody can answer questions
	style    style

	json, yes, detach, noInput, verbose bool
	looking                             bool // at a job that somebody else started
	server, serverToken, dir            string

	backend backend
}

// Main runs the command line and returns the exit code.
func Main(args []string, in io.Reader, out, errs io.Writer) int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	c := &cli{in: in, out: out, err: errs, reader: bufio.NewReader(in)}
	defer func() {
		if c.backend != nil {
			c.backend.close()
		}
	}()
	c.style = newStyle(out)
	root := c.root()
	root.SetArgs(args)
	root.SetIn(in)
	root.SetOut(out)
	root.SetErr(errs)
	err := root.ExecuteContext(ctx)
	if err != nil {
		var word, at string
		if n, _ := fmt.Sscanf(err.Error(), "unknown command %q for %q", &word, &at); n == 2 {
			err = lookFor(root, word, at)
		}
	}
	var e exit
	switch {
	case err == nil:
		return exitOK
	case errors.As(err, &e):
		return int(e)
	case ctx.Err() != nil:
		fmt.Fprintln(errs, "interrupted")
		return exitInterrupted
	}
	return c.fail(err)
}

// lookFor explains a command that does not exist. Many commands are in a
// group, so it looks for the word everywhere.
func lookFor(root *cobra.Command, word, at string) error {
	names := map[string][]string{} // word -> commands
	known := map[string]bool{}
	var walk func(*cobra.Command)
	walk = func(x *cobra.Command) {
		for _, y := range x.Commands() {
			if y.IsAvailableCommand() {
				names[y.Name()] = append(names[y.Name()], y.CommandPath())
				known[y.Name()] = true
				walk(y)
			}
		}
	}
	walk(root)
	found := names[word]
	if found == nil {
		for _, n := range strict.Similar(word, known) {
			found = append(found, names[n]...)
		}
	}
	message := fmt.Sprintf("unknown command %q for %q", word, at)
	if len(found) > 0 {
		message += ", did you mean: " + strings.Join(found[:min(4, len(found))], ", ") + "?"
	} else {
		message += ", see: nixplore --help"
	}
	return &app.Problem{Code: app.Invalid, Message: message}
}

func isTerminal(x any) bool {
	f, ok := x.(*os.File)
	return ok && term.IsTerminal(int(f.Fd()))
}

const long = `nixplore makes Nix configurations: development shells, Home Manager, NixOS,
nix-darwin and system-manager configurations, disk layouts, images and packages,
all as ordinary flakes.

Start with "nixplore new" for a guided setup, or "nixplore serve" to work in the
browser. Agents and scripts find everything they need in "nixplore guide".`

func (c *cli) root() *cobra.Command {
	root := &cobra.Command{
		Use: "nixplore", Short: "Make Nix configurations and packages", Long: long,
		SilenceErrors: true, SilenceUsage: true,
		CompletionOptions: cobra.CompletionOptions{HiddenDefaultCmd: true},
		PersistentPreRun: func(*cobra.Command, []string) {
			c.person = !c.noInput && !c.json && isTerminal(c.in) && isTerminal(c.err)
		},
	}
	f := root.PersistentFlags()
	f.BoolVar(&c.json, "json", false, "print the result, or the error, as JSON")
	f.BoolVarP(&c.yes, "yes", "y", false, "do not ask before something is deleted")
	f.BoolVar(&c.detach, "detach", false, "start jobs without waiting for them; needs a server")
	f.BoolVar(&c.noInput, "no-input", false, "never ask questions")
	f.BoolVarP(&c.verbose, "verbose", "v", false, "show the complete output of jobs")
	f.StringVar(&c.server, "server", "", "use a nixplore server instead of the files of this account (also NIXPLORE_SERVER)")
	f.StringVar(&c.serverToken, "server-token", "", "access token for the server (also NIXPLORE_TOKEN)")
	f.StringVar(&c.dir, "data", "", "folder where everything is stored (also NIXPLORE_DIR)")

	for _, g := range app.Groups {
		root.AddGroup(&cobra.Group{ID: g, Title: g + ":"})
	}
	root.AddGroup(&cobra.Group{ID: "Server", Title: "Server and agents:"})
	for _, o := range app.Ops() {
		c.add(root, o)
	}
	c.shortcuts(root)
	c.extras(root)
	c.followJob(root)
	root.SetHelpCommandGroupID("Server")
	root.SetUsageTemplate(usage)
	return root
}

const usage = `Usage:{{if and .Runnable (not .HasAvailableSubCommands)}}
  {{.UseLine}}{{end}}{{if .HasAvailableSubCommands}}
  {{.CommandPath}} COMMAND{{end}}{{if .HasExample}}

Examples:
{{.Example}}{{end}}{{if .HasAvailableSubCommands}}{{$cmds := .Commands}}{{if eq (len .Groups) 0}}

Commands:{{range $cmds}}{{if .IsAvailableCommand}}
  {{rpad .Name .NamePadding }} {{.Short}}{{end}}{{end}}{{else}}{{range $group := .Groups}}

{{.Title}}{{range $cmds}}{{if (and (eq .GroupID $group.ID) .IsAvailableCommand)}}
  {{rpad .Name .NamePadding }} {{.Short}}{{end}}{{end}}{{end}}{{end}}{{end}}{{if .HasAvailableLocalFlags}}

Options:
{{.LocalFlags.FlagUsages | trimTrailingWhitespaces}}{{end}}{{if and .HasAvailableInheritedFlags .HasParent}}

Options of all commands: see "nixplore --help"{{end}}
`

// groupTitles describe commands that only have subcommands.
var groupTitles = map[string]string{
	"release": "Save the code and lock file as a release", "deploy": "Put configurations to use", "link": "Install with one command, also private flakes",
	"mirror": "Push releases to other git servers", "job": "Follow and stop jobs", "wizard": "Answer questions, get a configuration",
	"account": "Your account", "token": "Access tokens for scripts and agents", "user": "Accounts on a server", "index": "Update the search index",
	"cloud": "Servers with your configurations in your account at a cloud provider", "results": "Images that were built",
	"unit": "Add and remove units", "file": "Add and remove files", "module": "Use modules and packages of other flakes",
}

// split takes the form of a command apart: its words and its parameters.
func split(use string) (words, params []string) {
	for _, w := range strings.Fields(use) {
		if w == strings.ToUpper(w) {
			params = append(params, w)
		} else {
			words = append(words, w)
		}
	}
	return words, params
}

// parent finds or creates the command that holds subcommands.
func parent(root *cobra.Command, words []string, group string) *cobra.Command {
	at := root
	for _, w := range words {
		i := slices.IndexFunc(at.Commands(), func(x *cobra.Command) bool { return x.Name() == w })
		if i < 0 {
			x := &cobra.Command{Use: w, Short: groupTitles[w], RunE: func(cmd *cobra.Command, args []string) error {
				if len(args) > 0 {
					return fmt.Errorf("unknown command %q for %q", args[0], cmd.CommandPath())
				}
				return cmd.Help()
			}}
			if at == root {
				x.GroupID = group
			}
			at.AddCommand(x)
			at = x
			continue
		}
		at = at.Commands()[i]
	}
	return at
}

// add creates the command for an operation.
func (c *cli) add(root *cobra.Command, o *app.Op) {
	words, params := split(o.Use)
	cmd := &cobra.Command{
		Use: strings.Join(append([]string{words[len(words)-1]}, params...), " "), Short: o.Title,
		Long: wrap(o.Description, 80), Annotations: map[string]string{"operation": o.Name},
	}
	required := 0
	for _, p := range params {
		if !strings.HasPrefix(p, "[") {
			required++
		}
	}
	cmd.Args = func(cmd *cobra.Command, args []string) error {
		if len(args) < required {
			return &app.Problem{Code: app.Invalid, Message: fmt.Sprintf("%s is missing. Usage: %s", strings.ToLower(params[len(args)]), cmd.UseLine())}
		}
		if many := len(params) > 0 && strings.HasSuffix(params[len(params)-1], "...]"); !many && len(args) > len(params) {
			return &app.Problem{Code: app.Invalid, Message: fmt.Sprintf("unexpected argument %q. Usage: %s", args[len(params)], cmd.UseLine())}
		}
		return nil
	}
	set := c.flags(cmd.Flags(), o, params)
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		in, err := set(args)
		if err != nil {
			return err
		}
		return c.run(cmd.Context(), o, in)
	}
	cmd.ValidArgsFunction = c.complete(params)
	at := parent(root, words[:len(words)-1], o.Group)
	if at == root {
		cmd.GroupID = o.Group
	}
	at.AddCommand(cmd)
}

// run performs an operation and prints the result.
func (c *cli) run(ctx context.Context, o *app.Op, in map[string]any) error {
	if o.Destructive && !c.yes && o.Name != "deploy" { // deploy asks for more than that
		if !c.person {
			return &app.Problem{Code: app.Invalid, Message: "this cannot be undone, add --yes to go ahead"}
		}
		answer, err := c.ask(o.Title + "? This cannot be undone. [y/N]")
		if err != nil {
			return err
		}
		if !slices.Contains([]string{"y", "yes"}, strings.ToLower(answer)) {
			return errors.New("nothing was changed")
		}
	}
	if o.Name == "watch_changes" && !c.json {
		return c.watch(ctx, o, in)
	}
	out, err := c.call(ctx, o, in)
	if err != nil {
		return err
	}
	if j, ok := out.(*app.JobView); ok && !j.Status.Done() && o.Name != "get_job" && o.Name != "cancel_job" {
		if c.detach && !c.backend.local() {
			return c.print(out)
		}
		return c.follow(ctx, j)
	}
	if err := c.print(out); err != nil {
		return err
	}
	if v, ok := out.(*app.VetResult); ok && v.Errors > 0 {
		return exit(exitRejected)
	}
	// The change is saved, but the value of an option is wrong.
	if v, ok := out.(*app.EditResult); ok && slices.ContainsFunc(v.New, func(f vet.Finding) bool {
		return f.Severity == vet.Error && strings.HasPrefix(f.Code, "option-")
	}) {
		return exit(exitRejected)
	}
	if j, ok := out.(*app.JobView); ok && j.Status == store.Failed {
		return exit(exitFailed)
	}
	return nil
}

// call performs an operation. When something like a password is missing, it
// asks for it and tries again.
func (c *cli) call(ctx context.Context, o *app.Op, in map[string]any) (any, error) {
	if err := c.connect(ctx); err != nil {
		return nil, err
	}
	for {
		data, err := json.Marshal(in)
		if err != nil {
			return nil, err
		}
		out, err := c.backend.call(ctx, o, data)
		if err == nil {
			return out, nil
		}
		p := app.Describe(err)
		if !c.person || p.Code != app.Invalid && p.Code != app.Failed {
			return nil, p
		}
		asked := false
		for name := range p.Fields {
			schema := o.In.Properties[name]
			if !slices.Contains([]string{"ssh_password", "sudo_password", "passphrase", "confirm", "password", "old_password"}, name) || schema == nil {
				continue
			}
			if !asked {
				fmt.Fprintln(c.err, wrap(app.Sentence(p.Message)+".", 80))
			}
			answer := ""
			if name == "confirm" {
				answer, err = c.ask("Confirm:")
			} else {
				answer, err = c.askSecret(app.Sentence(strings.ReplaceAll(name, "_", " ")) + ":")
			}
			if err != nil {
				return nil, err
			}
			if answer == "" {
				return nil, p
			}
			in[name], asked = answer, true
		}
		if !asked {
			return nil, p
		}
	}
}

// ask puts a question to the person at the terminal.
func (c *cli) ask(question string) (string, error) {
	fmt.Fprint(c.err, question+" ")
	line, err := c.reader.ReadString('\n')
	if err != nil && line == "" {
		return "", errors.New("no answer")
	}
	return strings.TrimSpace(line), nil
}

func (c *cli) askSecret(question string) (string, error) {
	f, ok := c.in.(*os.File)
	if !ok {
		return c.ask(question)
	}
	fmt.Fprint(c.err, question+" ")
	b, err := term.ReadPassword(int(f.Fd()))
	fmt.Fprintln(c.err)
	return string(b), err
}

// fail prints an error and returns the exit code for it.
func (c *cli) fail(err error) int {
	var p *app.Problem
	if !errors.As(err, &p) {
		p = app.Describe(err)
		if s := err.Error(); strings.HasPrefix(s, "unknown flag") || strings.HasPrefix(s, "unknown shorthand") ||
			strings.HasPrefix(s, "flag needs") || strings.HasPrefix(s, "invalid argument") {
			p = &app.Problem{Code: app.Invalid, Message: s}
		}
	}
	if c.json {
		var b bytes.Buffer
		e := json.NewEncoder(&b)
		e.SetEscapeHTML(false)
		e.SetIndent("", "  ")
		e.Encode(map[string]any{"error": p})
		c.err.Write(b.Bytes())
		return exitCode(p)
	}
	s := newStyle(c.err)
	fmt.Fprintf(c.err, "%s %s\n", s.red("error:"), p.Message)
	c.explain(c.err, s, p)
	return exitCode(p)
}

// connect opens the data of this account, or the server.
func (c *cli) connect(ctx context.Context) error {
	if c.backend != nil {
		return nil
	}
	b, err := c.open(ctx)
	c.backend = b
	return err
}

// text reads a value: @file means the contents of a file, @- standard input
// and @@ a value that starts with an @.
func (c *cli) text(s string) (string, error) {
	switch {
	case strings.HasPrefix(s, "@@"):
		return s[1:], nil
	case s == "@-":
		b, err := io.ReadAll(c.reader)
		return string(b), err
	case strings.HasPrefix(s, "@") && len(s) > 1:
		b, err := os.ReadFile(s[1:])
		if err != nil {
			return "", &app.Problem{Code: app.Invalid, Message: err.Error()}
		}
		return string(b), nil
	}
	return s, nil
}

func flagName(field string) string { return strings.ReplaceAll(field, "_", "-") }
