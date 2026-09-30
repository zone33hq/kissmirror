package fixture_test

import (
	"bytes"
	"compress/gzip"
	"encoding/xml"
	"io"
	"net/http"
	"path"
	"slices"
	"strings"
	"testing"

	"github.com/jonhicks/kissmirror/internal/xz"
	"github.com/jonhicks/kissmirror/test/e2e/fixture"
)

// The rpm fixture is what every rpm row believes: a repomd.xml that names
// bytes the fixture does not serve, or a primary.xml that names a package it
// does not, would read as a mirror failure. These tests hold the chain with
// the standard library (and the vendored xz reader) alone, under every
// layout and in both generations: each file repomd.xml names has the size
// and sha256 it names, and each package the primary index lists (its gzip
// and xz forms parsed, its zstd form held to the same XML through
// repomd.xml's open-checksum) is served, at the path its location resolves
// to, with the sha256 it lists. The OpenPGP signatures (the packages', each
// repomd.xml.asc) are checked by gen.sh with rpm and gpg, and by dnf in
// every row.

// rpmRepomd is what the tests read of a repomd.xml.
type rpmRepomd struct {
	Data []struct {
		Type     string `xml:"type,attr"`
		Checksum struct {
			Type  string `xml:"type,attr"`
			Value string `xml:",chardata"`
		} `xml:"checksum"`
		OpenChecksum struct {
			Value string `xml:",chardata"`
		} `xml:"open-checksum"`
		Location struct {
			Href string `xml:"href,attr"`
		} `xml:"location"`
		Size int `xml:"size"`
	} `xml:"data"`
}

// rpmPrimary is what the tests read of a primary.xml.
type rpmPrimary struct {
	Count    int `xml:"packages,attr"`
	Packages []struct {
		Name     string `xml:"name"`
		Arch     string `xml:"arch"`
		Checksum struct {
			Type  string `xml:"type,attr"`
			Value string `xml:",chardata"`
		} `xml:"checksum"`
		Location struct {
			Href string `xml:"href,attr"`
			Base string `xml:"base,attr"`
		} `xml:"location"`
		Size struct {
			Package int `xml:"package,attr"`
		} `xml:"size"`
	} `xml:"package"`
}

// rpmRepo is one repository directory of the fixture, as a URL path.
func rpmRepo(r *fixture.RPM, family, preset, arch string) string {
	return r.UpstreamURL(family, preset) + fixture.RPMRepoPath(preset, arch)
}

// rpmReadRepomd GETs a repository's repomd.xml, checks every file it names
// against its size and sha256, and returns it with the primary index's
// bytes, decompressed where the standard library and the vendored xz can.
func rpmReadRepomd(t *testing.T, h http.Handler, repo string) (rpmRepomd, string, []byte) {
	t.Helper()
	var md rpmRepomd
	if err := xml.Unmarshal(mustGet(t, h, repo+"repodata/repomd.xml"), &md); err != nil {
		t.Fatalf("%srepodata/repomd.xml: %v", repo, err)
	}
	if len(md.Data) == 0 {
		t.Fatalf("%srepodata/repomd.xml names no file", repo)
	}
	var primaryHref string
	var primary []byte
	for _, d := range md.Data {
		if !strings.HasPrefix(d.Location.Href, "repodata/") {
			t.Errorf("%s: %s is at %s, outside repodata/", repo, d.Type, d.Location.Href)
		}
		body := mustGet(t, h, repo+d.Location.Href)
		if d.Checksum.Type != "sha256" || aptSum(body) != d.Checksum.Value || len(body) != d.Size {
			t.Errorf("%s%s: size %d, sha256 %s; repomd.xml says %d, %s %s",
				repo, d.Location.Href, len(body), aptSum(body), d.Size, d.Checksum.Type, d.Checksum.Value)
		}
		if d.Type == "primary" {
			primaryHref, primary = d.Location.Href, body
		}
	}
	if primaryHref == "" {
		t.Fatalf("%srepodata/repomd.xml names no primary index", repo)
	}
	return md, primaryHref, rpmDecompress(t, primaryHref, primary)
}

// rpmDecompress is a primary index's XML, or nil for its zstd form, which
// the standard library cannot read.
func rpmDecompress(t *testing.T, name string, b []byte) []byte {
	t.Helper()
	var r io.Reader
	switch {
	case strings.HasSuffix(name, ".gz"):
		zr, err := gzip.NewReader(bytes.NewReader(b))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		r = zr
	case strings.HasSuffix(name, ".xz"):
		xr, err := xz.NewReader(bytes.NewReader(b), 0)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		r = xr
	case strings.HasSuffix(name, ".zst"):
		if !bytes.HasPrefix(b, []byte{0x28, 0xb5, 0x2f, 0xfd}) {
			t.Fatalf("%s is not a zstd frame", name)
		}
		return nil
	default:
		t.Fatalf("%s: unknown compression", name)
	}
	out, err := io.ReadAll(r)
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return out
}

