package pypi

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zone33hq/kissmirror/internal/auth"
	"github.com/zone33hq/kissmirror/internal/authz"
	"github.com/zone33hq/kissmirror/internal/cache"
	"github.com/zone33hq/kissmirror/internal/config"
	"github.com/zone33hq/kissmirror/internal/format"
	"github.com/zone33hq/kissmirror/internal/hosted"
	"github.com/zone33hq/kissmirror/internal/index"
	"github.com/zone33hq/kissmirror/internal/metrics"
	"github.com/zone33hq/kissmirror/internal/store"
)

// hostedAuditor records the audit records of the hosted service; down makes
// every write fail, as a broken audit log does.
type hostedAuditor struct {
	mu    sync.Mutex
	calls []string // "action result key: reason"
	down  bool
}

func (a *hostedAuditor) Audit(_ context.Context, _ authz.Caller, action, _, key, result string, detail map[string]any) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.down {
		return authz.ErrAuditUnavailable
	}
	line := action + " " + result + " " + key
	if reason, ok := detail["reason"]; ok {
		line += fmt.Sprintf(": %v", reason)
	}
	a.calls = append(a.calls, line)
	return nil
}

func (a *hostedAuditor) setDown(down bool) {
	a.mu.Lock()
	a.down = down
	a.mu.Unlock()
}

// take returns the records written since the last take.
func (a *hostedAuditor) take() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := a.calls
	a.calls = nil
	return out
}

// spaceStore is the real store with a disk usage the test sets.
type spaceStore struct {
	*store.FS
	mu   sync.Mutex
	free uint64
}

func (s *spaceStore) DiskUsage(context.Context) (store.Usage, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return store.Usage{FreeBytes: s.free, TotalBytes: 1 << 40}, nil
}

func (s *spaceStore) setFree(free uint64) {
	s.mu.Lock()
	s.free = free
	s.mu.Unlock()
}

// switchIndex lets a test say that the index is being built, or make some
// of its writes fail.
type switchIndex struct {
	*index.Index
	mu      sync.Mutex
	unready bool
	failing map[string]bool // "upsert", "delete", "tombstone"
}

func (x *switchIndex) Ready() bool {
	x.mu.Lock()
	defer x.mu.Unlock()
	return !x.unready && x.Index.Ready()
}

func (x *switchIndex) set(unready bool) {
	x.mu.Lock()
	x.unready = unready
	x.mu.Unlock()
}

// fail makes the index's writes of those kinds fail; none, they work again.
func (x *switchIndex) fail(ops ...string) {
	x.mu.Lock()
	defer x.mu.Unlock()
	x.failing = map[string]bool{}
	for _, op := range ops {
		x.failing[op] = true
	}
}

func (x *switchIndex) writeErr(op string) error {
	x.mu.Lock()
	defer x.mu.Unlock()
	if x.failing[op] {
		return errors.New("index: disk I/O error")
	}
	return nil
}

func (x *switchIndex) Upsert(row index.Row) error {
	if err := x.writeErr("upsert"); err != nil {
		return err
	}
	return x.Index.Upsert(row)
}

func (x *switchIndex) Delete(repo, upstream, key string) error {
	if err := x.writeErr("delete"); err != nil {
		return err
	}
	return x.Index.Delete(repo, upstream, key)
}

func (x *switchIndex) PutTombstone(t index.Tombstone) error {
	if err := x.writeErr("tombstone"); err != nil {
		return err
	}
	return x.Index.PutTombstone(t)
}

// hostedPyPI is a hosted pypi repo "libs" over a real engine, store, index
// and hosted service, behind a front server that mounts it as the server
// does and puts a caller in the context as admission does: the header
// X-Test-Caller names it, "anonymous" for none, a service account by
// default.
type hostedPyPI struct {
	t       testing.TB
	repo    *config.Repo
	st      *spaceStore
	ix      *switchIndex
	eng     *cache.Engine
	svc     *hosted.Service
	audit   *hostedAuditor
	reg     *metrics.Registry
	f       *Format
	handler *hostedHandler
	front   *httptest.Server
	log     syncLog
}

type syncLog struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncLog) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncLog) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func newHostedPyPI(t testing.TB, mods ...func(*config.Repo)) *hostedPyPI {
	t.Helper()
	dir := t.TempDir()
	fs, err := store.OpenFS(dir, store.FSOptions{AllowCaseInsensitive: true})
	if err != nil {
		t.Fatal(err)
	}
	ix, err := index.Open(filepath.Join(dir, index.FileName))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ix.Rebuild(context.Background(), fs, time.Now()); err != nil {
		t.Fatal(err)
	}
	g := &hostedPyPI{t: t, st: &spaceStore{FS: fs, free: 1 << 39}, ix: &switchIndex{Index: ix}, audit: &hostedAuditor{}, reg: metrics.NewRegistry()}
	g.repo = &config.Repo{Name: "libs", Type: config.TypeHosted, Format: config.FormatPyPI, MaxUpload: 4 << 20}
	for _, m := range mods {
		m(g.repo)
	}
	cfg := &config.Config{Repos: []*config.Repo{g.repo}}
	cfg.Cleanup.MinFree = config.MinFree{Bytes: 1 << 20}
	g.eng, err = cache.New(cache.Options{
		Config: cfg, Store: g.st, Index: g.ix, Registry: g.reg, Tallies: metrics.NewTallies(), Events: metrics.NewEvents(),
	})
	if err != nil {
		t.Fatal(err)
	}
	g.svc, err = hosted.New(hosted.Deps{Config: cfg, Store: g.st, Index: g.ix, Engine: g.eng, Audit: g.audit, Metrics: g.reg})
	if err != nil {
		t.Fatal(err)
	}
	g.f = New(format.Deps{Engine: g.eng, Index: g.ix, Hosted: g.svc, Logger: slog.New(slog.NewTextHandler(&g.log, nil))})
	g.handler = g.f.Handler(g.repo).(*hostedHandler)
	g.front = httptest.NewServer(withTestCaller(http.StripPrefix("/libs", g.handler)))
	t.Cleanup(func() {
		g.front.Close()
		g.eng.Close()
		ix.Close()
		fs.Close()
	})
	return g
}

func withTestCaller(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := auth.Principal{Name: "ci-bot", Kind: auth.KindServiceAccount, TokenID: "tok1"}
		switch name := r.Header.Get("X-Test-Caller"); name {
		case "":
		case "anonymous":
			p = auth.Anonymous
		default:
			p = auth.Principal{Name: name, Kind: auth.KindUser}
		}
		h.ServeHTTP(w, r.WithContext(authz.WithCaller(r.Context(), authz.Caller{Principal: p, Via: "http", IP: "10.0.0.9"})))
	})
}

// do sends one request with a body (nil for none) and headers in pairs.
func (g *hostedPyPI) do(method, path string, body io.Reader, header ...string) (*http.Response, string) {
	g.t.Helper()
	req, err := http.NewRequest(method, g.front.URL+path, body)
	if err != nil {
		g.t.Fatal(err)
	}
	for i := 0; i+1 < len(header); i += 2 {
		req.Header.Set(header[i], header[i+1])
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		g.t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, string(b)
}

func (g *hostedPyPI) get(path string, header ...string) (*http.Response, string) {
	g.t.Helper()
	return g.do(http.MethodGet, path, nil, header...)
}

// post sends an upload form.
func (g *hostedPyPI) post(path, ct string, body []byte, header ...string) (*http.Response, string) {
	g.t.Helper()
	return g.do(http.MethodPost, path, bytes.NewReader(body), append([]string{"Content-Type", ct}, header...)...)
}

// upload sends the form of one file as twine does: the fields, then the
// file, last.
func (g *hostedPyPI) upload(filename string, file []byte, fields ...formField) (*http.Response, string) {
	g.t.Helper()
	ct, body := buildForm(g.t, append(fields, formField{name: "content", value: string(file), file: filename})...)
	return g.post("/libs/", ct, body)
}

func (g *hostedPyPI) want(resp *http.Response, body string, status int) {
	g.t.Helper()
	if resp.StatusCode != status {
		g.t.Fatalf("%s %s: status %d, want %d (%q)\n%s", resp.Request.Method, resp.Request.URL.Path, resp.StatusCode, status, body, g.log.String())
	}
}

// uploads is the kissmirror_hosted_uploads_total of one result.
func (g *hostedPyPI) uploads(result string) int {
	var b bytes.Buffer
	g.reg.WriteText(&b)
	m := regexp.MustCompile(`kissmirror_hosted_uploads_total\{repo="libs",result="` + result + `"\} (\d+)`).FindStringSubmatch(b.String())
	if m == nil {
		g.t.Fatalf("no %s series in\n%s", result, b.String())
	}
	n, _ := strconv.Atoi(m[1])
	return n
}

// uploadFields are the fields twine sends for a file: the project and
// version as the form spells them, the file's kind and its sha256.
func uploadFields(name, version, filetype string, file []byte, extra ...formField) []formField {
	sum := sha256.Sum256(file)
	return append([]formField{
		{name: ":action", value: "file_upload"},
		{name: "protocol_version", value: "1"},
		{name: "metadata_version", value: "2.1"},
		{name: "name", value: name},
		{name: "version", value: version},
		{name: "filetype", value: filetype},
		{name: "pyversion", value: "source"},
		{name: "md5_digest", value: "ignored"},
		{name: "sha256_digest", value: hex.EncodeToString(sum[:])},
		{name: "description", value: strings.Repeat("A long README. ", 5000)},
	}, extra...)
}

// sdist is a source distribution: a .tar.gz with its PKG-INFO, which the
// upload never opens (Plan Q ruling Q10).
func sdist(t testing.TB, dir, pkgInfo string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(zw)
	for name, body := range map[string]string{dir + "/PKG-INFO": pkgInfo, dir + "/setup.py": "from setuptools import setup\nsetup()\n"} {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(body)), ModTime: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}); err != nil {
			t.Fatal(err)
		}
		io.WriteString(tw, body)
	}
	tw.Close()
	zw.Close()
	return buf.Bytes()
}

