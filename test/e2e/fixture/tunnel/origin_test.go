package tunnel_test

import (
	"bytes"
	"compress/zlib"
	"context"
	"crypto/sha1"
	"crypto/tls"
	"encoding/hex"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"testing"

	"github.com/zone33hq/kissmirror/test/e2e/fixture/tunnel"
)

// get fetches a path of the origin as a tunnel delivers a client to it: by
// its name, at the address the fixture resolver gives, trusting only the
// test CA.
func get(t *testing.T, o *tunnel.Origin, ca *tunnel.CA, path string) (int, []byte) {
	t.Helper()
	c := &http.Client{Transport: &http.Transport{
		TLSClientConfig: &tls.Config{RootCAs: ca.Pool()},
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, network, o.Addr())
		},
	}}
	resp, err := c.Get("https://" + o.HostPort() + path)
	if err != nil {
		t.Fatalf("GET %s: %v", path, err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, b
}

func TestOriginServesItsLineOverTLS(t *testing.T) {
	ca := tunnel.NewCA(t, "origin test CA")
	o := tunnel.StartOrigin(t, netip.MustParseAddr("127.0.0.1"), ca)
	if !strings.HasPrefix(o.HostPort(), tunnel.OriginName+":") {
		t.Fatalf("HostPort %q does not name %s", o.HostPort(), tunnel.OriginName)
	}
	code, body := get(t, o, ca, "/")
	if code != http.StatusOK || strings.TrimSpace(string(body)) != tunnel.OriginLine {
		t.Errorf("GET / answered %d %q, want 200 %q", code, body, tunnel.OriginLine)
	}
	if code, _ := get(t, o, ca, "/nothing"); code != http.StatusNotFound {
		t.Errorf("GET /nothing answered %d, want 404", code)
	}
}

// The git rows clone over git's dumb HTTP protocol (Plan W ruling W2): the
// refs name a commit whose loose objects are all served, each stored under
// the SHA-1 of its own content, down to the README blob.
func TestOriginServesADumbGitRepository(t *testing.T) {
	ca := tunnel.NewCA(t, "origin test CA")
	o := tunnel.StartOrigin(t, netip.MustParseAddr("127.0.0.1"), ca)
	code, head := get(t, o, ca, "/repo.git/HEAD")
	if code != http.StatusOK || string(head) != "ref: refs/heads/main\n" {
		t.Fatalf("HEAD answered %d %q", code, head)
	}
	code, refs := get(t, o, ca, "/repo.git/info/refs")
	commit, ref, ok := strings.Cut(strings.TrimSpace(string(refs)), "\t")
	if code != http.StatusOK || !ok || ref != "refs/heads/main" || commit != o.Commit() {
		t.Fatalf("info/refs answered %d %q, want the commit %s", code, refs, o.Commit())
	}
	object := func(id string) (kind string, body []byte) {
		t.Helper()
		code, raw := get(t, o, ca, "/repo.git/objects/"+id[:2]+"/"+id[2:])
		if code != http.StatusOK {
			t.Fatalf("object %s answered %d", id, code)
		}
		zr, err := zlib.NewReader(bytes.NewReader(raw))
		if err != nil {
			t.Fatal(err)
		}
		full, err := io.ReadAll(zr)
		if err != nil {
			t.Fatal(err)
		}
		if sum := sha1.Sum(full); hex.EncodeToString(sum[:]) != id {
			t.Fatalf("object %s hashes to %x", id, sum)
		}
		header, body, _ := bytes.Cut(full, []byte{0})
		kind, size, _ := strings.Cut(string(header), " ")
		if size != fmt.Sprint(len(body)) {
			t.Fatalf("object %s says %s bytes and holds %d", id, size, len(body))
		}
		return kind, body
	}
	kind, body := object(commit)
	tree, _ := strings.CutPrefix(strings.SplitN(string(body), "\n", 2)[0], "tree ")
	if kind != "commit" || len(tree) != 40 {
		t.Fatalf("the commit is a %s naming tree %q", kind, tree)
	}
	kind, body = object(tree)
	entry, blob, _ := bytes.Cut(body, []byte{0})
	if kind != "tree" || string(entry) != "100644 README" || len(blob) != 20 {
		t.Fatalf("the tree is a %s with entry %q", kind, entry)
	}
	kind, body = object(hex.EncodeToString(blob))
	if kind != "blob" || strings.TrimSpace(string(body)) != tunnel.GitLine {
		t.Fatalf("the README is a %s holding %q", kind, body)
	}
}

// The origin's address must be one KissMirror may reach with allow_private
// (tunnel spec §7.2: never loopback nor link-local) and one this host can
// listen on.
func TestHostAddress(t *testing.T) {
	a, err := tunnel.HostAddress()
	if err != nil {
		t.Skipf("no address to test: %v", err)
	}
	if !a.Is4() || a.IsLoopback() || a.IsLinkLocalUnicast() {
		t.Fatalf("HostAddress %s is not a routable IPv4 address", a)
	}
	ln, err := net.Listen("tcp", net.JoinHostPort(a.String(), "0"))
	if err != nil {
		t.Fatalf("cannot listen on %s: %v", a, err)
	}
	ln.Close()
}
