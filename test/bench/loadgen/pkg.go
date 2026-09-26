package main

import (
	"context" //nolint:gosec // npm's dist.shasum is a sha1, and the generator must write one
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
)

// The package scenarios (bench packages spec): npm, pypi and apt. What they
// share is here and in the pkg_*.go files — the phases, the tree's manifest,
// the counting upstream, the client — and what differs per format is one
// value of the pkgFormat interface, registered from the format's own file.
// A format is added by writing its files and nothing else: the phases, the
// flags' help and `repo-config` find it in the registry by its name.
//
// Where raw measures files and oci measures pulls, these measure metadata
// service: the mirror answers a package's metadata from what it stored,
// and for npm and pypi through an in-memory render cache, doing work on every
// hit that a file's sendfile never does. A file (a tarball, a wheel, a .deb)
// is raw bytes again. Every install is therefore two kinds of request, and
// the report has a row for each: metadata and file.

// The classes of a package install's requests, which are the rows of its
// report.
const (
	classMetadata = "metadata"
	classFile     = "file"
)

// pkgTreeVersion is the version of the tree manifest the package formats
// write: 3, after raw's 1 and oci's 2, so that a phase handed another
// scenario's tree stops at the version check instead of misreading it.
const pkgTreeVersion = 3

// pkgFormat is what differs per package format (bench packages spec §2).
// Its methods are called by the phases in pkg_seed.go, pkg_cold.go and
// pkg_run.go, never by another format.
type pkgFormat interface {
	pkgGenerator
	// defaultProfile is the profile the phases read when --profile is not
	// given: "profiles/<name>.json", which is built into loadgen.
	defaultProfile() string
	// repoYAML is the body of the bench repo's entry in the mirror's
	// configuration — its format and its upstream, with ttl 8760h so that no
	// page revalidates while run measures — without the repo's own name,
	// which `repo-config` writes above it. upstream is the seed's URL.
	repoYAML(upstream string) string
	// renderCache is the mirror's in-memory cache of rendered metadata for
	// this format (bench packages spec §6); the zero value is a format that
	// has none.
	renderCache() renderCache
	// lockfile reports whether `cold --lockfile` applies: installs that ask
	// for the files only, as a client with a lockfile does, and leave the
	// metadata for the mirror to fetch itself.
	lockfile() bool

	// readProfile reads a profile of this format, from a file or from the
	// copy built into loadgen (readProfileBytes).
	readProfile(path string) (pkgProfile, error)
	// handler serves the tree as the upstream, every set of it. The phases
	// wrap it in the counting upstream (pkgUpstream): it only answers.
	handler(tree string, t *pkgTree) http.Handler
	// prepare is what a client does once before its installs in each phase
	// (apt's update), with the set's shared objects; nil for npm and pypi.
	prepare(ctx context.Context, c *pkgClient, shared []pkgObject) []pkgFetch
	// install is one install of one package as the client does it
	// (bench packages spec §4), each request classed metadata or file and
	// checked against the tree. It stops at the first failure, which is the
	// last fetch's Err. Files are asked for with c.file, which a
	// metadata-only run answers without a request (pkgClientOptions).
	install(ctx context.Context, c *pkgClient, p *pkgPackage) []pkgFetch
	// metadataRow says what the metadata row of this format holds and how
	// the mirror answers it, for the report (the formats differ: npm's
	// packument is rendered, pypi's .metadata and apt's index are sent from
	// the store).
	metadataRow() string
}

// pkgGenerator is the part of a format that writes a set: all that
// writePkgSet needs of it.
type pkgGenerator interface {
	// name is the --format name, the bench repo's format, and the repo's
	// default name and prefix.
	name() string
	// generate writes copies of every package of the profile into the tree
	// as the set (warmSet or coldSet(R)) and returns them, with the
	// objects the whole set shares (apt's InRelease and index; none for npm
	// and pypi). g writes the files and knows what is already there.
	generate(g *pkgGen, p pkgProfile, set string, copies int) (packages []pkgPackage, shared []pkgObject, err error)
}

