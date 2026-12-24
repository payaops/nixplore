package gen

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"nixplore/internal/known"
	"nixplore/internal/model"
	nx "nixplore/internal/nixexpr"
)

// FakeHash marks a hash that still has to be computed.
const FakeHash = "lib.fakeHash"

func hash(s string) nx.Expr {
	if s == "" {
		return nx.Raw(FakeHash)
	}
	return nx.Str(s)
}

// versioned renders a string in which ${version} refers to finalAttrs.
func versioned(s string) nx.Expr {
	if !strings.Contains(s, "${version}") {
		return nx.Str(s)
	}
	parts := strings.Split(s, "${version}")
	for i := range parts {
		q := nx.Quote(parts[i])
		parts[i] = q[1 : len(q)-1]
	}
	return nx.Raw(`"` + strings.Join(parts, "${finalAttrs.version}") + `"`)
}

func (g *generator) pkg(u *model.Unit) error {
	p := u.Package
	dir := Dir(u)
	switch p.Builder {
	case "script":
		return g.script(u)
	case "appimage":
		return g.appimage(u)
	}

	args := []string{"lib"}
	need := func(names ...string) {
		for _, n := range names {
			// Nested attributes come from their top-level set.
			n, _, _ = strings.Cut(n, ".")
			if !slices.Contains(args, n) {
				args = append(args, n)
			}
		}
	}
	list := func(names []string) nx.List {
		var l nx.List
		for _, n := range names {
			need(n)
			l = append(l, nx.Raw(n))
		}
		return l
	}

	version := p.Version
	if version == "" {
		version = "0.1.0"
	}
	set := nx.Set(attr("pname", nx.Str(u.Name)), attr("version", nx.Str(version)))
	add := func(b ...nx.Binding) { set.Bindings = append(set.Bindings, b...) }
	gap := func(k string, v nx.Expr) nx.Binding { return nx.Binding{Path: []string{k}, Value: v, Gap: true} }

	src, err := g.source(p, dir, need)
	if err != nil {
		return err
	}
	main := p.MainProgram
	if main == "" {
		main = u.Name
	}
	phases := maps.Clone(p.Phases)
	if phases == nil {
		phases = map[string]string{}
	}

	builder := "stdenv.mkDerivation"
	native := slices.Clone(p.NativeInputs)
	want := func(names ...string) {
		for _, n := range names {
			if !slices.Contains(native, n) {
				native = append(native, n)
			}
		}
	}
	var deps []nx.Binding
	switch p.Builder {
	case "stdenv":
		need("stdenv")
	case "cmake":
		need("stdenv")
		want("cmake", "ninja", "pkg-config")
	case "meson":
		need("stdenv")
		want("meson", "ninja", "pkg-config")
	case "binary":
		need("stdenv")
		want("autoPatchelfHook")
		single := false
		switch file := strings.ToLower(p.Source.URL); {
		case strings.HasSuffix(file, ".deb"):
			want("dpkg")
			if phases["installPhase"] == "" {
				phases["installPhase"] = "runHook preInstall\nmkdir -p $out\ncp -r usr/* $out\nrunHook postInstall"
			}
		case strings.HasSuffix(file, ".zip"):
			want("unzip")
		case p.Source.Type == "url" && !isArchive(file):
			single = true
		}
		if single {
			deps = append(deps, gap("dontUnpack", nx.Bool(true)))
		} else if !strings.HasSuffix(strings.ToLower(p.Source.URL), ".deb") && p.Source.Type == "url" {
			deps = append(deps, gap("sourceRoot", nx.Str(".")))
		}
		if phases["installPhase"] == "" {
			find, from := "", "$src"
			if !single {
				from = `"$program"`
				find = "program=$(find . -type f -name " + quoteShell(main) + ` | head -n 1)
if [ -z "$program" ]; then
  echo "The archive has no program called ` + main + `, only: $(find . -type f -perm -u+x -printf '%f ')" >&2
  exit 1
fi
`
			}
			phases["installPhase"] = "runHook preInstall\n" + find + "install -Dm755 " + from + " $out/bin/" + quoteShell(main) + "\nrunHook postInstall"
		}
	case "go":
		builder = "buildGoModule"
		need(builder)
		if p.NoDeps {
			deps = append(deps, gap("vendorHash", nx.Null{}))
		} else {
			deps = append(deps, gap("vendorHash", hash(p.DepsHash)))
		}
	case "rust":
		builder = "rustPlatform.buildRustPackage"
		need("rustPlatform")
		deps = append(deps, gap("cargoHash", hash(p.DepsHash)))
	case "node":
		builder = "buildNpmPackage"
		need(builder)
		deps = append(deps, gap("npmDepsHash", hash(p.DepsHash)))
	case "python":
		builder = "python3Packages.buildPythonApplication"
		need("python3Packages")
		add(attr("pyproject", nx.Bool(true)))
	default:
		return model.Invalid("unknown builder %q", p.Builder)
	}
	add(gap("src", src))
	add(deps...)

	if p.Builder == "python" {
		system := p.BuildSystem
		if len(system) == 0 {
			system = []string{"setuptools"}
		}
		py := func(names []string) nx.Expr {
			var l nx.List
			for _, n := range names {
				l = append(l, nx.Raw(n))
			}
			if len(l) == 1 {
				return nx.List{nx.Raw("python3Packages." + names[0])}
			}
			return nx.With{Scope: "python3Packages", Body: l}
		}
		add(gap("build-system", py(system)))
		if len(p.PythonDeps) > 0 {
			add(gap("dependencies", py(p.PythonDeps)))
		}
	}
	if len(native) > 0 {
		add(gap("nativeBuildInputs", list(native)))
	}
	if len(p.Inputs) > 0 {
		add(gap("buildInputs", list(p.Inputs)))
	}
	if p.SkipTests {
		add(gap("doCheck", nx.Bool(false)))
	}
	for _, k := range sortedKeys(phases) {
		if !strings.HasSuffix(k, "Phase") && !strings.HasPrefix(k, "pre") && !strings.HasPrefix(k, "post") {
			return model.Invalid("%q is not a build phase", k)
		}
		add(gap(k, nx.Str(strings.TrimRight(phases[k], "\n")+"\n")))
	}
	for _, k := range sortedKeys(p.Attributes) {
		v, err := nx.ParseJSON(p.Attributes[k])
		if err != nil {
			return fmt.Errorf("attribute %s: %w", k, err)
		}
		need(nx.Variables(nx.Print(v))...)
		if i := slices.IndexFunc(set.Bindings, func(b nx.Binding) bool { return len(b.Path) == 1 && b.Path[0] == k }); i >= 0 {
			set.Bindings[i].Value = v
		} else {
			add(gap(k, v))
		}
	}
	meta, err := metadata(u, main)
	if err != nil {
		return err
	}
	add(gap("meta", meta))

	body := nx.Call{Fn: builder, Args: []nx.Expr{nx.Lambda{Arg: "finalAttrs", Body: set}}}
	text := nx.Print(body)
	if !strings.Contains(strings.Replace(text, "finalAttrs:", "", 1), "finalAttrs") {
		body.Args[0] = set // nothing refers to the final attributes
		text = nx.Print(body)
	}
	if !strings.Contains(text, "lib.") {
		args = args[1:]
	}
	g.add(dir+"/package.nix", nx.Print(nx.Lambda{Args: args, Body: body}))
	return nil
}

