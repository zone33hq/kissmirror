package fixture_test

import (
	"archive/zip"
	"bytes"
	"crypto/md5"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"hash"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/jonhicks/kissmirror/test/e2e/fixture"
)

// The maven fixture is what every maven row believes: a checksum file that
// disagrees with the file beside it, or metadata that names a version the
// tree lacks, would read as a mirror failure. These tests hold the committed
// tree with the standard library alone (every checksum file against its
// file, the Gradle module file against its jar, the metadata against the
// version directories, the tampered jar against the good one), and then the
// server's layouts, families, generations and counters. Maven and Gradle
// themselves are the manual check of gen.sh and every row.

// mavenTree walks one generation's committed files, by path below it.
func mavenTree(t *testing.T, gen string) map[string][]byte {
	t.Helper()
	root := filepath.Join("maven", gen)
	out := map[string][]byte{}
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, p)
		out[filepath.ToSlash(rel)] = b
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(out) == 0 {
		t.Fatalf("%s is empty: run gen.sh", root)
	}
	return out
}

// mavenOverlay is the tree a family at g2 sees: g1 with g2's files over it.
func mavenOverlay(t *testing.T) map[string][]byte {
	t.Helper()
	out := mavenTree(t, fixture.MavenGen1)
	for k, v := range mavenTree(t, fixture.MavenGen2) {
		out[k] = v
	}
	return out
}

var mavenHashes = map[string]func() hash.Hash{".sha1": sha1.New, ".md5": md5.New, ".sha256": sha256.New}

func hexOf(h func() hash.Hash, b []byte) string {
	d := h()
	d.Write(b)
	return hex.EncodeToString(d.Sum(nil))
}

func TestMavenTreeChecksumsAgree(t *testing.T) {
	for name, tree := range map[string]map[string][]byte{"g1": mavenTree(t, fixture.MavenGen1), "g2": mavenOverlay(t)} {
		sums := 0
		for p, b := range tree {
			for suffix, h := range mavenHashes {
				base, ok := strings.CutSuffix(p, suffix)
				if !ok {
					continue
				}
				file, ok := tree[base]
				if !ok {
					t.Errorf("%s: %s has no file beside it", name, p)
					continue
				}
				if got := strings.TrimSpace(string(b)); got != hexOf(h, file) {
					t.Errorf("%s: %s says %s, the file's is %s", name, p, got, hexOf(h, file))
				}
				sums++
			}
		}
		if sums < 50 {
			t.Errorf("%s: %d checksum files, which is not the tree gen.sh writes", name, sums)
		}
	}
}

// TestMavenTreeShape is the list of maven spec §8.1: .sha1 beside every file
// but the no-checksum artifact's, .sha256 beside some, a Gradle module
// file, a plugin marker, a timestamped snapshot, g2 adding a version.
func TestMavenTreeShape(t *testing.T) {
	g1 := mavenTree(t, fixture.MavenGen1)
	fam := "org/kissmirror/e2e/KMFAMILY/"
	withSHA256, withoutSHA256 := 0, 0
	for p := range g1 {
		if strings.Contains(p, "km-nosum") {
			if mavenIsChecksum(p) {
				t.Errorf("%s: km-nosum must have no checksum file", p)
			}
			continue
		}
		if mavenIsChecksum(p) {
			continue
		}
		if _, ok := g1[p+".sha1"]; !ok {
			t.Errorf("%s has no .sha1", p)
		}
		if _, ok := g1[p+".sha256"]; ok {
			withSHA256++
		} else {
			withoutSHA256++
		}
	}
	if withSHA256 == 0 || withoutSHA256 == 0 {
		t.Errorf("%d files with a .sha256 and %d without: both resolve paths must run", withSHA256, withoutSHA256)
	}
	for _, p := range []string{
		fam + "km-hello/1.0/km-hello-1.0.jar.sha256",
		fam + "km-data/1.0/km-data-1.0.module",
		fam + "km-nosum/1.0/km-nosum-1.0.jar",
		"androidx/kissmirror/KMFAMILY/km-core/1.0/km-core-1.0.jar.sha256",
		"com/acme/KMFAMILY/km-private/1.0/km-private-1.0.jar",
		"com/acme/KMFAMILY/km-snap/1.0-SNAPSHOT/maven-metadata.xml",
		"org/kissmirror/hello/org.kissmirror.hello.gradle.plugin/1.0/org.kissmirror.hello.gradle.plugin-1.0.pom",
		"org/kissmirror/plugins/km-gradle-plugin/1.0/km-gradle-plugin-1.0.jar",
		"org/kissmirror/plugins/km-maven-plugin/1.0/km-maven-plugin-1.0.jar",
		"org/gradle/toolchains/foojay-resolver-convention/org.gradle.toolchains.foojay-resolver-convention.gradle.plugin/1.0.0/org.gradle.toolchains.foojay-resolver-convention.gradle.plugin-1.0.0.pom",
		"org/gradle/toolchains/foojay-resolver/1.0.0/foojay-resolver-1.0.0.jar",
		"org/apache/maven/plugins/maven-metadata.xml",
		"org/apache/maven/plugins/maven-dependency-plugin/3.7.0/maven-dependency-plugin-3.7.0.jar",
		"org/apache/commons/commons-lang3/3.17.0/commons-lang3-3.17.0.jar",
	} {
		if _, ok := g1[p]; !ok {
			t.Errorf("g1 has no %s", p)
		}
	}
	// Gradle reads the marker as a comment inside the project, as Gradle's
	// own publications put it: before it, the marker is not seen.
	if pom := string(g1[fam+"km-data/1.0/km-data-1.0.pom"]); !strings.Contains(pom, "<!-- do_not_remove: published-with-gradle-metadata -->") ||
		strings.Index(pom, "published-with-gradle-metadata") < strings.Index(pom, "<project") {
		t.Errorf("km-data's POM does not announce its module file inside the project, so Gradle would never fetch it:\n%s", pom)
	}
	g2 := mavenTree(t, fixture.MavenGen2)
	if _, ok := g2[fam+"km-hello/1.1/km-hello-1.1.jar"]; !ok {
		t.Error("g2 does not add km-hello 1.1")
	}
	if _, ok := g1[fam+"km-hello/1.1/km-hello-1.1.jar"]; ok {
		t.Error("g1 already has km-hello 1.1")
	}
}

