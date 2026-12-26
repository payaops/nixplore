package app

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"

	"github.com/google/jsonschema-go/jsonschema"

	"nixplore/internal/cloud"
	"nixplore/internal/hosting"
	"nixplore/internal/model"
	"nixplore/internal/store"
	"nixplore/internal/strict"
	"nixplore/internal/wizard"
)

// Op is an operation. The REST API, the command line and the MCP server offer
// the same ones, generated from this description.
type Op struct {
	Name        string
	Title       string
	Description string
	Group       string
	// Use is the form of the command, such as "history FLAKE". Words in
	// capitals are parameters, all others become flags.
	Use         string
	Scope       store.Scope
	Destructive bool // removes or overwrites something that cannot be restored
	Idempotent  bool
	Open        bool // talks to other servers
	Account     bool // about accounts and tokens, not offered to agents
	In          *jsonschema.Schema
	Input       reflect.Type
	Output      reflect.Type
	call        func(context.Context, *App, json.RawMessage) (any, error)
}

// ReadOnly reports whether the operation changes nothing.
func (o *Op) ReadOnly() bool { return o.Scope == store.ReadScope }

// Groups orders the operations in documentation.
var Groups = []string{"Search", "Flakes", "Wizards", "Checks", "Releases", "Deployment", "Sharing", "Jobs", "Accounts"}

var ops []*Op

// Ops lists all operations.
func Ops() []*Op { return ops }

// Lookup finds an operation by name.
func Lookup(name string) *Op {
	for _, o := range ops {
		if o.Name == name {
			return o
		}
	}
	return nil
}

// none is the input of operations without parameters.
type none struct{}

var anyJSON = &jsonschema.Schema{Description: "any JSON value"}

// register adds an operation. Its schema comes from the input type.
func register[In, Out any](o Op, f func(*App, context.Context, In) (Out, error)) {
	schema, err := jsonschema.For[In](&jsonschema.ForOptions{TypeSchemas: map[reflect.Type]*jsonschema.Schema{
		reflect.TypeFor[json.RawMessage]():  anyJSON,
		reflect.TypeFor[[]byte]():           {Type: "string", ContentEncoding: "base64"},
		reflect.TypeFor[model.Kind]():       {Type: "string", Enum: []any{"nixos", "home", "darwin", "system-manager", "devshell", "package", "module"}},
		reflect.TypeFor[wizard.Answers]():   {Type: "object", AdditionalProperties: &jsonschema.Schema{}},
		reflect.TypeFor[store.Visibility](): {Type: "string", Enum: []any{"private", "unlisted", "public"}},
		reflect.TypeFor[store.Scope]():      {Type: "string", Enum: []any{"read", "write", "build", "admin"}},
		reflect.TypeFor[store.Role]():       {Type: "string", Enum: []any{"member", "builder", "admin"}},
		reflect.TypeFor[hosting.ID]():       {Type: "string", Enum: []any{"github", "gitlab", "codeberg"}},
		reflect.TypeFor[cloud.ID]():         {Type: "string", Enum: []any{"hetzner", "digitalocean"}},
		reflect.TypeFor[store.Theme]():      {Type: "string", Enum: []any{"default", "colorblind", "tritanopia", "dimmed"}},
		reflect.TypeFor[store.Mode]():       {Type: "string", Enum: []any{"system", "light", "dark"}},
		reflect.TypeFor[Level]():            {Type: "string", Enum: levelNames()},
	}})
	if err != nil {
		panic(fmt.Sprintf("operation %s: %v", o.Name, err))
	}
	if o.Scope == "" {
		o.Scope = store.ReadScope
	}
	o.In, o.Input, o.Output = schema, reflect.TypeFor[In](), reflect.TypeFor[Out]()
	o.call = func(ctx context.Context, a *App, raw json.RawMessage) (any, error) {
		var in In
		if err := decode(raw, &in, schema); err != nil {
			return nil, err
		}
		return f(a, ctx, in)
	}
	ops = append(ops, &o)
}

// decode reads parameters and complains about misspelt and missing ones.
func decode(raw json.RawMessage, in any, schema *jsonschema.Schema) error {
	if len(bytes.TrimSpace(raw)) == 0 {
		raw = json.RawMessage("{}")
	}
	names := make([]string, 0, len(schema.Properties))
	for n := range schema.Properties {
		names = append(names, n)
	}
	slices.Sort(names)
	var given map[string]json.RawMessage
	if err := strict.Decode(raw, &given); err != nil {
		return problem(Invalid, "the parameters must be a JSON object: %s", err)
	}
	for n := range given {
		if !slices.Contains(names, n) {
			return problem(Invalid, "unknown parameter %q, expected one of: %s", n, strings.Join(names, ", "))
		}
	}
	for _, n := range schema.Required {
		if v, ok := given[n]; !ok || string(v) == "null" || string(v) == `""` {
			return &Problem{Code: Invalid, Message: fmt.Sprintf("%s is missing", n), Fields: map[string]string{n: "required"}}
		}
	}
	if err := strict.Decode(raw, in); err != nil {
		return problem(Invalid, "%s", err)
	}
	return nil
}

// Call runs an operation with JSON parameters.
func (a *App) Call(ctx context.Context, name string, in json.RawMessage) (any, error) {
	o := Lookup(name)
	if o == nil {
		return nil, problem(NotFound, "there is no operation %q", name)
	}
	if err := ActorFrom(ctx).require(o.Scope); err != nil {
		return nil, err
	}
	if o.Account && ActorFrom(ctx).User == nil {
		return nil, problem(Unauthorized, "log in first")
	}
	if q, ok := ctx.Value(requestKey{}).(request); !ok || q.job == nil {
		ctx = context.WithValue(ctx, requestKey{}, request{Op: name, In: in})
	}
	return o.call(ctx, a, in)
}
