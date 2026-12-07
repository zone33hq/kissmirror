package tunnel

import (
	"context"
	"encoding/base64"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zone33hq/kissmirror/internal/auth"
	"github.com/zone33hq/kissmirror/internal/authz"
	"github.com/zone33hq/kissmirror/internal/config"
)

// fakeAz stands for authz.Service: two tokens, and TunnelAllowed from a table
// keyed by repo name (a repo absent from the table is allowed).
type fakeAz struct {
	verdict map[string]string
	seen    []string
}

func (f *fakeAz) Authenticate(_ context.Context, h, _ string) (auth.Principal, error) {
	f.seen = append(f.seen, h)
	switch h {
	case "":
		return auth.Anonymous, nil
	case "Bearer km_good", "Basic " + b64("anything:km_good"):
		return auth.Principal{Name: "ci"}, nil
	case "Bearer km_revoked":
		return auth.Anonymous, &authz.CredentialError{Cause: auth.ErrTokenRevoked}
	}
	return auth.Anonymous, &authz.CredentialError{Cause: authz.ErrNotToken}
}

func (f *fakeAz) TunnelAllowed(_ auth.Principal, repo *config.Repo, _ netip.Addr) string {
	return f.verdict[repo.Name]
}

func b64(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }

func decideCfg(t *testing.T) *config.Config {
	t.Helper()
	path := filepath.Join(t.TempDir(), "kissmirror.yaml")
	const y = `data: /d
tunnel: { listen: "127.0.0.1:3128" }
repos:
  b-pay: { format: tunnel, hosts: ["api.stripe.com"] }
  a-pay: { format: tunnel, hosts: ["api.stripe.com"] }
  object-storage: { format: tunnel, hosts: ["s3.example.com"], clients: ["10.0.0.0/8"] }
`
	if err := os.WriteFile(path, []byte(y), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(config.Options{Path: path})
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

func decide(t *testing.T, az *fakeAz, host string, hdr ...string) Decision {
	t.Helper()
	return Decide(context.Background(), decideCfg(t), az, Request{
		Host: host, Port: 443, ProxyAuthorization: hdr, Client: netip.MustParseAddr("10.9.9.9"),
	})
}

func want(t *testing.T, d Decision, status int, result string) {
	t.Helper()
	if d.Status != status || d.Result != result {
		t.Fatalf("got %d %q (%q), want %d %q", d.Status, d.Result, d.Message, status, result)
	}
}

func TestDecideHostNotListed(t *testing.T) {
	d := decide(t, &fakeAz{}, "evil.test")
	want(t, d, 403, "denied_host")
	if d.Message != "evil.test:443 is not in any tunnel repo of this instance" || d.Repo != nil {
		t.Fatalf("%+v", d)
	}
}

func TestDecideNoCredentials(t *testing.T) {
	d := decide(t, &fakeAz{verdict: map[string]string{"a-pay": "auth_required", "b-pay": "auth_required"}}, "api.stripe.com")
	want(t, d, 407, "auth_required")
	if d.Message != "proxy authentication required" {
		t.Fatal(d.Message)
	}
}

func TestDecideBadCredentials(t *testing.T) {
	az := &fakeAz{} // anonymous would be allowed everywhere
	d := decide(t, az, "api.stripe.com", "Bearer km_revoked")
	want(t, d, 407, "auth_failed")
	if d.CredErr == nil || d.Principal.Name != auth.Anonymous.Name || d.Message != "proxy authentication required" {
		t.Fatalf("%+v", d)
	}
	n := len(az.seen)
	want(t, decide(t, az, "api.stripe.com", "Bearer km_good", "Bearer km_good"), 407, "auth_failed")
	want(t, decide(t, az, "api.stripe.com", ""), 407, "auth_failed")
	if len(az.seen) != n {
		t.Fatal("Authenticate called for a refused header")
	}
	d = decide(t, az, "api.stripe.com", "Basic "+b64("u:hunter2"))
	want(t, d, 407, "auth_failed")
	if d.CredErr == nil {
		t.Fatal("no CredErr")
	}
}

func TestDecideBasicCarriesToken(t *testing.T) {
	h := "Basic " + b64("anything:km_good")
	az := &fakeAz{}
	d := decide(t, az, "api.stripe.com", h)
	want(t, d, 0, "")
	if d.Principal.Name != "ci" || len(az.seen) != 1 || az.seen[0] != h {
		t.Fatalf("%+v %v", d, az.seen)
	}
}

func TestDecideDeniedActor(t *testing.T) {
	d := decide(t, &fakeAz{verdict: map[string]string{"a-pay": "denied_actor", "b-pay": "denied_actor"}}, "api.stripe.com", "Bearer km_good")
	want(t, d, 403, "denied_actor")
	if d.Message != "ci may not open tunnels to api.stripe.com:443" {
		t.Fatal(d.Message)
	}
}

func TestDecideDeniedClient(t *testing.T) {
	d := decide(t, &fakeAz{verdict: map[string]string{"object-storage": "denied_client"}}, "s3.example.com", "Bearer km_good")
	want(t, d, 403, "denied_client")
	if d.Message != "10.9.9.9 is not in the clients of object-storage" {
		t.Fatal(d.Message)
	}
	// one candidate refuses the client, the other the actor: the client wins
	d = decide(t, &fakeAz{verdict: map[string]string{"a-pay": "denied_actor", "b-pay": "denied_client"}}, "api.stripe.com", "Bearer km_good")
	want(t, d, 403, "denied_client")
	if d.Message != "10.9.9.9 is not in the clients of b-pay" {
		t.Fatal(d.Message)
	}
}

func TestDecideFirstAllowedInNameOrder(t *testing.T) {
	d := decide(t, &fakeAz{}, "API.Stripe.com.", "Bearer km_good")
	want(t, d, 0, "")
	if d.Repo == nil || d.Repo.Name != "a-pay" || len(d.Candidates) != 2 {
		t.Fatalf("%+v", d)
	}
	d = decide(t, &fakeAz{verdict: map[string]string{"a-pay": "denied_actor"}}, "api.stripe.com", "Bearer km_good")
	if d.Repo == nil || d.Repo.Name != "b-pay" {
		t.Fatalf("%+v", d)
	}
}

func TestDecideBadTarget(t *testing.T) {
	az := &fakeAz{}
	for _, c := range []struct {
		host string
		port int
	}{
		{"x\r\ny.example.com", 443}, {strings.Repeat("a", 300), 443}, {"a b.example.com", 443},
		{"1.2.3.4", 443}, {"api.stripe.com", 0}, {"api.stripe.com", 65536},
	} {
		d := Decide(context.Background(), decideCfg(t), az, Request{
			Host: c.host, Port: c.port, ProxyAuthorization: []string{"Bearer km_good"}, Client: netip.MustParseAddr("10.9.9.9"),
		})
		want(t, d, 400, "bad_request")
		if d.Message != "the CONNECT target must be a host name and a port" || len(az.seen) != 0 {
			t.Fatalf("%q: %q, %d Authenticate calls", c.host, d.Message, len(az.seen))
		}
	}
}

func TestDecideUnmapsClient(t *testing.T) {
	d := Decide(context.Background(), decideCfg(t), &fakeAz{verdict: map[string]string{"object-storage": "denied_client"}}, Request{
		Host: "s3.example.com", Port: 443, ProxyAuthorization: []string{"Bearer km_good"}, Client: netip.MustParseAddr("::ffff:10.9.9.9"),
	})
	if d.Message != "10.9.9.9 is not in the clients of object-storage" {
		t.Fatal(d.Message)
	}
}

func TestDecideAuthRequiredBeatsDeniedClient(t *testing.T) {
	d := decide(t, &fakeAz{verdict: map[string]string{"a-pay": "denied_client", "b-pay": "auth_required"}}, "api.stripe.com")
	want(t, d, 407, "auth_required")
}