func metadata(u *model.Unit, main string) (nx.Attrs, error) {
	p, meta := u.Package, nx.Attrs{}
	if u.Description != "" {
		meta.Bindings = append(meta.Bindings, attr("description", nx.Str(u.Description)))
	}
	if p.Homepage != "" {
		meta.Bindings = append(meta.Bindings, attr("homepage", nx.Str(p.Homepage)))
	}
	if p.License != "" {
		if !known.Has(known.Licenses(), p.License) {
			return meta, model.Invalid("unknown license %q, use an attribute of lib.licenses such as mit", p.License)
		}
		meta.Bindings = append(meta.Bindings, attr("license", nx.Raw("lib.licenses."+nx.AttrName(p.License))))
	}
	meta.Bindings = append(meta.Bindings, attr("mainProgram", nx.Str(main)))
	if p.Builder == "binary" || p.Builder == "appimage" {
		meta.Bindings = append(meta.Bindings, attr("sourceProvenance", nx.Raw("[ lib.sourceTypes.binaryNativeCode ]")))
	}
	return meta, nil
}

// archives are the formats that stdenv and fetchzip unpack.
var archives = []string{".tar.gz", ".tgz", ".tar.xz", ".txz", ".tar.bz2", ".tar.zst", ".zip"}

func isArchive(name string) bool {
	return slices.ContainsFunc(archives, func(ext string) bool { return strings.HasSuffix(name, ext) })
}

