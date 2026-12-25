package runner

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"io"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"nixplore/internal/deploy"
)

// certificates is the file with the authorities that Nix trusts on a machine
// that uses Publish.
const certificates = "/root/nixplore-certificates.crt"

// Publish makes the machine reach the website at an address through its
// connection, and answers itself. A machine cannot reach the server that it
// belongs to in any other way, and h decides what it gets. The machine is only
// used for one job, so it may trust a certificate that is made up here.
func (m *Machine) Publish(ctx context.Context, address string, h http.Handler) error {
	u, err := url.Parse(address)
	if err != nil {
		return err
	}
	host, port := u.Hostname(), 80
	if u.Scheme == "https" {
		port = 443
	}
	if u.Port() != "" {
		if port, err = strconv.Atoi(u.Port()); err != nil {
			return err
		}
	}
	ip, err := netip.ParseAddr(host)
	if err == nil && !ip.IsLoopback() {
		return nil // there is no name that could lead somewhere else
	}
	dir, err := os.MkdirTemp("", "nxw")
	if err != nil {
		return err
	}
	l, err := net.Listen("unix", filepath.Join(dir, "s"))
	if err != nil {
		os.RemoveAll(dir)
		return err
	}
	web := &http.Server{Handler: h, ReadHeaderTimeout: 20 * time.Second, IdleTimeout: time.Minute, MaxHeaderBytes: 64 << 10, ErrorLog: slog.NewLogLogger(slog.Default().Handler(), slog.LevelDebug)}
	stop := m.stop
	m.stop = func() {
		web.Close()
		os.RemoveAll(dir)
		if stop != nil {
			stop()
		}
	}
	var trust string
	if u.Scheme == "https" {
		cert, text, err := certificate(host)
		if err != nil {
			return err
		}
		trust = text
		web.TLSConfig = &tls.Config{Certificates: []tls.Certificate{cert}}
		go web.ServeTLS(l, "", "")
	} else {
		go web.Serve(l)
	}

	if err := m.conn.Forward(ctx, port, filepath.Join(dir, "s")); err != nil {
		return fmt.Errorf("the build machine cannot be connected with this website: %w", err)
	}
	var script strings.Builder
	script.WriteString("set -e\n")
	if !ip.IsValid() && host != "localhost" {
		// The file can be a link into the Nix store.
		fmt.Fprintf(&script, "{ echo %s; cat /etc/hosts; } >/etc/hosts.new\nmv -f /etc/hosts.new /etc/hosts\n", deploy.Quote("127.0.0.1 "+host))
	}
	if trust != "" {
		fmt.Fprintf(&script, `for f in "${NIX_SSL_CERT_FILE:-}" /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-bundle.crt /etc/pki/tls/certs/ca-bundle.crt; do
  if [ -s "$f" ]; then break; fi
done
cat "$f" - >%s
`, certificates)
		m.env = append(m.env, "NIX_SSL_CERT_FILE="+certificates)
	}
	_, err = m.conn.Run(ctx, script.String(), io.Reader(strings.NewReader(trust)), nil)
	return err
}

// certificate makes a certificate for a website, for as long as a job can take.
func certificate(host string) (tls.Certificate, string, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return tls.Certificate{}, "", err
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 120))
	if err != nil {
		return tls.Certificate{}, "", err
	}
	t := &x509.Certificate{SerialNumber: serial, Subject: pkix.Name{CommonName: "nixplore build"}, NotBefore: time.Now().Add(-24 * time.Hour), NotAfter: time.Now().Add(30 * 24 * time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, BasicConstraintsValid: true, IsCA: true}
	if ip := net.ParseIP(host); ip != nil {
		t.IPAddresses = []net.IP{ip}
	} else {
		t.DNSNames = []string{host}
	}
	der, err := x509.CreateCertificate(rand.Reader, t, t, &key.PublicKey, key)
	if err != nil {
		return tls.Certificate{}, "", err
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})), nil
}
