package fixture

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha1"
	"embed"
	"encoding/base64"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// APK is the fixture of the apk rows (apk spec §8.1): the signed
// repositories committed under apk/, which gen.sh regenerates, served under
// the layouts of the two apk presets (spec §5.1), once per row family. It
// never reaches the network, and it counts every request so that a row can
// assert what a client made KissMirror ask for.
//
// A request path is /<family>/<rest>. The family comes first so that the rows
// that go through the same preset still count separately: each apk repo of the
// harness points its preset at <URL>/<family>/<root>, which UpstreamURL
// spells. <rest> is one of the layouts below, the preset's root first and the
// path under it after, exactly as the real host has it:
//
//	alpine/<branch>/<section>/<arch>/   Alpine: dl-cdn.alpinelinux.org/alpine/,
//	                                     any branch (v3.24, edge); section
//	                                     main holds the packages, community
//	                                     and testing an index with none
//	os/<arch>/                           Wolfi: packages.wolfi.dev/os/
//	chainguard/<arch>/                   Chainguard: apk.cgr.dev/chainguard/
//	private/<arch>/                      a company repository (spec §5.3),
//	                                     the flat layout melange writes
//
// Each directory holds APKINDEX.tar.gz and the package files its generation's
// index lists; <arch> is x86_64 or aarch64. The Alpine layout's indexes are
// signed RSA (SHA-1), and its packages are signed too; the other layouts'
// indexes are signed RSA256 and their packages are not signed at all, as
// melange leaves Wolfi's (spec §4.5). Every index is signed with the key
// APKKey, which every root also serves as <root>/<name>.rsa.pub
// (os/wolfi-signing.rsa.pub is where a Wolfi image fetches its key). The
// Wolfi and private layouts answer an index with Cache-Control: no-store, as
// packages.wolfi.dev does (spec §4.2).
//
// The Chainguard layout answers a package GET or HEAD as apk.cgr.dev does
// (checked on 2026-09-26): 303 to a pre-signed URL of a storage bucket named
// by the package's Q1 checksum, which the fixture serves under
// /<family>/r2/chainguard-apk-prod/<Q1> (APKStoragePath), so that the
// mirror's fill follows a redirect to verify and store the file.
//
// Counts are keyed by request path for a GET, whatever its answer, and by
// HeadKey(path) for a HEAD, as the apt fixture's are.
type APK struct {
	opts APKOptions

	mu     sync.Mutex
	gen    map[string]string // family -> APKGen1 or APKGen2
	tamper map[string]bool   // family -> tampered package files served
	counts map[string]int

	srv *httptest.Server
}

// APKOptions configures an apk fixture.
type APKOptions struct {
	// Families are the path prefixes served; any other first segment is a
	// 404. Every family starts at APKGen1.
	Families []string
}

// The repositories' generations and packages as gen.sh writes them.
const (
	// APKGen1 is the repository before a push: km-hello 1.0-r0 and km-data
	// 1.0-r0.
	APKGen1 = "g1"
	// APKGen2 is the repository after a push: km-hello 1.0-r1 replaces
	// 1.0-r0, whose file is gone, as an Alpine or Wolfi push leaves it;
	// km-data is unchanged.
	APKGen2 = "g2"

	// APKPackage is the arch-specific package a row installs. Its command, of
	// the same name, prints APKOutput(gen, arch); it depends on km-data,
	// which gen.sh builds noarch and each index lists under its own
	// architecture.
	APKPackage     = "km-hello"
	APKDataPackage = "km-data"

	// APKKeyName is the name every signature of the fixture carries: where
	// a row puts APKKey under /etc/apk/keys/.
	APKKeyName = "kissmirror-test.rsa.pub"

	// APKPrivate is the pseudo-preset of a company repository, which has no
	// preset: its URL is the fixture's private/ root.
	APKPrivate = "private"
)

// APKArches are the architectures of every layout, as apk names them.
var APKArches = []string{"x86_64", "aarch64"}

// APKRelease is the version of km-hello in a generation.
func APKRelease(gen string) string {
	if gen == APKGen2 {
		return "1.0-r1"
	}
	return "1.0-r0"
}

// APKDataRelease is the version of km-data, the same in both generations.
const APKDataRelease = "1.0-r0"

