package upstream

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/zone33hq/kissmirror/internal/config"
)

// recorder is a server that records the Authorization header of every
// request and answers with answer.
type recorder struct {
	*httptest.Server
	mu   sync.Mutex
	seen []string
}

func newRecorder(t *testing.T, answer http.HandlerFunc) *recorder {
	t.Helper()
	rec := &recorder{}
	rec.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec.mu.Lock()
		rec.seen = append(rec.seen, r.Header.Get("Authorization"))
		rec.mu.Unlock()
		answer(w, r)
	}))
	t.Cleanup(rec.Close)
	return rec
}

func (rec *recorder) authorizations() []string {
	rec.mu.Lock()
	defer rec.mu.Unlock()
	return append([]string(nil), rec.seen...)
}

// realmClient is a client of http://registry.test with the basic credentials
// ci:s3cret and the token realms given.
func realmClient(t *testing.T, realms ...string) *Client {
	t.Helper()
	auth := loadAuth(t, "{ username: ci, password_env: PW }", map[string]string{"PW": "s3cret"})
	up := &config.Upstream{Name: "hub", URL: "http://registry.test/", Auth: auth, MaxDownloads: 4,
		FileHosts: []string{"files.test"}, TokenRealms: realms}
	c, err := New("docker", up, config.Egress{}, newDeps().options())
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// A 401 that a file host or a redirect target answers does not speak for the
// upstream (OCI spec §17): its challenge is not answered, so that a host the
// upstream's credentials were never meant for cannot name a realm and be
// sent them. The 401 is the answer.
func TestAChallengeFromAnotherHostIsNotAnswered(t *testing.T) {
	evil := newRecorder(t, func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, `{"token":"x"}`) })
	files := newRecorder(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("WWW-Authenticate", `Bearer realm="http://evil.test/token",service="s"`)
		http.Error(w, "no", http.StatusUnauthorized)
	})
	reg := newRecorder(t, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://files.test/f", http.StatusFound)
	})
	c := realmClient(t, "evil.test")
	dialNames(t, c, map[string]string{"registry.test": addr(reg.Server), "files.test": addr(files.Server), "evil.test": addr(evil.Server)})

	for _, u := range []string{"http://files.test/f", "http://registry.test/v2/a/b/manifests/v1"} {
		resp, err := c.Fetch(ctx, http.MethodGet, u, nil)
		if err != nil {
			t.Fatalf("%s: %v", u, err)
		}
		body(t, resp)
		if resp.StatusCode != http.StatusUnauthorized {
			t.Errorf("%s: status %d, want the 401 as it came", u, resp.StatusCode)
		}
	}
	if got := evil.authorizations(); len(got) != 0 {
		t.Errorf("the realm a foreign host named was asked %d times (%q)", len(got), got)
	}
}

// The upstream's basic credentials go to a realm on the upstream's own host
// name, or on one its token_realms lists (Docker Hub's preset lists
// auth.docker.io), and to no other: there the token is asked for
// anonymously, which is how every public image is pulled (OCI spec §17).
func TestCredentialsGoOnlyToATrustedRealm(t *testing.T) {
	for _, tc := range []struct {
		name   string
		realms []string
		realm  string
		basic  bool
	}{
		{"own host name, another port", nil, "http://registry.test:5001/token", true},
		{"listed in token_realms", []string{"REALM.test"}, "http://realm.test/token", true},
		{"foreign", nil, "http://realm.test/token", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			realm := newRecorder(t, func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, `{"token":"tok-1"}`) })
			reg := newRegistry(t, tc.realm, "tok-1")
			c := realmClient(t, tc.realms...)
			dialNames(t, c, map[string]string{
				"registry.test": addr(reg.Server), "registry.test:5001": addr(realm.Server), "realm.test": addr(realm.Server),
			})
			resp, err := c.Fetch(ctx, http.MethodGet, "http://registry.test/v2/myco/app/manifests/v1", nil)
			if err != nil {
				t.Fatal(err)
			}
			body(t, resp)
			if resp.StatusCode != http.StatusOK {
				t.Errorf("status %d", resp.StatusCode)
			}
			got := realm.authorizations()
			if len(got) != 1 {
				t.Fatalf("the realm was asked %d times", len(got))
			}
			if sent := strings.HasPrefix(got[0], "Basic "); sent != tc.basic {
				t.Errorf("the realm saw %q, want basic credentials: %v", got[0], tc.basic)
			}
		})
	}
}

// A foreign realm that refuses the anonymous request, when the upstream has
// credentials it was not given, is no "not found": it is the configuration
// that is wrong, and the error says which key fixes it.
func TestAForeignRealmRefusingWithheldCredentialsIsAnError(t *testing.T) {
	realm := newRecorder(t, func(w http.ResponseWriter, r *http.Request) { http.Error(w, "no", http.StatusUnauthorized) })
	reg := newRegistry(t, "http://realm.test/token", "tok-1")
	c := realmClient(t)
	dialNames(t, c, map[string]string{"registry.test": addr(reg.Server), "realm.test": addr(realm.Server)})
	_, err := c.Fetch(ctx, http.MethodGet, "http://registry.test/v2/myco/app/manifests/v1", nil)
	if err == nil || !strings.Contains(err.Error(), "token_realms") || strings.Contains(err.Error(), "s3cret") {
		t.Errorf("Fetch = %v, want an error that names token_realms", err)
	}
}
