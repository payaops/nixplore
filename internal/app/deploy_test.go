package app

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"slices"
	"strings"
	"testing"
	"time"

	"nixplore/internal/deploy"
	"nixplore/internal/model"
	"nixplore/internal/store"
)

func TestPlan(t *testing.T) {
	a, ctx := open(t, false)
	call[*FlakeView](t, a, ctx, "create_flake", `{"name":"all","units":[
		{"kind":"nixos","name":"box","detect_hardware":true,"options":[{"path":"boot.loader.systemd-boot.enable","value":true}]},
		{"kind":"nixos","name":"server","detect_hardware":true,"disk":{"devices":["/dev/sda"],"encrypt":true},"homes":["inner"]},
		{"kind":"nixos","name":"stick","images":["iso"]},
		{"kind":"home","name":"inner","username":"sam"},{"kind":"home","name":"sam","username":"sam"},
		{"kind":"darwin","name":"mac"},{"kind":"system-manager","name":"ubuntu"},{"kind":"devshell","name":"default","packages":["go"]},
		{"kind":"package","name":"tool","package":{"builder":"script","script":"echo hi"}},
		{"kind":"module","name":"base","module":{"target":"nixos","enable_option":"my.base.enable"}}]}`)
	plan := func(unit string) *Plan {
		t.Helper()
		return call[*Plan](t, a, ctx, "plan_deployment", `{"flake":"all","unit":"`+unit+`"}`)
	}
	ids := func(p *Plan) string {
		var out []string
		for _, w := range p.Ways {
			if w.Title == "" || w.When == "" || len(w.Steps) == 0 {
				t.Errorf("%s: incomplete way %+v", p.Unit, w)
			}
			for _, s := range w.Steps {
				if strings.Contains(s.Command, "%!") || strings.Contains(s.Text, "%!") {
					t.Errorf("%s: %+v", p.Unit, s)
				}
			}
			out = append(out, w.ID)
		}
		return strings.Join(out, " ")
	}
	find := func(p *Plan, id string) Way {
		for _, w := range p.Ways {
			if w.ID == id {
				return w
			}
		}
		t.Errorf("%s: no way %s", p.Unit, id)
		return Way{}
	}
	box := plan("nixos/box")
	if s := ids(box); !strings.Contains(s, "vm ssh command live-system erase cloud image") || !strings.Contains(strings.Join(box.Notes, " "), "no release yet") || !strings.Contains(strings.Join(box.Notes, " "), "hardware is not known") {
		t.Errorf("%s %q", s, box.Notes)
	}
	if find(box, "erase").Blocked == "" {
		t.Error("a machine without a disk layout cannot be installed over SSH")
	}
	if e := find(plan("nixos/server"), "erase"); e.Blocked != "" || !e.Erases {
		t.Errorf("%+v", e)
	}
	for unit, want := range map[string]string{
		"nixos/stick": "image vm", "home/inner": "system", "darwin/mac": "ssh command", "devshell/default": "open direnv command",
		"package/tool": "run this-machine ssh input command", "module/base": "import",
	} {
		if got := ids(plan(unit)); got != want {
			t.Errorf("%s: %s, want %s", unit, got, want)
		}
	}
	if c := find(plan("home/sam"), "command").Steps[0].Command; c != "nixplore link create all home/sam" {
		t.Errorf("private flake: %s", c)
	}
	if s := strings.Join(box.Notes, " "); !strings.Contains(s, "needs an access token") || !strings.Contains(s, "https://nix.example.org/settings#tokens") {
		t.Errorf("private flake: %s", s)
	}

	finish(t, a, ctx, call[*JobView](t, a, ctx, "create_release", `{"flake":"all"}`), store.Succeeded)
	call[*ShareResult](t, a, ctx, "share_flake", `{"flake":"all","visibility":"public"}`)
	p := plan("home/sam")
	if c := find(p, "command").Steps[0].Command; c != "curl -fsSL https://nix.example.org/"+p.Flake+"/install/home/sam | sh" || p.Release != "v1" {
		t.Errorf("public flake: %s %s", c, p.Release)
	}
	if s := strings.Join(p.Notes, " "); strings.Contains(s, "access token") {
		t.Errorf("public flake: %s", s)
	}
	if w := find(plan("nixos/box"), "upgrade"); len(w.Changes) != 1 || !strings.Contains(string(w.Changes[0].Value), "/archive/main.tar.gz#box") {
		t.Errorf("%+v", w)
	}
	call[*EditResult](t, a, ctx, "edit_flake", `{"flake":"all","changes":[{"do":"add_packages","unit":"nixos/box","names":["htop"]}]}`)
	if p := plan("nixos/box"); !strings.Contains(strings.Join(p.Notes, " "), "changed after v1") {
		t.Errorf("%q", p.Notes)
	}
	// Visitors see commands, but cannot deploy with this server.
	for _, w := range call[*Plan](t, a, context.Background(), "plan_deployment", `{"flake":"`+p.Flake+`","unit":"home/sam"}`).Ways {
		if w.Method != "" {
			t.Errorf("a visitor may %s", w.Method)
		}
	}
	fails(t, a, ctx, "plan_deployment", `{"flake":"all","unit":"nixos/nope"}`, NotFound, "nope")

	// Commands for an older release do not install the latest one.
	finish(t, a, ctx, call[*JobView](t, a, ctx, "create_release", `{"flake":"all"}`), store.Succeeded)
	old := func() string {
		return find(call[*Plan](t, a, ctx, "plan_deployment", `{"flake":"all","unit":"home/sam","release":"v1"}`), "command").Steps[0].Command
	}
	if c := old(); !strings.Contains(c, "/install/home/sam?release=v1' | sh") {
		t.Errorf("public flake: %s", c)
	}
	call[*ShareResult](t, a, ctx, "share_flake", `{"flake":"all","visibility":"private"}`)
	if c := old(); c != "nixplore link create all home/sam --release v1" {
		t.Errorf("private flake: %s", c)
	}
	call[*ShareResult](t, a, ctx, "share_flake", `{"flake":"all","visibility":"public"}`)

	f, err := a.Find(ctx, "all")
	if err != nil {
		t.Fatal(err)
	}
	s, err := a.InstallScript(ctx, f, "nixos/server", "")
	if err != nil || !strings.Contains(s, "flake='https://nix.example.org/"+p.Flake+"/archive/main.tar.gz'") || !strings.Contains(s, "unit='nixos/server'") || !strings.Contains(s, "report=''") {
		t.Errorf("%v %.900s", err, s)
	}
	if s, err := a.InstallScript(ctx, f, "nixos/server", "v1"); err != nil || !strings.Contains(s, "/archive/v1.tar.gz'") {
		t.Errorf("a fixed release: %v %.900s", err, s)
	}
	if _, err := a.InstallScript(ctx, f, "nixos/server", "v9"); Describe(err).Code != NotFound {
		t.Errorf("%v", err)
	}
	if _, err := a.InstallScript(ctx, f, "module/base", ""); err == nil {
		t.Error("a module cannot be installed")
	}
}

