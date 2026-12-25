package runner

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/x509"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"nixplore/internal/cloud"
)

// provider rents nothing. The first create calls fail.
type provider struct {
	fails   int
	created []cloud.Request
	servers []cloud.Server
	deleted []string
}

func (p *provider) About() cloud.About { return cloud.About{ID: cloud.Hetzner, Title: "Test"} }
func (p *provider) Sizes(_ context.Context, token string) ([]cloud.Size, error) {
	if token != "good" {
		return nil, cloud.ErrLogin
	}
	at := func(prices ...float64) (out []cloud.Offer) {
		for i, x := range prices {
			out = append(out, cloud.Offer{Location: string(rune('a' + i)), Hourly: x})
		}
		return out
	}
	return []cloud.Size{
		{ID: "tiny", Cores: 1, MemoryMiB: 2048, DiskGB: 20, System: "x86_64-linux", Offers: at(1)},
		{ID: "arm", Cores: 8, MemoryMiB: 16384, DiskGB: 200, System: "aarch64-linux", Offers: at(1)},
		{ID: "good", Cores: 4, MemoryMiB: 8192, DiskGB: 80, System: "x86_64-linux", Offers: at(5, 3)},
		{ID: "large", Cores: 8, MemoryMiB: 16384, DiskGB: 160, System: "x86_64-linux", Offers: at(4)},
	}, nil
}
func (p *provider) Create(_ context.Context, _ string, r cloud.Request) (cloud.Server, error) {
	p.created = append(p.created, r)
	if p.fails--; p.fails >= 0 {
		return cloud.Server{}, errors.New("sold out")
	}
	return cloud.Server{ID: "1", Name: r.Name}, nil
}
func (p *provider) Server(context.Context, string, string) (cloud.Server, error) {
	return cloud.Server{}, cloud.ErrNotFound
}
func (p *provider) Delete(_ context.Context, _, id string) error {
	p.deleted = append(p.deleted, id)
	return nil
}
func (p *provider) List(context.Context, string, string) ([]cloud.Server, error) {
	return p.servers, nil
}

func TestCloud(t *testing.T) {
	ctx := context.Background()
	log := func(l string) { t.Log(l) }
	p := &provider{fails: 1}
	c := &Cloud{Provider: p, Token: "good", Instance: "abc"}
	if _, err := c.Start(ctx, 7, log); err == nil || !strings.Contains(err.Error(), "disappeared") {
		t.Errorf("%v", err)
	}
	// The cheapest that is large enough, then the next one.
	if len(p.created) != 2 || p.created[0].Size != "good" || p.created[0].Location != "b" || p.created[1].Size != "large" || p.created[1].Name != "nixplore-build-abc-7" || p.created[1].Tag != "build-abc" {
		t.Errorf("%+v", p.created)
	}
	if !slices.Equal(p.deleted, []string{"1"}) {
		t.Errorf("the server stays when nobody can use it: %v", p.deleted)
	}
	// Nobody waits for a server after the job was cancelled, and it is deleted.
	p = &provider{}
	c.Provider = p
	limited, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
	defer cancel()
	begin := time.Now()
	if _, err := c.Start(limited, 8, log); err == nil || time.Since(begin) > 2*time.Second || len(p.deleted) != 1 {
		t.Errorf("%v %v after %s", err, p.deleted, time.Since(begin))
	}
	if _, err := (&Cloud{Provider: p, Token: "bad"}).Start(ctx, 1, log); err == nil || !strings.Contains(err.Error(), "tell the administrator") {
		t.Error(err)
	}
	if _, err := (&Cloud{Provider: p, Token: "good", Size: "nope"}).Start(ctx, 1, log); err == nil || !strings.Contains(err.Error(), "no server for builds") {
		t.Error(err)
	}
	if l, err := (&Cloud{Provider: p, Token: "good", Size: "arm"}).choose(ctx); err != nil || len(l) != 1 {
		t.Errorf("%v %v", l, err)
	}

	p.deleted, p.servers = nil, []cloud.Server{{ID: "1", Name: "nixplore-build-abc-7"}, {ID: "2", Name: "nixplore-build-abc-8"}, {ID: "3", Name: "something-else"}}
	if err := c.Sweep(ctx, func() []int64 { return []int64{8} }); err != nil || !slices.Equal(p.deleted, []string{"1"}) {
		t.Errorf("%v %v", p.deleted, err)
	}
}

