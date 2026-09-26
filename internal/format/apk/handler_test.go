package apk

import (
	"net/http"
	"strings"
	"testing"

	"github.com/jonhicks/kissmirror/internal/cache"
	"github.com/jonhicks/kissmirror/internal/store"
)

// The classes of apk spec §4.1 over both layouts: Alpine's
// <branch>/<section>/<arch>/ and Wolfi's <arch>/.
func TestClassify(t *testing.T) {
	for _, c := range []struct {
		path      string
		class     class
		dir, name string
	}{
		{"", classListing, "", ""},
		{"v3.24/", classListing, "", ""},
		{"v3.24/main/x86_64/", classListing, "", ""},
		{"x86_64/", classListing, "", ""},
		{"v3.24/main/x86_64/APKINDEX.tar.gz", classIndex, "v3.24/main/x86_64", "APKINDEX.tar.gz"},
		{"edge/testing/aarch64/APKINDEX.tar.gz", classIndex, "edge/testing/aarch64", "APKINDEX.tar.gz"},
		{"x86_64/APKINDEX.tar.gz", classIndex, "x86_64", "APKINDEX.tar.gz"},
		{"APKINDEX.tar.gz", classIndex, "", "APKINDEX.tar.gz"},
		{"v3.24/main/x86_64/busybox-1.37.0-r20.apk", classPackage, "v3.24/main/x86_64", "busybox-1.37.0-r20.apk"},
		{"x86_64/wolfi-baselayout-20230201-r18.apk", classPackage, "x86_64", "wolfi-baselayout-20230201-r18.apk"},
		{"wolfi-signing.rsa.pub", classOther, "", "wolfi-signing.rsa.pub"},
		{"v3.24/releases/x86_64/alpine-minirootfs-3.24.0-x86_64.tar.gz", classOther, "v3.24/releases/x86_64", "alpine-minirootfs-3.24.0-x86_64.tar.gz"},
		{"v3.24/releases/x86_64/latest-releases.yaml", classOther, "v3.24/releases/x86_64", "latest-releases.yaml"},
		{"MIRRORS.txt", classOther, "", "MIRRORS.txt"},
		// A directory asked without its slash is a listing too, so that no
		// object is stored at a key that must be a directory.
		{"last-updated", classListing, "", "last-updated"},
		{"v3.24", classListing, "", "v3.24"},
		{"edge", classListing, "", "edge"},
		{"v3.24/main", classListing, "v3.24", "main"},
		{"v3.24/main/x86_64", classListing, "v3.24/main", "x86_64"},
		{"x86_64", classListing, "", "x86_64"},
		{"v3.24/releases/x86_64/netboot-3.24.0", classListing, "v3.24/releases/x86_64", "netboot-3.24.0"},
		{"v3.24/releases/x86_64/netboot-3.24.0/modloop-lts", classListing, "v3.24/releases/x86_64/netboot-3.24.0", "modloop-lts"},
		{"v3.24/releases/x86_64/alpine-standard-3.24.0-x86_64.iso.sha256", classOther, "v3.24/releases/x86_64", "alpine-standard-3.24.0-x86_64.iso.sha256"},
		{"trailing.", classOther, "", "trailing."},
		{"v3.24/main/x86_64/APKINDEX.tar.gz.sig", classOther, "v3.24/main/x86_64", "APKINDEX.tar.gz.sig"},
	} {
		l := classify(c.path)
		if l.class != c.class || l.dir != c.dir || l.name != c.name || l.path != c.path {
			t.Errorf("%q: %v %q %q, want %v %q %q", c.path, l.class, l.dir, l.name, c.class, c.dir, c.name)
		}
	}
}

// A path that cannot be a key answers 400 before any upstream is asked
// (apk spec §4); a write answers 405 with the methods that are served.
func TestRefusedRequests(t *testing.T) {
	g := newRig(t, rigOptions{})
	for _, p := range []string{"v3.24//main/x86_64/APKINDEX.tar.gz", "v3.24/main/./x86_64/x.apk", "a/%2E%2E/b.apk", "v3.24/main/x86_64/a%00.apk", "x//"} {
		resp, _ := g.get(p)
		if resp.StatusCode != http.StatusBadRequest {
			t.Errorf("%s: %d", p, resp.StatusCode)
		}
	}
	for _, m := range []string{http.MethodPost, http.MethodPut, http.MethodDelete} {
		resp, body := g.do(m, file(g1(), helloR0))
		if resp.StatusCode != http.StatusMethodNotAllowed || resp.Header.Get("Allow") != "GET, HEAD" || !strings.Contains(body, "read-only") {
			t.Errorf("%s: %d, Allow %q, %q", m, resp.StatusCode, resp.Header.Get("Allow"), body)
		}
	}
	if n := len(g.up().hits); n != 0 {
		t.Errorf("the upstream was asked %d times", n)
	}
}

