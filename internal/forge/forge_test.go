package forge

import (
	"testing"

	"nixplore/internal/model"
)

func TestParse(t *testing.T) {
	for in, want := range map[string]struct {
		s    model.Source
		name string
	}{
		"https://github.com/sharkdp/hexyl":                                    {model.Source{Type: "github", Owner: "sharkdp", Repo: "hexyl"}, "hexyl"},
		"github.com/sharkdp/hexyl.git":                                        {model.Source{Type: "github", Owner: "sharkdp", Repo: "hexyl"}, "hexyl"},
		"github:sharkdp/hexyl":                                                {model.Source{Type: "github", Owner: "sharkdp", Repo: "hexyl"}, "hexyl"},
		"https://github.com/sharkdp/hexyl/releases/tag/v0.16.0":               {model.Source{Type: "github", Owner: "sharkdp", Repo: "hexyl", Rev: "v0.16.0"}, "hexyl"},
		"https://github.com/a/B.js/archive/refs/tags/v1.tar.gz":               {model.Source{Type: "github", Owner: "a", Repo: "B.js", Rev: "v1"}, "b-js"},
		"https://github.com/a/b/releases/download/v1.2/b-1.2-linux.tgz":       {model.Source{Type: "url", URL: "https://github.com/a/b/releases/download/v1.2/b-1.2-linux.tgz"}, "b"},
		"https://gitlab.com/group/sub/tool/-/tags/1.0":                        {model.Source{Type: "gitlab", Owner: "group/sub", Repo: "tool", Rev: "1.0"}, "tool"},
		"https://codeberg.org/forgejo/forgejo/src/tag/v13.0.0":                {model.Source{Type: "codeberg", Owner: "forgejo", Repo: "forgejo", Rev: "v13.0.0"}, "forgejo"},
		"https://pypi.org/project/httpie/":                                    {model.Source{Type: "pypi", Repo: "httpie"}, "httpie"},
		"https://crates.io/crates/hexyl":                                      {model.Source{Type: "crates", Repo: "hexyl"}, "hexyl"},
		"https://www.npmjs.com/package/@scope/tool":                           {model.Source{Type: "url", URL: "https://registry.npmjs.org/@scope/tool/-/tool-${version}.tgz"}, "tool"},
		"https://example.org/download/Tool_2.1.0_amd64.AppImage":              {model.Source{Type: "url", URL: "https://example.org/download/Tool_2.1.0_amd64.AppImage"}, "tool"},
		"https://github.com/a/b/releases/download/v1/b-linux-x86_64.appimage": {model.Source{Type: "url", URL: "https://github.com/a/b/releases/download/v1/b-linux-x86_64.appimage"}, "b"},
		"https://github.com/a/b/releases/download/v1/x86-tool_linux64.zip":    {model.Source{Type: "url", URL: "https://github.com/a/b/releases/download/v1/x86-tool_linux64.zip"}, "x86-tool"},
		"https://git.sr.ht/~someone/tool":                                     {model.Source{Type: "git", URL: "https://git.sr.ht/~someone/tool"}, "tool"},
		"https://ftp.gnu.org/gnu/hello/hello-2.12.1.tar.gz":                   {model.Source{Type: "url", URL: "https://ftp.gnu.org/gnu/hello/hello-2.12.1.tar.gz"}, "hello"},
		"https://gitlab.com/group/tool/-/archive/v1.0/tool-v1.0.tar.gz":       {model.Source{Type: "gitlab", Owner: "group", Repo: "tool", Rev: "v1.0"}, "tool"},
		"https://gitlab.com/group/tool/-/releases/v2/downloads/tool.deb":      {model.Source{Type: "url", URL: "https://gitlab.com/group/tool/-/releases/v2/downloads/tool.deb"}, "tool"},
	} {
		s, name, err := Parse(in)
		if err != nil || s != want.s || name != want.name {
			t.Errorf("Parse(%s) = %+v, %q, %v", in, s, name, err)
		}
	}
	for _, in := range []string{"", "hello", "https://example.org/about", "file:///etc/passwd", "ssh://git@github.com/a/b", "https://github.com/a"} {
		if s, _, err := Parse(in); err == nil {
			t.Errorf("Parse(%q) = %+v, expected an error", in, s)
		}
	}
}

func TestSplitTag(t *testing.T) {
	for tag, want := range map[string][2]string{
		"v1.2.3": {"1.2.3", "v${version}"}, "16.1.3": {"16.1.3", "${version}"}, "release-2.0": {"2.0", "release-${version}"},
		"tool-v1.0-rc1": {"1.0-rc1", "tool-v${version}"}, "nightly": {"", "nightly"}, "3.0.0-beta.2": {"3.0.0-beta.2", "${version}"},
	} {
		if v, p := SplitTag(tag); v != want[0] || p != want[1] {
			t.Errorf("SplitTag(%s) = %q, %q", tag, v, p)
		}
	}
}
