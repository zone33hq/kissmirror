package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// The pypi scenario's projects (bench packages spec §3): generated PEP 691
// project pages shaped by a profile of real ones. The profile records, for
// about ten projects of pypi.org, the number of files and versions on the
// page, the size of the JSON page, and the latest release's wheel for one
// platform with the size of the wheel and of its PEP 658 .metadata; the
// generator writes pages of exactly those sizes, with the entries pypi.org
// writes, and one real wheel and .metadata per project. The mirror's work on
// a page hit — a render-cache lookup, and beyond the cache a re-read, a
// parse of every file entry and a re-render — grows with the page and its
// files, which is what the shapes are for.

// pypiFormat is the pypi package format of the bench.
type pypiFormat struct{}

// pypiRenderedPages is the pypi render cache (internal/format/pypi/lru.go:
// renderedPages): 256 rendered pages and no byte bound. Repeated here rather
// than imported, as cacheHeader is. The bench asks for JSON only, so a
// project is one entry.
const pypiRenderedPages = 256

// pypiUpstreamName is the name of the bench repo's one upstream, which the
// mirror writes into every file link of a page it serves
// (../../files/<upstream>/<project>/<file>).
const pypiUpstreamName = "seed"

func (pypiFormat) name() string           { return "pypi" }
func (pypiFormat) defaultProfile() string { return "profiles/pypi.json" }

// lockfile is false: an install from a lockfile asks for the wheel only,
// the mirror then fetches the page itself but never the .metadata, which
// cold's one-GET-per-path rule would read as a path already cached.
func (pypiFormat) lockfile() bool { return false }
func (pypiFormat) renderCache() renderCache {
	return renderCache{Documents: pypiRenderedPages, What: "projects"}
}

// pypiProfile is the shape of a set of real pypi projects.
type pypiProfile struct {
	V        int                  `json:"v"`
	Projects []pypiProfileProject `json:"projects"`
}

type pypiProfileProject struct {
	Name   string `json:"name"`
	Source string `json:"source"`
	// Files and Versions are what the page lists; Page is its size, as
	// served to Accept: application/vnd.pypi.simple.v1+json.
	Files    int   `json:"files"`
	Versions int   `json:"versions"`
	Page     int64 `json:"page"`
	// WheelTag is the chosen wheel's python, abi and platform tags
	// (py3-none-any, cp312-cp312-manylinux_2_28_x86_64); Wheel and Metadata
	// are the sizes of the wheel and of its .metadata.
	WheelTag string `json:"wheel_tag"`
	Wheel    int64  `json:"wheel"`
	Metadata int64  `json:"metadata"`
}

func (p *pypiProfile) packages() int { return len(p.Projects) }

// footprint: the page twice (the upstream's and the mirror's rendering) and
// the .metadata of every copy, and each wheel once (the copies of a set
// share their wheels' content, hard-linked).
func (p *pypiProfile) footprint(copies int) int64 {
	var docs, files int64
	for _, x := range p.Projects {
		docs += 2*x.Page + x.Metadata
		files += x.Wheel
	}
	return int64(copies)*docs + files
}

// rendered is the pages, one per project: what an install puts through the
// render cache. The bytes are the pages as the upstream serves them; the
// mirror's rendering of one differs by its links only.
func (p *pypiProfile) rendered() (int, int64) {
	var n int64
	for _, x := range p.Projects {
		n += x.Page
	}
	return len(p.Projects), n
}

var (
	// pypiName is a normalised project name (PEP 503): what the profile
	// holds, so that a bench name is its own canonical URL and the mirror
	// never answers it with a redirect.
	pypiName = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)
	// pypiTag is a wheel's compressed tag set: python, abi and platform,
	// none of which holds a dash.
	pypiTag = regexp.MustCompile(`^[a-z0-9_.]+-[a-z0-9_.]+-[a-z0-9_.]+$`)
)

