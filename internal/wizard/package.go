package wizard

import (
	"encoding/json"
	"strings"

	"nixplore/internal/forge"
	"nixplore/internal/model"
)

func init() {
	script := when("builder", "script")
	source := unless("builder", "script")
	python := when("builder", "python")
	register(&Wizard{
		ID: "package", Title: "Package", Icon: "package", Group: develop, Kind: model.Package,
		Summary: "Package a program that is not in nixpkgs, your own project or a script.",
		Steps: []Step{
			{ID: "source", Title: "Source", Fields: []Field{
				{ID: "url", Label: "Where does it come from?", Type: Text, Placeholder: "https://github.com/owner/project",
					Help: "A GitHub, GitLab or Codeberg project, a package on PyPI, crates.io or npm, or the address of a file. Leave it empty for a script or for code in this flake."},
				{ID: "builder", Label: "How is it built?", Type: Select, Default: "script", Presets: []Preset{{If: unless("url", ""), Value: "go"}}, Choices: []Choice{
					{Value: "go", Label: "Go", Help: "go.mod"},
					{Value: "rust", Label: "Rust", Help: "Cargo.toml and Cargo.lock"},
					{Value: "python", Label: "Python", Help: "pyproject.toml"},
					{Value: "node", Label: "Node.js", Help: "package-lock.json"},
					{Value: "cmake", Label: "CMake", Help: "CMakeLists.txt"},
					{Value: "meson", Label: "Meson", Help: "meson.build"},
					{Value: "stdenv", Label: "configure and make", Help: "Also for anything with special steps"},
					{Value: "binary", Label: "Prebuilt program", Help: "A binary, an archive with binaries or a .deb package for Linux", ShowIf: unless("url", "")},
					{Value: "appimage", Label: "AppImage", Help: "A desktop application in a single file", ShowIf: unless("url", "")},
					{Value: "script", Label: "Shell script", Help: "Written here, together with the programs it needs"},
				}},
				{ID: "folder", Label: "Folder with the code", Type: Text, Default: ".", Advanced: true, ShowIf: also(source, when("url", "")...),
					Help: "Inside this flake. A dot stands for the top folder."},
				{ID: "version", Label: "Version", Type: Text, Default: "0.1.0", ShowIf: source, Placeholder: "1.2.3"},
				{ID: "tag", Label: "Tag or commit", Type: Text, Advanced: true, ShowIf: also(source, unless("url", "")...), Placeholder: "v${version}",
					Help: "How the project marks this version. ${version} stands for the version above."},
			}},
			{ID: "about", Title: "About", Fields: []Field{
				{ID: "name", Label: "Name", Type: Text, Check: "flake", Help: "Taken from the address if you leave it empty."},
				{ID: "description", Label: "Short description", Type: Text, Placeholder: "Command-line hex viewer"},
				{ID: "homepage", Label: "Website", Type: Text, Check: "url", ShowIf: source},
				{ID: "license", Label: "License", Type: Text, List: "licenses", ShowIf: source, Placeholder: "mit"},
				{ID: "main_program", Label: "Name of the program", Type: Text, Advanced: true, ShowIf: source, Help: "What people type to start it, if it differs from the name of the package. In a prebuilt archive the program has this name."},
			}},
			{ID: "build", Title: "Build", Fields: []Field{
				{ID: "script", Label: "Script", Type: Long, Required: true, ShowIf: script, Placeholder: "echo \"Hello, ${1:-world}\"", Help: "Bash. It is checked with ShellCheck and stops at the first error."},
				{ID: "tools", Label: "Programs the script uses", Type: Packages, ShowIf: script, Help: "Such as curl or jq. The script finds them even when they are not installed."},
				{ID: "native_inputs", Label: "Build tools", Type: Packages, ShowIf: source, Advanced: true, Help: "Needed while building, such as pkg-config."},
				{ID: "inputs", Label: "Libraries", Type: Packages, ShowIf: source, Help: "Such as openssl or gtk4."},
				{ID: "python_deps", Label: "Python packages", Type: Lines, Check: "package", ShowIf: python, Help: "One per line, by their name in nixpkgs, such as requests."},
				{ID: "build_system", Label: "Build backend", Type: Lines, Check: "package", Default: []string{"setuptools"}, ShowIf: python, Help: "From build-system in pyproject.toml: setuptools, hatchling, poetry-core, flit-core, uv-build …"},
				{ID: "no_deps", Label: "The project has no dependencies, or includes them in a vendor folder", Type: Bool, Default: false, ShowIf: when("builder", "go"), Advanced: true},
				{ID: "tests", Label: "Run the tests of the project", Type: Bool, Default: true, ShowIf: when("builder", "go", "rust", "python", "stdenv", "cmake", "meson"), Advanced: true,
					Help: "Turn it off when the tests need a network or a display."},
				{ID: "install", Label: "Installation steps", Type: Long, ShowIf: when("builder", "stdenv", "binary", "node"), Advanced: true, Placeholder: "install -Dm755 tool -t $out/bin",
					Help: "Bash commands that copy the result to $out. Leave it empty for the usual steps."},
				{ID: "hash", Label: "Hash of the source", Type: Text, ShowIf: also(source, unless("url", "")...), Advanced: true, Help: "nixplore finds it out during the first build."},
				{ID: "deps_hash", Label: "Hash of the dependencies", Type: Text, ShowIf: when("builder", "go", "rust", "node"), Advanced: true, Help: "nixplore finds it out during the first build."},
			}},
		},
		build: buildPackage,
	})
}

