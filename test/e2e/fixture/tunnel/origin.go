package tunnel

import (
	"bytes"
	"compress/zlib"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha1"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"fmt"
	"math/big"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"testing"
	"time"
)

// The names of the e2e tunnel repo (Plan W ruling W4). Origin and Pebble
// resolve to an address of this host that is not loopback, which the repo's
// allow_private lets through; loopback resolves to 127.0.0.1, which no
// setting lets through (tunnel spec §7.2), and keeps the address rules under
// test.
const (
	OriginName   = "origin.tunnel.test"
	PebbleName   = "pebble.tunnel.test"
	LoopbackName = "loopback.tunnel.test"
)

// OriginLine is what the origin answers GET / with, and GitLine what the
// README of its git repository holds: a row that prints either reached the
// origin, and only a tunnel leads there.
const (
	OriginLine = "KM-TUNNEL-ORIGIN-OK"
	GitLine    = "KM-TUNNEL-GIT-OK"
)

// Zone is the resolver's table for an origin on host.
func Zone(host netip.Addr) map[string][]netip.Addr {
	return map[string][]netip.Addr{
		OriginName:   {host},
		PebbleName:   {host},
		LoopbackName: {netip.MustParseAddr("127.0.0.1")},
	}
}

// HostAddress is the address the fixtures of this host are reached at, by
// KissMirror and by a container: on Linux the host's address on the Docker
// bridge, elsewhere the first IPv4 address of the host that is neither
// loopback nor link-local (Docker Desktop publishes ports on every one).
func HostAddress() (netip.Addr, error) {
	if runtime.GOOS == "linux" {
		// A docker0 that is down (Docker stopped, or a rootless daemon
		// with no bridge of its own) reaches no container.
		if ifc, err := net.InterfaceByName("docker0"); err == nil && ifc.Flags&net.FlagUp != 0 {
			if a, ok := firstIPv4(ifc); ok {
				return a, nil
			}
		}
	}
	ifcs, err := net.Interfaces()
	if err != nil {
		return netip.Addr{}, err
	}
	for _, ifc := range ifcs {
		if ifc.Flags&net.FlagUp == 0 || ifc.Flags&net.FlagLoopback != 0 {
			continue
		}
		if a, ok := firstIPv4(&ifc); ok {
			return a, nil
		}
	}
	return netip.Addr{}, fmt.Errorf("this host has no IPv4 address other than loopback and link-local")
}

func firstIPv4(ifc *net.Interface) (netip.Addr, bool) {
	addrs, err := ifc.Addrs()
	if err != nil {
		return netip.Addr{}, false
	}
	for _, a := range addrs {
		n, ok := a.(*net.IPNet)
		if !ok {
			continue
		}
		ip, ok := netip.AddrFromSlice(n.IP)
		if ip = ip.Unmap(); ok && ip.Is4() && !ip.IsLoopback() && !ip.IsLinkLocalUnicast() {
			return ip, true
		}
	}
	return netip.Addr{}, false
}

// CA is a test certificate authority: the origin's, or the TLS tunnel
// listener's. A row trusts it through its setup, never through the snippet
// it runs (spec §2: what is documented is what is tested).
type CA struct {
	cert *x509.Certificate
	key  *ecdsa.PrivateKey
	// PEM is the CA's certificate, as a client's CA bundle holds it.
	PEM string
}

// NewCA makes a CA valid for the length of a test run.
func NewCA(t testing.TB, name string) *CA {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: name},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(24 * time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return &CA{cert: cert, key: key, PEM: string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))}
}

// Pool is a pool holding the CA alone.
func (ca *CA) Pool() *x509.CertPool {
	p := x509.NewCertPool()
	p.AddCert(ca.cert)
	return p
}

// Issue makes a server certificate for names, each a DNS name or an IP
// address, and returns it and its key in PEM.
func (ca *CA) Issue(t testing.TB, names ...string) (certPEM, keyPEM []byte) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 62))
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: names[0]},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	for _, n := range names {
		if ip := net.ParseIP(n); ip != nil {
			tmpl.IPAddresses = append(tmpl.IPAddresses, ip)
		} else {
			tmpl.DNSNames = append(tmpl.DNSNames, n)
		}
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, ca.cert, &key.PublicKey, ca.key)
	if err != nil {
		t.Fatal(err)
	}
	kder, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: kder})
}