// APKFiles are the package file names a generation's index lists, the same
// in every layout and architecture.
func APKFiles(gen string) []string {
	return []string{
		APKDataPackage + "-" + APKDataRelease + ".apk",
		APKPackage + "-" + APKRelease(gen) + ".apk",
	}
}

// APKOutput is what km-hello prints: what a row's stdout assertion looks
// for.
func APKOutput(gen, arch string) string {
	return "KM-APK-OK " + gen + " " + arch + " data=" + APKDataRelease
}

// apkDates are the generations' Last-Modified: g2 is a day after g1, as
// gen.sh's SOURCE_DATE_EPOCH.
var apkDates = map[string]time.Time{
	APKGen1: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
	APKGen2: time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC),
}

//go:embed apk/g1 apk/g2 apk/empty apk/packages apk/tampered apk/kissmirror-test.rsa.pub
var apkFS embed.FS

// APKKey is the repositories' public key, PEM: what /etc/apk/keys/APKKeyName
// holds.
func APKKey() []byte { return mustReadAPK("apk/" + APKKeyName) }

func mustReadAPK(name string) []byte {
	b, err := apkFS.ReadFile(name)
	if err != nil {
		panic("fixture: " + err.Error())
	}
	return b
}

// apkPresetRoots is where each apk preset's URL points, relative to a
// family: what the real host's URL has after the host.
var apkPresetRoots = map[string]string{
	"dl-cdn.alpinelinux.org": "alpine/",
	"packages.wolfi.dev":     "os/",
	"apk.cgr.dev":            "chainguard/",
	APKPrivate:               "private/",
}

// APKPresets are the apk presets the fixture stands in for, sorted, with
// APKPrivate.
func APKPresets() []string { return slices.Sorted(maps.Keys(apkPresetRoots)) }

// UpstreamURL is what an apk repo of the harness sets as its upstream's url
// for one family: the fixture's base, the family, then the path the real
// preset URL has. The client-side path under the repo is then the real one:
// <mirror>/alpine/v3.24/main, <mirror>/wolfi.
func (a *APK) UpstreamURL(family, preset string) string {
	root, ok := apkPresetRoots[preset]
	if !ok {
		panic("fixture: no apk preset " + preset)
	}
	return a.URL() + "/" + family + "/" + root
}

// The trees a directory reads: the Alpine form, the Wolfi form, or the index
// with no package. A tree names the directories of both the indexes and the
// package files of its form.
const (
	apkTreeAlpine = "alpine"
	apkTreeWolfi  = "wolfi"
	apkTreeEmpty  = "empty"
)

// apkRoots are the first segments of the layouts, each a preset's root.
var apkRoots = []string{"alpine", "os", "chainguard", "private"}

// apkStorage is the first segments of the storage bucket the Chainguard
// layout redirects its package files to, below the family.
const apkStorage = "r2/chainguard-apk-prod/"

var (
	apkBranchRE = regexp.MustCompile(`^(v[0-9]+\.[0-9]+|edge|latest-stable)$`)
	apkKeyRE    = regexp.MustCompile(`^[A-Za-z0-9@._-]+\.rsa\.pub$`)
)

// apkSplit splits the path under a family into its root, the tree it reads,
// the architecture and the file name, or reports a key file.
func apkSplit(rest string) (root, tree, arch, file string, key, ok bool) {
	segs := strings.Split(rest, "/")
	root = segs[0]
	if len(segs) == 2 && slices.Contains(apkRoots, segs[0]) && apkKeyRE.MatchString(segs[1]) {
		return root, "", "", "", true, true
	}
	switch {
	case len(segs) == 5 && segs[0] == "alpine" && apkBranchRE.MatchString(segs[1]):
		switch segs[2] {
		case "main":
			tree = apkTreeAlpine
		case "community", "testing":
			tree = apkTreeEmpty
		default:
			return "", "", "", "", false, false
		}
		arch, file = segs[3], segs[4]
	case len(segs) == 3 && (segs[0] == "os" || segs[0] == "chainguard" || segs[0] == "private"):
		tree, arch, file = apkTreeWolfi, segs[1], segs[2]
	default:
		return "", "", "", "", false, false
	}
	if !slices.Contains(APKArches, arch) || file == "" {
		return "", "", "", "", false, false
	}
	return root, tree, arch, file, false, true
}

