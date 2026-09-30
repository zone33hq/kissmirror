package oci

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime/debug"
	"strconv"
	"strings"
	"testing"

	"github.com/zone33hq/kissmirror/internal/auth"
	"github.com/zone33hq/kissmirror/internal/authz"
	"github.com/zone33hq/kissmirror/internal/config"
	"github.com/zone33hq/kissmirror/internal/hosted"
)

// FuzzHostedOCIRoute reads any path as a hosted repo's route (Plan S ruling
// S23): a path read as a route is that route's one spelling, so that no two
// routes share a path; its reference is one segment; an upload route is
// read before the others only where no other route could be meant.
func FuzzHostedOCIRoute(f *testing.F) {
	for _, p := range []string{
		"/v2/", "/v2/_catalog", "/v2/a/blobs/uploads/", "/v2/a/blobs/uploads", "/v2/a/b/blobs/uploads/0f1e2d3c-0000-4000-8000-000000000000",
		"/v2/blobs/uploads/blobs/uploads/x", "/v2/a/manifests/v1", "/v2/a/blobs/sha256:" + strings.Repeat("a", 64),
		"/v2/a/tags/list", "/v2/a/referrers/sha256:ab", "/v2/a/blobs/uploads/manifests/v1", "/v2//blobs/uploads/", "/v2/a/blobs/uploads//",
	} {
		f.Add(p)
	}
	f.Fuzz(func(t *testing.T, path string) {
		rt, ok := parseHostedRoute(path)
		if !ok {
			return
		}
		var want []string
		switch rt.kind {
		case kindProbe:
			want = []string{"/v2/"}
		case kindCatalog:
			want = []string{"/v2/_catalog"}
		case kindManifest:
			want = []string{"/v2/" + rt.name + "/manifests/" + rt.ref}
		case kindBlob:
			want = []string{"/v2/" + rt.name + "/blobs/" + rt.ref}
		case kindReferrers:
			want = []string{"/v2/" + rt.name + "/referrers/" + rt.ref}
		case kindTags:
			want = []string{"/v2/" + rt.name + "/tags/list"}
		case kindUpload:
			if rt.ref == "" {
				want = []string{"/v2/" + rt.name + "/blobs/uploads/", "/v2/" + rt.name + "/blobs/uploads"}
			} else {
				want = []string{"/v2/" + rt.name + "/blobs/uploads/" + rt.ref}
			}
		default:
			t.Fatalf("%q: kind %d", path, rt.kind)
		}
		found := false
		for _, w := range want {
			found = found || w == path
		}
		if !found {
			t.Fatalf("%q read as %+v, whose path is %q", path, rt, want)
		}
		if strings.Contains(rt.ref, "/") {
			t.Fatalf("%q: a reference of more than one segment, %q", path, rt.ref)
		}
		// A name the push grammar takes reads back as the same route from
		// the same path, whatever the name is called.
		if rt.kind != kindProbe && rt.kind != kindCatalog && CheckPushName(rt.name) == nil {
			if again, ok := parseHostedRoute(path); !ok || again != rt {
				t.Fatalf("%q: %+v then %+v", path, rt, again)
			}
		}
	})
}

// maxOCIUploadsLeft is how many sessions the inputs may leave open before
// they are expired, under the bound of one principal's.
const maxOCIUploadsLeft = 32

// maxOCITagsLeft is how many tags the inputs may leave on an image. A
// delete of a manifest by digest removes its tags one by one, each record
// with its directory fsyncs, as it must; the inputs, though, pile
// thousands of tags on the seeds' manifest, and on macOS, whose fsync is
// F_FULLFSYNC, a worker deleting it took more than the ten seconds after
// which the fuzzing engine kills a worker as hung ("fuzzing process hung
// or terminated unexpectedly", Plan S lane E). Before each input, the tags
// of the image it names past the bound go, as a client would remove them:
// an input adds one tag at most, so there is one to remove at most.
const maxOCITagsLeft = 32

