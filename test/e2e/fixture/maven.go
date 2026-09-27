package fixture

import (
	"bytes"
	"crypto/md5"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/sha512"
	"crypto/subtle"
	"embed"
	"encoding/hex"
	"fmt"
	"hash"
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

// Maven is the fixture of the maven rows (maven spec §8.1): the repository
// tree committed under maven/, which gen.sh regenerates with `mvn
// deploy:deploy-file`, served in the layouts of the three maven presets
// (spec §5.1) and of a company repository. It never reaches the network, and
// it counts every request so that a row can assert what a client made
// KissMirror ask for.
//
// A request path is /<root><path>, <path> being the Maven 2 layout below the
// root, exactly as the real host has it:
//
//	maven2/              Maven Central: repo1.maven.org/maven2/. Every
//	                     artifact but Google's and the company's; .sha1 and
//	                     .md5 beside each file, never a .sha256 (as Central),
//	                     and the .meta/prefixes.txt Maven 4 reads, which
//	                     lists no com/ prefix (MavenCentralPrefixes)
//	dl/android/maven2/   Google: dl.google.com/dl/android/maven2/. The
//	                     androidx/ artifacts only, with every checksum file
//	                     the tree has, .sha256 among them
//	m2/                  the Gradle Plugin Portal: plugins.gradle.org/m2/.
//	                     Its own artifacts (the plugin marker and the plugin)
//	                     answer their metadata, markers, .sha1 and .md5
//	                     directly; their other files answer 303 to
//	                     plugins-artifacts/, and their .sha256 and every
//	                     other path answer 303 to maven2/, as the Portal
//	                     answers to plugins-artifacts.gradle.org and
//	                     repo.maven.apache.org (checked on 2026-09-26)
//	plugins-artifacts/   the Portal's file host: <group>/<artifact>/
//	                     <version>/<sha256>/<file>, the group dotted, the
//	                     file named by the sha256 of its content
//	repository/company/  a company repository (spec §5.3): the com/acme/
//	                     artifacts only, a release and a timestamped
//	                     snapshot, behind Basic authentication when
//	                     MavenOptions sets a user
//
// The rows share the catalogue's repos (maven-central, google,
// gradle-plugins), since the guides route Maven's and Gradle's repository ids
// to them by name. A row's family is therefore not a prefix of the URL but a
// segment of the group its artifacts are under: the tree's groups end in the
// placeholder segment KMFAMILY (org.kissmirror.e2e.KMFAMILY,
// androidx.kissmirror.KMFAMILY, com.acme.KMFAMILY), which the fixture
// serves as every family of MavenOptions.Families, replacing the placeholder
// in the text of POMs, metadata and Gradle module files as well. Two rows
// running at the same time through the same repo thus fetch paths of their
// own, and each family has its own generation and its own tampered jar. The
// checksum files of a file are served where the tree has them, computed
// over the bytes the fixture serves for it (the good ones when the family
// is tampered); the placeholder itself is never served.
//
// Counts are keyed by request path for a GET, whatever its answer, and by
// HeadKey(path) for a HEAD, as the apt and apk fixtures' are.
type Maven struct {
	Headers // what it was sent: the matrix greps it for client tokens

	opts MavenOptions

	mu     sync.Mutex
	gen    map[string]string // family -> MavenGen1 or MavenGen2
	tamper map[string]bool   // family -> the tampered jar served
	counts map[string]int

	srv *httptest.Server
}

// MavenOptions configures a maven fixture.
type MavenOptions struct {
	// Families are the values the KMFAMILY segment of a group takes, each a
	// run of lowercase letters and digits with single dashes between (a row
	// id). Every family starts at MavenGen1.
	Families []string
	// Username and Password, when set, are the Basic credentials the
	// company layout demands on every request.
	Username, Password string
}

// The repository's generations and artifacts as gen.sh writes them.
const (
	// MavenGen1 is the repository before a push: km-hello 1.0.
	MavenGen1 = "g1"
	// MavenGen2 is the repository after a push: km-hello 1.1 added, and
	// km-hello's maven-metadata.xml listing it as the release; 1.0 stays,
	// as it does on a real Maven repository.
	MavenGen2 = "g2"

	// MavenFamilyPlaceholder is the group segment the tree names every
	// family's artifacts under.
	MavenFamilyPlaceholder = "KMFAMILY"

	// MavenCompany is the pseudo-preset of a company repository, which has
	// no preset: its URL is the fixture's repository/company/ root.
	MavenCompany = "company"

	// MavenPluginID is the Gradle plugin a row applies through the
	// gradle-plugins repo, at MavenPluginVersion; its task kmHello prints
	// MavenPluginOutput and the project's name.
	MavenPluginID      = "org.kissmirror.hello"
	MavenPluginVersion = "1.0"
	MavenPluginOutput  = "KM-GRADLE-PLUGIN-OK"

	// MavenSettingsPluginID is the settings plugin `gradle init` applies
	// in settings.gradle.kts, at MavenSettingsPluginVersion (Gradle 9's):
	// the fixture publishes a stand-in under that id, a settings plugin
	// that prints MavenSettingsPluginOutput and the root project's name
	// as it stands when the plugin is applied (the directory's).
	MavenSettingsPluginID      = "org.gradle.toolchains.foojay-resolver-convention"
	MavenSettingsPluginVersion = "1.0.0"
	MavenSettingsPluginOutput  = "KM-SETTINGS-PLUGIN-OK"

	// MavenCheckPluginID is the plugin the gradle guide's check applies, at
	// MavenCheckPluginVersion: the fixture publishes the same plugin class
	// under that id, behind its marker, so that the check runs offline.
	MavenCheckPluginID      = "com.github.ben-manes.versions"
	MavenCheckPluginVersion = "0.51.0"

	// MavenRunPlugin is the matrix's own Maven plugin: its goal run, bound
	// to package by a row's POM, compiles the project with the JDK and runs
	// its main class, writing what it printed to target/km-run.txt.
	MavenRunPlugin = "org.kissmirror.plugins:km-maven-plugin:1.0"
)

// MavenGroup, MavenGoogleGroup and MavenCompanyGroup are the groups of a
// family's artifacts: km-hello, km-data and km-nosum in the first, km-core
// (Google's layout) in the second, km-private and the snapshot km-snap
// (the company's) in the third. Each jar holds km/<name>.txt, the artifact's
// name without its km- prefix, whose one line MavenOutput spells.
func MavenGroup(family string) string        { return "org.kissmirror.e2e." + family }
func MavenGoogleGroup(family string) string  { return "androidx.kissmirror." + family }
func MavenCompanyGroup(family string) string { return "com.acme." + family }

// MavenOutput is the line a jar's resource holds: "KM-MAVEN-OK km-hello 1.1"
// for km-hello 1.1, KM-GOOGLE-OK for km-core, KM-ACME-OK for km-private,
// KM-SNAPSHOT-OK for km-snap.
func MavenOutput(artifact, version string) string {
	switch artifact {
	case "km-core":
		return "KM-GOOGLE-OK " + artifact + " " + version
	case "km-private":
		return "KM-ACME-OK " + artifact + " " + version
	case "km-snap":
		return "KM-SNAPSHOT-OK " + artifact + " " + version
	}
	return "KM-MAVEN-OK " + artifact + " " + version
}

// mavenDates are the generations' Last-Modified: g2 is a day after g1.
var mavenDates = map[string]time.Time{
	MavenGen1: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
	MavenGen2: time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC),
}

