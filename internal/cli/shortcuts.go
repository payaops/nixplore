package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"nixplore/internal/app"
	"nixplore/internal/model"
	"nixplore/internal/nixexpr"
	"nixplore/internal/wizard"
)

// command describes a command that is written by hand.
type command struct {
	use, short, long, group string
	min, max                int // number of arguments, max < 0 for any
	params                  []string
	run                     func(cmd *cobra.Command, args []string) error
}

func (c *cli) command(at *cobra.Command, x command) *cobra.Command {
	cmd := &cobra.Command{Use: x.use, Short: x.short, Long: wrap(x.long, 80), GroupID: x.group, RunE: x.run}
	if x.long == "" {
		cmd.Long = x.short + "."
	}
	cmd.Args = func(cmd *cobra.Command, args []string) error {
		if len(args) < x.min || x.max >= 0 && len(args) > x.max {
			return &app.Problem{Code: app.Invalid, Message: "usage: " + cmd.UseLine()}
		}
		return nil
	}
	if x.params != nil {
		cmd.ValidArgsFunction = c.complete(x.params)
	}
	at.AddCommand(cmd)
	return cmd
}

// shortcuts adds short forms for the most common changes.
func (c *cli) shortcuts(root *cobra.Command) {
	const flakes = "Flakes"
	edit := func(cmd *cobra.Command, flake string, changes ...model.Change) error {
		return c.run(cmd.Context(), app.Lookup("edit_flake"), map[string]any{"flake": flake, "changes": changes})
	}
	unitFlag := func(cmd *cobra.Command) *string {
		u := cmd.Flags().StringP("unit", "u", "", "unit to change, such as nixos/laptop; not needed when the flake has only one")
		cmd.RegisterFlagCompletionFunc("unit", func(cmd *cobra.Command, args []string, s string) ([]string, cobra.ShellCompDirective) {
			if len(args) == 0 {
				return nil, cobra.ShellCompDirectiveNoFileComp
			}
			return c.complete([]string{"FLAKE", "UNIT"})(cmd, args[:1], s)
		})
		return u
	}

	// add and remove work for packages, and with --module for imports.
	for _, x := range []struct{ name, short, long string }{
		{"add", "Add packages or modules to a unit", "Adds packages to a unit, or with --module other modules such as nixos-hardware#framework-13-7040-amd. A name such as nixvim#default " +
			"comes from an input of the flake, and self#tool from the flake itself. Inputs of well-known projects are added on their own."},
		{"remove", "Remove packages or modules from a unit", ""},
	} {
		var unit *string
		var module bool
		cmd := c.command(root, command{use: x.name + " FLAKE NAME...", short: x.short, long: x.long, group: flakes, min: 2, max: -1, params: []string{"FLAKE"},
			run: func(cmd *cobra.Command, args []string) error {
				do := x.name + "_packages"
				if module {
					do = x.name + "_imports"
				}
				return edit(cmd, args[0], model.Change{Do: do, Unit: *unit, Names: args[1:]})
			}})
		unit = unitFlag(cmd)
		cmd.Flags().BoolVarP(&module, "module", "m", false, "the names are modules, not packages")
	}

	var setUnit *string
	var asNix, force, dry bool
	set := c.command(root, command{use: "set FLAKE OPTION VALUE", short: "Set an option", group: flakes, min: 3, max: 3, params: []string{"FLAKE"},
		long: "Sets an option of a unit. The value is JSON, such as true, 80, \"text\", [\"a\", \"b\"] or {\"key\": 1}. Text does not need quotes, and with --nix the value " +
			"is a Nix expression. @file reads the value from a file. Look options up with \"nixplore option\".",
		run: func(cmd *cobra.Command, args []string) error {
			text, err := c.text(args[2])
			if err != nil {
				return err
			}
			value := json.RawMessage(text)
			if asNix {
				value, _ = json.Marshal(map[string]string{nixexpr.RawKey: strings.TrimSpace(text)})
			} else if !json.Valid(value) {
				value, _ = json.Marshal(text) // the application knows the type
			}
			x := model.Change{Do: "set_option", Unit: *setUnit, Path: args[1], Value: value}
			if force {
				x.Priority = "force"
			}
			return c.run(cmd.Context(), app.Lookup("edit_flake"), map[string]any{"flake": args[0], "changes": []model.Change{x}, "dry_run": dry})
		}})
	set.Example = `  nixplore set web services.nginx.enable true
  nixplore set web networking.firewall.allowedTCPPorts '[80, 443]'
  nixplore set laptop boot.kernelPackages pkgs.linuxPackages_latest --nix`
	setUnit = unitFlag(set)
	set.Flags().BoolVar(&asNix, "nix", false, "the value is a Nix expression")
	set.Flags().BoolVar(&force, "force", false, "win against the same option in other modules")
	set.Flags().BoolVar(&dry, "dry-run", false, "only check the change, do not save it")

	var unsetUnit *string
	unset := c.command(root, command{use: "unset FLAKE OPTION...", short: "Remove an option", group: flakes, min: 2, max: -1, params: []string{"FLAKE"},
		run: func(cmd *cobra.Command, args []string) error {
			var changes []model.Change
			for _, p := range args[1:] {
				changes = append(changes, model.Change{Do: "unset_option", Unit: *unsetUnit, Path: p})
			}
			return edit(cmd, args[0], changes...)
		}})
	unsetUnit = unitFlag(unset)

	units := parent(root, []string{"unit"}, flakes)
	var target string
	empty := c.command(units, command{use: "add FLAKE KIND NAME", short: "Add an empty unit", min: 3, max: 3, params: []string{"FLAKE"},
		long: "Adds an empty unit. KIND is nixos, home, darwin, system-manager, devshell, package or module. To start from a recipe use \"nixplore new\" instead.",
		run: func(cmd *cobra.Command, args []string) error {
			return edit(cmd, args[0], model.Change{Do: "add_unit", New: model.NewUnit(model.Kind(args[1]), args[2], model.Kind(target))})
		}})
	empty.Flags().StringVar(&target, "target", "", "what a module is for: nixos, home, darwin or system-manager")
	c.command(units, command{use: "remove FLAKE UNIT", short: "Remove a unit", min: 2, max: 2, params: []string{"FLAKE", "UNIT"},
		run: func(cmd *cobra.Command, args []string) error {
			return edit(cmd, args[0], model.Change{Do: "remove_unit", Unit: args[1]})
		}})
	c.command(units, command{use: "rename FLAKE UNIT NAME", short: "Rename a unit", min: 3, max: 3, params: []string{"FLAKE", "UNIT"},
		run: func(cmd *cobra.Command, args []string) error {
			return edit(cmd, args[0], model.Change{Do: "rename_unit", Unit: args[1], Name: args[2]})
		}})

	files := parent(root, []string{"file"}, flakes)
	var fileUnit *string
	var executable bool
	put := c.command(files, command{use: "add FLAKE TARGET SOURCE", short: "Add a file to a unit or the repository", min: 3, max: 3, params: []string{"FLAKE"},
		long: "Adds a file. TARGET is the place on the machine, such as /etc/motd, or .config/app/config.toml below the home folder. With --unit flake it is a path in the " +
			"repository. SOURCE is a file on this computer, or - for standard input.",
		run: func(cmd *cobra.Command, args []string) error {
			content, err := c.text("@" + args[2])
			if err != nil {
				return err
			}
			if !app.IsText([]byte(content)) {
				return &app.Problem{Code: app.Invalid, Message: args[2] + " is not a text file. Add it with: nixplore file upload FLAKE FILE"}
			}
			return edit(cmd, args[0], model.Change{Do: "write_file", Unit: *fileUnit, Path: args[1], Content: content, Executable: executable})
		}})
	fileUnit = unitFlag(put)
	put.Flags().BoolVar(&executable, "executable", false, "make the file executable")
	var dropUnit *string
	drop := c.command(files, command{use: "remove FLAKE TARGET", short: "Remove a file", min: 2, max: 2, params: []string{"FLAKE"},
		run: func(cmd *cobra.Command, args []string) error {
			return edit(cmd, args[0], model.Change{Do: "delete_file", Unit: *dropUnit, Path: args[1]})
		}})
	dropUnit = unitFlag(drop)

	for _, x := range []struct {
		name  string
		level app.Level
		short string
		long  string
	}{
		{"validate", app.LevelEval, "Let Nix evaluate a flake", "Locks the inputs and evaluates every unit with Nix, without building anything. Finds almost every mistake."},
		{"build", app.LevelBuild, "Build a flake", "Evaluates and builds the units of a flake, or only the given ones."},
		{"verify", app.LevelVerify, "Build a flake and test the result", "Builds the units and tests them: starts systems in a virtual machine, opens shells, builds packages a second time and checks the store."},
	} {
		release := ""
		cmd := c.command(root, command{use: x.name + " FLAKE [UNIT...]", short: x.short, long: x.long, group: "Checks", min: 1, max: -1, params: []string{"FLAKE", "[UNIT...]"},
			run: func(cmd *cobra.Command, args []string) error {
				in := map[string]any{"flake": args[0], "until": x.level}
				if len(args) > 1 {
					in["units"] = args[1:]
				}
				if release != "" {
					in["release"] = release
				}
				return c.run(cmd.Context(), app.Lookup("check_flake"), in)
			}})
		cmd.Flags().StringVar(&release, "release", "", "a release such as v3 instead of the current state")
	}

	release := ""
	export := c.command(root, command{use: "export FLAKE DIR", short: "Write the files of a flake to a folder", group: flakes, min: 2, max: 2, params: []string{"FLAKE", "DIR"},
		long: "Writes the generated files to a folder, for example to look at them or to commit them somewhere else. Files that exist already are replaced, others are left alone.",
		run: func(cmd *cobra.Command, args []string) error {
			return c.export(cmd.Context(), args[0], args[1], release)
		}})
	export.Flags().StringVar(&release, "release", "", "a release such as v3 instead of the current state")

	// Folders on this computer can be imported, too.
	for _, x := range root.Commands() {
		if x.Annotations["operation"] != "import_flake" {
			continue
		}
		run := x.RunE
		x.Use = "import [ADDRESS|FOLDER]"
		x.Long += "\nA folder on this computer works as well as an address."
		x.RunE = func(cmd *cobra.Command, args []string) error {
			if len(args) != 1 {
				return run(cmd, args)
			}
			if st, err := os.Stat(args[0]); err != nil || !st.IsDir() {
				return run(cmd, args)
			}
			list, err := readFolder(args[0])
			if err != nil {
				return err
			}
			in := map[string]any{"files": list}
			for _, n := range []string{"name", "host"} {
				if v, err := cmd.Flags().GetString(n); err == nil && v != "" {
					in[n] = v
				}
			}
			if in["name"] == nil {
				abs, _ := filepath.Abs(args[0])
				in["name"] = model.Slug(filepath.Base(abs))
			}
			return c.run(cmd.Context(), app.Lookup("import_flake"), in)
		}
	}

	c.command(root, command{use: "new [WIZARD]", short: "Answer some questions, get a configuration", group: "Wizards", min: 0, max: 1, params: []string{"[WIZARD]"},
		long: "Asks questions in the terminal and creates a flake from the answers, or adds to an existing one. Scripts and agents use \"nixplore wizard run\" instead.",
		run: func(cmd *cobra.Command, args []string) error {
			id := ""
			if len(args) == 1 {
				id = args[0]
			}
			return c.guided(cmd.Context(), id)
		}})
}

