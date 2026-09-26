package fixture_test

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"crypto"
	"crypto/rsa"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/pem"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jonhicks/kissmirror/test/e2e/fixture"
)

// The apk fixture is what every apk row believes: an index that names bytes
// the fixture does not serve would read as a mirror failure. These tests hold
// the whole chain with the standard library alone, under every layout and in
// both generations: the index's signature by the committed key, each entry's
// size and Q1 against the package file served, each Alpine-form package's
// own signature over its control part (the Wolfi form's packages are not
// signed, as Wolfi's are not: apk spec §4.5), and .PKGINFO's datahash over
// its data part. apk itself is the manual check of gen.sh and every row.

// apkLayout is one repository directory the fixture serves: the preset whose
// root it is under, the path below the root up to the architecture, the
// signature type of its indexes, and whether its packages are signed.
type apkLayout struct {
	preset, sub, sigType string
	signed               bool
}

var apkLayouts = []apkLayout{
	{"dl-cdn.alpinelinux.org", "v3.24/main/", "RSA", true},
	{"dl-cdn.alpinelinux.org", "v3.21/main/", "RSA", true},
	{"dl-cdn.alpinelinux.org", "edge/main/", "RSA", true},
	{"packages.wolfi.dev", "", "RSA256", false},
	{"apk.cgr.dev", "", "RSA256", false},
	{fixture.APKPrivate, "", "RSA256", false},
}

// apkFetch GETs a package file as the mirror's upstream client would: a
// 303 of the Chainguard layout is followed, once, to the storage object it
// names, query and all.
func apkFetch(t *testing.T, h http.Handler, p string) []byte {
	t.Helper()
	rec := aptGet(t, h, http.MethodGet, p)
	if rec.Code == http.StatusSeeOther {
		loc, err := url.Parse(rec.Header().Get("Location"))
		if err != nil {
			t.Fatal(err)
		}
		return mustGet(t, h, loc.RequestURI())
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("GET %s = %d", p, rec.Code)
	}
	return rec.Body.Bytes()
}

func (l apkLayout) dir(a *fixture.APK, family, arch string) string {
	return a.UpstreamURL(family, l.preset) + l.sub + arch + "/"
}

// apkMembers splits a file made of concatenated gzip members into the
// members' compressed bytes. A bytes.Reader is an io.ByteReader, so the gzip
// reader never reads past the member it is on.
func apkMembers(t *testing.T, b []byte) [][]byte {
	t.Helper()
	r := bytes.NewReader(b)
	var out [][]byte
	for r.Len() > 0 {
		start := len(b) - r.Len()
		zr, err := gzip.NewReader(r)
		if err != nil {
			t.Fatalf("member %d: %v", len(out)+1, err)
		}
		zr.Multistream(false)
		if _, err := io.Copy(io.Discard, zr); err != nil {
			t.Fatalf("member %d: %v", len(out)+1, err)
		}
		out = append(out, b[start:len(b)-r.Len()])
	}
	return out
}

// apkTar reads a member's tar entries. The parts of an apk file are cut
// tars, with no end-of-archive blocks, which archive/tar reads as the end.
func apkTar(t *testing.T, member []byte) map[string][]byte {
	t.Helper()
	zr, err := gzip.NewReader(bytes.NewReader(member))
	if err != nil {
		t.Fatal(err)
	}
	tr := tar.NewReader(zr)
	out := map[string][]byte{}
	for {
		h, err := tr.Next()
		if err == io.EOF || err == io.ErrUnexpectedEOF {
			return out
		}
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(tr)
		if err != nil {
			t.Fatal(err)
		}
		out[h.Name] = body
	}
}

var apkPublicKey = func() *rsa.PublicKey {
	block, _ := pem.Decode(fixture.APKKey())
	if block == nil {
		panic("APKKey is not PEM")
	}
	k, err := x509.ParsePKIXPublicKey(block.Bytes)
	if err != nil {
		panic(err)
	}
	return k.(*rsa.PublicKey)
}()

