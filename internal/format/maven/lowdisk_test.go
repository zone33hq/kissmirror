package maven

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/jonhicks/kissmirror/internal/cache"
)

// A checksum file that cannot be kept on a nearly full disk is not "no
// checksum": the artifact is proxied, unverified and never stored (maven
// spec §12), and no "no checksum" event is raised, even when the disk
// recovers between the anchor and the fill. The hook clears the low-disk
// flag right after the anchor is looked for, the window in which the
// review's probe stored tampered artifacts with no hash.
func TestLowDiskAnchorNeverStoresUnverified(t *testing.T) {
	for _, ups := range [][]string{{"up"}, {"a", "b"}} {
		t.Run(fmt.Sprint(len(ups)), func(t *testing.T) {
			g := newRig(t, rigOptions{upstreams: ups})
			testHookAnchored = func() { g.eng.SetLowDisk(false) }
			t.Cleanup(func() { testHookAnchored = nil })
			for _, u := range ups {
				g.up(u).publish(lang3Jar, jarBody, "sha256")
				g.up(u).put(lang3Jar, "evil bytes")
			}
			g.eng.SetLowDisk(true)
			resp, body := g.get(lang3Jar)
			if resp.StatusCode != http.StatusOK || body != "evil bytes" || resp.Header.Get(cache.CacheHeader) != string(cache.Passthrough) {
				t.Errorf("on a nearly full disk: %d %q %s %q, want the upstream's bytes proxied",
					resp.StatusCode, body, cache.CacheHeader, resp.Header.Get(cache.CacheHeader))
			}
			for _, u := range ups {
				if g.held(u, lang3Jar) {
					t.Errorf("the tampered artifact was stored under %s (verified %q)", u, g.meta(u, lang3Jar).Verified)
				}
			}
			if evs := g.eventsWith("no checksum"); len(evs) != 0 {
				t.Errorf("events %q, want no no-checksum event", evs)
			}
			// Once the disk has room, the artifact is verified and refused.
			if !g.refused(lang3Jar) {
				t.Error("the tampered artifact was served whole with room on disk")
			}
			for _, u := range ups {
				if g.held(u, lang3Jar) {
					t.Errorf("the tampered artifact was stored under %s after the disk recovered", u)
				}
			}
		})
	}
}

// A checksum file asked for on a nearly full disk, on a repo with several
// upstreams and the artifact held by none, comes from the upstream that
// would serve the artifact, proxied (maven spec §12), not a 502.
func TestLowDiskChecksumOfSeveralUpstreams(t *testing.T) {
	g := newRig(t, rigOptions{upstreams: []string{"a", "b"}})
	g.up("a").publish(lang3Jar, jarBody, "sha1")
	g.up("b").publish(lang3Jar, "b bytes", "sha1")
	g.eng.SetLowDisk(true)
	defer g.eng.SetLowDisk(false)
	g.want(lang3Jar+".sha1", http.StatusOK, sha1Of(jarBody), cache.Passthrough)
	if g.held("a", lang3Jar+".sha1") || g.held("a", lang3Jar) {
		t.Error("a file was stored on a nearly full disk")
	}
}
