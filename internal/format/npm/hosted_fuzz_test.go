package npm

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"testing"

	"github.com/jonhicks/kissmirror/internal/auth"
	"github.com/jonhicks/kissmirror/internal/authz"
	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/hosted"
)

// FuzzHostedNPMRequest sends a hosted npm repo any method, path and body,
// as hostile clients do (Plan R ruling R20): it never panics, never fails
// (500), answers only the statuses of the registry API, and a 200 to a
// publish stored exactly the tarball the body carried, under the key of
// its version, which the packument then lists.
func FuzzHostedNPMRequest(f *testing.F) {
	for _, file := range []string{"npm-demo-lib.json", "pnpm-scoped.json", "yarn-scoped.json"} {
		b, err := os.ReadFile(filepath.Join("testdata/publish", file))
		if err != nil {
			f.Fatal(err)
		}
		var name string
		switch file {
		case "npm-demo-lib.json":
			name = "demo-lib"
		case "pnpm-scoped.json":
			name = "@corp%2fpn"
		default:
			name = "@corp%2fyb"
		}
		f.Add(uint8(0), name, b)
	}
	for _, file := range []string{"npm-deprecate.json", "npm-unpublish.json", "pnpm-deprecate.json"} {
		b, err := os.ReadFile(filepath.Join("testdata/metaput", file))
		if err != nil {
			f.Fatal(err)
		}
		f.Add(uint8(0), "demo-lib", b)
		f.Add(uint8(0), "demo-lib/-rev/1-x", b)
	}
	body, _ := publishBody(f, "@corp/lib", "1.0.0", "latest")
	f.Add(uint8(0), "@corp%2flib", []byte(body))
	f.Add(uint8(0), "-/package/@corp%2flib/dist-tags/next", []byte(`"1.0.0"`))
	f.Add(uint8(0), "-/package/@corp%2flib/dist-tags/1.x", []byte(`"1.0.0"`))
	f.Add(uint8(1), "@corp%2flib", []byte(nil))
	f.Add(uint8(1), "@corp/lib/latest", []byte(nil))
	f.Add(uint8(1), "@corp/lib/-/lib-1.0.0.tgz", []byte(nil))
	f.Add(uint8(1), "-/whoami", []byte(nil))
	f.Add(uint8(2), "@corp/lib/-/lib-1.0.0.tgz/-rev/1-x", []byte(nil))
	f.Add(uint8(2), "@corp%2flib/-rev/1-x", []byte(nil))
	f.Add(uint8(2), "-/package/@corp/lib/dist-tags/latest", []byte(nil))
	f.Add(uint8(3), "-/v1/login", []byte("{}"))

	g := newHostedNPM(f, func(r *config.Repo) { r.MaxUpload = 256 << 10 })
	methods := []string{http.MethodPut, http.MethodGet, http.MethodDelete, http.MethodPost, http.MethodHead}
	caller := authz.Caller{Principal: auth.Principal{Name: "ci-bot", Kind: auth.KindServiceAccount}}
	allowed := map[int]bool{200: true, 304: true, 400: true, 401: true, 403: true, 404: true, 405: true, 409: true, 413: true, 501: true}
	f.Fuzz(func(t *testing.T, m uint8, path string, body []byte) {
		method := methods[int(m)%len(methods)]
		u, err := url.Parse("/" + path)
		if err != nil {
			return
		}
		r := &http.Request{Method: method, URL: u, Header: http.Header{"Content-Type": {"application/json"}},
			Body: http.NoBody, ContentLength: int64(len(body))}
		if len(body) > 0 {
			r.Body = io.NopCloser(bytes.NewReader(body))
		}
		r = r.WithContext(authz.WithCaller(t.Context(), caller))
		w := httptest.NewRecorder()
		g.h.ServeHTTP(w, r)
		if !allowed[w.Code] {
			t.Fatalf("%s %q: status %d %q\n%s", method, path, w.Code, w.Body.String(), g.log.String())
		}
		if method != http.MethodPut || w.Code != http.StatusOK || w.Body.String() != `{"ok":true}` {
			return
		}
		var tgz bytes.Buffer
		put, err := ReadPut(bytes.NewReader(body), u.Path[1:], &tgz, 256<<10)
		if err != nil || put.Publish == nil {
			return // a metadata PUT, or a dist-tag
		}
		key := hosted.NPMKey(put.Publish.Name, put.Publish.Version)
		get := func(p string) *httptest.ResponseRecorder {
			req := (&http.Request{Method: http.MethodGet, Host: "mirror.example", URL: &url.URL{Path: p}, Header: http.Header{}}).WithContext(t.Context())
			rec := httptest.NewRecorder()
			g.h.ServeHTTP(rec, req)
			return rec
		}
		if rec := get("/" + key); rec.Code != http.StatusOK || !bytes.Equal(rec.Body.Bytes(), tgz.Bytes()) {
			t.Fatalf("GET %s after a 200: %d, %d bytes of %d", key, rec.Code, rec.Body.Len(), tgz.Len())
		}
		if rec := get("/" + put.Publish.Name + "/" + put.Publish.Version); rec.Code != http.StatusOK {
			t.Fatalf("the version after a 200: %d %q", rec.Code, rec.Body.String())
		}
	})
}