// readFolder collects the files of a folder.
func readFolder(dir string) ([]app.ImportFile, error) {
	var out []app.ImportFile
	total, binary := 0, 0
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil || rel == "." {
			return err
		}
		if d.IsDir() {
			if slices.Contains([]string{".git", ".direnv", "node_modules", "target"}, d.Name()) {
				return filepath.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() { // such as the result of a build
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		st, err := d.Info()
		if err != nil {
			return err
		}
		f := app.ImportFile{File: model.File{Path: filepath.ToSlash(rel), Executable: st.Mode()&0o111 != 0}}
		if app.IsText(data) {
			f.Content = string(data)
			total += len(data)
		} else {
			f.Data = data
			binary += len(data)
		}
		if total > 8<<20 {
			return &app.Problem{Code: app.Invalid, Message: dir + " contains more than 8 MiB of text, is this really a configuration?"}
		}
		if binary > 24<<20 {
			return &app.Problem{Code: app.Invalid, Message: dir + " contains more than 24 MiB of images and other files that are not text. Import it without them, and add them with: nixplore file upload"}
		}
		out = append(out, f)
		return nil
	})
	return out, err
}

func (c *cli) export(ctx context.Context, flake, dir, release string) error {
	in := map[string]any{"flake": flake, "binary": true}
	if release != "" {
		in["release"] = release
	}
	v, err := c.call(ctx, app.Lookup("get_files"), in)
	if err != nil {
		return err
	}
	files := v.(*app.FilesResult).Files
	for i, f := range files {
		if f.Blob != "" {
			files[i].Content = string(v.(*app.FilesResult).Data[f.Path])
		}
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	if err := app.WriteTree(dir, files); err != nil {
		return err
	}
	if c.json {
		var names []string
		for _, f := range files {
			names = append(names, f.Path)
		}
		return c.print(map[string]any{"dir": dir, "files": names})
	}
	c.printf("Wrote %d files to %s\n", len(files), dir)
	return nil
}

// guided asks the questions of a wizard one after the other.
func (c *cli) guided(ctx context.Context, id string) error {
	if !c.person {
		return &app.Problem{Code: app.Invalid, Message: "this needs a terminal. Scripts and agents use: nixplore wizard run WIZARD FLAKE --create --answer ID=VALUE"}
	}
	s := c.style
	if id == "" {
		list, err := c.call(ctx, app.Lookup("list_wizards"), map[string]any{})
		if err != nil {
			return err
		}
		wizards := list.(*app.WizardList).Wizards
		c.printf("%s\n", s.bold("What do you want to make?"))
		for i, w := range wizards {
			c.printf("  %2d  %s: %s\n", i+1, w.Title, w.Summary)
		}
		for id == "" {
			a, err := c.ask("Number:")
			if err != nil {
				return err
			}
			n := 0
			fmt.Sscan(a, &n)
			if n >= 1 && n <= len(wizards) {
				id = wizards[n-1].ID
			}
			for _, w := range wizards {
				if w.ID == a {
					id = a
				}
			}
		}
	}
	answers, asked := map[string]any{}, map[string]bool{}
	get := func() (*app.WizardView, error) {
		v, err := c.call(ctx, app.Lookup("get_wizard"), map[string]any{"wizard": id, "answers": answers})
		if err != nil {
			return nil, err
		}
		return v.(*app.WizardView), nil
	}
	step := ""
	for {
		v, err := get()
		if err != nil {
			return err
		}
		var next *wizard.Field
	find:
		for _, st := range v.Steps {
			for i := range st.Fields {
				if asked[st.Fields[i].ID] {
					continue
				}
				next = &st.Fields[i]
				if step != st.ID {
					step = st.ID
					c.printf("\n%s\n", s.blue("── "+st.Title))
					if st.Help != "" {
						c.printf("%s\n", s.dim(wrap(plainText(st.Help), 90)))
					}
				}
				break find
			}
		}
		if next == nil {
			break
		}
		if err := c.answer(*next, v.Answers, answers); err != nil {
			return err
		}
		if v, err = get(); err != nil {
			return err
		}
		if e := v.Problems[next.ID]; e != "" {
			c.printf("%s\n", s.red(app.Sentence(e)))
			delete(answers, next.ID)
			continue
		}
		asked[next.ID] = true
	}
	flake := ""
	for flake == "" {
		a, err := c.ask("\n" + s.bold("Name of the flake") + " (new, or one of yours) [config]:")
		if err != nil {
			return err
		}
		if a == "" {
			a = "config"
		}
		if model.ValidName(a) {
			flake = a
		} else {
			c.printf("%s\n", s.red("Use lowercase letters, digits and dashes"))
		}
	}
	out, err := c.call(ctx, app.Lookup("run_wizard"), map[string]any{"wizard": id, "flake": flake, "create": true, "answers": answers})
	if err != nil {
		return err
	}
	if err := c.print(out); err != nil {
		return err
	}
	unit := out.(*app.RunWizardResult).Unit
	c.printf("\nLook at the code with: nixplore code %s\nCheck it with:         nixplore validate %s\n", flake, flake)
	if err := c.easiest(ctx, flake, unit); err != nil {
		c.printf("Use it with:           nixplore deploy plan %s %s\n", flake, unit)
	}
	return nil
}

// easiest shows the way to use a configuration that takes the least effort.
func (c *cli) easiest(ctx context.Context, flake, unit string) error {
	out, err := c.call(ctx, app.Lookup("plan_deployment"), map[string]any{"flake": flake, "unit": unit, "release": "draft"})
	if err != nil {
		return err
	}
	p, ok := out.(*app.Plan)
	if !ok || p.Recommended() == nil {
		return errors.New("no way is recommended")
	}
	best := *p
	best.Ways, best.Notes = []app.Way{*p.Recommended()}, nil
	c.printf("\n")
	c.plan(&best)
	c.printf("\nAll other ways: nixplore deploy plan %s %s\n", flake, unit)
	return nil
}

// answer asks one question. An empty line keeps the suggestion.
func (c *cli) answer(f wizard.Field, suggested wizard.Answers, answers map[string]any) error {
	c.question(f, suggested, false)
	many := f.Type == wizard.Multi || f.Type == wizard.Lines || f.Type == wizard.Packages
	def := ""
	if v := suggested[f.ID]; v != nil {
		if many {
			def = strings.Join(suggested.List(f.ID), ", ")
		} else {
			def = suggested.Str(f.ID)
		}
	}
	prompt := ">"
	switch {
	case f.Type == wizard.Bool && suggested.Bool(f.ID):
		prompt = "[Y/n]"
	case f.Type == wizard.Bool:
		prompt = "[y/N]"
	case def != "" && f.Type != wizard.Password:
		prompt = "[" + def + "]"
	}
	if many {
		prompt = "(separate with commas) " + prompt
	}
	var a string
	var err error
	if f.Type == wizard.Password {
		a, err = c.askSecret(prompt)
	} else {
		a, err = c.ask(prompt)
	}
	if err != nil {
		return err
	}
	if a == "" {
		if f.Required && def == "" {
			answers[f.ID] = ""
		}
		return nil
	}
	pick := func(s string) string {
		n := 0
		if _, err := fmt.Sscanf(s, "%d", &n); err == nil && n >= 1 && n <= len(f.Choices) && fmt.Sprint(n) == s {
			return f.Choices[n-1].Value
		}
		return s
	}
	switch {
	case many:
		list := []string{}
		for _, x := range strings.Split(a, ",") {
			if x = strings.TrimSpace(x); x != "" && x != "none" {
				list = append(list, pick(x))
			}
		}
		answers[f.ID] = list
	case f.Type == wizard.Bool:
		switch strings.ToLower(a) {
		case "y", "yes", "true":
			answers[f.ID] = true
		case "n", "no", "false":
			answers[f.ID] = false
		default:
			return c.answer(f, suggested, answers)
		}
	case len(f.Choices) > 0:
		answers[f.ID] = pick(a)
	default:
		answers[f.ID] = a
	}
	return nil
}