func TestLinks(t *testing.T) {
	a, ctx := open(t, false)
	call[*FlakeView](t, a, ctx, "create_flake", `{"name":"x","units":[{"kind":"nixos","name":"box","detect_hardware":true},{"kind":"module","name":"m","module":{"target":"nixos"}}]}`)
	fails(t, a, ctx, "create_install_link", `{"flake":"x","unit":"module/m"}`, Invalid, "modules")
	fails(t, a, ctx, "create_install_link", `{"flake":"x","unit":"box","hours":9999}`, Invalid, "hours")
	l := call[*LinkView](t, a, ctx, "create_install_link", `{"flake":"x","unit":"box"}`)
	code := l.URL[strings.LastIndex(l.URL, "/")+1:]
	if len(code) != 14 || l.Command != "curl -fsSL https://nix.example.org/i/"+code+" | sh" || !strings.Contains(l.Note, "no release") || l.State != "new" || time.Until(l.Expires) < 23*time.Hour {
		t.Errorf("%+v", l)
	}
	bg := context.Background()
	if _, err := a.Machine(bg, "aaaa-bbbb-cccc"); Describe(err).Code != NotFound {
		t.Errorf("%v", err)
	}
	m, err := a.Machine(bg, code)
	if err != nil {
		t.Fatal(err)
	}
	if s := m.Script(); !strings.Contains(s, "flake='"+l.URL+"/flake.tar.gz'") || !strings.Contains(s, "report='"+l.URL+"'") || !strings.Contains(s, "unit='nixos/box'") {
		t.Errorf("%.900s", s)
	}
	var buf bytes.Buffer
	if err := m.WriteArchive(bg, &buf); err != nil {
		t.Fatal(err)
	}
	z, err := gzip.NewReader(&buf)
	if err != nil {
		t.Fatal(err)
	}
	if data, _ := io.ReadAll(z); !strings.Contains(string(data), "x/flake.nix") || !strings.Contains(string(data), "Placeholder. The install script replaces this file") {
		t.Error("the archive is incomplete")
	}
	if err := m.Report(bg, "running", "Installing\x1b[31m Nix\n", "192.0.2.7"); err != nil {
		t.Fatal(err)
	}
	if m.Report(bg, "nope", "", "") == nil {
		t.Error("unknown states are refused")
	}
	if got := call[*LinkList](t, a, ctx, "list_install_links", `{"flake":"x"}`).Links; len(got) != 1 || got[0].State != "running" || got[0].Message != "Installing [31m Nix" || got[0].Machine != "192.0.2.7" {
		t.Errorf("%+v", got)
	}
	// The configuration of a virtual machine does not contain the word hardware.
	hardware := "{ modulesPath, ... }:\n{\n  imports = [ (modulesPath + \"/profiles/qemu-guest.nix\") ];\n  boot.initrd.availableKernelModules = [ \"virtio_pci\" ];\n}\n"
	for _, bad := range []string{"", "1", "{ hardware", `{ } ; hardware`, "{ }" + strings.Repeat("# hardware\n", 9999)} {
		if err := m.Hardware(bg, bad, "192.0.2.7"); err == nil {
			t.Errorf("%.40q was accepted", bad)
		}
	}
	if err := m.Hardware(bg, hardware, "192.0.2.7"); err != nil {
		t.Fatal(err)
	}
	if err := m.Hardware(bg, hardware, "192.0.2.7"); Describe(err).Code != Conflict {
		t.Errorf("a second report: %v", err)
	}
	v := call[*FlakeView](t, a, ctx, "get_flake", `{"flake":"x"}`)
	if v.Doc.Unit(model.NixOS, "box").HardwareConfig != hardware || v.Rev != 2 {
		t.Errorf("the hardware was not saved: %+v", v.Doc)
	}

	// The script tells which disks were used, unless they were changed since.
	call[*EditResult](t, a, ctx, "edit_flake", `{"flake":"x","changes":[{"do":"patch_unit","unit":"nixos/box","patch":{"disk":{"devices":["/dev/sda","/dev/sdb"],"mirror":true,"filesystem":"btrfs"}}}]}`)
	open := func() *Machine {
		m, err := a.Machine(bg, code)
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	for _, bad := range []string{"", "disk1", "disk1 sda", "main /dev/vda", "disk1 /dev/disk/by-id/x\"; evil", "disk1 /dev/x /dev/y"} {
		if err := open().Disks(bg, bad, "192.0.2.7"); err == nil {
			t.Errorf("%q was accepted", bad)
		}
	}
	m = open()
	if err := m.Disks(bg, "disk2 /dev/disk/by-id/virtio-b\n", "192.0.2.7"); err != nil {
		t.Fatal(err)
	}
	if d := call[*FlakeView](t, a, ctx, "get_flake", `{"flake":"x"}`).Doc.Unit(model.NixOS, "box").Disk; !slices.Equal(d.Devices, []string{"/dev/sda", "/dev/disk/by-id/virtio-b"}) || !d.Mirror {
		t.Errorf("the disks were not saved: %+v", d)
	}
	call[Done](t, a, ctx, "revoke_install_link", `{"flake":"x","id":1}`)
	if _, err := a.Machine(bg, code); err == nil {
		t.Error("a revoked link still works")
	}
	fails(t, a, ctx, "revoke_install_link", `{"flake":"x","id":1}`, NotFound, "no install link 1")
}

func TestDeployChecks(t *testing.T) {
	a, ctx := open(t, true)
	call[*FlakeView](t, a, ctx, "create_flake", `{"name":"x","units":[{"kind":"nixos","name":"box"},{"kind":"devshell","name":"dev"},{"kind":"module","name":"m","module":{"target":"nixos"}},{"kind":"home","name":"sam","username":"sam"}]}`)
	fails(t, a, ctx, "deploy", `{"flake":"x","unit":"nixos/nope","host":"h"}`, NotFound, "nope")
	fails(t, a, ctx, "deploy", `{"flake":"x","unit":"module/m","host":"h"}`, Invalid, "modules are not deployed")
	fails(t, a, ctx, "deploy", `{"flake":"x","unit":"devshell/dev"}`, Invalid, "nix develop")
	fails(t, a, ctx, "deploy", `{"flake":"x","unit":"box","host":"h","action":"nope"}`, Invalid, "switch, boot, test or dry-run")
	fails(t, a, ctx, "deploy", `{"flake":"x","unit":"box","method":"nope"}`, Invalid, "ssh, erase, this-machine or vm")
	fails(t, a, ctx, "deploy", `{"flake":"x","unit":"box","method":"ssh"}`, Invalid, "which machine")
	fails(t, a, ctx, "deploy", `{"flake":"x","unit":"box","method":"erase","host":"h"}`, Invalid, "no disk layout")
	fails(t, a, ctx, "deploy", `{"flake":"x","unit":"box","host":"nowhere.invalid"}`, Failed, "cannot be found")
	fails(t, a, ctx, "deploy", `{"flake":"x","unit":"box","host":"-oProxyCommand=id"}`, Failed, "not a valid address")
	fails(t, a, ctx, "deploy", `{"flake":"x","unit":"box","host":"h","release":"v1"}`, NotFound, "no releases yet")
	fails(t, a, ctx, "deploy", `{"flake":"x","unit":"home/sam","method":"vm"}`, Invalid, "only NixOS systems")
	fails(t, a, ctx, "inspect_machine", `{"host":"127.0.0.1","port":1}`, Failed, "refuses the connection")

	// People on a server use their own key and never touch the server itself.
	call[*UserResult](t, a, ctx, "create_user", `{"name":"alice","password":"correct horse","role":"builder"}`)
	u, err := a.Store.User(ctx, "alice")
	if err != nil {
		t.Fatal(err)
	}
	alice := WithActor(ctx, Actor{User: u, Scope: store.BuildScope})
	call[*FlakeView](t, a, alice, "create_flake", `{"name":"y","units":[{"kind":"nixos","name":"box"}]}`)
	fails(t, a, alice, "deploy", `{"flake":"y","unit":"box"}`, Forbidden, "runs on a server")
	fails(t, a, alice, "deploy", `{"flake":"y","unit":"box","method":"vm"}`, Forbidden, "your own computer")
	file, public, err := a.identity(u)
	if err != nil || !strings.HasPrefix(public, "ssh-ed25519 ") || !strings.HasSuffix(public, "nixplore alice") {
		t.Errorf("%s %s %v", file, public, err)
	}
	if _, again, _ := a.identity(u); again != public {
		t.Error("the key changes")
	}
}

func TestFits(t *testing.T) {
	doc := &model.Flake{Units: []*model.Unit{}}
	linux := deploy.Facts{Kernel: "Linux", Machine: "x86_64", User: "sam", Sudo: deploy.Free, Systemd: true, Name: "Debian"}
	nixos := linux
	nixos.NixOS, nixos.Name = true, "NixOS"
	live := nixos
	live.Installer = true
	mac := deploy.Facts{Kernel: "Darwin", Machine: "arm64", User: "sam", Name: "macOS"}
	for _, c := range []struct {
		kind  model.Kind
		facts deploy.Facts
		want  string
	}{
		{model.NixOS, nixos, ""}, {model.NixOS, linux, "not NixOS"}, {model.NixOS, live, "live system"}, {model.NixOS, mac, "made for x86_64-linux"},
		{model.SystemManager, linux, ""}, {model.SystemManager, nixos, "runs NixOS"},
		{model.Home, linux, ""}, {model.Darwin, mac, ""}, {model.Darwin, linux, "made for aarch64-darwin"},
		{model.Package, mac, ""}, {model.Package, linux, ""},
	} {
		u := &model.Unit{Kind: c.kind, Name: "sam", Username: "sam"}
		err := fits(&c.facts, doc, u, "host")
		if (err == nil) != (c.want == "") || err != nil && !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s on %s: %v", c.kind, c.facts.Name, err)
		}
	}
	u := &model.Unit{Kind: model.NixOS, Name: "x", Disk: &model.Disk{Devices: []string{"/dev/disk/by-id/a", "/dev/sdb"}, Mirror: true}}
	f := &deploy.Facts{Disks: []deploy.Disk{{Path: "/dev/vda", Links: []string{"/dev/disk/by-id/z", "/dev/disk/by-id/a"}}, {Path: "/dev/vdb"}, {Path: "/dev/vdc", Links: []string{"/dev/disk/by-id/c"}}}}
	if _, err := chooseDisks(u, f, nil); err == nil || !strings.Contains(err.Error(), "no disk /dev/sdb") {
		t.Errorf("%v", err)
	}
	if got, err := chooseDisks(u, f, map[string]string{"disk2": "/dev/vdb"}); err != nil || got["disk1"] != "/dev/disk/by-id/a" || got["disk2"] != "/dev/vdb" {
		t.Errorf("%v %v", got, err)
	}
	// Permanent names are used where there are some.
	if got, err := chooseDisks(u, f, map[string]string{"disk1": "/dev/vda", "disk2": "/dev/vdc"}); err != nil || got["disk1"] != "/dev/disk/by-id/a" || got["disk2"] != "/dev/disk/by-id/c" {
		t.Errorf("%v %v", got, err)
	}
	if _, err := chooseDisks(u, f, map[string]string{"main": "/dev/vdb"}); err == nil {
		t.Error("an unknown disk was accepted")
	}
	for _, second := range []string{"/dev/vda", "/dev/disk/by-id/z"} {
		if _, err := chooseDisks(u, f, map[string]string{"disk2": second}); err == nil {
			t.Error("the same disk was accepted twice")
		}
	}
}