// APKQ1 is the checksum an index gives a package file, Q1 and the base64 of
// the SHA-1 of its control member (spec §4.5): the first gzip member of an
// unsigned package, the second of a signed one; the data member is not
// read, so a tampered copy has its good copy's. "" when the bytes are not
// a package.
func APKQ1(pkg []byte) string {
	r := bytes.NewReader(pkg)
	var members [][]byte
	for r.Len() > 0 && len(members) < 2 {
		start := len(pkg) - r.Len()
		zr, err := gzip.NewReader(r)
		if err != nil {
			return ""
		}
		zr.Multistream(false)
		first, err := tar.NewReader(zr).Next()
		if err != nil && len(members) == 0 {
			return ""
		}
		if _, err := io.Copy(io.Discard, zr); err != nil {
			return ""
		}
		m := pkg[start : len(pkg)-r.Len()]
		if len(members) == 0 && !strings.HasPrefix(first.Name, ".SIGN.") {
			members = append(members, nil) // no signature member
		}
		members = append(members, m)
	}
	if len(members) < 2 {
		return ""
	}
	sum := sha1.Sum(members[1])
	return "Q1" + base64.StdEncoding.EncodeToString(sum[:])
}

// APKStoragePath is where the Chainguard layout of a family redirects a
// package file whose Q1 checksum is q1: the bucket's object, named by the
// checksum, as apk.cgr.dev's redirect names it (its "=" escaped).
func (a *APK) APKStoragePath(family, q1 string) string {
	return "/" + family + "/" + apkStorage + strings.ReplaceAll(url.PathEscape(q1), "=", "%3D")
}

// NewAPK builds an apk fixture without starting a listener.
func NewAPK(o APKOptions) *APK {
	a := &APK{opts: o, gen: map[string]string{}, tamper: map[string]bool{}, counts: map[string]int{}}
	for _, f := range o.Families {
		a.gen[f] = APKGen1
	}
	return a
}

// StartAPK runs an apk fixture on a loopback listener for the duration of the
// test. Only KissMirror talks to it, so loopback is enough.
func StartAPK(t testing.TB, o APKOptions) *APK {
	t.Helper()
	a := NewAPK(o)
	a.srv = httptest.NewServer(a.Handler())
	t.Cleanup(a.Stop)
	return a
}

// URL is the fixture's base URL.
func (a *APK) URL() string {
	if a.srv == nil {
		return ""
	}
	return a.srv.URL
}

// Stop closes the listener. The counts stay readable afterwards.
func (a *APK) Stop() {
	if a.srv != nil {
		a.srv.Close()
		a.srv = nil
	}
}

// SetGeneration moves a family's repositories to another generation, every
// layout at once: a push (the apk-push row of spec §8.2).
func (a *APK) SetGeneration(family, gen string) error {
	if gen != APKGen1 && gen != APKGen2 {
		return fmt.Errorf("fixture: no apk generation %q", gen)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if _, ok := a.gen[family]; !ok {
		return fmt.Errorf("fixture: no apk family %q", family)
	}
	a.gen[family] = gen
	return nil
}

// Generation is the generation a family serves now.
func (a *APK) Generation(family string) string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.gen[family]
}

// TamperPackages makes a family serve the committed tampered copy in place of
// the package file it replaces (x86_64's km-hello 1.0-r0, one data byte
// flipped, the size kept), or the good one again: a file altered upstream
// behind its index (acceptance criterion 2), which the mirror must refuse.
func (a *APK) TamperPackages(family string, on bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.tamper[family] = on
}

// Snapshot is the request counter as it stands.
func (a *APK) Snapshot() Counts {
	a.mu.Lock()
	defer a.mu.Unlock()
	return Counts(maps.Clone(a.counts))
}

// Handler is the fixture as an http.Handler.
func (a *APK) Handler() http.Handler { return http.HandlerFunc(a.serve) }