// apkCheckSignature checks the signature member of an index or a package:
// one entry, .SIGN.<type>.<APKKeyName>, an RSA PKCS#1 v1.5 signature over
// signed, SHA-1 for RSA and SHA-256 for RSA256.
func apkCheckSignature(t *testing.T, what string, member, signed []byte, sigType string) {
	t.Helper()
	entries := apkTar(t, member)
	name := ".SIGN." + sigType + "." + fixture.APKKeyName
	sig, ok := entries[name]
	if len(entries) != 1 || !ok {
		t.Fatalf("%s: the signature member holds %v, want %s alone", what, slices.Sorted(mapKeys(entries)), name)
	}
	var err error
	switch sigType {
	case "RSA":
		sum := sha1.Sum(signed)
		err = rsa.VerifyPKCS1v15(apkPublicKey, crypto.SHA1, sum[:], sig)
	case "RSA256":
		sum := sha256.Sum256(signed)
		err = rsa.VerifyPKCS1v15(apkPublicKey, crypto.SHA256, sum[:], sig)
	}
	if err != nil {
		t.Errorf("%s: %s does not verify with the committed key: %v", what, name, err)
	}
}

func mapKeys(m map[string][]byte) func(func(string) bool) {
	return func(yield func(string) bool) {
		for k := range m {
			if !yield(k) {
				return
			}
		}
	}
}

// apkIndex reads a served APKINDEX.tar.gz: it checks the signature and
// returns the stanzas, one map of the single-letter fields each.
func apkIndex(t *testing.T, body []byte, sigType string) (desc string, stanzas []map[string]string) {
	t.Helper()
	members := apkMembers(t, body)
	if len(members) != 2 {
		t.Fatalf("the index has %d gzip members, want 2 (the signature, then the index)", len(members))
	}
	apkCheckSignature(t, "the index", members[0], members[1], sigType)
	entries := apkTar(t, members[1])
	text, ok := entries["APKINDEX"]
	if !ok {
		t.Fatalf("the index member holds %v, no APKINDEX", slices.Sorted(mapKeys(entries)))
	}
	for _, para := range strings.Split(strings.TrimSpace(string(text)), "\n\n") {
		if para == "" {
			continue
		}
		s := map[string]string{}
		for _, line := range strings.Split(para, "\n") {
			k, v, ok := strings.Cut(line, ":")
			if !ok || len(k) != 1 {
				t.Fatalf("an APKINDEX line is not <letter>:<value>: %q", line)
			}
			s[k] = v
		}
		stanzas = append(stanzas, s)
	}
	return string(entries["DESCRIPTION"]), stanzas
}

// apkPackage checks a package file against its index entry and itself, and
// returns its data part's files. A signed package is three gzip members
// (signature, control, data), an unsigned one two (control, data).
func apkPackage(t *testing.T, name string, body []byte, entry map[string]string, signed bool) (pkginfo map[string]string, data map[string][]byte) {
	t.Helper()
	if n, _ := strconv.Atoi(entry["S"]); n != len(body) {
		t.Errorf("%s: %d bytes, the index says S:%s", name, len(body), entry["S"])
	}
	members := apkMembers(t, body)
	if signed {
		if len(members) != 3 {
			t.Fatalf("%s has %d gzip members, want 3 (signature, control, data)", name, len(members))
		}
		apkCheckSignature(t, name, members[0], members[1], "RSA")
		members = members[1:]
	} else if len(members) != 2 || strings.HasPrefix(firstEntry(t, members[0]), ".SIGN.") {
		t.Fatalf("%s has %d gzip members, the first holding %q, want 2 (control, data) and no signature", name, len(members), firstEntry(t, members[0]))
	}
	q1 := sha1.Sum(members[0])
	if want := "Q1" + base64.StdEncoding.EncodeToString(q1[:]); entry["C"] != want || fixture.APKQ1(body) != want {
		t.Errorf("%s: the control part's SHA-1 is %s, the index says C:%s, APKQ1 %s", name, want, entry["C"], fixture.APKQ1(body))
	}
	pkginfo = map[string]string{}
	sc := bufio.NewScanner(bytes.NewReader(apkTar(t, members[0])[".PKGINFO"]))
	for sc.Scan() {
		if k, v, ok := strings.Cut(sc.Text(), " = "); ok && !strings.HasPrefix(k, "#") {
			pkginfo[k] = v
		}
	}
	if pkginfo["pkgname"] != entry["P"] || pkginfo["pkgver"] != entry["V"] {
		t.Errorf("%s: .PKGINFO names %s %s, the index %s %s", name, pkginfo["pkgname"], pkginfo["pkgver"], entry["P"], entry["V"])
	}
	sum := sha256.Sum256(members[1])
	if got := hex.EncodeToString(sum[:]); pkginfo["datahash"] != got {
		t.Errorf("%s: the data part's sha256 is %s, .PKGINFO says datahash = %s", name, got, pkginfo["datahash"])
	}
	return pkginfo, apkTar(t, members[1])
}

