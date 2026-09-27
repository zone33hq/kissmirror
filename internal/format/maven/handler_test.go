package maven

import (
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jonhicks/kissmirror/internal/cache"
	"github.com/jonhicks/kissmirror/internal/upstream"
)

// The resolve order of §4.3: .sha256 first; the artifact is verified with
// it, and the checksum file the mirror fetched is the one a client gets.
func TestArtifactVerifiedThroughItsSha256(t *testing.T) {
	g := newRig(t, rigOptions{})
	g.up().publish(lang3Jar, jarBody, "sha256", "sha1")
	g.want(lang3Jar, http.StatusOK, jarBody, cache.Miss)
	if m := g.meta("up", lang3Jar); m.Verified != "sha256" {
		t.Errorf("verified %q, want the sha256 of the .sha256 file", m.Verified)
	}
	if got := g.up().hitsOf(lang3Jar + ".sha1"); got != 0 {
		t.Errorf("the .sha1 was asked %d times; the .sha256 answered", got)
	}
	// The checksum file is served from the store, as the upstream wrote it.
	g.want(lang3Jar+".sha256", http.StatusOK, sha256Of(jarBody), cache.Hit)
	g.want(lang3Jar, http.StatusOK, jarBody, cache.Hit)
	if got := g.up().hitsOf(lang3Jar); got != 1 {
		t.Errorf("the artifact was asked %d times, want 1", got)
	}
	if got := g.up().hitsOf(lang3Jar + ".sha256"); got != 1 {
		t.Errorf("the .sha256 was asked %d times, want 1", got)
	}
}

// Central publishes no .sha256: its 404 moves on to the .sha1.
func TestArtifactVerifiedThroughItsSha1(t *testing.T) {
	g := newRig(t, rigOptions{})
	g.up().publish(lang3Jar, jarBody, "sha1", "md5")
	g.up().put(lang3Jar+".sha1", strings.ToUpper(sha1Of(jarBody))+"  commons-lang3-3.17.0.jar\r\n")
	g.want(lang3Jar, http.StatusOK, jarBody, cache.Miss)
	if m := g.meta("up", lang3Jar); m.Verified != "sha1" {
		t.Errorf("verified %q, want the sha1", m.Verified)
	}
	if m := g.meta("up", lang3Jar); m.Name != "org.apache.commons:commons-lang3" {
		t.Errorf("listed under %q, want groupId:artifactId", m.Name)
	}
	g.want(lang3Jar+".sha1", http.StatusOK, strings.ToUpper(sha1Of(jarBody))+"  commons-lang3-3.17.0.jar\r\n", cache.Hit)
	// The .md5 is a checksum file like the others: fetched once and kept.
	g.want(lang3Jar+".md5", http.StatusOK, computeSum("md5", []byte(jarBody)), cache.Miss)
	g.want(lang3Jar+".md5", http.StatusOK, "", cache.Hit)
	if got := g.up().hitsOf(lang3Jar + ".md5"); got != 1 {
		t.Errorf("the .md5 was asked %d times, want 1", got)
	}
	if n := len(g.eventsWith("no checksum")); n != 0 {
		t.Errorf("%d no-checksum events for a verified artifact", n)
	}
}

// An unreadable .sha256 is no checksum, never a check that passes: the
// .sha1 is asked next.
func TestUnreadableSha256FallsBackToSha1(t *testing.T) {
	g := newRig(t, rigOptions{})
	g.up().publish(lang3Jar, jarBody, "sha1")
	g.up().put(lang3Jar+".sha256", "<html>oops</html>")
	g.want(lang3Jar, http.StatusOK, jarBody, cache.Miss)
	if m := g.meta("up", lang3Jar); m.Verified != "sha1" {
		t.Errorf("verified %q, want the sha1", m.Verified)
	}
}

