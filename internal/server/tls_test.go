package server

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/metrics"
)

// selfSignedCert writes a certificate and its key for the loopback address
// and returns the two paths and the certificate in PEM, which the test's
// client trusts. Nothing outside the test ever sees it.
func selfSignedCert(t *testing.T) (certFile, keyFile string, certPEM []byte) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "kissmirror-test"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		IsCA:                  true,
		IPAddresses:           []net.IP{net.ParseIP("127.0.0.1"), net.IPv6loopback},
		DNSNames:              []string{"localhost"},
	}
	der, err := x509.CreateCertificate(rand.Reader, &tmpl, &tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	certFile, keyFile = filepath.Join(dir, "cert.pem"), filepath.Join(dir, "key.pem")
	certPEM = pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	if err := os.WriteFile(certFile, certPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER})
	if err := os.WriteFile(keyFile, keyPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	return certFile, keyFile, certPEM
}

// newClient trusts the test's own certificate and nothing else; a nil
// certificate means plain HTTP.
func newClient(t *testing.T, certPEM []byte) *http.Client {
	t.Helper()
	tr := &http.Transport{}
	if certPEM != nil {
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(certPEM) {
			t.Fatal("the test certificate is not a certificate")
		}
		tr.TLSClientConfig = &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}
	}
	t.Cleanup(tr.CloseIdleConnections)
	return &http.Client{Transport: tr}
}

// The public listener is HTTP, or HTTPS when tls is set (spec §11.1).
func TestHTTPListener(t *testing.T) {
	g := newRig(t)
	if !strings.HasPrefix(g.srv.URL(), "http://") {
		t.Fatalf("URL %q", g.srv.URL())
	}
	if resp, body := g.get("/"); resp.StatusCode != http.StatusOK || !strings.HasPrefix(body, "KissMirror ") {
		t.Fatalf("status %d, body %q", resp.StatusCode, body)
	}
}

func TestHTTPSListener(t *testing.T) {
	g := newRig(t, func(o *rigOptions) { o.TLS = true })
	if !strings.HasPrefix(g.srv.URL(), "https://") {
		t.Fatalf("URL %q", g.srv.URL())
	}
	g.serveFile("/a.txt", "over tls")
	resp, body := g.get("/tools/a.txt")
	if resp.StatusCode != http.StatusOK || body != "over tls" {
		t.Fatalf("status %d, body %q", resp.StatusCode, body)
	}
	if resp.TLS == nil {
		t.Error("the answer did not come over TLS")
	}
	// A client that does not trust the certificate is refused, which is the
	// only evidence that the listener really negotiates TLS.
	plain := newClient(t, nil)
	if _, err := plain.Get(g.srv.URL() + "/"); err == nil {
		t.Error("an untrusted client must not be served")
	}
}

// A certificate that cannot be read must stop the process at start, not at
// the first request.
func TestBadCertificateFailsAtStart(t *testing.T) {
	dir := t.TempDir()
	bad := filepath.Join(dir, "nope.pem")
	_, err := New(Options{
		Config:   &config.Config{Listen: "127.0.0.1:0", TLS: config.TLS{Cert: bad, Key: bad}},
		Registry: metrics.NewRegistry(),
	})
	if err == nil || !strings.Contains(err.Error(), "server: tls") {
		t.Fatalf("err %v", err)
	}
}
