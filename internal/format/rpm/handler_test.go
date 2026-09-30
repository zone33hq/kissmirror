package rpm

import (
	"net/http"
	"strings"
	"testing"

	"github.com/zone33hq/kissmirror/internal/cache"
	"github.com/zone33hq/kissmirror/internal/store"
)

// The classes of rpm spec §4.1 over every layout of §5.1.
func TestClassify(t *testing.T) {
	const guid = "al2023/core/guids/e2ad65cc2659f83c707304b5ab189ed04b5458f4744c2331760b10f79058452b/x86_64/"
	const sha = "2a0e0568b170eb998c5683df57ef779f0679ca83b0d0815c20b4baaa518a3cc9"
	for _, c := range []struct {
		path      string
		class     class
		root, rel string
	}{
		// Listings: a trailing slash, or a directory's name.
		{"", classListing, "", ""},
		{"9/", classListing, "", ""},
		{"9.8", classListing, "", ""},
		{"9/BaseOS", classListing, "", ""},
		{"9/BaseOS/x86_64/os", classListing, "", ""},
		{"10-stream/BaseOS/x86_64/os/Packages", classListing, "", ""},
		{"OL9/baseos/latest/x86_64", classListing, "", ""},
		{"al2023/core/mirrors/2023.8.20250915", classListing, "", ""},
		{guid[:len(guid)-1], classListing, "", ""},
		{"releases/43/Everything/x86_64/os/images/", classListing, "", ""},
		{"9/BaseOS/x86_64/os/repodata", classListing, "", ""},
		{"9/BaseOS/x86_64/os/repodata/", classListing, "", ""},
		// The anchor, under every root, the repo's own root included.
		{"9/BaseOS/x86_64/os/repodata/repomd.xml", classAnchor, "9/BaseOS/x86_64/os/", "repodata/repomd.xml"},
		{"9/BaseOS/x86_64/os/repodata/repomd.xml.asc", classAnchor, "9/BaseOS/x86_64/os/", "repodata/repomd.xml.asc"},
		{"17/redhat/rhel-9-x86_64/repodata/repomd.xml.key", classAnchor, "17/redhat/rhel-9-x86_64/", "repodata/repomd.xml.key"},
		{"repodata/repomd.xml", classAnchor, "", "repodata/repomd.xml"},
		{guid + "repodata/repomd.xml", classAnchor, guid, "repodata/repomd.xml"},
		{"RHEL/9/x86_64/stable/repodata/repomd.xml", classAnchor, "RHEL/9/x86_64/stable/", "repodata/repomd.xml"},
		// Index files: anything else under repodata/.
		{"releases/43/Everything/x86_64/os/repodata/" + sha + "-primary.xml.zst", classIndex, "releases/43/Everything/x86_64/os/", "repodata/" + sha + "-primary.xml.zst"},
		{guid + "repodata/primary.xml.gz", classIndex, guid, "repodata/primary.xml.gz"},
		{"9/AppStream/x86_64/os/repodata/" + sha + "-modules.yaml.gz", classIndex, "9/AppStream/x86_64/os/", "repodata/" + sha + "-modules.yaml.gz"},
		{"9/BaseOS/x86_64/os/repodata/" + sha + "-comps-BaseOS.x86_64.xml", classIndex, "9/BaseOS/x86_64/os/", "repodata/" + sha + "-comps-BaseOS.x86_64.xml"},
		{"repodata/repomd.xml.sig", classIndex, "", "repodata/repomd.xml.sig"},
		{"a/repodata/b/repodata/c.xml.gz", classIndex, "a/repodata/b/", "repodata/c.xml.gz"},
		// Packages, binary and source, below their root or not.
		{"9/BaseOS/x86_64/os/Packages/b/bash-5.1.8-9.el9.x86_64.rpm", classPackage, "", ""},
		{"9/BaseOS/source/tree/Packages/b/bash-5.1.8-9.el9.src.rpm", classPackage, "", ""},
		{"al2023/blobstore/" + sha + "/7zip-25.01-8.amzn2023.0.1.x86_64.rpm", classPackage, "", ""},
		{"OL9/baseos/latest/x86_64/getPackage/bash-5.1.8-9.el9.x86_64.rpm", classPackage, "", ""},
		{"epel-release-latest-9.noarch.rpm", classPackage, "", ""},
		// Other files: keys, repository files, mirror lists, trees, deltas.
		{"RPM-GPG-KEY-Rocky-9", classOther, "", ""},
		{"keys/PGDG-RPM-GPG-KEY-RHEL", classOther, "", ""},
		{"centos/gpg", classOther, "", ""},
		{"gpg", classOther, "", ""},
		{"keys/microsoft.asc", classOther, "", ""},
		{"gpgkey/ns-operations-public.key", classOther, "", ""},
		{"centos/docker-ce.repo", classOther, "", ""},
		{"al2023/core/mirrors/2023.8.20250915/x86_64/mirror.list", classOther, "", ""},
		{"releases/43/Everything/x86_64/os/.treeinfo", classOther, "", ""},
		{"9/BaseOS/x86_64/os/drpms/bash-5.1.8-8.el9_5.1.8-9.el9.x86_64.drpm", classOther, "", ""},
	} {
		l := classify(c.path)
		if l.class != c.class || l.root != c.root || l.rel != c.rel || l.path != c.path {
			t.Errorf("%q: %v %q %q, want %v %q %q", c.path, l.class, l.root, l.rel, c.class, c.root, c.rel)
		}
	}
}

