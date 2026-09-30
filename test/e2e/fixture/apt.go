package fixture

import (
	"bytes"
	"embed"
	"fmt"
	"io/fs"
	"maps"
	"net/http"
	"net/http/httptest"
	"path"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// APT is the fixture of the apt rows (apt spec §9.2): the signed archive
// committed under apt/, which gen.sh regenerates, served under every layout
// the apt presets use (spec §5.1), once per row family. It never reaches the
// network, and it counts every request so that a row can assert what a client
// made KissMirror ask for.
//
// A request path is /<family>/<rest>. The family comes first so that the rows
// that go through the same preset still count separately: each apt repo of the
// harness points its preset at <URL>/<family>/..., which UpstreamURL
// spells. <rest> is one of the layouts below, the archive root first and the
// path under it after, exactly as the real host has it:
//
//	debian/, debian-security/, ubuntu/, ubuntu-ports/   Debian and Ubuntu
//	linux/ubuntu/, linux/debian/                        Docker (packages under dists/<suite>/pool/)
//	ubuntu/<version>/prod/, debian/<version>/prod/,
//	repos/<name>/                                       Microsoft
//	pub/repos/apt/                                      PostgreSQL
//	node_<major>.x/                                     NodeSource (suite nodistro)
//	<owner>/<name>/ubuntu/                              a Launchpad PPA
//	compute/cuda/repos/<distro>/<x86_64 or sbsa>/       NVIDIA CUDA, a flat repository
//	libnvidia-container/stable/deb/<arch>/              NVIDIA container toolkit, flat,
//	                                                    SHA512 only
//	rocm/apt/<version or latest>/                       ROCm
//
// plus the key files of APTKeyPaths. Every archive has the suite kmtest; the common layout
// also has nodistro, NodeSource's only suite, over the same pool. A flat
// repository (AI spec §4.1) has no suite: its InRelease and Packages sit
// beside the package files, which it names ./<file>. CUDA's lists
// cuda-keyring too, which holds the archive's key as NVIDIA's holds
// theirs: the CUDA guide takes the key from it.
//
// Counts are keyed by request path for a GET, whatever its answer, and by
// HeadKey(path) for a HEAD: "no package file was fetched" is then a count of
// package paths, 404s included, since a mirror that asked for a file it could
// not get has still asked.
type APT struct {
	Headers // what it was sent: the matrix greps it for client tokens

	opts APTOptions

	mu      sync.Mutex
	gen     map[string]string // family -> APTGen1 or APTGen2
	corrupt map[string]bool   // family -> package files served altered
	counts  map[string]int

	srv *httptest.Server
}

// APTOptions configures an apt fixture.
type APTOptions struct {
	// Families are the path prefixes served; any other first segment is a
	// 404. Every family starts at APTGen1.
	Families []string
}

// The archive's generations, suites and components as gen.sh writes them.
const (
	// APTGen1 is the archive before a push: version 1.0 of every package.
	APTGen1 = "g1"
	// APTGen2 is the archive after a push: version 1.1, with 1.0's package
	// files and every by-hash object of g1 still in place, as Debian's
	// archive keeps them for a while.
	APTGen2 = "g2"

	// APTSuite is the suite of every layout.
	APTSuite = "kmtest"
	// APTNodistroSuite is NodeSource's suite, served by the common layout
	// beside APTSuite.
	APTNodistroSuite = "nodistro"
	// APTComponent is the component of the common layout; Docker's is
	// APTDockerComponent.
	APTComponent       = "main"
	APTDockerComponent = "stable"

	// APTPackage is the arch-specific package a row installs (amd64 and
	// arm64). Its command, of the same name, prints APTOutput(gen, arch);
	// it depends on km-data, which is Architecture: all. The source package
	// is km-hello too.
	APTPackage     = "km-hello"
	APTDataPackage = "km-data"
)

// APTVersion is the version of every package of a generation.
func APTVersion(gen string) string {
	if gen == APTGen2 {
		return "1.1"
	}
	return "1.0"
}

// APTOutput is what km-hello prints: what a row's stdout assertion looks
// for. The data part comes from km-data, so a client that mixed two
// generations shows it.
func APTOutput(gen, arch string) string {
	return "KM-APT-OK " + gen + " " + arch + " data=" + gen
}

// aptDates are the Date fields of the generations' Release files, which are
// also their Last-Modified: g2 is a day after g1.
var aptDates = map[string]time.Time{
	APTGen1: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
	APTGen2: time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC),
}

//go:embed apt/g1 apt/g2 apt/test-key.asc apt/test-key.gpg
var aptFS embed.FS

// APTKey is the archive's public key, ASCII-armored: what a `signed-by` file
// named *.asc holds, and what every key path of the fixture serves.
func APTKey() []byte { return mustRead("apt/test-key.asc") }

