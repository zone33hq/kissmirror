package fixture

import (
	"bytes"
	"embed"
	"fmt"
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

// RPM is the fixture of the rpm rows (rpm spec §8.1): the signed repositories
// committed under rpm/, which gen.sh regenerates, served under the layout of
// every rpm preset (spec §5.1), once per row family. It never reaches the
// network, and it counts every request so that a row can assert what a
// client made KissMirror ask for.
//
// A request path is /<family>/<preset>/<rest>. The family comes first so that
// the rows that go through the same preset still count separately, and the
// preset second because several real hosts publish their repositories at
// the root of their URL, whose layouts would otherwise meet: each rpm repo
// of the harness points its preset at <URL>/<family>/<preset>/<root>, which
// UpstreamURL spells. <rest> is the path under the preset's root, exactly as
// the real host has it:
//
//	dl.rockylinux.org          pub/rocky/<ver>/BaseOS/<arch>/os/, and
//	                           <ver>/extras/<arch>/os/ listing epel-release
//	repo.almalinux.org         almalinux/<ver>/BaseOS/<arch>/os/, and
//	                           <ver>/extras/<arch>/os/ listing epel-release
//	mirror.stream.centos.org   <n>-stream/BaseOS/<arch>/os/
//	dl.fedoraproject.org       pub/fedora/linux/releases/<ver>/Everything/<arch>/os/
//	                           and development/rawhide/Everything/<arch>/os/
//	dl.fedoraproject.org-epel  pub/epel/<ver>/Everything/<arch>/
//	yum.oracle.com             repo/OracleLinux/OL<n>/baseos/latest/<arch>/
//	cdn-ubi.redhat.com         content/public/ubi/dist/ubi<n>/<ver>/<arch>/baseos/os/
//	cdn.amazonlinux.com        al2023/core/guids/<guid>/<arch>/ (any guid of 64
//	                           hex digits), al2023/<section>/mirrors/<release>/<arch>/mirror.list
//	                           naming RPMAmazonGUID, and the packages under
//	                           al2023/blobstore/<sha256>/
//	download.docker.com-rpm    linux/{centos,rhel,fedora}/<ver>/<arch>/stable/
//	packages.microsoft.com-rpm {rhel,centos,fedora,amazonlinux}/<ver>/prod/, both
//	                           architectures in one repository
//	download.postgresql.org    pub/repos/yum/<major>/redhat/rhel-<ver>-<arch>/
//	rpm.nodesource.com         pub_<major>.x/nodistro/nodejs/<arch>/
//	rpm.releases.hashicorp.com {RHEL,fedora,AmazonLinux}/<ver>/<arch>/stable/
//	developer.download.nvidia.com-rpm
//	                           compute/cuda/repos/{rhel<n>,amzn2023,fedora<n>}/<x86_64 or sbsa>/,
//	                           sbsa being NVIDIA's name for aarch64
//	nvidia.github.io-rpm       libnvidia-container/stable/rpm/<arch>/
//	repo.radeon.com-rpm        rocm/el<n>/<version or latest>/main/, both
//	                           architectures in one repository
//	private                    private/<any path>/<arch>/, a company repository
//	                           (spec §5.3)
//
// Those directories list the packages: km-hello and km-data, and the source
// package, under Packages/k/ (Amazon Linux's under the blobstore). Every
// other directory below a preset's root that a client asks a repodata/ file
// of is a repository with no package, compressed like the preset's: the
// sections an image enables beside the one a row installs from (AppStream,
// extras, updates, CRB) must answer, or dnf stops. Rocky Linux's and
// AlmaLinux's extras list the stand-in epel-release, as the real ones list
// EPEL's, from which the EPEL guide installs it. The metadata's
// compression is the real host's: zstd for Fedora and Docker, xz for EPEL,
// gzip for the others; Amazon Linux's metadata files have simple names, the
// others' begin with their sha256.
//
// Every repodata/ has repomd.xml.asc, signed with the key RPMKey, which
// every key path of RPMKeyPaths serves, as does any file named
// RPM-GPG-KEY-* and every repomd.xml.key.
//
// Counts are keyed by request path for a GET, whatever its answer, and by
// HeadKey(path) for a HEAD, as the apt and apk fixtures' are.
type RPM struct {
	opts RPMOptions

	mu     sync.Mutex
	gen    map[string]string // family -> RPMGen1 or RPMGen2
	tamper map[string]bool   // family -> tampered package files served
	counts map[string]int

	srv *httptest.Server
}

// RPMOptions configures an rpm fixture.
type RPMOptions struct {
	// Families are the path prefixes served; any other first segment is a
	// 404. Every family starts at RPMGen1.
	Families []string
}

// The repositories' generations and packages as gen.sh writes them.
const (
	// RPMGen1 is the repository before a push: km-hello 1.0-1 and km-data
	// 1.0-1.
	RPMGen1 = "g1"
	// RPMGen2 is the repository after a push: km-hello 1.0-2 replaces 1.0-1,
	// whose file is gone, as a push leaves a repository; km-data is
	// unchanged.
	RPMGen2 = "g2"

	// RPMPackage is the arch-specific package a row installs. Its command,
	// of the same name, prints RPMOutput(gen, arch); it requires km-data,
	// which is noarch.
	RPMPackage     = "km-hello"
	RPMDataPackage = "km-data"

	// RPMKeyName is the file name of the public key: where a row puts RPMKey
	// under /etc/pki/rpm-gpg/, and what the private layout serves it as.
	RPMKeyName = "RPM-GPG-KEY-kissmirror-test"

	// RPMEPELRelease is the stand-in for the epel-release that Rocky
	// Linux's and AlmaLinux's extras list, from which the EPEL guide
	// installs it: it installs EPEL 9's own repository files, and the test
	// key as RPM-GPG-KEY-EPEL-9. It is signed with the test key, as the
	// real one is with the distribution's.
	RPMEPELRelease = "epel-release-9-11.kissmirror.noarch.rpm"

	// RPMPrivate is the pseudo-preset of a company repository, which has no
	// preset: its URL is the fixture's private/ root.
	RPMPrivate = "private"
)

// RPMArches are the architectures of every layout, as dnf's $basearch names
// them.
var RPMArches = []string{"x86_64", "aarch64"}

// RPMRelease is the version-release of km-hello in a generation.
func RPMRelease(gen string) string {
	if gen == RPMGen2 {
		return "1.0-2"
	}
	return "1.0-1"
}

// RPMDataRelease is the version-release of km-data, the same in both
// generations.
const RPMDataRelease = "1.0-1"

// RPMFiles are the package file names a generation's repository of one
// architecture lists: km-data, km-hello of that architecture and its source
// package. Amazon Linux's form lists no source package.
func RPMFiles(gen, arch string) []string {
	return []string{
		RPMDataPackage + "-" + RPMDataRelease + ".noarch.rpm",
		RPMPackage + "-" + RPMRelease(gen) + "." + arch + ".rpm",
		RPMPackage + "-" + RPMRelease(gen) + ".src.rpm",
	}
}

// RPMOutput is what km-hello prints: what a row's stdout assertion looks
// for.
func RPMOutput(gen, arch string) string {
	return "KM-RPM-OK " + gen + " " + arch + " data=" + RPMDataRelease
}

// RPMAmazonGUID is the guids/ directory Amazon Linux's mirror.list names in a
// generation: a new one per release, as cdn.amazonlinux.com's.
func RPMAmazonGUID(gen string) string {
	if gen == RPMGen2 {
		return "2222222222222222222222222222222222222222222222222222222222222222"
	}
	return "1111111111111111111111111111111111111111111111111111111111111111"
}

// rpmDates are the generations' Last-Modified: g2 is a day after g1, as
// gen.sh's SOURCE_DATE_EPOCH.
var rpmDates = map[string]time.Time{
	RPMGen1: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
	RPMGen2: time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC),
}