// An upstream that publishes no checksum: the artifact is stored with no
// hash, and one info event per repo per start names the first such path.
func TestArtifactWithoutChecksum(t *testing.T) {
	g := newRig(t, rigOptions{})
	g.up().publish(lang3Jar, jarBody)
	g.up().publish(lang3Pom, pomBody)
	g.up().put(lang3Dir+"commons-lang3-3.17.0-bad.jar", "x")
	g.up().put(lang3Dir+"commons-lang3-3.17.0-bad.jar.sha1", "garbage")
	g.want(lang3Jar, http.StatusOK, jarBody, cache.Miss)
	if m := g.meta("up", lang3Jar); m.Verified != "" {
		t.Errorf("verified %q, want none", m.Verified)
	}
	g.want(lang3Pom, http.StatusOK, pomBody, cache.Miss)
	g.want(lang3Dir+"commons-lang3-3.17.0-bad.jar", http.StatusOK, "x", cache.Miss)
	evs := g.eventsWith("no checksum")
	if len(evs) != 1 || !strings.Contains(evs[0], lang3Jar) {
		t.Fatalf("events %q, want one naming %s", evs, lang3Jar)
	}
	// Both files were asked before the artifact, each once.
	for _, p := range []string{lang3Jar + ".sha256", lang3Jar + ".sha1", lang3Jar} {
		if got := g.up().hitsOf(p); got != 1 {
			t.Errorf("%s asked %d times, want 1", p, got)
		}
	}
	// A path that does not exist raises nothing.
	g.restart()
	g.want(lang3Dir+"commons-lang3-3.17.0-none.jar", http.StatusNotFound, "", cache.NotFound)
	if evs := g.eventsWith("no checksum"); len(evs) != 1 {
		t.Errorf("events %q after a 404, want the first one alone", evs)
	}
	// After a restart the next such artifact raises one again.
	g.up().publish(lang3Dir+"commons-lang3-3.17.0-tests.jar", "tests")
	g.want(lang3Dir+"commons-lang3-3.17.0-tests.jar", http.StatusOK, "tests", cache.Miss)
	if evs := g.eventsWith("no checksum"); len(evs) != 2 {
		t.Errorf("events %q after a restart, want two", evs)
	}
}

// A mismatch answers 502 (or a broken transfer), stores nothing, counts,
// and warns. The good copy, once stored, keeps serving whatever the
// upstream holds after (acceptance 2).
func TestArtifactMismatchIsRefused(t *testing.T) {
	g := newRig(t, rigOptions{})
	g.up().publish(lang3Jar, jarBody, "sha1")
	tampered := []byte(jarBody)
	tampered[len(tampered)-1] ^= 1
	g.up().put(lang3Jar, string(tampered))
	if !g.refused(lang3Jar) {
		t.Fatal("a tampered artifact was served whole")
	}
	if g.held("up", lang3Jar) {
		t.Fatal("a tampered artifact was stored")
	}
	if got := g.metric(`kissmirror_hash_mismatch_total{repo="maven",upstream="up"}`); len(got) != 1 || !strings.HasSuffix(got[0], " 1") {
		t.Errorf("hash mismatch metric %q", got)
	}
	if evs := g.eventsWith("hash mismatch"); len(evs) != 1 {
		t.Errorf("events %q, want one hash mismatch", evs)
	}
	g.up().put(lang3Jar, jarBody)
	g.want(lang3Jar, http.StatusOK, jarBody, cache.Miss)
	g.up().put(lang3Jar, string(tampered))
	g.want(lang3Jar, http.StatusOK, jarBody, cache.Hit)
}

func TestArtifactNotFound(t *testing.T) {
	g := newRig(t, rigOptions{})
	g.want(lang3Jar, http.StatusNotFound, "", cache.NotFound)
	if keys := g.keys(); len(keys) != 0 {
		t.Errorf("stored %q for a 404", keys)
	}
}

func TestArtifactUpstreamDown(t *testing.T) {
	g := newRig(t, rigOptions{})
	g.up().publish(lang3Jar, jarBody, "sha1")
	g.up().setDown(true)
	g.want(lang3Jar, http.StatusBadGateway, "", cache.Failed)
	g.up().setDown(false)
	g.want(lang3Jar, http.StatusOK, jarBody, cache.Miss)
	g.up().setDown(true)
	g.want(lang3Jar, http.StatusOK, jarBody, cache.Hit)
}

// A HEAD for an artifact not held is proxied; the checksum file is kept.
func TestArtifactHeadOnMiss(t *testing.T) {
	g := newRig(t, rigOptions{})
	g.up().publish(lang3Jar, jarBody, "sha1")
	resp, _ := g.do(http.MethodHead, lang3Jar)
	g.settle()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("HEAD: %d", resp.StatusCode)
	}
	if g.held("up", lang3Jar) {
		t.Error("a HEAD stored the artifact")
	}
	if !g.held("up", lang3Jar+".sha1") {
		t.Error("the checksum file was not kept")
	}
}