// TestCertificate checks that the certificate is good for one website only.
func TestCertificate(t *testing.T) {
	for _, host := range []string{"nix.example.org", "127.0.0.1"} {
		cert, text, err := certificate(host)
		if err != nil {
			t.Fatal(err)
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM([]byte(text)) {
			t.Fatal("no certificate")
		}
		leaf, err := x509.ParseCertificate(cert.Certificate[0])
		if err != nil {
			t.Fatal(err)
		}
		if _, err := leaf.Verify(x509.VerifyOptions{DNSName: host, Roots: pool}); err != nil {
			t.Error(err)
		}
		if _, err := leaf.Verify(x509.VerifyOptions{DNSName: "github.com", Roots: pool}); err == nil {
			t.Error("it is good for other websites")
		}
	}
}

func TestTrust(t *testing.T) {
	file := filepath.Join(t.TempDir(), "known_hosts")
	os.WriteFile(file, []byte("192.0.2.1 ssh-ed25519 OLD\n192.0.2.10 ssh-ed25519 KEEP\n"), 0o600)
	if err := Trust(file, "192.0.2.1", "ssh-ed25519 NEW"); err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(file); string(data) != "192.0.2.10 ssh-ed25519 KEEP\n192.0.2.1 ssh-ed25519 NEW\n" {
		t.Errorf("%s", data)
	}
}

// TestUnpack gets archives that a flake may have tampered with.
func TestUnpack(t *testing.T) {
	archive := func(l ...tar.Header) *bytes.Buffer {
		var b bytes.Buffer
		w := tar.NewWriter(&b)
		for _, h := range l {
			h.Mode = 0o777
			if err := w.WriteHeader(&h); err != nil {
				t.Fatal(err)
			}
			w.Write(bytes.Repeat([]byte("x"), int(h.Size)))
		}
		w.Close()
		return &b
	}
	dir := filepath.Join(t.TempDir(), "r")
	if err := unpack(archive(tar.Header{Name: "./", Typeflag: tar.TypeDir}, tar.Header{Name: "./a/b", Typeflag: tar.TypeReg, Size: 5}), dir, 5); err != nil {
		t.Fatal(err)
	}
	if i, err := os.Stat(filepath.Join(dir, "a", "b")); err != nil || i.Size() != 5 || i.Mode().Perm() != 0o600 {
		t.Errorf("%v %v", i, err)
	}
	for _, h := range []tar.Header{
		{Name: "../evil", Typeflag: tar.TypeReg}, {Name: "/etc/evil", Typeflag: tar.TypeReg}, {Name: "link", Typeflag: tar.TypeSymlink, Linkname: "/etc/passwd"},
		{Name: "hard", Typeflag: tar.TypeLink, Linkname: "../../x"}, {Name: "dev", Typeflag: tar.TypeChar}, {Name: "a/b", Typeflag: tar.TypeReg},
	} {
		if err := unpack(archive(h), dir, 5); err == nil {
			t.Errorf("%s is accepted", h.Name)
		}
	}
	if err := unpack(archive(tar.Header{Name: "large", Typeflag: tar.TypeReg, Size: 6}), dir, 5); !errors.Is(err, ErrSize) {
		t.Error(err)
	}
}

// TestPack leaves links out: they could point to the files of the server.
func TestPack(t *testing.T) {
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, "sub"), 0o700)
	os.WriteFile(filepath.Join(dir, "sub", "a"), []byte("hello"), 0o600)
	os.Symlink("/etc/passwd", filepath.Join(dir, "link"))
	var b bytes.Buffer
	if err := pack(&b, dir); err != nil {
		t.Fatal(err)
	}
	z, err := gzip.NewReader(&b)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for r := tar.NewReader(z); ; {
		h, err := r.Next()
		if err != nil {
			break
		}
		names = append(names, h.Name)
	}
	if !slices.Equal(names, []string{"sub", "sub/a"}) && !slices.Equal(names, []string{"sub/", "sub/a"}) {
		t.Errorf("%q", names)
	}
}

// TestClosed runs without the firewall of the service, so no machine may start.
func TestClosed(t *testing.T) {
	var out, log bytes.Buffer
	err := Machines{Image: t.TempDir()}.Serve(context.Background(), strings.NewReader("ssh-ed25519 AAAA x\n"), &out, &log)
	if err == nil || !strings.Contains(err.Error(), "the firewall of this service does not work") {
		t.Errorf("%v", err)
	}
	if err := (Machines{}).Serve(context.Background(), strings.NewReader("hello\n"), &out, &log); err == nil || !strings.Contains(err.Error(), "does not start with a key") {
		t.Errorf("%v", err)
	}
}