//go:embed maven/g1 maven/g2 maven/tampered
var mavenFS embed.FS

// The layouts' roots below the fixture's URL.
const (
	mavenCentralRoot = "maven2/"
	mavenGoogleRoot  = "dl/android/maven2/"
	mavenPortalRoot  = "m2/"
	mavenStorageRoot = "plugins-artifacts/"
	mavenCompanyRoot = "repository/company/"
)

// MavenCentralPrefixes is the .meta/prefixes.txt the Central layout
// serves: Maven 4 asks a repository for nothing outside the prefixes it
// lists, and Central's own lists no com/acme. A mirror that passed it on
// for a repo whose pinned company upstream serves com/acme would hide the
// company's artifacts from Maven 4 (maven spec §4.2).
const MavenCentralPrefixes = "## repository-prefixes/2.0\n#\n# KissMirror's offline client matrix: Central's layout.\n/org\n"

// mavenPrefixesPath is where Maven 4 looks for a repository's prefixes.
const mavenPrefixesPath = ".meta/prefixes.txt"

// mavenPresetRoots is where each maven preset's URL points: what the real
// host's URL has after the host.
var mavenPresetRoots = map[string]string{
	"repo1.maven.org":     mavenCentralRoot,
	"dl.google.com-maven": mavenGoogleRoot,
	"plugins.gradle.org":  mavenPortalRoot,
	MavenCompany:          mavenCompanyRoot,
}