// APTKeyring is the same key as a binary keyring: a `signed-by` file named
// *.gpg.
func APTKeyring() []byte { return mustRead("apt/test-key.gpg") }

func mustRead(name string) []byte {
	b, err := aptFS.ReadFile(name)
	if err != nil {
		panic("fixture: " + err.Error())
	}
	return b
}

// APTKeyPaths are the key files of the third-party presets (apt spec §4.5),
// relative to the family: each serves APTKey.
var APTKeyPaths = []string{
	"linux/ubuntu/gpg",
	"linux/debian/gpg",
	"keys/microsoft.asc",
	"pub/repos/apt/ACCC4CF8.asc",
	"gpgkey/nodesource-repo.gpg.key",
	"libnvidia-container/gpgkey",
	"rocm/rocm.gpg.key",
}

// aptPresetRoots is where each apt preset's URL points, relative to a
// family: what the real host's URL has after the host.
var aptPresetRoots = map[string]string{
	"deb.debian.org":           "debian/",
	"deb.debian.org-security":  "debian-security/",
	"archive.ubuntu.com":       "ubuntu/",
	"security.ubuntu.com":      "ubuntu/",
	"ports.ubuntu.com":         "ubuntu-ports/",
	"download.docker.com":      "linux/",
	"packages.microsoft.com":   "",
	"apt.postgresql.org":       "pub/repos/apt/",
	"deb.nodesource.com":       "",
	"ppa.launchpadcontent.net": "",
	// NVIDIA's and AMD's (AI spec §4).
	"developer.download.nvidia.com": "compute/cuda/repos/",
	"nvidia.github.io":              "libnvidia-container/",
	"repo.radeon.com":               "",
}

// APTPresets are the apt presets the fixture stands in for, sorted.
func APTPresets() []string { return slices.Sorted(maps.Keys(aptPresetRoots)) }

// UpstreamURL is what an apt repo of the harness sets as its preset's url
// for one family: the fixture's base, the family, then the path the real
// preset URL has. The client-side path under the repo is then the real one:
// <mirror>/docker-ce/ubuntu, <mirror>/microsoft/ubuntu/24.04/prod,
// <mirror>/nodesource/node_22.x, <mirror>/ppa/<owner>/<name>/ubuntu.
func (a *APT) UpstreamURL(family, preset string) string {
	root, ok := aptPresetRoots[preset]
	if !ok {
		panic("fixture: no apt preset " + preset)
	}
	return a.URL() + "/" + family + "/" + root
}

// aptLayouts are the archive roots served, with the tree each one reads: the
// common layout (pool/ beside dists/), Docker's (the pool under
// dists/<suite>/, component stable), or a flat repository's directory
// (flat: SHA256, as CUDA's; flat512: SHA512 only, as the container
// toolkit's).
var aptLayouts = []struct {
	re      *regexp.Regexp
	variant string
}{
	{regexp.MustCompile(`^(debian|debian-security|ubuntu|ubuntu-ports)/$`), "std"},
	{regexp.MustCompile(`^linux/(ubuntu|debian)/$`), "docker"},
	{regexp.MustCompile(`^(ubuntu|debian)/[0-9][0-9.]*/prod/$`), "std"},
	{regexp.MustCompile(`^repos/[a-z0-9._-]+/$`), "std"},
	{regexp.MustCompile(`^pub/repos/apt/$`), "std"},
	{regexp.MustCompile(`^node_[0-9]+\.x/$`), "std"},
	{regexp.MustCompile(`^[a-z0-9._+-]+/[a-z0-9._+-]+/ubuntu/$`), "std"},
	{regexp.MustCompile(`^rocm/apt/([0-9][0-9.]*|latest)/$`), "std"},
	{regexp.MustCompile(`^compute/cuda/repos/(ubuntu[0-9]{4}|debian[0-9]+)/(x86_64|sbsa)/$`), "flat"},
	{regexp.MustCompile(`^libnvidia-container/stable/deb/(amd64|arm64)/$`), "flat512"},
}

// aptSplit splits the path under a family into the tree it reads and the path
// in it: the archive root is everything before the first dists or pool
// segment, and must be one of aptLayouts; a flat repository's root is the
// directory the file is in.
func aptSplit(rest string) (variant, rel string, ok bool) {
	segs := strings.Split(rest, "/")
	if !slices.Contains(segs, "dists") && !slices.Contains(segs, "pool") {
		dir, file := path.Split(rest)
		for _, l := range aptLayouts {
			if strings.HasPrefix(l.variant, "flat") && l.re.MatchString(dir) && fs.ValidPath(file) {
				return l.variant, file, true
			}
		}
		return "", "", false
	}
	for i, s := range segs {
		if s != "dists" && s != "pool" {
			continue
		}
		root := strings.Join(segs[:i], "/") + "/"
		rel = strings.Join(segs[i:], "/")
		if !fs.ValidPath(rel) {
			return "", "", false
		}
		for _, l := range aptLayouts {
			if l.re.MatchString(root) {
				return l.variant, rel, true
			}
		}
		return "", "", false
	}
	return "", "", false
}

