package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// fakeFormat is a package format in a few dozen lines, registered for the
// tests only: a package is one metadata document served as it is and one
// file, and every set shares one index that prepare fetches. It is what the
// driver's phases are tested against, as the oci phases are tested against
// the caching proxy; the real formats have tests of their own.
type fakeFormat struct{}

func init() { registerPkgFormat(fakeFormat{}) }

type fakeProfile struct {
	V        int `json:"v"`
	Packages []struct {
		Name     string `json:"name"`
		Metadata int64  `json:"metadata"`
		File     int64  `json:"file"`
	} `json:"packages"`
}

func (p *fakeProfile) packages() int { return len(p.Packages) }

func (p *fakeProfile) footprint(copies int) int64 {
	var docs, files int64
	for _, x := range p.Packages {
		docs += x.Metadata
		files += x.File
	}
	return int64(copies)*docs + files
}

func (p *fakeProfile) rendered() (int, int64) {
	var n int64
	for _, x := range p.Packages {
		n += x.Metadata
	}
	return len(p.Packages), n
}

func (fakeFormat) name() string           { return "fake" }
func (fakeFormat) defaultProfile() string { return "profiles/fake.json" }
func (fakeFormat) lockfile() bool         { return true }
func (fakeFormat) metadataRow() string    { return "the fake document, served as stored" }
func (fakeFormat) renderCache() renderCache {
	return renderCache{Documents: 4, Bytes: 1 << 20, What: "documents"}
}

func (fakeFormat) repoYAML(upstream string) string {
	return "format: raw\nupstreams:\n  - name: seed\n    url: \"" + upstream + "\"\n    ttl: 8760h\n"
}

func (fakeFormat) readProfile(path string) (pkgProfile, error) {
	b, _, err := readProfileBytes(path, "fake")
	if err != nil {
		return nil, err
	}
	var p fakeProfile
	if err := json.Unmarshal(b, &p); err != nil {
		return nil, err
	}
	return &p, nil
}

func (fakeFormat) generate(g *pkgGen, pp pkgProfile, set string, copies int) ([]pkgPackage, []pkgObject, error) {
	p := pp.(*fakeProfile)
	var out []pkgPackage
	for c := 1; c <= copies; c++ {
		for _, x := range p.Packages {
			name := benchStem(set, c) + "-" + x.Name
			file, err := g.random("fake/"+name+".bin", set+"/"+x.Name, x.File)
			if err != nil {
				return nil, nil, err
			}
			file.Path, file.Upstream = "f/"+name+".bin", "/f/"+name+".bin"
			doc := fmt.Sprintf(`{"name":%q,"file":%q,"pad":"`, name, file.Path)
			doc += strings.Repeat("x", max(int(x.Metadata)-len(doc)-2, 0)) + `"}`
			meta, err := g.document("fake/"+name+".json", []byte(doc))
			if err != nil {
				return nil, nil, err
			}
			meta.Path, meta.Upstream, meta.Rendered = "p/"+name, "/p/"+name, true
			out = append(out, pkgPackage{Set: set, Name: name, Profile: x.Name, Copy: c,
				Metadata: []pkgObject{meta}, Files: []pkgObject{file}})
		}
	}
	index, err := g.document("fake/index-"+set, []byte("index of "+set))
	if err != nil {
		return nil, nil, err
	}
	index.Path, index.Upstream = "i/"+set, "/i/"+set
	return out, []pkgObject{index}, nil
}

func (fakeFormat) handler(tree string, t *pkgTree) http.Handler {
	objects := map[string]pkgObject{}
	for _, s := range t.Sets {
		for _, o := range s.Shared {
			objects[o.Upstream] = o
		}
	}
	for _, p := range t.Packages {
		for _, o := range p.objects() {
			objects[o.Upstream] = o
		}
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		o, ok := objects[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		serveObject(w, r, tree, o, "application/octet-stream")
	})
}

func (fakeFormat) prepare(ctx context.Context, c *pkgClient, shared []pkgObject) []pkgFetch {
	var out []pkgFetch
	for _, o := range shared {
		f, body := c.metadata(ctx, o.Path, o.Path, nil)
		verifyBody(&f, body, o)
		out = append(out, f)
		if f.Err != nil {
			break
		}
	}
	return out
}

func (fakeFormat) install(ctx context.Context, c *pkgClient, p *pkgPackage) []pkgFetch {
	var out []pkgFetch
	if !c.filesOnly() {
		m := p.Metadata[0]
		f, body := c.metadata(ctx, m.Path, m.Path, nil)
		verifyBody(&f, body, m)
		if out = append(out, f); f.Err != nil {
			return out
		}
	}
	return append(out, c.file(ctx, c.url(p.Files[0].Path), p.Files[0]))
}