// appimage wraps a program that is distributed as an AppImage.
func (g *generator) appimage(u *model.Unit) error {
	p := u.Package
	args := []string{"appimageTools", "lib"}
	src, err := g.source(p, Dir(u), func(names ...string) { args = append(args, names...) })
	if err != nil {
		return err
	}
	version := p.Version
	if version == "" {
		version = "0.1.0"
	}
	main := p.MainProgram
	if main == "" {
		main = u.Name
	}
	meta, err := metadata(u, main)
	if err != nil {
		return err
	}
	// There is no finalAttrs here, versions are plain variables.
	code := nx.Raw(strings.ReplaceAll(nx.Code(src), "finalAttrs.version", "version"))
	set := nx.Set(nx.Inherit("pname", "version", "src"))
	if inputs := append(slices.Clone(p.Inputs), p.NativeInputs...); len(inputs) > 0 {
		set.Bindings = append(set.Bindings, nx.Binding{Path: []string{"extraPkgs"}, Gap: true, Value: nx.Lambda{Arg: "pkgs", Body: g.packageList(inputs)}})
	}
	set.Bindings = append(set.Bindings,
		nx.Binding{Path: []string{"extraInstallCommands"}, Gap: true, Value: nx.Raw(`''
  if [ -d ${contents}/usr/share/icons ]; then
    mkdir -p $out/share
    cp -r ${contents}/usr/share/icons $out/share
  fi
  for entry in ${contents}/*.desktop; do
    install -Dm444 "$entry" -t $out/share/applications
    substituteInPlace "$out/share/applications/$(basename "$entry")" --replace-quiet "Exec=AppRun" "Exec=${pname}"
  done
''`)},
		nx.Binding{Path: []string{"meta"}, Gap: true, Value: meta})
	body := nx.Let{Bindings: []nx.Binding{
		attr("pname", nx.Str(main)), attr("version", nx.Str(version)), attr("src", code),
		attr("contents", nx.Call{Fn: "appimageTools.extract", Args: []nx.Expr{nx.Set(nx.Inherit("pname", "version", "src"))}}),
	}, Body: nx.Call{Fn: "appimageTools.wrapType2", Args: []nx.Expr{set}}}
	g.add(Dir(u)+"/package.nix", nx.Print(nx.Lambda{Args: args, Body: body}))
	return nil
}

func (g *generator) source(p *model.PackageSpec, dir string, need func(...string)) (nx.Expr, error) {
	s := p.Source
	rev := func() nx.Binding {
		r := s.Rev
		if r == "" {
			r = "v${version}"
		}
		if len(r) == 40 && strings.Trim(r, "0123456789abcdef") == "" {
			return attr("rev", nx.Str(r))
		}
		return attr("tag", versioned(r))
	}
	fetch := func(fn string, b ...nx.Binding) nx.Expr {
		need(fn)
		return nx.Call{Fn: fn, Args: []nx.Expr{nx.Set(append(b, attr("hash", hash(s.Hash)))...)}}
	}
	switch s.Type {
	case "github":
		return fetch("fetchFromGitHub", attr("owner", nx.Str(s.Owner)), attr("repo", nx.Str(s.Repo)), rev()), nil
	case "gitlab":
		return fetch("fetchFromGitLab", attr("owner", nx.Str(s.Owner)), attr("repo", nx.Str(s.Repo)), rev()), nil
	case "codeberg":
		return fetch("fetchFromCodeberg", attr("owner", nx.Str(s.Owner)), attr("repo", nx.Str(s.Repo)), rev()), nil
	case "git":
		return fetch("fetchgit", attr("url", nx.Str(s.URL)), rev()), nil
	case "url":
		fn := "fetchurl"
		if isArchive(s.URL) && p.Builder != "binary" { // unpacked by the builder, whatever is inside
			fn = "fetchzip"
		}
		return fetch(fn, attr("url", versioned(s.URL))), nil
	case "pypi":
		return fetch("fetchPypi", attr("pname", nx.Str(s.Repo)), nx.Binding{Inherit: []string{"version"}, From: "finalAttrs"}), nil
	case "crates":
		return fetch("fetchCrate", attr("crateName", nx.Str(s.Repo)), nx.Binding{Inherit: []string{"version"}, From: "finalAttrs"}), nil
	case "local":
		target := s.Path
		if target == "" || target == "." {
			return nx.Path(strings.TrimSuffix(strings.Repeat("../", strings.Count(dir, "/")+1), "/")), nil
		}
		rel, err := relative(dir, target)
		return nx.Path(rel), err
	}
	return nil, fmt.Errorf("unknown source type %q", s.Type)
}

func (g *generator) script(u *model.Unit) error {
	p := u.Package
	args := []string{"writeShellApplication"}
	set := nx.Set(attr("name", nx.Str(u.Name)))
	if inputs := append(slices.Clone(p.NativeInputs), p.Inputs...); len(inputs) > 0 {
		var l nx.List
		for _, n := range inputs {
			top, _, _ := strings.Cut(n, ".")
			if !slices.Contains(args, top) {
				args = append(args, top)
			}
			l = append(l, nx.Raw(n))
		}
		set.Bindings = append(set.Bindings, attr("runtimeInputs", l))
	}
	script := strings.TrimSpace(p.Script)
	if strings.HasPrefix(script, "#!") {
		_, script, _ = strings.Cut(script, "\n") // the builder adds its own
	}
	set.Bindings = append(set.Bindings, attr("text", nx.Str(strings.TrimSpace(script)+"\n")))
	if u.Description != "" {
		set.Bindings = append(set.Bindings, nx.Bind(nx.Str(u.Description), "meta", "description"))
	}
	g.add(Dir(u)+"/package.nix", nx.Print(nx.Lambda{Args: args, Body: nx.Call{Fn: "writeShellApplication", Args: []nx.Expr{set}}}))
	return nil
}