// NewAPT builds an apt fixture without starting a listener.
func NewAPT(o APTOptions) *APT {
	a := &APT{opts: o, gen: map[string]string{}, corrupt: map[string]bool{}, counts: map[string]int{}}
	for _, f := range o.Families {
		a.gen[f] = APTGen1
	}
	return a
}

// StartAPT runs an apt fixture on a loopback listener for the duration of the
// test. Only KissMirror talks to it, so loopback is enough.
func StartAPT(t testing.TB, o APTOptions) *APT {
	t.Helper()
	a := NewAPT(o)
	a.srv = httptest.NewServer(a.wrap(a.Handler()))
	t.Cleanup(a.Stop)
	return a
}

// URL is the fixture's base URL.
func (a *APT) URL() string {
	if a.srv == nil {
		return ""
	}
	return a.srv.URL
}

// Stop closes the listener. The counts stay readable afterwards.
func (a *APT) Stop() {
	if a.srv != nil {
		a.srv.Close()
		a.srv = nil
	}
}

// SetGeneration moves a family's archive to another generation, every layout
// at once: an archive push (the apt-push row of spec §9.3).
func (a *APT) SetGeneration(family, gen string) error {
	if gen != APTGen1 && gen != APTGen2 {
		return fmt.Errorf("fixture: no apt generation %q", gen)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if _, ok := a.gen[family]; !ok {
		return fmt.Errorf("fixture: no apt family %q", family)
	}
	a.gen[family] = gen
	return nil
}

// Generation is the generation a family serves now.
func (a *APT) Generation(family string) string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.gen[family]
}

// CorruptPackages makes a family's package files come out with their last
// byte altered, or whole again: a file changed upstream behind its index
// (acceptance criterion 5), which the mirror must refuse.
func (a *APT) CorruptPackages(family string, on bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.corrupt[family] = on
}

// Snapshot is the request counter as it stands.
func (a *APT) Snapshot() Counts {
	a.mu.Lock()
	defer a.mu.Unlock()
	return Counts(maps.Clone(a.counts))
}

// Handler is the fixture as an http.Handler.
func (a *APT) Handler() http.Handler { return http.HandlerFunc(a.serve) }

func (a *APT) serve(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "the fixture serves reads only", http.StatusMethodNotAllowed)
		return
	}
	family, rest, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
	a.mu.Lock()
	gen, known := a.gen[family]
	corrupt := a.corrupt[family]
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
	if slices.Contains(APTKeyPaths, rest) {
		w.Header().Set("Content-Type", "application/pgp-keys")
		http.ServeContent(w, r, "", aptDates[APTGen1], bytes.NewReader(APTKey()))
		return
	}
	variant, rel, ok := aptSplit(rest)
	if !ok {
		http.NotFound(w, r)
		return
	}
	body, err := aptFS.ReadFile("apt/" + gen + "/" + variant + "/" + rel)
	if err != nil {
		// A directory is a read error too: the fixture lists nothing.
		http.NotFound(w, r)
		return
	}
	if corrupt && APTClass(rel) == APTClassPackage {
		body = bytes.Clone(body)
		body[len(body)-1] ^= 0xff
	}
	w.Header().Set("Content-Type", aptContentType(rel))
	// The ETag and Last-Modified make a revalidation of InRelease a 304
	// until the family moves to the other generation.
	w.Header().Set("ETag", `"`+hexSum(body)[:32]+`"`)
	http.ServeContent(w, r, "", aptDates[gen], bytes.NewReader(body))
}

func aptContentType(p string) string {
	switch base := path.Base(p); {
	case base == "InRelease" || base == "Release":
		return "text/plain; charset=utf-8"
	case base == "Release.gpg":
		return "application/pgp-signature"
	case strings.HasSuffix(base, ".deb"):
		return "application/vnd.debian.binary-package"
	case strings.HasSuffix(base, ".xz"):
		return "application/x-xz"
	case strings.HasSuffix(base, ".gz"):
		return "application/gzip"
	case strings.HasSuffix(base, ".dsc"):
		return "text/plain; charset=utf-8"
	}
	return "application/octet-stream"
}

// The classes of apt spec §4.1, as the fixture counts them.
const (
	APTClassRelease = "release" // InRelease, Release, Release.gpg
	APTClassIndex   = "index"   // anything else under dists/<suite>/, by path or by hash
	APTClassPackage = "package" // .deb, .udeb, .ddeb, .dsc, .diff.gz, .tar.*
	APTClassOther   = "other"   // keys and the rest
)