func rpmParsePrimary(t *testing.T, what string, b []byte) rpmPrimary {
	t.Helper()
	var p rpmPrimary
	if err := xml.Unmarshal(b, &p); err != nil {
		t.Fatalf("%s: %v", what, err)
	}
	if p.Count != len(p.Packages) {
		t.Errorf("%s: packages=%d, %d listed", what, p.Count, len(p.Packages))
	}
	return p
}

// rpmOpenChecksum is the open-checksum of a repository's primary index.
func rpmOpenChecksum(md rpmRepomd) string {
	for _, d := range md.Data {
		if d.Type == "primary" {
			return d.OpenChecksum.Value
		}
	}
	return ""
}

// rpmMulti are the presets whose repositories publish both architectures
// in one: Microsoft's and ROCm's.
var rpmMulti = []string{"packages.microsoft.com-rpm", "repo.radeon.com-rpm"}

// rpmArchesOf are the architectures of a preset's repositories that list the
// packages: "" is the single repository of an rpmMulti layout.
func rpmArchesOf(preset string) []string {
	if slices.Contains(rpmMulti, preset) {
		return []string{""}
	}
	return fixture.RPMArches
}

func TestRPMRepositoryChain(t *testing.T) {
	for _, gen := range []string{fixture.RPMGen1, fixture.RPMGen2} {
		for _, preset := range fixture.RPMPresets() {
			for _, arch := range rpmArchesOf(preset) {
				r := fixture.NewRPM(fixture.RPMOptions{Families: []string{"f"}})
				if err := r.SetGeneration("f", gen); err != nil {
					t.Fatal(err)
				}
				h := r.Handler()
				repo := rpmRepo(r, "f", preset, arch)
				md, href, xmlBody := rpmReadRepomd(t, h, repo)
				if xmlBody == nil {
					// The zstd form: the same XML as the gzip form of the
					// same generation and architecture, which is parsed.
					gz := rpmRepo(r, "f", "dl.rockylinux.org", arch)
					gzmd, _, _ := rpmReadRepomd(t, h, gz)
					if a, b := rpmOpenChecksum(md), rpmOpenChecksum(gzmd); a == "" || a != b {
						t.Errorf("%s: the zstd primary's open-checksum %q is not the gzip one's %q", repo, a, b)
					}
					continue
				}
				p := rpmParsePrimary(t, repo+href, xmlBody)
				var want []string
				if arch == "" {
					for _, a := range fixture.RPMArches {
						want = append(want, fixture.RPMFiles(gen, a)...)
					}
				} else {
					want = fixture.RPMFiles(gen, arch)
				}
				if preset == "cdn.amazonlinux.com" {
					want = want[:2] // Amazon Linux's form lists no source package
				}
				slices.Sort(want)
				want = slices.Compact(want)
				var got []string
				for _, pkg := range p.Packages {
					if pkg.Location.Base != "" {
						t.Errorf("%s: %s has xml:base %q, which no preset uses", repo, pkg.Name, pkg.Location.Base)
					}
					if pkg.Name != fixture.RPMPackage && pkg.Name != fixture.RPMDataPackage {
						t.Errorf("%s lists %s", repo, pkg.Name)
					}
					// The location resolved as a client resolves it: against
					// the repository directory, .. segments and all.
					p := path.Clean(path.Join(repo, pkg.Location.Href))
					body := mustGet(t, h, p)
					if pkg.Checksum.Type != "sha256" || aptSum(body) != pkg.Checksum.Value || len(body) != pkg.Size.Package {
						t.Errorf("%s: %d bytes, sha256 %s; the primary says %d, %s %s",
							p, len(body), aptSum(body), pkg.Size.Package, pkg.Checksum.Type, pkg.Checksum.Value)
					}
					if preset == "cdn.amazonlinux.com" {
						if !strings.HasPrefix(pkg.Location.Href, "../../../../blobstore/"+pkg.Checksum.Value+"/") {
							t.Errorf("%s: %s is at %s, not in the blobstore under its sha256", repo, pkg.Name, pkg.Location.Href)
						}
					} else if !strings.HasPrefix(pkg.Location.Href, "Packages/k/") {
						t.Errorf("%s: %s is at %s, not under Packages/k/", repo, pkg.Name, pkg.Location.Href)
					}
					got = append(got, path.Base(pkg.Location.Href))
				}
				slices.Sort(got)
				if !slices.Equal(got, want) {
					t.Errorf("%s (%s) lists %v, want %v", repo, gen, got, want)
				}
				// Every repodata/ is signed for repo_gpgcheck, and names the
				// key where a client may look for it.
				asc := mustGet(t, h, repo+"repodata/repomd.xml.asc")
				if !bytes.HasPrefix(asc, []byte("-----BEGIN PGP SIGNATURE-----")) {
					t.Errorf("%srepodata/repomd.xml.asc is not an armored signature: %q", repo, asc)
				}
				if key := mustGet(t, h, repo+"repodata/repomd.xml.key"); !bytes.Equal(key, fixture.RPMKey()) {
					t.Errorf("%srepodata/repomd.xml.key is not the fixture's key", repo)
				}
			}
		}
	}
}