//go:embed rpm/g1 rpm/g2 rpm/empty rpm/extras rpm/packages rpm/tampered rpm/RPM-GPG-KEY-kissmirror-test
var rpmFS embed.FS

// RPMKey is the repositories' public key, ASCII-armored: what a row imports
// with rpm --import, and what every key path of the fixture serves.
func RPMKey() []byte { return mustReadRPM("rpm/" + RPMKeyName) }

func mustReadRPM(name string) []byte {
	b, err := rpmFS.ReadFile(name)
	if err != nil {
		panic("fixture: " + err.Error())
	}
	return b
}

// The forms of the committed trees: the compression of the metadata, or
// Amazon Linux's form.
const (
	rpmGzip   = "gz"
	rpmXZ     = "xz"
	rpmZstd   = "zst"
	rpmAmazon = "amazon"
)

// rpmLayout is one preset as the fixture serves it.
type rpmLayout struct {
	// root is where the preset's URL points, relative to its slot: what the
	// real host's URL has after the host.
	root string
	// repo matches the directories below root that list the packages; its
	// first group is the architecture, and a layout without one publishes
	// both architectures in one repository.
	repo *regexp.Regexp
	// example is one such directory, {arch} standing for the architecture.
	example string
	// form is the committed tree its repositories read.
	form string
	// keys are the key files below root the real host publishes (spec §4.5).
	keys []string
	// dirKey is the key file name the real host publishes in a directory
	// that repo matches, and names in the repository file it publishes
	// beside it (NVIDIA's cuda-<distro>.repo), nil for a layout with none.
	dirKey func(dir string) string
	// extras matches the directories below root that list epel-release
	// alone (RPMEPELRelease), nil for a layout with none.
	extras *regexp.Regexp
}