// MavenPresets are the maven presets the fixture stands in for, sorted, with
// MavenCompany.
func MavenPresets() []string { return slices.Sorted(maps.Keys(mavenPresetRoots)) }

// mavenFamilyRE is what a family may be: a group segment and a row id.
var mavenFamilyRE = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)

// NewMaven builds a maven fixture without starting a listener. It panics on
// a family that cannot be a group segment, which is a mistake of the
// caller's.
func NewMaven(o MavenOptions) *Maven {
	m := &Maven{opts: o, gen: map[string]string{}, tamper: map[string]bool{}, counts: map[string]int{}}
	for _, f := range o.Families {
		if !mavenFamilyRE.MatchString(f) {
			panic(fmt.Sprintf("fixture: maven family %q is not lowercase letters and digits with dashes", f))
		}
		m.gen[f] = MavenGen1
	}
	return m
}

// StartMaven runs a maven fixture on a loopback listener for the duration of
// the test. Only KissMirror talks to it, so loopback is enough.
func StartMaven(t testing.TB, o MavenOptions) *Maven {
	t.Helper()
	m := NewMaven(o)
	m.srv = httptest.NewServer(m.wrap(m.Handler()))
	t.Cleanup(m.Stop)
	return m
}

// URL is the fixture's base URL.
func (m *Maven) URL() string {
	if m.srv == nil {
		return ""
	}
	return m.srv.URL
}

// Stop closes the listener. The counts stay readable afterwards.
func (m *Maven) Stop() {
	if m.srv != nil {
		m.srv.Close()
		m.srv = nil
	}
}

// UpstreamURL is what a maven upstream of the harness sets as its url: the
// fixture's base, then the path the real preset URL has.
func (m *Maven) UpstreamURL(preset string) string {
	root, ok := mavenPresetRoots[preset]
	if !ok {
		panic("fixture: no maven preset " + preset)
	}
	return m.URL() + "/" + root
}

// SetGeneration moves a family's artifacts to another generation: a push
// (the maven-push row of spec §8.2).
func (m *Maven) SetGeneration(family, gen string) error {
	if gen != MavenGen1 && gen != MavenGen2 {
		return fmt.Errorf("fixture: no maven generation %q", gen)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.gen[family]; !ok {
		return fmt.Errorf("fixture: no maven family %q", family)
	}
	m.gen[family] = gen
	return nil
}

// Generation is the generation a family serves now.
func (m *Maven) Generation(family string) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.gen[family]
}

// TamperJar makes a family serve the committed tampered copy of km-hello
// 1.0's jar (one byte of its resource flipped, the size kept) behind the
// checksum files of the good one, or the good one again: an artifact altered
// upstream (acceptance criterion 2), which the mirror must refuse.
func (m *Maven) TamperJar(family string, on bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.tamper[family] = on
}

