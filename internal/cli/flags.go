package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"nixplore/internal/app"
	"nixplore/internal/wizard"
)

// field is a parameter of an operation.
type field struct {
	name string
	typ  reflect.Type
}

// fields lists the parameters of an operation in the order of the code.
func fields(t reflect.Type) []field {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	var out []field
	if t.Kind() != reflect.Struct {
		return nil
	}
	for i := range t.NumField() {
		f := t.Field(i)
		if f.Anonymous && f.Tag.Get("json") == "" {
			out = append(out, fields(f.Type)...)
			continue
		}
		if n, _, _ := strings.Cut(f.Tag.Get("json"), ","); n != "" && n != "-" {
			out = append(out, field{n, f.Type})
		}
	}
	return out
}

var (
	answersType = reflect.TypeFor[wizard.Answers]()
	bytesType   = reflect.TypeFor[[]byte]()
)

// upload reads a file that is sent as it is, whatever is in it.
func (c *cli) upload(name string) ([]byte, error) {
	if name == "-" {
		return io.ReadAll(io.LimitReader(c.in, app.MaxFile+1))
	}
	st, err := os.Stat(name)
	switch {
	case err != nil:
		return nil, err
	case st.IsDir():
		return nil, &app.Problem{Code: app.Invalid, Message: name + " is a folder. Pack it into an archive first and use --unpack"}
	case st.Size() > app.MaxFile:
		return nil, &app.Problem{Code: app.Invalid, Message: fmt.Sprintf("%s is larger than %d MB", name, app.MaxFile>>20)}
	}
	return os.ReadFile(name)
}

// flags adds an option for every parameter that is not part of the command
// itself. The returned function collects everything that was given.
func (c *cli) flags(set *pflag.FlagSet, o *app.Op, params []string) func(args []string) (map[string]any, error) {
	positional := map[string]string{} // field -> parameter
	for _, p := range params {
		positional[strings.ToLower(strings.Trim(p, "[]."))] = p
	}
	all := fields(o.Input)
	types := map[string]reflect.Type{}
	collect := []func(map[string]any) error{}
	add := func(name string, get func() (any, error)) {
		collect = append(collect, func(in map[string]any) error {
			if !set.Changed(flagName(name)) {
				return nil
			}
			v, err := get()
			if err == nil {
				in[name] = v
			}
			return err
		})
	}
	for _, f := range all {
		types[f.name] = f.typ
		if positional[f.name] != "" {
			continue
		}
		help := ""
		if s := o.In.Properties[f.name]; s != nil {
			help = s.Description
			if len(s.Enum) > 0 && !strings.Contains(help, fmt.Sprint(s.Enum[0])) {
				var values []string
				for _, e := range s.Enum {
					values = append(values, fmt.Sprint(e))
				}
				help = strings.TrimPrefix(help+" ("+strings.Join(values, ", ")+")", " ")
			}
		}
		flag := flagName(f.name)
		// pflag shows a word in back quotes as the kind of value.
		help = strings.ReplaceAll(help, "`", "'")
		switch k := f.typ.Kind(); {
		case f.typ == answersType:
			one := set.StringArrayP("answer", "a", nil, "answer to one question as `id=value`, can be repeated")
			raw := set.String(flag, "", "all answers as a `JSON` object")
			collect = append(collect, func(in map[string]any) error {
				answers := map[string]any{}
				if set.Changed(flag) {
					if err := c.decode(flag, *raw, &answers); err != nil {
						return err
					}
				}
				for _, a := range *one {
					k, v, ok := strings.Cut(a, "=")
					if !ok {
						return &app.Problem{Code: app.Invalid, Message: fmt.Sprintf("%q is not an answer, expected something like user=sam", a)}
					}
					v, err := c.text(v)
					if err != nil {
						return err
					}
					answers[k] = v
				}
				if len(answers) > 0 {
					in[f.name] = answers
				}
				return nil
			})
		case k == reflect.String:
			v := set.String(flag, "", help)
			add(f.name, func() (any, error) { return c.text(*v) })
		case k == reflect.Bool || k == reflect.Pointer && f.typ.Elem().Kind() == reflect.Bool:
			v := set.Bool(flag, false, help)
			add(f.name, func() (any, error) { return *v, nil })
		case k == reflect.Int || k == reflect.Int64 || k == reflect.Pointer && f.typ.Elem().Kind() == reflect.Int:
			v := set.Int(flag, 0, help)
			add(f.name, func() (any, error) { return *v, nil })
		case k == reflect.Slice && f.typ.Elem().Kind() == reflect.String:
			v := set.StringArray(flag, nil, help+"; can be repeated")
			add(f.name, func() (any, error) { return *v, nil })
		case k == reflect.Map && f.typ.Elem().Kind() == reflect.String:
			v := set.StringToString(flag, nil, help+"; as `name=value`")
			add(f.name, func() (any, error) { return *v, nil })
		default:
			v := set.String(flag, "", help+"; as `JSON`, @file or @- for standard input")
			add(f.name, func() (any, error) {
				var x any
				err := c.decode(flag, *v, &x)
				return x, err
			})
		}
	}
	raw := ""
	if len(all) > 2 {
		set.StringVar(&raw, "input", "", "all parameters as a `JSON` object, @file or @-; options go first")
	}
	return func(args []string) (map[string]any, error) {
		in := map[string]any{}
		if raw != "" {
			if err := c.decode("input", raw, &in); err != nil {
				return nil, err
			}
		}
		for i, p := range params {
			if i >= len(args) {
				break
			}
			name := strings.ToLower(strings.Trim(p, "[]."))
			list := types[name].Kind() == reflect.Slice
			switch many := strings.HasSuffix(p, "...]"); {
			case types[name] == bytesType:
				data, err := c.upload(args[i])
				if err != nil {
					return nil, err
				}
				in[name] = data
				if types["name"] != nil && args[i] != "-" {
					in["name"] = filepath.Base(args[i]) // --name wins
				}
			case many && list:
				in[name] = args[i:]
			case many:
				in[name] = strings.Join(args[i:], " ")
			default:
				v, err := c.text(args[i])
				if err != nil {
					return nil, err
				}
				if k := types[name].Kind(); k == reflect.Int || k == reflect.Int64 {
					n := json.Number(strings.TrimPrefix(v, "v"))
					if _, err := n.Int64(); err != nil {
						return nil, &app.Problem{Code: app.Invalid, Message: fmt.Sprintf("%s has to be a number, not %q", name, v)}
					}
					in[name] = n
				} else {
					in[name] = v
				}
			}
		}
		for _, f := range collect {
			if err := f(in); err != nil {
				return nil, err
			}
		}
		return in, nil
	}
}