const rpmArch = `(x86_64|aarch64)`

// rpmCUDAArch is the architecture of NVIDIA's CUDA directories: sbsa is
// its name for aarch64 (rpmArchOf).
const rpmCUDAArch = `(x86_64|aarch64|sbsa)`

// rpmArchOf is the architecture a layout's directory names, as the
// committed trees name it.
func rpmArchOf(dir string) string {
	if dir == "sbsa" {
		return "aarch64"
	}
	return dir
}

var rpmLayouts = map[string]rpmLayout{
	"dl.rockylinux.org": {
		root: "pub/rocky/", form: rpmGzip, example: "9/BaseOS/{arch}/os/",
		repo:   regexp.MustCompile(`^[0-9][0-9.]*/BaseOS/` + rpmArch + `/os/$`),
		extras: regexp.MustCompile(`^[0-9][0-9.]*/extras/` + rpmArch + `/os/$`),
	},
	"repo.almalinux.org": {
		root: "almalinux/", form: rpmGzip, example: "9/BaseOS/{arch}/os/",
		repo:   regexp.MustCompile(`^[0-9][0-9.]*/BaseOS/` + rpmArch + `/os/$`),
		extras: regexp.MustCompile(`^[0-9][0-9.]*/extras/` + rpmArch + `/os/$`),
	},
	"mirror.stream.centos.org": {
		root: "", form: rpmGzip, example: "9-stream/BaseOS/{arch}/os/",
		repo: regexp.MustCompile(`^[0-9]+-stream/BaseOS/` + rpmArch + `/os/$`),
	},
	"dl.fedoraproject.org": {
		root: "pub/fedora/linux/", form: rpmZstd, example: "releases/44/Everything/{arch}/os/",
		repo: regexp.MustCompile(`^(?:releases/[0-9]+|development/rawhide)/Everything/` + rpmArch + `/os/$`),
	},
	"dl.fedoraproject.org-epel": {
		root: "pub/epel/", form: rpmXZ, example: "9/Everything/{arch}/",
		repo: regexp.MustCompile(`^[0-9][0-9.]*/Everything/` + rpmArch + `/$`),
		keys: []string{"RPM-GPG-KEY-EPEL-9", "RPM-GPG-KEY-EPEL-10"},
	},
	"yum.oracle.com": {
		root: "repo/OracleLinux/", form: rpmGzip, example: "OL9/baseos/latest/{arch}/",
		repo: regexp.MustCompile(`^OL[0-9]+/baseos/latest/` + rpmArch + `/$`),
	},
	"cdn-ubi.redhat.com": {
		root: "content/public/ubi/dist/", form: rpmGzip, example: "ubi9/9/{arch}/baseos/os/",
		repo: regexp.MustCompile(`^ubi[0-9]+/[0-9][0-9.]*/` + rpmArch + `/baseos/os/$`),
	},
	"cdn.amazonlinux.com": {
		root: "", form: rpmAmazon, example: "al2023/core/guids/" + RPMAmazonGUID(RPMGen1) + "/{arch}/",
		repo: regexp.MustCompile(`^al2023/core/guids/[0-9a-f]{64}/` + rpmArch + `/$`),
	},
	"download.docker.com-rpm": {
		root: "linux/", form: rpmZstd, example: "centos/9/{arch}/stable/",
		repo: regexp.MustCompile(`^(?:centos|rhel|fedora)/[0-9][0-9.]*/` + rpmArch + `/stable/$`),
		keys: []string{"centos/gpg", "rhel/gpg", "fedora/gpg"},
	},
	"packages.microsoft.com-rpm": {
		root: "", form: rpmGzip, example: "rhel/9/prod/",
		repo: regexp.MustCompile(`^(?:rhel|centos|fedora|amazonlinux)/[0-9][0-9.]*/prod/$`),
		keys: []string{"keys/microsoft.asc"},
	},
	"download.postgresql.org": {
		root: "pub/repos/yum/", form: rpmGzip, example: "17/redhat/rhel-9-{arch}/",
		repo: regexp.MustCompile(`^[0-9]+/redhat/rhel-[0-9][0-9.]*-` + rpmArch + `/$`),
		// PGDG signs its aarch64 repositories with a key of their own
		// (checked on 2026-09-26: the RHEL key fails repo_gpgcheck there).
		keys: []string{"keys/PGDG-RPM-GPG-KEY-RHEL", "keys/PGDG-RPM-GPG-KEY-AARCH64-RHEL"},
	},
	"rpm.nodesource.com": {
		root: "", form: rpmGzip, example: "pub_22.x/nodistro/nodejs/{arch}/",
		repo: regexp.MustCompile(`^pub_[0-9]+\.x/nodistro/nodejs/` + rpmArch + `/$`),
		keys: []string{"gpgkey/ns-operations-public.key"},
	},
	"rpm.releases.hashicorp.com": {
		root: "", form: rpmGzip, example: "RHEL/9/{arch}/stable/",
		repo: regexp.MustCompile(`^(?:RHEL|fedora|AmazonLinux)/[0-9][0-9.]*/` + rpmArch + `/stable/$`),
		keys: []string{"gpg"},
	},
	// The GPU software stacks (AI spec §4).
	"developer.download.nvidia.com-rpm": {
		root: "compute/cuda/repos/", form: rpmGzip, example: "rhel9/{arch}/",
		repo:   regexp.MustCompile(`^(?:rhel[0-9]+|amzn2023|fedora[0-9]+)/` + rpmCUDAArch + `/$`),
		dirKey: cudaKey,
	},
	"nvidia.github.io-rpm": {
		root: "libnvidia-container/", form: rpmGzip, example: "stable/rpm/{arch}/",
		repo: regexp.MustCompile(`^stable/rpm/` + rpmArch + `/$`),
		keys: []string{"gpgkey"},
	},
	"repo.radeon.com-rpm": {
		root: "", form: rpmGzip, example: "rocm/el9/latest/main/",
		repo: regexp.MustCompile(`^rocm/el[0-9]+/(?:[0-9][0-9.]*|latest)/main/$`),
		keys: []string{"rocm/rocm.gpg.key"},
	},
	RPMPrivate: {
		root: "private/", form: rpmGzip, example: "el9/{arch}/",
		repo: regexp.MustCompile(`^(?:[A-Za-z0-9._-]+/)*` + rpmArch + `/$`),
		keys: []string{RPMKeyName},
	},
}

