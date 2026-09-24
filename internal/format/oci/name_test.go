package oci

import (
	"strings"
	"testing"

	"github.com/jonhicks/kissmirror/internal/config"
)

func TestValidName(t *testing.T) {
	valid := []string{
		"nginx", "library/nginx", "a/b/c/d", "owner/my-app", "a.b_c-d", "a__b", "a---b", "0/9",
		"distroless/static-debian12", strings.Repeat("a", 255),
		// A segment may spell an endpoint: the route is read from the end.
		"foo/manifests/bar", "blobs",
	}
	for _, name := range valid {
		if !validName(name) {
			t.Errorf("validName(%q) = false", name)
		}
	}
	invalid := []string{
		"", "/", "nginx/", "/nginx", "a//b", "Nginx", "UPPER/case", "a..b", "a._b", "a-", "-a", ".a", "_a",
		"a b", "a%2fb", "a\\b", "..", "a/../b", "a:b", "a@b", "é", strings.Repeat("a", 256), "_catalog",
	}
	for _, name := range invalid {
		if validName(name) {
			t.Errorf("validName(%q) = true", name)
		}
	}
}

func TestValidTag(t *testing.T) {
	for _, tag := range []string{"latest", "1.27", "v1.2.3-rc.1", "_x", "A_b.C-d", strings.Repeat("t", 128)} {
		if !validTag(tag) {
			t.Errorf("validTag(%q) = false", tag)
		}
	}
	for _, tag := range []string{"", ".x", "-x", "a/b", "a:b", "a b", strings.Repeat("t", 129)} {
		if validTag(tag) {
			t.Errorf("validTag(%q) = true", tag)
		}
	}
}

// Only sha256 is served (drafting brief, amendment to OCI spec §6.1): another
// algorithm is a request this instance cannot answer, not a malformed one.
func TestParseDigest(t *testing.T) {
	hex := strings.Repeat("ab", 32)
	if got, err := parseDigest("sha256:" + hex); err != nil || got != hex {
		t.Fatalf("parseDigest: %q, %v", got, err)
	}
	for ref, want := range map[string]error{
		"sha512:" + strings.Repeat("ab", 64): errAlgorithm,
		"md5:abc":                            errAlgorithm,
		"sha256:" + strings.ToUpper(hex):     errDigest,
		"sha256:" + hex[:63]:                 errDigest,
		"sha256:" + hex + "0":                errDigest,
		"sha256:":                            errDigest,
		":" + hex:                            errDigest,
		"latest":                             errDigest,
	} {
		if _, err := parseDigest(ref); err != want {
			t.Errorf("parseDigest(%q) = %v, want %v", ref, err, want)
		}
	}
}

func TestParseRoute(t *testing.T) {
	hex := strings.Repeat("0f", 32)
	cases := []struct {
		path string
		want route
		ok   bool
	}{
		{"/v2/", route{kind: kindProbe}, true},
		{"/v2/_catalog", route{kind: kindCatalog}, true},
		{"/v2/library/nginx/manifests/latest", route{kind: kindManifest, name: "library/nginx", ref: "latest"}, true},
		{"/v2/nginx/manifests/sha256:" + hex, route{kind: kindManifest, name: "nginx", ref: "sha256:" + hex}, true},
		{"/v2/a/b/c/blobs/sha256:" + hex, route{kind: kindBlob, name: "a/b/c", ref: "sha256:" + hex}, true},
		{"/v2/owner/app/tags/list", route{kind: kindTags, name: "owner/app"}, true},
		{"/v2/owner/app/referrers/sha256:" + hex, route{kind: kindReferrers, name: "owner/app", ref: "sha256:" + hex}, true},
		// The endpoint is read from the end, so a name may hold a segment
		// that spells one.
		{"/v2/foo/manifests/bar/manifests/v1", route{kind: kindManifest, name: "foo/manifests/bar", ref: "v1"}, true},
		{"/v2/foo/blobs/uploads/", route{}, false},
		{"/v2/foo/blobs/uploads/1234", route{}, false},
		{"/v2/foo/tags/other", route{}, false},
		{"/v2/foo/manifests/", route{}, false},
		{"/v2/manifests/latest", route{}, false},
		{"/v2/foo", route{}, false},
		{"/v2/foo/", route{}, false},
		{"/v2", route{}, false},
		{"/foo/manifests/latest", route{}, false},
	}
	for _, c := range cases {
		got, ok := parseRoute(c.path)
		if ok != c.ok || (ok && got != c.want) {
			t.Errorf("parseRoute(%q) = %+v, %v; want %+v, %v", c.path, got, ok, c.want, c.ok)
		}
	}
}

func TestNameFor(t *testing.T) {
	hub := &config.Upstream{Name: "docker.io", LibraryPrefix: true}
	other := &config.Upstream{Name: "ghcr.io"}
	for _, c := range []struct {
		up         *config.Upstream
		name, want string
	}{
		{hub, "nginx", "library/nginx"},
		{hub, "library/nginx", "library/nginx"},
		{hub, "bitnami/redis", "bitnami/redis"},
		{other, "nginx", "nginx"},
		{other, "owner/app", "owner/app"},
	} {
		if got := nameFor(c.up, c.name); got != c.want {
			t.Errorf("nameFor(%s, %q) = %q, want %q", c.up.Name, c.name, got, c.want)
		}
	}
}

// The canonical name is the one the store keys and the engine's pin check
// see (OCI spec §5.3: glob matching is on the full name after library/
// normalisation), and it is decided by the first upstream, in the order of
// the configuration, that may answer for the name as that upstream spells it.
func TestCanonicalName(t *testing.T) {
	nexus := &config.Upstream{Name: "nexus", URL: "https://nexus.corp/", Names: []string{"myco/*"}}
	hub := &config.Upstream{Name: "docker.io", URL: "https://registry-1.docker.io/", LibraryPrefix: true}
	repo := &config.Repo{Name: "docker", Format: config.FormatOCI, Upstreams: []*config.Upstream{nexus, hub}}
	for raw, want := range map[string]string{
		"nginx":         "library/nginx",
		"library/nginx": "library/nginx",
		"myco/app":      "myco/app",
		"bitnami/redis": "bitnami/redis",
	} {
		got, ok := canonicalName(repo, raw)
		if !ok || got != want {
			t.Errorf("canonicalName(%q) = %q, %v; want %q", raw, got, ok, want)
		}
	}
	// A repo whose every upstream is pinned to other names has nobody to ask.
	pinned := &config.Repo{Name: "private", Format: config.FormatOCI, Upstreams: []*config.Upstream{nexus}}
	if got, ok := canonicalName(pinned, "nginx"); ok {
		t.Errorf("canonicalName of an unpinned name in an all-pinned repo = %q", got)
	}
	// The name after normalisation must still fit the 255 bytes of §4.2.
	long := strings.Repeat("a", 250)
	if _, ok := canonicalName(repo, long); ok {
		t.Error("a name that outgrows 255 bytes with library/ must be refused")
	}
}