// APTClass sorts a path — a request path, a key or a path under an archive
// root — into the class of apt spec §4.1 it belongs to.
func APTClass(p string) string {
	base := path.Base(p)
	switch {
	case strings.HasSuffix(base, ".deb"), strings.HasSuffix(base, ".udeb"), strings.HasSuffix(base, ".ddeb"),
		strings.HasSuffix(base, ".dsc"), strings.HasSuffix(base, ".diff.gz"), strings.Contains(base, ".tar."):
		return APTClassPackage
	}
	segs := strings.Split(strings.Trim(p, "/"), "/")
	for i, s := range segs {
		if s != "dists" || i+2 >= len(segs) {
			continue
		}
		if i+3 == len(segs) && (base == "InRelease" || base == "Release" || base == "Release.gpg") {
			return APTClassRelease
		}
		return APTClassIndex
	}
	// A flat repository's (AI spec §4.1), as the format sorts them.
	switch {
	case slices.Contains(segs, "pool"):
	case base == "InRelease" || base == "Release" || base == "Release.gpg":
		return APTClassRelease
	case strings.HasPrefix(base, "Packages") || strings.HasPrefix(base, "Sources"),
		len(segs) >= 3 && segs[len(segs)-3] == "by-hash":
		return APTClassIndex
	}
	return APTClassOther
}

// aptFamilyClass totals a family's paths of one class; HEADs are left out,
// since only a GET transfers a file.
func (c Counts) aptFamilyClass(family, class string) int {
	prefix := "/" + family + "/"
	return c.Matching(func(p string) bool { return strings.HasPrefix(p, prefix) && APTClass(p) == class })
}

// APTPackages is how many package files a family was asked for.
func (c Counts) APTPackages(family string) int { return c.aptFamilyClass(family, APTClassPackage) }

// APTIndexes is how many index files, by path or by hash, a family was asked
// for.
func (c Counts) APTIndexes(family string) int { return c.aptFamilyClass(family, APTClassIndex) }

// APTReleases is how many InRelease, Release and Release.gpg requests a
// family answered, revalidations included.
func (c Counts) APTReleases(family string) int { return c.aptFamilyClass(family, APTClassRelease) }

// APTPackageRepeats is the most times one package file of a family was asked
// for: 1 is "every package file fetched from the upstream once".
func (c Counts) APTPackageRepeats(family string) int {
	prefix := "/" + family + "/"
	most := 0
	for p, n := range c {
		if strings.HasPrefix(p, prefix) && APTClass(p) == APTClassPackage && n > most {
			most = n
		}
	}
	return most
}

// APTExpect is what an apt row's `fixture:` block may assert, counted over
// the row's own family. The matrix inlines it into its Fixture block, so the
// keys sit beside the pypi ones.
type APTExpect struct {
	// PackagesFirstMin is the least number of package files the first run
	// made the fixture serve: a cold install really went upstream.
	PackagesFirstMin int `yaml:"apt_packages_min"`
	// PackagesLast is how many the last run may make it serve. Zero is the
	// second container's install of acceptance criterion 1.
	PackagesLast *int `yaml:"apt_packages_last"`
	// PackageRepeatsMax is the most times any one package file may have been
	// fetched over the whole row: 1 is "fetched once, served from disk after".
	PackageRepeatsMax *int `yaml:"apt_package_repeats_max"`
	// IndexesMin is the least number of index files the row made the fixture
	// serve: apt-get update went through the mirror.
	IndexesMin int `yaml:"apt_indexes_min"`
}

// Check returns what does not hold, one line each, empty when all does.
func (e APTExpect) Check(family string, first, last, total Counts) []string {
	var out []string
	if n := first.APTPackages(family); n < e.PackagesFirstMin {
		out = append(out, fmt.Sprintf("the first run made the fixture serve %d package files, want at least %d (%v)",
			n, e.PackagesFirstMin, first.Paths()))
	}
	if e.PackagesLast != nil {
		if n := last.APTPackages(family); n != *e.PackagesLast {
			out = append(out, fmt.Sprintf("the last run made the fixture serve %d package files, want %d (%v)",
				n, *e.PackagesLast, last.Paths()))
		}
	}
	if e.PackageRepeatsMax != nil {
		if n := total.APTPackageRepeats(family); n > *e.PackageRepeatsMax {
			out = append(out, fmt.Sprintf("a package file was fetched %d times, want at most %d (%v)",
				n, *e.PackageRepeatsMax, total.Paths()))
		}
	}
	if n := total.APTIndexes(family); n < e.IndexesMin {
		out = append(out, fmt.Sprintf("the fixture served %d index files, want at least %d (%v)",
			n, e.IndexesMin, total.Paths()))
	}
	return out
}
