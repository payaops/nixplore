package server

import (
	"archive/zip"
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"slices"
	"strings"
	"testing"

	"nixplore/internal/app"
	"nixplore/internal/model"
	"nixplore/internal/store"
)

// picture is a file that is no text.
var picture = []byte("\x89PNG\r\n\x1a\n\x00\xff\xfe<script>alert(1)</script>")

// send posts a file with the fields of its form.
func (b *browser) upload(path, name string, data []byte, pairs ...string) *page {
	b.t.Helper()
	var body bytes.Buffer
	w := multipart.NewWriter(&body)
	for i := 0; i+1 < len(pairs); i += 2 {
		w.WriteField(pairs[i], pairs[i+1])
	}
	if name != "" {
		part, err := w.CreateFormFile("file", name)
		if err != nil {
			b.t.Fatal(err)
		}
		part.Write(data)
	}
	w.Close()
	res, err := b.http.Post(b.site.url+path, w.FormDataContentType(), &body)
	if err != nil {
		b.t.Fatal(err)
	}
	defer res.Body.Close()
	out, err := io.ReadAll(res.Body)
	if err != nil {
		b.t.Fatal(err)
	}
	return &page{t: b.t, Path: res.Request.URL.RequestURI(), Status: res.StatusCode, Body: string(out), Header: res.Header}
}

func zipped(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var out bytes.Buffer
	w := zip.NewWriter(&out)
	for name, content := range files {
		f, err := w.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		io.WriteString(f, content)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

func TestUploadForms(t *testing.T) {
	s := start(t, false)
	s.call("create_flake", everything)
	b := s.browser().key()
	all := "/" + app.ActorFrom(s.ctx).User.Name + "/all"

	b.get(all+"/code?upload=1").is(200).has(`type="file"`, "multipart/form-data")
	b.upload(all+"/upload", "logo.png", picture, "path", "art/").is(200).has("logo.png", `src="`+all+`/code/art/logo.png?raw=1"`).hasNot("alert(1)")
	raw := b.get(all + "/code/art/logo.png?raw=1").is(200)
	if raw.Body != string(picture) || raw.Header.Get("Content-Type") != "image/png" || raw.Header.Get("X-Content-Type-Options") != "nosniff" {
		t.Errorf("got %q %v", raw.Body, raw.Header)
	}
	// A page that somebody uploads never runs here.
	b.upload(all+"/upload", "x.html", picture).is(200)
	if raw = b.get(all + "/code/x.html?raw=1"); !strings.HasPrefix(raw.Header.Get("Content-Disposition"), "attachment") || strings.Contains(raw.Header.Get("Content-Type"), "html") {
		t.Errorf("got %v", raw.Header)
	}
	b.upload(all+"/upload", "site.zip", zipped(t, map[string]string{"site/a.txt": "a", "site/b.bin": "\x00\x01"}), "path", "www", "unpack", "1").is(200).has("a.txt", "b.bin")
	b.upload(all+"/upload", "", nil).is(400).has("choose a file")

	// Into a unit: as a file, and as the value of an option.
	b.upload(all+"/upload", "wall.png", picture, "unit", "nixos/box", "option", "services.xserver.displayManager.background").is(200)
	u := s.unit("all", "nixos/box")
	if o := u.Option("services.xserver.displayManager.background"); o == nil || !strings.Contains(string(o.Value), "assets/wall.png") {
		t.Errorf("got %+v", o)
	}
	b.upload(all+"/upload", "app.bin", picture, "unit", "nixos/box", "path", "/etc/app.bin", "executable", "1").is(200)
	b.get(all+"/nixos/box").is(200).has("/etc/app.bin", "not text")
	u = s.unit("all", "nixos/box")
	f := u.Files[slices.IndexFunc(u.Files, func(f model.File) bool { return f.Path == "/etc/app.bin" })]
	if f.Blob == "" || !f.Executable {
		t.Errorf("got %+v", f)
	}
	// It moves without being sent again.
	b.part("POST", all+"/nixos/box", "do", "file", "path", "/etc/moved.bin", "old", "/etc/app.bin", "blob", f.Blob).is(200)
	if u = s.unit("all", "nixos/box"); !slices.ContainsFunc(u.Files, func(x model.File) bool { return x.Path == "/etc/moved.bin" && x.Blob == f.Blob }) {
		t.Errorf("got %+v", u.Files)
	}

	b.get(all + "/settings").is(200).has("Free space")
	b.post(all+"/do/free", "history", "1").is(200)
	if raw = b.get(all + "/code/art/logo.png?raw=1").is(200); raw.Body != string(picture) {
		t.Error("a file in use was deleted")
	}
	b.post(all+"/do/file-remove", "path", "www/").is(200)
	b.get(all + "/code/www/a.txt").is(404)

	// The contents of others stay with them.
	other, err := s.app.CreateUser(s.ctx, app.UserRequest{Name: "eve", Password: "correct horse battery", Role: store.Member})
	if err != nil {
		t.Fatal(err)
	}
	ctx := app.WithActor(s.ctx, app.Actor{User: other.User, Scope: store.AdminScope})
	k, err := s.app.CreateToken(ctx, app.TokenRequest{Name: "x", Scope: store.WriteScope})
	if err != nil {
		t.Fatal(err)
	}
	s.expect(200, "", "POST", "/api/v1/create_flake", k.Secret, `{"name":"mine"}`)
	s.expect(400, "", "POST", "/api/v1/edit_flake", k.Secret, fmt.Sprintf(`{"flake":"mine","changes":[{"do":"write_file","unit":"flake","path":"x","blob":%q}]}`, f.Blob))

	// Large files go through the API, but not to other operations.
	big := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{0, 1, 2}, 4<<20))
	body, _ := json.Marshal(map[string]string{"flake": "mine", "name": "big.bin", "file": big})
	s.expect(200, "big.bin", "POST", "/api/v1/upload_file", k.Secret, string(body))
	body, _ = json.Marshal(map[string]string{"flake": "mine", "readme": big})
	if code, _, _ := s.do("POST", "/api/v1/update_flake", k.Secret, string(body)); code < 400 || code >= 500 {
		t.Errorf("got %d", code)
	}
}