// cudaKey is the key NVIDIA signs a CUDA directory with, as its
// cuda-<distro>.repo names it (checked on 2026-09-28): rhel10's is
// CDF6BA43.pub, every other distribution's D42D0685.pub.
func cudaKey(dir string) string {
	if strings.HasPrefix(dir, "rhel10/") {
		return "CDF6BA43.pub"
	}
	return "D42D0685.pub"
}

// RPMPresets are the rpm presets the fixture stands in for, sorted, with
// RPMPrivate.
func RPMPresets() []string { return slices.Sorted(maps.Keys(rpmLayouts)) }

// RPMKeyPaths are the key files a preset's host publishes, relative to the
// preset's root (spec §4.5): each serves RPMKey.
func RPMKeyPaths(preset string) []string { return slices.Clone(rpmLayoutOf(preset).keys) }

func rpmLayoutOf(preset string) rpmLayout {
	l, ok := rpmLayouts[preset]
	if !ok {
		panic("fixture: no rpm preset " + preset)
	}
	return l
}

// UpstreamURL is what an rpm repo of the harness sets as its upstream's url
// for one family: the fixture's base, the family, the preset's slot, then
// the path the real preset URL has. The client-side path under the repo is
// then the real one: <mirror>/rocky/9/BaseOS/x86_64/os/.
func (r *RPM) UpstreamURL(family, preset string) string {
	return r.URL() + "/" + family + "/" + preset + "/" + rpmLayoutOf(preset).root
}

// RPMRepoPath is one directory of a preset's layout that lists the packages of
// an architecture, relative to the preset's root: the path below a repo that
// a client's baseurl names, such as 9/BaseOS/x86_64/os/. The Microsoft
// layout's has no architecture.
func RPMRepoPath(preset, arch string) string {
	return strings.ReplaceAll(rpmLayoutOf(preset).example, "{arch}", arch)
}

