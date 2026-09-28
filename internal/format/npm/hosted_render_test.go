package npm

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jonhicks/kissmirror/internal/hosted"
	"github.com/jonhicks/kissmirror/internal/index"
	"github.com/jonhicks/kissmirror/internal/store"
)

// row is an index row of a hosted version as Publish writes it.
func row(name, version, summary string) index.Row {
	return index.Row{Key: hosted.NPMKey(name, version), Version: version, SHA256: "s" + version, Summary: summary,
		PublishedAt: time.Date(2026, 9, 28, 10, 0, 0, 0, time.UTC)}
}

// A package is its versions in SemVer order and the tags that name one of
// them (Plan R rulings R6, R9): a row that is no tarball of its version is
// left out, and so is a tag that names no version; with no latest, latest
// is the highest release, else the highest prerelease.
func TestPackageOfRowsAndPointers(t *testing.T) {
	rows := []index.Row{
		row("@corp/lib", "1.10.0", "{}"), row("@corp/lib", "1.9.0", "{}"), row("@corp/lib", "2.0.0-rc.1", "{}"),
		{Key: "@corp/lib/-/other.tgz", Version: "3.0.0"},
		{Key: hosted.NPMKey("@corp/lib", "v4.0.0"), Version: "v4.0.0"},
	}
	ptrs := []index.Pointer{{Name: "next", Target: "2.0.0-rc.1"}, {Name: "gone", Target: "0.1.0"}}
	p := packageOf("@corp/lib", rows, ptrs, nil)
	var vs []string
	for _, r := range p.versions {
		vs = append(vs, r.Version)
	}
	if strings.Join(vs, " ") != "1.9.0 1.10.0 2.0.0-rc.1" {
		t.Errorf("versions %v", vs)
	}
	if len(p.tags) != 2 || p.tags["latest"] != "1.10.0" || p.tags["next"] != "2.0.0-rc.1" {
		t.Errorf("tags %v", p.tags)
	}
	pre := packageOf("x", []index.Row{row("x", "1.0.0-a", "{}"), row("x", "1.0.0-b", "{}")}, nil, nil)
	if pre.tags["latest"] != "1.0.0-b" {
		t.Errorf("tags %v", pre.tags)
	}
	// The _rev follows the versions, their states and the tags, nothing else.
	rev := p.rev()
	if !strings.HasPrefix(rev, "1-") || len(rev) != 34 || packageOf("@corp/lib", rows, ptrs, nil).rev() != rev {
		t.Errorf("rev %q", rev)
	}
	rows[0].State, rows[0].StateReason = store.StateDeprecated, "old"
	if packageOf("@corp/lib", rows, ptrs, nil).rev() == rev {
		t.Error("a deprecation did not change the rev")
	}
	if d := packageOf("@corp/lib", rows, ptrs, nil).deprecations(); d["1.10.0"] != "old" || d["1.9.0"] != "" || len(d) != 3 {
		t.Errorf("deprecations %v", d)
	}
}

// A version whose summary does not render is left out, and said, and no
// tag names it; the rest of the packument is served, with its spans (Plan R
// ruling R6).
func TestAVersionThatDoesNotRenderIsLeftOut(t *testing.T) {
	var skipped []string
	p := packageOf("x", []index.Row{row("x", "1.0.0", `{"name":"x","version":"1.0.0","dist":{"shasum":"a"}}`), row("x", "1.1.0", `not json`),
		row("x", "1.2.0", `[]`)}, []index.Pointer{{Name: "latest", Target: "1.1.0"}}, func(v string) { skipped = append(skipped, v) })
	d, err := buildPackument(p, false, time.Time{}, []byte(`"# x"`))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(skipped, " ") != "1.1.0 1.2.0" || d.bases != 1 || len(d.versions) != 1 {
		t.Fatalf("skipped %v, %d bases, %v", skipped, d.bases, d.versions)
	}
	body := string(expand(d.body, base))
	if !strings.Contains(body, `"readme":"# x"`) || !strings.Contains(body, `"tarball":"`+base+`/x/-/x-1.0.0.tgz"`) {
		t.Errorf("%s", body)
	}
	if got, _ := versionOf(d, "latest"); !strings.Contains(string(got), `"version":"1.0.0"`) {
		t.Errorf("latest is %s", got)
	}
}

// One render per package, variant and generation, however many requests
// ask at once (Plan Q ruling Q35); the next change of the package renders
// it again.
func TestHostedPackumentsRenderOncePerGeneration(t *testing.T) {
	g := newHostedNPM(t)
	g.publish("demo", "1.0.0", "latest")
	var reads atomic.Int32
	gate := make(chan struct{})
	g.hook.rows = func(ctx context.Context, repo, pkg string) ([]index.Row, error) {
		reads.Add(1)
		<-gate
		return g.svc.Rows(ctx, repo, pkg)
	}
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			resp, text := g.get("/npm-local/demo")
			if resp.StatusCode != http.StatusOK || !strings.Contains(text, `"1.0.0"`) {
				t.Errorf("%d %s", resp.StatusCode, text)
			}
		}()
	}
	time.Sleep(100 * time.Millisecond)
	close(gate)
	wg.Wait()
	if reads.Load() != 1 {
		t.Fatalf("%d renders", reads.Load())
	}
	g.get("/npm-local/demo")
	g.publish("demo", "1.1.0", "latest")
	if _, text := g.get("/npm-local/demo"); !strings.Contains(text, `"1.1.0"`) || reads.Load() != 2 {
		t.Fatalf("after a publish: %d renders, %s", reads.Load(), text)
	}
}

