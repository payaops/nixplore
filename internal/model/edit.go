package model

import (
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"

	"nixplore/internal/nixexpr"
	"nixplore/internal/strict"
)

// Change is one edit of a flake. A list of changes is applied as a whole or
// not at all. Which fields matter depends on Do.
type Change struct {
	Do         string          `json:"do" jsonschema:"set_option, unset_option, add_packages, remove_packages, add_imports, remove_imports, add_overlays, remove_overlays, write_file, delete_file, add_unit, remove_unit, rename_unit, patch_unit, add_input, remove_input or patch_flake"`
	Unit       string          `json:"unit,omitempty" jsonschema:"unit to edit as kind/name, or just the name when it is unique; may be left out when the flake has a single unit"`
	Path       string          `json:"path,omitempty" jsonschema:"set_option and unset_option: option path. write_file and delete_file: target on the machine, or path in the repository when unit is \"flake\". delete_file: a path with a slash at the end removes a folder"`
	Value      json.RawMessage `json:"value,omitempty" jsonschema:"set_option: any JSON value, or {\"$nix\": \"code\"} for a Nix expression"`
	Priority   string          `json:"priority,omitempty" jsonschema:"set_option: default or force"`
	Comment    string          `json:"comment,omitempty" jsonschema:"set_option: comment placed above the assignment"`
	Names      []string        `json:"names,omitempty" jsonschema:"packages, imports or overlays to add or remove"`
	Content    string          `json:"content,omitempty" jsonschema:"write_file: file contents, only text; use upload_file for others"`
	Blob       string          `json:"blob,omitempty" jsonschema:"write_file: SHA-256 of contents that are part of one of your flakes, instead of content"`
	Executable bool            `json:"executable,omitempty" jsonschema:"write_file: set the executable bit"`
	Replaces   bool            `json:"replaces,omitempty" jsonschema:"write_file with unit \"flake\": take the place of a file that nixplore generates; the settings behind it have no effect until delete_file gives it back. edit_file is easier"`
	Name       string          `json:"name,omitempty" jsonschema:"add_input, remove_input: input name. rename_unit: new name"`
	URL        string          `json:"url,omitempty" jsonschema:"add_input: flake reference, may be left out for well-known projects"`
	Follows    []string        `json:"follows,omitempty" jsonschema:"add_input: inputs that should reuse ours, usually nixpkgs"`
	New        *Unit           `json:"new,omitempty" jsonschema:"add_unit: the unit to add"`
	Patch      json.RawMessage `json:"patch,omitempty" jsonschema:"patch_unit, patch_flake: JSON object merged into the unit or flake; null removes a field"`
}

// Actions lists the valid values of Change.Do.
var Actions = []string{"set_option", "unset_option", "add_packages", "remove_packages", "add_imports", "remove_imports", "add_overlays",
	"remove_overlays", "write_file", "delete_file", "add_unit", "remove_unit", "rename_unit", "patch_unit", "add_input", "remove_input", "patch_flake"}

// NewUnit makes an empty unit with everything it cannot do without. target is
// only of interest for modules, which are for NixOS when it is empty.
func NewUnit(kind Kind, name string, target Kind) *Unit {
	u := &Unit{Kind: kind, Name: name}
	switch kind {
	case NixOS:
		u.DetectHardware = true
	case Module:
		if target == "" {
			target = NixOS
		}
		u.Module = &ModuleSpec{Target: target}
	case Package:
		u.Package = &PackageSpec{Builder: "script", Script: "echo \"Hello from " + name + "\"\n"}
	}
	return u
}

// SetOption builds a set_option change from Go data.
func SetOption(unit, path string, value any) Change {
	u := &Unit{}
	return Change{Do: "set_option", Unit: unit, Path: path, Value: u.Set("x", value).Value}
}