// firstEntry is the name of the first tar entry of a gzip member.
func firstEntry(t *testing.T, member []byte) string {
	t.Helper()
	zr, err := gzip.NewReader(bytes.NewReader(member))
	if err != nil {
		t.Fatal(err)
	}
	h, err := tar.NewReader(zr).Next()
	if err != nil {
		t.Fatal(err)
	}
	return h.Name
}

func TestAPKRepositoryChain(t *testing.T) {
	for _, gen := range []string{fixture.APKGen1, fixture.APKGen2} {
		a := fixture.NewAPK(fixture.APKOptions{Families: []string{"fam"}})
		if err := a.SetGeneration("fam", gen); err != nil {
			t.Fatal(err)
		}
		h := a.Handler()
		for _, l := range apkLayouts {
			for _, arch := range fixture.APKArches {
				t.Run(gen+"/"+l.preset+"/"+l.sub+arch, func(t *testing.T) {
					dir := l.dir(a, "fam", arch)
					desc, stanzas := apkIndex(t, mustGet(t, h, dir+"APKINDEX.tar.gz"), l.sigType)
					if !strings.Contains(desc, gen) {
						t.Errorf("the index's DESCRIPTION %q does not name %s", desc, gen)
					}
					var files []string
					for _, s := range stanzas {
						file := s["P"] + "-" + s["V"] + ".apk"
						files = append(files, file)
						if s["A"] != arch {
							t.Errorf("%s is listed as A:%s in the %s index", file, s["A"], arch)
						}
						pkginfo, data := apkPackage(t, file, apkFetch(t, h, dir+file), s, l.signed)
						switch s["P"] {
						case fixture.APKPackage:
							script := string(data["usr/bin/km-hello"])
							if want := "KM-APK-OK " + gen + " " + arch + " data="; !strings.Contains(script, want) {
								t.Errorf("km-hello prints %q, want %q", script, want)
							}
							if s["D"] != fixture.APKDataPackage || pkginfo["depend"] != fixture.APKDataPackage {
								t.Errorf("km-hello depends on D:%q, depend = %q", s["D"], pkginfo["depend"])
							}
						case fixture.APKDataPackage:
							if got := string(data["usr/share/km-data/version"]); got != fixture.APKDataRelease+"\n" {
								t.Errorf("km-data holds version %q", got)
							}
						}
					}
					slices.Sort(files)
					if want := fixture.APKFiles(gen); !slices.Equal(files, want) {
						t.Errorf("the index lists %v, want %v", files, want)
					}
				})
			}
		}
	}
}

func TestAPKPushDropsTheOldRelease(t *testing.T) {
	a := fixture.NewAPK(fixture.APKOptions{Families: []string{"fam"}})
	h := a.Handler()
	for _, l := range apkLayouts {
		dir := l.dir(a, "fam", "x86_64")
		r0, r1 := dir+"km-hello-1.0-r0.apk", dir+"km-hello-1.0-r1.apk"
		if err := a.SetGeneration("fam", fixture.APKGen1); err != nil {
			t.Fatal(err)
		}
		g1Index := mustGet(t, h, dir+"APKINDEX.tar.gz")
		apkFetch(t, h, r0)
		if rec := aptGet(t, h, http.MethodGet, r1); rec.Code != http.StatusNotFound {
			t.Errorf("g1 serves %s: %d", r1, rec.Code)
		}
		if err := a.SetGeneration("fam", fixture.APKGen2); err != nil {
			t.Fatal(err)
		}
		if bytes.Equal(mustGet(t, h, dir+"APKINDEX.tar.gz"), g1Index) {
			t.Errorf("%s: the index did not change across the push", dir)
		}
		apkFetch(t, h, r1)
		if rec := aptGet(t, h, http.MethodGet, r0); rec.Code != http.StatusNotFound {
			t.Errorf("g2 still serves %s: %d, want 404 as a push leaves it", r0, rec.Code)
		}
		apkFetch(t, h, dir+"km-data-1.0-r0.apk")
	}
}