const zopeWheelName = "zope.interface-7.0.1-cp312-cp312-macosx_11_0_arm64.whl"

func sha256Hex(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

// A wheel and an sdist go up as twine sends them and come back as pip and
// uv read them: the PEP 503 page and the PEP 691 JSON page list both with
// their sha256, the wheel's Requires-Python and core metadata hash from its
// METADATA, the sdist's from the form; the file downloads as it was sent,
// and the wheel's .metadata is the METADATA whose sha256 the page
// advertises (hosted spec §8.2, Plan Q rulings Q9, Q11, Q20, Q21).
func TestHostedPyPIRoundTrip(t *testing.T) {
	g := newHostedPyPI(t)
	wheel, _ := zopeWheel(t, zopeMetadata)
	resp, body := g.upload(zopeWheelName, wheel, uploadFields("Zope.Interface", "7.0.1", "bdist_wheel", wheel,
		formField{name: "requires_python", value: "ignored for a wheel"})...)
	g.want(resp, body, http.StatusOK)
	if body != "OK\n" || resp.Header.Get("ETag") != `"`+sha256Hex(wheel)+`"` {
		t.Fatalf("publish: %q %v", body, resp.Header)
	}
	src := sdist(t, "zope_interface-7.0.1", "Metadata-Version: 2.1\nName: zope.interface\nVersion: 7.0.1\n")
	resp, body = g.upload("zope_interface-7.0.1.tar.gz", src, uploadFields("zope-interface", "7.0.1", "sdist", src,
		formField{name: "requires_python", value: ">=3.8"})...)
	g.want(resp, body, http.StatusOK)
	// And a second version, from the legacy URL some clients default to.
	src2 := sdist(t, "zope_interface-7.1", "Metadata-Version: 2.1\nName: zope.interface\nVersion: 7.1\n")
	ct, form := buildForm(t, append(uploadFields("zope.interface", "7.1", "sdist", src2),
		formField{name: "content", value: string(src2), file: "zope_interface-7.1.tar.gz"})...)
	resp, body = g.post("/libs/legacy/", ct, form)
	g.want(resp, body, http.StatusOK)

	// The root listing.
	resp, body = g.get("/libs/simple/")
	g.want(resp, body, http.StatusOK)
	if !strings.Contains(body, `<a href="zope-interface/">zope-interface</a>`) || resp.Header.Get("Cache-Control") != "no-cache" {
		t.Fatalf("root: %q %v", body, resp.Header)
	}
	resp, body = g.get("/libs/simple/", "Accept", mediaJSON)
	if resp.Header.Get("Content-Type") != mediaJSON || !strings.Contains(body, `"projects":[{"name":"zope-interface"}]`) {
		t.Fatalf("root JSON: %q", body)
	}

	// A project page under another spelling moves to the normalised one.
	resp, _ = g.do(http.MethodGet, "/libs/simple/Zope.Interface/", nil)
	if resp.Request.URL.Path != "/libs/simple/zope-interface/" {
		t.Fatalf("redirected to %s", resp.Request.URL.Path)
	}

	// The PEP 503 page.
	resp, body = g.get("/libs/simple/zope-interface/")
	g.want(resp, body, http.StatusOK)
	metaSum := sha256Hex([]byte(zopeMetadata))
	wheelLink := `<a href="../../files/_hosted/zope-interface/` + zopeWheelName + `#sha256=` + sha256Hex(wheel) +
		`" data-requires-python="&gt;=3.8, !=3.9.0" data-core-metadata="sha256=` + metaSum + `" data-dist-info-metadata="sha256=` + metaSum + `">`
	sdistLink := `<a href="../../files/_hosted/zope-interface/zope_interface-7.0.1.tar.gz#sha256=` + sha256Hex(src) + `" data-requires-python="&gt;=3.8">`
	if !strings.Contains(body, wheelLink) || !strings.Contains(body, sdistLink) || strings.Count(body, "<a ") != 3 {
		t.Fatalf("page:\n%s\nwant\n%s\n%s", body, wheelLink, sdistLink)
	}
	etag := resp.Header.Get("ETag")
	if !regexp.MustCompile(`^W/"g\d+-html"$`).MatchString(etag) || resp.Header.Get("Cache-Control") != "no-cache" ||
		resp.Header.Get("Vary") != "Accept" || resp.Header.Get(cache.CacheHeader) != "hit" {
		t.Fatalf("page headers %v", resp.Header)
	}
	resp, _ = g.get("/libs/simple/zope-interface/", "If-None-Match", etag)
	g.want(resp, "", http.StatusNotModified)

	// The PEP 691 JSON page, with PEP 700's versions, sizes and times.
	resp, body = g.get("/libs/simple/zope-interface/", "Accept", mediaJSON)
	g.want(resp, body, http.StatusOK)
	var doc struct {
		Meta     map[string]string `json:"meta"`
		Name     string            `json:"name"`
		Versions []string          `json:"versions"`
		Files    []struct {
			Filename     string            `json:"filename"`
			URL          string            `json:"url"`
			Hashes       map[string]string `json:"hashes"`
			Requires     string            `json:"requires-python"`
			CoreMetadata any               `json:"core-metadata"`
			Yanked       any               `json:"yanked"`
			Size         int64             `json:"size"`
			UploadTime   string            `json:"upload-time"`
		} `json:"files"`
	}
	if err := json.Unmarshal([]byte(body), &doc); err != nil {
		t.Fatal(err)
	}
	if doc.Meta["api-version"] != "1.1" || doc.Name != "zope-interface" || strings.Join(doc.Versions, " ") != "7.0.1 7.1" || len(doc.Files) != 3 {
		t.Fatalf("JSON page %+v", doc)
	}
	w := doc.Files[0] // "zope.interface-…" before "zope_interface-…"
	if w.Filename != zopeWheelName || w.Hashes["sha256"] != sha256Hex(wheel) || w.Requires != ">=3.8, !=3.9.0" ||
		w.Size != int64(len(wheel)) || w.Yanked != nil || !strings.HasPrefix(w.URL, "../../files/_hosted/zope-interface/") {
		t.Fatalf("wheel entry %+v", w)
	}
	if cm, _ := w.CoreMetadata.(map[string]any); cm["sha256"] != metaSum {
		t.Fatalf("core-metadata %v", w.CoreMetadata)
	}
	if _, err := time.Parse(time.RFC3339Nano, w.UploadTime); err != nil {
		t.Errorf("upload-time %q: %v", w.UploadTime, err)
	}
	if doc.Files[1].CoreMetadata != nil || doc.Files[1].Requires != ">=3.8" {
		t.Errorf("sdist entry %+v", doc.Files[1])
	}
	if jetag := resp.Header.Get("ETag"); jetag == etag || !strings.HasSuffix(jetag, `-json"`) {
		t.Errorf("JSON ETag %q beside %q", jetag, etag)
	}

	// The file, as it was sent, in a sandbox.
	resp, body = g.get("/libs/files/_hosted/zope-interface/" + zopeWheelName)
	g.want(resp, body, http.StatusOK)
	if body != string(wheel) || resp.Header.Get("Content-Security-Policy") != hostedFileCSP || resp.Header.Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("file: %d bytes, %v", len(body), resp.Header)
	}

	// Its core metadata, whose sha256 is the page's.
	resp, body = g.get("/libs/files/_hosted/zope-interface/" + zopeWheelName + ".metadata")
	g.want(resp, body, http.StatusOK)
	if body != zopeMetadata || sha256Hex([]byte(body)) != metaSum || resp.Header.Get("ETag") != `"`+metaSum+`"` ||
		resp.Header.Get("Content-Security-Policy") != hostedFileCSP {
		t.Fatalf(".metadata: %q %v", body, resp.Header)
	}
	resp, _ = g.get("/libs/files/_hosted/zope-interface/"+zopeWheelName+".metadata", "If-None-Match", `"`+metaSum+`"`)
	g.want(resp, "", http.StatusNotModified)
	resp, body = g.do(http.MethodHead, "/libs/files/_hosted/zope-interface/"+zopeWheelName+".metadata", nil)
	if resp.StatusCode != http.StatusOK || body != "" || resp.ContentLength != int64(len(zopeMetadata)) {
		t.Fatalf("HEAD .metadata: %d %d", resp.StatusCode, resp.ContentLength)
	}
	// An sdist has none, and a file that is not there neither.
	for _, p := range []string{"zope_interface-7.0.1.tar.gz.metadata", "nothing-1.0-py3-none-any.whl.metadata", "nothing-1.0.tar.gz"} {
		resp, body = g.get("/libs/files/_hosted/zope-interface/" + p)
		g.want(resp, body, http.StatusNotFound)
	}
	// Only the hosted slot, and normalised projects, name files.
	for _, p := range []string{"/libs/files/pypi.org/zope-interface/" + zopeWheelName, "/libs/files/_hosted/Zope.Interface/" + zopeWheelName} {
		resp, body = g.get(p)
		g.want(resp, body, http.StatusNotFound)
	}

	// Every publish was audited, once.
	if got := g.audit.take(); strings.Join(got, "|") != "publish ok files/zope-interface/"+zopeWheelName+
		"|publish ok files/zope-interface/zope_interface-7.0.1.tar.gz|publish ok files/zope-interface/zope_interface-7.1.tar.gz" {
		t.Errorf("audit %q", got)
	}
}