// pkgProfile is a format's profile, as its readProfile returns it.
type pkgProfile interface {
	// packages is how many packages one copy of the profile holds.
	packages() int
	// rendered is what one copy puts through the render cache when every
	// package is installed once: the documents and their bytes.
	rendered() (docs int, bytes int64)
	// footprint is about what copies copies of the profile write into the
	// tree: every document of every copy, and the random files once, since
	// the copies of a set share their content and are hard-linked
	// (pkgGen.random). The free-space check before a generation reads it.
	footprint(copies int) int64
}

// renderCache is the bound of a format's render cache (bench packages spec
// §6): at most Documents entries and, when Bytes is not zero, Bytes bytes.
// What names its entries in a report: "documents", "projects".
type renderCache struct {
	Documents int
	Bytes     int64
	What      string
}

// pkgFormats are the registered package formats, by name.
var (
	pkgFormatsMu sync.Mutex
	pkgFormats   = map[string]pkgFormat{}
)

// registerPkgFormat adds a format; each format's file calls it from an
// init function. A name taken twice, or raw's or oci's, is a programming
// error.
func registerPkgFormat(f pkgFormat) {
	pkgFormatsMu.Lock()
	defer pkgFormatsMu.Unlock()
	n := f.name()
	if n == formatRaw || n == formatOCI || n == "" || pkgFormats[n] != nil {
		panic("loadgen: package format " + strconv.Quote(n) + " registered twice or reserved")
	}
	pkgFormats[n] = f
}

// lookupPkgFormat finds a registered format by its --format name.
func lookupPkgFormat(name string) (pkgFormat, bool) {
	pkgFormatsMu.Lock()
	defer pkgFormatsMu.Unlock()
	f, ok := pkgFormats[name]
	return f, ok
}

// pkgFormatNames are the registered names, sorted.
func pkgFormatNames() []string {
	pkgFormatsMu.Lock()
	defer pkgFormatsMu.Unlock()
	return slices.Sorted(maps.Keys(pkgFormats))
}

// pkgFormatHelp is the part of a --format help that names the package
// formats, read from the registry when the flags are defined.
func pkgFormatHelp() string {
	return "or a package format (" + strings.Join(pkgFormatNames(), ", ") + ")"
}

// unknownFormat is the error of a --format a phase does not take: seed and
// run take raw, cold does not.
func unknownFormat(format string, withRaw bool) error {
	builtin := "oci"
	if withRaw {
		builtin = "raw or oci"
	}
	return fmt.Errorf("loadgen: --format %q is not %s, nor a package format (%s)", format, builtin, strings.Join(pkgFormatNames(), ", "))
}

// flagSet reports whether a flag was given on the command line, which is
// how a phase tells a default from a choice: a package format's --profile
// and --prefix default to its own, and a flag that does not apply to it is
// refused only when someone set it.
func flagSet(fs *flag.FlagSet, name string) bool {
	set := false
	fs.Visit(func(f *flag.Flag) { set = set || f.Name == name })
	return set
}

// benchStem is the name every package of a copy starts with: bench<c> in
// the warm set and cold<R>-bench<c> in round R, so that no two sets, and no
// two copies, share a package name (bench packages spec §3.2).
func benchStem(set string, n int) string {
	if set == warmSet {
		return fmt.Sprintf("bench%d", n)
	}
	return fmt.Sprintf("%s-bench%d", set, n)
}

// pkgTree is the tree's manifest for the package formats (spec §3.2):
// every package of every set, with the path, size and digest of each of its
// metadata documents and files, so that seed, cold and run check what they
// are served without reading the tree, and cold knows which upstream paths
// a round must fetch.
type pkgTree struct {
	V        int               `json:"v"`
	Format   string            `json:"format"`
	Sets     map[string]pkgSet `json:"sets"`
	Packages []pkgPackage      `json:"packages"`
}

