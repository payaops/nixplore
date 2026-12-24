// Package forge understands where source code comes from: it reads the
// addresses of code forges, registries and downloads, and asks them how a
// project is built.
package forge

import (
	"net/url"
	"path"
	"regexp"
	"slices"
	"strings"

	"nixplore/internal/model"
)

// Parse turns an address into a source and suggests a package name. It does
// not use the network.
func Parse(address string) (model.Source, string, error) {
	address = strings.TrimSpace(address)
	if m := regexp.MustCompile(`^(github|gitlab|codeberg):([^/]+)/([^/?#]+)$`).FindStringSubmatch(address); m != nil {
		return model.Source{Type: m[1], Owner: m[2], Repo: m[3]}, name(m[3]), nil
	}
	if address != "" && !strings.Contains(address, "://") {
		address = "https://" + address
	}
	u, err := url.Parse(address)
	if err != nil || u.Host == "" || !strings.Contains(u.Host, ".") || (u.Scheme != "https" && u.Scheme != "http") {
		return model.Source{}, "", model.Invalid("%q is not an address such as https://github.com/owner/project", address)
	}
	host := strings.TrimPrefix(strings.ToLower(u.Hostname()), "www.")
	parts := strings.FieldsFunc(u.Path, func(r rune) bool { return r == '/' })
	part := func(i int) string {
		if i < len(parts) {
			return parts[i]
		}
		return ""
	}
	switch host {
	case "github.com", "codeberg.org":
		if len(parts) < 2 {
			return model.Source{}, "", model.Invalid("%s does not name a repository", address)
		}
		if isDownload(u.Path) && !slices.Contains([]string{"archive", "tarball"}, part(2)) {
			break // a file attached to a release
		}
		s := model.Source{Type: map[string]string{"github.com": "github", "codeberg.org": "codeberg"}[host], Owner: parts[0], Repo: strings.TrimSuffix(parts[1], ".git")}
		rest := strings.Join(parts[min(2, len(parts)):], "/")
		for _, prefix := range []string{"releases/tag/", "tree/", "commit/", "src/tag/", "src/commit/", "src/branch/", "archive/refs/tags/", "archive/"} {
			if ref, ok := strings.CutPrefix(rest, prefix); ok {
				s.Rev = trimArchive(ref)
				break
			}
		}
		return s, name(s.Repo), nil
	case "gitlab.com":
		project, rest, _ := strings.Cut(strings.Trim(u.Path, "/"), "/-/")
		owner, repo := path.Split(strings.TrimSuffix(project, ".git"))
		if owner == "" || isDownload(u.Path) && !strings.HasPrefix(rest, "archive/") {
			break
		}
		s := model.Source{Type: "gitlab", Owner: strings.Trim(owner, "/"), Repo: repo}
		for _, prefix := range []string{"releases/", "tags/", "tree/", "commit/", "archive/"} {
			if ref, ok := strings.CutPrefix(rest, prefix); ok {
				s.Rev, _, _ = strings.Cut(ref, "/")
			}
		}
		return s, name(repo), nil
	case "pypi.org":
		if part(0) == "project" && part(1) != "" {
			return model.Source{Type: "pypi", Repo: parts[1]}, name(parts[1]), nil
		}
	case "crates.io":
		if part(0) == "crates" && part(1) != "" {
			return model.Source{Type: "crates", Repo: parts[1]}, name(parts[1]), nil
		}
	case "npmjs.com":
		if project, ok := strings.CutPrefix(strings.Trim(u.Path, "/"), "package/"); ok {
			project, _, _ = strings.Cut(project, "/v/")
			base := path.Base(project)
			return model.Source{Type: "url", URL: "https://registry.npmjs.org/" + project + "/-/" + base + "-${version}.tgz"}, name(base), nil
		}
	}
	if isDownload(u.Path) {
		file := path.Base(u.Path)
		n := fileSuffix.ReplaceAllString(trimArchive(file), "")
		return model.Source{Type: "url", URL: address}, name(n), nil
	}
	if strings.HasSuffix(u.Path, ".git") || strings.HasPrefix(host, "git.") {
		return model.Source{Type: "git", URL: address}, name(strings.TrimSuffix(path.Base(u.Path), ".git")), nil
	}
	return model.Source{}, "", model.Invalid("%s is neither a repository nor a download. Use the address of a GitHub, GitLab or Codeberg project, a PyPI, crates.io or npm package, or of a file", address)
}

var archives = []string{".tar.gz", ".tgz", ".tar.xz", ".txz", ".tar.bz2", ".tar.zst", ".zip"}

func trimArchive(file string) string {
	for _, ext := range archives {
		if rest, ok := strings.CutSuffix(file, ext); ok {
			return rest
		}
	}
	return file
}

// Archive reports whether an address ends like an archive.
func Archive(address string) bool { return trimArchive(address) != address }

var fileExt = regexp.MustCompile(`(?i)\.(appimage|deb|rpm|exe|jar|gem|whl|bin|run|sh|py|gz|xz|zst|bz2)$|/(download|releases/download)/`)

// fileSuffix is what follows the name of a program in the name of a download:
// its version, the platform or an extension.
var fileSuffix = regexp.MustCompile(`(?i)([-_.](v?[0-9]|(linux(32|64)?|x86([-_]64)?|x64|amd64|aarch64|arm64|i686|musl|static|unknown)([-_.]|$)).*|\.[a-z0-9]+)$`)

func isDownload(p string) bool { return Archive(p) || fileExt.MatchString(p) }

// name turns a project name into a package name.
func name(s string) string {
	s = strings.ToLower(s)
	s = regexp.MustCompile(`[^a-z0-9_-]+`).ReplaceAllString(s, "-")
	return strings.Trim(s, "-_")
}

// SplitTag separates a tag into the version and the pattern around it, such
// as "release-1.2" into "1.2" and "release-${version}".
func SplitTag(tag string) (version, pattern string) {
	m := regexp.MustCompile(`[0-9]+(\.[0-9]+)*([.+~-]?(alpha|beta|rc|pre|dev|post|p)?[.-]?[0-9]+)*$`).FindStringIndex(tag)
	if m == nil {
		return "", tag
	}
	return tag[m[0]:], tag[:m[0]] + "${version}"
}