func mavenIsChecksum(p string) bool {
	for suffix := range mavenHashes {
		if strings.HasSuffix(p, suffix) {
			return true
		}
	}
	return false
}

// mavenMetadata is the part of maven-metadata.xml the tests read.
type mavenMetadata struct {
	GroupID    string `xml:"groupId"`
	ArtifactID string `xml:"artifactId"`
	Versioning struct {
		Release  string   `xml:"release"`
		Versions []string `xml:"versions>version"`
		Snapshot []struct {
			Extension string `xml:"extension"`
			Value     string `xml:"value"`
		} `xml:"snapshotVersions>snapshotVersion"`
	} `xml:"versioning"`
	Plugins []struct {
		Prefix     string `xml:"prefix"`
		ArtifactID string `xml:"artifactId"`
	} `xml:"plugins>plugin"`
}

func parseMetadata(t *testing.T, name string, b []byte) mavenMetadata {
	t.Helper()
	var md mavenMetadata
	if err := xml.Unmarshal(b, &md); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return md
}

// TestMavenTreeMetadataAgrees holds every artifact-level maven-metadata.xml
// against the version directories beside it, and the snapshot's
// version-level one against its timestamped files.
func TestMavenTreeMetadataAgrees(t *testing.T) {
	for name, tree := range map[string]map[string][]byte{"g1": mavenTree(t, fixture.MavenGen1), "g2": mavenOverlay(t)} {
		for p, b := range tree {
			if path.Base(p) != "maven-metadata.xml" {
				continue
			}
			md := parseMetadata(t, p, b)
			dir := path.Dir(p)
			switch {
			case len(md.Plugins) > 0:
				for _, pl := range md.Plugins {
					if !hasPrefix(tree, dir+"/"+pl.ArtifactID+"/") {
						t.Errorf("%s: %s names plugin %s, which the tree lacks", name, p, pl.ArtifactID)
					}
				}
			case len(md.Versioning.Snapshot) > 0:
				for _, sv := range md.Versioning.Snapshot {
					f := dir + "/" + md.ArtifactID + "-" + sv.Value + "." + sv.Extension
					if _, ok := tree[f]; !ok {
						t.Errorf("%s: %s names %s, which the tree lacks", name, p, f)
					}
				}
			default:
				if len(md.Versioning.Versions) == 0 {
					t.Errorf("%s: %s lists no version", name, p)
				}
				for _, v := range md.Versioning.Versions {
					if !hasPrefix(tree, dir+"/"+v+"/") {
						t.Errorf("%s: %s lists %s, which the tree lacks", name, p, v)
					}
				}
				if md.Versioning.Release != "" && !slices.Contains(md.Versioning.Versions, md.Versioning.Release) {
					t.Errorf("%s: %s names release %s outside its versions", name, p, md.Versioning.Release)
				}
			}
		}
	}
	md := parseMetadata(t, "g2 km-hello", mavenOverlay(t)["org/kissmirror/e2e/KMFAMILY/km-hello/maven-metadata.xml"])
	if md.Versioning.Release != "1.1" || !slices.Equal(md.Versioning.Versions, []string{"1.0", "1.1"}) {
		t.Errorf("g2's km-hello metadata is %+v, want release 1.1 of 1.0 and 1.1", md.Versioning)
	}
}

