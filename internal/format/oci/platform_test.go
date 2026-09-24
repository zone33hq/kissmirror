package oci

import (
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/jonhicks/kissmirror/internal/cache"
)

var (
	hexAMD64 = strings.Repeat("a6", 32)
	hexARM64 = strings.Repeat("a8", 32)
	hexARMv7 = strings.Repeat("a7", 32)
	hexAttst = strings.Repeat("ee", 32)
)

// indexBody is an image index as a registry sends it: three platforms, and
// the attestation manifest BuildKit adds, whose platform is unknown/unknown.
func indexBody() string {
	return fmt.Sprintf(`{"schemaVersion":2,"mediaType":"application/vnd.oci.image.index.v1+json","manifests":[
{"mediaType":"application/vnd.oci.image.manifest.v1+json","digest":"sha256:%s","size":1,"platform":{"architecture":"amd64","os":"linux"}},
{"mediaType":"application/vnd.oci.image.manifest.v1+json","digest":"sha256:%s","size":1,"platform":{"architecture":"arm64","os":"linux","variant":"v8"}},
{"mediaType":"application/vnd.oci.image.manifest.v1+json","digest":"sha256:%s","size":1,"platform":{"architecture":"arm","os":"linux","variant":"v7"}},
{"mediaType":"application/vnd.oci.image.manifest.v1+json","digest":"sha256:%s","size":1,"platform":{"architecture":"unknown","os":"unknown"},
 "annotations":{"vnd.docker.reference.type":"attestation-manifest"}}]}`, hexAMD64, hexARM64, hexARMv7, hexAttst)
}

func TestPlatformsOf(t *testing.T) {
	got := platformsOf([]byte(indexBody()))
	want := map[string]string{hexAMD64: "linux/amd64", hexARM64: "linux/arm64/v8", hexARMv7: "linux/arm/v7"}
	if len(got) != len(want) {
		t.Fatalf("platforms: %v", got)
	}
	for hex, p := range want {
		if got[hex] != p {
			t.Errorf("%s: %q, want %q", hex[:4], got[hex], p)
		}
	}
	// Anything that is not an index with platforms gives nothing, and never
	// fails: the map is a hint for the dashboard, not a check.
	for _, body := range []string{
		"", "not json", `{"manifests":"x"}`, `{"manifests":[{"digest":"sha256:zz","platform":{"os":"linux","architecture":"amd64"}}]}`,
		`{"manifests":[{"digest":"sha256:` + hexAMD64 + `","platform":{"os":"linux"}}]}`,
		`{"manifests":[{"digest":"sha256:` + hexAMD64 + `","platform":{"os":"li nux","architecture":"amd64"}}]}`,
		`{"manifests":[{"digest":"sha512:` + hexAMD64 + hexAMD64 + `","platform":{"os":"linux","architecture":"amd64"}}]}`,
	} {
		if got := platformsOf([]byte(body)); len(got) != 0 {
			t.Errorf("platformsOf(%.40q) = %v", body, got)
		}
	}
}

// A platform reaches the manifest's sidecar, whose store validates it as
// lower-case <os>/<arch>[/<variant>], each part a letter or digit then at
// most 31 of [a-z0-9._-]; a sidecar that fails that check is never written,
// and the manifest is then served but never stored. So the map holds only
// platforms of that grammar, lower-cased, and drops the rest.
func TestPlatformsFollowTheStoreGrammar(t *testing.T) {
	entry := func(os, arch, variant string) string {
		return `{"manifests":[{"digest":"sha256:` + hexAMD64 + `","platform":{"os":"` + os +
			`","architecture":"` + arch + `","variant":"` + variant + `"}}]}`
	}
	for body, want := range map[string]string{
		entry("Linux", "AMD64", ""):                   "linux/amd64",
		entry("windows", "amd64", ""):                 "windows/amd64",
		entry("linux", "arm64", "V8"):                 "linux/arm64/v8",
		entry("linux", "ppc64le", ""):                 "linux/ppc64le",
		entry("-linux", "amd64", ""):                  "",
		entry("linux", "_amd64", ""):                  "",
		entry("linux", "amd64", ".v8"):                "",
		entry("linux", strings.Repeat("a", 33), ""):   "",
		entry("linux", "am/d64", ""):                  "",
		entry(strings.Repeat("l", 32), "amd64", "v1"): strings.Repeat("l", 32) + "/amd64/v1",
		entry("", "amd64", ""):                        "",
	} {
		got := platformsOf([]byte(body))[hexAMD64]
		if got != want {
			t.Errorf("platformsOf(%s) = %q, want %q", body, got, want)
		}
	}
}