func TestAPKEmptySections(t *testing.T) {
	a := fixture.NewAPK(fixture.APKOptions{Families: []string{"fam"}})
	h := a.Handler()
	for _, section := range []string{"community", "testing"} {
		for _, arch := range fixture.APKArches {
			dir := a.UpstreamURL("fam", "dl-cdn.alpinelinux.org") + "v3.22/" + section + "/" + arch + "/"
			if _, stanzas := apkIndex(t, mustGet(t, h, dir+"APKINDEX.tar.gz"), "RSA"); len(stanzas) != 0 {
				t.Errorf("%s lists %d packages, want none", dir, len(stanzas))
			}
			if rec := aptGet(t, h, http.MethodGet, dir+"km-hello-1.0-r0.apk"); rec.Code != http.StatusNotFound {
				t.Errorf("%s serves a package: %d", dir, rec.Code)
			}
		}
	}
}

func TestAPKTamperPackages(t *testing.T) {
	a := fixture.NewAPK(fixture.APKOptions{Families: []string{"fam", "other"}})
	h := a.Handler()
	for _, l := range apkLayouts {
		dir := l.dir(a, "fam", "x86_64")
		pkg := dir + "km-hello-1.0-r0.apk"
		arm := l.dir(a, "fam", "aarch64") + "km-hello-1.0-r0.apk"
		index := mustGet(t, h, dir+"APKINDEX.tar.gz")
		good, goodARM := apkFetch(t, h, pkg), apkFetch(t, h, arm)

		a.TamperPackages("fam", true)
		bad := apkFetch(t, h, pkg)
		if len(bad) != len(good) || bytes.Equal(bad, good) {
			t.Fatalf("%s: the tampered copy is not the same size with other bytes", pkg)
		}
		if !bytes.Equal(mustGet(t, h, dir+"APKINDEX.tar.gz"), index) {
			t.Error("tampering altered an index")
		}
		if !bytes.Equal(apkFetch(t, h, arm), goodARM) {
			t.Error("tampering altered aarch64's package, which has no tampered copy")
		}
		if !bytes.Equal(apkFetch(t, h, "/other/"+strings.TrimPrefix(pkg, "/fam/")), good) {
			t.Error("tampering one family altered another")
		}
		// What only a verifier of the data part catches (apk spec §4.5):
		// the size and the control part are the index's, the datahash is
		// not. The flipped byte is inside the data part's deflate stream,
		// which then no longer inflates: the parts are cut where the good
		// copy's end.
		goodM := apkMembers(t, good)
		control := goodM[len(goodM)-2]
		head := len(good) - len(goodM[len(goodM)-1])
		if !bytes.Equal(bad[:head], good[:head]) {
			t.Fatal("the tampered copy's signature or control part differs from the good one's")
		}
		info := map[string]string{}
		for _, line := range strings.Split(string(apkTar(t, control)[".PKGINFO"]), "\n") {
			if k, v, ok := strings.Cut(line, " = "); ok {
				info[k] = v
			}
		}
		sum := sha256.Sum256(bad[head:])
		if hex.EncodeToString(sum[:]) == info["datahash"] {
			t.Error("the tampered copy still matches its datahash")
		}

		a.TamperPackages("fam", false)
		if !bytes.Equal(apkFetch(t, h, pkg), good) {
			t.Error("the package file did not come back whole")
		}
	}
}