// The Gradle Plugin Portal answers some artifacts and their .sha256 with a
// 303 to a host of its file_hosts (§4.3): the engine follows it.
func TestPluginPortalRedirect(t *testing.T) {
	files := newUpstream(t, "/")
	plugin := "org/example/greeting/org.example.greeting.gradle.plugin/1.0/org.example.greeting.gradle.plugin-1.0.pom"
	impl := "org/example/greeting-plugin/1.0/greeting-plugin-1.0.jar"
	implBody := "PK plugin"
	g := newRig(t, rigOptions{fileHosts: map[string][]string{"up": {"127.0.0.1"}}})
	g.up().publish(plugin, "<project/>", "sha1")
	hashed := "org/example/greeting-plugin/1.0/" + sha256Of(implBody) + "/greeting-plugin-1.0.jar"
	files.put(hashed, implBody)
	files.put(hashed+".sha256", sha256Of(implBody))
	g.up().redirect(impl, files.URL+"/"+hashed)
	g.up().redirect(impl+".sha256", files.URL+"/"+hashed+".sha256")
	g.up().put(impl+".sha1", sha1Of(implBody))
	g.want(plugin, http.StatusOK, "<project/>", cache.Miss)
	g.want(impl, http.StatusOK, implBody, cache.Miss)
	if m := g.meta("up", impl); m.Verified != "sha256" {
		t.Errorf("verified %q, want the redirected .sha256", m.Verified)
	}
	g.want(impl+".sha256", http.StatusOK, sha256Of(implBody), cache.Hit)
	if files.hitsOf(hashed) != 1 {
		t.Errorf("the redirected artifact was asked %d times", files.hitsOf(hashed))
	}
}

// Metadata is revalidated every ttl with a max-age of the ttl, and its
// checksum files are computed from the bytes held, never fetched (§4.2).
func TestMetadataAndItsComputedChecksums(t *testing.T) {
	g := newRig(t, rigOptions{})
	g.up().put(lang3Meta, metaG1)
	g.up().put(lang3Meta+".sha1", "0000000000000000000000000000000000000000")
	resp := g.want(lang3Meta, http.StatusOK, metaG1, cache.Miss)
	if cc := resp.Header.Get("Cache-Control"); cc != "max-age=600" {
		t.Errorf("Cache-Control %q, want max-age=600", cc)
	}
	for _, algo := range sumAlgos {
		resp := g.want(lang3Meta+"."+algo, http.StatusOK, computeSum(algo, []byte(metaG1)), cache.Hit)
		if cc := resp.Header.Get("Cache-Control"); cc != "max-age=600" {
			t.Errorf("%s: Cache-Control %q", algo, cc)
		}
		if g.up().hitsOf(lang3Meta+"."+algo) != 0 {
			t.Errorf("the upstream was asked for the metadata's %s", algo)
		}
	}
	// The upstream publishes g2; within the ttl the pair is still g1's.
	g.up().put(lang3Meta, metaG2)
	g.want(lang3Meta, http.StatusOK, metaG1, cache.Hit)
	g.want(lang3Meta+".sha1", http.StatusOK, computeSum("sha1", []byte(metaG1)), cache.Hit)
	// Past the ttl, the checksum request revalidates the metadata, and the
	// metadata then served is the one the checksum was computed over.
	g.clock.advance(11 * time.Minute)
	g.want(lang3Meta+".sha256", http.StatusOK, computeSum("sha256", []byte(metaG2)), cache.Miss)
	g.want(lang3Meta, http.StatusOK, metaG2, cache.Hit)
	if n := g.up().hitsOf(lang3Meta); n != 2 {
		t.Errorf("the metadata was asked %d times, want 2", n)
	}
	// HEAD carries the length and no body.
	resp, body := g.do(http.MethodHead, lang3Meta+".md5")
	if resp.StatusCode != http.StatusOK || body != "" || resp.ContentLength != 32 {
		t.Errorf("HEAD: %d, %q, length %d", resp.StatusCode, body, resp.ContentLength)
	}
}

// A computed checksum is over the whole file the mirror holds, streamed
// rather than read into memory (§4.2), and only for a metadata-sized file:
// one of up to upstream.MaxPage bytes gets its digest, a larger one a 502,
// without being read, while the file itself is still served whole.
func TestMetadataChecksumOfALargeFile(t *testing.T) {
	g := newRig(t, rigOptions{})
	fits := strings.Repeat("x", upstream.MaxPage)
	g.up().put(lang3Meta, fits)
	g.want(lang3Meta, http.StatusOK, "", cache.Miss)
	g.want(lang3Meta+".sha256", http.StatusOK, computeSum("sha256", []byte(fits)), cache.Hit)
	fits = ""
	other := "org/other/lib/maven-metadata.xml"
	g.up().put(other, strings.Repeat("x", upstream.MaxPage+1))
	g.want(other, http.StatusOK, "", cache.Miss)
	if m := g.meta("up", other); m.Size != upstream.MaxPage+1 {
		t.Fatalf("stored %d bytes, want %d", m.Size, upstream.MaxPage+1)
	}
	for _, algo := range []string{"sha1", "sha256"} {
		resp := g.want(other+"."+algo, http.StatusBadGateway, "", cache.Failed)
		if cc := resp.Header.Get("Cache-Control"); cc != "" {
			t.Errorf("a 502 went out with Cache-Control %q", cc)
		}
	}
}