func (pypiFormat) readProfile(path string) (pkgProfile, error) {
	b, _, err := readProfileBytes(path, "pypi")
	if err != nil {
		return nil, err
	}
	var p pypiProfile
	if err := json.Unmarshal(b, &p); err != nil {
		return nil, fmt.Errorf("loadgen: profile %s: %w", path, err)
	}
	if len(p.Projects) == 0 {
		return nil, fmt.Errorf("loadgen: profile %s names no project", path)
	}
	seen := map[string]bool{}
	for _, x := range p.Projects {
		switch {
		case !pypiName.MatchString(x.Name):
			return nil, fmt.Errorf("loadgen: profile %s: %q is not a normalised pypi project name", path, x.Name)
		case seen[x.Name]:
			return nil, fmt.Errorf("loadgen: profile %s: %q appears twice", path, x.Name)
		case !pypiTag.MatchString(x.WheelTag):
			return nil, fmt.Errorf("loadgen: profile %s: %q: wheel_tag %q is not python-abi-platform", path, x.Name, x.WheelTag)
		case x.Versions < 1 || x.Files < x.Versions || x.Page <= 0 || x.Wheel <= 0 || x.Metadata <= 0:
			return nil, fmt.Errorf("loadgen: profile %s: %q needs versions, at least as many files, and the sizes of the page, the wheel and its metadata", path, x.Name)
		}
		seen[x.Name] = true
	}
	return &p, nil
}

// pypiBenchName is the name of copy n of a profile's project in a set
// (spec §3.2): bench<c>-<name>, cold<R>-bench<c>-<name>, which is already
// normalised.
func pypiBenchName(set string, n int, name string) string { return benchStem(set, n) + "-" + name }

// pypiDist is a project's name as a distribution file spells it: the
// dashes of the normalised name become underscores (binary distribution
// format, escaping of the name).
func pypiDist(project string) string { return strings.ReplaceAll(project, "-", "_") }

// The indexes of a pypi package's metadata objects in the manifest.
const (
	// pypiServed is the page as the mirror serves it to a JSON client: the
	// upstream's page with every file's url turned into the mirror's
	// relative link. It is what an install checks, byte for byte, and what
	// the render cache holds; its Upstream is the page's path upstream.
	pypiServed = iota
	// pypiCoreMetadata is the chosen wheel's .metadata, served as it is.
	pypiCoreMetadata
	// pypiUpstreamPage is the page as the upstream serves it. No client of
	// the mirror asks for it, and the upstream path is counted once, under
	// pypiServed.
	pypiUpstreamPage
)

// pypiUploadTime is every upload time of a generated page.
const pypiUploadTime = "2026-09-25T00:00:00.000000Z"

func (pypiFormat) generate(g *pkgGen, pp pkgProfile, set string, copies int) ([]pkgPackage, []pkgObject, error) {
	p := pp.(*pypiProfile)
	var out []pkgPackage
	for c := 1; c <= copies; c++ {
		for _, x := range p.Projects {
			pk, err := pypiPackage(g, x, set, c)
			if err != nil {
				return nil, nil, err
			}
			out = append(out, pk)
		}
	}
	return out, nil, nil
}

// pypiPackage writes one project: the chosen wheel's .metadata and the
// wheel, then the page as the upstream serves it, which quotes both hashes,
// and the page as the mirror will serve it.
func pypiPackage(g *pkgGen, x pypiProfileProject, set string, n int) (pkgPackage, error) {
	project := pypiBenchName(set, n, x.Name)
	versions := make([]string, x.Versions)
	for i := range versions {
		versions[i] = npmVersion(i)
	}
	latest := versions[len(versions)-1]
	wheelName := pypiDist(project) + "-" + latest + "-" + x.WheelTag + ".whl"
	dir := "pypi/" + project + "/"

	meta, err := g.document(dir+wheelName+metadataExt, pypiMetadataDoc(project, latest, x.Metadata))
	if err != nil {
		return pkgPackage{}, err
	}
	// The content's key leaves the copy out: the copies share it (pkgGen.random).
	wheel, err := g.random(dir+wheelName, "pypi/"+set+"/"+x.Name+"/wheel", x.Wheel)
	if err != nil {
		return pkgPackage{}, err
	}
	wheelSum := strings.TrimPrefix(wheel.Digest, "sha256:")
	wheel.Path, wheel.Upstream = pypiFilePath(project, wheelName), pypiPackagesPath(wheelSum, wheelName)
	meta.Path, meta.Upstream = wheel.Path+metadataExt, wheel.Upstream+metadataExt

	entries := pypiEntries(project, versions, x, wheelName, wheelSum, x.Wheel, strings.TrimPrefix(meta.Digest, "sha256:"))
	pg := pypiPage{project: project, versions: versions, entries: entries}
	pg.pad(x.Page)
	up, err := g.document(dir+"page.json", pg.render(false))
	if err != nil {
		return pkgPackage{}, err
	}
	up.Path = "simple/" + project + "/"
	served, err := g.document(dir+"served.json", pg.render(true))
	if err != nil {
		return pkgPackage{}, err
	}
	served.Path, served.Upstream, served.Rendered = up.Path, "/simple/"+project+"/", true
	return pkgPackage{Set: set, Name: project, Profile: x.Name, Copy: n,
		Metadata: []pkgObject{served, meta, up}, Files: []pkgObject{wheel}}, nil
}