func (a *APK) serve(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "the fixture serves reads only", http.StatusMethodNotAllowed)
		return
	}
	family, rest, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
	a.mu.Lock()
	gen, known := a.gen[family]
	tamper := a.tamper[family]
	if known {
		if r.Method == http.MethodHead {
			a.counts[HeadKey(r.URL.Path)]++
		} else {
			a.counts[r.URL.Path]++
		}
	}
	a.mu.Unlock()
	if !known {
		http.NotFound(w, r)
		return
	}
	if q1, isObject := strings.CutPrefix(rest, apkStorage); isObject {
		a.serveStorage(w, r, gen, tamper, q1)
		return
	}
	root, tree, arch, file, key, ok := apkSplit(rest)
	if !ok {
		http.NotFound(w, r)
		return
	}
	if key {
		w.Header().Set("Content-Type", "application/x-pem-file")
		http.ServeContent(w, r, "", apkDates[APKGen1], bytes.NewReader(APKKey()))
		return
	}
	var name string
	switch {
	case file == "APKINDEX.tar.gz" && tree == apkTreeEmpty:
		name = "apk/empty/APKINDEX.tar.gz"
	case file == "APKINDEX.tar.gz":
		name = "apk/" + gen + "/" + tree + "/" + arch + "/APKINDEX.tar.gz"
	case tree != apkTreeEmpty && slices.Contains(APKFiles(gen), file):
		name = apkPackageFile(tree, arch, file, tamper)
		if root == "chainguard" {
			// Chainguard's answer to a package download: the object in
			// the bucket, named by its checksum, through a pre-signed URL
			// whose query the mirror must keep.
			body, err := apkFS.ReadFile(name)
			if err != nil {
				http.NotFound(w, r)
				return
			}
			http.Redirect(w, r, a.APKStoragePath(family, APKQ1(body))+"?X-Amz-Expires=3600&X-Amz-Signature=fixture", http.StatusSeeOther)
			return
		}
	default:
		// A file of the other generation, or of none: gone, as it is from
		// the real repository after a push.
		http.NotFound(w, r)
		return
	}
	body, err := apkFS.ReadFile(name)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if file == "APKINDEX.tar.gz" {
		w.Header().Set("Content-Type", "application/gzip")
		if root == "os" || root == "private" {
			w.Header().Set("Cache-Control", "no-store")
		}
	} else {
		w.Header().Set("Content-Type", "application/octet-stream")
	}
	// The ETag and Last-Modified make a revalidation of an index a 304 until
	// the family moves to the other generation.
	w.Header().Set("ETag", `"`+hexSum(body)[:32]+`"`)
	http.ServeContent(w, r, "", apkDates[gen], bytes.NewReader(body))
}

// apkPackageFile is the embedded file of a package of a tree: its form's
// copy, or the tampered one where there is one and the family is tampered.
func apkPackageFile(tree, arch, file string, tamper bool) string {
	if tamper {
		if _, err := apkFS.Open("apk/tampered/" + tree + "/" + arch + "/" + file); err == nil {
			return "apk/tampered/" + tree + "/" + arch + "/" + file
		}
	}
	return "apk/packages/" + tree + "/" + arch + "/" + file
}

// serveStorage answers a request for an object of the Chainguard layout's
// bucket: the Wolfi-form package file of the family's generation whose Q1
// checksum names it, tampered like the others when the family is. The
// signature of the pre-signed URL is not checked.
func (a *APK) serveStorage(w http.ResponseWriter, r *http.Request, gen string, tamper bool, q1 string) {
	for _, arch := range APKArches {
		for _, file := range APKFiles(gen) {
			good, err := apkFS.ReadFile(apkPackageFile(apkTreeWolfi, arch, file, false))
			if err != nil || APKQ1(good) != q1 {
				continue
			}
			body, err := apkFS.ReadFile(apkPackageFile(apkTreeWolfi, arch, file, tamper))
			if err != nil {
				break
			}
			w.Header().Set("Content-Type", "application/octet-stream")
			http.ServeContent(w, r, "", apkDates[gen], bytes.NewReader(body))
			return
		}
	}
	http.NotFound(w, r)
}

// The classes of apk spec §4.1, as the fixture counts them.
const (
	APKClassIndex   = "index"   // APKINDEX.tar.gz
	APKClassPackage = "package" // *.apk
	APKClassOther   = "other"   // keys and the rest
)