func TestMetadataChecksumOfMissingMetadata(t *testing.T) {
	g := newRig(t, rigOptions{})
	g.want(lang3Meta+".sha1", http.StatusNotFound, "", cache.NotFound)
	g.want(lang3Meta, http.StatusNotFound, "", cache.NotFound)
	if n := g.up().hitsOf(lang3Meta); n != 1 {
		t.Errorf("the metadata was asked %d times, want 1 (the 404 is remembered)", n)
	}
}

// Stale metadata is served while the upstream is down, and so is its
// checksum; an error carries no max-age.
func TestMetadataStaleWhileDown(t *testing.T) {
	g := newRig(t, rigOptions{})
	g.up().put(lang3Meta, metaG1)
	g.want(lang3Meta, http.StatusOK, metaG1, cache.Miss)
	g.clock.advance(time.Hour)
	g.up().setDown(true)
	g.want(lang3Meta, http.StatusOK, metaG1, cache.Stale)
	g.want(lang3Meta+".sha1", http.StatusOK, computeSum("sha1", []byte(metaG1)), cache.Stale)
	resp := g.want("org/other/lib/maven-metadata.xml", http.StatusBadGateway, "", cache.Failed)
	if cc := resp.Header.Get("Cache-Control"); cc != "" {
		t.Errorf("an error went out with Cache-Control %q", cc)
	}
	resp = g.want("org/other/lib/maven-metadata.xml.sha1", http.StatusBadGateway, "", cache.Failed)
	if cc := resp.Header.Get("Cache-Control"); cc != "" {
		t.Errorf("an error went out with Cache-Control %q", cc)
	}
}

// With a ttl of 0 every metadata request revalidates: a version published
// upstream is seen at once (the maven-push row).
func TestMetadataTTLZero(t *testing.T) {
	g := newRig(t, rigOptions{ttl: -1})
	g.up().put(lang3Meta, metaG1)
	resp := g.want(lang3Meta, http.StatusOK, metaG1, cache.Miss)
	if cc := resp.Header.Get("Cache-Control"); cc != "max-age=0" {
		t.Errorf("Cache-Control %q, want max-age=0", cc)
	}
	g.up().put(lang3Meta, metaG2)
	g.want(lang3Meta, http.StatusOK, metaG2, cache.Miss)
	g.want(lang3Meta+".sha1", http.StatusOK, computeSum("sha1", []byte(metaG2)), cache.Hit)
}

// Directories are proxied, never stored: with and without their slash,
// whatever their name looks like (§4.1).
func TestListingsAreProxied(t *testing.T) {
	g := newRig(t, rigOptions{})
	for _, p := range []string{"", "org/apache/commons/commons-lang3/", "org/apache/commons/commons-lang3",
		"com/google/guava/guava/31.1-jre", "com/google/guava/guava/31.1-jre/", "javax/inject/javax.inject"} {
		g.up().put(p, "<html>listing</html>")
		g.want(p, http.StatusOK, "<html>listing</html>", cache.Passthrough)
	}
	if keys := g.keys(); len(keys) != 0 {
		t.Errorf("stored %q", keys)
	}
	// The guava directory asked without its slash stored nothing, so its
	// artifacts can be stored.
	jar := "com/google/guava/guava/31.1-jre/guava-31.1-jre.jar"
	g.up().publish(jar, "guava", "sha1")
	g.want(jar, http.StatusOK, "guava", cache.Miss)
	g.want(jar, http.StatusOK, "guava", cache.Hit)
}

// Other-class files are revalidated as raw objects.
func TestOtherFilesAreRaw(t *testing.T) {
	g := newRig(t, rigOptions{})
	g.up().put("archetype-catalog.xml", "<catalog/>")
	g.up().put(".meta/prefixes.txt", "/org/apache\n")
	g.want("archetype-catalog.xml", http.StatusOK, "<catalog/>", cache.Miss)
	g.want("archetype-catalog.xml", http.StatusOK, "<catalog/>", cache.Hit)
	g.want(".meta/prefixes.txt", http.StatusOK, "/org/apache\n", cache.Miss)
	if m := g.meta("up", ".meta/prefixes.txt"); m.Kind != "raw" {
		t.Errorf("kind %q, want raw", m.Kind)
	}
}

