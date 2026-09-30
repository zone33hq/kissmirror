package fixture_test

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"path"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jonhicks/kissmirror/test/e2e/fixture"
)

// The apt fixture is what every apt row believes: an index that names bytes
// the fixture does not serve would read as a mirror failure. apt itself
// verifies the signatures (the manual check of the plan, and every row); these
// tests hold the rest of the chain, InRelease to index to package file, under
// every layout, with the fixture's own handler.

// aptLayout is one archive the fixture serves: where a preset's URL points
// plus the path a client names under it, and what gen.sh put there.
type aptLayout struct {
	preset, sub string
	suite, comp string
	sources     bool
}

var aptLayouts = []aptLayout{
	{"deb.debian.org", "", fixture.APTSuite, fixture.APTComponent, true},
	{"deb.debian.org-security", "", fixture.APTSuite, fixture.APTComponent, true},
	{"archive.ubuntu.com", "", fixture.APTSuite, fixture.APTComponent, true},
	{"security.ubuntu.com", "", fixture.APTSuite, fixture.APTComponent, true},
	{"ports.ubuntu.com", "", fixture.APTSuite, fixture.APTComponent, true},
	{"download.docker.com", "ubuntu/", fixture.APTSuite, fixture.APTDockerComponent, false},
	{"download.docker.com", "debian/", fixture.APTSuite, fixture.APTDockerComponent, false},
	{"packages.microsoft.com", "ubuntu/24.04/prod/", fixture.APTSuite, fixture.APTComponent, true},
	{"packages.microsoft.com", "debian/12/prod/", fixture.APTSuite, fixture.APTComponent, true},
	{"packages.microsoft.com", "repos/code/", fixture.APTSuite, fixture.APTComponent, true},
	{"apt.postgresql.org", "", fixture.APTSuite, fixture.APTComponent, true},
	{"deb.nodesource.com", "node_22.x/", fixture.APTNodistroSuite, fixture.APTComponent, true},
	{"ppa.launchpadcontent.net", "deadsnakes/ppa/ubuntu/", fixture.APTSuite, fixture.APTComponent, true},
	{"repo.radeon.com", "rocm/apt/7.2.4/", fixture.APTSuite, fixture.APTComponent, true},
	{"repo.radeon.com", "rocm/apt/latest/", fixture.APTSuite, fixture.APTComponent, true},
}

// root is the archive root as a request path.
func (l aptLayout) root(a *fixture.APT, family string) string {
	return a.UpstreamURL(family, l.preset) + l.sub
}

func aptGet(t *testing.T, h http.Handler, method, p string, hdr ...string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, p, nil)
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func mustGet(t *testing.T, h http.Handler, p string) []byte {
	t.Helper()
	rec := aptGet(t, h, http.MethodGet, p)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET %s = %d", p, rec.Code)
	}
	return rec.Body.Bytes()
}