// A hosted page and the root listing show what writers uploaded: they run
// nothing, and a browser that opens them treats them as sandboxed, as it
// does a hosted file (Plan Q final review M4).
func TestHostedPyPIPagesAreSandboxed(t *testing.T) {
	g := newHostedPyPI(t)
	src := sdist(t, "demo-1.0", "Name: demo\n")
	resp, body := g.upload("demo-1.0.tar.gz", src, uploadFields("demo", "1.0", "sdist", src)...)
	g.want(resp, body, http.StatusOK)
	for _, path := range []string{"/libs/simple/demo/", "/libs/simple/"} {
		for _, accept := range []string{"", mediaJSON} {
			resp, body := g.get(path, "Accept", accept)
			g.want(resp, body, http.StatusOK)
			if csp := resp.Header.Get("Content-Security-Policy"); csp != "default-src 'none'; sandbox" || resp.Header.Get("X-Content-Type-Options") != "nosniff" {
				t.Errorf("%s (%q): CSP %q", path, accept, csp)
			}
		}
	}
}

// The page is rendered from the index, never from the sidecars (Plan Q
// ruling Q20): a sidecar that cannot be read does not stop the page. A
// change of the project renders it again, with a new ETag (Plan Q ruling
// Q21), and a yank shows on it with its reason, in both representations.
func TestHostedPyPIPageFollowsTheProject(t *testing.T) {
	g := newHostedPyPI(t)
	wheel, _ := zopeWheel(t, zopeMetadata)
	resp, body := g.upload(zopeWheelName, wheel, uploadFields("zope.interface", "7.0.1", "bdist_wheel", wheel)...)
	g.want(resp, body, http.StatusOK)
	resp, _ = g.get("/libs/simple/zope-interface/")
	first := resp.Header.Get("ETag")

	if err := g.svc.Yank(context.Background(), authz.Caller{Principal: auth.Principal{Name: "admin", Kind: auth.KindUser}},
		g.repo, "zope-interface==7.0.1", "broken on 3.13"); err != nil {
		t.Fatal(err)
	}
	resp, body = g.get("/libs/simple/zope-interface/", "If-None-Match", first)
	g.want(resp, body, http.StatusOK)
	if resp.Header.Get("ETag") == first || !strings.Contains(body, ` data-yanked="broken on 3.13"`) {
		t.Fatalf("after a yank: %v\n%s", resp.Header, body)
	}
	_, body = g.get("/libs/simple/zope-interface/", "Accept", mediaJSON)
	if !strings.Contains(body, `"yanked":"broken on 3.13"`) {
		t.Fatalf("JSON after a yank: %s", body)
	}
	// The listing follows the repo at once: a new project is on it.
	src := sdist(t, "demo-1.0", "Name: demo\n")
	_, body = g.get("/libs/simple/")
	if strings.Contains(body, "demo/") {
		t.Fatal(body)
	}
	resp, body = g.upload("demo-1.0.tar.gz", src, uploadFields("demo", "1.0", "sdist", src)...)
	g.want(resp, body, http.StatusOK)
	if _, body = g.get("/libs/simple/"); !strings.Contains(body, `<a href="demo/">demo</a>`) {
		t.Fatalf("listing after a publish: %s", body)
	}
	// A yanked file still downloads: pip installs a pinned yanked version.
	resp, body = g.get("/libs/files/_hosted/zope-interface/" + zopeWheelName)
	g.want(resp, body, http.StatusOK)

	// The sidecar breaks; the page does not read it.
	sidecar := filepath.Join(g.st.Root(), "meta", "libs", store.HostedUpstream, "files", "zope-interface", zopeWheelName+".json")
	if err := os.WriteFile(sidecar, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	g.f.pages = newPageCache(renderedPages) // nothing from before
	resp, body = g.get("/libs/simple/zope-interface/")
	g.want(resp, body, http.StatusOK)
	if !strings.Contains(body, zopeWheelName) {
		t.Fatalf("the page read the sidecar: %s", body)
	}
	// Its .metadata needs the sidecar: an unreadable one serves nothing.
	resp, body = g.get("/libs/files/_hosted/zope-interface/" + zopeWheelName + ".metadata")
	g.want(resp, body, http.StatusNotFound)
}

// The answers of an upload are PyPI.org's (Plan Q ruling Q9), and every
// refusal of a caller that passed admission is audited (hosted spec §14).
func TestHostedPyPIUploadAnswers(t *testing.T) {
	g := newHostedPyPI(t)
	admin := authz.Caller{Principal: auth.Principal{Name: "admin", Kind: auth.KindUser}}
	src := sdist(t, "demo-1.0", "Name: demo\n")
	fields := uploadFields("demo", "1.0", "sdist", src)
	resp, body := g.upload("demo-1.0.tar.gz", src, fields...)
	g.want(resp, body, http.StatusOK)

	// The same file again: a retried job.
	resp, body = g.upload("demo-1.0.tar.gz", src, fields...)
	g.want(resp, body, http.StatusOK)
	if !strings.HasPrefix(body, "OK") {
		t.Errorf("identical: %q", body)
	}
	// Other bytes under the name: twine --skip-existing recognises the text.
	other := sdist(t, "demo-1.0", "Name: demo\nSummary: other\n")
	resp, body = g.upload("demo-1.0.tar.gz", other, uploadFields("demo", "1.0", "sdist", other)...)
	g.want(resp, body, http.StatusBadRequest)
	if !strings.HasPrefix(body, "File already exists") {
		t.Errorf("exists: %q", body)
	}
	// Held: still PyPI's "File already exists", which twine recognises, not
	// the hold, which the upload could never have passed anyway (Plan Q
	// final review M3).
	if err := g.svc.Hold(context.Background(), admin, g.repo, "demo==1.0", "legal"); err != nil {
		t.Fatal(err)
	}
	resp, body = g.upload("demo-1.0.tar.gz", other, uploadFields("demo", "1.0", "sdist", other)...)
	g.want(resp, body, http.StatusBadRequest)
	if !strings.HasPrefix(body, "File already exists") {
		t.Errorf("held: %q", body)
	}
	if err := g.svc.Release(context.Background(), admin, g.repo, "demo==1.0"); err != nil {
		t.Fatal(err)
	}
	// Deleted: the name is never used again.
	if err := g.svc.Delete(context.Background(), admin, g.repo, "files/demo/demo-1.0.tar.gz", store.TombstoneDelete); err != nil {
		t.Fatal(err)
	}
	resp, body = g.upload("demo-1.0.tar.gz", src, fields...)
	g.want(resp, body, http.StatusBadRequest)
	if !strings.HasPrefix(body, "This filename has already been used") {
		t.Errorf("tombstone: %q", body)
	}
	got := g.audit.take()
	for _, want := range []string{
		"publish refused files/demo/demo-1.0.tar.gz: exists",
		"publish refused files/demo/demo-1.0.tar.gz: tombstone",
	} {
		if !slices.Contains(got, want) {
			t.Errorf("audit %q, want %q", got, want)
		}
	}
	if slices.Contains(got, "publish refused files/demo/demo-1.0.tar.gz: held") {
		t.Errorf("audit %q: other bytes over a held file are refused as existing", got)
	}
	// No credentials: 401, which the auth audit records, not this one.
	src2 := sdist(t, "demo-2.0", "Name: demo\n")
	ct, form := buildForm(t, append(uploadFields("demo", "2.0", "sdist", src2), formField{name: "content", value: string(src2), file: "demo-2.0.tar.gz"})...)
	resp, body = g.post("/libs/", ct, form, "X-Test-Caller", "anonymous")
	g.want(resp, body, http.StatusUnauthorized)
	// The audit log is down: nothing is stored.
	g.audit.take()
	g.audit.setDown(true)
	resp, body = g.post("/libs/", ct, form)
	g.want(resp, body, http.StatusServiceUnavailable)
	g.audit.setDown(false)
	// The disk is full.
	g.st.setFree(1)
	resp, body = g.post("/libs/", ct, form)
	g.want(resp, body, http.StatusInsufficientStorage)
	g.st.setFree(1 << 39)
	resp, body = g.post("/libs/", ct, form)
	g.want(resp, body, http.StatusOK)

	// Other methods and paths.
	for _, c := range []struct {
		method, path string
		status       int
	}{
		{http.MethodPut, "/libs/", http.StatusMethodNotAllowed},
		{http.MethodPatch, "/libs/files/_hosted/demo/demo-2.0.tar.gz", http.StatusMethodNotAllowed},
		{http.MethodDelete, "/libs/simple/demo/", http.StatusMethodNotAllowed},
		{http.MethodPost, "/libs/simple/", http.StatusMethodNotAllowed},
		{http.MethodGet, "/libs/", http.StatusNotFound},
		{http.MethodGet, "/libs/elsewhere", http.StatusNotFound},
	} {
		resp, body = g.do(c.method, c.path, nil)
		g.want(resp, body, c.status)
	}

	want := []string{
		"publish refused files/demo/demo-2.0.tar.gz: no space",
		"publish ok files/demo/demo-2.0.tar.gz",
	}
	got = g.audit.take()
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("audit\n got %q\nwant %q", got, want)
	}
}