// metadataExt is what PEP 658 adds to a file's URL for its core metadata.
const metadataExt = ".metadata"

// pypiFilePath is where the mirror serves a file of the bench repo's
// upstream, relative to the repo (internal/format/pypi: files/<upstream>/
// <project>/<file>).
func pypiFilePath(project, file string) string {
	return "files/" + pypiUpstreamName + "/" + project + "/" + file
}

// pypiPackagesPath is where the upstream keeps a file, laid out as
// files.pythonhosted.org lays out its own: two levels of the file's hash,
// then the rest of it, then the name.
func pypiPackagesPath(sum, file string) string {
	return "/packages/" + sum[:2] + "/" + sum[2:4] + "/" + sum[4:] + "/" + file
}

// pypiUpstreamURL is an entry's url on the upstream's page: relative to the
// page, /simple/<project>/, as PEP 691 allows, so that the page is served
// from disk as it is and still names the host the mirror asked.
func pypiUpstreamURL(e *pypiEntry) string { return "../.." + pypiPackagesPath(e.sha256, e.filename) }

// pypiServedLink is an entry's url as the mirror renders it
// (internal/format/pypi/render.go, fileLink): relative to the page, under
// the repo's files/<upstream>/<project>/, with the sha256 as a fragment.
func pypiServedLink(project string, e *pypiEntry) string {
	return "../../" + pypiFilePath(project, e.filename) + "#sha256=" + e.sha256
}

// pypiEntry is one file of a page.
type pypiEntry struct {
	filename string
	sha256   string // hex
	size     int64
	metadata string // the .metadata's sha256 in hex; empty for "false"
	pad      int    // bytes the entry's provenance adds to the page
	// old is a file of the oldest third of the releases, which, as on
	// pypi.org, declares no requires-python.
	old bool
}

// The tags generated wheels of a binary project take, cycled python by
// platform: what a project with compiled code uploads for each release.
var (
	pypiPythons   = []string{"cp39", "cp310", "cp311", "cp312", "cp313", "cp314"}
	pypiPlatforms = []string{
		"manylinux_2_17_x86_64.manylinux2014_x86_64", "manylinux_2_17_aarch64.manylinux2014_aarch64",
		"musllinux_1_2_x86_64", "musllinux_1_2_aarch64", "macosx_10_13_x86_64", "macosx_11_0_arm64",
		"win_amd64", "win_arm64", "win32",
	}
)

// pypiEntries lists a project's files, oldest version first: the recorded
// number of files spread over the recorded versions, the newer versions
// holding more, as they do on pypi.org. Each version has an sdist and
// wheels; the latest version's first file is the chosen wheel, the one file
// the bench downloads. A pure-Python project (a wheel tag ending in
// none-any) has one wheel per release and build-numbered ones beyond it; a
// binary project has one per python and platform. The oldest third of the
// releases declare no requires-python, as old uploads do. The other files are
// listed with hashes of their names and never exist.
func pypiEntries(project string, versions []string, x pypiProfileProject, wheelName, wheelSum string, wheelSize int64, metaSum string) []pypiEntry {
	dist := pypiDist(project)
	pure := strings.HasSuffix(x.WheelTag, "-none-any")
	counts := spread(int64(x.Files), len(versions))
	var out []pypiEntry
	listed := func(name string, wheel bool) pypiEntry {
		sum := sha256.Sum256([]byte(project + "/" + name))
		e := pypiEntry{filename: name, sha256: hex.EncodeToString(sum[:]), size: wheelSize}
		if wheel {
			m := sha256.Sum256([]byte(project + "/" + name + metadataExt))
			e.metadata = hex.EncodeToString(m[:])
		}
		return e
	}
	for i, v := range versions {
		k := counts[len(versions)-1-i] // the first counts are the larger: the newest versions get them
		var names []pypiEntry
		if i == len(versions)-1 {
			names = append(names, pypiEntry{filename: wheelName, sha256: wheelSum, size: wheelSize, metadata: metaSum})
		}
		if len(names) < k {
			names = append(names, listed(dist+"-"+v+".tar.gz", false))
		}
		for w := 0; len(names) < k; w++ {
			var name string
			if pure {
				name = dist + "-" + v + "-" + x.WheelTag + ".whl"
				if w > 0 {
					name = dist + "-" + v + "-" + strconv.Itoa(w) + "-" + x.WheelTag + ".whl"
				}
			} else {
				tag := pypiPythons[w/len(pypiPlatforms)%len(pypiPythons)] + "-" + pypiPythons[w/len(pypiPlatforms)%len(pypiPythons)] +
					"-" + pypiPlatforms[w%len(pypiPlatforms)]
				name = dist + "-" + v + "-" + tag + ".whl"
				if b := w / (len(pypiPlatforms) * len(pypiPythons)); b > 0 {
					name = dist + "-" + v + "-" + strconv.Itoa(b) + "-" + tag + ".whl"
				}
			}
			if name == wheelName {
				continue // the chosen wheel, listed already
			}
			names = append(names, listed(name, true))
		}
		for j := range names {
			names[j].old = i < len(versions)/3
		}
		out = append(out, names...)
	}
	return out
}