// Apply performs the changes on a copy and returns it together with one line
// per change that describes what was done. The receiver is left untouched.
func (f *Flake) Apply(changes []Change) (*Flake, []string, error) {
	next := f.Clone()
	var log []string
	for i, c := range changes {
		dirs := map[*Unit]string{}
		if slices.Contains([]string{"rename_unit", "patch_unit", "remove_unit"}, c.Do) {
			for _, u := range next.Units {
				dirs[u] = u.Dir()
			}
		}
		done, err := next.apply(c)
		if err == nil {
			next.follow(dirs)
		}
		if err != nil {
			if len(changes) > 1 {
				return nil, nil, Invalid("change %d (%s): %v", i+1, c.Do, err)
			}
			return nil, nil, Invalid("%v", err)
		}
		log = append(log, done)
	}
	if err := next.Validate(); err != nil {
		return nil, nil, err
	}
	return next, log, nil
}

// follow moves the files that replace generated ones when the folder of their
// unit has changed, and removes them together with it.
func (f *Flake) follow(dirs map[*Unit]string) {
	for u, old := range dirs {
		now := ""
		if slices.Contains(f.Units, u) {
			now = u.Dir()
		}
		if now == old {
			continue
		}
		f.Files = slices.DeleteFunc(f.Files, func(x File) bool {
			return now == "" && x.Replaces && strings.HasPrefix(x.Path, old+"/")
		})
		for i, x := range f.Files {
			if rest, ok := strings.CutPrefix(x.Path, old+"/"); ok && x.Replaces {
				f.Files[i].Path = now + "/" + rest
			}
		}
	}
}