// Maven 4's .meta/prefixes.txt has checksum files computed like the
// metadata's (§4.2): Central publishes none beside it and sends its digests
// in headers the mirror does not forward, so the mirror answers them from
// the bytes it holds, and never asks the upstream for them.
func TestPrefixesChecksumsAreComputed(t *testing.T) {
	g := newRig(t, rigOptions{})
	const prefixes = ".meta/prefixes.txt"
	g.up().put(prefixes, "## repository-prefixes/2.0\n/org/apache\n")
	g.up().put(prefixes+".sha1", "0000000000000000000000000000000000000000")
	for _, algo := range sumAlgos {
		if l := classify(prefixes + "." + algo); l.class != classMetadataSum || l.algo != algo {
			t.Errorf("classify(%s.%s) = %s %q", prefixes, algo, l.class, l.algo)
		}
	}
	// The checksum asked first fetches the file itself, as the file's own
	// request would.
	resp := g.want(prefixes+".sha1", http.StatusOK, computeSum("sha1", []byte("## repository-prefixes/2.0\n/org/apache\n")), cache.Miss)
	if cc := resp.Header.Get("Cache-Control"); cc != "max-age=600" {
		t.Errorf("Cache-Control %q, want max-age=600", cc)
	}
	resp = g.want(prefixes, http.StatusOK, "## repository-prefixes/2.0\n/org/apache\n", cache.Hit)
	if cc := resp.Header.Get("Cache-Control"); cc != "max-age=600" {
		t.Errorf("prefixes.txt: Cache-Control %q, want max-age=600", cc)
	}
	for _, algo := range sumAlgos {
		g.want(prefixes+"."+algo, http.StatusOK, computeSum(algo, []byte("## repository-prefixes/2.0\n/org/apache\n")), cache.Hit)
		if g.up().hitsOf(prefixes+"."+algo) != 0 {
			t.Errorf("the upstream was asked for %s.%s", prefixes, algo)
		}
	}
	if m := g.meta("up", prefixes); m.Kind != "raw" {
		t.Errorf("kind %q, want raw", m.Kind)
	}
	if keys := g.keys(); len(keys) != 1 {
		t.Errorf("stored %q, want the file alone", keys)
	}
	// Past the ttl the checksum and the file agree on the new bytes.
	g.up().put(prefixes, "## repository-prefixes/2.0\n/org/apache\n/com/google\n")
	g.clock.advance(11 * time.Minute)
	g.want(prefixes+".sha256", http.StatusOK, computeSum("sha256", []byte("## repository-prefixes/2.0\n/org/apache\n/com/google\n")), cache.Miss)
	g.want(prefixes, http.StatusOK, "## repository-prefixes/2.0\n/org/apache\n/com/google\n", cache.Hit)
	// A checksum of the file where Maven does not look for it is not
	// computed: only the root's .meta directory holds the prefixes.
	if l := classify("org/.meta/prefixes.txt.sha1"); l.class == classMetadataSum {
		t.Errorf("org/.meta/prefixes.txt.sha1 classed as a computed checksum")
	}
}

// .meta/prefixes.txt describes one upstream, not the repo (§4.2): on a
// repo with several upstreams, or with a pin, it answers 404, and so do its
// checksums, without asking any upstream. Maven 4 then does not filter the
// paths it asks for, and a company group pinned before Central resolves.
func TestPrefixesOfOneUpstreamOnly(t *testing.T) {
	const prefixes = ".meta/prefixes.txt"
	for name, o := range map[string]rigOptions{
		"two upstreams": {upstreams: []string{"company", "central"}},
		"a pin":         {upstreams: []string{"central"}, names: map[string][]string{"central": {"org/*"}}},
	} {
		t.Run(name, func(t *testing.T) {
			g := newRig(t, o)
			for _, up := range g.ups {
				up.put(prefixes, "## repository-prefixes/2.0\n/org/apache\n")
			}
			for _, p := range []string{prefixes, prefixes + ".sha1", prefixes + ".sha256"} {
				g.want(p, http.StatusNotFound, "", cache.NotFound)
				resp, _ := g.do(http.MethodHead, p)
				if resp.StatusCode != http.StatusNotFound {
					t.Errorf("HEAD %s: %d, want 404", p, resp.StatusCode)
				}
			}
			for n, up := range g.ups {
				if asked := up.asked(); len(asked) != 0 {
					t.Errorf("%s was asked for %q", n, asked)
				}
			}
			if keys := g.keys(); len(keys) != 0 {
				t.Errorf("stored %q", keys)
			}
		})
	}
}

