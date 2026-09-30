package raw

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/zone33hq/kissmirror/internal/auth"
	"github.com/zone33hq/kissmirror/internal/authz"
	"github.com/zone33hq/kissmirror/internal/config"
	"github.com/zone33hq/kissmirror/internal/store"
)

// FuzzHostedRequest sends a hosted raw repo any method, path, Content-Type
// and body, as hostile clients do: it never panics, answers only the
// statuses of hosted spec §8.1, stores a file only under a valid key and
// serves back exactly what a 201 stored, and a listing never fails.
func FuzzHostedRequest(f *testing.F) {
	f.Add(uint8(0), "dir/f.txt", "text/plain", []byte("KM-BYTES"))
	f.Add(uint8(1), "dir/", "", []byte{})
	f.Add(uint8(2), "a/../b", "", []byte("x"))
	f.Add(uint8(3), "a\x00b", "text/html; charset=\"\x01\"", []byte("x"))
	f.Add(uint8(0), "dir/sub/"+strings.Repeat("é", 200), strings.Repeat("a", 300), []byte("x"))
	f.Add(uint8(4), "", "", []byte(nil))
	f.Add(uint8(0), "\u0530", "", []byte("0")) // an unassigned code point, which APFS refuses
	f.Add(uint8(0), "0/0", "", []byte("0"))    // then "0" is a directory
	f.Add(uint8(0), "0", "", []byte("0"))
	g := newHostedRig(f, func(r *config.Repo) { r.MaxUpload = 4096 })
	methods := []string{http.MethodPut, http.MethodGet, http.MethodDelete, http.MethodHead, http.MethodPost}
	caller := authz.Caller{Principal: auth.Principal{Name: "fuzz", Kind: auth.KindUser}}
	allowed := map[int]bool{200: true, 201: true, 204: true, 400: true, 404: true, 405: true, 409: true, 413: true}
	f.Fuzz(func(t *testing.T, m uint8, path, ctype string, body []byte) {
		method := methods[int(m)%len(methods)]
		r := &http.Request{
			Method: method, URL: &url.URL{Path: "/" + path}, Header: http.Header{},
			Body: http.NoBody, ContentLength: int64(len(body)),
		}
		if len(body) > 0 {
			r.Body = httptestBody(body)
		}
		if ctype != "" {
			r.Header.Set("Content-Type", ctype)
		}
		r = r.WithContext(authz.WithCaller(t.Context(), caller))
		w := httptest.NewRecorder()
		g.handler.ServeHTTP(w, r)
		if !allowed[w.Code] {
			t.Fatalf("%s %q: status %d %q\n%s", method, path, w.Code, w.Body.String(), g.log.String())
		}
		if w.Code == http.StatusCreated {
			if err := store.ValidateKey(path); err != nil {
				t.Fatalf("stored under an invalid key %q", path)
			}
			get := (&http.Request{Method: http.MethodGet, URL: &url.URL{Path: "/" + path}, Header: http.Header{}}).WithContext(t.Context())
			rec := httptest.NewRecorder()
			g.handler.ServeHTTP(rec, get)
			if rec.Code != http.StatusOK || !bytes.Equal(rec.Body.Bytes(), body) {
				t.Fatalf("GET after a 201: %d, %d bytes of %d", rec.Code, rec.Body.Len(), len(body))
			}
		}
	})
}

type readCloser struct{ *bytes.Reader }

func (readCloser) Close() error { return nil }

func httptestBody(b []byte) readCloser { return readCloser{bytes.NewReader(b)} }