// A package of more than 10,000 versions, or whose packument is larger than
// the cap, is a 500 cached under its generation and said once (Plan R
// ruling R6): a packument that misses versions is never served. A render
// that panics is a 500 for everyone waiting, logged, and not cached.
func TestHostedPackumentFailures(t *testing.T) {
	g := newHostedNPM(t)
	g.publish("demo", "1.0.0", "latest")
	var reads atomic.Int32
	g.hook.rows = func(ctx context.Context, repo, pkg string) ([]index.Row, error) {
		reads.Add(1)
		return nil, hosted.ErrTooManyFiles
	}
	for i := 0; i < 2; i++ {
		resp, text := g.get("/npm-local/demo")
		g.want(resp, text, http.StatusInternalServerError, "more than 10,000 versions")
	}
	if reads.Load() != 1 || strings.Count(g.log.String(), "hosted packument not served") != 1 {
		t.Fatalf("%d reads\n%s", reads.Load(), g.log.String())
	}

	g.hook.rows = nil
	g.publish("demo", "1.1.0", "latest")
	defer func(m int) { maxDocument = m }(maxDocument)
	maxDocument = 200
	resp, text := g.get("/npm-local/demo")
	g.want(resp, text, http.StatusInternalServerError, "larger than")
	maxDocument = 64 << 20
	resp, text = g.get("/npm-local/demo")
	g.want(resp, text, http.StatusInternalServerError, "larger than")

	g.publish("demo", "1.2.0", "latest")
	g.hook.rows = func(context.Context, string, string) ([]index.Row, error) { panic("boom") }
	resp, text = g.get("/npm-local/demo")
	g.want(resp, text, http.StatusInternalServerError, "could not be read")
	if !strings.Contains(g.log.String(), "render panicked") {
		t.Fatal(g.log.String())
	}
	g.hook.rows = nil
	resp, text = g.get("/npm-local/demo")
	g.want(resp, text, http.StatusOK, "")
}

// A packument cached before the hosted part of the index went stale is not
// served while it is (Plan Q final review I2): 503, as a render would be.
func TestHostedPackumentsWaitForTheIndex(t *testing.T) {
	g := newHostedNPM(t)
	g.publish("demo", "1.0.0", "latest")
	g.get("/npm-local/demo")
	g.ix.unready.Store(true)
	for _, p := range []string{"/npm-local/demo", "/npm-local/demo/1.0.0", "/npm-local/-/package/demo/dist-tags"} {
		resp, text := g.get(p)
		g.want(resp, text, http.StatusServiceUnavailable, "being built")
	}
	// The tarball is the store's, and served.
	resp, text := g.get("/npm-local/demo/-/demo-1.0.0.tgz")
	g.want(resp, text, http.StatusOK, "")
}

// A packument render allocates about what it serves, and a packument past
// maxDocument is refused before it is built (Plan R ruling R34, review 1
// I1): 3,000 versions of 60 KiB each once allocated 1.2 GiB to refuse 180
// MiB. The size is counted first, a version at a time, and the body is
// built once in a buffer of its size.
func TestAPackumentRenderIsBoundedByItsSize(t *testing.T) {
	desc := strings.Repeat("d", 60<<10)
	rows := make([]index.Row, 3000)
	for i := range rows {
		v := fmt.Sprintf("1.0.%d", i)
		rows[i] = row("big", v, `{"name":"big","version":"`+v+`","description":"`+desc+`","dist":{"shasum":"a"}}`)
	}
	p := packageOf("big", rows, nil, nil)
	var err error
	n := allocated(func() { _, err = buildPackument(p, false, time.Time{}, nil) })
	if !errors.Is(err, errTooLarge) {
		t.Fatalf("err %v", err)
	}
	t.Logf("the refused full packument allocated %d KiB", n>>10)
	if n > 8<<20 {
		t.Errorf("the refused render allocated %d MiB", n>>20)
	}
	// The abbreviated packument leaves the descriptions out: it is served,
	// and allocated about its size once.
	var d *rendered
	n = allocated(func() { d, err = buildPackument(p, true, time.Time{}, nil) })
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("the abbreviated packument of %d KiB allocated %d KiB", len(d.body)>>10, n>>10)
	if n > uint64(len(d.body))+8<<20 || cap(d.body) != len(d.body) {
		t.Errorf("an abbreviated packument of %d KiB allocated %d KiB (cap %d)", len(d.body)>>10, n>>10, cap(d.body))
	}
	// The spans and the body are those of a render that appends.
	for _, v := range []string{"1.0.0", "1.0.2999"} {
		s := d.versions[v]
		if !strings.HasPrefix(string(d.body[s.start:s.end]), `{"name":"big","version":"`+v+`"`) {
			t.Errorf("span of %s: %.60s", v, d.body[s.start:s.end])
		}
	}
}