// FuzzHostedOCIRequest sends a hosted oci repo any method, path, query,
// Content-Type, Content-Range and body, as hostile clients do (Plan S
// ruling S23), sometimes on an upload session opened for it: it never
// panics, never fails (500), answers only the statuses of the distribution
// API, allocates no more than a bounded multiple of what it was sent (Plan
// Q's lesson), and what it answers 201 to is stored: a manifest by digest
// serves the bytes that were PUT, a blob by digest the bytes that were
// POSTed.
func FuzzHostedOCIRequest(f *testing.F) {
	crashOutput(f)
	img := manifestDoc{SchemaVersion: 2, MediaType: MediaTypeImageManifest,
		Config: &descriptor{MediaType: "application/vnd.oci.empty.v1+json", Digest: digestOf([]byte("{}")), Size: 2}}
	for _, s := range []struct {
		m                    uint8
		path, query, ct, rng string
		body                 []byte
	}{
		{0, "app/blobs/uploads/", "digest=" + digestOf([]byte("{}")), "application/octet-stream", "", []byte("{}")},
		{0, "app/blobs/uploads/", "", "", "", nil},
		{0, "app/blobs/uploads/", "mount=" + digestOf([]byte("{}")) + "&from=apps/other", "", "", nil},
		{0x81, "app/blobs/uploads/{id}", "", "application/octet-stream", "0-1", []byte("{}")},
		{0x82, "app/blobs/uploads/{id}", "digest=" + digestOf([]byte("{}")), "", "", []byte("{}")},
		{0x83, "app/blobs/uploads/{id}", "", "", "", nil},
		{0x84, "app/blobs/uploads/{id}", "", "", "", nil},
		{2, "app/manifests/v1", "", MediaTypeImageManifest, "", img.bytes()},
		{2, "app/manifests/" + digestOf(img.bytes()), "", "", "", img.bytes()},
		{3, "app/manifests/v1", "", "", "", nil},
		{3, "app/tags/list", "n=1&last=a", "", "", nil},
		{3, "app/referrers/" + digestOf(img.bytes()), "artifactType=a/b", "", "", nil},
		{3, "_catalog", "n=1", "", "", nil},
		{5, "app/manifests/v1", "", "", "", nil},
		{5, "app/blobs/" + digestOf([]byte("{}")), "", "", "", nil},
	} {
		f.Add(s.m, s.path, s.query, s.ct, s.rng, s.body)
	}
	g := newHostedRig(f, func(r *config.Repo) { r.MaxUpload = 256 << 10 })
	h := g.f.Handler(g.repo)
	methods := []string{http.MethodPost, http.MethodPatch, http.MethodPut, http.MethodGet, http.MethodHead, http.MethodDelete}
	caller := authz.Caller{Principal: auth.Principal{Name: "ci-bot", Kind: auth.KindServiceAccount}}
	allowed := map[int]bool{200: true, 201: true, 202: true, 204: true, 206: true, 304: true, 400: true, 404: true,
		405: true, 409: true, 413: true, 416: true, 429: true}
	serve := func(t *testing.T, method, target, ct, rng string, body []byte) *httptest.ResponseRecorder {
		u, err := url.Parse(target)
		if err != nil {
			return nil
		}
		r := &http.Request{Method: method, URL: u, Header: http.Header{}, Body: http.NoBody, ContentLength: int64(len(body)), Host: "mirror.example"}
		if len(body) > 0 {
			r.Body = io.NopCloser(bytes.NewReader(body))
		}
		if ct != "" {
			r.Header.Set("Content-Type", ct)
		}
		if rng != "" {
			r.Header.Set("Content-Range", rng)
		}
		r = r.WithContext(authz.WithCaller(t.Context(), caller))
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	f.Fuzz(func(t *testing.T, m uint8, path, query, ct, rng string, body []byte) {
		if len(body) > 1<<20 {
			return
		}
		method := methods[int(m&0x7f)%len(methods)]
		if g.svc.OCIUploads() > maxOCIUploadsLeft {
			// The sessions the inputs left open expire, as they would
			// in an hour.
			g.skew.Add(int64(2 * hosted.OCIUploadIdle))
			g.svc.ExpireOCIUploads()
		}
		if image, _, ok := strings.Cut(path, "/manifests/"); ok {
			if tags, err := g.svc.OCITags(t.Context(), g.repo, image); err == nil && len(tags) > maxOCITagsLeft {
				for _, tag := range tags[maxOCITagsLeft:] {
					if err := g.svc.Untag(t.Context(), caller, g.repo, image, tag); err != nil {
						t.Fatalf("untagging %s:%s: %v", image, tag, err)
					}
				}
			}
		}
		if m&0x80 != 0 {
			// On a session of its own: {id} in the path is its id.
			w := serve(t, http.MethodPost, "/v2/app/blobs/uploads/", "", "", nil)
			if w.Code != http.StatusAccepted {
				t.Fatalf("a session: %d %q", w.Code, w.Body.String())
			}
			id := w.Header().Get("Docker-Upload-UUID")
			path = strings.ReplaceAll(path, "{id}", id)
			defer serve(t, http.MethodDelete, "/v2/app/blobs/uploads/"+id, "", "", nil)
		}
		target := "/v2/" + path
		if query != "" {
			target += "?" + query
		}
		var w *httptest.ResponseRecorder
		n := allocatedBy(func() { w = serve(t, method, target, ct, rng, body) })
		if w == nil {
			return
		}
		if !allowed[w.Code] {
			t.Fatalf("%s %q: status %d %q\n%s", method, target, w.Code, w.Body.String(), g.log.String())
		}
		// Bounded work: a manifest is read whole (at most 4 MiB), parsed,
		// stored; a blob streams in 64 KiB buffers.
		if limit := uint64(8<<20 + 64*len(body) + 64*len(target)); n > limit {
			t.Fatalf("%s %q with %d bytes allocated %d bytes (limit %d)", method, target, len(body), n, limit)
		}
		if w.Code != http.StatusCreated {
			return
		}
		d := w.Header().Get("Docker-Content-Digest")
		loc := w.Header().Get("Location")
		if d == "" || !strings.HasSuffix(loc, "/"+d) {
			t.Fatalf("a 201 with the digest %q at %q", d, loc)
		}
		get := serve(t, http.MethodGet, loc, "", "", nil)
		if get.Code != http.StatusOK || digestOf(get.Body.Bytes()) != d {
			t.Fatalf("GET %s after a 201: %d, %d bytes", loc, get.Code, get.Body.Len())
		}
		if method == http.MethodPut && strings.Contains(loc, "/manifests/") && !bytes.Equal(get.Body.Bytes(), body) {
			t.Fatalf("a manifest PUT stored other bytes than it was sent")
		}
	})
}

// crashOutput writes a fatal error of this process (a Go runtime crash,
// which the fuzz engine reports only as "fuzzing process hung or terminated
// unexpectedly", its worker's stderr discarded) with every goroutine's
// stack to <dir>/crash-<pid>.txt when KISSMIRROR_FUZZ_CRASH_DIR names a
// directory; unset, it does nothing.
func crashOutput(tb testing.TB) {
	dir := os.Getenv("KISSMIRROR_FUZZ_CRASH_DIR")
	if dir == "" {
		return
	}
	out, err := os.Create(filepath.Join(dir, "crash-"+strconv.Itoa(os.Getpid())+".txt"))
	if err != nil {
		tb.Fatal(err)
	}
	defer out.Close()
	debug.SetTraceback("all")
	if err := debug.SetCrashOutput(out, debug.CrashOptions{}); err != nil {
		tb.Fatal(err)
	}
}