// A read-only repo refuses an upload with 405 before it reads the form,
// audited and counted (hosted spec §4, §14).
func TestHostedPyPIReadOnly(t *testing.T) {
	g := newHostedPyPI(t, func(r *config.Repo) { r.ReadOnly = true })
	src := sdist(t, "demo-1.0", "Name: demo\n")
	resp, body := g.upload("demo-1.0.tar.gz", src, uploadFields("demo", "1.0", "sdist", src)...)
	g.want(resp, body, http.StatusMethodNotAllowed)
	if resp.Header.Get("Allow") != "GET, HEAD" {
		t.Errorf("Allow %q", resp.Header.Get("Allow"))
	}
	if got := g.audit.take(); strings.Join(got, "|") != "publish refused : read_only" || g.uploads("refused") != 1 {
		t.Errorf("audit %q, refused %v", got, g.uploads("refused"))
	}
}

// Every refusal of what the client sent is a 400 with its reason, without
// this package's "pypi: ", audited as a refused publish: before the file has
// a key through RefuseUpload, after through Publish (Plan Q rulings Q7, Q8,
// Q9). Nothing is stored.
func TestHostedPyPIRefusalsAreAudited(t *testing.T) {
	g := newHostedPyPI(t)
	wheel, _ := zopeWheel(t, zopeMetadata)
	good := uploadFields("zope.interface", "7.0.1", "bdist_wheel", wheel)
	replace := func(name, value string) []formField {
		out := []formField{}
		for _, f := range good {
			if f.name == name {
				if value == "" {
					continue
				}
				f.value = value
			}
			out = append(out, f)
		}
		return out
	}
	badWheel, _ := zopeWheel(t, strings.Replace(zopeMetadata, "Name: zope.interface", "Name: zope.other", 1))
	noMeta := buildZip(t, zipEntry{"zope/interface/__init__.py", "#\n"})
	const key = "files/zope-interface/" + zopeWheelName
	for _, c := range []struct {
		name   string
		ct     string // "" builds the form from fields, file and after
		body   string
		fields []formField
		file   string
		bytes  []byte
		after  []formField
		text   string // the answer's beginning
		audit  string
	}{
		{name: "not multipart", ct: "application/json", body: "{}",
			text: "the upload is not a multipart/form-data", audit: "publish refused : the upload is not a multipart/form-data"},
		{name: "no :action", fields: replace(":action", ""), file: zopeWheelName, bytes: wheel,
			text: "the form has no :action field", audit: "publish refused : the form has no :action field"},
		{name: "another :action", fields: replace(":action", "remove_pkg"), file: zopeWheelName, bytes: wheel,
			text: "the form's :action is not file_upload", audit: "publish refused : the form's :action is not file_upload"},
		{name: "no file", ct: "form", fields: good,
			text: "the form has no content part", audit: "publish refused : the form has no content part"},
		{name: "no distribution", fields: good, file: "zope.interface-7.0.1.exe", bytes: wheel,
			text: "not a wheel or sdist file name", audit: "publish refused zope.interface-7.0.1.exe: not a wheel or sdist file name"},
		{name: "path in the file name", fields: good, file: "../zope_interface-7.0.1.tar.gz", bytes: wheel,
			text: "not a wheel or sdist file name", audit: "publish refused ../zope_interface-7.0.1.tar.gz: not a wheel or sdist"},
		{name: "another project", fields: replace("name", "zope.component"), file: zopeWheelName, bytes: wheel,
			text: `the form's name "zope.component" is not the project`, audit: "publish refused " + key + `: pypi: the form's name`},
		{name: "no name", fields: replace("name", ""), file: zopeWheelName, bytes: wheel,
			text: "the form has no name field", audit: "publish refused " + key + ": pypi: the form has no name field"},
		{name: "another version", fields: replace("version", "7.0.2"), file: zopeWheelName, bytes: wheel,
			text: "the form's version 7.0.2 is not the version", audit: "publish refused " + key + ": pypi: the form's version"},
		{name: "no PEP 440 version", fields: replace("version", "seven"), file: zopeWheelName, bytes: wheel,
			text: `the form's version "seven" is not a PEP 440 version`, audit: "publish refused " + key + ": pypi: the form's version"},
		{name: "another filetype", fields: replace("filetype", "sdist"), file: zopeWheelName, bytes: wheel,
			text: `the form's filetype "sdist" is not the file's (bdist_wheel)`, audit: "publish refused " + key + ": pypi: the form's filetype"},
		{name: "another digest", fields: replace("sha256_digest", strings.Repeat("0", 64)), file: zopeWheelName, bytes: wheel,
			text: "the file's sha256 is " + sha256Hex(wheel), audit: "publish refused " + key + ": pypi: the file's sha256"},
		{name: "METADATA of another project", fields: replace("sha256_digest", sha256Hex(badWheel)), file: zopeWheelName, bytes: badWheel,
			text: "the wheel is refused: its METADATA names", audit: "publish refused " + key + ": pypi: the wheel is refused"},
		{name: "no METADATA", fields: replace("sha256_digest", sha256Hex(noMeta)), file: zopeWheelName, bytes: noMeta,
			text: "the wheel is refused: it has no .dist-info/METADATA", audit: "publish refused " + key + ": pypi: the wheel is refused"},
		{name: "a field after the file", fields: good, file: zopeWheelName, bytes: wheel, after: []formField{{name: "comment", value: "late"}},
			text: "the content part must be the last one", audit: "publish refused " + key + ": pypi: the content part must be the last one"},
		{name: "a second file", fields: good, file: zopeWheelName, bytes: wheel, after: []formField{{name: "gpg_signature", value: "sig", file: "x.asc"}},
			text: "the content part must be the last one", audit: "publish refused " + key + ": pypi: the content part must be the last one"},
		{name: "a field too large", fields: append(replace("sha256_digest", ""), formField{name: "summary", value: strings.Repeat("s", MaxFormField+1)}),
			file: zopeWheelName, bytes: wheel,
			text: "the form's fields are too large", audit: "publish refused : the form's fields are too large"},
	} {
		ct, body := c.ct, []byte(c.body)
		switch {
		case c.ct == "form":
			ct, body = buildForm(t, c.fields...)
		case c.ct == "":
			parts := append(append(append([]formField{}, c.fields...), formField{name: "content", value: string(c.bytes), file: c.file}), c.after...)
			ct, body = buildForm(t, parts...)
		}
		resp, text := g.post("/libs/", ct, body)
		if resp.StatusCode != http.StatusBadRequest || !strings.HasPrefix(text, c.text) {
			t.Errorf("%s: %d %q, want 400 %q", c.name, resp.StatusCode, text, c.text)
		}
		got := g.audit.take()
		if len(got) != 1 || !strings.HasPrefix(got[0], c.audit) {
			t.Errorf("%s: audit %q, want %q", c.name, got, c.audit)
		}
	}
	if n := g.uploads("refused"); n != 17 {
		t.Errorf("refused %v", n)
	}
	if n := g.uploads("published"); n != 0 {
		t.Errorf("published %v", n)
	}
	resp, body := g.get("/libs/simple/zope-interface/")
	g.want(resp, body, http.StatusNotFound)

	// An sdist's requires_python is bounded, as a wheel's METADATA's is.
	src := sdist(t, "demo-1.0", "Name: demo\n")
	for _, rp := range []string{strings.Repeat("<", MaxRequiresPython+1), ">=3.8\x00", ">=3.8é", strings.Repeat("<", 200)} {
		resp, text := g.upload("demo-1.0.tar.gz", src, uploadFields("demo", "1.0", "sdist", src, formField{name: "requires_python", value: rp})...)
		if resp.StatusCode != http.StatusBadRequest || !strings.Contains(text, "requires_python") && !strings.Contains(text, "Requires-Python") {
			t.Errorf("requires_python %.20q: %d %q", rp, resp.StatusCode, text)
		}
	}
	// The longest that is recorded.
	rp := ">=3.8" + strings.Repeat(" ", MaxRequiresPython-5)
	resp, body = g.upload("demo-1.0.tar.gz", src, uploadFields("demo", "1.0", "sdist", src, formField{name: "requires_python", value: rp})...)
	g.want(resp, body, http.StatusOK)
}