// pypiPage is what a project's two pages are written from.
type pypiPage struct {
	project  string
	versions []string
	entries  []pypiEntry
}

// pad brings the upstream's page to size bytes, spreading what is missing
// over the entries' provenance (PEP 740), which the mirror passes through
// as it is: a size smaller than the page with nothing added gives that
// page.
func (p *pypiPage) pad(size int64) {
	for i := range p.entries {
		p.entries[i].pad = 0
	}
	for i, extra := range spread(size-int64(len(p.render(false))), len(p.entries)) {
		p.entries[i].pad = extra
	}
}

// pypiLorem is what provenance values are cut from: ASCII that JSON and
// the mirror's HTML-escaping encoder write as it is.
const pypiLorem = "https://kissmirror-bench.invalid/provenance/generated-to-the-size-of-a-real-page/"

// render writes the page as pypi.org does — compact JSON, every object's
// keys sorted — as the upstream serves it, or, with mirror, as the mirror
// will serve it. The mirror decodes the page and each file entry and
// encodes them again with Go's encoder, which sorts keys, compacts, and
// escapes <, > and & in strings: a page written this way comes back from it
// unchanged but for the links and the > of every requires-python, which
// becomes \u003e.
func (p *pypiPage) render(mirror bool) []byte {
	url, python := pypiUpstreamURL, `">=3.9"`
	if mirror {
		url = func(e *pypiEntry) string { return pypiServedLink(p.project, e) }
		python = `"\u003e=3.9"`
	}
	var b bytes.Buffer
	b.WriteString(`{"files":[`)
	for i := range p.entries {
		e := &p.entries[i]
		if i > 0 {
			b.WriteByte(',')
		}
		meta := "false"
		if e.metadata != "" {
			meta = `{"sha256":"` + e.metadata + `"}`
		}
		// A provenance of null is four bytes; a string of n+2 characters
		// is n more.
		provenance := "null"
		if e.pad > 0 {
			var s strings.Builder
			for n := e.pad + 2; n > 0; n -= min(n, len(pypiLorem)) {
				s.WriteString(pypiLorem[:min(n, len(pypiLorem))])
			}
			provenance = `"` + s.String() + `"`
		}
		requires := python
		if e.old {
			requires = "null"
		}
		b.WriteString(`{"core-metadata":` + meta + `,"data-dist-info-metadata":` + meta +
			`,"filename":"` + e.filename + `","hashes":{"sha256":"` + e.sha256 + `"},"provenance":` + provenance +
			`,"requires-python":` + requires + `,"size":` + strconv.FormatInt(e.size, 10) +
			`,"upload-time":"` + pypiUploadTime + `","url":"` + url(e) + `","yanked":false}`)
	}
	b.WriteString(`],"meta":{"_last-serial":1,"api-version":"1.1"},"name":"` + p.project +
		`","project-status":{"status":"active"},"versions":[`)
	for i, v := range p.versions {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(`"` + v + `"`)
	}
	b.WriteString(`]}`)
	return b.Bytes()
}

// pypiMetadataDoc is a wheel's core metadata (the METADATA file of its
// .dist-info) of size bytes: the fields an installer reads, then a
// description to the size. A size smaller than the fields gives the fields.
func pypiMetadataDoc(project, version string, size int64) []byte {
	var b bytes.Buffer
	b.WriteString("Metadata-Version: 2.4\nName: " + project + "\nVersion: " + version +
		"\nSummary: A project of the KissMirror bench\nRequires-Python: >=3.9\n" +
		"Description-Content-Type: text/plain\n\n")
	for b.Len() < int(size) {
		b.WriteString(npmLorem[:min(len(npmLorem), int(size)-b.Len())])
	}
	return b.Bytes()
}