// fakeProfileFile writes a profile of three packages.
func fakeProfileFile(t *testing.T, dir string) string {
	t.Helper()
	p := filepath.Join(dir, "fake-tiny.json")
	if err := os.WriteFile(p, []byte(`{"v": 1, "packages": [
		{"name": "a", "metadata": 300, "file": 5000},
		{"name": "b", "metadata": 900, "file": 70000},
		{"name": "c", "metadata": 120, "file": 10}
	]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

// pkgProxy is a pull-through cache of a repo in a few dozen lines: the path
// under /<prefix>/ is asked of the upstream once, one fill per path at a
// time, and every answer is labelled as KissMirror labels it.
type pkgProxy struct {
	upstream, prefix string
	alwaysMiss       bool

	mu    sync.Mutex
	held  map[string][]byte
	fills map[string]*sync.Mutex
}

func newPkgProxy(t *testing.T, upstream, prefix string, alwaysMiss bool) *httptest.Server {
	t.Helper()
	p := &pkgProxy{upstream: upstream, prefix: prefix, alwaysMiss: alwaysMiss, held: map[string][]byte{}, fills: map[string]*sync.Mutex{}}
	srv := httptest.NewServer(p)
	t.Cleanup(srv.Close)
	return srv
}

func (p *pkgProxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	path, ok := strings.CutPrefix(r.URL.Path, "/"+p.prefix+"/")
	if !ok {
		http.NotFound(w, r)
		return
	}
	p.mu.Lock()
	fill := p.fills[path]
	if fill == nil {
		fill = &sync.Mutex{}
		p.fills[path] = fill
	}
	p.mu.Unlock()
	fill.Lock()
	defer fill.Unlock()
	p.mu.Lock()
	body, held := p.held[path]
	p.mu.Unlock()
	state := "hit"
	if !held {
		state = "miss"
		resp, err := http.Get(p.upstream + "/" + path)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		body, err = io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil || resp.StatusCode != http.StatusOK {
			http.Error(w, "upstream failed", http.StatusBadGateway)
			return
		}
		if !p.alwaysMiss {
			p.mu.Lock()
			p.held[path] = body
			p.mu.Unlock()
		}
	}
	w.Header().Set(cacheHeader, state)
	_, _ = w.Write(body)
}

// pkgFixture is a tiny fake profile, a tree directory and a proxy whose
// upstream is the address the phases serve on.
type pkgFixture struct {
	dir, tree, profile, listen string
	mirror                     *httptest.Server
}

func newPkgFixture(t *testing.T, alwaysMiss bool) *pkgFixture {
	t.Helper()
	dir := t.TempDir()
	f := &pkgFixture{dir: dir, tree: filepath.Join(dir, "tree"), profile: fakeProfileFile(t, dir), listen: freeAddr(t)}
	f.mirror = newPkgProxy(t, "http://"+f.listen, "fake", alwaysMiss)
	return f
}

func (f *pkgFixture) seed(t *testing.T, extra ...string) (map[string]any, error) {
	t.Helper()
	out := filepath.Join(f.dir, "seed.json")
	args := append([]string{"--format", "fake", "--profile", f.profile, "--tree", f.tree, "--listen", f.listen,
		"--mirror", f.mirror.URL, "--concurrency", "2", "--verify-sample", "2", "--out", out}, extra...)
	if err := seedCmd(args, testLog{t}, testLog{t}); err != nil {
		return nil, err
	}
	var rep map[string]any
	readJSON(t, out, &rep)
	return rep, nil
}

func (f *pkgFixture) cold(t *testing.T, extra ...string) (*pkgColdResults, string, error) {
	t.Helper()
	out := filepath.Join(f.dir, "cold.json")
	os.Remove(out)
	var log strings.Builder
	args := append([]string{"--format", "fake", "--profile", f.profile, "--tree", f.tree, "--listen", f.listen,
		"--mirror", f.mirror.URL, "--no-metrics", "--out", out}, extra...)
	err := coldCmd(args, &log, testLog{t})
	if _, serr := os.Stat(out); serr != nil {
		return nil, log.String(), err
	}
	var r pkgColdResults
	readJSON(t, out, &r)
	return &r, log.String(), err
}

func readJSON(t *testing.T, path string, v any) {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, v); err != nil {
		t.Fatalf("%s: %v", path, err)
	}
}

func TestThePackageFormatsAreRegistered(t *testing.T) {
	if f, ok := lookupPkgFormat("fake"); !ok || f.name() != "fake" {
		t.Fatalf("lookup fake = %v, %v", f, ok)
	}
	if _, ok := lookupPkgFormat(formatOCI); ok {
		t.Error("oci is not a package format")
	}
	if !strings.Contains(pkgFormatHelp(), "fake") || !strings.Contains(unknownFormat("deb", true).Error(), "raw or oci") {
		t.Errorf("help %q, error %v", pkgFormatHelp(), unknownFormat("deb", true))
	}
	// cold takes no raw, and says so (review 1 M3).
	if err := unknownFormat("raw", false); !strings.Contains(err.Error(), `"raw" is not oci, nor`) {
		t.Errorf("cold's error: %v", err)
	}
	for _, name := range []string{"fake", formatRaw, formatOCI} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("registering %s did not panic", name)
				}
			}()
			registerPkgFormat(namedFake{fakeFormat{}, name})
		}()
	}
}

type namedFake struct {
	fakeFormat
	n string
}

func (f namedFake) name() string { return f.n }

// TestTheTreeIsDeterministicAndSkipsWhatIsThere: a second generation of the
// same set writes nothing and names the same digests; every object's size
// and digest are its file's; a cold round names other packages.
func TestTheTreeIsDeterministicAndSkipsWhatIsThere(t *testing.T) {
	dir := t.TempDir()
	tree := filepath.Join(dir, "tree")
	f := fakeFormat{}
	p, err := f.readProfile(fakeProfileFile(t, dir))
	if err != nil {
		t.Fatal(err)
	}
	var log strings.Builder
	t1, err := writePkgSet(tree, f, p, "tiny", 1, warmSet, 2, &log)
	if err != nil {
		t.Fatal(err)
	}
	// Two copies of three packages: the documents and the index are
	// written, the second copy's files are hard links to the first's.
	if !strings.Contains(log.String(), "generated 10 files") || !strings.Contains(log.String(), "3 hard-linked") {
		t.Errorf("first generation: %s", log.String())
	}
	// A stale temporary file of an interrupted generation goes.
	stale := filepath.Join(tree, "fake", "x.bin.part")
	if err := os.WriteFile(stale, []byte("half"), 0o644); err != nil {
		t.Fatal(err)
	}
	log.Reset()
	t2, err := writePkgSet(tree, f, p, "tiny", 1, warmSet, 2, &log)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(log.String(), "generated 0 files") || !strings.Contains(log.String(), "13 already there") {
		t.Errorf("second generation: %s", log.String())
	}
	if _, err := os.Stat(stale); err == nil {
		t.Error("the stale .part file is still there")
	}
	a, _ := json.Marshal(t1.packagesOf(warmSet))
	b, _ := json.Marshal(t2.packagesOf(warmSet))
	if string(a) != string(b) {
		t.Error("a second generation named other objects")
	}
	for _, pk := range t2.Packages {
		for _, o := range pk.objects() {
			body, err := os.ReadFile(filepath.Join(tree, o.File))
			if err != nil {
				t.Fatal(err)
			}
			sum := sha256.Sum256(body)
			if int64(len(body)) != o.Size || "sha256:"+hex.EncodeToString(sum[:]) != o.Digest {
				t.Errorf("%s: %d bytes %x, the manifest says %d %s", o.File, len(body), sum, o.Size, o.Digest)
			}
		}
	}
	t3, err := writePkgSet(tree, f, p, "tiny", 1, coldSet(1), 1, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if n := len(t3.packagesOf(warmSet)); n != 6 {
		t.Errorf("the warm set has %d packages after a cold round, want 6", n)
	}
	names := map[string]bool{}
	for _, pk := range t3.Packages {
		if names[pk.Name] {
			t.Errorf("%s is in two sets", pk.Name)
		}
		names[pk.Name] = true
	}
	// The second copy's file is the first's, hard-linked; the cold round's
	// is its own.
	st1, _ := os.Stat(filepath.Join(tree, "fake", "bench1-b.bin"))
	st2, _ := os.Stat(filepath.Join(tree, "fake", "bench2-b.bin"))
	st3, _ := os.Stat(filepath.Join(tree, "fake", "cold1-bench1-b.bin"))
	if st1 == nil || st2 == nil || st3 == nil || !os.SameFile(st1, st2) || os.SameFile(st1, st3) {
		t.Error("the copies' files are not one file, or the cold round shares it")
	}
	// Each file once: the documents of both copies, one index, one of each
	// file (review 1 M1).
	if n := objectsBytes(t2.objectsOf(warmSet)); n != 2*(300+900+120)+int64(len("index of warm"))+5000+70000+10 {
		t.Errorf("the warm set holds %d bytes", n)
	}
	if !names["cold1-bench1-a"] || !names["bench2-c"] || t3.nextRound() != 2 {
		t.Errorf("names %v, next round %d", names, t3.nextRound())
	}
	if _, err := readPkgTree(filepath.Join(tree, "manifest.json"), "npm", false); err == nil || !strings.Contains(err.Error(), "not a npm tree") {
		t.Errorf("a fake tree read as npm: %v", err)
	}
}