func hasPrefix(tree map[string][]byte, prefix string) bool {
	for p := range tree {
		if strings.HasPrefix(p, prefix) {
			return true
		}
	}
	return false
}

// TestMavenTreeModuleFile holds km-data's Gradle module file against its
// jar: Gradle reads the files of a variant from it.
func TestMavenTreeModuleFile(t *testing.T) {
	g1 := mavenTree(t, fixture.MavenGen1)
	dir := "org/kissmirror/e2e/KMFAMILY/km-data/1.0/"
	var module struct {
		Component struct{ Group, Module, Version string }
		Variants  []struct {
			Files []struct {
				Name, URL, SHA256, SHA1, MD5 string
				Size                         int
			}
		}
	}
	if err := json.Unmarshal(g1[dir+"km-data-1.0.module"], &module); err != nil {
		t.Fatal(err)
	}
	if module.Component.Group != "org.kissmirror.e2e.KMFAMILY" || module.Component.Module != "km-data" || module.Component.Version != "1.0" {
		t.Errorf("the module file is of %+v", module.Component)
	}
	if len(module.Variants) != 2 {
		t.Fatalf("the module file has %d variants, want apiElements and runtimeElements", len(module.Variants))
	}
	jar := g1[dir+"km-data-1.0.jar"]
	for _, v := range module.Variants {
		for _, f := range v.Files {
			if f.Name != "km-data-1.0.jar" || f.Size != len(jar) || f.SHA256 != hexOf(sha256.New, jar) ||
				f.SHA1 != hexOf(sha1.New, jar) || f.MD5 != hexOf(md5.New, jar) {
				t.Errorf("the module file names %+v, the jar is %d bytes, sha256 %s", f, len(jar), hexOf(sha256.New, jar))
			}
		}
	}
}