// Snapshot is the request counter as it stands.
func (m *Maven) Snapshot() Counts {
	m.mu.Lock()
	defer m.mu.Unlock()
	return Counts(maps.Clone(m.counts))
}

// Handler is the fixture as an http.Handler.
func (m *Maven) Handler() http.Handler { return http.HandlerFunc(m.serve) }

// mavenChecksums are the checksum files the tree may have beside a file, by
// suffix, with their hash.
var mavenChecksums = map[string]func() hash.Hash{
	".sha1": sha1.New, ".md5": md5.New, ".sha256": sha256.New, ".sha512": sha512.New,
}

// mavenChecksumSuffix is the checksum suffix of a path, "" for none.
func mavenChecksumSuffix(p string) string {
	for suffix := range mavenChecksums {
		if strings.HasSuffix(p, suffix) {
			return suffix
		}
	}
	return ""
}

func (m *Maven) serve(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "the fixture serves reads only", http.StatusMethodNotAllowed)
		return
	}
	m.mu.Lock()
	if r.Method == http.MethodHead {
		m.counts[HeadKey(r.URL.Path)]++
	} else {
		m.counts[r.URL.Path]++
	}
	m.mu.Unlock()

	p := strings.TrimPrefix(r.URL.Path, "/")
	switch {
	case strings.HasPrefix(p, mavenStorageRoot):
		m.serveStorage(w, r, strings.TrimPrefix(p, mavenStorageRoot))
	case strings.HasPrefix(p, mavenCentralRoot):
		rel := strings.TrimPrefix(p, mavenCentralRoot)
		if rel == mavenPrefixesPath {
			m.write(w, r, rel, MavenGen1, []byte(MavenCentralPrefixes))
			return
		}
		if strings.HasPrefix(rel, "com/acme/") || strings.HasPrefix(rel, "androidx/") ||
			strings.HasSuffix(rel, ".sha256") || strings.HasSuffix(rel, ".sha512") {
			http.NotFound(w, r)
			return
		}
		m.serveFile(w, r, rel)
	case strings.HasPrefix(p, mavenGoogleRoot):
		rel := strings.TrimPrefix(p, mavenGoogleRoot)
		if !strings.HasPrefix(rel, "androidx/") {
			http.NotFound(w, r)
			return
		}
		m.serveFile(w, r, rel)
	case strings.HasPrefix(p, mavenCompanyRoot):
		if !m.authorised(w, r) {
			return
		}
		rel := strings.TrimPrefix(p, mavenCompanyRoot)
		if !strings.HasPrefix(rel, "com/acme/") {
			http.NotFound(w, r)
			return
		}
		m.serveFile(w, r, rel)
	case strings.HasPrefix(p, mavenPortalRoot):
		m.servePortal(w, r, strings.TrimPrefix(p, mavenPortalRoot))
	default:
		http.NotFound(w, r)
	}
}

// authorised is the Basic authentication of the company layout.
func (m *Maven) authorised(w http.ResponseWriter, r *http.Request) bool {
	if m.opts.Username == "" {
		return true
	}
	user, pass, ok := r.BasicAuth()
	if ok && subtle.ConstantTimeCompare([]byte(user), []byte(m.opts.Username)) == 1 &&
		subtle.ConstantTimeCompare([]byte(pass), []byte(m.opts.Password)) == 1 {
		return true
	}
	w.Header().Set("WWW-Authenticate", `Basic realm="fixture"`)
	http.Error(w, "unauthorized", http.StatusUnauthorized)
	return false
}

// mavenPortalHosted reports whether a path is one of the Portal's own
// artifacts: the plugin markers and the plugins the markers name, the
// settings plugin's among them.
func mavenPortalHosted(rel string) bool {
	for _, p := range []string{"org/kissmirror/hello/", "org/kissmirror/plugins/km-gradle-plugin/", "com/github/ben-manes/", "org/gradle/toolchains/"} {
		if strings.HasPrefix(rel, p) {
			return true
		}
	}
	return false
}

