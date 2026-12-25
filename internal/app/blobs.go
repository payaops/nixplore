package app

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"cmp"
	"compress/bzip2"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"nixplore/internal/catalog"
	"nixplore/internal/gen"
	"nixplore/internal/model"
	"nixplore/internal/nixexpr"
	"nixplore/internal/store"
	"nixplore/internal/vet"
)

func init() {
	register(Op{Name: "upload_file", Title: "Upload a file or an archive", Group: "Flakes", Use: "file upload FLAKE FILE", Scope: store.WriteScope,
		Description: "Adds a file of any kind to a flake, such as an image, a font or a certificate, or unpacks a zip or tar archive into a folder. " +
			"With option the option is set to the file, for example a wallpaper. Text is easier to write with edit_flake."}, (*App).UploadFile)
}

const (
	// MaxFile limits the size of an uploaded file.
	MaxFile = 32 << 20
	// maxBlobs limits the size of all uploaded files of a flake.
	maxBlobs = 48 << 20
	// maxText is up to which size text is part of the document, where it can be
	// edited. Every version in the history has a copy.
	maxText = 256 << 10
	// maxEntries limits the number of files in an archive.
	maxEntries = 2000
	// blobGrace is how long contents stay that belong to no flake. They are
	// uploaded before the flake is saved.
	blobGrace = time.Minute
)

// IsText reports whether contents can be shown and edited.
func IsText(data []byte) bool { return utf8.Valid(data) && bytes.IndexByte(data, 0) < 0 }

func (a *App) blobPath(hash string) string {
	return filepath.Join(a.Dir, "blobs", hash[:2], hash)
}

func digest(data []byte) string { return fmt.Sprintf("%x", sha256.Sum256(data)) }

// putBlob stores contents for an account.
func (a *App) putBlob(ctx context.Context, user int64, data []byte) (string, error) {
	hash := digest(data)
	a.blobs.RLock() // nothing is removed meanwhile
	defer a.blobs.RUnlock()
	at := a.blobPath(hash)
	if st, err := os.Stat(at); err != nil || st.Size() != int64(len(data)) {
		if err := os.MkdirAll(filepath.Dir(at), 0o700); err != nil {
			return "", err
		}
		tmp, err := os.CreateTemp(filepath.Dir(at), ".new-*")
		if err != nil {
			return "", err
		}
		_, err = tmp.Write(data)
		if err = errors.Join(err, tmp.Close()); err == nil {
			err = os.Rename(tmp.Name(), at)
		}
		if err != nil {
			os.Remove(tmp.Name())
			return "", err
		}
	} else {
		t := time.Now()
		os.Chtimes(at, t, t)
	}
	return hash, a.Store.AddBlob(ctx, user, hash, int64(len(data)))
}

// cleanBlobs removes uploaded contents that nothing refers to any more.
func (a *App) cleanBlobs(ctx context.Context, user int64) error {
	a.blobs.Lock()
	defer a.blobs.Unlock()
	if err := a.Store.PruneBlobs(ctx, user, blobGrace); err != nil {
		return err
	}
	return filepath.WalkDir(filepath.Join(a.Dir, "blobs"), func(p string, d fs.DirEntry, err error) error {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil || d.IsDir() {
			return err
		}
		st, err := d.Info()
		if err != nil || time.Since(st.ModTime()) < blobGrace {
			return nil
		}
		used, err := a.Store.HasBlob(ctx, d.Name())
		if err != nil || used {
			return err
		}
		return os.Remove(p)
	})
}

// pack turns contents into a file of a flake: short text stays editable, the
// rest is stored next to the database.
func (a *App) pack(ctx context.Context, f model.File, data []byte) (model.File, error) {
	f.Content, f.Blob, f.Size = "", "", 0
	if IsText(data) && len(data) <= maxText {
		f.Content = string(data)
		return f, nil
	}
	if len(data) > MaxFile {
		return f, problem(Invalid, "%s is larger than %d MB; keep it somewhere else and fetch it with pkgs.fetchurl", f.Path, MaxFile>>20)
	}
	var err error
	f.Blob, err = a.putBlob(ctx, ActorFrom(ctx).User.ID, data)
	f.Size = int64(len(data))
	return f, err
}