// TestRPMMetadataNames is the real hosts' naming (spec §4.1, §11): every
// preset's index files begin with their sha256, Amazon Linux's are simple
// names; the compression is the real host's.
func TestRPMMetadataNames(t *testing.T) {
	r := fixture.NewRPM(fixture.RPMOptions{Families: []string{"f"}})
	h := r.Handler()
	wantExt := map[string]string{
		"dl.fedoraproject.org": ".zst", "download.docker.com-rpm": ".zst", "dl.fedoraproject.org-epel": ".xz",
	}
	for _, preset := range fixture.RPMPresets() {
		repo := rpmRepo(r, "f", preset, "x86_64")
		if slices.Contains(rpmMulti, preset) {
			repo = rpmRepo(r, "f", preset, "")
		}
		_, href, _ := rpmReadRepomd(t, h, repo)
		ext := wantExt[preset]
		if ext == "" {
			ext = ".gz"
		}
		if !strings.HasSuffix(href, "-primary.xml"+ext) && !(preset == "cdn.amazonlinux.com" && href == "repodata/primary.xml.gz") {
			t.Errorf("%s: the primary index is %s, want *-primary.xml%s", preset, href, ext)
		}
		if preset != "cdn.amazonlinux.com" {
			sum, _, _ := strings.Cut(path.Base(href), "-")
			if body := mustGet(t, h, repo+href); aptSum(body) != sum {
				t.Errorf("%s: %s does not begin with its sha256", preset, href)
			}
		}
	}
}

func TestRPMPushDropsTheOldRelease(t *testing.T) {
	r := fixture.NewRPM(fixture.RPMOptions{Families: []string{"f"}})
	h := r.Handler()
	repo := rpmRepo(r, "f", "dl.rockylinux.org", "x86_64")
	old := repo + "Packages/k/km-hello-1.0-1.x86_64.rpm"
	_, oldPrimary, _ := rpmReadRepomd(t, h, repo)
	mustGet(t, h, old)
	if err := r.SetGeneration("f", fixture.RPMGen2); err != nil {
		t.Fatal(err)
	}
	if got := r.Generation("f"); got != fixture.RPMGen2 {
		t.Fatalf("generation %s", got)
	}
	for _, p := range []string{old, repo + oldPrimary, repo + "Packages/k/km-hello-1.0-1.src.rpm"} {
		if rec := aptGet(t, h, http.MethodGet, p); rec.Code != http.StatusNotFound {
			t.Errorf("after the push, %s answered %d, want 404", p, rec.Code)
		}
	}
	mustGet(t, h, repo+"Packages/k/km-hello-1.0-2.x86_64.rpm")
	mustGet(t, h, repo+"Packages/k/km-data-1.0-1.noarch.rpm")
	if err := r.SetGeneration("f", "g3"); err == nil {
		t.Error("an unknown generation was accepted")
	}
	if err := r.SetGeneration("nope", fixture.RPMGen1); err == nil {
		t.Error("an unknown family was accepted")
	}
}

// TestRPMEmptySections: every other directory below a root serves a
// repository with no package, compressed like its preset's, so that the
// sections an image enables beside the one a row installs from answer.
func TestRPMEmptySections(t *testing.T) {
	r := fixture.NewRPM(fixture.RPMOptions{Families: []string{"f"}})
	h := r.Handler()
	for _, p := range []string{
		r.UpstreamURL("f", "dl.rockylinux.org") + "9/AppStream/x86_64/os/",
		r.UpstreamURL("f", "dl.rockylinux.org") + "10/CRB/aarch64/os/",
		r.UpstreamURL("f", "repo.almalinux.org") + "10/CRB/x86_64/os/",
		r.UpstreamURL("f", "mirror.stream.centos.org") + "SIGs/9-stream/extras/x86_64/extras-common/",
		r.UpstreamURL("f", "dl.fedoraproject.org") + "updates/44/Everything/x86_64/",
		r.UpstreamURL("f", "dl.fedoraproject.org-epel") + "9/Everything/x86_64/debug/",
		r.UpstreamURL("f", "cdn-ubi.redhat.com") + "ubi9/9/x86_64/codeready-builder/os/",
		r.UpstreamURL("f", "cdn.amazonlinux.com") + "al2023/kernel-livepatch/guids/" + fixture.RPMAmazonGUID(fixture.RPMGen1) + "/x86_64/",
		r.UpstreamURL("f", "download.postgresql.org") + "common/redhat/rhel-9-x86_64/",
	} {
		_, href, body := rpmReadRepomd(t, h, p)
		if body == nil {
			continue // zstd: its checksums were checked
		}
		if pr := rpmParsePrimary(t, p+href, body); len(pr.Packages) != 0 {
			t.Errorf("%s lists %d packages, want none", p, len(pr.Packages))
		}
	}
}

