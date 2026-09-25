package fixture_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha1"
	"crypto/sha512"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/jonhicks/kissmirror/test/e2e/fixture"
)

// The npm registry fixture is what every npm row of the matrix believes: a
// tarball that npm cannot unpack, or a lockfile whose integrity is wrong,
// would read as a client failure, so both are checked here.

func npmGet(t *testing.T, u *fixture.NPMRegistry, path string, header ...string) (*http.Response, []byte) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, u.URL()+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i+1 < len(header); i += 2 {
		req.Header.Set(header[i], header[i+1])
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, b
}

// untar reads the members of a .tgz.
func untar(t *testing.T, b []byte) map[string]string {
	t.Helper()
	gz, err := gzip.NewReader(bytes.NewReader(b))
	if err != nil {
		t.Fatalf("not gzip: %v", err)
	}
	tr := tar.NewReader(gz)
	out := map[string]string{}
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return out
		}
		if err != nil {
			t.Fatalf("not tar: %v", err)
		}
		body, _ := io.ReadAll(tr)
		out[h.Name] = string(body)
	}
}

func TestNPMTarballIsAPackage(t *testing.T) {
	u := fixture.NewNPM(fixture.NPMOptions{Families: []string{"demo"}})
	n := fixture.NPMFamily("", "demo")
	v := u.Package(n.Lib).Latest()
	files := untar(t, v.Tarball)
	var pj struct {
		Name         string
		Version      string
		Main         string
		Dependencies map[string]string
	}
	if err := json.Unmarshal([]byte(files["package/package.json"]), &pj); err != nil {
		t.Fatalf("package/package.json: %v (%v)", err, files)
	}
	if pj.Name != n.Lib || pj.Version != "1.0.0" || pj.Dependencies[n.Core] != "^1.0.0" || pj.Dependencies[n.Util] != "^1.0.0" {
		t.Errorf("package.json %+v", pj)
	}
	if !strings.Contains(files["package/index.js"], "require(") {
		t.Errorf("index.js does not use its dependencies:\n%s", files["package/index.js"])
	}
	// Byte-identical from one build to the next, so that the lockfile a
	// row writes and the tarball the fixture serves always agree.
	again := fixture.NewNPM(fixture.NPMOptions{Families: []string{"demo"}})
	if !bytes.Equal(again.Package(n.Lib).Latest().Tarball, v.Tarball) {
		t.Error("two builds of the fixture make different tarballs")
	}
}

func TestNPMFamilyShapes(t *testing.T) {
	pub := fixture.NPMFamily("", "f")
	if pub.App != "f-app" || pub.Lib != "f-lib" || pub.Core != "f-core" || pub.Util != "@kmpub/f-util" {
		t.Errorf("public family %+v", pub)
	}
	pinned := fixture.NPMFamily("@km-internal", "f")
	if pinned.App != "@km-internal/f-app" || pinned.Util != "@km-internal/f-util" {
		t.Errorf("pinned family %+v", pinned)
	}
	u := fixture.NewNPM(fixture.NPMOptions{Families: []string{"f"}})
	app := u.Package(pub.App)
	if len(app.Versions) != 2 || app.Latest().Version != "1.1.0" || app.Latest().Dependencies[pub.Lib] == "" {
		t.Errorf("app %+v", app)
	}
	if u.Package(pub.Util) == nil || u.Package(pub.Core) == nil {
		t.Error("a package of the tree is missing")
	}
}

func TestNPMIntegrityMatchesTheTarball(t *testing.T) {
	u := fixture.NewNPM(fixture.NPMOptions{Families: []string{"demo"}})
	v := u.Package(fixture.NPMFamily("", "demo").Core).Latest()
	s512 := sha512.Sum512(v.Tarball)
	s1 := sha1.Sum(v.Tarball)
	if v.Integrity != "sha512-"+base64.StdEncoding.EncodeToString(s512[:]) || v.Shasum != hex.EncodeToString(s1[:]) {
		t.Errorf("integrity %q, shasum %q", v.Integrity, v.Shasum)
	}
}

func TestNPMDocumentsAndTarballs(t *testing.T) {
	u := fixture.StartNPM(t, fixture.NPMOptions{Families: []string{"demo"}})
	n := fixture.NPMFamily("", "demo")
	for _, p := range []string{"/" + n.Util, "/@kmpub%2fdemo-util", "/@kmpub%2Fdemo-util"} {
		resp, body := npmGet(t, u, p, "Accept", "application/json")
		var doc struct {
			Name     string
			DistTags map[string]string `json:"dist-tags"`
			Versions map[string]struct {
				Dist struct{ Tarball, Integrity, Shasum string }
			}
		}
		if resp.StatusCode != http.StatusOK || json.Unmarshal(body, &doc) != nil || doc.Name != n.Util {
			t.Fatalf("%s: %d %s", p, resp.StatusCode, body)
		}
		d := doc.Versions["1.0.0"].Dist
		if d.Tarball != u.URL()+fixture.NPMTarballPath(n.Util, "1.0.0") || d.Integrity == "" || d.Shasum == "" || doc.DistTags["latest"] != "1.0.0" {
			t.Errorf("%s: %+v", p, doc)
		}
	}
	// The abbreviated document is what installs read.
	resp, body := npmGet(t, u, "/"+n.App, "Accept", "application/vnd.npm.install-v1+json; q=1.0, */*")
	if resp.Header.Get("Content-Type") != "application/vnd.npm.install-v1+json" || !strings.Contains(string(body), `"modified"`) {
		t.Errorf("abbreviated: %q %s", resp.Header.Get("Content-Type"), body)
	}
	etag := resp.Header.Get("ETag")
	if resp, _ := npmGet(t, u, "/"+n.App, "Accept", "application/vnd.npm.install-v1+json", "If-None-Match", etag); resp.StatusCode != http.StatusNotModified {
		t.Errorf("If-None-Match: %d", resp.StatusCode)
	}
	resp, body = npmGet(t, u, fixture.NPMTarballPath(n.App, "1.1.0"))
	if resp.StatusCode != http.StatusOK || !bytes.Equal(body, u.Package(n.App).Latest().Tarball) {
		t.Errorf("tarball: %d, %d bytes", resp.StatusCode, len(body))
	}
	if resp, _ := npmGet(t, u, "/nobody"); resp.StatusCode != http.StatusNotFound {
		t.Errorf("an unknown package: %d", resp.StatusCode)
	}
	if resp, _ := npmGet(t, u, fixture.NPMTarballPath(n.App, "9.9.9")); resp.StatusCode != http.StatusNotFound {
		t.Errorf("an unknown tarball: %d", resp.StatusCode)
	}
}