// checkBlobs makes sure that a document only refers to contents of the actor.
func (a *App) checkBlobs(ctx context.Context, doc *model.Flake) error {
	total := int64(0)
	seen := map[string]int64{}
	return doc.Blobs(func(f *model.File) error {
		size, ok := seen[f.Blob]
		if !ok {
			x := ActorFrom(ctx)
			if x.User == nil {
				return problem(Unauthorized, "log in first")
			}
			var err error
			if size, err = a.Store.UseBlob(ctx, x.User.ID, f.Blob); errors.Is(err, store.ErrNotFound) {
				return problem(Invalid, "the contents of %s are missing here, upload the file again", f.Path)
			} else if err != nil {
				return err
			}
			seen[f.Blob] = size
		}
		f.Size = size // whatever the document says
		if total += size; total > maxBlobs {
			return problem(Invalid, "the uploaded files of a flake may have %d MB together; keep big files somewhere else and fetch them", maxBlobs>>20)
		}
		return nil
	})
}

// adopt gives an account the uploaded contents of a flake that comes from
// somewhere else. trusted is set when the actor may see that flake here;
// otherwise the contents have to be in the tree.
func (a *App) adopt(ctx context.Context, doc *model.Flake, tree gen.Tree, trusted bool) (notes []string, err error) {
	if ActorFrom(ctx).User == nil {
		return nil, problem(Unauthorized, "log in first")
	}
	user := ActorFrom(ctx).User.ID
	made, err := gen.Generate(doc)
	if err != nil {
		return nil, err
	}
	next := map[string]string{} // hash in the document -> hash of the contents
	for _, x := range made {
		if x.Blob == "" || next[x.Blob] != "" {
			continue
		}
		var data []byte
		if trusted {
			if data, err = os.ReadFile(a.blobPath(x.Blob)); err != nil {
				data = nil
			}
		}
		if data == nil {
			f, ok := tree.Get(x.Path)
			if !ok {
				if _, err := a.Store.UseBlob(ctx, user, x.Blob); err != nil {
					return nil, problem(Invalid, "%s is missing, so the flake cannot be copied completely", x.Path)
				}
				next[x.Blob] = x.Blob
				continue
			}
			data = []byte(f.Content)
		}
		hash, err := a.putBlob(ctx, user, data)
		if err != nil {
			return nil, err
		}
		if hash != x.Blob {
			notes = append(notes, x.Path+" was changed outside of nixplore; the new file was imported")
		}
		next[x.Blob] = hash
	}
	return notes, doc.Blobs(func(f *model.File) error {
		f.Blob = next[f.Blob]
		return nil
	})
}

// fill puts the uploaded contents into a tree.
func (a *App) fill(tree gen.Tree) (gen.Tree, error) {
	out := tree
	for i, f := range tree {
		if f.Blob == "" {
			continue
		}
		if &out[0] == &tree[0] {
			out = slices.Clone(tree)
		}
		data, err := os.ReadFile(a.blobPath(f.Blob))
		if err != nil {
			return nil, problem(Failed, "the contents of %s are missing on the server, upload the file again", f.Path)
		}
		out[i] = gen.File{Path: f.Path, Content: string(data), Executable: f.Executable}
	}
	return out, nil
}

// draft is like Draft, with the contents of uploaded files.
func (a *App) draft(f *store.Flake) (gen.Tree, error) {
	tree, err := Draft(f)
	if err != nil {
		return nil, err
	}
	return a.fill(tree)
}

// hollow takes contents that are not text out of a tree, the way the model
// describes them.
func hollow(tree gen.Tree) gen.Tree {
	out := slices.Clone(tree)
	for i, f := range out {
		if data := []byte(f.Content); !IsText(data) {
			out[i].Content, out[i].Blob, out[i].Size = "", digest(data), int64(len(data))
		}
	}
	return out
}