func TestRPMTamperPackages(t *testing.T) {
	r := fixture.NewRPM(fixture.RPMOptions{Families: []string{"f", "g"}})
	h := r.Handler()
	repo := rpmRepo(r, "f", "dl.rockylinux.org", "x86_64")
	pkg := repo + "Packages/k/km-hello-1.0-1.x86_64.rpm"
	_, href, primary := rpmReadRepomd(t, h, repo)
	var listed string
	for _, p := range rpmParsePrimary(t, href, primary).Packages {
		if path.Base(p.Location.Href) == "km-hello-1.0-1.x86_64.rpm" {
			listed = p.Checksum.Value
		}
	}
	good := mustGet(t, h, pkg)
	src := mustGet(t, h, repo+"Packages/k/km-hello-1.0-1.src.rpm")
	if aptSum(good) != listed {
		t.Fatalf("the good copy does not match its primary")
	}
	r.TamperPackages("f", true)
	bad := mustGet(t, h, pkg)
	if len(bad) != len(good) || aptSum(bad) == listed {
		t.Fatalf("the tampered copy: %d bytes (good %d), sha256 matches the primary: %v", len(bad), len(good), aptSum(bad) == listed)
	}
	diff := 0
	for i := range good {
		if good[i] != bad[i] {
			diff++
		}
	}
	if diff != 1 {
		t.Errorf("the tampered copy differs in %d bytes, want 1", diff)
	}
	// Only that file, and only that family.
	if b := mustGet(t, h, repo+"Packages/k/km-hello-1.0-1.src.rpm"); !bytes.Equal(b, src) {
		t.Error("the source package was tampered too")
	}
	if b := mustGet(t, h, rpmRepo(r, "g", "dl.rockylinux.org", "x86_64")+"Packages/k/km-hello-1.0-1.x86_64.rpm"); !bytes.Equal(b, good) {
		t.Error("the other family was tampered too")
	}
	// Amazon Linux's blobstore serves the same tampered bytes under the good
	// copy's sha256.
	blob := r.UpstreamURL("f", "cdn.amazonlinux.com") + "al2023/blobstore/" + listed + "/km-hello-1.0-1.x86_64.rpm"
	if b := mustGet(t, h, blob); !bytes.Equal(b, bad) {
		t.Error("the blobstore does not serve the tampered copy")
	}
	r.TamperPackages("f", false)
	if b := mustGet(t, h, pkg); !bytes.Equal(b, good) {
		t.Error("the good copy is not back")
	}
}

func TestRPMFamiliesAreSeparate(t *testing.T) {
	r := fixture.NewRPM(fixture.RPMOptions{Families: []string{"f", "g"}})
	h := r.Handler()
	fr := rpmRepo(r, "f", "dl.rockylinux.org", "aarch64")
	mustGet(t, h, fr+"repodata/repomd.xml")
	mustGet(t, h, fr+"Packages/k/km-hello-1.0-1.aarch64.rpm")
	aptGet(t, h, http.MethodHead, fr+"Packages/k/km-data-1.0-1.noarch.rpm")
	if err := r.SetGeneration("g", fixture.RPMGen2); err != nil {
		t.Fatal(err)
	}
	if r.Generation("f") != fixture.RPMGen1 {
		t.Error("moving g moved f")
	}
	c := r.Snapshot()
	if c.RPMPackages("f") != 1 || c.RPMAnchors("f") != 1 || c.RPMPackages("g") != 0 {
		t.Errorf("counts %v", c)
	}
	if c[fixture.HeadKey(fr+"Packages/k/km-data-1.0-1.noarch.rpm")] != 1 {
		t.Errorf("the HEAD was not counted under its own key: %v", c)
	}
	if rec := aptGet(t, h, http.MethodGet, "/nope/dl.rockylinux.org/pub/rocky/9/BaseOS/x86_64/os/repodata/repomd.xml"); rec.Code != http.StatusNotFound {
		t.Errorf("an unknown family answered %d", rec.Code)
	}
	if rec := aptGet(t, h, http.MethodGet, "/f/nope/repodata/repomd.xml"); rec.Code != http.StatusNotFound {
		t.Errorf("an unknown preset answered %d", rec.Code)
	}
	// A package under a directory that lists none, or of the other
	// architecture, is not there.
	for _, p := range []string{
		r.UpstreamURL("f", "dl.rockylinux.org") + "9/AppStream/aarch64/os/Packages/k/km-hello-1.0-1.aarch64.rpm",
		fr + "Packages/k/km-hello-1.0-1.x86_64.rpm",
		fr + "km-hello-1.0-1.aarch64.rpm",
		fr,
	} {
		if rec := aptGet(t, h, http.MethodGet, p); rec.Code != http.StatusNotFound {
			t.Errorf("%s answered %d, want 404", p, rec.Code)
		}
	}
}