// FromProject answers the questions of the package wizard with what a forge
// knows about a project.
func FromProject(p *forge.Project) Answers {
	k := p.Package
	a := Answers{"builder": k.Builder, "version": k.Version, "name": p.Name, "description": p.Description, "homepage": k.Homepage, "license": k.License,
		"main_program": k.MainProgram, "native_inputs": k.NativeInputs, "inputs": k.Inputs}
	switch k.Builder {
	case "go":
		a["no_deps"] = k.NoDeps
	case "python":
		a["python_deps"] = k.PythonDeps
		if len(k.BuildSystem) > 0 {
			a["build_system"] = k.BuildSystem
		}
	}
	if k.Source.Rev != "" && k.Source.Rev != "v${version}" {
		a["tag"] = k.Source.Rev
	}
	for id, v := range a {
		if l, ok := v.([]string); v == "" || ok && len(l) == 0 {
			delete(a, id)
		}
	}
	return a
}

func buildPackage(b *build) error {
	p := &model.PackageSpec{Builder: b.Str("builder"), Version: b.Str("version")}
	name, address := b.Str("name"), b.Str("url")
	switch {
	case p.Builder == "script":
		p.Version, p.Script, p.Inputs = "", b.Str("script"), b.List("tools")
		if name == "" {
			return FieldErrors{"name": "this is required"}
		}
	case address == "":
		p.Source = model.Source{Type: "local", Path: b.Str("folder")}
		if name == "" {
			name = b.f.Name
		}
	default:
		src, suggestion, err := forge.Parse(address)
		if err != nil {
			return FieldErrors{"url": err.Error()}
		}
		p.Source = src
		if tag := b.Str("tag"); tag != "" {
			p.Source.Rev = tag
		} else if v, pattern := forge.SplitTag(src.Rev); src.Rev != "" && v == p.Version {
			p.Source.Rev = pattern
		}
		if name == "" {
			name = suggestion
		}
	}
	if p.Builder != "script" {
		p.Homepage, p.License, p.MainProgram = b.Str("homepage"), b.Str("license"), b.Str("main_program")
		p.NativeInputs, p.Inputs = b.List("native_inputs"), b.List("inputs")
		p.Source.Hash, p.DepsHash = b.Str("hash"), b.Str("deps_hash")
		p.NoDeps = b.Bool("no_deps")
		p.PythonDeps, p.BuildSystem = b.List("python_deps"), b.List("build_system")
		if steps := b.Str("install"); steps != "" {
			if !strings.Contains(steps, "runHook") {
				steps = "runHook preInstall\n" + steps + "\nrunHook postInstall"
			}
			p.Phases = map[string]string{"installPhase": steps}
		}
		if t := b.Str("tests"); t != "" && !b.Bool("tests") {
			p.SkipTests = true
		}
		if strings.HasPrefix(p.Source.URL, "https://registry.npmjs.org/") { // already built
			p.Attributes = map[string]json.RawMessage{"dontNpmBuild": json.RawMessage("true")}
		}
	}
	u := b.add(model.Package, name)
	b.u = u
	u.Description, u.Package = b.Str("description"), p
	if p.Builder != "script" && p.Source.Type != "local" && p.Source.Hash == "" {
		b.res.Next = append(b.res.Next, "Build the package. nixplore fills in the missing hashes during the first build.")
	}
	b.res.Next = append(b.res.Next, "Use the package in your systems, homes and shells as `self#"+u.Name+"`.")
	return nil
}