// UploadRequest is a file for a flake.
type UploadRequest struct {
	Flake      string `json:"flake" jsonschema:"name of the flake"`
	File       []byte `json:"file" jsonschema:"contents, encoded as base64"`
	Name       string `json:"name,omitempty" jsonschema:"name of the file, such as wallpaper.png; needed when path is missing, and to know the format of an archive"`
	Path       string `json:"path,omitempty" jsonschema:"where to put it: a path in the repository, or on the machine when unit is given. For an archive, the folder. By default the name"`
	Unit       string `json:"unit,omitempty" jsonschema:"unit that installs the file on the machine, or whose option is set; leave it out to only add the file to the repository"`
	Option     string `json:"option,omitempty" jsonschema:"option of the unit that is set to the file, such as services.displayManager.sddm.settings.Theme.Background; the file goes to the folder assets of the repository"`
	Unpack     bool   `json:"unpack,omitempty" jsonschema:"unpack a .zip, .tar, .tar.gz or .tar.bz2 archive"`
	Executable bool   `json:"executable,omitempty" jsonschema:"set the executable bit"`
	Rev        int    `json:"rev,omitempty" jsonschema:"version the change is based on; it fails when somebody else changed the flake since"`
}

// UploadResult says where a file is.
type UploadResult struct {
	*EditResult
	Path  string   `json:"path" jsonschema:"where the file or folder is"`
	Files int      `json:"files" jsonschema:"number of files that were added"`
	Notes []string `json:"notes,omitempty"`
}