func TestRPMRevalidationAndMethods(t *testing.T) {
	r := fixture.NewRPM(fixture.RPMOptions{Families: []string{"f"}})
	h := r.Handler()
	p := rpmRepo(r, "f", "dl.rockylinux.org", "x86_64") + "repodata/repomd.xml"
	rec := aptGet(t, h, http.MethodGet, p)
	etag, lm := rec.Header().Get("ETag"), rec.Header().Get("Last-Modified")
	if etag == "" || lm == "" {
		t.Fatalf("no validators: %v", rec.Header())
	}
	if rec := aptGet(t, h, http.MethodGet, p, "If-None-Match", etag); rec.Code != http.StatusNotModified {
		t.Errorf("If-None-Match answered %d", rec.Code)
	}
	if rec := aptGet(t, h, http.MethodGet, p, "If-Modified-Since", lm); rec.Code != http.StatusNotModified {
		t.Errorf("If-Modified-Since answered %d", rec.Code)
	}
	if err := r.SetGeneration("f", fixture.RPMGen2); err != nil {
		t.Fatal(err)
	}
	if rec := aptGet(t, h, http.MethodGet, p, "If-None-Match", etag); rec.Code != http.StatusOK {
		t.Errorf("after a push, If-None-Match answered %d", rec.Code)
	}
	if rec := aptGet(t, h, http.MethodPut, p); rec.Code != http.StatusMethodNotAllowed || rec.Header().Get("Allow") != "GET, HEAD" {
		t.Errorf("PUT answered %d, Allow %q", rec.Code, rec.Header().Get("Allow"))
	}
	if rec := aptGet(t, h, http.MethodHead, p); rec.Code != http.StatusOK || rec.Body.Len() != 0 {
		t.Errorf("HEAD answered %d with %d bytes", rec.Code, rec.Body.Len())
	}
}

// TestRPMKeys: the key files of spec §4.5, which a guide fetches through
// the mirror, serve the fixture's key.
func TestRPMKeys(t *testing.T) {
	if !bytes.HasPrefix(fixture.RPMKey(), []byte("-----BEGIN PGP PUBLIC KEY BLOCK-----")) {
		t.Fatal("RPMKey is not an armored public key")
	}
	r := fixture.NewRPM(fixture.RPMOptions{Families: []string{"f"}})
	h := r.Handler()
	want := map[string][]string{
		"download.docker.com-rpm":    {"centos/gpg"},
		"packages.microsoft.com-rpm": {"keys/microsoft.asc"},
		"download.postgresql.org":    {"keys/PGDG-RPM-GPG-KEY-RHEL", "keys/PGDG-RPM-GPG-KEY-AARCH64-RHEL"},
		"rpm.nodesource.com":         {"gpgkey/ns-operations-public.key"},
		"rpm.releases.hashicorp.com": {"gpg"},
		"dl.fedoraproject.org-epel":  {"RPM-GPG-KEY-EPEL-9"},
		"nvidia.github.io-rpm":       {"gpgkey"},
		"repo.radeon.com-rpm":        {"rocm/rocm.gpg.key"},
		fixture.RPMPrivate:           {fixture.RPMKeyName},
	}
	for preset, keys := range want {
		for _, k := range keys {
			if !slices.Contains(fixture.RPMKeyPaths(preset), k) {
				t.Errorf("%s does not list %s", preset, k)
			}
		}
	}
	for _, preset := range fixture.RPMPresets() {
		for _, k := range append(fixture.RPMKeyPaths(preset), "RPM-GPG-KEY-anything") {
			if b := mustGet(t, h, r.UpstreamURL("f", preset)+k); !bytes.Equal(b, fixture.RPMKey()) {
				t.Errorf("%s/%s is not the fixture's key", preset, k)
			}
		}
	}
}

