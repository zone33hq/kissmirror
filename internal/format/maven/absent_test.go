package maven

import (
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/jonhicks/kissmirror/internal/cache"
)

// A file the upstream does not have is asked once per not_found_ttl: a
// second build asks the upstream nothing (§8.2), whether its client asks
// with a GET or, as Gradle does for a plugin marker's .jar, with a HEAD.
func TestNotFoundIsRemembered(t *testing.T) {
	g := newRig(t, rigOptions{})
	marker := "org/example/greeting/org.example.greeting.gradle.plugin/1.0/org.example.greeting.gradle.plugin-1.0.jar"
	module := lang3Dir + "commons-lang3-3.17.0.module"
	for i := 0; i < 2; i++ {
		resp, _ := g.do(http.MethodHead, marker)
		if resp.StatusCode != http.StatusNotFound {
			t.Fatalf("HEAD %d: %d", i, resp.StatusCode)
		}
		g.want(module, http.StatusNotFound, "", cache.NotFound)
		g.want(module+".sha1", http.StatusNotFound, "", cache.NotFound)
	}
	for _, p := range []string{marker, marker + ".sha256", marker + ".sha1", module, module + ".sha256", module + ".sha1"} {
		if n := g.up().hitsOf(p); n != 1 {
			t.Errorf("%s asked %d times, want 1", p, n)
		}
	}
	// Published since: it is found once the not_found_ttl (a minute in the
	// rig) is over, not before.
	g.up().publish(module, "{}", "sha1")
	g.want(module, http.StatusNotFound, "", cache.NotFound)
	g.clock.advance(2 * time.Minute)
	g.want(module, http.StatusOK, "{}", cache.Miss)
	g.want(module+".sha1", http.StatusOK, sha1Of("{}"), cache.Hit)
}

// With several upstreams, a 404 is remembered for the upstream that gave
// it: the next one is asked, and remembered in turn.
func TestNotFoundIsRememberedPerUpstream(t *testing.T) {
	g := newRig(t, rigOptions{upstreams: []string{"first", "second"}})
	g.up("second").publish(lang3Jar, jarBody, "sha1")
	g.want(lang3Jar, http.StatusOK, jarBody, cache.Miss)
	none := lang3Dir + "commons-lang3-3.17.0-none.jar"
	g.want(none, http.StatusNotFound, "", cache.NotFound)
	g.want(none, http.StatusNotFound, "", cache.NotFound)
	for _, u := range []string{"first", "second"} {
		if n := g.up(u).hitsOf(none); n != 1 {
			t.Errorf("%s asked %d times, want 1", u, n)
		}
	}
	// A path only the second has, asked while the first said 404 recently,
	// goes straight to the second.
	g.clock.advance(2 * time.Minute)
	g.up("second").publish(none, "late", "sha1")
	g.want(none, http.StatusOK, "late", cache.Miss)
}

// The memory is an LRU of maxAbsent entries: made-up paths cannot grow it.
func TestAbsentBounded(t *testing.T) {
	a := newAbsent()
	now := time.Now()
	for i := range maxAbsent + 100 {
		a.put(absentKey{"r", "u", strconv.Itoa(i)}, now)
	}
	if n := a.len(); n != maxAbsent {
		t.Errorf("%d entries, want %d", n, maxAbsent)
	}
	if a.fresh(absentKey{"r", "u", "0"}, time.Minute, now) {
		t.Error("the oldest entry was kept")
	}
	if !a.fresh(absentKey{"r", "u", strconv.Itoa(maxAbsent + 99)}, time.Minute, now) {
		t.Error("the newest entry was dropped")
	}
	if a.fresh(absentKey{"r", "u", strconv.Itoa(maxAbsent + 99)}, time.Minute, now.Add(time.Minute)) {
		t.Error("an entry outlived its ttl")
	}
	if n := a.len(); n != maxAbsent-1 {
		t.Errorf("%d entries after an expiry, want %d", n, maxAbsent-1)
	}
}

// The memory saves requests, and never decides that an artifact goes
// unverified (§4.3): a checksum file remembered as absent, published since,
// is asked again before the artifact is stored without a checksum. So a
// client that asks for the .sha1 of a version not yet released cannot turn
// off the check of that version's first fill.
func TestRememberedChecksum404IsAskedAgain(t *testing.T) {
	g := newRig(t, rigOptions{})
	g.want(lang3Jar+".sha1", http.StatusNotFound, "", cache.NotFound)
	g.up().publish(lang3Jar, jarBody, "sha1")
	tampered := []byte(jarBody)
	tampered[len(tampered)-1] ^= 1
	g.up().put(lang3Jar, string(tampered))
	if !g.refused(lang3Jar) {
		t.Fatal("a tampered artifact was served whole")
	}
	if g.held("up", lang3Jar) {
		t.Fatalf("a tampered artifact was stored: %+v", g.meta("up", lang3Jar))
	}
	if evs := g.eventsWith("no checksum"); len(evs) != 0 {
		t.Errorf("events %q, want none", evs)
	}
	// The good bytes are stored, verified through the .sha1 asked again.
	g.up().put(lang3Jar, jarBody)
	g.want(lang3Jar, http.StatusOK, jarBody, cache.Miss)
	if m := g.meta("up", lang3Jar); m.Verified != "sha1" {
		t.Errorf("verified %q, want the sha1", m.Verified)
	}
	// Central's .sha256, never published, is asked again only while no
	// checksum was found: once per fill here, not per checksum request.
	if n := g.up().hitsOf(lang3Jar + ".sha256"); n != 1 {
		t.Errorf("the .sha256 was asked %d times, want 1", n)
	}
}

// A checksum file the upstream does not publish beside an artifact the
// mirror holds is asked of the upstream once per not_found_ttl, not once
// per request (§4.3, §8.2): a client that asks for every algorithm, or a
// loop, must not reach the upstream through the held artifact. With two
// upstreams too, where the artifact's upstream answers for its files.
func TestMissingChecksumBesideAHeldArtifactIsRemembered(t *testing.T) {
	for _, ups := range [][]string{nil, {"first", "second"}} {
		g := newRig(t, rigOptions{upstreams: ups})
		name := "up"
		if ups != nil {
			name = "first"
		}
		g.up(name).publish(lang3Jar, jarBody, "sha1")
		g.want(lang3Jar, http.StatusOK, jarBody, cache.Miss)
		for i := 0; i < 3; i++ {
			g.want(lang3Jar+".sha512", http.StatusNotFound, "", cache.NotFound)
			g.want(lang3Jar+".sha256", http.StatusNotFound, "", cache.NotFound)
		}
		for _, p := range []string{lang3Jar + ".sha512", lang3Jar + ".sha256"} {
			if n := g.up(name).hitsOf(p); n > 1 {
				t.Errorf("%v: %s was asked of the upstream %d times, want at most 1", ups, p, n)
			}
			if ups != nil && g.up("second").hitsOf(p) != 0 {
				t.Errorf("%s was asked of the second upstream", p)
			}
		}
		g.want(lang3Jar+".sha1", http.StatusOK, sha1Of(jarBody), cache.Hit)
	}
}