// pkgSet says how a set was generated, and holds what its packages share.
type pkgSet struct {
	Profile string      `json:"profile"`
	Seed    uint64      `json:"seed"`
	Copies  int         `json:"copies"`
	Shared  []pkgObject `json:"shared,omitempty"`
}

// pkgPackage is one package of a set: what a client installs.
type pkgPackage struct {
	Set string `json:"set"`
	// Name is the package's name in its format (bench1-lodash,
	// @bench1-babel/core, a project, a .deb's package).
	Name string `json:"name"`
	// Profile names the profile entry it copies, and Copy which copy.
	Profile  string      `json:"profile"`
	Copy     int         `json:"copy"`
	Metadata []pkgObject `json:"metadata"`
	Files    []pkgObject `json:"files"`
}

// pkgObject is one document or file of the tree.
type pkgObject struct {
	// Path is where a client asks for it, relative to the repo's prefix.
	Path string `json:"path"`
	// Upstream is the path the mirror fetches it from, as the upstream
	// counts it: cold requires exactly one GET of it per round. Empty for
	// an object the bench never makes the mirror fetch (npm's full
	// document, which no install asks for).
	Upstream string `json:"upstream,omitempty"`
	// File is where its bytes are, relative to the tree.
	File string `json:"file"`
	// Size and Digest (sha256:<hex>) are the file's. Whether a client can
	// compare them with a body as it is served is the format's business: a
	// mirror rewrites some metadata on the way out.
	Size   int64  `json:"size"`
	Digest string `json:"digest"`
	// Key is what a random file was generated from, and how a second
	// generation finds it without writing it again.
	Key string `json:"key,omitempty"`
	// Hashes are other digests a format's documents quote, by algorithm
	// ("sha512", "sha1"), in hex.
	Hashes map[string]string `json:"hashes,omitempty"`
	// Rendered marks a document the mirror serves through its render cache,
	// which the report's working-set statement counts (spec §6).
	Rendered bool `json:"rendered,omitempty"`
}

// packagesOf returns the packages of one set, in the tree's order.
func (t *pkgTree) packagesOf(set string) []pkgPackage {
	var out []pkgPackage
	for _, p := range t.Packages {
		if p.Set == set {
			out = append(out, p)
		}
	}
	return out
}

// bytes is what the tree holds on disk.
func (t *pkgTree) bytes() int64 {
	return objectsBytes(t.objectsOf(""))
}

// objectsOf is every object of one set, or of every set for "", shared
// ones included, as often as the packages list them.
func (t *pkgTree) objectsOf(set string) []pkgObject {
	var out []pkgObject
	for name, s := range t.Sets {
		if set == "" || name == set {
			out = append(out, s.Shared...)
		}
	}
	for _, p := range t.Packages {
		if set == "" || p.Set == set {
			out = append(out, p.objects()...)
		}
	}
	return out
}

// objectsBytes is what objects hold on disk: a file listed by several
// packages (apt's InRelease and index, which every install of a suite
// fetches) counts once, and so do the files of several copies that share
// one generated content (pkgGen.random hard-links them).
func objectsBytes(objects []pkgObject) int64 {
	seen := map[string]bool{}
	var n int64
	for _, o := range objects {
		id := o.File
		if o.Key != "" {
			id = "key:" + o.Key
		}
		if !seen[id] {
			seen[id] = true
			n += o.Size
		}
	}
	return n
}

// objects are the package's metadata and files, metadata first.
func (p *pkgPackage) objects() []pkgObject {
	return append(append([]pkgObject{}, p.Metadata...), p.Files...)
}

// withSet replaces one set's packages and description and keeps the rest,
// as ociTree.withSet does.
func (t *pkgTree) withSet(set string, info pkgSet, packages []pkgPackage) {
	kept := t.Packages[:0:0]
	for _, p := range t.Packages {
		if p.Set != set {
			kept = append(kept, p)
		}
	}
	t.Packages = append(kept, packages...)
	if t.Sets == nil {
		t.Sets = map[string]pkgSet{}
	}
	t.Sets[set] = info
}