func TestAPKFamiliesAreSeparate(t *testing.T) {
	a := fixture.NewAPK(fixture.APKOptions{Families: []string{"one", "two"}})
	h := a.Handler()
	if err := a.SetGeneration("two", fixture.APKGen2); err != nil {
		t.Fatal(err)
	}
	if a.Generation("one") != fixture.APKGen1 || a.Generation("two") != fixture.APKGen2 {
		t.Fatalf("generations = %s, %s", a.Generation("one"), a.Generation("two"))
	}
	one := mustGet(t, h, "/one/os/x86_64/APKINDEX.tar.gz")
	two := mustGet(t, h, "/two/os/x86_64/APKINDEX.tar.gz")
	if bytes.Equal(one, two) {
		t.Error("moving one family moved the other")
	}
	if err := a.SetGeneration("three", fixture.APKGen2); err == nil {
		t.Error("SetGeneration accepted an unknown family")
	}
	if err := a.SetGeneration("one", "g3"); err == nil {
		t.Error("SetGeneration accepted an unknown generation")
	}
	for _, p := range []string{
		"/three/os/x86_64/APKINDEX.tar.gz",           // an unknown family
		"/one/os/riscv64/APKINDEX.tar.gz",            // an architecture the fixture has not
		"/one/alpine/v3/main/x86_64/APKINDEX.tar.gz", // not a branch
		"/one/alpine/v3.24/extra/x86_64/APKINDEX.tar.gz",
		"/one/alpine/v3.24/main/x86_64/",            // a listing
		"/one/alpine/v3.24/main/x86_64",             // a directory
		"/one/alpine/x86_64/APKINDEX.tar.gz",        // the Wolfi layout under Alpine's root
		"/one/os/v3.24/main/x86_64/APKINDEX.tar.gz", // the Alpine layout under Wolfi's root
		"/one/os/x86_64/km-hello-9.9-r0.apk",
		"/one/os/x86_64/README",
	} {
		if rec := aptGet(t, h, http.MethodGet, p); rec.Code != http.StatusNotFound {
			t.Errorf("GET %s = %d, want 404", p, rec.Code)
		}
	}
}

func TestAPKRevalidationAndMethods(t *testing.T) {
	a := fixture.NewAPK(fixture.APKOptions{Families: []string{"fam"}})
	h := a.Handler()
	for _, l := range apkLayouts {
		p := l.dir(a, "fam", "x86_64") + "APKINDEX.tar.gz"
		if err := a.SetGeneration("fam", fixture.APKGen1); err != nil {
			t.Fatal(err)
		}
		first := aptGet(t, h, http.MethodGet, p)
		etag, lm := first.Header().Get("ETag"), first.Header().Get("Last-Modified")
		if etag == "" || lm == "" {
			t.Fatalf("%s has no validators: %v", p, first.Header())
		}
		if rec := aptGet(t, h, http.MethodGet, p, "If-None-Match", etag); rec.Code != http.StatusNotModified {
			t.Errorf("%s: If-None-Match = %d, want 304", p, rec.Code)
		}
		if rec := aptGet(t, h, http.MethodGet, p, "If-Modified-Since", lm); rec.Code != http.StatusNotModified {
			t.Errorf("%s: If-Modified-Since = %d, want 304", p, rec.Code)
		}
		// Wolfi's no-store, which the mirror's ttl overrides (spec §4.2).
		noStore := first.Header().Get("Cache-Control") == "no-store"
		if want := l.preset == "packages.wolfi.dev" || l.preset == fixture.APKPrivate; noStore != want {
			t.Errorf("%s: Cache-Control %q, want no-store %v", p, first.Header().Get("Cache-Control"), want)
		}
		if err := a.SetGeneration("fam", fixture.APKGen2); err != nil {
			t.Fatal(err)
		}
		for _, hdr := range [][]string{{"If-None-Match", etag}, {"If-Modified-Since", lm}} {
			if rec := aptGet(t, h, http.MethodGet, p, hdr...); rec.Code != http.StatusOK || bytes.Equal(rec.Body.Bytes(), first.Body.Bytes()) {
				t.Errorf("%s: %s after the push = %d, want 200 and g2's index", p, hdr[0], rec.Code)
			}
		}
	}
	p := "/fam/os/x86_64/APKINDEX.tar.gz"
	if rec := aptGet(t, h, http.MethodPost, p); rec.Code != http.StatusMethodNotAllowed || rec.Header().Get("Allow") != "GET, HEAD" {
		t.Errorf("POST = %d, Allow %q", rec.Code, rec.Header().Get("Allow"))
	}
	pkg := "/fam/os/aarch64/km-data-1.0-r0.apk"
	if rec := aptGet(t, h, http.MethodHead, pkg); rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "application/octet-stream" {
		t.Errorf("HEAD %s = %d, %q", pkg, rec.Code, rec.Header().Get("Content-Type"))
	}
	c := a.Snapshot()
	if c[fixture.HeadKey(pkg)] != 1 || c[pkg] != 0 {
		t.Errorf("a HEAD is counted as %v", c.Paths())
	}
}