func TestLRUIsBounded(t *testing.T) {
	l := newLRU(3)
	for i := 0; i < 5; i++ {
		l.put(fmt.Sprint(i), fmt.Sprint("v", i))
	}
	if _, ok := l.get("0"); ok {
		t.Error("the oldest entry survived")
	}
	if v, ok := l.get("4"); !ok || v != "v4" {
		t.Errorf("get(4) = %q, %v", v, ok)
	}
	// A read makes an entry recent again.
	l.get("2")
	l.put("5", "v5")
	if _, ok := l.get("2"); !ok {
		t.Error("an entry that was just read was evicted")
	}
	if _, ok := l.get("3"); ok {
		t.Error("the least recently used entry survived")
	}
	l.put("5", "again")
	if v, _ := l.get("5"); v != "again" || l.len() != 3 {
		t.Errorf("replacing an entry: %q, %d entries", v, l.len())
	}
}

// indexScript makes the fake engine answer a manifest request with an
// index, the way the real one serves a tag's manifest.
func indexScript(contentType, body string) func(http.ResponseWriter, *http.Request, cache.ManifestRequest) cache.Outcome {
	return func(w http.ResponseWriter, r *http.Request, q cache.ManifestRequest) cache.Outcome {
		w.Header().Set("Content-Type", contentType)
		w.WriteHeader(http.StatusOK)
		n := 0
		if r.Method != http.MethodHead {
			// In two writes, as a stream would come.
			half := len(body) / 2
			a, _ := io.WriteString(w, body[:half])
			b, _ := io.WriteString(w, body[half:])
			n = a + b
		}
		return cache.Outcome{Result: cache.Hit, Status: http.StatusOK, Upstream: q.Upstream.Name, Bytes: int64(n)}
	}
}

// Every index a client is served teaches the format the platforms of its
// manifests, so that a later manifest by digest carries its platform to the
// engine (OCI spec §8).
func TestIndexTeachesPlatforms(t *testing.T) {
	for _, ct := range []string{
		"application/vnd.oci.image.index.v1+json",
		"application/vnd.docker.distribution.manifest.list.v2+json",
		"application/vnd.oci.image.index.v1+json; charset=utf-8",
	} {
		g := newRig(t, ociRepo("docker", hubUpstream()))
		g.eng.manifest = indexScript(ct, indexBody())
		rec := g.do(http.MethodGet, "/v2/nginx/manifests/latest")
		if rec.Code != http.StatusOK || rec.Body.String() != indexBody() {
			t.Fatalf("%s: the index was not passed on whole: %d", ct, rec.Code)
		}
		g.eng.manifest = nil
		g.do(http.MethodGet, "/v2/nginx/manifests/sha256:"+hexARM64)
		if q := g.eng.lastManifest(t); q.Platform != "linux/arm64/v8" {
			t.Errorf("%s: platform %q", ct, q.Platform)
		}
		g.do(http.MethodGet, "/v2/nginx/manifests/sha256:"+hexAttst)
		if q := g.eng.lastManifest(t); q.Platform != "" {
			t.Errorf("%s: an attestation got the platform %q", ct, q.Platform)
		}
	}
}

// A manifest that is not an index, an answer that is not a 200, a HEAD and
// an index larger than the bound teach nothing.
func TestOnlyIndexesTeachPlatforms(t *testing.T) {
	big := indexBody() + strings.Repeat(" ", maxIndexBody)
	cases := map[string]struct {
		method, ct, body string
		status           int
	}{
		"image manifest": {http.MethodGet, "application/vnd.oci.image.manifest.v1+json", indexBody(), http.StatusOK},
		"head":           {http.MethodHead, "application/vnd.oci.image.index.v1+json", indexBody(), http.StatusOK},
		"not found":      {http.MethodGet, "application/vnd.oci.image.index.v1+json", indexBody(), http.StatusNotFound},
		"too large":      {http.MethodGet, "application/vnd.oci.image.index.v1+json", big, http.StatusOK},
	}
	for name, c := range cases {
		g := newRig(t, ociRepo("docker", hubUpstream()))
		g.eng.manifest = func(w http.ResponseWriter, r *http.Request, q cache.ManifestRequest) cache.Outcome {
			w.Header().Set("Content-Type", c.ct)
			w.WriteHeader(c.status)
			if r.Method != http.MethodHead {
				io.WriteString(w, c.body)
			}
			return cache.Outcome{Status: c.status}
		}
		g.do(c.method, "/v2/nginx/manifests/latest")
		g.eng.manifest = nil
		g.do(http.MethodGet, "/v2/nginx/manifests/sha256:"+hexARM64)
		if q := g.eng.lastManifest(t); q.Platform != "" {
			t.Errorf("%s: platform %q", name, q.Platform)
		}
	}
}