// Snapshots (§4.1): a timestamped file is an artifact, verified and
// immutable; a plain -SNAPSHOT file is revalidated as raw.
func TestSnapshots(t *testing.T) {
	g := newRig(t, rigOptions{})
	dir := "com/acme/widget/1.0-SNAPSHOT/"
	ts := dir + "widget-1.0-20260926.101500-3.jar"
	plain := dir + "widget-1.0-SNAPSHOT.jar"
	g.up().put(dir+"maven-metadata.xml", "<metadata><versioning><snapshot><timestamp>20260926.101500</timestamp><buildNumber>3</buildNumber></snapshot></versioning></metadata>")
	g.up().publish(ts, "build 3", "sha1")
	g.up().publish(plain, "build 3", "sha1")
	g.want(dir+"maven-metadata.xml", http.StatusOK, "", cache.Miss)
	g.want(ts, http.StatusOK, "build 3", cache.Miss)
	if m := g.meta("up", ts); m.Verified != "sha1" || m.Kind != "file" {
		t.Errorf("timestamped: kind %q, verified %q", m.Kind, m.Verified)
	}
	g.want(plain, http.StatusOK, "build 3", cache.Miss)
	if m := g.meta("up", plain); m.Kind != "raw" || m.Name != "com.acme:widget" {
		t.Errorf("plain: kind %q, name %q", m.Kind, m.Name)
	}
	// A new deploy: the plain file changes, and is seen once the ttl passed.
	g.up().publish(plain, "build 4", "sha1")
	g.clock.advance(11 * time.Minute)
	g.want(plain, http.StatusOK, "build 4", cache.Miss)
	g.want(plain+".sha1", http.StatusOK, sha1Of("build 4"), cache.Miss)
}

// Pins by group path (§5.3): a com/acme path is asked from the company
// upstream only, even while it is down; Central never sees it.
func TestPinsByGroupPath(t *testing.T) {
	g := newRig(t, rigOptions{
		upstreams: []string{"company", "central"},
		names:     map[string][]string{"company": {"com/acme/*"}},
	})
	acme := "com/acme/widget/1.0/widget-1.0.jar"
	g.up("company").publish(acme, "private", "sha1")
	g.up("central").publish(acme, "public impostor", "sha1")
	g.up("central").publish(lang3Jar, jarBody, "sha1")
	g.want(acme, http.StatusOK, "private", cache.Miss)
	g.want(lang3Jar, http.StatusOK, jarBody, cache.Miss)
	if m := g.meta("company", acme); m.Name != acme {
		t.Errorf("a path-pinned file is listed under %q, want its path", m.Name)
	}
	if m := g.meta("central", lang3Jar); m.Name != "org.apache.commons:commons-lang3" {
		t.Errorf("listed under %q", m.Name)
	}
	g.up("company").setDown(true)
	other := "com/acme/gadget/2.0/gadget-2.0.jar"
	g.up("central").publish(other, "public", "sha1")
	g.want(other, http.StatusBadGateway, "", cache.Failed)
	g.want(other+".sha1", http.StatusBadGateway, "", cache.Failed)
	g.want("com/acme/gadget/maven-metadata.xml", http.StatusBadGateway, "", cache.Failed)
	g.want("com/acme/gadget/maven-metadata.xml.sha1", http.StatusBadGateway, "", cache.Failed)
	g.want("com/acme/gadget/", http.StatusBadGateway, "", cache.Failed)
	for _, p := range g.up("central").asked() {
		if strings.HasPrefix(p, "com/acme") {
			t.Errorf("central was asked for %s", p)
		}
	}
	// The company upstream is never asked for anything else.
	for _, p := range g.up("company").asked() {
		if !strings.HasPrefix(p, "com/acme") {
			t.Errorf("company was asked for %s", p)
		}
	}
}

// A listing is pinned as the directory it names (§5.3): the group's own
// directory, asked with or without its slash, and a file beside it that
// fits no layout, go to the pinned upstream, never to Central.
func TestPinnedGroupListings(t *testing.T) {
	g := newRig(t, rigOptions{
		upstreams: []string{"company", "central"},
		names:     map[string][]string{"company": {"com/acme/*"}},
	})
	for _, p := range []string{"com/acme", "com/acme/", "com/acme.sha1", "com/acme.md5", "com/acme.asc", "com/acme/widget"} {
		g.up("company").put(p, "company listing")
		g.up("central").put(p, "central listing")
		g.want(p, http.StatusOK, "company listing", cache.Passthrough)
	}
	for _, p := range g.up("central").asked() {
		if strings.HasPrefix(p, "com/acme") {
			t.Errorf("central was asked for %s", p)
		}
	}
	// Other listings are Central's, the company's own group's parent too.
	for _, p := range []string{"", "com/", "com", "org/apache"} {
		g.up("central").put(p, "central listing")
		g.want(p, http.StatusOK, "central listing", cache.Passthrough)
	}
}