// A file past max_upload is refused with 413, audited and counted as too
// large: a declared length before a byte of the file is read, a streamed
// body once it passes the bound (Plan Q ruling Q7).
func TestHostedPyPITooLarge(t *testing.T) {
	g := newHostedPyPI(t, func(r *config.Repo) { r.MaxUpload = 64 << 10 })
	big := sdist(t, "demo-1.0", strings.Repeat("x", 10))
	big = append(big, make([]byte, 64<<10)...) // a tail: the sdist is not opened
	ct, form := buildForm(t, append(uploadFields("demo", "1.0", "sdist", big), formField{name: "content", value: string(big), file: "demo-1.0.tar.gz"})...)

	// Streamed, of unknown length: cut at the bound.
	resp, body := g.do(http.MethodPost, "/libs/", io.MultiReader(bytes.NewReader(form)), "Content-Type", ct)
	g.want(resp, body, http.StatusRequestEntityTooLarge)
	if got := g.audit.take(); len(got) != 1 || got[0] != "publish refused files/demo/demo-1.0.tar.gz: too large" {
		t.Errorf("audit %q", got)
	}

	// Declared past the bound and the form around the file: refused having
	// read no more than the form's head.
	pad := make([]byte, maxFormOverhead+(64<<10)+1)
	ct, form = buildForm(t, append(uploadFields("demo", "1.0", "sdist", pad), formField{name: "content", value: string(pad), file: "demo-1.0.tar.gz"})...)
	counted := &countingReader{r: bytes.NewReader(form)}
	req := httptest.NewRequest(http.MethodPost, "/", counted)
	req.Header.Set("Content-Type", ct)
	req.ContentLength = int64(len(form))
	req = req.WithContext(authz.WithCaller(req.Context(), authz.Caller{Principal: auth.Principal{Name: "ci-bot", Kind: auth.KindServiceAccount}}))
	rec := httptest.NewRecorder()
	g.handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusRequestEntityTooLarge || rec.Header().Get("Connection") != "close" {
		t.Fatalf("declared: %d %v", rec.Code, rec.Header())
	}
	if counted.n > maxFormHead {
		t.Errorf("read %d bytes of a body declared too large", counted.n)
	}
	if got := g.audit.take(); len(got) != 1 || got[0] != "publish refused files/demo/demo-1.0.tar.gz: too large" {
		t.Errorf("audit %q", got)
	}
	if g.uploads("too_large") != 2 {
		t.Errorf("too large %v", g.uploads("too_large"))
	}

	// A body within the bound and its form is read, whatever it declares.
	small := sdist(t, "demo-1.0", "Name: demo\n")
	ct, form = buildForm(t, append(uploadFields("demo", "1.0", "sdist", small), formField{name: "content", value: string(small), file: "demo-1.0.tar.gz"})...)
	resp, body = g.post("/libs/", ct, form)
	g.want(resp, body, http.StatusOK)
}

// A wheel whose METADATA is the largest a record carries goes up, and its
// sidecar, a megabyte of format document, is read back whole: the page and
// .metadata serve it (Plan Q ruling Q19).
func TestHostedPyPILargestMetadata(t *testing.T) {
	g := newHostedPyPI(t)
	head := "Metadata-Version: 2.1\nName: zope.interface\nVersion: 7.0.1\nRequires-Python: " +
		">=3.8" + strings.Repeat(" ", MaxRequiresPython-5) + "\n\n"
	meta := head + strings.Repeat("R", MaxMetadata-len(head))
	wheel, _ := zopeWheel(t, meta)
	resp, body := g.upload(zopeWheelName, wheel, uploadFields("zope.interface", "7.0.1", "bdist_wheel", wheel)...)
	g.want(resp, body, http.StatusOK)
	m, err := g.st.Stat(context.Background(), store.ID{Repo: "libs", Upstream: store.HostedUpstream, Key: "files/zope-interface/" + zopeWheelName})
	if err != nil {
		t.Fatalf("the sidecar is not read back: %v", err)
	}
	if len(m.Record.Format) < MaxMetadata*4/3 || len(m.Record.Summary) == 0 {
		t.Fatalf("record format %d bytes, summary %q", len(m.Record.Format), m.Record.Summary)
	}
	resp, body = g.get("/libs/files/_hosted/zope-interface/" + zopeWheelName + ".metadata")
	g.want(resp, body, http.StatusOK)
	if body != meta {
		t.Fatalf(".metadata: %d bytes of %d", len(body), len(meta))
	}
	_, body = g.get("/libs/simple/zope-interface/")
	if !strings.Contains(body, "sha256="+sha256Hex([]byte(meta))) {
		t.Fatalf("page %s", body)
	}
	// One byte more is refused, naming the bound.
	g = newHostedPyPI(t)
	wheel, _ = zopeWheel(t, meta+"R")
	resp, body = g.upload(zopeWheelName, wheel, uploadFields("zope.interface", "7.0.1", "bdist_wheel", wheel)...)
	g.want(resp, body, http.StatusBadRequest)
	if want := fmt.Sprintf("the wheel is refused: its METADATA is larger than %d bytes", MaxMetadata); !strings.HasPrefix(body, want) {
		t.Fatalf("one byte more: %q", body)
	}
}

// Pages and listings wait for the index (Plan Q ruling Q20): while it is
// being built they answer 503, never an empty page; files are served from
// the store all the same. An upload waits for it too (Plan Q ruling Q28):
// the files of its project, among which the same file under another name,
// are read from the index, so it answers 503 with Retry-After, audited,
// and stores nothing, rather than taking a name the index does not show
// yet.
func TestHostedPyPIIndexNotReady(t *testing.T) {
	g := newHostedPyPI(t)
	src := sdist(t, "demo-1.0", "Name: demo\n")
	resp, body := g.upload("demo-1.0.tar.gz", src, uploadFields("demo", "1.0", "sdist", src)...)
	g.want(resp, body, http.StatusOK)
	g.audit.take()
	g.ix.set(true)
	for _, p := range []string{"/libs/simple/", "/libs/simple/demo/"} {
		resp, body = g.get(p)
		g.want(resp, body, http.StatusServiceUnavailable)
		if resp.Header.Get("Retry-After") == "" {
			t.Errorf("%s: no Retry-After", p)
		}
	}
	resp, body = g.get("/libs/files/_hosted/demo/demo-1.0.tar.gz")
	g.want(resp, body, http.StatusOK)

	src2 := sdist(t, "demo-1.0.0", "Name: demo\n")
	resp, body = g.upload("demo-1.0.0.tar.gz", src2, uploadFields("demo", "1.0.0", "sdist", src2)...)
	g.want(resp, body, http.StatusServiceUnavailable)
	if resp.Header.Get("Retry-After") != "30" || !strings.Contains(body, "the index is being built") {
		t.Errorf("an upload while the index is built: Retry-After %q, %q", resp.Header.Get("Retry-After"), body)
	}
	if got := g.audit.take(); !slices.Contains(got, "publish refused files/demo/demo-1.0.0.tar.gz: index not ready") {
		t.Errorf("audit %q", got)
	}
	g.ix.set(false)
	resp, body = g.get("/libs/files/_hosted/demo/demo-1.0.0.tar.gz")
	g.want(resp, body, http.StatusNotFound)
	resp, body = g.upload("demo-1.0.0.tar.gz", src2, uploadFields("demo", "1.0.0", "sdist", src2)...)
	g.want(resp, body, http.StatusBadRequest)
	if !strings.HasPrefix(body, "File already exists: demo-1.0.0.tar.gz is the file demo-1.0.tar.gz") {
		t.Errorf("once the index is built: %q", body)
	}
}