// servePortal answers a path of the Plugin Portal's layout the way
// plugins.gradle.org does.
func (m *Maven) servePortal(w http.ResponseWriter, r *http.Request, rel string) {
	central := "/" + mavenCentralRoot + rel
	if !mavenPortalHosted(rel) || strings.HasSuffix(rel, ".sha256") || strings.HasSuffix(rel, ".sha512") {
		http.Redirect(w, r, central, http.StatusSeeOther)
		return
	}
	base := path.Base(rel)
	if strings.HasSuffix(rel, ".sha1") || strings.HasSuffix(rel, ".md5") ||
		base == "maven-metadata.xml" || strings.Contains(base, ".gradle.plugin-") {
		m.serveFile(w, r, rel)
		return
	}
	body, _, ok := m.lookup(rel, false)
	if !ok {
		http.NotFound(w, r)
		return
	}
	http.Redirect(w, r, "/"+mavenStorageRoot+MavenStoragePath(rel, body), http.StatusSeeOther)
}

// MavenStoragePath is where the Portal layout redirects a file of its own
// whose content is body, below plugins-artifacts/: the group dotted, the
// artifact, the version, the sha256 of the content, then the file, as
// plugins-artifacts.gradle.org names it.
func MavenStoragePath(rel string, body []byte) string {
	dir, file := path.Split(rel)
	segs := strings.Split(strings.TrimSuffix(dir, "/"), "/")
	if len(segs) < 3 {
		return ""
	}
	n := len(segs)
	group := strings.Join(segs[:n-2], ".")
	return group + "/" + segs[n-2] + "/" + segs[n-1] + "/" + hexSum(body) + "/" + file
}

// serveStorage answers a request for a file of the Portal's file host: the
// Portal's own file whose sha256 names it.
func (m *Maven) serveStorage(w http.ResponseWriter, r *http.Request, rest string) {
	segs := strings.Split(rest, "/")
	if len(segs) != 5 {
		http.NotFound(w, r)
		return
	}
	group, artifact, version, sum, file := segs[0], segs[1], segs[2], segs[3], segs[4]
	rel := strings.ReplaceAll(group, ".", "/") + "/" + artifact + "/" + version + "/" + file
	if !mavenPortalHosted(rel) {
		http.NotFound(w, r)
		return
	}
	body, gen, ok := m.lookup(rel, false)
	if !ok || hexSum(body) != sum {
		http.NotFound(w, r)
		return
	}
	m.write(w, r, file, gen, body)
}

// serveFile answers a file of the tree, or one of its checksum files.
func (m *Maven) serveFile(w http.ResponseWriter, r *http.Request, rel string) {
	if suffix := mavenChecksumSuffix(rel); suffix != "" {
		base := strings.TrimSuffix(rel, suffix)
		// The checksum file exists where the tree has one; its content is
		// computed over what the fixture serves for the file, so that a
		// family's placeholder replaced in a POM keeps its checksum right.
		if _, _, ok := m.lookup(rel, false); !ok {
			http.NotFound(w, r)
			return
		}
		good, gen, ok := m.lookup(base, false)
		if !ok {
			http.NotFound(w, r)
			return
		}
		h := mavenChecksums[suffix]()
		h.Write(good)
		m.write(w, r, rel, gen, []byte(hex.EncodeToString(h.Sum(nil))))
		return
	}
	body, gen, ok := m.lookup(rel, true)
	if !ok {
		http.NotFound(w, r)
		return
	}
	m.write(w, r, rel, gen, body)
}