// Several open upstreams: the first that has the path serves it (§2).
func TestFirstUpstreamThatHasThePath(t *testing.T) {
	g := newRig(t, rigOptions{upstreams: []string{"first", "second"}})
	// Only the second has it.
	g.up("second").publish(lang3Jar, jarBody, "sha1")
	g.want(lang3Jar, http.StatusOK, jarBody, cache.Miss)
	if !g.held("second", lang3Jar) || !g.held("second", lang3Jar+".sha1") {
		t.Errorf("held %q", g.keys())
	}
	g.want(lang3Jar+".sha1", http.StatusOK, sha1Of(jarBody), cache.Hit)
	// The first has an artifact without a checksum file, the second the
	// same path with one: the first serves it, unverified.
	g.up("first").publish(lang3Pom, pomBody)
	g.up("second").publish(lang3Pom, "<project>impostor</project>", "sha1")
	g.want(lang3Pom, http.StatusOK, pomBody, cache.Hit)
	if g.up("second").hitsOf(lang3Pom) != 0 {
		t.Error("the second upstream was asked for a path the first has")
	}
	if evs := g.eventsWith("no checksum"); len(evs) != 1 {
		t.Errorf("events %q, want one", evs)
	}
	// Nobody has it: 404.
	g.want(lang3Dir+"commons-lang3-3.17.0-none.jar", http.StatusNotFound, "", cache.NotFound)
	// A checksum file only the second has.
	g.up("second").put(lang3Jar+".md5", "abc")
	g.want(lang3Jar+".md5", http.StatusOK, "abc", cache.Miss)
	// The first fails: the search stops there.
	g.up("first").setDown(true)
	g.up("second").publish(lang3Dir+"commons-lang3-3.17.0-tests.jar", "t", "sha1")
	g.want(lang3Dir+"commons-lang3-3.17.0-tests.jar", http.StatusBadGateway, "", cache.Failed)
	g.want(lang3Dir+"commons-lang3-3.17.0-tests.jar.sha1", http.StatusBadGateway, "", cache.Failed)
}

// A checksum file comes from the upstream that serves its artifact (§4.3):
// the client's check then sees what the mirror verified against, never a
// checksum of another upstream's bytes.
func TestChecksumFromTheArtifactsUpstream(t *testing.T) {
	g := newRig(t, rigOptions{upstreams: []string{"first", "second"}})
	g.up("first").publish(lang3Jar, jarBody, "sha1")
	g.up("second").publish(lang3Jar, "other bytes", "sha256", "sha1", "md5")
	// Held: the first serves the jar, and has no .sha256 or .md5.
	g.want(lang3Jar, http.StatusOK, jarBody, cache.Miss)
	g.want(lang3Jar+".sha256", http.StatusNotFound, "", cache.NotFound)
	g.want(lang3Jar+".md5", http.StatusNotFound, "", cache.NotFound)
	g.want(lang3Jar+".sha1", http.StatusOK, sha1Of(jarBody), cache.Hit)
	// Asked before the artifact: the upstream that will fill it answers.
	g.up("first").publish(lang3Pom, pomBody, "sha1")
	g.up("second").publish(lang3Pom, "<project>other</project>", "sha256", "md5")
	g.want(lang3Pom+".md5", http.StatusNotFound, "", cache.NotFound)
	g.want(lang3Pom+".sha256", http.StatusNotFound, "", cache.NotFound)
	g.want(lang3Pom, http.StatusOK, pomBody, cache.Miss)
	// An artifact the first upstream publishes without a checksum file is
	// its to fill too, and so are the files beside it.
	nosum := lang3Dir + "commons-lang3-3.17.0-sources.jar"
	g.up("first").publish(nosum, "sources")
	g.up("second").publish(nosum, "other sources", "sha1")
	g.want(nosum+".sha1", http.StatusNotFound, "", cache.NotFound)
	g.want(nosum, http.StatusOK, "sources", cache.Hit)
	for _, p := range []string{lang3Jar + ".sha256", lang3Jar + ".md5", lang3Pom + ".md5", lang3Pom + ".sha256", nosum + ".sha1"} {
		if g.held("second", p) {
			t.Errorf("%s was fetched from the second upstream", p)
		}
	}
	// No upstream before the last has the artifact: the last is asked, as
	// the artifact's own request asks it.
	none := lang3Dir + "commons-lang3-3.17.0-none.jar"
	g.up("second").put(none+".md5", "abc")
	g.want(none+".md5", http.StatusOK, "abc", cache.Miss)
	if g.up("first").hitsOf(none) != 1 {
		t.Errorf("the first upstream was asked %d times for the artifact, want 1", g.up("first").hitsOf(none))
	}
}

// The deny list matches the path and the groupId:artifactId (§5.3).
func TestDenyList(t *testing.T) {
	g := newRig(t, rigOptions{deny: []string{"org.example:bad-lib", "com/evil/*"}})
	bad := "org/example/bad-lib/1.0/bad-lib-1.0.jar"
	evil := "com/evil/thing/1.0/thing-1.0.jar"
	g.up().publish(bad, "bad", "sha1")
	g.up().publish(evil, "evil", "sha1")
	g.up().put("com/evil/thing/maven-metadata.xml", "<metadata/>")
	for _, p := range []string{bad, bad + ".sha1", evil, evil + ".sha1", "com/evil/thing/maven-metadata.xml",
		"com/evil/thing/maven-metadata.xml.sha1", "com/evil/thing/", "org/example/bad-lib/1.0-SNAPSHOT/bad-lib-1.0-SNAPSHOT.jar"} {
		g.want(p, http.StatusForbidden, "", cache.Refused)
	}
	if asked := g.up().asked(); len(asked) != 0 {
		t.Errorf("the upstream was asked for %q", asked)
	}
}