// NewRPM builds an rpm fixture without starting a listener.
func NewRPM(o RPMOptions) *RPM {
	r := &RPM{opts: o, gen: map[string]string{}, tamper: map[string]bool{}, counts: map[string]int{}}
	for _, f := range o.Families {
		r.gen[f] = RPMGen1
	}
	return r
}

// StartRPM runs an rpm fixture on a loopback listener for the duration of the
// test. Only KissMirror talks to it, so loopback is enough.
func StartRPM(t testing.TB, o RPMOptions) *RPM {
	t.Helper()
	r := NewRPM(o)
	r.srv = httptest.NewServer(r.Handler())
	t.Cleanup(r.Stop)
	return r
}

// URL is the fixture's base URL.
func (r *RPM) URL() string {
	if r.srv == nil {
		return ""
	}
	return r.srv.URL
}

// Stop closes the listener. The counts stay readable afterwards.
func (r *RPM) Stop() {
	if r.srv != nil {
		r.srv.Close()
		r.srv = nil
	}
}

// SetGeneration moves a family's repositories to another generation, every
// layout at once: a push (the rpm-push row of spec §8.2).
func (r *RPM) SetGeneration(family, gen string) error {
	if gen != RPMGen1 && gen != RPMGen2 {
		return fmt.Errorf("fixture: no rpm generation %q", gen)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.gen[family]; !ok {
		return fmt.Errorf("fixture: no rpm family %q", family)
	}
	r.gen[family] = gen
	return nil
}

// Generation is the generation a family serves now.
func (r *RPM) Generation(family string) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.gen[family]
}

// TamperPackages makes a family serve the committed tampered copy in place of
// the package file it replaces (x86_64's km-hello 1.0-1, one payload byte
// flipped, the size kept), or the good one again: a file altered upstream
// behind its primary.xml (acceptance criterion 2), which the mirror must
// refuse.
func (r *RPM) TamperPackages(family string, on bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.tamper[family] = on
}

// Snapshot is the request counter as it stands.
func (r *RPM) Snapshot() Counts {
	r.mu.Lock()
	defer r.mu.Unlock()
	return Counts(maps.Clone(r.counts))
}

// Handler is the fixture as an http.Handler.
func (r *RPM) Handler() http.Handler { return http.HandlerFunc(r.serve) }

var (
	rpmMirrorListRE = regexp.MustCompile(`^al2023/([a-z0-9-]+)/mirrors/[^/]+/((?:[a-z0-9_]+/)?[A-Za-z0-9_]+)/mirror\.list$`)
	rpmBlobRE       = regexp.MustCompile(`^al2023/blobstore/([0-9a-f]{64})/([^/]+\.rpm)$`)
)

func (r *RPM) serve(w http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodGet && req.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "the fixture serves reads only", http.StatusMethodNotAllowed)
		return
	}
	segs := strings.SplitN(strings.TrimPrefix(req.URL.Path, "/"), "/", 3)
	family := segs[0]
	r.mu.Lock()
	gen, known := r.gen[family]
	tamper := r.tamper[family]
	if known {
		if req.Method == http.MethodHead {
			r.counts[HeadKey(req.URL.Path)]++
		} else {
			r.counts[req.URL.Path]++
		}
	}
	r.mu.Unlock()
	if !known || len(segs) < 3 {
		http.NotFound(w, req)
		return
	}
	l, ok := rpmLayouts[segs[1]]
	if !ok {
		http.NotFound(w, req)
		return
	}
	rest, ok := strings.CutPrefix(segs[2], l.root)
	if !ok {
		http.NotFound(w, req)
		return
	}
	name, body := l.resolve(rest, gen, tamper)
	if body == nil {
		http.NotFound(w, req)
		return
	}
	switch {
	case strings.HasSuffix(name, ".rpm"):
		w.Header().Set("Content-Type", "application/x-rpm")
	case strings.HasSuffix(name, ".xml"):
		w.Header().Set("Content-Type", "application/xml")
	default:
		w.Header().Set("Content-Type", "application/octet-stream")
	}
	// The ETag and Last-Modified make a revalidation of a repomd.xml a 304
	// until the family moves to the other generation.
	w.Header().Set("ETag", `"`+hexSum(body)[:32]+`"`)
	http.ServeContent(w, req, "", rpmDates[gen], bytes.NewReader(body))
}

