package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func smallTree(t *testing.T, dir string, small, large int) *manifest {
	t.Helper()
	m := &manifest{V: manifestVersion, Seed: 7,
		Small: classSpec{Count: small, Size: 1024}, Large: classSpec{Count: large, Size: 4096}}
	for i := range small {
		m.Files = append(m.Files, seedie{Path: fmt.Sprintf("small/%06d.bin", i), Size: 1024, Class: classSmall})
	}
	for i := range large {
		m.Files = append(m.Files, seedie{Path: fmt.Sprintf("large/%04d.bin", i), Size: 4096, Class: classLarge})
	}
	if err := generate(dir, m, io.Discard); err != nil {
		t.Fatal(err)
	}
	if err := writeManifest(dir, m); err != nil {
		t.Fatal(err)
	}
	return m
}

// TestGenerateIsDeterministic: the same seed gives the same tree, and two
// files of the same size hold different bytes (the path is part of the seed,
// so a deduplicating filesystem cannot flatter the figure).
func TestGenerateIsDeterministic(t *testing.T) {
	a, b := t.TempDir(), t.TempDir()
	smallTree(t, a, 3, 1)
	smallTree(t, b, 3, 1)
	first, err := os.ReadFile(filepath.Join(a, "small", "000000.bin"))
	if err != nil {
		t.Fatal(err)
	}
	again, err := os.ReadFile(filepath.Join(b, "small", "000000.bin"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(first, again) {
		t.Error("the same seed produced different bytes")
	}
	other, err := os.ReadFile(filepath.Join(a, "small", "000001.bin"))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(first, other) {
		t.Error("two files of the same size hold the same bytes")
	}
	if len(first) != 1024 {
		t.Errorf("file is %d bytes, want 1024", len(first))
	}
}

// A file that is already there with the right size is not rewritten: that is
// what makes a second seed on a live bench free.
func TestGenerateSkipsWhatIsThere(t *testing.T) {
	dir := t.TempDir()
	smallTree(t, dir, 2, 0)
	p := filepath.Join(dir, "small", "000000.bin")
	st, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	before := st.ModTime()
	smallTree(t, dir, 2, 0)
	st, err = os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	if !st.ModTime().Equal(before) {
		t.Error("an existing file of the right size was rewritten")
	}
}

func TestManifestRoundTrip(t *testing.T) {
	dir := t.TempDir()
	m := smallTree(t, dir, 4, 2)
	back, err := readManifest(filepath.Join(dir, "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	if len(back.Files) != len(m.Files) || back.Seed != m.Seed || back.Large.Size != m.Large.Size {
		t.Fatalf("manifest round trip lost something: %+v", back)
	}
	pools := back.byClass()
	if len(pools[classSmall]) != 4 || len(pools[classLarge]) != 2 {
		t.Fatalf("pools = %d small, %d large", len(pools[classSmall]), len(pools[classLarge]))
	}
	// A manifest from another version is refused rather than guessed at.
	bad := filepath.Join(dir, "bad.json")
	if err := os.WriteFile(bad, []byte(`{"v":99,"files":[{"path":"a","size":1,"class":"small"}]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := readManifest(bad); err == nil {
		t.Error("a manifest of an unknown version was accepted")
	}
}

// fakeMirror is a caching proxy in a dozen lines: it answers from the tree
// server and labels the answer the way KissMirror does. It is what the fill
// phase's own checks are tested against — the real thing is the integration
// test's job.
type fakeMirror struct {
	upstream   string
	alwaysMiss bool

	mu   sync.Mutex
	seen map[string]bool
}

func (f *fakeMirror) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	key := strings.TrimPrefix(r.URL.Path, "/")
	f.mu.Lock()
	first := !f.seen[key]
	f.seen[key] = true
	f.mu.Unlock()
	state := "hit"
	if first || f.alwaysMiss {
		state = "miss"
	}
	resp, err := http.Get(f.upstream + key)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()
	w.Header().Set(cacheHeader, state)
	w.Header().Set("Content-Length", resp.Header.Get("Content-Length"))
	w.WriteHeader(resp.StatusCode)
	if r.Method != http.MethodHead {
		io.Copy(w, resp.Body)
	}
}

func TestFillChecksTheCache(t *testing.T) {
	dir := t.TempDir()
	m := smallTree(t, dir, 6, 2)
	srv, addr, err := serveTree(dir, "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()

	good := httptest.NewServer(&fakeMirror{upstream: "http://" + addr + "/", seen: map[string]bool{}})
	defer good.Close()
	rep, err := fill(context.Background(), good.URL+"/", m, 4, 3, 30*time.Second, false, io.Discard)
	if err != nil {
		t.Fatalf("fill against a mirror that caches: %v", err)
	}
	if rep.Misses != len(m.Files) || rep.Hits != 0 {
		t.Errorf("fill = %d misses, %d hits, want %d misses", rep.Misses, rep.Hits, len(m.Files))
	}
	if rep.Verified != 3+2 { // the small sample plus every large file, by HEAD
		t.Errorf("verified %d files, want 5", rep.Verified)
	}
	if rep.Bytes != m.bytes() {
		t.Errorf("filled %d bytes, want %d", rep.Bytes, m.bytes())
	}

	// A mirror that never caches must fail the sample check: without it the
	// bench would measure the upstream through a proxy and call it a hit rate.
	// The settle window is shortened so that the refusal is immediate.
	defer func(d time.Duration) { cacheSettle = d }(cacheSettle)
	cacheSettle = 50 * time.Millisecond
	bad := httptest.NewServer(&fakeMirror{upstream: "http://" + addr + "/", alwaysMiss: true, seen: map[string]bool{}})
	defer bad.Close()
	if _, err := fill(context.Background(), bad.URL+"/", m, 2, 2, 30*time.Second, false, io.Discard); err == nil {
		t.Error("a mirror that answered every request with a miss was accepted")
	}
}

func TestSampleOf(t *testing.T) {
	files := make([]seedie, 100)
	for i := range files {
		files[i] = seedie{Path: fmt.Sprintf("small/%06d.bin", i)}
	}
	got := sampleOf(files, 5)
	if len(got) != 5 {
		t.Fatalf("sampleOf(100, 5) took %d", len(got))
	}
	if got[0].Path == got[1].Path {
		t.Error("the sample is not spread over the tree")
	}
	if n := len(sampleOf(files[:3], 10)); n != 3 {
		t.Errorf("sampleOf(3, 10) took %d, want 3", n)
	}
	if sampleOf(nil, 3) != nil || sampleOf(files, 0) != nil {
		t.Error("an empty sample must be nil")
	}
}

func TestResultsMarkdown(t *testing.T) {
	r := &results{
		V: resultsVersion, Phase: "run", Label: "http", Mirror: "http://host:8080/bench/",
		StartedAt: time.Unix(0, 0).UTC(), Seconds: 10, Clients: 4, Mix: mix{Small: 90, Large: 10},
		Small: classSpec{Count: 10, Size: 4096}, Large: classSpec{Count: 2, Size: 1 << 20},
		Classes: map[string]*classResult{
			classSmall: {Clients: 3, Requests: 900, Bytes: 900 * 4096, RequestsPerSecond: 90, BytesPerSecond: 368640, P50Seconds: 0.001},
			classLarge: {Clients: 1, Requests: 100, Bytes: 100 << 20, RequestsPerSecond: 10, BytesPerSecond: 10 << 20, P50Seconds: 0.1, Cut: 1},
		},
		Total:         &classResult{Clients: 4, Requests: 1000, Bytes: 900*4096 + 100<<20, Cut: 1},
		MetricsTotals: map[string]float64{"kissmirror_client_requests_total": 1000, "kissmirror_client_response_bytes_total": 1},
		MetricsDelta:  []sample{{Series: `kissmirror_client_requests_total{repo="bench"}`, Value: 1000}},
	}
	md := r.Markdown()
	for _, want := range []string{
		"| class | clients | requests |", "| small | 3 |", "| large | 1 |", "**total**",
		"by client**: 3 loop on small files, 1 on large", "cut there",
		"http://host:8080/bench/", "kissmirror_client_requests_total",
	} {
		if !strings.Contains(md, want) {
			t.Errorf("the table does not hold %q:\n%s", want, md)
		}
	}
}