// mavenJarFile reads one entry of a jar.
func mavenJarFile(t *testing.T, jar []byte, name string) []byte {
	t.Helper()
	zr, err := zip.NewReader(bytes.NewReader(jar), int64(len(jar)))
	if err != nil {
		t.Fatal(err)
	}
	f, err := zr.Open(name)
	if err != nil {
		t.Fatalf("the jar has no %s: %v", name, err)
	}
	defer f.Close()
	b, err := io.ReadAll(f)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// TestMavenTreeJars holds what a row prints to what the jars hold, the
// plugins' descriptors to their coordinates, and the tampered jar to the
// good one.
func TestMavenTreeJars(t *testing.T) {
	g1, g2 := mavenTree(t, fixture.MavenGen1), mavenTree(t, fixture.MavenGen2)
	for _, c := range []struct {
		tree              map[string][]byte
		dir, artifact, v  string
		resource, version string
	}{
		{g1, "org/kissmirror/e2e/KMFAMILY/", "km-hello", "1.0", "hello", "1.0"},
		{g2, "org/kissmirror/e2e/KMFAMILY/", "km-hello", "1.1", "hello", "1.1"},
		{g1, "org/kissmirror/e2e/KMFAMILY/", "km-data", "1.0", "data", "1.0"},
		{g1, "androidx/kissmirror/KMFAMILY/", "km-core", "1.0", "core", "1.0"},
		{g1, "com/acme/KMFAMILY/", "km-private", "1.0", "private", "1.0"},
	} {
		jar := c.tree[c.dir+c.artifact+"/"+c.v+"/"+c.artifact+"-"+c.v+".jar"]
		got := strings.TrimSpace(string(mavenJarFile(t, jar, "km/"+c.resource+".txt")))
		if want := fixture.MavenOutput(c.artifact, c.version); got != want {
			t.Errorf("%s %s prints %q, want %q", c.artifact, c.v, got, want)
		}
	}
	plugin := mavenJarFile(t, g1["org/kissmirror/plugins/km-maven-plugin/1.0/km-maven-plugin-1.0.jar"], "META-INF/maven/plugin.xml")
	for _, want := range []string{"<groupId>org.kissmirror.plugins</groupId>", "<goal>run</goal>", "<phase>package</phase>"} {
		if !bytes.Contains(plugin, []byte(want)) {
			t.Errorf("km-maven-plugin's plugin.xml lacks %s", want)
		}
	}
	dep := mavenJarFile(t, g1["org/apache/maven/plugins/maven-dependency-plugin/3.7.0/maven-dependency-plugin-3.7.0.jar"], "META-INF/maven/plugin.xml")
	for _, want := range []string{"<goalPrefix>dependency</goalPrefix>", "<goal>get</goal>", "<version>3.7.0</version>"} {
		if !bytes.Contains(dep, []byte(want)) {
			t.Errorf("the dependency plugin stand-in's plugin.xml lacks %s", want)
		}
	}
	props := mavenJarFile(t, g1["org/kissmirror/plugins/km-gradle-plugin/1.0/km-gradle-plugin-1.0.jar"],
		"META-INF/gradle-plugins/"+fixture.MavenPluginID+".properties")
	if !bytes.Contains(props, []byte("implementation-class=org.kissmirror.fixture.gradle.HelloPlugin")) {
		t.Errorf("the Gradle plugin's properties are %q", props)
	}
	check := mavenJarFile(t, g1["com/github/ben-manes/gradle-versions-plugin/0.51.0/gradle-versions-plugin-0.51.0.jar"],
		"META-INF/gradle-plugins/"+fixture.MavenCheckPluginID+".properties")
	if !bytes.Contains(check, []byte("implementation-class=org.kissmirror.fixture.gradle.HelloPlugin")) {
		t.Errorf("the check plugin's properties are %q", check)
	}
	if _, ok := g1["com/github/ben-manes/versions/com.github.ben-manes.versions.gradle.plugin/"+fixture.MavenCheckPluginVersion+
		"/com.github.ben-manes.versions.gradle.plugin-"+fixture.MavenCheckPluginVersion+".pom"]; !ok {
		t.Error("the check plugin has no marker")
	}
	marker := g1["org/kissmirror/hello/org.kissmirror.hello.gradle.plugin/1.0/org.kissmirror.hello.gradle.plugin-1.0.pom"]
	if !bytes.Contains(marker, []byte("<artifactId>km-gradle-plugin</artifactId>")) {
		t.Error("the plugin marker does not depend on the plugin")
	}

	good := g1["org/kissmirror/e2e/KMFAMILY/km-hello/1.0/km-hello-1.0.jar"]
	bad, err := os.ReadFile("maven/tampered/org/kissmirror/e2e/KMFAMILY/km-hello/1.0/km-hello-1.0.jar")
	if err != nil {
		t.Fatal(err)
	}
	if len(bad) != len(good) || bytes.Equal(bad, good) {
		t.Errorf("the tampered jar is %d bytes, equal %v; want %d bytes and different", len(bad), bytes.Equal(bad, good), len(good))
	}
	diff := 0
	for i := range good {
		if good[i] != bad[i] {
			diff++
		}
	}
	if diff != 1 {
		t.Errorf("the tampered jar differs in %d bytes, want 1", diff)
	}
}

// mavenReq sends one request to the fixture's handler.
func mavenReq(t *testing.T, h http.Handler, method, p string, hdr ...string) *http.Response {
	t.Helper()
	rec := aptGet(t, h, method, p, hdr...)
	return rec.Result()
}

func mavenBody(t *testing.T, resp *http.Response) []byte {
	t.Helper()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// mavenFetch GETs a path as the mirror's upstream client would: redirects
// followed, at most three.
func mavenFetch(t *testing.T, h http.Handler, p string) (int, []byte) {
	t.Helper()
	for range 3 {
		resp := mavenReq(t, h, http.MethodGet, p)
		if resp.StatusCode != http.StatusSeeOther {
			return resp.StatusCode, mavenBody(t, resp)
		}
		loc, err := url.Parse(resp.Header.Get("Location"))
		if err != nil {
			t.Fatal(err)
		}
		p = loc.RequestURI()
	}
	t.Fatalf("%s redirects more than three times", p)
	return 0, nil
}

const (
	mavenCentral = "/maven2/"
	mavenGoogle  = "/dl/android/maven2/"
	mavenPortal  = "/m2/"
	mavenCompany = "/repository/company/"
)

func TestMavenServesFamilies(t *testing.T) {
	m := fixture.NewMaven(fixture.MavenOptions{Families: []string{"fam-a", "fam-b"}})
	h := m.Handler()
	dir := "org/kissmirror/e2e/fam-a/km-hello/1.0/"
	code, pom := mavenFetch(t, h, mavenCentral+dir+"km-hello-1.0.pom")
	if code != http.StatusOK {
		t.Fatalf("the family's POM answered %d", code)
	}
	if !bytes.Contains(pom, []byte("<groupId>"+fixture.MavenGroup("fam-a")+"</groupId>")) || bytes.Contains(pom, []byte("KMFAMILY")) {
		t.Errorf("the family's POM is not of its group:\n%s", pom)
	}
	_, sum := mavenFetch(t, h, mavenCentral+dir+"km-hello-1.0.pom.sha1")
	if string(sum) != hexOf(sha1.New, pom) {
		t.Errorf("the POM's .sha1 is %s, the POM served is %s", sum, hexOf(sha1.New, pom))
	}
	_, jar := mavenFetch(t, h, mavenCentral+dir+"km-hello-1.0.jar")
	_, jarSum := mavenFetch(t, h, mavenCentral+dir+"km-hello-1.0.jar.sha1")
	if string(jarSum) != hexOf(sha1.New, jar) {
		t.Error("the jar's .sha1 does not match the jar")
	}
	for _, p := range []string{
		mavenCentral + "org/kissmirror/e2e/KMFAMILY/km-hello/1.0/km-hello-1.0.pom", // the placeholder itself
		mavenCentral + "org/kissmirror/e2e/fam-c/km-hello/1.0/km-hello-1.0.pom",    // no such family
		mavenCentral + dir + "km-hello-1.0.jar.sha256",                             // Central has none
		mavenCentral + "org/kissmirror/e2e/fam-a/km-nosum/1.0/km-nosum-1.0.jar.sha1",
		mavenCentral + "com/acme/fam-a/km-private/1.0/km-private-1.0.jar", // the company's
		mavenCentral + "androidx/kissmirror/fam-a/km-core/1.0/km-core-1.0.jar",
		mavenCentral + dir,
		mavenCentral + "org/kissmirror/e2e/fam-a/../fam-b/km-hello/1.0/km-hello-1.0.pom",
		mavenGoogle + dir + "km-hello-1.0.jar", // Google's has androidx only
		mavenCompany + dir + "km-hello-1.0.jar",
		"/elsewhere/" + dir + "km-hello-1.0.jar",
	} {
		if code, _ := mavenFetch(t, h, p); code != http.StatusNotFound {
			t.Errorf("GET %s = %d, want 404", p, code)
		}
	}
	if code, _ := mavenFetch(t, h, mavenCentral+"org/kissmirror/e2e/fam-a/km-nosum/1.0/km-nosum-1.0.jar"); code != http.StatusOK {
		t.Errorf("km-nosum answered %d", code)
	}
	core := mavenGoogle + "androidx/kissmirror/fam-b/km-core/1.0/km-core-1.0.jar"
	_, coreJar := mavenFetch(t, h, core)
	if code, s := mavenFetch(t, h, core+".sha256"); code != http.StatusOK || string(s) != hexOf(sha256.New, coreJar) {
		t.Errorf("Google's .sha256 answered %d %s", code, s)
	}
	if resp := mavenReq(t, h, http.MethodPut, mavenCentral+dir+"km-hello-1.0.jar"); resp.StatusCode != http.StatusMethodNotAllowed {
		t.Errorf("PUT answered %d", resp.StatusCode)
	}
}

func TestMavenCompanyNeedsCredentials(t *testing.T) {
	m := fixture.NewMaven(fixture.MavenOptions{Families: []string{"fam-a"}, Username: "ci", Password: "secret"})
	h := m.Handler()
	p := mavenCompany + "com/acme/fam-a/km-private/1.0/km-private-1.0.jar"
	if resp := mavenReq(t, h, http.MethodGet, p); resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("without credentials: %d", resp.StatusCode)
	}
	req := func(user, pass string) int {
		r := httptest.NewRequest(http.MethodGet, p, nil)
		r.SetBasicAuth(user, pass)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		return rec.Code
	}
	if code := req("ci", "wrong"); code != http.StatusUnauthorized {
		t.Errorf("with a wrong password: %d", code)
	}
	if code := req("ci", "secret"); code != http.StatusOK {
		t.Errorf("with the credentials: %d", code)
	}
	// The central layout never asks for credentials.
	if code, _ := mavenFetch(t, h, mavenCentral+"org/kissmirror/e2e/fam-a/km-hello/1.0/km-hello-1.0.jar"); code != http.StatusOK {
		t.Errorf("Central's layout answered %d", code)
	}
}

func TestMavenSnapshot(t *testing.T) {
	m := fixture.NewMaven(fixture.MavenOptions{Families: []string{"fam-a"}})
	h := m.Handler()
	dir := mavenCompany + "com/acme/fam-a/km-snap/1.0-SNAPSHOT/"
	code, b := mavenFetch(t, h, dir+"maven-metadata.xml")
	if code != http.StatusOK {
		t.Fatalf("the snapshot's metadata answered %d", code)
	}
	md := parseMetadata(t, "snapshot", b)
	if md.GroupID != fixture.MavenCompanyGroup("fam-a") || len(md.Versioning.Snapshot) == 0 {
		t.Fatalf("the snapshot's metadata is %+v", md)
	}
	for _, sv := range md.Versioning.Snapshot {
		if code, _ := mavenFetch(t, h, dir+"km-snap-"+sv.Value+"."+sv.Extension); code != http.StatusOK {
			t.Errorf("%s of the snapshot answered %d", sv.Value, code)
		}
	}
}

func TestMavenPortalRedirects(t *testing.T) {
	m := fixture.NewMaven(fixture.MavenOptions{})
	h := m.Handler()
	marker := "org/kissmirror/hello/org.kissmirror.hello.gradle.plugin/1.0/org.kissmirror.hello.gradle.plugin-1.0.pom"
	if resp := mavenReq(t, h, http.MethodGet, mavenPortal+marker); resp.StatusCode != http.StatusOK {
		t.Errorf("the marker answered %d, want it served directly", resp.StatusCode)
	}
	jar := "org/kissmirror/plugins/km-gradle-plugin/1.0/km-gradle-plugin-1.0.jar"
	resp := mavenReq(t, h, http.MethodGet, mavenPortal+jar)
	loc := resp.Header.Get("Location")
	_, want := mavenFetch(t, h, mavenCentral+jar)
	if resp.StatusCode != http.StatusSeeOther ||
		loc != "/plugins-artifacts/org.kissmirror.plugins/km-gradle-plugin/1.0/"+hexOf(sha256.New, want)+"/km-gradle-plugin-1.0.jar" {
		t.Errorf("the plugin jar answered %d to %q", resp.StatusCode, loc)
	}
	if code, got := mavenFetch(t, h, mavenPortal+jar); code != http.StatusOK || !bytes.Equal(got, want) {
		t.Errorf("the redirected jar answered %d, same bytes %v", code, bytes.Equal(got, want))
	}
	if resp := mavenReq(t, h, http.MethodGet, mavenPortal+jar+".sha1"); resp.StatusCode != http.StatusOK {
		t.Errorf("the plugin's .sha1 answered %d, want it served directly", resp.StatusCode)
	}
	// The settings plugin's marker is the Portal's own, and so is its jar.
	settings := "org/gradle/toolchains/foojay-resolver-convention/org.gradle.toolchains.foojay-resolver-convention.gradle.plugin/1.0.0/org.gradle.toolchains.foojay-resolver-convention.gradle.plugin-1.0.0.pom"
	if resp := mavenReq(t, h, http.MethodGet, mavenPortal+settings); resp.StatusCode != http.StatusOK {
		t.Errorf("the settings plugin's marker answered %d, want it served directly", resp.StatusCode)
	}
	settingsJar := "org/gradle/toolchains/foojay-resolver/1.0.0/foojay-resolver-1.0.0.jar"
	if resp := mavenReq(t, h, http.MethodGet, mavenPortal+settingsJar); resp.StatusCode != http.StatusSeeOther ||
		!strings.HasPrefix(resp.Header.Get("Location"), "/plugins-artifacts/org.gradle.toolchains/foojay-resolver/1.0.0/") {
		t.Errorf("the settings plugin's jar answered %d to %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	// The .sha256 goes to Central, which has none, and so does any path of
	// another artifact.
	for _, p := range []string{jar + ".sha256", "org/apache/commons/commons-lang3/3.17.0/commons-lang3-3.17.0.jar"} {
		resp := mavenReq(t, h, http.MethodGet, mavenPortal+p)
		if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != mavenCentral+p {
			t.Errorf("%s answered %d to %q, want 303 to Central", p, resp.StatusCode, resp.Header.Get("Location"))
		}
	}
	if code, _ := mavenFetch(t, h, mavenPortal+jar+".sha256"); code != http.StatusNotFound {
		t.Errorf("the plugin's .sha256, followed, answered %d", code)
	}
	if resp := mavenReq(t, h, http.MethodGet, "/plugins-artifacts/org.kissmirror.plugins/km-gradle-plugin/1.0/"+
		strings.Repeat("0", 64)+"/km-gradle-plugin-1.0.jar"); resp.StatusCode != http.StatusNotFound {
		t.Errorf("a file host path with the wrong sha256 answered %d", resp.StatusCode)
	}
}

func TestMavenGenerations(t *testing.T) {
	m := fixture.NewMaven(fixture.MavenOptions{Families: []string{"fam-a", "fam-b"}})
	h := m.Handler()
	md := mavenCentral + "org/kissmirror/e2e/fam-a/km-hello/maven-metadata.xml"
	v11 := mavenCentral + "org/kissmirror/e2e/fam-a/km-hello/1.1/km-hello-1.1.jar"
	resp := mavenReq(t, h, http.MethodGet, md)
	etag := resp.Header.Get("ETag")
	if got := parseMetadata(t, "g1", mavenBody(t, resp)); got.Versioning.Release != "1.0" || got.GroupID != fixture.MavenGroup("fam-a") {
		t.Errorf("g1's metadata is %+v", got)
	}
	if resp := mavenReq(t, h, http.MethodGet, md, "If-None-Match", etag); resp.StatusCode != http.StatusNotModified {
		t.Errorf("a revalidation before the push answered %d", resp.StatusCode)
	}
	if code, _ := mavenFetch(t, h, v11); code != http.StatusNotFound {
		t.Errorf("1.1 before the push answered %d", code)
	}
	if err := m.SetGeneration("fam-a", fixture.MavenGen2); err != nil {
		t.Fatal(err)
	}
	resp = mavenReq(t, h, http.MethodGet, md, "If-None-Match", etag)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("a revalidation after the push answered %d", resp.StatusCode)
	}
	body := mavenBody(t, resp)
	if got := parseMetadata(t, "g2", body); got.Versioning.Release != "1.1" {
		t.Errorf("g2's metadata is %+v", got)
	}
	if _, sum := mavenFetch(t, h, md+".sha1"); string(sum) != hexOf(sha1.New, body) {
		t.Error("g2's metadata .sha1 does not match it")
	}
	if code, jar := mavenFetch(t, h, v11); code != http.StatusOK ||
		strings.TrimSpace(string(mavenJarFile(t, jar, "km/hello.txt"))) != fixture.MavenOutput("km-hello", "1.1") {
		t.Errorf("1.1 after the push answered %d", code)
	}
	if code, _ := mavenFetch(t, h, strings.Replace(v11, "fam-a", "fam-b", 1)); code != http.StatusNotFound {
		t.Errorf("the other family saw the push: %d", code)
	}
	if m.Generation("fam-a") != fixture.MavenGen2 || m.SetGeneration("fam-a", "g3") == nil || m.SetGeneration("nope", fixture.MavenGen2) == nil {
		t.Error("SetGeneration and Generation disagree")
	}
}

func TestMavenTamper(t *testing.T) {
	m := fixture.NewMaven(fixture.MavenOptions{Families: []string{"fam-a", "fam-b"}})
	h := m.Handler()
	jar := mavenCentral + "org/kissmirror/e2e/fam-a/km-hello/1.0/km-hello-1.0.jar"
	_, good := mavenFetch(t, h, jar)
	m.TamperJar("fam-a", true)
	_, bad := mavenFetch(t, h, jar)
	_, sum := mavenFetch(t, h, jar+".sha1")
	if bytes.Equal(bad, good) || len(bad) != len(good) {
		t.Errorf("the tampered family serves the good jar, or another size")
	}
	if string(sum) != hexOf(sha1.New, good) {
		t.Error("the tampered family's .sha1 is not the good jar's")
	}
	if _, other := mavenFetch(t, h, strings.Replace(jar, "fam-a", "fam-b", 1)); !bytes.Equal(other, good) {
		t.Error("the other family is tampered too")
	}
	m.TamperJar("fam-a", false)
	if _, again := mavenFetch(t, h, jar); !bytes.Equal(again, good) {
		t.Error("the family serves the tampered jar after TamperJar(false)")
	}
}

func TestMavenCounts(t *testing.T) {
	m := fixture.NewMaven(fixture.MavenOptions{Families: []string{"fam-a", "fam-b"}})
	h := m.Handler()
	dir := mavenCentral + "org/kissmirror/e2e/fam-a/km-hello/"
	for _, p := range []string{dir + "1.0/km-hello-1.0.jar", dir + "1.0/km-hello-1.0.jar", dir + "1.0/km-hello-1.0.jar.sha1",
		dir + "1.0/km-hello-1.0.pom", dir + "maven-metadata.xml", mavenCentral + "org/kissmirror/e2e/fam-b/km-data/1.0/km-data-1.0.jar"} {
		mavenReq(t, h, http.MethodGet, p)
	}
	mavenReq(t, h, http.MethodHead, dir+"1.0/km-hello-1.0.pom")
	c := m.Snapshot()
	if n := c.MavenArtifacts("fam-a"); n != 3 {
		t.Errorf("fam-a's artifacts: %d, want 3 (%v)", n, c.Paths())
	}
	if n := c.MavenArtifactRepeats("fam-a"); n != 2 {
		t.Errorf("fam-a's repeats: %d, want 2", n)
	}
	if n := c.MavenMetadata("fam-a"); n != 1 {
		t.Errorf("fam-a's metadata: %d, want 1", n)
	}
	if n := c[fixture.HeadKey(dir+"1.0/km-hello-1.0.pom")]; n != 1 {
		t.Errorf("the HEAD was counted %d times", n)
	}
	if n := c.MavenArtifacts("fam-b"); n != 1 {
		t.Errorf("fam-b's artifacts: %d, want 1", n)
	}
	zero, one := 0, 1
	e := fixture.MavenExpect{ArtifactsFirstMin: 3, ArtifactsLast: &zero, ArtifactRepeatsMax: &one, MetadataMin: 2}
	if got := e.Check("fam-a", c, fixture.Counts{}, c); len(got) != 2 {
		t.Errorf("Check found %d failures, want the repeat and the metadata: %v", len(got), got)
	}
	for p, want := range map[string]string{
		"/maven2/a/b/maven-metadata.xml":       fixture.MavenClassMetadata,
		"/maven2/a/b/maven-metadata.xml.sha1":  fixture.MavenClassChecksum,
		"/maven2/a/b/1/b-1.jar.asc":            fixture.MavenClassChecksum,
		"/maven2/a/b/1/b-1.jar.sha256":         fixture.MavenClassChecksum,
		"/maven2/a/b/1/b-1.module":             fixture.MavenClassArtifact,
		"/plugins-artifacts/a/b/1/abc/b-1.jar": fixture.MavenClassArtifact,
	} {
		if got := fixture.MavenClass(p); got != want {
			t.Errorf("MavenClass(%s) = %s, want %s", p, got, want)
		}
	}
}

func TestMavenUpstreamURLs(t *testing.T) {
	m := fixture.NewMaven(fixture.MavenOptions{})
	if got := fixture.MavenPresets(); !slices.Equal(got, []string{"company", "dl.google.com-maven", "plugins.gradle.org", "repo1.maven.org"}) {
		t.Errorf("MavenPresets() = %v", got)
	}
	for preset, want := range map[string]string{
		"repo1.maven.org": "/maven2/", "dl.google.com-maven": "/dl/android/maven2/",
		"plugins.gradle.org": "/m2/", fixture.MavenCompany: "/repository/company/",
	} {
		if got := m.UpstreamURL(preset); got != want {
			t.Errorf("UpstreamURL(%s) = %s, want %s (no listener: an empty base)", preset, got, want)
		}
	}
	defer func() {
		if recover() == nil {
			t.Error("NewMaven accepted a family that is no group segment")
		}
	}()
	fixture.NewMaven(fixture.MavenOptions{Families: []string{"Bad_Family"}})
}

// Central's layout serves a .meta/prefixes.txt, as Central does, which
// lists no com/ prefix; the other layouts serve none.
func TestMavenCentralPrefixes(t *testing.T) {
	h := fixture.NewMaven(fixture.MavenOptions{Families: []string{"fam-a"}}).Handler()
	code, body := mavenFetch(t, h, mavenCentral+".meta/prefixes.txt")
	if code != http.StatusOK || string(body) != fixture.MavenCentralPrefixes {
		t.Fatalf("Central's prefixes answered %d %q", code, body)
	}
	if !strings.HasPrefix(string(body), "## repository-prefixes/2.0\n") || strings.Contains(string(body), "\n/com") {
		t.Errorf("the prefixes are not Maven 4's format without com/: %q", body)
	}
	for _, p := range []string{mavenGoogle + ".meta/prefixes.txt", mavenCompany + ".meta/prefixes.txt", mavenCentral + ".meta/prefixes.txt.sha1"} {
		if code, _ := mavenFetch(t, h, p); code != http.StatusNotFound {
			t.Errorf("GET %s = %d, want 404", p, code)
		}
	}
}
