package main

import (
	"encoding/base64"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// upstreamRequest is one request an upstream fixture received.
type upstreamRequest struct {
	format, method, path string
	header               http.Header
}

// recordingUpstreams are one fixture per format, recording every request
// with its headers. raw's answers its one file, with an ETag, so that a fill
// and a revalidation both happen; the others answer 404, which is enough:
// what is under test is the request the format sends, not what it does with
// the answer.
type recordingUpstreams struct {
	mu   sync.Mutex
	seen []upstreamRequest
	urls map[string]string
}

func newRecordingUpstreams(t *testing.T, formats ...string) *recordingUpstreams {
	u := &recordingUpstreams{urls: map[string]string{}}
	for _, f := range formats {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			io.Copy(io.Discard, r.Body)
			u.mu.Lock()
			u.seen = append(u.seen, upstreamRequest{format: f, method: r.Method, path: r.URL.RequestURI(), header: r.Header.Clone()})
			u.mu.Unlock()
			if f == "raw" && r.URL.Path == "/a.txt" {
				w.Header().Set("ETag", `"v1"`)
				if r.Header.Get("If-None-Match") == `"v1"` {
					w.WriteHeader(http.StatusNotModified)
					return
				}
				io.WriteString(w, "hello")
				return
			}
			http.NotFound(w, r)
		}))
		t.Cleanup(srv.Close)
		u.urls[f] = srv.URL + "/"
	}
	return u
}

func (u *recordingUpstreams) requests() []upstreamRequest {
	u.mu.Lock()
	defer u.mu.Unlock()
	return append([]upstreamRequest(nil), u.seen...)
}

// A client's credentials never travel on (auth spec §6.4): for every format,
// in fills, revalidations and pass-through (npm's audit, oci's tags list and
// referrers), no upstream request carries the client's Authorization, its
// cookie, or anything that contains the token.
func TestClientTokensNeverReachAnUpstream(t *testing.T) {
	ups := newRecordingUpstreams(t, "raw", "pypi", "npm", "oci", "apt")
	data := t.TempDir()
	in := startServeConfig(t, data, fmt.Sprintf(`listen: "127.0.0.1:0"
admin_listen: "127.0.0.1:0"
data: %q
shutdown_drain: 0s
apt: { index_cache: 1MiB }
oci: { default_repo: docker }
repos:
  tools:
    format: raw
    upstreams:
      - name: up
        url: %q
        ttl: 1ms
  pypi:
    format: pypi
    upstreams:
      - preset: pypi.org
        url: %q
  npm:
    format: npm
    upstreams:
      - preset: registry.npmjs.org
        url: %q
  docker:
    format: oci
    upstreams:
      - preset: docker.io
        url: %q
  docker-ce:
    format: apt
    upstreams:
      - preset: download.docker.com
        url: %q
`, data, ups.urls["raw"], ups.urls["pypi"], ups.urls["npm"], ups.urls["oci"], ups.urls["apt"]))
	if code, _, errs := authRun(in, "sa", "create", "ci"); code != 0 {
		t.Fatal(errs)
	}
	code, secret, errs := authRun(in, "token", "create", "ci")
	if code != 0 {
		t.Fatal(errs)
	}
	secret = strings.TrimSpace(secret)
	basic := "Basic " + base64.StdEncoding.EncodeToString([]byte("token:"+secret))

	send := func(method, path, body, auth string) {
		t.Helper()
		req, _ := http.NewRequest(method, "http://"+in.addr+path, strings.NewReader(body))
		req.Header.Set("Authorization", auth)
		req.Header.Set("Cookie", "kissmirror_admin=session")
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, err := harnessClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
			t.Fatalf("%s %s: %d", method, path, resp.StatusCode)
		}
	}
	// A fill, then revalidations once it is committed: the ttl is 1ms.
	revalidated := func() bool {
		for _, r := range ups.requests() {
			if r.format == "raw" && r.header.Get("If-None-Match") != "" {
				return true
			}
		}
		return false
	}
	eventually(t, "a revalidation of the raw file", func() bool {
		send("GET", "/tools/a.txt", "", basic)
		time.Sleep(2 * time.Millisecond)
		return revalidated()
	})
	send("GET", "/tools/a.txt", "", "Bearer "+secret)

	digest := "sha256:" + strings.Repeat("a", 64)
	for _, c := range []struct{ method, path, body string }{
		{"GET", "/pypi/simple/requests/", ""},
		{"GET", "/npm/left-pad", ""},
		{"POST", "/npm/-/npm/v1/security/audits/quick", `{"name":"x","version":"1.0.0"}`},
		{"GET", "/v2/library/alpine/manifests/3", ""},
		{"GET", "/v2/library/alpine/tags/list", ""},
		{"GET", "/v2/library/alpine/referrers/" + digest, ""},
		{"GET", "/docker-ce/debian/dists/bookworm/InRelease", ""},
	} {
		for _, auth := range []string{basic, "Bearer " + secret} {
			send(c.method, c.path, c.body, auth)
		}
	}

	seen := ups.requests()
	per := map[string]int{}
	for _, r := range seen {
		per[r.format]++
		for _, h := range []string{"Authorization", "Cookie", "Proxy-Authorization"} {
			if v := r.header.Get(h); v != "" {
				t.Errorf("%s %s %s carried %s: %q", r.format, r.method, r.path, h, v)
			}
		}
		for name, vs := range r.header {
			for _, v := range vs {
				if strings.Contains(v, secret) || strings.Contains(v, strings.TrimPrefix(basic, "Basic ")) {
					t.Errorf("%s %s %s carried the token in %s", r.format, r.method, r.path, name)
				}
			}
		}
		if strings.Contains(r.path, secret) {
			t.Errorf("%s %s carried the token in its URL", r.format, r.path)
		}
	}
	for _, f := range []string{"raw", "pypi", "npm", "oci", "apt"} {
		if per[f] == 0 {
			t.Errorf("no request reached the %s upstream; the test proves nothing for it", f)
		}
	}
	paths := func(format string) string {
		var p []string
		for _, r := range seen {
			if r.format == format {
				p = append(p, r.method+" "+r.path)
			}
		}
		return strings.Join(p, "\n")
	}
	for f, want := range map[string]string{"npm": "/-/npm/v1/security/audits/quick", "oci": "/tags/list", "apt": "InRelease"} {
		if !strings.Contains(paths(f), want) {
			t.Errorf("the %s pass-through or fill never reached its upstream:\n%s", f, paths(f))
		}
	}
	if !strings.Contains(paths("oci"), "/referrers/") && !strings.Contains(paths("oci"), "tag=sha256-") {
		t.Errorf("the oci referrers request never reached its upstream:\n%s", paths("oci"))
	}
}
