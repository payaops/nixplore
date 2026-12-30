package app

import (
	"context"
	"slices"
	"strings"

	"nixplore/internal/gen"
	"nixplore/internal/model"
	"nixplore/internal/store"
)

func init() {
	register(Op{Name: "edit_file", Title: "Edit the code of a file", Group: "Flakes", Use: "file edit FLAKE PATH", Scope: store.WriteScope, Idempotent: true,
		Description: "Saves a new version of a file in the repository, also of one that nixplore generates. It reads the code back into the settings, so packages, options, " +
			"imports and inputs stay in step. When the code says more than settings can, nothing is saved and the error lists the lines. Then either change them, or save with " +
			"as set to own: nixplore stops writing that file, and the settings behind it have no effect until the file is given back, with the change delete_file for the unit flake."}, (*App).EditFile)
}

// CodeRequest is a new version of a file.
type CodeRequest struct {
	Flake      string `json:"flake" jsonschema:"name of the flake"`
	Path       string `json:"path" jsonschema:"path in the repository, such as hosts/laptop/default.nix or flake.nix, see get_files"`
	Content    string `json:"content" jsonschema:"the complete new text of the file"`
	As         string `json:"as,omitempty" jsonschema:"for generated files. Empty: change the settings, or save nothing when something would get lost. settings: change the settings, although comments without a place in them get lost. own: keep the file word by word, nixplore stops writing it"`
	Executable *bool  `json:"executable,omitempty" jsonschema:"set or remove the executable bit; only for files of your own"`
	Rev        int    `json:"rev,omitempty" jsonschema:"version the text is based on; the edit fails when somebody else changed the flake since"`
	DryRun     bool   `json:"dry_run,omitempty" jsonschema:"only check the text, do not save it"`
}

// CodeResult reports what an edited file did.
type CodeResult struct {
	*EditResult
	Own bool `json:"own" jsonschema:"the file is kept word by word, nixplore does not write it"`
}

// EditFile saves an edited file.
func (a *App) EditFile(ctx context.Context, in CodeRequest) (*CodeResult, error) {
	f, err := a.own(ctx, in.Flake)
	if err != nil {
		return nil, err
	}
	if in.Rev != 0 && in.Rev != f.Rev {
		return nil, store.ErrConflict
	}
	if !slices.Contains([]string{"", "settings", "own"}, in.As) {
		return nil, &Problem{Code: Invalid, Message: "as has to be empty, settings or own", Fields: map[string]string{"as": "unknown"}}
	}
	at, err := model.CleanPath(in.Path)
	if err != nil {
		return nil, problem(Invalid, "%s", err)
	}
	if at == "flake.lock" {
		return nil, problem(Invalid, "Nix writes flake.lock. To get newer versions, update the inputs with update_lock")
	}
	content := strings.ReplaceAll(in.Content, "\r\n", "\n")
	if !IsText([]byte(content)) {
		return nil, problem(Invalid, "this is not text; use upload_file for other files")
	}

	i := slices.IndexFunc(f.Doc.Files, func(x model.File) bool { return x.Path == at })
	save := func(next *model.Flake, done []string, own bool) (*CodeResult, error) {
		res, err := a.save(ctx, f, next, strings.Join(done, "; "), in.DryRun)
		if err != nil {
			return nil, err
		}
		if res.Done = done; res.Unchanged {
			res.Done = []string{"The code means the same as before. nixplore lays it out in its own way"}
			if own {
				res.Done = []string{"Nothing has changed"}
			}
		}
		return &CodeResult{res, own}, nil
	}
	write := func(done string, replaces bool) (*CodeResult, error) {
		c := model.Change{Do: "write_file", Unit: "flake", Path: at, Content: content, Replaces: replaces}
		if in.Executable != nil {
			c.Executable = *in.Executable
		} else if i >= 0 {
			c.Executable = f.Doc.Files[i].Executable
		}
		next, _, err := f.Doc.Apply([]model.Change{c})
		if err != nil {
			return nil, err
		}
		return save(next, []string{done}, true)
	}
	generated := gen.Generated(f.Doc, at)
	if i >= 0 && (!generated || in.As != "settings") {
		return write("Changed file "+at, generated)
	}
	if !generated {
		return nil, problem(NotFound, "there is no file %s; add one with the change write_file and the unit flake", at)
	}

	// Files that are kept word by word anyway cannot be taken over, and code
	// that is not valid can only be repaired there.
	r, err := gen.Read(f.Doc, at, content)
	if in.As == "own" && (err != nil || !r.Plain) {
		return write("nixplore does not write "+at+" any more", true)
	}
	if err != nil {
		return nil, err
	}
	if r.Doc == nil || len(r.Unread) > 0 && in.As != "settings" {
		return nil, unread(at, r)
	}
	if err := a.accept(ctx, r.Doc); err != nil {
		return nil, err
	}
	if len(r.Done) == 0 {
		r.Done = []string{"Changed " + at}
	}
	return save(r.Doc, r.Done, false)
}

func unread(at string, r *gen.Reading) *Problem {
	var b strings.Builder
	if r.Doc != nil {
		b.WriteString("the settings can hold everything in " + at + " except for comments. Nothing was saved yet:")
	} else {
		b.WriteString("the settings cannot hold everything in " + at + ". Nothing was saved yet:")
	}
	for i, u := range r.Unread {
		if i == 8 {
			b.WriteString("\n- …")
			break
		}
		b.WriteString("\n- " + u.String())
	}
	b.WriteString("\nChange these places, or save the file as your own, with as set to own.")
	if r.Doc != nil {
		b.WriteString(" With as set to settings it is saved without these comments.")
	}
	return &Problem{Code: Invalid, Message: b.String(), Unread: r.Unread}
}

// idle says which changes have no effect because the user writes the code.
func idle(f *model.Flake, changes []model.Change) []string {
	var out []string
	for _, c := range changes {
		at := ""
		if u, err := f.Find(c.Unit); err == nil && slices.Contains([]string{"set_option", "unset_option", "add_packages", "remove_packages", "add_imports", "remove_imports", "add_overlays", "remove_overlays"}, c.Do) {
			if own := f.OwnCode(u); own != nil {
				at = own.Path
			}
		} else if own := f.Own("flake.nix"); own != nil && slices.Contains([]string{"add_input", "remove_input", "add_unit"}, c.Do) {
			at = own.Path
		}
		if at != "" {
			if s := "This has no effect as long as you write " + at + " yourself: change that file, or give it back to nixplore"; !slices.Contains(out, s) {
				out = append(out, s)
			}
		}
	}
	return out
}