// TestRPMCUDAKeys: NVIDIA's CUDA directories publish their key under the
// name their own cuda-<distro>.repo gives, CDF6BA43.pub for rhel10 and
// D42D0685.pub for the others, and only that one, so that a guide that
// names the wrong key fails as it does against the real host.
func TestRPMCUDAKeys(t *testing.T) {
	r := fixture.NewRPM(fixture.RPMOptions{Families: []string{"f"}})
	h := r.Handler()
	root := r.UpstreamURL("f", "developer.download.nvidia.com-rpm")
	for _, c := range []struct{ distro, arch, key, other string }{
		{"rhel9", "x86_64", "D42D0685.pub", "CDF6BA43.pub"},
		{"rhel8", "sbsa", "D42D0685.pub", "CDF6BA43.pub"},
		{"amzn2023", "x86_64", "D42D0685.pub", "CDF6BA43.pub"},
		{"rhel10", "x86_64", "CDF6BA43.pub", "D42D0685.pub"},
		{"rhel10", "sbsa", "CDF6BA43.pub", "D42D0685.pub"},
	} {
		dir := root + c.distro + "/" + c.arch + "/"
		repo := string(mustGet(t, h, dir+"cuda-"+c.distro+".repo"))
		if want := "\ngpgkey=https://developer.download.nvidia.com/compute/cuda/repos/" + c.distro + "/" + c.arch + "/" + c.key + "\n"; !strings.Contains(repo, want) {
			t.Errorf("%s: cuda-%s.repo lacks %q:\n%s", dir, c.distro, want, repo)
		}
		if b := mustGet(t, h, dir+c.key); !bytes.Equal(b, fixture.RPMKey()) {
			t.Errorf("%s%s is not the fixture's key", dir, c.key)
		}
		if rec := aptGet(t, h, http.MethodGet, dir+c.other); rec.Code != http.StatusNotFound {
			t.Errorf("%s%s answered %d", dir, c.other, rec.Code)
		}
		if rec := aptGet(t, h, http.MethodGet, dir+"cuda-rhel7.repo"); rec.Code != http.StatusNotFound {
			t.Errorf("%scuda-rhel7.repo answered %d", dir, rec.Code)
		}
	}
}

// TestRPMAmazonMirrorList: Amazon Linux's mirror.list names the generation's
// guids/ directory on the real host, whatever release the image asks for;
// the blobstore answers a package only under its good sha256.
func TestRPMAmazonMirrorList(t *testing.T) {
	r := fixture.NewRPM(fixture.RPMOptions{Families: []string{"f"}})
	h := r.Handler()
	root := r.UpstreamURL("f", "cdn.amazonlinux.com")
	for _, gen := range []string{fixture.RPMGen1, fixture.RPMGen2} {
		if err := r.SetGeneration("f", gen); err != nil {
			t.Fatal(err)
		}
		// The image's amazonlinux.repo names a mirror.list for the
		// architecture, for SRPMS and for debuginfo/<arch>: the guide
		// resolves all three.
		for _, arch := range append(slices.Clone(fixture.RPMArches), "SRPMS", "debuginfo/x86_64") {
			got := string(mustGet(t, h, root+"al2023/core/mirrors/2023.9.20260915/"+arch+"/mirror.list"))
			want := "https://cdn.amazonlinux.com/al2023/core/guids/" + fixture.RPMAmazonGUID(gen) + "/" + arch + "/\n"
			if got != want {
				t.Errorf("%s mirror.list %q, want %q", gen, got, want)
			}
		}
	}
	if fixture.RPMAmazonGUID(fixture.RPMGen1) == fixture.RPMAmazonGUID(fixture.RPMGen2) {
		t.Error("a push must name a new guid")
	}
	zero := strings.Repeat("0", 64)
	if rec := aptGet(t, h, http.MethodGet, root+"al2023/blobstore/"+zero+"/km-data-1.0-1.noarch.rpm"); rec.Code != http.StatusNotFound {
		t.Errorf("a blob under a wrong sha256 answered %d", rec.Code)
	}
}