// write answers a body with the headers of a static file host: the type by
// extension, an ETag and a Last-Modified that make a revalidation a 304 until
// the family moves to the other generation, and ranges.
func (m *Maven) write(w http.ResponseWriter, r *http.Request, name, gen string, body []byte) {
	switch {
	case mavenChecksumSuffix(name) != "":
		w.Header().Set("Content-Type", "text/plain")
	case strings.HasSuffix(name, ".xml"), strings.HasSuffix(name, ".pom"):
		w.Header().Set("Content-Type", "application/xml")
	case strings.HasSuffix(name, ".module"):
		w.Header().Set("Content-Type", "application/json")
	case strings.HasSuffix(name, ".jar"):
		w.Header().Set("Content-Type", "application/java-archive")
	default:
		w.Header().Set("Content-Type", "application/octet-stream")
	}
	w.Header().Set("ETag", `"`+hexSum(body)[:32]+`"`)
	http.ServeContent(w, r, "", mavenDates[gen], bytes.NewReader(body))
}

// mavenFamilyGroups are the groups, as paths, whose next segment is a
// family: the placeholder in the tree.
var mavenFamilyGroups = []string{"org/kissmirror/e2e/", "androidx/kissmirror/", "com/acme/"}

// mavenSplitFamily splits a path of the Maven layout into the family its
// group names, "" for none, and the rest after the family segment.
func mavenSplitFamily(rel string) (group, family, rest string) {
	for _, g := range mavenFamilyGroups {
		if after, ok := strings.CutPrefix(rel, g); ok {
			family, rest, _ = strings.Cut(after, "/")
			return g, family, rest
		}
	}
	return "", "", rel
}

// lookup finds a path of the Maven layout in the tree: the family segment
// replaced by the placeholder, the family's generation first, then g1, and
// the family's name put back in the text of the file. With tampered, a
// tampered family gets the tampered copy where there is one. It answers the
// bytes and the generation they come from.
func (m *Maven) lookup(rel string, tampered bool) ([]byte, string, bool) {
	if rel == "" || strings.HasSuffix(rel, "/") {
		return nil, "", false
	}
	for _, s := range strings.Split(rel, "/") {
		if s == "" || s == "." || s == ".." || s == MavenFamilyPlaceholder {
			return nil, "", false
		}
	}
	tree := rel
	gen, tamper := MavenGen1, false
	group, family, rest := mavenSplitFamily(rel)
	if group != "" {
		m.mu.Lock()
		g, known := m.gen[family]
		gen, tamper = g, m.tamper[family]
		m.mu.Unlock()
		if !known {
			return nil, "", false
		}
		tree = group + MavenFamilyPlaceholder + "/" + rest
	}
	read := func(dir string) []byte {
		b, err := fs.ReadFile(mavenFS, "maven/"+dir+"/"+tree)
		if err != nil {
			return nil
		}
		return b
	}
	var body []byte
	from := MavenGen1
	if tampered && tamper {
		body = read("tampered")
	}
	if body == nil && gen == MavenGen2 {
		if body = read(MavenGen2); body != nil {
			from = MavenGen2
		}
	}
	if body == nil {
		if body = read(MavenGen1); body == nil {
			return nil, "", false
		}
	}
	if family != "" && mavenText(tree) {
		body = bytes.ReplaceAll(body, []byte(MavenFamilyPlaceholder), []byte(family))
	}
	return body, from, true
}

// mavenText reports whether a file of the tree is text the family's name is
// put back in: POMs, metadata, Gradle module files.
func mavenText(name string) bool {
	return strings.HasSuffix(name, ".pom") || strings.HasSuffix(name, ".xml") || strings.HasSuffix(name, ".module")
}

// The classes of maven spec §4.1, as the fixture counts them.
const (
	MavenClassMetadata = "metadata" // maven-metadata.xml
	MavenClassChecksum = "checksum" // .sha1, .md5, .sha256, .sha512, .asc, of anything
	MavenClassArtifact = "artifact" // any other file: .jar, .pom, .module, ...
)

// MavenClass sorts a request path (or a HeadKey) into the class of maven
// spec §4.1 it belongs to. A redirect of the Portal and the file it leads to
// are both artifacts: a count of artifacts is of requests, and the Portal's
// take two.
func MavenClass(p string) string {
	switch {
	case path.Base(p) == "maven-metadata.xml":
		return MavenClassMetadata
	case mavenChecksumSuffix(p) != "" || strings.HasSuffix(p, ".asc"):
		return MavenClassChecksum
	}
	return MavenClassArtifact
}