// resolve is what a path below a layout's root serves in a generation: the
// embedded file's name and bytes, or no bytes for a 404.
func (l rpmLayout) resolve(rest, gen string, tamper bool) (string, []byte) {
	read := func(name string) (string, []byte) {
		b, err := rpmFS.ReadFile(name)
		if err != nil {
			return name, nil
		}
		return name, b
	}
	if rest == "" || strings.HasSuffix(rest, "/") {
		return "", nil // a listing: no host of the matrix is asked for one
	}
	if slices.Contains(l.keys, rest) || strings.HasPrefix(path.Base(rest), "RPM-GPG-KEY-") {
		return RPMKeyName, RPMKey()
	}
	if dir, file := path.Split(rest); l.dirKey != nil && l.repo.MatchString(dir) {
		distro, _, _ := strings.Cut(dir, "/")
		switch file {
		case l.dirKey(dir):
			return RPMKeyName, RPMKey()
		case "cuda-" + distro + ".repo":
			return file, []byte("[cuda-" + distro + "-" + path.Base(dir) + "]\nname=cuda-" + distro + "-" + path.Base(dir) +
				"\nbaseurl=https://developer.download.nvidia.com/compute/cuda/repos/" + strings.TrimSuffix(dir, "/") +
				"\nenabled=1\ngpgcheck=1\ngpgkey=https://developer.download.nvidia.com/compute/cuda/repos/" + dir + l.dirKey(dir) + "\n")
		}
	}
	if l.form == rpmAmazon {
		if m := rpmMirrorListRE.FindStringSubmatch(rest); m != nil {
			line := "https://cdn.amazonlinux.com/al2023/" + m[1] + "/guids/" + RPMAmazonGUID(gen) + "/" + m[2] + "/\n"
			return "mirror.list", []byte(line)
		}
		if m := rpmBlobRE.FindStringSubmatch(rest); m != nil {
			return l.blob(m[1], m[2], gen, tamper)
		}
	}
	dir, file := path.Split(rest)
	if repo, ok := strings.CutSuffix(dir, "repodata/"); ok {
		if file == "repomd.xml.key" {
			return RPMKeyName, RPMKey()
		}
		return read("rpm/" + l.tree(repo, gen) + "/repodata/" + file)
	}
	repo, ok := strings.CutSuffix(dir, "Packages/k/")
	if !ok || l.form == rpmAmazon {
		return "", nil
	}
	if l.extras != nil && l.extras.MatchString(repo) {
		if file != RPMEPELRelease {
			return "", nil
		}
		return read("rpm/packages/" + file)
	}
	m := l.repo.FindStringSubmatch(repo)
	if m == nil {
		return "", nil
	}
	arches := RPMArches
	if len(m) > 1 {
		arches = []string{rpmArchOf(m[1])}
	}
	for _, arch := range arches {
		if slices.Contains(RPMFiles(gen, arch), file) {
			return read(rpmPackageFile(file, tamper))
		}
	}
	return "", nil
}

// tree is the committed tree a repository directory of the layout reads in a
// generation: its form's for the directories that list the packages, the
// extras for those that list epel-release, whatever the generation, the
// empty repository of its compression for any other.
func (l rpmLayout) tree(repo, gen string) string {
	m := l.repo.FindStringSubmatch(repo)
	switch {
	case m == nil && l.extras != nil && l.extras.MatchString(repo):
		return "extras/" + rpmGzip
	case m == nil && l.form == rpmAmazon:
		return "empty/" + rpmGzip
	case m == nil:
		return "empty/" + l.form
	case len(m) == 1:
		return gen + "/" + l.form + "-multi"
	}
	return gen + "/" + l.form + "-" + rpmArchOf(m[1])
}

// blob is Amazon Linux's blobstore: a package file of the generation, of
// either architecture, whose good copy's sha256 names the directory.
func (l rpmLayout) blob(sum, file, gen string, tamper bool) (string, []byte) {
	for _, arch := range RPMArches {
		if !slices.Contains(RPMFiles(gen, arch)[:2], file) {
			continue
		}
		good, err := rpmFS.ReadFile(rpmPackageFile(file, false))
		if err != nil || hexSum(good) != sum {
			return "", nil
		}
		name := rpmPackageFile(file, tamper)
		b, err := rpmFS.ReadFile(name)
		if err != nil {
			return "", nil
		}
		return name, b
	}
	return "", nil
}