func aptSum(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

// release is what the tests read of an InRelease: its fields and its SHA256
// table.
type release struct {
	fields map[string]string
	sha256 map[string]string // path -> hex
	size   map[string]int
	signed string // the text between the armor headers and the signature
}

func parseInRelease(t *testing.T, b []byte) release {
	t.Helper()
	text := string(b)
	head, body, ok := strings.Cut(text, "\n\n")
	if !ok || !strings.HasPrefix(head, "-----BEGIN PGP SIGNED MESSAGE-----\nHash: ") {
		t.Fatalf("InRelease is not clearsigned:\n%s", text)
	}
	signed, sig, ok := strings.Cut(body, "\n-----BEGIN PGP SIGNATURE-----\n")
	if !ok || !strings.HasSuffix(sig, "-----END PGP SIGNATURE-----\n") {
		t.Fatalf("InRelease has no signature block:\n%s", text)
	}
	r := release{fields: map[string]string{}, sha256: map[string]string{}, size: map[string]int{}, signed: signed + "\n"}
	section := ""
	sc := bufio.NewScanner(strings.NewReader(signed))
	for sc.Scan() {
		line := sc.Text()
		if strings.HasPrefix(line, " ") {
			if section == "SHA256" {
				f := strings.Fields(line)
				n, _ := strconv.Atoi(f[1])
				r.sha256[f[2]], r.size[f[2]] = f[0], n
			}
			continue
		}
		k, v, _ := strings.Cut(line, ":")
		section = k
		r.fields[k] = strings.TrimSpace(v)
	}
	return r
}

// stanzas splits a deb822 index into its paragraphs, continuation lines
// joined to their field with a newline.
func stanzas(b []byte) []map[string]string {
	var out []map[string]string
	for _, para := range strings.Split(strings.TrimSpace(string(b)), "\n\n") {
		m := map[string]string{}
		last := ""
		for _, line := range strings.Split(para, "\n") {
			if strings.HasPrefix(line, " ") {
				m[last] += "\n" + strings.TrimSpace(line)
				continue
			}
			k, v, _ := strings.Cut(line, ":")
			last = k
			m[k] = strings.TrimSpace(v)
		}
		out = append(out, m)
	}
	return out
}

// TestAPTArchiveChain walks every layout in both generations the way apt
// does: InRelease, each index it names by path and by hash, each package and
// source file each index names, all with matching sha256 and size.
func TestAPTArchiveChain(t *testing.T) {
	for _, gen := range []string{fixture.APTGen1, fixture.APTGen2} {
		a := fixture.NewAPT(fixture.APTOptions{Families: []string{"fam"}})
		if err := a.SetGeneration("fam", gen); err != nil {
			t.Fatal(err)
		}
		h := a.Handler()
		for _, l := range aptLayouts {
			t.Run(gen+"/"+l.preset+"/"+l.sub, func(t *testing.T) {
				dists := l.root(a, "fam") + "dists/" + l.suite + "/"
				rel := parseInRelease(t, mustGet(t, h, dists+"InRelease"))
				for k, want := range map[string]string{
					"Suite": l.suite, "Codename": l.suite, "Components": l.comp,
					"Acquire-By-Hash": "yes", "Architectures": "amd64 arm64",
				} {
					if rel.fields[k] != want {
						t.Errorf("InRelease %s = %q, want %q", k, rel.fields[k], want)
					}
				}
				if _, ok := rel.fields["Valid-Until"]; ok {
					t.Error("InRelease has a Valid-Until: the committed archive would expire")
				}
				if got := string(mustGet(t, h, dists+"Release")); got != rel.signed {
					t.Errorf("Release is not the signed text of InRelease:\n%s\n---\n%s", got, rel.signed)
				}
				if sig := mustGet(t, h, dists+"Release.gpg"); !bytes.HasPrefix(sig, []byte("-----BEGIN PGP SIGNATURE-----")) {
					t.Errorf("Release.gpg is not an armored signature: %q", sig)
				}

				want := []string{"binary-amd64/Packages", "binary-arm64/Packages"}
				if l.sources {
					want = append(want, "source/Sources")
				}
				for _, w := range want {
					for _, ext := range []string{"", ".gz", ".xz"} {
						if rel.sha256[l.comp+"/"+w+ext] == "" {
							t.Errorf("InRelease does not list %s/%s%s", l.comp, w, ext)
						}
					}
				}

				for p, hexsum := range rel.sha256 {
					body := mustGet(t, h, dists+p)
					if aptSum(body) != hexsum || len(body) != rel.size[p] {
						t.Errorf("%s: sha256 %s size %d, InRelease says %s %d", p, aptSum(body), len(body), hexsum, rel.size[p])
					}
					byHash := dists + path.Dir(p) + "/by-hash/SHA256/" + hexsum
					if got := mustGet(t, h, byHash); !bytes.Equal(got, body) {
						t.Errorf("%s by hash is not the same bytes as by path", p)
					}
				}

				files := 0
				for p := range rel.sha256 {
					switch path.Base(p) {
					case "Packages":
						for _, s := range stanzas(mustGet(t, h, dists+p)) {
							files++
							if s["Version"] != fixture.APTVersion(gen) {
								t.Errorf("%s lists %s %s, want version %s", p, s["Package"], s["Version"], fixture.APTVersion(gen))
							}
							if l.comp == fixture.APTDockerComponent && !strings.HasPrefix(s["Filename"], "dists/"+l.suite+"/pool/stable/") {
								t.Errorf("Docker's layout lists %s outside dists/%s/pool/stable/", s["Filename"], l.suite)
							}
							if body := mustGet(t, h, l.root(a, "fam")+s["Filename"]); aptSum(body) != s["SHA256"] {
								t.Errorf("%s: sha256 %s, %s says %s", s["Filename"], aptSum(body), p, s["SHA256"])
							}
						}
					case "Sources":
						for _, s := range stanzas(mustGet(t, h, dists+p)) {
							for _, line := range strings.Split(strings.TrimSpace(s["Checksums-Sha256"]), "\n") {
								f := strings.Fields(line)
								files++
								if body := mustGet(t, h, l.root(a, "fam")+s["Directory"]+"/"+f[2]); aptSum(body) != f[0] {
									t.Errorf("%s: sha256 %s, %s says %s", f[2], aptSum(body), p, f[0])
								}
							}
						}
					}
				}
				wantFiles := 4 // km-hello and km-data in two Packages
				if l.sources {
					wantFiles += 2 // the .dsc and the .tar.xz
				}
				if files != wantFiles {
					t.Errorf("the indexes name %d files, want %d", files, wantFiles)
				}
			})
		}
	}
}

// TestAPTPushKeepsTheOldObjects is the archive as a push leaves it (spec
// §9.2): after the move to g2, a client still holding g1's lists gets every
// index by hash and every package file they name.
func TestAPTPushKeepsTheOldObjects(t *testing.T) {
	a := fixture.NewAPT(fixture.APTOptions{Families: []string{"fam"}})
	h := a.Handler()
	for _, l := range aptLayouts {
		dists := l.root(a, "fam") + "dists/" + l.suite + "/"
		if err := a.SetGeneration("fam", fixture.APTGen1); err != nil {
			t.Fatal(err)
		}
		old := parseInRelease(t, mustGet(t, h, dists+"InRelease"))
		packages := map[string]string{}
		for p := range old.sha256 {
			if path.Base(p) == "Packages" {
				for _, s := range stanzas(mustGet(t, h, dists+p)) {
					packages[s["Filename"]] = s["SHA256"]
				}
			}
		}
		if err := a.SetGeneration("fam", fixture.APTGen2); err != nil {
			t.Fatal(err)
		}
		cur := parseInRelease(t, mustGet(t, h, dists+"InRelease"))
		if cur.fields["Date"] == old.fields["Date"] {
			t.Errorf("%s: g2's InRelease has g1's Date %s", l.preset, cur.fields["Date"])
		}
		for p, hexsum := range old.sha256 {
			if cur.sha256[p] == hexsum {
				t.Errorf("%s: %s did not change across the push", l.preset, p)
			}
			if got := mustGet(t, h, dists+path.Dir(p)+"/by-hash/SHA256/"+hexsum); aptSum(got) != hexsum {
				t.Errorf("%s: g1's %s by hash is gone or altered after the push", l.preset, p)
			}
		}
		for f, hexsum := range packages {
			if got := mustGet(t, h, l.root(a, "fam")+f); aptSum(got) != hexsum {
				t.Errorf("%s: g1's %s is gone or altered after the push", l.preset, f)
			}
		}
	}
}

func TestAPTFamiliesAreSeparate(t *testing.T) {
	a := fixture.NewAPT(fixture.APTOptions{Families: []string{"one", "two"}})
	h := a.Handler()
	deb := aptLayouts[0]
	if err := a.SetGeneration("two", fixture.APTGen2); err != nil {
		t.Fatal(err)
	}
	if a.Generation("one") != fixture.APTGen1 || a.Generation("two") != fixture.APTGen2 {
		t.Fatalf("generations = %s, %s", a.Generation("one"), a.Generation("two"))
	}
	one := parseInRelease(t, mustGet(t, h, deb.root(a, "one")+"dists/kmtest/InRelease"))
	two := parseInRelease(t, mustGet(t, h, deb.root(a, "two")+"dists/kmtest/InRelease"))
	if one.fields["Date"] == two.fields["Date"] {
		t.Error("moving one family moved the other")
	}
	if rec := aptGet(t, h, http.MethodGet, "/three/debian/dists/kmtest/InRelease"); rec.Code != http.StatusNotFound {
		t.Errorf("an unknown family answered %d", rec.Code)
	}
	if err := a.SetGeneration("three", fixture.APTGen2); err == nil {
		t.Error("SetGeneration accepted an unknown family")
	}
	if err := a.SetGeneration("one", "g3"); err == nil {
		t.Error("SetGeneration accepted an unknown generation")
	}
	for _, p := range []string{
		"/one/nowhere/dists/kmtest/InRelease", // not a layout
		"/one/debian/dists/kmtest/",           // a listing
		"/one/debian/dists/kmtest/main",       // a directory
		"/one/debian/dists/nosuch/InRelease",
		"/one/linux/ubuntu/pool/main/k/km-hello/km-hello_1.0_amd64.deb", // Docker has no pool/ at its root
	} {
		if rec := aptGet(t, h, http.MethodGet, p); rec.Code != http.StatusNotFound {
			t.Errorf("GET %s = %d, want 404", p, rec.Code)
		}
	}
}

func TestAPTRevalidationAndMethods(t *testing.T) {
	a := fixture.NewAPT(fixture.APTOptions{Families: []string{"fam"}})
	h := a.Handler()
	p := "/fam/debian/dists/kmtest/InRelease"
	first := aptGet(t, h, http.MethodGet, p)
	etag, lm := first.Header().Get("ETag"), first.Header().Get("Last-Modified")
	if etag == "" || lm == "" {
		t.Fatalf("InRelease has no validators: %v", first.Header())
	}
	if rec := aptGet(t, h, http.MethodGet, p, "If-None-Match", etag); rec.Code != http.StatusNotModified {
		t.Errorf("If-None-Match = %d, want 304", rec.Code)
	}
	if rec := aptGet(t, h, http.MethodGet, p, "If-Modified-Since", lm); rec.Code != http.StatusNotModified {
		t.Errorf("If-Modified-Since = %d, want 304", rec.Code)
	}
	if err := a.SetGeneration("fam", fixture.APTGen2); err != nil {
		t.Fatal(err)
	}
	for _, hdr := range [][]string{{"If-None-Match", etag}, {"If-Modified-Since", lm}} {
		if rec := aptGet(t, h, http.MethodGet, p, hdr...); rec.Code != http.StatusOK || bytes.Equal(rec.Body.Bytes(), first.Body.Bytes()) {
			t.Errorf("%s after the push = %d, want 200 and g2's InRelease", hdr[0], rec.Code)
		}
	}
	if ct := first.Header().Get("Content-Type"); ct != "text/plain; charset=utf-8" {
		t.Errorf("InRelease Content-Type = %q", ct)
	}
	if rec := aptGet(t, h, http.MethodPost, p); rec.Code != http.StatusMethodNotAllowed || rec.Header().Get("Allow") != "GET, HEAD" {
		t.Errorf("POST = %d, Allow %q", rec.Code, rec.Header().Get("Allow"))
	}
	deb := "/fam/debian/pool/main/k/km-hello/km-hello_1.1_amd64.deb"
	if rec := aptGet(t, h, http.MethodHead, deb); rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "application/vnd.debian.binary-package" {
		t.Errorf("HEAD %s = %d, %q", deb, rec.Code, rec.Header().Get("Content-Type"))
	}
	c := a.Snapshot()
	if c[fixture.HeadKey(deb)] != 1 || c[deb] != 0 {
		t.Errorf("a HEAD is counted as %v", c.Paths())
	}
}

func TestAPTKeys(t *testing.T) {
	a := fixture.NewAPT(fixture.APTOptions{Families: []string{"fam"}})
	h := a.Handler()
	key := fixture.APTKey()
	if !bytes.HasPrefix(key, []byte("-----BEGIN PGP PUBLIC KEY BLOCK-----")) {
		t.Fatalf("APTKey is not an armored public key: %q", key)
	}
	// A binary public key starts with a public-key packet: tag 6, in the old
	// format (0x98, 0x99) or the new one (0xc6).
	if ring := fixture.APTKeyring(); len(ring) == 0 || !slices.Contains([]byte{0x98, 0x99, 0xc6}, ring[0]) {
		t.Fatalf("APTKeyring is not a binary public key: % x", ring[:min(len(ring), 4)])
	}
	for _, p := range fixture.APTKeyPaths {
		if got := mustGet(t, h, "/fam/"+p); !bytes.Equal(got, key) {
			t.Errorf("%s does not serve the test key", p)
		}
	}
}

func TestAPTCorruptPackages(t *testing.T) {
	a := fixture.NewAPT(fixture.APTOptions{Families: []string{"fam"}})
	h := a.Handler()
	deb := "/fam/debian/pool/main/k/km-hello/km-hello_1.0_amd64.deb"
	index := "/fam/debian/dists/kmtest/main/binary-amd64/Packages"
	good, goodIndex := mustGet(t, h, deb), mustGet(t, h, index)
	a.CorruptPackages("fam", true)
	bad := mustGet(t, h, deb)
	if len(bad) != len(good) || bytes.Equal(bad, good) {
		t.Error("a corrupt package file is not the same size with other bytes")
	}
	if !bytes.Equal(mustGet(t, h, index), goodIndex) {
		t.Error("corrupting package files altered an index")
	}
	a.CorruptPackages("fam", false)
	if !bytes.Equal(mustGet(t, h, deb), good) {
		t.Error("the package file did not come back whole")
	}
}

func TestAPTClass(t *testing.T) {
	for p, want := range map[string]string{
		"/f/debian/dists/kmtest/InRelease":                                  fixture.APTClassRelease,
		"/f/debian/dists/kmtest/Release.gpg":                                fixture.APTClassRelease,
		"/f/debian/dists/kmtest/main/binary-amd64/Packages.xz":              fixture.APTClassIndex,
		"/f/debian/dists/kmtest/main/source/by-hash/SHA256/00ff":            fixture.APTClassIndex,
		"/f/debian/dists/kmtest/main/binary-amd64/Release":                  fixture.APTClassIndex,
		"/f/debian/pool/main/k/km-hello/km-hello_1.0_amd64.deb":             fixture.APTClassPackage,
		"/f/debian/pool/main/k/km-hello/km-hello_1.0.dsc":                   fixture.APTClassPackage,
		"/f/debian/pool/main/k/km-hello/km-hello_1.0.tar.xz":                fixture.APTClassPackage,
		"/f/linux/ubuntu/dists/kmtest/pool/stable/amd64/km-hello_1.0.deb":   fixture.APTClassPackage,
		"/f/linux/ubuntu/gpg":                                               fixture.APTClassOther,
		"/f/gpgkey/nodesource-repo.gpg.key":                                 fixture.APTClassOther,
		"/f/deadsnakes/ppa/ubuntu/dists/kmtest/main/i18n/Translation-en.xz": fixture.APTClassIndex,
		// A flat repository's (AI spec §4.1).
		"/f/compute/cuda/repos/ubuntu2404/x86_64/InRelease":              fixture.APTClassRelease,
		"/f/compute/cuda/repos/ubuntu2404/x86_64/Packages.gz":            fixture.APTClassIndex,
		"/f/compute/cuda/repos/ubuntu2404/x86_64/km-hello_1.0_amd64.deb": fixture.APTClassPackage,
		"/f/libnvidia-container/stable/deb/amd64/by-hash/SHA512/00ff":    fixture.APTClassIndex,
		"/f/libnvidia-container/gpgkey":                                  fixture.APTClassOther,
	} {
		if got := fixture.APTClass(p); got != want {
			t.Errorf("APTClass(%s) = %s, want %s", p, got, want)
		}
	}
}

func TestAPTCountsAndExpect(t *testing.T) {
	a := fixture.NewAPT(fixture.APTOptions{Families: []string{"one", "two"}})
	h := a.Handler()
	for _, fam := range []string{"one", "two"} {
		mustGet(t, h, "/"+fam+"/debian/dists/kmtest/InRelease")
		mustGet(t, h, "/"+fam+"/debian/dists/kmtest/main/binary-amd64/Packages.xz")
	}
	mustGet(t, h, "/one/debian/pool/main/k/km-hello/km-hello_1.0_amd64.deb")
	mustGet(t, h, "/one/debian/pool/main/k/km-hello/km-data_1.0_all.deb")
	mid := a.Snapshot()
	mustGet(t, h, "/one/debian/pool/main/k/km-hello/km-hello_1.0_amd64.deb")
	aptGet(t, h, http.MethodGet, "/one/debian/pool/main/k/km-hello/km-hello_9.9_amd64.deb") // a 404 is still asked
	total := a.Snapshot()
	runs := []fixture.Counts{mid, total.Since(mid)}

	if n := total.APTPackages("one"); n != 4 {
		t.Errorf("APTPackages(one) = %d, want 4 (%v)", n, total.Paths())
	}
	if n := total.APTPackages("two"); n != 0 {
		t.Errorf("APTPackages(two) = %d, want 0", n)
	}
	if n := total.APTIndexes("one"); n != 1 {
		t.Errorf("APTIndexes(one) = %d, want 1", n)
	}
	if n := total.APTReleases("two"); n != 1 {
		t.Errorf("APTReleases(two) = %d, want 1", n)
	}
	if n := total.APTPackageRepeats("one"); n != 2 {
		t.Errorf("APTPackageRepeats(one) = %d, want 2", n)
	}

	zero, one := 0, 1
	pass := fixture.APTExpect{PackagesFirstMin: 2, IndexesMin: 1}
	if errs := pass.Check("one", runs[0], runs[1], total); len(errs) != 0 {
		t.Errorf("a satisfied expectation failed: %v", errs)
	}
	fail := fixture.APTExpect{PackagesFirstMin: 3, PackagesLast: &zero, PackageRepeatsMax: &one, IndexesMin: 2}
	if errs := fail.Check("one", runs[0], runs[1], total); len(errs) != 4 {
		t.Errorf("an unsatisfied expectation reported %d failures, want 4: %v", len(errs), errs)
	}
}

func TestAPTPresetURLs(t *testing.T) {
	a := fixture.NewAPT(fixture.APTOptions{Families: []string{"fam"}})
	if n := len(fixture.APTPresets()); n != 13 {
		t.Errorf("APTPresets has %d presets, want the ten of spec §5.1 and the three of AI spec §4", n)
	}
	for _, p := range fixture.APTPresets() {
		if u := a.UpstreamURL("fam", p); !strings.HasPrefix(u, "/fam/") || !strings.HasSuffix(u, "/") {
			t.Errorf("UpstreamURL(fam, %s) = %q", p, u)
		}
	}
	if got := fixture.APTOutput(fixture.APTGen2, "arm64"); got != "KM-APT-OK g2 arm64 data=g2" {
		t.Errorf("APTOutput = %q", got)
	}
}

// TestAPTFlatChain walks the flat layouts (AI spec §4.1) in both generations
// the way apt does: InRelease, which lists the Packages index in three
// compressions under SHA256 (CUDA's) or SHA512 only (the container
// toolkit's), each index by its path, and each package file it names
// "./<file>" beside it, all with matching hashes and sizes.
func TestAPTFlatChain(t *testing.T) {
	for _, gen := range []string{fixture.APTGen1, fixture.APTGen2} {
		a := fixture.NewAPT(fixture.APTOptions{Families: []string{"fam"}})
		if err := a.SetGeneration("fam", gen); err != nil {
			t.Fatal(err)
		}
		h := a.Handler()
		for _, c := range []struct {
			preset, sub, algo string
			files             int
			// label is the Label and Origin NVIDIA's Release says, which
			// the CUDA guide's pin matches (l=NVIDIA CUDA).
			label string
		}{
			// km-hello for two architectures and km-data, and CUDA's
			// cuda-keyring.
			{"developer.download.nvidia.com", "ubuntu2404/x86_64/", "SHA256", 4, "Label: NVIDIA CUDA\nOrigin: NVIDIA\n"},
			{"developer.download.nvidia.com", "debian12/sbsa/", "SHA256", 4, "Label: NVIDIA CUDA\nOrigin: NVIDIA\n"},
			{"developer.download.nvidia.com", "debian13/x86_64/", "SHA256", 4, "Label: NVIDIA CUDA\nOrigin: NVIDIA\n"},
			{"nvidia.github.io", "stable/deb/arm64/", "SHA512", 3, ""},
		} {
			t.Run(gen+"/"+c.preset+"/"+c.sub, func(t *testing.T) {
				dir := a.UpstreamURL("fam", c.preset) + c.sub
				in := string(mustGet(t, h, dir+"InRelease"))
				if !strings.Contains(in, "\n"+c.label) {
					t.Errorf("InRelease lacks %q:\n%s", c.label, in)
				}
				signed, _, _ := strings.Cut(in, "\n-----BEGIN PGP SIGNATURE-----\n")
				if got := string(mustGet(t, h, dir+"Release")); !strings.HasSuffix(signed+"\n", got) {
					t.Errorf("Release is not the signed text of InRelease")
				}
				if strings.Contains(in, "SHA256:") != (c.algo == "SHA256") || !strings.Contains(in, c.algo+":") {
					t.Fatalf("InRelease does not list %s alone:\n%s", c.algo, in)
				}
				table := map[string]string{}
				section := ""
				for _, line := range strings.Split(signed, "\n") {
					if !strings.HasPrefix(line, " ") {
						section, _, _ = strings.Cut(line, ":")
						continue
					}
					if f := strings.Fields(line); section == c.algo && len(f) == 3 {
						table[f[2]] = f[0]
					}
				}
				for _, n := range []string{"Packages", "Packages.gz", "Packages.xz"} {
					body := mustGet(t, h, dir+n)
					got := aptSum(body)
					if c.algo == "SHA512" {
						s := sha512.Sum512(body)
						got = hex.EncodeToString(s[:])
					}
					if table[n] == "" || table[n] != got {
						t.Errorf("%s: %s %s, InRelease says %q", n, c.algo, got, table[n])
					}
				}
				files := 0
				for _, st := range stanzas(mustGet(t, h, dir+"Packages")) {
					name, ok := strings.CutPrefix(st["Filename"], "./")
					if !ok {
						t.Errorf("Filename %q is not ./<file>", st["Filename"])
						continue
					}
					if body := mustGet(t, h, dir+name); aptSum(body) != st["SHA256"] {
						t.Errorf("%s: sha256 %s, Packages says %s", name, aptSum(body), st["SHA256"])
					}
					files++
				}
				if files != c.files {
					t.Errorf("Packages lists %d files, want %d", files, c.files)
				}
			})
		}
	}
}