// UploadFile adds a file or the contents of an archive.
func (a *App) UploadFile(ctx context.Context, in UploadRequest) (*UploadResult, error) {
	f, err := a.own(ctx, in.Flake)
	if err != nil {
		return nil, err
	}
	if in.Rev != 0 && in.Rev != f.Rev {
		return nil, store.ErrConflict
	}
	if len(in.File) > MaxFile {
		return nil, problem(Invalid, "the file is larger than %d MB; keep it somewhere else and fetch it with pkgs.fetchurl", MaxFile>>20)
	}
	name := path.Base("/" + strings.ReplaceAll(in.Name, `\`, "/"))
	if name == "/" || name == "." || name == ".." {
		name = ""
	}
	at := strings.TrimSpace(in.Path)
	if name == "" && at != "" {
		name = path.Base(at)
	}
	if name == "" {
		return nil, problem(Invalid, "give the file a name or a path")
	}
	suffix := archiveSuffix.FindString(strings.ToLower(name))
	if in.Unpack {
		name = cmp.Or(name[:len(name)-len(suffix)], "files")
	}
	onMachine := in.Option == "" && in.Unit != "" && in.Unit != "flake"
	switch {
	case onMachine && at == "":
		return nil, problem(Invalid, "path is missing: the place of the file on the machine")
	case at == "" && in.Option == "":
		at = name
	case strings.HasSuffix(at, "/") && !in.Unpack:
		at += name
	}
	at = strings.TrimSuffix(at, "/")

	var unit *model.Unit
	if in.Option != "" {
		if in.Unit == "flake" {
			return nil, problem(Invalid, "name the unit with the option")
		}
		if unit, err = f.Doc.Find(in.Unit); err != nil {
			return nil, problem(NotFound, "%s", err)
		}
		if at == "" {
			at = freeAsset(f.Doc, unit, in.Option, gen.AssetPath(name), digest(in.File))
		}
	}

	type entry struct {
		path string
		data []byte
		exec bool
	}
	entries := []entry{{at, in.File, in.Executable}}
	var notes []string
	if in.Unpack {
		files, skipped, err := unpack(suffix, in.File)
		if err != nil {
			return nil, err
		}
		notes, entries = skipped, nil
		for _, x := range files {
			entries = append(entries, entry{at + "/" + x.Path, []byte(x.Content), x.Executable})
		}
	}
	size := int64(0)
	for _, x := range entries {
		size += int64(len(x.data))
	}
	if err := a.room(ctx, size); err != nil {
		return nil, err
	}
	target := "flake"
	if onMachine {
		target = in.Unit
	}
	var changes []model.Change
	for _, x := range entries {
		file, err := a.pack(ctx, model.File{Path: x.path, Executable: x.exec}, x.data)
		if err != nil {
			return nil, err
		}
		changes = append(changes, model.Change{Do: "write_file", Unit: target, Path: file.Path, Content: file.Content, Blob: file.Blob, Executable: file.Executable})
	}
	if unit != nil {
		c, err := a.pointTo(ctx, f.Doc, unit, in.Option, at, !in.Unpack && IsText(in.File))
		if err != nil {
			return nil, err
		}
		changes = append(changes, c)
	}
	next, done, err := f.Doc.Apply(changes)
	if err != nil {
		return nil, err
	}
	if in.Unpack {
		what := fmt.Sprintf("Unpacked %s into %s", plural(len(entries), "file"), at)
		done = append([]string{what}, done[len(entries):]...)
	}
	res, err := a.save(ctx, f, next, strings.Join(done, "; "), false)
	if err != nil {
		return nil, err
	}
	res.Done = done
	return &UploadResult{EditResult: res, Path: at, Files: len(entries), Notes: notes}, nil
}

// freeAsset finds a path for the file of an option. A file that the option
// uses already is replaced, one that belongs to something else is not.
func freeAsset(doc *model.Flake, u *model.Unit, option, want, hash string) string {
	ext := path.Ext(want)
	for i := 1; ; i++ {
		at := want
		if i > 1 {
			at = fmt.Sprintf("%s-%d%s", strings.TrimSuffix(want, ext), i, ext)
		}
		j := slices.IndexFunc(doc.Files, func(f model.File) bool { return f.Path == at || strings.HasPrefix(f.Path, at+"/") })
		if j < 0 || doc.Files[j].Blob == hash || digest([]byte(doc.Files[j].Content)) == hash && doc.Files[j].Blob == "" {
			return at
		}
		if o := u.Option(option); o != nil {
			if rel, err := gen.PathFrom(u, at); err == nil && refersTo(string(o.Value), rel) {
				return at
			}
		}
	}
}

func refersTo(value, rel string) bool {
	i := strings.Index(value, rel)
	return i >= 0 && !regexp.MustCompile(`^[\w./+-]`).MatchString(value[i+len(rel):])
}

// pointTo sets an option to a file of the repository, in the way its type
// needs.
func (a *App) pointTo(ctx context.Context, doc *model.Flake, u *model.Unit, option, at string, text bool) (model.Change, error) {
	c := model.Change{Do: "set_option", Unit: u.Ref(), Path: option}
	if !u.Kind.HasOptions() {
		return c, problem(Invalid, "a %s has no options", u.Kind)
	}
	rel, err := gen.PathFrom(u, at)
	if err != nil {
		return c, err
	}
	t := catalog.Type{Kind: catalog.TPath}
	if x, err := a.Catalog.Index(ctx, string(u.OptionKind()), vet.Release(doc)); err == nil {
		if found, ok := x.TypeOf(ctx, option); ok {
			t = found
		}
	}
	if !t.TakesFile() {
		return c, problem(Invalid, "%s cannot be set to a file", option)
	}
	code := func(t catalog.Type) (string, error) {
		switch t.Kind {
		case catalog.TString:
			return `"${` + rel + `}"`, nil
		case catalog.TLines:
			if text {
				return "builtins.readFile " + rel, nil
			}
			return `"${` + rel + `}"`, nil
		}
		return rel, nil
	}
	raw := func(code string) json.RawMessage {
		v, _ := json.Marshal(map[string]string{nixexpr.RawKey: code})
		return v
	}
	now := u.Option(option)
	if now != nil {
		c.Priority, c.Comment = now.Priority, now.Comment
	}
	if t.Kind != catalog.TList {
		s, err := code(t)
		c.Value = raw(s)
		return c, err
	}
	elem := catalog.Type{Kind: catalog.TPath}
	if t.Elem != nil {
		elem = *t.Elem
	}
	s, err := code(elem)
	if err != nil {
		return c, err
	}
	var list []json.RawMessage
	if now != nil {
		if json.Unmarshal(now.Value, &list) != nil {
			return c, problem(Invalid, "%s is set with a Nix expression, add %s to it by hand", option, rel)
		}
	}
	if !slices.ContainsFunc(list, func(v json.RawMessage) bool { return refersTo(string(v), rel) }) {
		list = append(list, raw(s))
	}
	c.Value, err = json.Marshal(list)
	return c, err
}

var archiveSuffix = regexp.MustCompile(`\.(zip|tar|tgz|tbz2?|txz|tar\.(gz|bz2|xz|zst|lz4?)|7z|rar)$`)

// unpack reads an archive. A single folder around everything is left out.
func unpack(suffix string, data []byte) (gen.Tree, []string, error) {
	var tree gen.Tree
	links, total := 0, int64(0)
	add := func(name string, exec bool, r io.Reader) error {
		name = strings.ReplaceAll(name, `\`, "/")
		if base := path.Base(name); base == ".DS_Store" || strings.HasPrefix(name, "__MACOSX/") {
			return nil
		}
		p, err := model.CleanPath(name)
		if err != nil {
			return problem(Invalid, "the archive cannot be used: %s", err)
		}
		if len(tree) == maxEntries {
			return problem(Invalid, "the archive has more than %d files", maxEntries)
		}
		// What the archive says about sizes may be wrong.
		b, err := io.ReadAll(io.LimitReader(r, maxBlobs-total+1))
		if err != nil {
			return err
		}
		if total += int64(len(b)); total > maxBlobs {
			return problem(Invalid, "the archive has more than %d MB of files", maxBlobs>>20)
		}
		tree = append(tree, gen.File{Path: p, Content: string(b), Executable: exec})
		return nil
	}
	damaged := func(err error) error {
		var p *Problem
		if errors.As(err, &p) {
			return err
		}
		return problem(Invalid, "the archive is damaged, or its name does not fit its format: %s", err)
	}
	untar := func(r io.Reader) error {
		for t := tar.NewReader(r); ; {
			h, err := t.Next()
			if err == io.EOF {
				return nil
			}
			if err != nil {
				return err
			}
			switch h.Typeflag {
			case tar.TypeReg:
				if err := add(h.Name, h.Mode&0o100 != 0, t); err != nil {
					return err
				}
			case tar.TypeSymlink, tar.TypeLink:
				links++
			}
		}
	}
	var err error
	switch suffix {
	case ".zip":
		var z *zip.Reader
		if z, err = zip.NewReader(bytes.NewReader(data), int64(len(data))); err != nil {
			break
		}
		for _, f := range z.File {
			switch m := f.Mode(); {
			case m&fs.ModeSymlink != 0:
				links++
				continue
			case !m.IsRegular():
				continue
			}
			var r io.ReadCloser
			if r, err = f.Open(); err != nil {
				break
			}
			err = add(f.Name, f.Mode()&0o100 != 0, r)
			r.Close()
			if err != nil {
				break
			}
		}
	case ".tar":
		err = untar(bytes.NewReader(data))
	case ".tgz", ".tar.gz":
		var z *gzip.Reader
		if z, err = gzip.NewReader(bytes.NewReader(data)); err == nil {
			err = untar(z)
		}
	case ".tbz", ".tbz2", ".tar.bz2":
		err = untar(bzip2.NewReader(bytes.NewReader(data)))
	default:
		return nil, nil, problem(Invalid, "only .zip, .tar, .tar.gz and .tar.bz2 archives can be unpacked here. Pack the files again as one of these, or upload the archive as it is")
	}
	if err != nil {
		return nil, nil, damaged(err)
	}
	if len(tree) == 0 {
		return nil, nil, problem(Invalid, "there are no files in the archive")
	}
	if top, _, ok := strings.Cut(tree[0].Path, "/"); ok && !slices.ContainsFunc(tree, func(f gen.File) bool { return !strings.HasPrefix(f.Path, top+"/") }) {
		for i := range tree {
			tree[i].Path = tree[i].Path[len(top)+1:]
		}
	}
	// Later entries win, the way every other tool unpacks.
	last := map[string]int{}
	for i, f := range tree {
		last[f.Path] = i
	}
	if len(last) < len(tree) {
		var once gen.Tree
		for i, f := range tree {
			if last[f.Path] == i {
				once = append(once, f)
			}
		}
		tree = once
	}
	var notes []string
	if links > 0 {
		notes = append(notes, plural(links, "link")+" in the archive were left out")
	}
	return tree, notes, nil
}