// decode reads JSON from an option.
func (c *cli) decode(flag, s string, v any) error {
	if s == "-" {
		s = "@-"
	}
	s, err := c.text(s)
	if err != nil {
		return err
	}
	if err := json.Unmarshal([]byte(s), v); err != nil {
		return &app.Problem{Code: app.Invalid, Message: fmt.Sprintf("--%s is not valid JSON: %s", flag, err)}
	}
	return nil
}

// complete suggests values for parameters in the shell.
func (c *cli) complete(params []string) cobra.CompletionFunc {
	return func(cmd *cobra.Command, args []string, _ string) ([]string, cobra.ShellCompDirective) {
		const none = cobra.ShellCompDirectiveNoFileComp
		if len(args) >= len(params) {
			return nil, none
		}
		if c.connect(cmd.Context()) != nil {
			return nil, none
		}
		get := func(op string, in map[string]any) any {
			data, _ := json.Marshal(in)
			v, err := c.backend.call(cmd.Context(), app.Lookup(op), data)
			if err != nil {
				return nil
			}
			return v
		}
		switch strings.Trim(params[len(args)], "[].") {
		case "FLAKE":
			var out []string
			if l, ok := get("list_flakes", nil).(app.FlakeList); ok {
				for _, f := range l.Flakes {
					_, name, _ := strings.Cut(f.Flake, "/")
					out = append(out, cobra.CompletionWithDesc(name, f.Description))
				}
			}
			return out, none
		case "UNIT", "UNITS":
			i := slices.IndexFunc(params, func(p string) bool { return strings.Trim(p, "[].") == "FLAKE" })
			if i < 0 || i >= len(args) {
				return nil, none
			}
			var out []string
			if f, ok := get("get_flake", map[string]any{"flake": args[i]}).(*app.FlakeView); ok {
				for _, u := range f.Units {
					out = append(out, cobra.CompletionWithDesc(u.Ref, u.Title))
				}
			}
			return out, none
		case "WIZARD":
			var out []string
			for _, w := range wizard.All() {
				out = append(out, cobra.CompletionWithDesc(w.ID, w.Title))
			}
			return out, none
		case "VISIBILITY":
			return []string{"private", "unlisted", "public"}, none
		case "ADDRESS", "DIR", "FILE":
			return nil, cobra.ShellCompDirectiveDefault
		}
		return nil, none
	}
}