func TestPorts(t *testing.T) {
	forwarded, direct := &deploy.Facts{SSHPort: 22}, &deploy.Facts{SSHPort: 2222}
	if p := portFor(2222, forwarded, 22); p != 2222 {
		t.Errorf("a forwarded port stays the same, got %d", p)
	}
	if p := portFor(2222, direct, 22); p != 22 {
		t.Errorf("the installer listens on port 22, got %d", p)
	}
	u := &model.Unit{Options: []model.Option{{Path: "services.openssh.ports", Value: json.RawMessage("[2200]")}}}
	if p := sshPort(u); p != 2200 {
		t.Errorf("the port of the configuration is 2200, got %d", p)
	}
	host, port := (Login{Host: "root@192.0.2.1", Port: 2222}).address(context.Background())
	if host != "192.0.2.1" || port != 2222 {
		t.Errorf("address: %s %d", host, port)
	}
}

func TestPatience(t *testing.T) {
	start := time.Now()
	p := patience{limit: 15 * time.Minute}
	for _, x := range []struct {
		line   string
		minute int
		want   string // part of the error
	}{
		{"### Switching system into kexec ###", 0, ""},
		{"machine will boot into nixos in 6s...", 1, ""},
		{"Connection to 192.0.2.7 closed by remote host.", 2, ""},
		{"ssh: connect to host 192.0.2.7 port 22: Connection timed out", 10, ""},
		{"", 40, ""},
		{"### Formatting hard drive with disko ###", 41, ""}, // it came back
		{"kex_exchange_identification: Connection closed by remote host", 42, ""},
		{"ssh: connect to host 192.0.2.7 port 22: Connection refused", 56, ""},
		{"ssh: connect to host 192.0.2.7 port 22: Connection refused", 58, "formatted already"},
	} {
		err := p.over(x.line, start.Add(time.Duration(x.minute)*time.Minute))
		if x.want == "" && err != nil || x.want != "" && (err == nil || !strings.Contains(err.Error(), x.want)) {
			t.Errorf("%d %q: %v", x.minute, x.line, err)
		}
	}
	p = patience{limit: time.Minute}
	p.over("ssh: connect to host box port 22: Connection refused", start)
	if err := p.over("ssh: connect to host box port 22: Connection refused", start.Add(2*time.Minute)); err == nil || !strings.Contains(err.Error(), "Nothing was deleted") {
		t.Error(err)
	}
}