func TestAPKKeys(t *testing.T) {
	a := fixture.NewAPK(fixture.APKOptions{Families: []string{"fam"}})
	h := a.Handler()
	if !bytes.HasPrefix(fixture.APKKey(), []byte("-----BEGIN PUBLIC KEY-----")) {
		t.Fatalf("APKKey is not a PEM public key: %q", fixture.APKKey())
	}
	if n := apkPublicKey.N.BitLen(); n < 2048 {
		t.Errorf("the key is %d bits", n)
	}
	for _, p := range []string{
		"/fam/os/wolfi-signing.rsa.pub",
		"/fam/alpine/" + fixture.APKKeyName,
		"/fam/private/acme@example.com-1234abcd.rsa.pub",
	} {
		if got := mustGet(t, h, p); !bytes.Equal(got, fixture.APKKey()) {
			t.Errorf("%s does not serve the test key", p)
		}
	}
}

func TestAPKClass(t *testing.T) {
	for p, want := range map[string]string{
		"/f/alpine/v3.24/main/x86_64/APKINDEX.tar.gz":          fixture.APKClassIndex,
		"/f/os/aarch64/APKINDEX.tar.gz":                        fixture.APKClassIndex,
		"/f/alpine/v3.24/main/x86_64/km-hello-1.0-r0.apk":      fixture.APKClassPackage,
		"/f/os/x86_64/km-data-1.0-r0.apk":                      fixture.APKClassPackage,
		"/f/os/wolfi-signing.rsa.pub":                          fixture.APKClassOther,
		"/f/alpine/v3.24/main/x86_64/":                         fixture.APKClassOther,
		"/f/alpine/v3.24/releases/x86_64/latest-releases.yaml": fixture.APKClassOther,
	} {
		if got := fixture.APKClass(p); got != want {
			t.Errorf("APKClass(%s) = %s, want %s", p, got, want)
		}
	}
}

func TestAPKCountsAndExpect(t *testing.T) {
	a := fixture.NewAPK(fixture.APKOptions{Families: []string{"one", "two"}})
	h := a.Handler()
	for _, fam := range []string{"one", "two"} {
		mustGet(t, h, "/"+fam+"/alpine/v3.24/main/x86_64/APKINDEX.tar.gz")
	}
	mustGet(t, h, "/one/alpine/v3.24/main/x86_64/km-hello-1.0-r0.apk")
	mustGet(t, h, "/one/alpine/v3.24/main/x86_64/km-data-1.0-r0.apk")
	mid := a.Snapshot()
	mustGet(t, h, "/one/alpine/v3.24/main/x86_64/APKINDEX.tar.gz")
	mustGet(t, h, "/one/alpine/v3.24/main/x86_64/km-hello-1.0-r0.apk")
	aptGet(t, h, http.MethodGet, "/one/alpine/v3.24/main/x86_64/km-hello-9.9-r0.apk") // a 404 is still asked
	total := a.Snapshot()
	runs := []fixture.Counts{mid, total.Since(mid)}

	if n := total.APKPackages("one"); n != 4 {
		t.Errorf("APKPackages(one) = %d, want 4 (%v)", n, total.Paths())
	}
	if n := total.APKPackages("two"); n != 0 {
		t.Errorf("APKPackages(two) = %d, want 0", n)
	}
	if n := total.APKIndexes("one"); n != 2 {
		t.Errorf("APKIndexes(one) = %d, want 2", n)
	}
	if n := total.APKPackageRepeats("one"); n != 2 {
		t.Errorf("APKPackageRepeats(one) = %d, want 2", n)
	}

	zero, one := 0, 1
	pass := fixture.APKExpect{PackagesFirstMin: 2, IndexesMin: 1, IndexesLast: &one}
	if errs := pass.Check("one", runs[0], runs[1], total); len(errs) != 0 {
		t.Errorf("a satisfied expectation failed: %v", errs)
	}
	fail := fixture.APKExpect{PackagesFirstMin: 3, PackagesLast: &zero, PackageRepeatsMax: &one, IndexesMin: 3, IndexesLast: &zero}
	if errs := fail.Check("one", runs[0], runs[1], total); len(errs) != 5 {
		t.Errorf("an unsatisfied expectation reported %d failures, want 5: %v", len(errs), errs)
	}
}