func TestStorageForms(t *testing.T) {
	s := start(t, true)
	s.app.Limits.StorageMiB = 1
	s.user("kim", "")
	b := s.browser()
	b.post("/login", "name", "kim", "password", "correct horse battery").is(200)
	b.post("/new", "name", "pc", "channel", "nixos-unstable").is(200)
	b.upload("/kim/pc/upload", "a.bin", bytes.Repeat([]byte{0, 1}, 1<<20)).is(http.StatusTooManyRequests).has("1 MiB")
	b.get("/settings").is(200).has("of 1 MiB")
	s.app.Limits.StorageMiB = 20
	b.upload("/kim/pc/upload", "a.bin", bytes.Repeat([]byte{0, 1}, 1<<20)).is(200)
	b.post("/kim/pc/do/free", "history", "1").is(200).has("Deleted the images of kim/pc and 1 earlier version")
}

func TestModuleForms(t *testing.T) {
	s := start(t, false)
	s.call("create_flake", `{"name":"tools","units":[{"kind":"module","name":"desk","description":"Everything for a desk","module":{"target":"nixos","enable_option":"my.desk.enable"},"options":[{"path":"programs.firefox.enable","value":true}]},{"kind":"package","name":"heyho","package":{"builder":"script","script":"echo hey"}}]}`)
	s.call("create_flake", `{"name":"pc","units":[{"kind":"nixos","name":"pc","detect_hardware":true},{"kind":"devshell","name":"default"}]}`)
	b := s.browser().key()
	me := app.ActorFrom(s.ctx).User.Name
	pc := "/" + me + "/pc/nixos/pc"
	b.part("GET", pc+"/modules").is(200).has("desk", "yours", "no release yet").hasNot(`name="from"`)
	j, err := s.app.CreateRelease(s.ctx, app.ReleaseRequest{Flake: "tools"})
	if err != nil {
		t.Fatal(err)
	}
	if v, err := s.app.GetJob(s.ctx, app.JobRequest{ID: j.ID, Wait: 60}); err != nil || v.Status != store.Succeeded {
		t.Fatalf("%v %+v", err, v)
	}
	s.share("tools", store.Public)
	from := me + "/tools#module/desk"
	b.part("GET", pc+"/modules", "q", "desk").is(200).has(`value="` + from + `"`)
	b.part("GET", pc+"/modules", "q", "nothing-like-it").is(200).has("No flake has a module")
	b.post(pc, "from", from).is(200).has("added import tools#desk", "my.desk.enable")
	b.get(pc).is(200).hasNot(`<option value="tools">`)
	b.part("GET", pc+"/packages", "q", "heyho").is(200).has("from " + me + "/tools").hasNot("Nothing found")
	b.post(pc, "from", me+"/tools#package/heyho").is(200).has("tools#heyho")

	// From the page of the module or package itself.
	b.get("/"+me+"/tools/module/desk").is(200).has("Use it in your flakes", me+"/pc nixos/pc").hasNot("pc devshell/default")
	b.post("/add", "what", "from", "name", me+"/tools#package/heyho", "to", me+"/pc devshell/default").is(200).has("tools#heyho")
	s.browser().get("/" + me + "/tools/module/desk").is(200).hasNot("Use it in your flakes")
}