func TestMethodsAndBadPaths(t *testing.T) {
	g := newRig(t, rigOptions{})
	resp, body := g.do(http.MethodPut, lang3Jar)
	if resp.StatusCode != http.StatusMethodNotAllowed || resp.Header.Get("Allow") != "GET, HEAD" || !strings.Contains(body, "read-only") {
		t.Errorf("PUT: %d, Allow %q, %q", resp.StatusCode, resp.Header.Get("Allow"), body)
	}
	resp, _ = g.do(http.MethodOptions, lang3Jar)
	if resp.StatusCode != http.StatusMethodNotAllowed {
		t.Errorf("OPTIONS: %d", resp.StatusCode)
	}
	for _, p := range []string{"org//apache/x.jar", "org/%2e%2e/x.jar", "org/a%00b/x.jar"} {
		resp, _ := g.get(p)
		if resp.StatusCode != http.StatusBadRequest {
			t.Errorf("GET %s: %d, want 400", p, resp.StatusCode)
		}
	}
	if asked := g.up().asked(); len(asked) != 0 {
		t.Errorf("the upstream was asked for %q", asked)
	}
}

// A hit goes out of the store with Range support and the immutable
// Cache-Control of a file.
func TestArtifactHitHeaders(t *testing.T) {
	g := newRig(t, rigOptions{})
	g.up().publish(lang3Jar, jarBody, "sha1")
	g.want(lang3Jar, http.StatusOK, jarBody, cache.Miss)
	resp, body := g.get(lang3Jar, "Range", "bytes=0-1")
	if resp.StatusCode != http.StatusPartialContent || body != "PK" {
		t.Errorf("Range: %d %q", resp.StatusCode, body)
	}
	if cc := resp.Header.Get("Cache-Control"); !strings.Contains(cc, "immutable") {
		t.Errorf("Cache-Control %q", cc)
	}
}

// Requests are counted once each.
func TestRecordedOnce(t *testing.T) {
	g := newRig(t, rigOptions{})
	g.up().publish(lang3Jar, jarBody, "sha1")
	g.up().put(lang3Meta, metaG1)
	for _, p := range []string{lang3Jar, lang3Meta, lang3Meta + ".sha1", "org/", "nothing.txt"} {
		g.get(p)
		if got := g.recorded(p); len(got) != 1 {
			t.Errorf("%s recorded %d times: %+v", p, len(got), got)
		}
	}
	if got := g.recorded(lang3Meta + ".sha1"); len(got) == 1 && (got[0].Result != cache.Hit || got[0].Upstream != "up") {
		t.Errorf("metadata checksum recorded as %+v", got[0])
	}
}

// Many made-up artifact paths without a checksum raise one event, and the
// memory of the events stays bounded.
func TestEventsBounded(t *testing.T) {
	o := newOnceEvents(nil, time.Now)
	if o.add("k", "info", "r", "u", "x") {
		t.Error("an event was raised with nowhere to go")
	}
	g := newRig(t, rigOptions{})
	for i := range maxSeenEvents + 10 {
		g.fmt.events.add(strings.Repeat("k", i%7)+string(rune('a'+i%26))+strings.Repeat("x", i), "info", "maven", "up", "e")
	}
	g.fmt.events.mu.Lock()
	n := len(g.fmt.events.seen)
	g.fmt.events.mu.Unlock()
	if n > maxSeenEvents {
		t.Errorf("%d keys remembered", n)
	}
}

// The sidecar of every stored checksum file and artifact names the package.
func TestStoredNames(t *testing.T) {
	g := newRig(t, rigOptions{})
	g.up().publish(lang3Jar, jarBody, "sha1")
	g.want(lang3Jar, http.StatusOK, "", cache.Miss)
	want := []string{"up:" + lang3Jar, "up:" + lang3Jar + ".sha1"}
	if got := g.keys(); !slices.Equal(got, want) {
		t.Fatalf("keys %q, want %q", got, want)
	}
	for _, k := range []string{lang3Jar, lang3Jar + ".sha1"} {
		if m := g.meta("up", k); m.Name != "org.apache.commons:commons-lang3" {
			t.Errorf("%s: name %q", k, m.Name)
		}
	}
}