// mavenOfFamily reports whether a GET's key names a path of the family: a
// path under one of the family's groups, in any layout.
func mavenOfFamily(p, family string) bool {
	if strings.HasPrefix(p, "HEAD ") {
		return false
	}
	for _, g := range mavenFamilyGroups {
		if strings.Contains(p, "/"+g+family+"/") {
			return true
		}
	}
	return false
}

func (c Counts) mavenFamilyClass(family, class string) int {
	return c.Matching(func(p string) bool { return mavenOfFamily(p, family) && MavenClass(p) == class })
}

// MavenArtifacts is how many artifact files of a family were asked for.
func (c Counts) MavenArtifacts(family string) int {
	return c.mavenFamilyClass(family, MavenClassArtifact)
}

// MavenMetadata is how many maven-metadata.xml requests of a family the
// fixture answered, revalidations included.
func (c Counts) MavenMetadata(family string) int {
	return c.mavenFamilyClass(family, MavenClassMetadata)
}

// MavenArtifactRepeats is the most times one artifact file of a family was
// asked for: 1 is "every artifact fetched from the upstream once".
func (c Counts) MavenArtifactRepeats(family string) int {
	most := 0
	for p, n := range c {
		if mavenOfFamily(p, family) && MavenClass(p) == MavenClassArtifact && n > most {
			most = n
		}
	}
	return most
}

// MavenExpect is what a maven row's `fixture:` block may assert, counted over
// the row's own family. The matrix inlines it into its Fixture block, so the
// keys sit beside the other formats'.
type MavenExpect struct {
	// ArtifactsFirstMin is the least number of artifact files the first run
	// made the fixture serve: a cold build really went upstream.
	ArtifactsFirstMin int `yaml:"maven_artifacts_min"`
	// ArtifactsLast is how many the last run may make it serve. Zero is the
	// second container's build of acceptance criterion 1.
	ArtifactsLast *int `yaml:"maven_artifacts_last"`
	// ArtifactRepeatsMax is the most times any one artifact file may have
	// been fetched over the whole row: 1 is "fetched once, served from disk
	// after".
	ArtifactRepeatsMax *int `yaml:"maven_artifact_repeats_max"`
	// MetadataMin is the least number of maven-metadata.xml requests of the
	// family the row made the fixture answer: a version range, a push or a
	// snapshot went through the metadata.
	MetadataMin int `yaml:"maven_metadata_min"`
}

// Check returns what does not hold, one line each, empty when all does.
func (e MavenExpect) Check(family string, first, last, total Counts) []string {
	var out []string
	if n := first.MavenArtifacts(family); n < e.ArtifactsFirstMin {
		out = append(out, fmt.Sprintf("the first run made the fixture serve %d artifact files, want at least %d (%v)",
			n, e.ArtifactsFirstMin, first.Paths()))
	}
	if e.ArtifactsLast != nil {
		if n := last.MavenArtifacts(family); n != *e.ArtifactsLast {
			out = append(out, fmt.Sprintf("the last run made the fixture serve %d artifact files, want %d (%v)",
				n, *e.ArtifactsLast, last.Paths()))
		}
	}
	if e.ArtifactRepeatsMax != nil {
		if n := total.MavenArtifactRepeats(family); n > *e.ArtifactRepeatsMax {
			out = append(out, fmt.Sprintf("an artifact file was fetched %d times, want at most %d (%v)",
				n, *e.ArtifactRepeatsMax, total.Paths()))
		}
	}
	if n := total.MavenMetadata(family); n < e.MetadataMin {
		out = append(out, fmt.Sprintf("the fixture answered %d maven-metadata.xml requests, want at least %d (%v)",
			n, e.MetadataMin, total.Paths()))
	}
	return out
}
