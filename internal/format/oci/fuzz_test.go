package oci

import (
	"strings"
	"testing"

	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/format"
	"github.com/jonhicks/kissmirror/internal/store"
)

// FuzzParseRoute checks the path parser and the name grammar together (OCI
// spec §4.2, §11): whatever a client sends, a route that is accepted names an
// image whose store keys are valid, so that nothing a client writes in a URL
// can reach the store as a path it did not mean.
func FuzzParseRoute(f *testing.F) {
	hex := strings.Repeat("0f", 32)
	for _, seed := range []string{
		"/v2/", "/v2/_catalog", "/v2/library/nginx/manifests/latest", "/v2/nginx/manifests/sha256:" + hex,
		"/v2/a/b/blobs/sha256:" + hex, "/v2/a/tags/list", "/v2/a/referrers/sha256:" + hex,
		"/v2/../manifests/x", "/v2/a/./b/manifests/x", "/v2/a//b/manifests/x", "/v2/A/manifests/x",
		"/v2/a/manifests/sha512:" + hex + hex, "/v2/a/manifests/.x", "/v2/a%2fb/manifests/x",
	} {
		f.Add(seed)
	}
	hub := &config.Upstream{Name: "docker.io", LibraryPrefix: true}
	repo := &config.Repo{Name: "docker", Format: config.FormatOCI, Upstreams: []*config.Upstream{hub}}
	names := New(format.Deps{})
	f.Fuzz(func(t *testing.T, path string) {
		rt, ok := parseRoute(path)
		if !ok || rt.kind == kindProbe || rt.kind == kindCatalog {
			return
		}
		if !validName(rt.name) {
			return // answered 400 before anything else
		}
		name, ok := canonicalName(repo, rt.name)
		if !ok {
			return
		}
		if len(name) > maxName || !validName(name) {
			t.Fatalf("canonical name %q of %q breaks the grammar", name, rt.name)
		}
		for _, key := range []string{manifestKey(name, hex), tagKey(name, "latest")} {
			if err := store.ValidateKey(key); err != nil {
				t.Fatalf("%q gives the invalid key %q: %v", path, key, err)
			}
		}
		if rt.kind == kindManifest && validTag(rt.ref) {
			if err := store.ValidateKey(tagKey(name, rt.ref)); err != nil {
				t.Fatalf("tag %q gives an invalid key: %v", rt.ref, err)
			}
		}
		// The index reads the image back from each key (§6.3).
		for _, key := range keysOf(repo, rt) {
			want := name
			if strings.HasPrefix(key, "blobs/") {
				want = ""
			}
			if got := names.PackageName(key); got != want {
				t.Fatalf("PackageName(%q) = %q, want %q", key, got, want)
			}
		}
		if strings.Contains(name, "..") || strings.Contains(name, "//") {
			t.Fatalf("name %q holds a path trick", name)
		}
	})
}

// The engine's keys for a route (OCI spec §6.1 to §6.3). The engine builds
// them; the layout is fixed by the spec, and these are it, written out once
// for the tests.
func tagKey(name, tag string) string { return "tags/" + name + "/" + nameEnd + "/" + tag }
func manifestKey(name, hex string) string {
	return "manifests/" + name + "/" + nameEnd + "/sha256/" + hex
}
func blobKey(hex string) string { return "blobs/sha256/" + hex }

// keysOf is every store key a request of the route may write: the tag and
// the manifest it names (tagHex stands for the digest the tag resolves to),
// a manifest or a blob by digest. tags/list and referrers are never stored.
// A route that is answered before the engine is asked has none.
func keysOf(repo *config.Repo, rt route) []string {
	if !validName(rt.name) {
		return nil
	}
	name, ok := canonicalName(repo, rt.name)
	if !ok {
		return nil
	}
	switch rt.kind {
	case kindManifest:
		if validTag(rt.ref) {
			return []string{tagKey(name, rt.ref), manifestKey(name, tagHex)}
		}
		if hex, err := parseDigest(rt.ref); err == nil {
			return []string{manifestKey(name, hex)}
		}
	case kindBlob:
		if hex, err := parseDigest(rt.ref); err == nil {
			return []string{blobKey(hex)}
		}
	}
	return nil
}

// FuzzKeysNeverNest checks the layout of §6.3 over two requests: no key one
// accepted request writes is a directory above a key another writes. The
// store holds each key as a file, so a key that is the directory of another
// makes one of the two commits fail, and in the layout without the "-"
// segment the tag v1 of org/app, tags/org/app/v1, was exactly the directory
// of every tag of the image org/app/v1.
func FuzzKeysNeverNest(f *testing.F) {
	hex := strings.Repeat("0f", 32)
	for _, seed := range [][2]string{
		{"/v2/org/app/manifests/v1", "/v2/org/app/v1/manifests/x"},
		{"/v2/org/app/manifests/sha256", "/v2/org/app/sha256/manifests/sha256:" + hex},
		{"/v2/nginx/manifests/latest", "/v2/library/nginx/latest/manifests/1"},
		{"/v2/a/manifests/-", "/v2/a/b/manifests/sha256:" + hex},
		{"/v2/a/blobs/sha256:" + hex, "/v2/a/manifests/sha256:" + hex},
	} {
		f.Add(seed[0], seed[1])
	}
	hub := &config.Upstream{Name: "docker.io", LibraryPrefix: true}
	repo := &config.Repo{Name: "docker", Format: config.FormatOCI, Upstreams: []*config.Upstream{hub}}
	f.Fuzz(func(t *testing.T, a, b string) {
		ra, okA := parseRoute(a)
		rb, okB := parseRoute(b)
		if !okA || !okB {
			return
		}
		for _, ka := range keysOf(repo, ra) {
			for _, kb := range keysOf(repo, rb) {
				if strings.HasPrefix(kb, ka+"/") || strings.HasPrefix(ka, kb+"/") {
					t.Fatalf("%q writes %q and %q writes %q: one is a directory of the other", a, ka, b, kb)
				}
			}
		}
	})
}