// IssueFiles is Issue written to files in dir, as tls.cert and tls.key name
// them.
func (ca *CA) IssueFiles(t testing.TB, dir string, names ...string) (certFile, keyFile string) {
	t.Helper()
	c, k := ca.Issue(t, names...)
	certFile, keyFile = filepath.Join(dir, "tls.crt"), filepath.Join(dir, "tls.key")
	if err := os.WriteFile(certFile, c, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyFile, k, 0o600); err != nil {
		t.Fatal(err)
	}
	return certFile, keyFile
}

// Origin is the HTTPS server the tunnels lead to (tunnel spec §10): GET /
// answers OriginLine, and /repo.git/ is a git repository served as static
// files, which is what git's dumb HTTP protocol reads (Plan W ruling W2).
type Origin struct {
	addr   string
	port   int
	commit string
}

// Addr is where the origin listens, IP and port.
func (o *Origin) Addr() string { return o.addr }

// HostPort is the origin as a tunnel repo lists it and a client names it:
// OriginName and the port it took.
func (o *Origin) HostPort() string { return net.JoinHostPort(OriginName, strconv.Itoa(o.port)) }

// Commit is the commit refs/heads/main of the git repository points at.
func (o *Origin) Commit() string { return o.commit }

// StartOrigin runs the origin on ip, on a port of its own, with a certificate
// for OriginName issued by ca. The port is not fixed: the tunnel repo lists
// the one it took, so a second suite on the machine never collides with it.
func StartOrigin(t testing.TB, ip netip.Addr, ca *CA) *Origin {
	t.Helper()
	certPEM, keyPEM := ca.Issue(t, OriginName)
	pair, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", net.JoinHostPort(ip.String(), "0"))
	if err != nil {
		t.Fatal(err)
	}
	files, commit := gitRepository()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprintln(w, OriginLine)
	})
	mux.HandleFunc("GET /repo.git/{path...}", func(w http.ResponseWriter, r *http.Request) {
		body, ok := files[r.PathValue("path")]
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Write(body)
	})
	srv := &http.Server{Handler: mux, TLSConfig: &tls.Config{Certificates: []tls.Certificate{pair}}, ReadHeaderTimeout: 10 * time.Second}
	go srv.ServeTLS(ln, "", "")
	t.Cleanup(func() { srv.Close() })
	return &Origin{addr: ln.Addr().String(), port: ln.Addr().(*net.TCPAddr).Port, commit: commit}
}

// gitRepository is a one-commit repository as a bare repository's files: a
// README holding GitLine, its tree, the commit, each a loose object, and the
// refs a dumb client reads first. The objects are built here rather than by
// a git binary, so that the suite needs none on the host.
func gitRepository() (files map[string][]byte, commit string) {
	files = map[string][]byte{}
	put := func(kind string, body []byte) []byte {
		full := append([]byte(fmt.Sprintf("%s %d\x00", kind, len(body))), body...)
		sum := sha1.Sum(full)
		id := hex.EncodeToString(sum[:])
		var z bytes.Buffer
		zw := zlib.NewWriter(&z)
		zw.Write(full)
		zw.Close()
		files["objects/"+id[:2]+"/"+id[2:]] = z.Bytes()
		return sum[:]
	}
	blob := put("blob", []byte(GitLine+"\n"))
	tree := put("tree", append([]byte("100644 README\x00"), blob...))
	who := "KissMirror e2e <e2e@kissmirror.test> 1765065600 +0000"
	c := put("commit", []byte(fmt.Sprintf("tree %x\nauthor %s\ncommitter %s\n\nThe tunnel rows' fixture repository.\n", tree, who, who)))
	commit = hex.EncodeToString(c)
	files["HEAD"] = []byte("ref: refs/heads/main\n")
	files["info/refs"] = []byte(commit + "\trefs/heads/main\n")
	files["objects/info/packs"] = []byte{}
	return files, commit
}