// A path that cannot be a key answers 400 before any upstream is asked
// (rpm spec §4); a write answers 405 with the methods that are served.
func TestRefusedRequests(t *testing.T) {
	g := newRig(t, rigOptions{})
	for _, p := range []string{"9//BaseOS/x86_64/os/repodata/repomd.xml", "9/BaseOS/./x86_64/x.rpm", "a/%2E%2E/b.rpm", "9/a%00.rpm", "x//"} {
		resp, _ := g.get(p)
		if resp.StatusCode != http.StatusBadRequest {
			t.Errorf("%s: %d", p, resp.StatusCode)
		}
	}
	for _, m := range []string{http.MethodPost, http.MethodPut, http.MethodDelete} {
		resp, body := g.do(m, pkgPath(g1(), helloR1))
		if resp.StatusCode != http.StatusMethodNotAllowed || resp.Header.Get("Allow") != "GET, HEAD" || !strings.Contains(body, "read-only") {
			t.Errorf("%s: %d, Allow %q, %q", m, resp.StatusCode, resp.Header.Get("Allow"), body)
		}
	}
	if n := len(g.up().hits); n != 0 {
		t.Errorf("the upstream was asked %d times", n)
	}
}

// A listing is proxied and never stored; a file beside the repositories
// (a signing key, a .repo file, Amazon's mirror.list) is a revalidated
// object, as raw's are (§4.5): a signing key without an extension
// included, which a CI job with no internet access fetches through the
// mirror.
func TestListingsAndOtherFiles(t *testing.T) {
	g := newRig(t, rigOptions{})
	u := g.up()
	u.put("", "<html>index of /</html>")
	u.put("9/BaseOS/x86_64/os/", "<html>index of os</html>")
	u.put("9/BaseOS", "<html>index of BaseOS</html>")
	u.put("RPM-GPG-KEY-Rocky-9", "-----BEGIN PGP PUBLIC KEY BLOCK-----\n")
	u.put("centos/gpg", "-----BEGIN PGP PUBLIC KEY BLOCK-----\ndocker\n")
	u.put("centos/docker-ce.repo", "[docker-ce-stable]\n")
	u.put("al2023/core/mirrors/latest/x86_64/mirror.list", "https://cdn.amazonlinux.com/al2023/core/guids/x/x86_64/\n")

	for _, p := range []string{"", "9/BaseOS/x86_64/os/", "9/BaseOS"} {
		for range 2 {
			g.want(p, http.StatusOK, "", cache.Passthrough)
		}
	}
	others := []string{"RPM-GPG-KEY-Rocky-9", "al2023/core/mirrors/latest/x86_64/mirror.list", "centos/docker-ce.repo", "centos/gpg"}
	for _, p := range others {
		g.want(p, http.StatusOK, "", cache.Miss)
		g.want(p, http.StatusOK, "", cache.Hit)
		if m := g.meta("up", p); m.Kind != store.KindRaw {
			t.Errorf("%s is stored as %s", p, m.Kind)
		}
	}
	if len(g.keys()) != len(others) {
		t.Errorf("stored %v", g.keys())
	}
	g.want("keys/none.asc", http.StatusNotFound, "", cache.NotFound)
}

// The deny list matches the package's name and the file name of a package
// file, and the file name of every other path (rpm spec §5.3).
func TestDenyList(t *testing.T) {
	g := newRig(t, rigOptions{deny: []string{"km-hello", "RPM-GPG-KEY-*", dataPkg.file()}})
	b := g.up().publish(t, g1())
	g.up().put("RPM-GPG-KEY-Rocky-9", "key")
	g.makecache(g1(), b)
	for _, p := range []string{pkgPath(g1(), helloR1), pkgPath(g1(), dataPkg), "RPM-GPG-KEY-Rocky-9"} {
		resp, _ := g.get(p)
		if resp.StatusCode != http.StatusForbidden {
			t.Errorf("%s: %d", p, resp.StatusCode)
		}
	}
	if g.up().hitsOf(pkgPath(g1(), helloR1))+g.up().hitsOf("RPM-GPG-KEY-Rocky-9") != 0 {
		t.Error("a denied file was fetched")
	}
	d := newRig(t, rigOptions{deny: []string{"repomd.xml"}})
	d.up().publish(t, g1())
	if resp, _ := d.get(baseOS + repomdRel); resp.StatusCode != http.StatusForbidden {
		t.Errorf("a denied repomd.xml: %d", resp.StatusCode)
	}
}