// TestNPMCountsTellTheMirrorFromAClient is what acceptance criterion 2
// reads: every tarball request came from the mirror, none from a client.
func TestNPMCountsTellTheMirrorFromAClient(t *testing.T) {
	u := fixture.StartNPM(t, fixture.NPMOptions{Families: []string{"demo"}})
	n := fixture.NPMFamily("", "demo")
	path := fixture.NPMTarballPath(n.Core, "1.0.0")
	npmGet(t, u, path, "User-Agent", "kissmirror/dev")
	npmGet(t, u, path, "User-Agent", "npm/11.0.0 node/v24.0.0")
	if got := u.Snapshot()[path]; got != 2 {
		t.Errorf("counted %d requests", got)
	}
	if got := u.ClientRequests(); len(got) != 1 || got[path] != 1 {
		t.Errorf("client requests %v", got)
	}
	if !fixture.IsNPMTarball(path) || fixture.IsNPMTarball("/"+n.Core) {
		t.Error("IsNPMTarball")
	}
}

func TestNPMTokenIsRequired(t *testing.T) {
	u := fixture.StartNPM(t, fixture.NPMOptions{Families: []string{"demo"}, Scope: "@km-internal", Token: "t0k"})
	n := fixture.NPMFamily("@km-internal", "demo")
	if resp, _ := npmGet(t, u, "/"+n.App); resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("without the token: %d", resp.StatusCode)
	}
	if resp, _ := npmGet(t, u, "/"+n.App, "Authorization", "Bearer wrong"); resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("with a wrong token: %d", resp.StatusCode)
	}
	if resp, _ := npmGet(t, u, "/"+n.App, "Authorization", "Bearer t0k"); resp.StatusCode != http.StatusOK {
		t.Errorf("with the token: %d", resp.StatusCode)
	}
}

// TestNPMLockfileNamesThePublicRegistry is the lockfile of npm spec §9.2:
// its resolved URLs name registry.npmjs.org, with the fixture's own paths
// and integrity, and it closes over the whole tree.
func TestNPMLockfileNamesThePublicRegistry(t *testing.T) {
	u := fixture.NewNPM(fixture.NPMOptions{Families: []string{"demo"}})
	n := fixture.NPMFamily("", "demo")
	var lock struct {
		Name            string
		LockfileVersion int
		Packages        map[string]struct {
			Version, Resolved, Integrity string
			Dependencies                 map[string]string
		}
	}
	if err := json.Unmarshal([]byte(u.Lockfile("demo")), &lock); err != nil {
		t.Fatal(err)
	}
	var root struct{ Name string }
	if err := json.Unmarshal([]byte(u.PackageJSON("demo")), &root); err != nil || root.Name != lock.Name {
		t.Fatalf("package.json names %q, the lockfile %q (%v)", root.Name, lock.Name, err)
	}
	if lock.LockfileVersion != 3 || lock.Packages[""].Dependencies[n.App] == "" {
		t.Fatalf("lockfile %+v", lock)
	}
	for _, name := range []string{n.App, n.Lib, n.Core, n.Util} {
		p, ok := lock.Packages["node_modules/"+name]
		v := u.Package(name).Latest()
		if !ok || p.Version != v.Version || p.Integrity != v.Integrity ||
			p.Resolved != "https://registry.npmjs.org"+fixture.NPMTarballPath(name, v.Version) {
			t.Errorf("%s: %+v", name, p)
		}
		for dep := range p.Dependencies {
			if _, ok := lock.Packages["node_modules/"+dep]; !ok {
				t.Errorf("%s depends on %s, which the lockfile does not hold", name, dep)
			}
		}
	}
}

// TestNPMServicesAnswer: the audit and the search the mirror forwards to
// the public fixture (npm spec §4.5) get an answer npm can read.
func TestNPMServicesAnswer(t *testing.T) {
	u := fixture.StartNPM(t, fixture.NPMOptions{Families: []string{"demo"}})
	for _, p := range []string{"/-/npm/v1/security/advisories/bulk", "/-/npm/v1/security/audits/quick"} {
		resp, err := http.Post(u.URL()+p, "application/json", strings.NewReader(`{}`))
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK || !json.Valid(b) {
			t.Errorf("POST %s: %d %s", p, resp.StatusCode, b)
		}
	}
	resp, body := npmGet(t, u, "/-/v1/search?text=demo")
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `"objects"`) {
		t.Errorf("search: %d %s", resp.StatusCode, body)
	}
	if got := u.Snapshot()["POST /-/npm/v1/security/advisories/bulk"]; got != 1 {
		t.Errorf("the audit was counted %d times", got)
	}
}