// TestRPMEPELRelease: Rocky Linux's and AlmaLinux's extras list epel-release
// and serve it, in either generation, as the real ones list EPEL's; no other
// directory serves it, and it is not counted as a package of the row.
func TestRPMEPELRelease(t *testing.T) {
	r := fixture.NewRPM(fixture.RPMOptions{Families: []string{"f"}})
	h := r.Handler()
	for _, preset := range []string{"dl.rockylinux.org", "repo.almalinux.org"} {
		for _, gen := range []string{fixture.RPMGen1, fixture.RPMGen2} {
			if err := r.SetGeneration("f", gen); err != nil {
				t.Fatal(err)
			}
			dir := r.UpstreamURL("f", preset) + "9/extras/aarch64/os/"
			_, href, primary := rpmReadRepomd(t, h, dir)
			pkgs := rpmParsePrimary(t, href, primary).Packages
			if len(pkgs) != 1 || pkgs[0].Location.Href != "Packages/k/"+fixture.RPMEPELRelease {
				t.Errorf("%s %s: the extras list %+v", preset, gen, pkgs)
			}
			b := mustGet(t, h, dir+"Packages/k/"+fixture.RPMEPELRelease)
			if !bytes.HasPrefix(b, []byte{0xed, 0xab, 0xee, 0xdb}) {
				t.Errorf("%s: epel-release is not an rpm file", preset)
			}
		}
	}
	if c := r.Snapshot(); c.RPMPackages("f") != 0 {
		t.Errorf("epel-release counted as a repository package: %v", c)
	}
	for _, u := range []string{
		r.UpstreamURL("f", "dl.rockylinux.org") + "9/BaseOS/x86_64/os/Packages/k/" + fixture.RPMEPELRelease,
		r.UpstreamURL("f", "dl.fedoraproject.org-epel") + "epel-release-latest-9.noarch.rpm",
		r.UpstreamURL("f", "dl.rockylinux.org") + "9/extras/x86_64/os/Packages/k/km-data-1.0-1.noarch.rpm",
	} {
		if rec := aptGet(t, h, http.MethodGet, u); rec.Code != http.StatusNotFound {
			t.Errorf("%s answered %d", u, rec.Code)
		}
	}
}

func TestRPMClass(t *testing.T) {
	for p, want := range map[string]string{
		"/f/p/9/BaseOS/x86_64/os/repodata/repomd.xml":                  fixture.RPMClassAnchor,
		"/f/p/9/BaseOS/x86_64/os/repodata/repomd.xml.asc":              fixture.RPMClassAnchor,
		"repodata/repomd.xml.key":                                      fixture.RPMClassAnchor,
		"/f/p/9/BaseOS/x86_64/os/repodata/abc-primary.xml.gz":          fixture.RPMClassIndex,
		"/f/p/al2023/core/guids/x/x86_64/repodata/comps.xml":           fixture.RPMClassIndex,
		"/f/p/9/BaseOS/x86_64/os/Packages/k/km-hello-1.0-1.x86_64.rpm": fixture.RPMClassPackage,
		"/f/p/al2023/blobstore/abc/km-data-1.0-1.noarch.rpm":           fixture.RPMClassPackage,
		"/f/p/centos/gpg": fixture.RPMClassOther,
		"/f/p/al2023/core/mirrors/2023/x86_64/mirror.list": fixture.RPMClassOther,
		"/f/p/9/BaseOS/x86_64/os/":                         fixture.RPMClassOther,
	} {
		if got := fixture.RPMClass(p); got != want {
			t.Errorf("RPMClass(%q) = %s, want %s", p, got, want)
		}
	}
}

func TestRPMCountsAndExpect(t *testing.T) {
	zero, one := 0, 1
	first := fixture.Counts{
		"/f/p/r/repodata/repomd.xml":                                                 1,
		"/f/p/r/repodata/a-primary.xml.gz":                                           1,
		"/f/p/r/Packages/k/km-hello-1.0-1.x86_64.rpm":                                1,
		"/f/p/r/Packages/k/km-data-1.0-1.noarch.rpm":                                 1,
		"/f/p/9/extras/x86_64/os/Packages/k/epel-release-9-11.kissmirror.noarch.rpm": 1,
		"/g/p/r/Packages/k/km-hello-1.0-1.x86_64.rpm":                                1,
		"/f/p/r/repodata/repomd.xml.asc":                                             1,
		"/f/p/keys/microsoft.asc":                                                    1,
	}
	last := fixture.Counts{"/f/p/9/extras/x86_64/os/Packages/k/epel-release-9-11.kissmirror.noarch.rpm": 1}
	total := fixture.Counts{}
	for _, c := range []fixture.Counts{first, last} {
		for k, v := range c {
			total[k] += v
		}
	}
	e := fixture.RPMExpect{
		PackagesFirstMin: 2, PackagesLast: &zero, PackageRepeatsMax: &one, RepomdMin: 1, RepomdLast: &zero,
		IndexRepeatsMax: &one, SignaturesMin: 1, OthersMin: 1,
	}
	if msgs := e.Check("f", first, last, total); len(msgs) != 0 {
		t.Errorf("a good row failed: %v", msgs)
	}
	total["/f/p/r/repodata/a-primary.xml.gz"]++
	total["/f/p/r/Packages/k/km-data-1.0-1.noarch.rpm"]++
	last["/f/p/r/repodata/repomd.xml"] = 1
	e.PackagesFirstMin = 3
	e.RepomdMin = 5
	e.SignaturesMin = 2
	e.OthersMin = 2
	if msgs := e.Check("f", first, last, total); len(msgs) != 7 {
		t.Errorf("want 7 failures, got %d: %v", len(msgs), msgs)
	}
}