func (f *Flake) apply(c Change) (string, error) {
	switch c.Do {
	case "add_unit":
		if c.New == nil {
			return "", fmt.Errorf("new is missing")
		}
		if f.Unit(c.New.Kind, c.New.Name) != nil && c.New.Kind != Module {
			return "", fmt.Errorf("there is already a unit %s", c.New.Ref())
		}
		f.Units = append(f.Units, c.New)
		return "Added " + c.New.Ref(), nil
	case "add_input":
		return f.addInput(c)
	case "remove_input":
		n := len(f.Inputs)
		f.Inputs = slices.DeleteFunc(f.Inputs, func(in Input) bool { return in.Name == c.Name })
		if len(f.Inputs) == n {
			return "", fmt.Errorf("no input %q", c.Name)
		}
		return "Removed input " + c.Name, nil
	case "patch_flake":
		return "Updated " + describePatch(c.Patch), merge(f, c.Patch, "units")
	case "write_file", "delete_file":
		if c.Unit == "flake" {
			return f.repoFile(c)
		}
	}
	if !slices.Contains(Actions, c.Do) {
		return "", fmt.Errorf("unknown change %q, expected one of %s", c.Do, strings.Join(Actions, ", "))
	}

	u, err := f.Find(c.Unit)
	if err != nil {
		return "", err
	}
	add := func(list *[]string, where string) (string, error) {
		var added []string
		for _, n := range c.Names {
			if n = strings.TrimSpace(n); n != "" && !slices.Contains(*list, n) {
				*list = append(*list, n)
				added = append(added, n)
			}
		}
		if len(c.Names) == 0 {
			return "", fmt.Errorf("names is empty")
		}
		if len(added) == 0 {
			return fmt.Sprintf("%s: %s already there", u.Ref(), strings.Join(c.Names, ", ")), nil
		}
		return fmt.Sprintf("%s: added %s %s", u.Ref(), where, strings.Join(added, ", ")), nil
	}
	remove := func(list *[]string, where string) (string, error) {
		if len(c.Names) == 0 {
			return "", fmt.Errorf("names is empty")
		}
		for _, n := range c.Names {
			if !slices.Contains(*list, n) {
				return "", fmt.Errorf("%s has no %s %q", u.Ref(), where, n)
			}
		}
		*list = slices.DeleteFunc(*list, func(s string) bool { return slices.Contains(c.Names, s) })
		return fmt.Sprintf("%s: removed %s %s", u.Ref(), where, strings.Join(c.Names, ", ")), nil
	}
	switch c.Do {
	case "set_option":
		if len(c.Value) == 0 {
			return "", fmt.Errorf("value is missing")
		}
		if err := nixexpr.IncompleteJSON(c.Value); err != nil {
			return "", fmt.Errorf("%s: %w", c.Path, err)
		}
		o := u.Set(c.Path, c.Value)
		o.Priority, o.Comment = c.Priority, c.Comment
		return fmt.Sprintf("%s: set %s", u.Ref(), o.Path), nil
	case "unset_option":
		if !u.Unset(c.Path) {
			return "", fmt.Errorf("%s does not set %s", u.Ref(), c.Path)
		}
		return fmt.Sprintf("%s: removed option %s", u.Ref(), c.Path), nil
	case "add_packages":
		if u.Kind == Package && u.Package != nil {
			return add(&u.Package.Inputs, "dependency")
		}
		return add(&u.Packages, "package")
	case "remove_packages":
		if u.Kind == Package && u.Package != nil {
			return remove(&u.Package.Inputs, "dependency")
		}
		return remove(&u.Packages, "package")
	case "add_imports":
		return add(&u.Imports, "import")
	case "remove_imports":
		return remove(&u.Imports, "import")
	case "add_overlays":
		return add(&u.Overlays, "overlay")
	case "remove_overlays":
		return remove(&u.Overlays, "overlay")
	case "write_file":
		if !u.Kind.HasOptions() {
			return "", fmt.Errorf("a %s cannot install files, use unit \"flake\" to add one to the repository", u.Kind)
		}
		c.Replaces = false
		verb := writeFile(&u.Files, c)
		return fmt.Sprintf("%s: %s file %s", u.Ref(), verb, c.Path), nil
	case "delete_file":
		if !deleteFile(&u.Files, c.Path) {
			return "", fmt.Errorf("%s has no file %s", u.Ref(), c.Path)
		}
		return fmt.Sprintf("%s: removed file %s", u.Ref(), c.Path), nil
	case "remove_unit":
		return f.removeUnit(u)
	case "rename_unit":
		return f.renameUnit(u, c.Name)
	case "patch_unit":
		return u.Ref() + ": updated " + describePatch(c.Patch), merge(u, c.Patch, "kind")
	}
	return "", fmt.Errorf("unknown change %q", c.Do)
}

func (f *Flake) addInput(c Change) (string, error) {
	in := Input{Name: c.Name, URL: c.URL}
	for _, x := range c.Follows {
		if in.Follows == nil {
			in.Follows = map[string]string{}
		}
		in.Follows[x] = x
	}
	if in.URL == "" {
		return "", fmt.Errorf("input %s needs a url", c.Name)
	}
	for i := range f.Inputs {
		if f.Inputs[i].Name == in.Name {
			f.Inputs[i] = in
			return "Changed input " + in.Name, nil
		}
	}
	f.Inputs = append(f.Inputs, in)
	return "Added input " + in.Name, nil
}

func (f *Flake) repoFile(c Change) (string, error) {
	p, err := CleanPath(c.Path)
	if err != nil {
		return "", err
	}
	if c.Do == "delete_file" {
		if strings.HasSuffix(c.Path, "/") {
			p += "/"
		}
		back := f.Own(p) != nil
		if !deleteFile(&f.Files, p) {
			return "", fmt.Errorf("no file %s", p)
		}
		if back {
			return "nixplore writes " + p + " again", nil
		}
		return "Removed file " + p, nil
	}
	c.Path = p
	c.Replaces = c.Replaces || f.Own(p) != nil
	if writeFile(&f.Files, c) == "changed" {
		return "Changed file " + p, nil
	}
	return "Added file " + p, nil
}