func TestAPKPresetURLs(t *testing.T) {
	a := fixture.NewAPK(fixture.APKOptions{Families: []string{"fam"}})
	if got, want := fixture.APKPresets(), []string{"apk.cgr.dev", "dl-cdn.alpinelinux.org", "packages.wolfi.dev", fixture.APKPrivate}; !slices.Equal(got, want) {
		t.Errorf("APKPresets = %v, want the three of spec §5.1 and %s", got, want)
	}
	for _, p := range fixture.APKPresets() {
		if u := a.UpstreamURL("fam", p); !strings.HasPrefix(u, "/fam/") || !strings.HasSuffix(u, "/") {
			t.Errorf("UpstreamURL(fam, %s) = %q", p, u)
		}
	}
	if got := fixture.APKOutput(fixture.APKGen2, "aarch64"); got != "KM-APK-OK g2 aarch64 data=1.0-r0" {
		t.Errorf("APKOutput = %q", got)
	}
	if got := fixture.APKFiles(fixture.APKGen2); !slices.Equal(got, []string{"km-data-1.0-r0.apk", "km-hello-1.0-r1.apk"}) {
		t.Errorf("APKFiles(g2) = %v", got)
	}
}

// The Chainguard layout answers a package download as apk.cgr.dev does: 303
// to the bucket's object named by the package's Q1, "=" escaped, with a
// pre-signed query; a HEAD too. The object is the Wolfi form's file,
// tampered with the family.
func TestAPKChainguardRedirects(t *testing.T) {
	a := fixture.NewAPK(fixture.APKOptions{Families: []string{"fam"}})
	h := a.Handler()
	dir := a.UpstreamURL("fam", "apk.cgr.dev") + "x86_64/"
	_, stanzas := apkIndex(t, mustGet(t, h, dir+"APKINDEX.tar.gz"), "RSA256")
	for _, s := range stanzas {
		p := dir + s["P"] + "-" + s["V"] + ".apk"
		for _, m := range []string{http.MethodGet, http.MethodHead} {
			rec := aptGet(t, h, m, p)
			loc := rec.Header().Get("Location")
			want := a.APKStoragePath("fam", s["C"])
			if rec.Code != http.StatusSeeOther || !strings.HasPrefix(loc, want+"?X-Amz-") || !strings.HasSuffix(want, "%3D") {
				t.Fatalf("%s %s = %d, Location %q, want 303 to %s?…", m, p, rec.Code, loc, want)
			}
		}
		if got := fixture.APKQ1(apkFetch(t, h, p)); got != s["C"] {
			t.Errorf("%s: the object's Q1 is %s, the index says %s", p, got, s["C"])
		}
	}
	good := apkFetch(t, h, dir+"km-hello-1.0-r0.apk")
	a.TamperPackages("fam", true)
	if bad := apkFetch(t, h, dir+"km-hello-1.0-r0.apk"); len(bad) != len(good) || bytes.Equal(bad, good) {
		t.Error("the bucket does not serve the tampered copy")
	}
	if rec := aptGet(t, h, http.MethodGet, "/fam/r2/chainguard-apk-prod/Q1nothing"); rec.Code != http.StatusNotFound {
		t.Errorf("an unknown object = %d", rec.Code)
	}
	if n := a.Snapshot().APKPackages("fam"); n != 6 {
		t.Errorf("APKPackages counts %d package GETs, want the 6 redirected ones", n)
	}
}