// A listing is proxied and never stored; a file beside the repositories —
// a signing key, a release file — is a revalidated object, as raw's are
// (§4.6).
func TestListingsAndOtherFiles(t *testing.T) {
	g := newRig(t, rigOptions{})
	u := g.up()
	u.put("", "<html>index of /</html>")
	u.put("v3.24/main/x86_64/", "<html>index of x86_64</html>")
	u.put("wolfi-signing.rsa.pub", "-----BEGIN PUBLIC KEY-----\n")
	u.put("v3.24/releases/x86_64/latest-releases.yaml", "---\n- flavor: alpine-minirootfs\n")

	for _, p := range []string{"", "v3.24/main/x86_64/"} {
		for range 2 {
			g.want(p, http.StatusOK, "", cache.Passthrough)
		}
	}
	g.want("wolfi-signing.rsa.pub", http.StatusOK, "-----BEGIN PUBLIC KEY-----\n", cache.Miss)
	g.want("wolfi-signing.rsa.pub", http.StatusOK, "-----BEGIN PUBLIC KEY-----\n", cache.Hit)
	g.want("v3.24/releases/x86_64/latest-releases.yaml", http.StatusOK, "", cache.Miss)
	if want := []string{"up:v3.24/releases/x86_64/latest-releases.yaml", "up:wolfi-signing.rsa.pub"}; strings.Join(g.keys(), ",") != strings.Join(want, ",") {
		t.Errorf("stored %v, want %v", g.keys(), want)
	}
	if m := g.meta("up", "wolfi-signing.rsa.pub"); m.Kind != store.KindRaw {
		t.Errorf("the key is stored as %s", m.Kind)
	}
	g.want("MIRRORS.txt", http.StatusNotFound, "", cache.NotFound)
}

// A branch, a section or an architecture asked without its slash is
// proxied and never stored: dl-cdn.alpinelinux.org answers it with the
// listing, and a stored copy would sit at the key that must be the
// directory of every index and package below it (§4.1).
func TestDirectoryWithoutSlash(t *testing.T) {
	g := newRig(t, rigOptions{})
	u := g.up()
	u.publish(t, g1())
	for _, p := range []string{"v3.24", "v3.24/main", mainDir} {
		u.put(p, "<html>index of "+p+"</html>")
		g.want(p, http.StatusOK, "<html>index of "+p+"</html>", cache.Passthrough)
	}
	g.update(g1())
	g.want(file(g1(), helloR0), http.StatusOK, "", cache.Miss)
	g.want(file(g1(), helloR0), http.StatusOK, "", cache.Hit)
	for _, k := range g.keys() {
		if k == "up:v3.24" || k == "up:v3.24/main" || k == "up:"+mainDir {
			t.Errorf("a directory is stored: %s", k)
		}
	}
}

// The deny list matches the package name and the file name of a package
// file, and the file name of every other path (apk spec §5.3).
func TestDenyList(t *testing.T) {
	g := newRig(t, rigOptions{deny: []string{"km-hello", "*.pub", "km-data-2.1-r0.apk"}})
	g.up().publish(t, g1())
	g.up().put("wolfi-signing.rsa.pub", "key")
	g.update(g1())
	for _, p := range []string{file(g1(), helloR0), file(g1(), dataPkg), "wolfi-signing.rsa.pub"} {
		resp, _ := g.get(p)
		if resp.StatusCode != http.StatusForbidden {
			t.Errorf("%s: %d", p, resp.StatusCode)
		}
	}
	if g.up().hitsOf(file(g1(), helloR0))+g.up().hitsOf("wolfi-signing.rsa.pub") != 0 {
		t.Error("a denied file was fetched")
	}
	d := newRig(t, rigOptions{deny: []string{"APKINDEX.tar.gz"}})
	d.up().publish(t, g1())
	if resp, _ := d.get(indexPath(mainDir)); resp.StatusCode != http.StatusForbidden {
		t.Errorf("a denied index: %d", resp.StatusCode)
	}
}