func writeFile(files *[]File, c Change) string {
	next := File{Path: c.Path, Content: c.Content, Executable: c.Executable, Blob: c.Blob, Replaces: c.Replaces}
	for i := range *files {
		if (*files)[i].Path == c.Path {
			(*files)[i] = next
			return "changed"
		}
	}
	*files = append(*files, next)
	return "added"
}

// deleteFile removes a file, or everything in a folder when the path ends with
// a slash.
func deleteFile(files *[]File, p string) bool {
	n := len(*files)
	*files = slices.DeleteFunc(*files, func(f File) bool {
		return f.Path == p || strings.HasSuffix(p, "/") && strings.HasPrefix(f.Path, p)
	})
	return len(*files) != n
}

// removeUnit deletes a unit and every reference to it.
func (f *Flake) removeUnit(u *Unit) (string, error) {
	f.Units = slices.DeleteFunc(f.Units, func(x *Unit) bool { return x == u })
	for _, x := range f.Units {
		if u.Kind == Home {
			x.Homes = slices.DeleteFunc(x.Homes, func(h string) bool { return h == u.Name })
		}
		if u.Kind == Module {
			x.Imports = slices.DeleteFunc(x.Imports, func(r string) bool { return r == "self#"+u.Name })
		}
		if u.Kind == Package {
			x.Packages = slices.DeleteFunc(x.Packages, func(r string) bool { return r == "self#"+u.Name })
		}
	}
	return "Removed " + u.Ref(), nil
}

func (f *Flake) renameUnit(u *Unit, name string) (string, error) {
	if name == "" {
		return "", fmt.Errorf("name is missing")
	}
	if x := f.Unit(u.Kind, name); x != nil && x != u {
		return "", fmt.Errorf("there is already a unit %s", x.Ref())
	}
	old := u.Name
	u.Name = name
	replace := func(list []string, from, to string) {
		for i := range list {
			if list[i] == from {
				list[i] = to
			}
		}
	}
	for _, x := range f.Units {
		switch u.Kind {
		case Home:
			replace(x.Homes, old, name)
		case Module:
			replace(x.Imports, "self#"+old, "self#"+name)
		case Package:
			replace(x.Packages, "self#"+old, "self#"+name)
		}
	}
	return fmt.Sprintf("Renamed %s/%s to %s", u.Kind, old, name), nil
}

func describePatch(patch json.RawMessage) string {
	var m map[string]json.RawMessage
	if json.Unmarshal(patch, &m) != nil {
		return "nothing"
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return strings.Join(keys, ", ")
}

// merge applies an RFC 7396 merge patch to a struct. Unknown fields are
// errors, so that a misspelt key does not get lost silently.
func merge(target any, patch json.RawMessage, protected ...string) error {
	var p map[string]any
	if err := json.Unmarshal(patch, &p); err != nil || p == nil {
		return fmt.Errorf("patch must be a JSON object")
	}
	for _, k := range protected {
		if _, ok := p[k]; ok {
			return fmt.Errorf("%s cannot be changed with a patch", k)
		}
	}
	data, err := json.Marshal(target)
	if err != nil {
		return err
	}
	var doc map[string]any
	if err := json.Unmarshal(data, &doc); err != nil {
		return err
	}
	data, err = json.Marshal(mergeValue(doc, p))
	if err != nil {
		return err
	}
	fresh := reflect.New(reflect.TypeOf(target).Elem())
	if err := strict.Decode(data, fresh.Interface()); err != nil {
		return fmt.Errorf("patch: %w", err)
	}
	reflect.ValueOf(target).Elem().Set(fresh.Elem())
	return nil
}

func mergeValue(doc, patch any) any {
	p, ok := patch.(map[string]any)
	if !ok {
		return patch
	}
	d, ok := doc.(map[string]any)
	if !ok {
		d = map[string]any{}
	}
	for k, v := range p {
		if v == nil {
			delete(d, k)
		} else {
			d[k] = mergeValue(d[k], v)
		}
	}
	return d
}