// nextRound is one more than the highest cold round the tree holds.
func (t *pkgTree) nextRound() int {
	highest := 0
	for set := range t.Sets {
		if rest, ok := strings.CutPrefix(set, "cold"); ok {
			if n, err := strconv.Atoi(rest); err == nil {
				highest = max(highest, n)
			}
		}
	}
	return highest + 1
}

// readPkgTree reads a tree's manifest for format. A missing file is an empty
// tree when missingOK, which is how seed and cold start on a new directory.
func readPkgTree(path, format string, missingOK bool) (*pkgTree, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) && missingOK {
		return &pkgTree{V: pkgTreeVersion, Format: format, Sets: map[string]pkgSet{}}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("loadgen: %w", err)
	}
	var t pkgTree
	if err := json.Unmarshal(b, &t); err != nil {
		return nil, fmt.Errorf("loadgen: %s: %w", path, err)
	}
	if t.V != pkgTreeVersion || t.Format != format {
		return nil, fmt.Errorf("loadgen: %s is not a %s tree of version %d (format %q, version %d): seed it with `loadgen seed --format %s`, or name another --tree",
			path, format, pkgTreeVersion, t.Format, t.V, format)
	}
	return &t, nil
}

// writePkgSet generates one set into the tree, records it in the tree's
// manifest beside the sets already there, and returns the whole tree.
func writePkgSet(tree string, f pkgGenerator, p pkgProfile, profileName string, seed uint64, set string, copies int, stdout io.Writer) (*pkgTree, error) {
	if copies < 1 {
		return nil, fmt.Errorf("loadgen: %d copies: at least one is needed", copies)
	}
	path := filepath.Join(tree, "manifest.json")
	t, err := readPkgTree(path, f.name(), true)
	if err != nil {
		return nil, err
	}
	g, err := newPkgGen(tree, seed, t)
	if err != nil {
		return nil, err
	}
	if err := checkFreeSpace(tree, set, p.footprint(copies)-objectsBytes(t.objectsOf(set))); err != nil {
		return nil, err
	}
	packages, shared, err := f.generate(g, p, set, copies)
	if err != nil {
		return nil, err
	}
	fmt.Fprintf(stdout, "generated %d files (%s) for the %s set, %d hard-linked to another copy's, %d already there\n",
		g.written, human(float64(g.writtenBytes)), set, g.linked, g.skipped)
	t.withSet(set, pkgSet{Profile: profileName, Seed: seed, Copies: copies, Shared: shared}, packages)
	if err := writeJSON(path, t); err != nil {
		return nil, err
	}
	return t, nil
}

// readProfileBytes reads a profile's file, or the copy built into loadgen
// when there is no such file and the path names a committed profile of the
// format (profiles/<format>.json or profiles/<format>-small.json, bare or
// with the directory, with or without .json), as readProfile does for oci.
// It checks the version and returns the profile's name for the results.
func readProfileBytes(path, format string) (b []byte, name string, err error) {
	b, err = os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		base := strings.TrimSuffix(strings.TrimPrefix(path, "profiles/"), ".json")
		if base == format || base == format+"-small" {
			b, err = profiles.ReadFile("profiles/" + base + ".json")
		}
	}
	if err != nil {
		return nil, "", fmt.Errorf("loadgen: profile: %w", err)
	}
	var v struct {
		V int `json:"v"`
	}
	if err := json.Unmarshal(b, &v); err != nil {
		return nil, "", fmt.Errorf("loadgen: profile %s: %w", path, err)
	}
	if v.V != profileVersion {
		return nil, "", fmt.Errorf("loadgen: profile %s: version %d, this loadgen reads version %d", path, v.V, profileVersion)
	}
	return b, profileNameOf(path), nil
}

// profileNameOf is what results call a profile: its file name without
// .json, as for oci.
func profileNameOf(path string) string { return strings.TrimSuffix(filepath.Base(path), ".json") }