// What a client names that is not there costs a query and is not kept: the
// rendered-page cache holds only pages that exist, so made-up names cannot
// grow it or push real pages out; the listing is one entry per repo. Paths
// that cannot name anything are refused before any lookup.
func TestHostedPyPIMadeUpNamesAreBounded(t *testing.T) {
	g := newHostedPyPI(t)
	for i := 0; i < 300; i++ {
		resp, body := g.get(fmt.Sprintf("/libs/simple/made-up-%d/", i))
		g.want(resp, body, http.StatusNotFound)
	}
	if n := g.f.pages.len(); n != 0 {
		t.Errorf("%d pages cached for names that do not exist", n)
	}
	for _, p := range []string{
		"/libs/simple/" + strings.Repeat("a", 300) + "/",
		"/libs/files/_hosted/demo/" + strings.Repeat("a", 300) + ".tar.gz",
	} {
		resp, body := g.get(p)
		g.want(resp, body, http.StatusBadRequest)
	}
	for _, p := range []string{"/libs/files/_hosted/demo", "/libs/files/_hosted/demo/a/b", "/libs/simple/a/b/"} {
		resp, body := g.get(p)
		g.want(resp, body, http.StatusNotFound)
	}
}

// A stalled upload body is cut by the idle deadline, answered as a body that
// could not be read, and stores nothing (Plan P ruling R8). The answer is
// written: an empty one would be a 200, which twine takes for a publish.
func TestHostedPyPIStalledBody(t *testing.T) {
	g := newHostedPyPI(t)
	g.handler.idle = 200 * time.Millisecond
	src := sdist(t, "demo-1.0", "Name: demo\n")
	ct, form := buildForm(t, append(uploadFields("demo", "1.0", "sdist", src), formField{name: "content", value: string(src), file: "demo-1.0.tar.gz"})...)
	pr, pw := io.Pipe()
	answered := make(chan struct{})
	go func() {
		_, _ = pw.Write(form[:len(form)/2])
		// The body stalls until the server answers; past a bound far above
		// the idle deadline it ends, and the test fails on the time taken.
		select {
		case <-answered:
		case <-time.After(30 * time.Second):
		}
		pw.Close()
	}()
	req, _ := http.NewRequest(http.MethodPost, g.front.URL+"/libs/", pr)
	req.Header.Set("Content-Type", ct)
	start := time.Now()
	resp, err := http.DefaultClient.Do(req)
	close(answered)
	if took := time.Since(start); took > 20*time.Second {
		t.Fatalf("the idle deadline did not cut the stalled body: answered after %s", took)
	}
	if err == nil {
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("a stalled upload: %d %q", resp.StatusCode, b)
		}
	}
	if n := g.uploads("published"); n != 0 {
		t.Errorf("published %v", n)
	}
	for _, c := range g.audit.take() {
		if strings.Contains(c, " ok ") {
			t.Errorf("audited %q", c)
		}
	}
}

// A wheel uploaded into a yanked release is yanked with it, so that pip and
// uv, which skip a yanked release unless it is pinned, do not pick it again
// for the new file (Plan Q ruling Q31): the JSON page shows every file of
// the release yanked, with the reason.
func TestHostedPyPIFileIntoAYankedRelease(t *testing.T) {
	g := newHostedPyPI(t)
	src := sdist(t, "zope_interface-7.0.1", "Metadata-Version: 2.1\nName: zope.interface\nVersion: 7.0.1\n")
	resp, body := g.upload("zope_interface-7.0.1.tar.gz", src, uploadFields("zope-interface", "7.0.1", "sdist", src)...)
	g.want(resp, body, http.StatusOK)
	if err := g.svc.Yank(context.Background(), rootCaller, g.repo, "zope-interface==7.0.1", "broken"); err != nil {
		t.Fatal(err)
	}
	wheel, _ := zopeWheel(t, zopeMetadata)
	resp, body = g.upload(zopeWheelName, wheel, uploadFields("Zope.Interface", "7.0.1", "bdist_wheel", wheel)...)
	g.want(resp, body, http.StatusOK)
	_, page := g.get("/libs/simple/zope-interface/", "Accept", "application/vnd.pypi.simple.v1+json")
	var doc struct {
		Files []struct {
			Filename string `json:"filename"`
			Yanked   any    `json:"yanked"`
		} `json:"files"`
	}
	if err := json.Unmarshal([]byte(page), &doc); err != nil || len(doc.Files) != 2 {
		t.Fatalf("page %s %v", page, err)
	}
	for _, f := range doc.Files {
		if f.Yanked != "broken" {
			t.Errorf("%s: yanked %v, want \"broken\"", f.Filename, f.Yanked)
		}
	}
}

// A wheel's upload waits while maxWheelReads others read theirs, and gives
// up with its client (Plan Q ruling Q32): nothing is published then, and
// the same upload goes through once a read is free.
func TestHostedPyPIWheelUploadWaitsForARead(t *testing.T) {
	g := newHostedPyPI(t)
	var releases []func()
	for i := 0; i < maxWheelReads; i++ {
		release, err := acquireWheelRead(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		releases = append(releases, release)
	}
	wheel, _ := zopeWheel(t, zopeMetadata)
	ct, form := buildForm(t, append(uploadFields("zope.interface", "7.0.1", "bdist_wheel", wheel),
		formField{name: "content", value: string(wheel), file: zopeWheelName})...)
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, g.front.URL+"/libs/", bytes.NewReader(form))
	req.Header.Set("Content-Type", ct)
	if resp, err := http.DefaultClient.Do(req); err == nil {
		resp.Body.Close()
		t.Fatalf("the upload was answered %d while every read was taken", resp.StatusCode)
	}
	// The upload gave up waiting before any read is free: its client left,
	// which is a body that failed, not a refusal (Plan Q re-review N3,
	// ruling Q40): nothing audited.
	eventually(t, "the upload to give up", func() bool { return g.uploads("failed") == 1 })
	if n := g.uploads("refused"); n != 0 {
		t.Errorf("counted refused %d times", n)
	}
	if got := g.audit.take(); len(got) != 0 {
		t.Errorf("audit %q", got)
	}
	for _, release := range releases {
		release()
	}
	if _, ok := g.stored("files/zope-interface/" + zopeWheelName); ok {
		t.Fatal("published while its client had left")
	}
	resp, body := g.post("/libs/", ct, form)
	g.want(resp, body, http.StatusOK)
}