// rpmPackageFile is the embedded file of a package: the committed copy, or
// the tampered one where there is one and the family is tampered.
func rpmPackageFile(file string, tamper bool) string {
	if tamper {
		if _, err := rpmFS.Open("rpm/tampered/" + file); err == nil {
			return "rpm/tampered/" + file
		}
	}
	return "rpm/packages/" + file
}

// The classes of rpm spec §4.1, as the fixture counts them. A listing (a
// path ending in /) is "other" here: the fixture has none.
const (
	RPMClassAnchor  = "anchor"  // repodata/repomd.xml and its signature files
	RPMClassIndex   = "index"   // any other file under repodata/
	RPMClassPackage = "package" // *.rpm
	RPMClassOther   = "other"   // keys, mirror.list and the rest
)

// RPMClass sorts a path (a request path, a key or a path under a root) into
// the class of rpm spec §4.1 it belongs to.
func RPMClass(p string) string {
	dir, base := path.Split(p)
	switch {
	case base == "":
		return RPMClassOther
	case strings.HasSuffix(dir, "/repodata/") || dir == "repodata/":
		if base == "repomd.xml" || base == "repomd.xml.asc" || base == "repomd.xml.key" {
			return RPMClassAnchor
		}
		return RPMClassIndex
	case strings.HasSuffix(base, ".rpm"):
		return RPMClassPackage
	}
	return RPMClassOther
}

// rpmFamily is whether a counted path (GETs only: a HEAD's key does not
// start with /) is one of a family's of a class. A package counts when it is
// one a row installs, km-hello or km-data: the stand-in epel-release, which
// the EPEL row installs from the extras beside them, is left out, so that
// the row's counts are those of EPEL's own packages.
func rpmFamily(family, class string) func(string) bool {
	prefix := "/" + family + "/"
	return func(p string) bool {
		if !strings.HasPrefix(p, prefix) || RPMClass(p) != class {
			return false
		}
		return class != RPMClassPackage || strings.HasPrefix(path.Base(p), "km-")
	}
}

// RPMPackages is how many package files a family was asked for.
func (c Counts) RPMPackages(family string) int {
	return c.Matching(rpmFamily(family, RPMClassPackage))
}

// RPMAnchors is how many anchor-class requests (repomd.xml and its signature
// files) a family answered, revalidations included.
func (c Counts) RPMAnchors(family string) int { return c.Matching(rpmFamily(family, RPMClassAnchor)) }

// rpmAnchor counts one file of the anchor class of a family.
func (c Counts) rpmAnchor(family, base string) int {
	keep := rpmFamily(family, RPMClassAnchor)
	return c.Matching(func(p string) bool { return keep(p) && path.Base(p) == base })
}

// RPMRepomds is how many repomd.xml requests a family answered,
// revalidations included.
func (c Counts) RPMRepomds(family string) int { return c.rpmAnchor(family, "repomd.xml") }

// RPMSignatures is how many repomd.xml.asc requests a family answered: a
// client with repo_gpgcheck=1 asks for one beside each repomd.xml.
func (c Counts) RPMSignatures(family string) int { return c.rpmAnchor(family, "repomd.xml.asc") }

// RPMOthers is how many files of the other class (keys, mirror.list) a
// family was asked for.
func (c Counts) RPMOthers(family string) int { return c.Matching(rpmFamily(family, RPMClassOther)) }

// RPMIndexes is how many index files (primary, filelists, other) a family
// was asked for.
func (c Counts) RPMIndexes(family string) int { return c.Matching(rpmFamily(family, RPMClassIndex)) }

// rpmRepeated is the paths of a family's class asked for more than max
// times, with their counts: what a repeat check names.
func (c Counts) rpmRepeated(family, class string, max int) []string {
	keep := rpmFamily(family, class)
	var out []string
	for p, n := range c {
		if keep(p) && n > max {
			out = append(out, fmt.Sprintf("%s %d times", p, n))
		}
	}
	slices.Sort(out)
	return out
}

// rpmRepeats is the most times one path of a family's class was asked for.
func (c Counts) rpmRepeats(family, class string) int {
	keep, most := rpmFamily(family, class), 0
	for p, n := range c {
		if keep(p) && n > most {
			most = n
		}
	}
	return most
}

// RPMPackageRepeats is the most times one package file of a family was
// asked for: 1 is "every package file fetched from the upstream once".
func (c Counts) RPMPackageRepeats(family string) int { return c.rpmRepeats(family, RPMClassPackage) }