// TestRPMPresetURLs: the fixture stands in for exactly the presets of rpm
// spec §5.1, and each repo's upstream URL is the preset's own path below
// the family and the preset's slot.
func TestRPMPresetURLs(t *testing.T) {
	want := []string{
		"cdn-ubi.redhat.com", "cdn.amazonlinux.com", "dl.fedoraproject.org", "dl.fedoraproject.org-epel",
		"dl.rockylinux.org", "download.docker.com-rpm", "download.postgresql.org", "mirror.stream.centos.org",
		"packages.microsoft.com-rpm", fixture.RPMPrivate, "repo.almalinux.org", "rpm.nodesource.com",
		"rpm.releases.hashicorp.com", "yum.oracle.com",
		// AI spec §4.
		"developer.download.nvidia.com-rpm", "nvidia.github.io-rpm", "repo.radeon.com-rpm",
	}
	slices.Sort(want)
	if got := fixture.RPMPresets(); !slices.Equal(got, want) {
		t.Errorf("presets %v, want %v", got, want)
	}
	r := fixture.NewRPM(fixture.RPMOptions{Families: []string{"f"}})
	for preset, root := range map[string]string{
		"dl.rockylinux.org":                 "/f/dl.rockylinux.org/pub/rocky/",
		"repo.almalinux.org":                "/f/repo.almalinux.org/almalinux/",
		"mirror.stream.centos.org":          "/f/mirror.stream.centos.org/",
		"dl.fedoraproject.org":              "/f/dl.fedoraproject.org/pub/fedora/linux/",
		"dl.fedoraproject.org-epel":         "/f/dl.fedoraproject.org-epel/pub/epel/",
		"yum.oracle.com":                    "/f/yum.oracle.com/repo/OracleLinux/",
		"cdn-ubi.redhat.com":                "/f/cdn-ubi.redhat.com/content/public/ubi/dist/",
		"cdn.amazonlinux.com":               "/f/cdn.amazonlinux.com/",
		"download.docker.com-rpm":           "/f/download.docker.com-rpm/linux/",
		"packages.microsoft.com-rpm":        "/f/packages.microsoft.com-rpm/",
		"download.postgresql.org":           "/f/download.postgresql.org/pub/repos/yum/",
		"rpm.nodesource.com":                "/f/rpm.nodesource.com/",
		"rpm.releases.hashicorp.com":        "/f/rpm.releases.hashicorp.com/",
		"developer.download.nvidia.com-rpm": "/f/developer.download.nvidia.com-rpm/compute/cuda/repos/",
		"nvidia.github.io-rpm":              "/f/nvidia.github.io-rpm/libnvidia-container/",
		"repo.radeon.com-rpm":               "/f/repo.radeon.com-rpm/",
	} {
		if got := r.UpstreamURL("f", preset); got != root {
			t.Errorf("UpstreamURL(%s) = %s, want %s", preset, got, root)
		}
	}
	defer func() {
		if recover() == nil {
			t.Error("an unknown preset did not panic")
		}
	}()
	r.UpstreamURL("f", "nope")
}

// TestRPMStart runs the fixture on a real listener, as the harness does.
func TestRPMStart(t *testing.T) {
	r := fixture.StartRPM(t, fixture.RPMOptions{Families: []string{"f"}})
	resp, err := http.Get(rpmRepo(r, "f", "dl.rockylinux.org", "x86_64") + "repodata/repomd.xml")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Errorf("GET answered %d", resp.StatusCode)
	}
	r.Stop()
	if r.URL() != "" {
		t.Error("URL after Stop")
	}
}

// TestRPMCUDALayout: NVIDIA names its aarch64 directories sbsa, where the
// aarch64 tree is served, and keeps its key D42D0685.pub in each of them
// (AI spec §4).
func TestRPMCUDALayout(t *testing.T) {
	r := fixture.NewRPM(fixture.RPMOptions{Families: []string{"f"}})
	h := r.Handler()
	root := r.UpstreamURL("f", "developer.download.nvidia.com-rpm")
	for dir, arch := range map[string]string{"rhel9/x86_64/": "x86_64", "rhel9/sbsa/": "aarch64", "amzn2023/sbsa/": "aarch64"} {
		body := string(mustGet(t, h, root+dir+"repodata/repomd.xml"))
		want := string(mustGet(t, h, rpmRepo(r, "f", "dl.rockylinux.org", arch)+"repodata/repomd.xml"))
		if body != want {
			t.Errorf("%s serves another tree than %s's", dir, arch)
		}
		file := "Packages/k/" + fixture.RPMFiles(fixture.RPMGen1, arch)[1]
		mustGet(t, h, root+dir+file)
		if key := mustGet(t, h, root+dir+"D42D0685.pub"); !bytes.Equal(key, fixture.RPMKey()) {
			t.Errorf("%sD42D0685.pub is not the fixture's key", dir)
		}
	}
}