// A panic while a wheel is read gives its read back (Plan Q re-review N3,
// ruling Q40): net/http recovers the panic, and a read kept would make
// every upload wait after maxWheelReads of them.
func TestHostedPyPIWheelReadPanicGivesTheReadBack(t *testing.T) {
	g := newHostedPyPI(t)
	defer func(f func(string, Dist) (*WheelMetadata, error)) { readWheel = f }(readWheel)
	readWheel = func(string, Dist) (*WheelMetadata, error) { panic("a wheel bug") }
	wheel, _ := zopeWheel(t, zopeMetadata)
	ct, form := buildForm(t, append(uploadFields("zope.interface", "7.0.1", "bdist_wheel", wheel),
		formField{name: "content", value: string(wheel), file: zopeWheelName})...)
	client := &http.Client{Timeout: 5 * time.Second} // a read kept makes the fifth wait
	for i := 0; i < maxWheelReads+1; i++ {
		req, _ := http.NewRequest(http.MethodPost, g.front.URL+"/libs/", bytes.NewReader(form))
		req.Header.Set("Content-Type", ct)
		if resp, err := client.Do(req); err == nil {
			resp.Body.Close()
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	for i := 0; i < maxWheelReads; i++ {
		release, err := acquireWheelRead(ctx)
		if err != nil {
			t.Fatalf("read %d: %v; the panics kept their reads", i, err)
		}
		defer release()
	}
}

// A body that fails after the file's bytes, while the rest of the form is
// read (UploadForm.Finish), is a body that could not be read, not a
// refusal: 400 with Connection: close, nothing stored, nothing audited
// (Plan Q review M1, ruling Q34).
func TestHostedPyPIBodyFailsAfterTheFile(t *testing.T) {
	g := newHostedPyPI(t)
	src := sdist(t, "demo-1.0", "Name: demo\n")
	ct, form := buildForm(t, append(uploadFields("demo", "1.0", "sdist", src), formField{name: "content", value: string(src), file: "demo-1.0.tar.gz"})...)
	if !bytes.HasSuffix(form, []byte("--\r\n")) {
		t.Fatalf("the form ends %q", form[len(form)-8:])
	}
	// The form cut before its last line break: the file's part ends, and
	// what follows it fails.
	cut := io.MultiReader(bytes.NewReader(form[:len(form)-2]), errReader{io.ErrUnexpectedEOF})
	req := httptest.NewRequest(http.MethodPost, "/", cut)
	req.Header.Set("Content-Type", ct)
	req = req.WithContext(authz.WithCaller(req.Context(), authz.Caller{Principal: auth.Principal{Name: "ci-bot", Kind: auth.KindServiceAccount}}))
	rec := httptest.NewRecorder()
	g.handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest || rec.Header().Get("Connection") != "close" || !strings.Contains(rec.Body.String(), "could not be read whole") {
		t.Fatalf("%d %v %q", rec.Code, rec.Header(), rec.Body.String())
	}
	if got := g.audit.take(); len(got) != 0 {
		t.Errorf("audit %q", got)
	}
	if _, ok := g.stored("files/demo/demo-1.0.tar.gz"); ok {
		t.Error("stored")
	}
	if g.uploads("refused") != 0 {
		t.Errorf("counted refused")
	}
}

// A body that fails while the head of the form is read, before the file's
// part, is a body that could not be read too: 400 with Connection: close,
// nothing audited, and counted as failed, as one that fails during or after
// the file is (Plan Q final review M2).
func TestHostedPyPIBodyFailsDuringTheFormHead(t *testing.T) {
	g := newHostedPyPI(t)
	src := sdist(t, "demo-1.0", "Name: demo\n")
	ct, form := buildForm(t, append(uploadFields("demo", "1.0", "sdist", src), formField{name: "content", value: string(src), file: "demo-1.0.tar.gz"})...)
	cut := io.MultiReader(bytes.NewReader(form[:40]), errReader{io.ErrUnexpectedEOF})
	req := httptest.NewRequest(http.MethodPost, "/", cut)
	req.Header.Set("Content-Type", ct)
	req = req.WithContext(authz.WithCaller(req.Context(), authz.Caller{Principal: auth.Principal{Name: "ci-bot", Kind: auth.KindServiceAccount}}))
	rec := httptest.NewRecorder()
	g.handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest || rec.Header().Get("Connection") != "close" || !strings.Contains(rec.Body.String(), "could not be read whole") {
		t.Fatalf("%d %v %q", rec.Code, rec.Header(), rec.Body.String())
	}
	if got := g.audit.take(); len(got) != 0 {
		t.Errorf("audit %q", got)
	}
	if g.uploads("failed") != 1 || g.uploads("refused") != 0 {
		t.Errorf("counted failed %d, refused %d; want 1, 0", g.uploads("failed"), g.uploads("refused"))
	}
}

// DELETE of a hosted file deletes it through the hosted service (Plan Q
// ruling Q33): 204, audited, tombstoned, so that its name, and every name
// of the same file, is refused after; 404 for nothing there, 409 for a held
// file, 401 without credentials, 405 in a read_only repo, audited.
func TestHostedPyPIDeleteAFile(t *testing.T) {
	g := newHostedPyPI(t)
	src := sdist(t, "demo-1.0", "Name: demo\n")
	resp, body := g.upload("demo-1.0.tar.gz", src, uploadFields("demo", "1.0", "sdist", src)...)
	g.want(resp, body, http.StatusOK)
	src2 := sdist(t, "demo-2.0", "Name: demo\n")
	resp, body = g.upload("demo-2.0.tar.gz", src2, uploadFields("demo", "2.0", "sdist", src2)...)
	g.want(resp, body, http.StatusOK)
	g.audit.take()

	resp, body = g.do(http.MethodDelete, "/libs/files/_hosted/demo/demo-1.0.tar.gz", nil, "X-Test-Caller", "anonymous")
	g.want(resp, body, http.StatusUnauthorized)
	resp, body = g.do(http.MethodDelete, "/libs/files/_hosted/demo/demo-1.0.tar.gz", nil)
	g.want(resp, body, http.StatusNoContent)
	if got := g.audit.take(); len(got) != 1 || got[0] != "delete ok files/demo/demo-1.0.tar.gz: delete" {
		t.Errorf("audit %q", got)
	}
	resp, _ = g.get("/libs/files/_hosted/demo/demo-1.0.tar.gz")
	g.want(resp, "", http.StatusNotFound)
	if _, page := g.get("/libs/simple/demo/"); strings.Contains(page, "demo-1.0.tar.gz") || !strings.Contains(page, "demo-2.0.tar.gz") {
		t.Errorf("the page:\n%s", page)
	}
	resp, body = g.upload("demo-1.0.0.tar.gz", src, uploadFields("demo", "1.0.0", "sdist", src)...)
	g.want(resp, body, http.StatusBadRequest)
	if !strings.HasPrefix(body, "This filename has already been used") {
		t.Errorf("after the delete: %q", body)
	}
	resp, body = g.do(http.MethodDelete, "/libs/files/_hosted/demo/demo-1.0.tar.gz", nil)
	g.want(resp, body, http.StatusNotFound)
	resp, body = g.do(http.MethodPut, "/libs/files/_hosted/demo/demo-2.0.tar.gz", nil)
	g.want(resp, body, http.StatusMethodNotAllowed)
	if resp.Header.Get("Allow") != "GET, HEAD, DELETE" {
		t.Errorf("Allow %q", resp.Header.Get("Allow"))
	}

	if err := g.svc.Hold(context.Background(), rootCaller, g.repo, "demo==2.0", "legal"); err != nil {
		t.Fatal(err)
	}
	g.audit.take()
	resp, body = g.do(http.MethodDelete, "/libs/files/_hosted/demo/demo-2.0.tar.gz", nil)
	g.want(resp, body, http.StatusConflict)
	if !strings.Contains(body, "held (legal)") {
		t.Errorf("held: %q", body)
	}
	if got := g.audit.take(); len(got) != 1 || got[0] != "delete refused files/demo/demo-2.0.tar.gz: held" {
		t.Errorf("audit %q", got)
	}

	frozen := newHostedPyPI(t, func(r *config.Repo) { r.ReadOnly = true })
	resp, body = frozen.do(http.MethodDelete, "/libs/files/_hosted/demo/demo-1.0.tar.gz", nil)
	frozen.want(resp, body, http.StatusMethodNotAllowed)
	if got := frozen.audit.take(); len(got) != 1 || got[0] != "delete refused files/demo/demo-1.0.tar.gz: read_only" {
		t.Errorf("audit %q", got)
	}
}

// A page cached before an index rebuild is rendered again after it (Plan Q
// review M4, ruling Q35): the rebuild adds the rows of files written while
// the index missed them, and the page shows them.
func TestHostedPyPIPageAfterARebuild(t *testing.T) {
	g := newHostedPyPI(t)
	for _, v := range []string{"1.0", "2.0"} {
		src := sdist(t, "demo-"+v, "Name: demo\n")
		resp, body := g.upload("demo-"+v+".tar.gz", src, uploadFields("demo", v, "sdist", src)...)
		g.want(resp, body, http.StatusOK)
	}
	// The index misses a file, as one that opened late does.
	if err := g.ix.Delete("libs", store.HostedUpstream, "files/demo/demo-2.0.tar.gz"); err != nil {
		t.Fatal(err)
	}
	if _, page := g.get("/libs/simple/demo/"); strings.Contains(page, "demo-2.0.tar.gz") {
		t.Fatalf("the index still lists the file:\n%s", page)
	}
	if _, err := g.ix.Rebuild(context.Background(), g.st, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, page := g.get("/libs/simple/demo/"); !strings.Contains(page, "demo-2.0.tar.gz") {
		t.Fatalf("the page after the rebuild:\n%s", page)
	}
}

// The page of a project of more than 10,000 files is never served with
// files missing: its 500 is cached under the project's generation and
// logged once for it, not read from the index and logged per request (Plan
// Q review M5, ruling Q35).
func TestHostedPyPIPagePastTheBoundIsCached(t *testing.T) {
	g := newHostedPyPI(t)
	src := sdist(t, "demo-1.0", "Name: demo\n")
	resp, body := g.upload("demo-1.0.tar.gz", src, uploadFields("demo", "1.0", "sdist", src)...)
	g.want(resp, body, http.StatusOK)
	for i := 0; i < 10001; i++ {
		if err := g.ix.Upsert(index.Row{Repo: "libs", Upstream: store.HostedUpstream, Key: fmt.Sprintf("files/demo/demo-2.%d.tar.gz", i),
			Kind: string(store.KindFile), Name: "demo", Version: fmt.Sprintf("2.%d", i), SHA256: sha256Hex([]byte{byte(i)}), PublishedAt: time.Now()}); err != nil {
			t.Fatal(err)
		}
	}
	// The rows were added behind the service's back: a change of the
	// project moves its generation, as a publish would have.
	src3 := sdist(t, "demo-3.0", "Name: demo\n")
	resp, body = g.upload("demo-3.0.tar.gz", src3, uploadFields("demo", "3.0", "sdist", src3)...)
	g.want(resp, body, http.StatusOK)
	for i := 0; i < 3; i++ {
		resp, body := g.get("/libs/simple/demo/")
		g.want(resp, body, http.StatusInternalServerError)
		if !strings.Contains(body, "more than 10,000 files") {
			t.Errorf("answer %q", body)
		}
	}
	if n := strings.Count(g.log.String(), "too many files"); n != 1 {
		t.Errorf("logged %d times:\n%s", n, g.log.String())
	}
}

// countingHosted is the hosted service whose Rows counts its calls and
// waits for release.
type countingHosted struct {
	*hosted.Service
	mu      sync.Mutex
	calls   int
	release chan struct{}
}

func (c *countingHosted) Rows(ctx context.Context, repo, project string) ([]index.Row, error) {
	c.mu.Lock()
	c.calls++
	c.mu.Unlock()
	<-c.release
	return c.Service.Rows(ctx, repo, project)
}

// panickingHosted panics in Rows, once released, as a bug in a render
// would.
type panickingHosted struct {
	*hosted.Service
	mu      sync.Mutex
	calls   int
	release chan struct{}
}

func (p *panickingHosted) Rows(ctx context.Context, repo, project string) ([]index.Row, error) {
	p.mu.Lock()
	p.calls++
	p.mu.Unlock()
	<-p.release
	panic("a render bug")
}

// A panic in a render is recovered, logged once, and answered 500 to the
// request that ran it and to every one that waited for it: never a dropped
// connection, and never 404 for a project that exists (Plan Q re-review
// N2, ruling Q39).
func TestHostedPyPIPageRenderPanicIs500(t *testing.T) {
	g := newHostedPyPI(t)
	src := sdist(t, "demo-1.0", "Name: demo\n")
	resp, body := g.upload("demo-1.0.tar.gz", src, uploadFields("demo", "1.0", "sdist", src)...)
	g.want(resp, body, http.StatusOK)
	ph := &panickingHosted{Service: g.svc, release: make(chan struct{})}
	var log syncLog
	f := New(format.Deps{Engine: g.eng, Index: g.ix, Hosted: ph, Logger: slog.New(slog.NewTextHandler(&log, nil))})
	front := httptest.NewServer(withTestCaller(http.StripPrefix("/libs", f.Handler(g.repo))))
	defer front.Close()
	release := sync.OnceFunc(func() { close(ph.release) })
	defer release()
	var wg sync.WaitGroup
	codes := make([]int, 4)
	for i := range codes {
		wg.Add(1)
		go func() {
			defer wg.Done()
			resp, err := http.Get(front.URL + "/libs/simple/demo/")
			if err != nil {
				codes[i] = -1
				return
			}
			resp.Body.Close()
			codes[i] = resp.StatusCode
		}()
		eventually(t, "the render to start", func() bool { return f.renders.len() == 1 })
	}
	time.Sleep(20 * time.Millisecond)
	release()
	wg.Wait()
	for i, code := range codes {
		if code != http.StatusInternalServerError {
			t.Errorf("request %d: %d; want 500 (-1: the connection dropped)", i, code)
		}
	}
	ph.mu.Lock()
	defer ph.mu.Unlock()
	if n := strings.Count(log.String(), "render panicked"); n != ph.calls {
		t.Errorf("%d renders logged %d times; want once each:\n%s", ph.calls, n, log.String())
	}
	if !strings.Contains(log.String(), "a render bug") {
		t.Errorf("the log does not give the panic:\n%s", log.String())
	}
}

// The identity rule and yank inheritance read the index (Plan Q rulings
// Q28, Q31): a hosted index write that fails marks its hosted part stale,
// so that a respelling of a file whose row was not written, or of one whose
// tombstone was not, is not published meanwhile; uploads and pages answer
// 503 until the hosted resync restores it, and the index stays ready for
// everything else (Plan Q final review I2, which replaces ruling Q41's
// instance-wide mark).
func TestHostedPyPIIndexWriteFailureFailsClosed(t *testing.T) {
	g := newHostedPyPI(t)
	rebuild := func() {
		t.Helper()
		if !g.ix.Ready() || !g.ix.HostedStale() {
			t.Fatalf("before the resync: ready %v, hosted stale %v; want true, true", g.ix.Ready(), g.ix.HostedStale())
		}
		resp, body := g.get("/libs/simple/demo/")
		g.want(resp, body, http.StatusServiceUnavailable)
		resp, body = g.get("/libs/simple/")
		g.want(resp, body, http.StatusServiceUnavailable)
		if cleared, err := g.svc.Resync(context.Background()); !cleared || err != nil {
			t.Fatalf("resync: cleared %v, %v", cleared, err)
		}
	}
	src := sdist(t, "demo-1.0", "Name: demo\n")
	src0 := sdist(t, "demo-1.0.0", "Name: demo\n")

	g.ix.fail("upsert")
	resp, body := g.upload("demo-1.0.tar.gz", src, uploadFields("demo", "1.0", "sdist", src)...)
	g.want(resp, body, http.StatusOK)
	g.ix.fail()
	resp, body = g.upload("demo-1.0.0.tar.gz", src0, uploadFields("demo", "1.0.0", "sdist", src0)...)
	g.want(resp, body, http.StatusServiceUnavailable)
	rebuild()
	resp, body = g.upload("demo-1.0.0.tar.gz", src0, uploadFields("demo", "1.0.0", "sdist", src0)...)
	g.want(resp, body, http.StatusBadRequest)
	if !strings.Contains(body, "File already exists") {
		t.Errorf("after the rebuild: %q", body)
	}

	g.ix.fail("tombstone")
	resp, body = g.do(http.MethodDelete, "/libs/files/_hosted/demo/demo-1.0.tar.gz", nil)
	g.want(resp, body, http.StatusNoContent)
	g.ix.fail()
	resp, body = g.upload("demo-1.0.0.tar.gz", src0, uploadFields("demo", "1.0.0", "sdist", src0)...)
	g.want(resp, body, http.StatusServiceUnavailable)
	rebuild()
	resp, body = g.upload("demo-1.0.0.tar.gz", src0, uploadFields("demo", "1.0.0", "sdist", src0)...)
	g.want(resp, body, http.StatusBadRequest)
	if !strings.Contains(body, "This filename has already been used") {
		t.Errorf("after the rebuild: %q", body)
	}

	// A yank whose rows were not written: a wheel uploaded into the
	// release would not be yanked with it.
	zsrc := sdist(t, "zope_interface-7.0.1", "Metadata-Version: 2.1\nName: zope.interface\nVersion: 7.0.1\n")
	resp, body = g.upload("zope_interface-7.0.1.tar.gz", zsrc, uploadFields("zope-interface", "7.0.1", "sdist", zsrc)...)
	g.want(resp, body, http.StatusOK)
	g.ix.fail("upsert")
	if err := g.svc.Yank(context.Background(), rootCaller, g.repo, "zope-interface==7.0.1", "broken"); err != nil {
		t.Fatal(err)
	}
	g.ix.fail()
	wheel, _ := zopeWheel(t, zopeMetadata)
	resp, body = g.upload(zopeWheelName, wheel, uploadFields("zope.interface", "7.0.1", "bdist_wheel", wheel)...)
	g.want(resp, body, http.StatusServiceUnavailable)
	rebuild()
	resp, body = g.upload(zopeWheelName, wheel, uploadFields("zope.interface", "7.0.1", "bdist_wheel", wheel)...)
	g.want(resp, body, http.StatusOK)
	if _, page := g.get("/libs/simple/zope-interface/"); strings.Count(page, `data-yanked="broken"`) != 2 {
		t.Errorf("the release after the rebuild:\n%s", page)
	}
}

// The requests for a page that is not cached wait for one render of it
// (Plan Q review M5, ruling Q35): the index is read once, and each gets the
// page; one that gives up leaves the render to the others.
func TestHostedPyPIPageRendersOnce(t *testing.T) {
	g := newHostedPyPI(t)
	src := sdist(t, "demo-1.0", "Name: demo\n")
	resp, body := g.upload("demo-1.0.tar.gz", src, uploadFields("demo", "1.0", "sdist", src)...)
	g.want(resp, body, http.StatusOK)
	ch := &countingHosted{Service: g.svc, release: make(chan struct{})}
	f := New(format.Deps{Engine: g.eng, Index: g.ix, Hosted: ch})
	front := httptest.NewServer(withTestCaller(http.StripPrefix("/libs", f.Handler(g.repo))))
	defer front.Close()
	// Released before the server closes, whatever fails first.
	release := sync.OnceFunc(func() { close(ch.release) })
	defer release()

	// The first request leaves while it renders.
	ctx, cancel := context.WithCancel(context.Background())
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, front.URL+"/libs/simple/demo/", nil)
	gone := make(chan struct{})
	go func() {
		defer close(gone)
		if resp, err := http.DefaultClient.Do(req); err == nil {
			resp.Body.Close()
		}
	}()
	eventually(t, "the render to start", func() bool { ch.mu.Lock(); defer ch.mu.Unlock(); return ch.calls == 1 })
	cancel()
	<-gone
	var wg sync.WaitGroup
	bodies := make([]string, 5)
	for i := range bodies {
		wg.Add(1)
		go func() {
			defer wg.Done()
			resp, err := http.Get(front.URL + "/libs/simple/demo/")
			if err != nil {
				t.Error(err)
				return
			}
			defer resp.Body.Close()
			b, _ := io.ReadAll(resp.Body)
			bodies[i] = string(b)
		}()
	}
	eventually(t, "the requests to wait", func() bool { return f.renders.len() == 1 })
	time.Sleep(20 * time.Millisecond)
	release()
	wg.Wait()
	for i, b := range bodies {
		if !strings.Contains(b, "demo-1.0.tar.gz") {
			t.Errorf("request %d: %q", i, b)
		}
	}
	ch.mu.Lock()
	defer ch.mu.Unlock()
	if ch.calls != 1 {
		t.Errorf("the index was read %d times", ch.calls)
	}
}