// RPMIndexRepeats is the most times one index file of a family was asked
// for: 1 is "every index file fetched once", the immutable objects of spec
// §4.3.
func (c Counts) RPMIndexRepeats(family string) int { return c.rpmRepeats(family, RPMClassIndex) }

// RPMExpect is what an rpm row's `fixture:` block may assert, counted over
// the row's own family. The matrix inlines it into its Fixture block, so the
// keys sit beside the pypi, apt and apk ones.
type RPMExpect struct {
	// PackagesFirstMin is the least number of package files the first run
	// made the fixture serve: a cold install really went upstream.
	PackagesFirstMin int `yaml:"rpm_packages_min"`
	// PackagesLast is how many the last run may make it serve. Zero is the
	// second container's install of acceptance criterion 1.
	PackagesLast *int `yaml:"rpm_packages_last"`
	// PackageRepeatsMax is the most times any one package file may have been
	// fetched over the whole row: 1 is "fetched once, served from disk after".
	PackageRepeatsMax *int `yaml:"rpm_package_repeats_max"`
	// RepomdMin is the least number of repomd.xml requests the row made the
	// fixture answer: dnf makecache went through the mirror.
	RepomdMin int `yaml:"rpm_repomd_min"`
	// RepomdLast is how many the last run may make it answer. Zero is a
	// repomd.xml served from the cache within its ttl.
	RepomdLast *int `yaml:"rpm_repomd_last"`
	// IndexRepeatsMax is the most times any one index file may have been
	// fetched over the whole row: 1 is the immutable index file of spec §4.3.
	IndexRepeatsMax *int `yaml:"rpm_index_repeats_max"`
	// SignaturesMin is the least number of repomd.xml.asc requests the row
	// made the fixture answer: repo_gpgcheck=1 went through the mirror.
	SignaturesMin int `yaml:"rpm_signatures_min"`
	// OthersMin is the least number of other-class files (a key, Amazon
	// Linux's mirror.list) the row made the fixture serve: the file a guide
	// or dnf fetches through the mirror (spec §4.5).
	OthersMin int `yaml:"rpm_others_min"`
}

// Check returns what does not hold, one line each, empty when all does.
func (e RPMExpect) Check(family string, first, last, total Counts) []string {
	var out []string
	if n := first.RPMPackages(family); n < e.PackagesFirstMin {
		out = append(out, fmt.Sprintf("the first run made the fixture serve %d package files, want at least %d (%v)",
			n, e.PackagesFirstMin, first.Paths()))
	}
	if e.PackagesLast != nil {
		if n := last.RPMPackages(family); n != *e.PackagesLast {
			out = append(out, fmt.Sprintf("the last run made the fixture serve %d package files, want %d (%v)",
				n, *e.PackagesLast, last.Paths()))
		}
	}
	if e.PackageRepeatsMax != nil {
		if n := total.RPMPackageRepeats(family); n > *e.PackageRepeatsMax {
			out = append(out, fmt.Sprintf("a package file was fetched %d times, want at most %d (%v)",
				n, *e.PackageRepeatsMax, total.rpmRepeated(family, RPMClassPackage, *e.PackageRepeatsMax)))
		}
	}
	if n := total.RPMRepomds(family); n < e.RepomdMin {
		out = append(out, fmt.Sprintf("the fixture answered %d repomd.xml requests, want at least %d (%v)",
			n, e.RepomdMin, total.Paths()))
	}
	if e.RepomdLast != nil {
		if n := last.RPMRepomds(family); n != *e.RepomdLast {
			out = append(out, fmt.Sprintf("the last run made the fixture answer %d repomd.xml requests, want %d (%v)",
				n, *e.RepomdLast, last.Paths()))
		}
	}
	if e.IndexRepeatsMax != nil {
		if n := total.RPMIndexRepeats(family); n > *e.IndexRepeatsMax {
			out = append(out, fmt.Sprintf("an index file was fetched %d times, want at most %d (%v)",
				n, *e.IndexRepeatsMax, total.rpmRepeated(family, RPMClassIndex, *e.IndexRepeatsMax)))
		}
	}
	if n := total.RPMSignatures(family); n < e.SignaturesMin {
		out = append(out, fmt.Sprintf("the fixture answered %d repomd.xml.asc requests, want at least %d (%v)",
			n, e.SignaturesMin, total.Paths()))
	}
	if n := total.RPMOthers(family); n < e.OthersMin {
		out = append(out, fmt.Sprintf("the fixture served %d keys and other files, want at least %d (%v)",
			n, e.OthersMin, total.Paths()))
	}
	return out
}