// APKClass sorts a path — a request path, a key or a path under a root — into
// the class of apk spec §4.1 it belongs to. A listing (a path ending in /)
// is "other" here: the fixture has none.
func APKClass(p string) string {
	switch base := path.Base(p); {
	case strings.HasSuffix(p, "/"):
		return APKClassOther
	case base == "APKINDEX.tar.gz":
		return APKClassIndex
	case strings.HasSuffix(base, ".apk"):
		return APKClassPackage
	}
	return APKClassOther
}

// apkFamilyClass totals a family's paths of one class; HEADs are left out,
// since only a GET transfers a file.
func (c Counts) apkFamilyClass(family, class string) int {
	prefix := "/" + family + "/"
	return c.Matching(func(p string) bool { return strings.HasPrefix(p, prefix) && APKClass(p) == class })
}

// APKPackages is how many package files a family was asked for.
func (c Counts) APKPackages(family string) int { return c.apkFamilyClass(family, APKClassPackage) }

// APKIndexes is how many APKINDEX.tar.gz requests a family answered,
// revalidations included.
func (c Counts) APKIndexes(family string) int { return c.apkFamilyClass(family, APKClassIndex) }

// APKPackageRepeats is the most times one package file of a family was asked
// for: 1 is "every package file fetched from the upstream once".
func (c Counts) APKPackageRepeats(family string) int {
	prefix := "/" + family + "/"
	most := 0
	for p, n := range c {
		if strings.HasPrefix(p, prefix) && APKClass(p) == APKClassPackage && n > most {
			most = n
		}
	}
	return most
}

// APKExpect is what an apk row's `fixture:` block may assert, counted over
// the row's own family. The matrix inlines it into its Fixture block, so the
// keys sit beside the pypi and apt ones.
type APKExpect struct {
	// PackagesFirstMin is the least number of package files the first run
	// made the fixture serve: a cold install really went upstream.
	PackagesFirstMin int `yaml:"apk_packages_min"`
	// PackagesLast is how many the last run may make it serve. Zero is the
	// second container's install of acceptance criterion 1.
	PackagesLast *int `yaml:"apk_packages_last"`
	// PackageRepeatsMax is the most times any one package file may have been
	// fetched over the whole row: 1 is "fetched once, served from disk after".
	PackageRepeatsMax *int `yaml:"apk_package_repeats_max"`
	// IndexesMin is the least number of index requests the row made the
	// fixture answer: apk update went through the mirror.
	IndexesMin int `yaml:"apk_indexes_min"`
	// IndexesLast is how many the last run may make it answer. Zero is an
	// index served from the cache within its ttl, even where the upstream
	// says no-store (spec §4.2).
	IndexesLast *int `yaml:"apk_indexes_last"`
}

// Check returns what does not hold, one line each, empty when all does.
func (e APKExpect) Check(family string, first, last, total Counts) []string {
	var out []string
	if n := first.APKPackages(family); n < e.PackagesFirstMin {
		out = append(out, fmt.Sprintf("the first run made the fixture serve %d package files, want at least %d (%v)",
			n, e.PackagesFirstMin, first.Paths()))
	}
	if e.PackagesLast != nil {
		if n := last.APKPackages(family); n != *e.PackagesLast {
			out = append(out, fmt.Sprintf("the last run made the fixture serve %d package files, want %d (%v)",
				n, *e.PackagesLast, last.Paths()))
		}
	}
	if e.PackageRepeatsMax != nil {
		if n := total.APKPackageRepeats(family); n > *e.PackageRepeatsMax {
			out = append(out, fmt.Sprintf("a package file was fetched %d times, want at most %d (%v)",
				n, *e.PackageRepeatsMax, total.Paths()))
		}
	}
	if n := total.APKIndexes(family); n < e.IndexesMin {
		out = append(out, fmt.Sprintf("the fixture answered %d index requests, want at least %d (%v)",
			n, e.IndexesMin, total.Paths()))
	}
	if e.IndexesLast != nil {
		if n := last.APKIndexes(family); n != *e.IndexesLast {
			out = append(out, fmt.Sprintf("the last run made the fixture answer %d index requests, want %d (%v)",
				n, *e.IndexesLast, last.Paths()))
		}
	}
	return out
}
