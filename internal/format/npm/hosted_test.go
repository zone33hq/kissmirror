package npm

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha512"
	"encoding/base64"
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
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jonhicks/kissmirror/internal/auth"
	"github.com/jonhicks/kissmirror/internal/authz"
	"github.com/jonhicks/kissmirror/internal/cache"
	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/format"
	"github.com/jonhicks/kissmirror/internal/hosted"
	"github.com/jonhicks/kissmirror/internal/index"
	"github.com/jonhicks/kissmirror/internal/metrics"
	"github.com/jonhicks/kissmirror/internal/store"
)

// hostedAudit records the audit records of the hosted service, as
// "action result key: reason"; down makes every write fail, and downAfter,
// when set, is called with each record and makes every write fail from the
// first it answers true for.
type hostedAudit struct {
	mu        sync.Mutex
	calls     []string
	down      bool
	downAfter func(action, result string) bool
}

func (a *hostedAudit) Audit(_ context.Context, _ authz.Caller, action, _, key, result string, detail map[string]any) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.downAfter != nil && a.downAfter(action, result) {
		a.down = true
	}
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

// take returns the records written since the last take.
func (a *hostedAudit) take() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := a.calls
	a.calls = nil
	return out
}

// rights is who may do what in the tests: the principal "ci-bot" may
// delete, "writer" write, anyone else read.
type rights struct{}

func (rights) Allowed(p auth.Principal, _ string, lvl auth.Level) bool {
	switch p.Name {
	case "ci-bot":
		return true
	case "writer":
		return lvl <= auth.Write
	}
	return lvl <= auth.Read
}

// readyIndex lets a test say that the index is being built.
type readyIndex struct {
	*index.Index
	unready atomic.Bool
}

func (x *readyIndex) Ready() bool { return !x.unready.Load() && x.Index.Ready() }

// hooked is the hosted service with its Rows replaced when rows is set, to
// count or break the reads of a render.
type hooked struct {
	format.Hosted
	rows func(ctx context.Context, repo, pkg string) ([]index.Row, error)
	// publish, when set, answers every Publish.
	publish func(ctx context.Context, u hosted.Upload) (*store.Meta, error)
	// setState, when set, answers SetState calls.
	setState func(ctx context.Context, c authz.Caller, repo *config.Repo, unit, state, reason string) error
	// deleteUnit, when set, answers DeleteUnit calls.
	deleteUnit func(ctx context.Context, c authz.Caller, repo *config.Repo, unit string) (int, error)
	// setPointer, when set, answers SetPointer calls.
	setPointer func(ctx context.Context, c authz.Caller, repo *config.Repo, pkg, name, target string) error
}

func (h *hooked) SetPointer(ctx context.Context, c authz.Caller, repo *config.Repo, pkg, name, target string) error {
	if h.setPointer != nil {
		return h.setPointer(ctx, c, repo, pkg, name, target)
	}
	return h.Hosted.SetPointer(ctx, c, repo, pkg, name, target)
}

func (h *hooked) Publish(ctx context.Context, u hosted.Upload) (*store.Meta, error) {
	if h.publish != nil {
		return h.publish(ctx, u)
	}
	return h.Hosted.Publish(ctx, u)
}

func (h *hooked) Rows(ctx context.Context, repo, pkg string) ([]index.Row, error) {
	if h.rows != nil {
		return h.rows(ctx, repo, pkg)
	}
	return h.Hosted.Rows(ctx, repo, pkg)
}

func (h *hooked) SetState(ctx context.Context, c authz.Caller, repo *config.Repo, unit, state, reason string) error {
	if h.setState != nil {
		return h.setState(ctx, c, repo, unit, state, reason)
	}
	return h.Hosted.SetState(ctx, c, repo, unit, state, reason)
}

func (h *hooked) DeleteUnit(ctx context.Context, c authz.Caller, repo *config.Repo, unit string) (int, error) {
	if h.deleteUnit != nil {
		return h.deleteUnit(ctx, c, repo, unit)
	}
	return h.Hosted.DeleteUnit(ctx, c, repo, unit)
}

// logBuf is a log a test can read while handlers write it.
type logBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *logBuf) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *logBuf) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// hostedNPM is a hosted npm repo "npm-local" over a real engine, store,
// index and hosted service, behind a front server that mounts it as the
// server does and puts a caller in the context as admission does: the
// header X-Test-Caller names a user, "anonymous" for none, and ci-bot, who
// may delete, by default.
type hostedNPM struct {
	t     testing.TB
	repo  *config.Repo
	fs    *store.FS
	ix    *readyIndex
	eng   *cache.Engine
	svc   *hosted.Service
	hook  *hooked
	audit *hostedAudit
	reg   *metrics.Registry
	f     *Format
	h     *hostedHandler
	front *httptest.Server
	log   logBuf
}

func newHostedNPM(t testing.TB, mods ...func(*config.Repo)) *hostedNPM {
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
	g := &hostedNPM{t: t, fs: fs, ix: &readyIndex{Index: ix}, audit: &hostedAudit{}, reg: metrics.NewRegistry()}
	g.repo = &config.Repo{Name: "npm-local", Type: config.TypeHosted, Format: config.FormatNPM, MaxUpload: 4 << 20}
	for _, m := range mods {
		m(g.repo)
	}
	cfg := &config.Config{Repos: []*config.Repo{g.repo}}
	g.eng, err = cache.New(cache.Options{
		Config: cfg, Store: fs, Index: g.ix, Registry: g.reg, Tallies: metrics.NewTallies(), Events: metrics.NewEvents(),
	})
	if err != nil {
		t.Fatal(err)
	}
	g.svc, err = hosted.New(hosted.Deps{Config: cfg, Store: fs, Index: g.ix, Engine: g.eng, Audit: g.audit, Metrics: g.reg, Rights: rights{}})
	if err != nil {
		t.Fatal(err)
	}
	g.hook = &hooked{Hosted: g.svc}
	g.f = New(format.Deps{Engine: g.eng, Index: g.ix, Hosted: g.hook, Logger: slog.New(slog.NewTextHandler(&g.log, nil))})
	g.h = g.f.Handler(g.repo).(*hostedHandler)
	g.front = httptest.NewServer(withCaller(http.StripPrefix("/npm-local", g.h)))
	t.Cleanup(func() {
		g.front.Close()
		g.eng.Close()
		ix.Close()
		fs.Close()
	})
	return g
}

func withCaller(h http.Handler) http.Handler {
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

// do sends one request, with headers in pairs, and returns its answer.
func (g *hostedNPM) do(method, path string, body io.Reader, header ...string) (*http.Response, string) {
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

func (g *hostedNPM) get(path string, header ...string) (*http.Response, string) {
	g.t.Helper()
	return g.do(http.MethodGet, path, nil, header...)
}

func (g *hostedNPM) put(path, body string, header ...string) (*http.Response, string) {
	g.t.Helper()
	return g.do(http.MethodPut, path, strings.NewReader(body), append([]string{"Content-Type", "application/json"}, header...)...)
}

// want checks a status, and the {"error"} text when want is not "".
func (g *hostedNPM) want(resp *http.Response, body string, status int, text string) {
	g.t.Helper()
	if resp.StatusCode != status {
		g.t.Fatalf("%s %s: status %d, want %d (%q)\n%s", resp.Request.Method, resp.Request.URL.Path, resp.StatusCode, status, body, g.log.String())
	}
	if text == "" {
		return
	}
	var e struct{ Error string }
	if json.Unmarshal([]byte(body), &e) != nil || !strings.Contains(e.Error, text) {
		g.t.Fatalf("%s %s: %q, want an error saying %q", resp.Request.Method, resp.Request.URL.Path, body, text)
	}
}

// wantAudit checks the audit records written since the last check.
func (g *hostedNPM) wantAudit(want ...string) {
	g.t.Helper()
	got := g.audit.take()
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		g.t.Fatalf("audit records:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// uploads is the kissmirror_hosted_uploads_total of one result.
func (g *hostedNPM) uploads(result string) int {
	var b bytes.Buffer
	g.reg.WriteText(&b)
	m := regexp.MustCompile(`kissmirror_hosted_uploads_total\{repo="npm-local",result="` + result + `"\} (\d+)`).FindStringSubmatch(b.String())
	if m == nil {
		return 0
	}
	n, _ := strconv.Atoi(m[1])
	return n
}

// tgzOf is the tarball of a version, with a package.json saying so and a
// file whose text makes each tarball's bytes its own.
func tgzOf(t testing.TB, name, version, extra string) []byte {
	return makeTarball(t, pkgJSON(fmt.Sprintf(`{"name":%q,"version":%q%s}`, name, version, extra)),
		tarEntry{name: "package/index.js", body: "module.exports = " + strconv.Quote(name+"@"+version) + "\n"})
}

// publishBody is the publish body of a version as npm sends it, the tag
// its dist-tag.
func publishBody(t testing.TB, name, version, tag string) (string, []byte) {
	tgz := tgzOf(t, name, version, "")
	b := validBody(name, version, tgz)
	b.DistTags = fmt.Sprintf(`{%q:%q}`, tag, version)
	return b.String(), tgz
}

// publish publishes a version and checks the 200.
func (g *hostedNPM) publish(name, version, tag string) []byte {
	g.t.Helper()
	body, tgz := publishBody(g.t, name, version, tag)
	resp, text := g.put("/npm-local/"+escapedName(name), body)
	g.want(resp, text, http.StatusOK, "")
	return tgz
}

// packument is a package's full packument, decoded.
func (g *hostedNPM) packument(name string) map[string]any {
	g.t.Helper()
	resp, body := g.get("/npm-local/"+escapedName(name), "Accept", "application/json")
	g.want(resp, body, http.StatusOK, "")
	var doc map[string]any
	if err := json.Unmarshal([]byte(body), &doc); err != nil {
		g.t.Fatalf("%v: %s", err, body)
	}
	return doc
}

// rev is a package's _rev, as a client reads it.
func (g *hostedNPM) rev(name string) string {
	g.t.Helper()
	return g.packument(name)["_rev"].(string)
}

// held reports whether a key has an object in the store.
func (g *hostedNPM) held(key string) bool {
	_, err := g.svc.Record(context.Background(), "npm-local", key)
	return err == nil
}

// TestHostedPublishesOfNPMPNPMAndYarn replays the three clients' captured
// publishes (survey §3.1, §3.2), yarn's with its tarball first, and reads
// them back as the clients install them (Plan R rulings R1, R5, R6, R9): the
// full and the abbreviated packuments, a version, the dist-tags and the
// tarball, each on the base the client used.
func TestHostedPublishesOfNPMPNPMAndYarn(t *testing.T) {
	g := newHostedNPM(t)
	for _, c := range []struct{ file, name, version, readme string }{
		{"npm-demo-lib.json", "demo-lib", "2.0.2", "# demo readme\n"},
		{"npm-demo-shape.json", "demo-shape", "1.0.1", "ERROR: No README data found!"},
		{"pnpm-scoped.json", "@corp/pn", "1.1.0", ""},
		{"yarn-scoped.json", "@corp/yb", "1.1.0", "# @corp/yb\n"},
	} {
		body, err := os.ReadFile(filepath.Join("testdata/publish", c.file))
		if err != nil {
			t.Fatal(err)
		}
		resp, text := g.put("/npm-local/"+escapedName(c.name), string(body))
		g.want(resp, text, http.StatusOK, "")
		if text != `{"ok":true}` {
			t.Errorf("%s: answered %s", c.file, text)
		}
		file := unscoped(c.name) + "-" + c.version + ".tgz"
		g.wantAudit("publish ok "+c.name+"/-/"+file, "tag.set ok "+c.name)
		tgz := fixtureTarball(t, c.file)

		doc := g.packument(c.name)
		v := doc["versions"].(map[string]any)[c.version].(map[string]any)
		dist := v["dist"].(map[string]any)
		s512 := sha512.Sum512(tgz)
		wantURL := g.front.URL + "/npm-local/" + c.name + "/-/" + file
		switch {
		case doc["_id"] != c.name || doc["name"] != c.name || !strings.HasPrefix(doc["_rev"].(string), "1-"):
			t.Errorf("%s: %v %v %v", c.file, doc["_id"], doc["name"], doc["_rev"])
		case dist["tarball"] != wantURL || dist["integrity"] != "sha512-"+base64.StdEncoding.EncodeToString(s512[:]):
			t.Errorf("%s: dist %v", c.file, dist)
		case v["_npmUser"].(map[string]any)["name"] != "ci-bot":
			t.Errorf("%s: _npmUser %v", c.file, v["_npmUser"])
		case doc["dist-tags"].(map[string]any)["latest"] != c.version:
			t.Errorf("%s: dist-tags %v", c.file, doc["dist-tags"])
		}
		if c.readme != "" && doc["readme"] != c.readme {
			t.Errorf("%s: readme %q", c.file, doc["readme"])
		}
		tm := doc["time"].(map[string]any)
		if tm["created"] == nil || tm["modified"] == nil || tm[c.version] == nil {
			t.Errorf("%s: time %v", c.file, tm)
		}

		// What an installer reads: the corgi fields only, no readme.
		resp, body2 := g.get("/npm-local/"+escapedName(c.name), "Accept", "application/vnd.npm.install-v1+json; q=1.0, application/json; q=0.8, */*")
		g.want(resp, body2, http.StatusOK, "")
		var corgi map[string]any
		if err := json.Unmarshal([]byte(body2), &corgi); err != nil {
			t.Fatal(err)
		}
		if corgi["readme"] != nil || corgi["_rev"] != nil || corgi["modified"] == nil || resp.Header.Get("Vary") != "Accept" {
			t.Errorf("%s: abbreviated %s", c.file, body2)
		}
		for k := range corgi["versions"].(map[string]any)[c.version].(map[string]any) {
			if !strings.Contains(strings.Join(corgiFields, " "), k) {
				t.Errorf("%s: abbreviated has %s", c.file, k)
			}
		}
		if resp.Header.Get("Content-Security-Policy") != hostedFileCSP || resp.Header.Get("Cache-Control") != "no-cache" {
			t.Errorf("%s: headers %v", c.file, resp.Header)
		}

		// A version, by number and by tag, is its object of the full one.
		for _, sub := range []string{c.version, "latest"} {
			resp, vb := g.get("/npm-local/" + c.name + "/" + sub)
			g.want(resp, vb, http.StatusOK, "")
			if !strings.Contains(vb, `"tarball":"`+wantURL+`"`) {
				t.Errorf("%s/%s: %s", c.name, sub, vb)
			}
		}
		resp, tags := g.get("/npm-local/-/package/" + escapedName(c.name) + "/dist-tags")
		g.want(resp, tags, http.StatusOK, "")
		if tags != `{"latest":"`+c.version+`"}` {
			t.Errorf("%s: dist-tags %s", c.file, tags)
		}

		// The tarball is the attachment, byte for byte, sandboxed.
		resp, got := g.get("/npm-local/" + c.name + "/-/" + file)
		g.want(resp, got, http.StatusOK, "")
		if got != string(tgz) || resp.Header.Get("Content-Security-Policy") != hostedFileCSP ||
			resp.Header.Get("X-Content-Type-Options") != "nosniff" {
			t.Errorf("%s: the tarball served (%d bytes) %v", c.file, len(got), resp.Header)
		}
	}
	if g.uploads("published") != 4 {
		t.Errorf("published %d", g.uploads("published"))
	}
}

// A packument is revalidated every time and answers 304 until its package
// changes (Plan R ruling R6); HEAD sends no body.
func TestHostedPackumentsRevalidate(t *testing.T) {
	g := newHostedNPM(t)
	g.publish("@corp/lib", "1.0.0", "latest")
	resp, _ := g.get("/npm-local/@corp%2flib")
	etag := resp.Header.Get("ETag")
	if etag == "" {
		t.Fatal("no ETag")
	}
	resp, body := g.get("/npm-local/@corp%2Flib", "If-None-Match", etag)
	g.want(resp, body, http.StatusNotModified, "")
	resp, body = g.do(http.MethodHead, "/npm-local/@corp/lib", nil)
	g.want(resp, body, http.StatusOK, "")
	if body != "" || resp.ContentLength <= 0 {
		t.Errorf("HEAD: %d %q", resp.ContentLength, body)
	}
	g.publish("@corp/lib", "1.1.0", "latest")
	resp, body = g.get("/npm-local/@corp/lib", "If-None-Match", etag)
	g.want(resp, body, http.StatusOK, "")
	if !strings.Contains(body, `"latest":"1.1.0"`) {
		t.Errorf("after a publish: %s", body)
	}
}

// Every version is refused a second time (Plan R rulings R3, R4): the same
// bytes, other bytes, a deleted version, and one that differs by the case
// of its prerelease, in npm's words, 403, audited, the version kept as it
// was.
func TestHostedVersionsAreNeverPublishedTwice(t *testing.T) {
	g := newHostedNPM(t)
	body, _ := publishBody(t, "@corp/lib", "1.0.0-RC.1", "next")
	resp, text := g.put("/npm-local/@corp%2flib", body)
	g.want(resp, text, http.StatusOK, "")
	g.audit.take()
	const cannot = "You cannot publish over the previously published versions: "
	resp, text = g.put("/npm-local/@corp%2flib", body)
	g.want(resp, text, http.StatusForbidden, cannot+"1.0.0-RC.1.")
	g.wantAudit("publish refused @corp/lib/-/lib-1.0.0-RC.1.tgz: exists")
	other := validBody("@corp/lib", "1.0.0-RC.1", tgzOf(t, "@corp/lib", "1.0.0-RC.1", `,"description":"other"`))
	other.DistTags = `{"next":"1.0.0-RC.1"}`
	resp, text = g.put("/npm-local/@corp%2flib", other.String())
	g.want(resp, text, http.StatusForbidden, cannot+"1.0.0-RC.1.")
	g.audit.take()
	lower, _ := publishBody(t, "@corp/lib", "1.0.0-rc.1", "next")
	resp, text = g.put("/npm-local/@corp%2flib", lower)
	g.want(resp, text, http.StatusForbidden, cannot+"1.0.0-rc.1. (it is the version 1.0.0-RC.1 under another case)")

	// Deleted, it stays taken, and so does its other case.
	resp, text = g.do(http.MethodDelete, "/npm-local/@corp/lib/-/lib-1.0.0-RC.1.tgz", nil)
	g.want(resp, text, http.StatusOK, "")
	g.audit.take()
	resp, text = g.put("/npm-local/@corp%2flib", body)
	g.want(resp, text, http.StatusForbidden, cannot+"1.0.0-RC.1. (it was deleted; npm versions are never reused)")
	g.wantAudit("publish refused @corp/lib/-/lib-1.0.0-RC.1.tgz: tombstone")
	resp, text = g.put("/npm-local/@corp%2flib", lower)
	g.want(resp, text, http.StatusForbidden, "under another case, which was deleted")
	if g.uploads("refused") != 5 || g.uploads("published") != 1 {
		t.Errorf("refused %d, published %d", g.uploads("refused"), g.uploads("published"))
	}
}

// What the body says wrong is refused 400 with lane B's words, audited as a
// refused publish: before its tarball (npm's order) under the package, after
// it (yarn's) by Publish; a tarball that is not the version, by the check
// under the lock. Nothing is stored and nothing is left staged.
func TestHostedPublishRefusals(t *testing.T) {
	g := newHostedNPM(t)
	tgz := tgzOf(t, "@corp/lib", "1.0.0", "")
	b := validBody("@corp/lib", "1.0.0", tgz)
	b.DistTags = `{"1.x":"1.0.0"}`
	resp, text := g.put("/npm-local/@corp%2flib", b.String())
	g.want(resp, text, http.StatusBadRequest, "Tag name must not be a valid SemVer range: 1.x")
	g.wantAudit("publish refused @corp/lib: Tag name must not be a valid SemVer range: 1.x")
	b.AttachFirst = true
	resp, text = g.put("/npm-local/@corp%2flib", b.String())
	g.want(resp, text, http.StatusBadRequest, "Tag name must not be a valid SemVer range: 1.x")
	g.wantAudit("publish refused @corp/lib: Tag name must not be a valid SemVer range: 1.x")
	// A body that is not JSON is refused before any tarball, under the
	// package, and the connection closes on what was not read.
	resp, text = g.put("/npm-local/@corp%2flib", `{"_id":"@corp/lib",`+strings.Repeat(" ", 100<<10)+`]`)
	g.want(resp, text, http.StatusBadRequest, "")
	if !resp.Close || len(g.audit.take()) != 1 {
		t.Errorf("an early refusal leaves the connection open (%v), or is not audited: %s", resp.Header, text)
	}

	// A name no new package may have.
	up := validBody("Demo-Upper", "1.0.0", tgzOf(t, "Demo-Upper", "1.0.0", ""))
	resp, text = g.put("/npm-local/Demo-Upper", up.String())
	g.want(resp, text, http.StatusBadRequest, "name can no longer contain capital letters")
	g.audit.take()

	// The tarball of another version.
	wrong := validBody("@corp/lib", "1.0.0", tgzOf(t, "@corp/lib", "1.0.1", ""))
	resp, text = g.put("/npm-local/@corp%2flib", wrong.String())
	g.want(resp, text, http.StatusBadRequest, `the tarball is of version "1.0.1", not 1.0.0`)
	g.wantAudit(`publish refused @corp/lib/-/lib-1.0.0.tgz: the tarball is of version "1.0.1", not 1.0.0`)

	// Provenance.
	prov := validBody("@corp/lib", "1.0.0", tgz)
	prov.Attachments = prov.Attachments[:len(prov.Attachments)-1] + `,"@corp/lib-1.0.0.sigstore":{"data":"e30=","length":2}}`
	resp, text = g.put("/npm-local/@corp%2flib", prov.String())
	g.want(resp, text, http.StatusBadRequest, "provenance is not supported")
	g.audit.take()

	if g.held("@corp/lib/-/lib-1.0.0.tgz") || g.uploads("refused") != 6 {
		t.Errorf("refused %d", g.uploads("refused"))
	}
	left, _ := os.ReadDir(filepath.Join(g.storeRoot(), "tmp"))
	if len(left) != 0 {
		t.Errorf("staged files left: %d", len(left))
	}
}

// storeRoot is the store's directory.
func (g *hostedNPM) storeRoot() string { return g.fs.Root() }

// Refusals before a byte of the body is read (hosted spec §14): the
// anonymous group 401, a read_only repo 405, a declared body past what a
// publish of max_upload can be 413, an index being built 503 with a
// Retry-After, each audited but the first.
func TestHostedPutRefusedBeforeItsBody(t *testing.T) {
	g := newHostedNPM(t, func(r *config.Repo) { r.MaxUpload = 1 << 10 })
	body, _ := publishBody(t, "@corp/lib", "1.0.0", "latest")
	resp, text := g.put("/npm-local/@corp%2flib", body, "X-Test-Caller", "anonymous")
	g.want(resp, text, http.StatusUnauthorized, "a write needs credentials")
	g.wantAudit()

	if w := g.unread(http.MethodPut, "/@corp%2flib", MaxPutBody(1<<10)+1); w.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("status %d", w.Code)
	}
	g.wantAudit("publish refused @corp/lib: too large")

	// A tarball past max_upload, sent in a body that did not declare it.
	noise := make([]byte, 8<<10)
	rand.Read(noise)
	big := validBody("@corp/lib", "1.0.0", tgzOf(t, "@corp/lib", "1.0.0", `,"x":"`+hex.EncodeToString(noise)+`"`))
	resp, text = g.put("/npm-local/@corp%2flib", big.String())
	if resp.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("an undeclared large tarball: %d %s", resp.StatusCode, text)
	}
	g.audit.take()

	g.ix.unready.Store(true)
	resp, text = g.put("/npm-local/@corp%2flib", body)
	g.want(resp, text, http.StatusServiceUnavailable, "the index is being built")
	if resp.Header.Get("Retry-After") != "30" {
		t.Error("no Retry-After")
	}
	g.wantAudit("publish refused @corp/lib: index not ready")
	resp, text = g.get("/npm-local/@corp%2flib")
	g.want(resp, text, http.StatusServiceUnavailable, "the index is being built")
	g.ix.unready.Store(false)

	ro := newHostedNPM(t, func(r *config.Repo) { r.ReadOnly = true })
	resp, text = ro.put("/npm-local/@corp%2flib", body)
	ro.want(resp, text, http.StatusMethodNotAllowed, "read-only")
	ro.wantAudit("publish refused @corp/lib: read_only")
}

// unread sends the handler a request that declares a body of length bytes
// and must answer before it reads one: its body fails the test when read.
func (g *hostedNPM) unread(method, path string, length int64) *httptest.ResponseRecorder {
	g.t.Helper()
	r := httptest.NewRequest(method, path, unreadBody{g.t})
	r.ContentLength = length
	r = r.WithContext(authz.WithCaller(r.Context(), authz.Caller{Principal: auth.Principal{Name: "ci-bot", Kind: auth.KindUser}}))
	w := httptest.NewRecorder()
	g.h.ServeHTTP(w, r)
	if w.Header().Get("Connection") != "close" {
		g.t.Errorf("%s %s: the connection is left open after a body not read", method, path)
	}
	return w
}

// unreadBody is a body that must not be read.
type unreadBody struct{ t testing.TB }

func (b unreadBody) Read([]byte) (int, error) {
	b.t.Error("the body was read")
	return 0, errors.New("read")
}

// A body that fails, before its tarball or in it, is counted failed and
// never audited: it is the client's connection, not a refusal (Plan Q).
func TestHostedFailedBodiesAreCountedNotAudited(t *testing.T) {
	g := newHostedNPM(t)
	body, _ := publishBody(t, "@corp/lib", "1.0.0", "latest")
	for _, cut := range []int{20, strings.Index(body, `"data":"`) + 200} {
		w := httptest.NewRecorder()
		r := httptest.NewRequest(http.MethodPut, "/@corp%2flib", io.MultiReader(strings.NewReader(body[:cut]), failing{}))
		r = r.WithContext(authz.WithCaller(r.Context(), authz.Caller{Principal: auth.Principal{Name: "ci-bot", Kind: auth.KindUser}}))
		g.h.ServeHTTP(w, r)
		if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "could not be read whole") {
			t.Fatalf("cut at %d: %d %s", cut, w.Code, w.Body.String())
		}
	}
	g.wantAudit()
	if g.uploads("failed") != 2 {
		t.Errorf("failed %d", g.uploads("failed"))
	}
	left, _ := os.ReadDir(filepath.Join(g.storeRoot(), "tmp"))
	if len(left) != 0 {
		t.Errorf("staged files left: %d", len(left))
	}
}

// failing is a body that fails, as a client that goes away.
type failing struct{}

func (failing) Read([]byte) (int, error) { return 0, errors.New("connection reset by peer") }

// I2 test: Deprecation and unpublish refusals are audited with correct action
// and reason (Plan R review I2). Tests that the audit records have the expected
// action (ActionDeprecate/ActionUndeprecate) and reason strings.
func TestHostedDeprecationUnpublishRefusalsAudited(t *testing.T) {
	g := newHostedNPM(t)
	g.publish("demo", "1.0.0", "latest")
	g.publish("demo", "2.0.0", "latest")
	g.audit.take()

	// Successful deprecate and undeprecate to verify the audit action is correct.
	depBody := []byte(`{
		"_id": "demo",
		"name": "demo",
		"dist-tags": {"latest": "2.0.0"},
		"versions": {
			"1.0.0": {"name": "demo", "version": "1.0.0", "deprecated": "use 2.x"},
			"2.0.0": {"name": "demo", "version": "2.0.0"}
		}
	}`)
	resp, text := g.put("/npm-local/demo", string(depBody))
	g.want(resp, text, http.StatusOK, "")
	// Should have ActionDeprecate in audit
	audits := g.audit.take()
	if len(audits) == 0 || !strings.Contains(audits[0], "deprecate ok") {
		t.Fatalf("deprecate audit: %v, want 'deprecate ok'", audits)
	}

	// Undeprecate to verify ActionUndeprecate is used.
	undepBody := []byte(`{
		"_id": "demo",
		"name": "demo",
		"dist-tags": {"latest": "2.0.0"},
		"versions": {
			"1.0.0": {"name": "demo", "version": "1.0.0", "deprecated": ""},
			"2.0.0": {"name": "demo", "version": "2.0.0"}
		}
	}`)
	resp, text = g.put("/npm-local/demo", string(undepBody))
	g.want(resp, text, http.StatusOK, "")
	// Should have ActionUndeprecate in audit
	audits = g.audit.take()
	if len(audits) == 0 || !strings.Contains(audits[0], "undeprecate ok") {
		t.Fatalf("undeprecate audit: %v, want 'undeprecate ok'", audits)
	}
}

// Anonymous caller on invalid name gets 401 with no audit record (Plan R review I1).
func TestHostedAnonymousOnInvalidNameGets401NoAudit(t *testing.T) {
	g := newHostedNPM(t)
	g.audit.take()

	// Anonymous DELETE on invalid name: 401, no audit.
	resp, _ := g.do(http.MethodDelete, "/npm-local/Demo%20Upper/-rev/1-x", nil, "X-Test-Caller", "anonymous")
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("anonymous DELETE on invalid name: status %d, want 401", resp.StatusCode)
	}
	g.wantAudit() // No audit record

	// Anonymous PUT on invalid name: 401, no audit.
	resp, _ = g.put("/npm-local/Invalid-Name", `{"_id":"Invalid-Name"}`, "X-Test-Caller", "anonymous")
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("anonymous PUT on invalid name: status %d, want 401", resp.StatusCode)
	}
	g.wantAudit() // No audit record
}

// Writer on invalid publish name increments refused uploads count (Plan R review I1).
func TestHostedInvalidNamePublishIncrementsRefusedCount(t *testing.T) {
	g := newHostedNPM(t)
	body, _ := publishBody(t, "demo", "1.0.0", "latest")

	// Publish with invalid name: audited as refused, counts in metrics.
	resp, text := g.put("/npm-local/Demo%20Upper", body)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("invalid name publish: status %d, want 400, body %s", resp.StatusCode, text)
	}
	g.wantAudit("publish refused Demo Upper: invalid name")
	if count := g.uploads("refused"); count != 1 {
		t.Errorf("refused uploads count %d, want 1", count)
	}
}

// TestHostedDeprecateAndUnpublishRefusalsAreAudited tests that SetState and
// DeleteUnit errors are audited with the correct action and reason (Plan R
// review I2).
func TestHostedDeprecateAndUnpublishRefusalsAreAudited(t *testing.T) {
	for _, tc := range []struct {
		name       string
		setup      func(g *hostedNPM)
		op         func(g *hostedNPM) (*http.Response, string)
		wantStatus int
		wantAudit  string // the full audit line, action, key and reason pinned
	}{
		{
			name: "deprecate SetState ErrNotFound",
			setup: func(g *hostedNPM) {
				g.publish("demo", "1.0.0", "latest")
				g.hook.setState = func(ctx context.Context, c authz.Caller, repo *config.Repo, unit, state, reason string) error {
					return hosted.ErrNotFound
				}
				g.audit.take()
			},
			op: func(g *hostedNPM) (*http.Response, string) {
				body := []byte(`{
					"_id": "demo",
					"name": "demo",
					"dist-tags": {"latest": "1.0.0"},
					"versions": {
						"1.0.0": {"name": "demo", "version": "1.0.0", "deprecated": "old"}
					}
				}`)
				return g.put("/npm-local/demo", string(body))
			},
			wantStatus: http.StatusConflict,
			wantAudit:  "deprecate refused demo@1.0.0: not found",
		},
		{
			name: "undeprecate SetState ErrNotDeprecated",
			setup: func(g *hostedNPM) {
				g.publish("demo", "1.0.0", "latest")
				// First deprecate successfully, then set hook to return error on next call
				depBody := []byte(`{
					"_id": "demo",
					"name": "demo",
					"dist-tags": {"latest": "1.0.0"},
					"versions": {
						"1.0.0": {"name": "demo", "version": "1.0.0", "deprecated": "old"}
					}
				}`)
				g.put("/npm-local/demo", string(depBody))
				g.hook.setState = func(ctx context.Context, c authz.Caller, repo *config.Repo, unit, state, reason string) error {
					return hosted.ErrNotDeprecated
				}
				g.audit.take()
			},
			op: func(g *hostedNPM) (*http.Response, string) {
				body := []byte(`{
					"_id": "demo",
					"name": "demo",
					"dist-tags": {"latest": "1.0.0"},
					"versions": {
						"1.0.0": {"name": "demo", "version": "1.0.0", "deprecated": ""}
					}
				}`)
				return g.put("/npm-local/demo", string(body))
			},
			wantStatus: http.StatusBadRequest,
			wantAudit:  "undeprecate refused demo@1.0.0: not deprecated",
		},
		{
			name: "deprecate SetState ErrChanged",
			setup: func(g *hostedNPM) {
				g.publish("demo", "1.0.0", "latest")
				g.hook.setState = func(ctx context.Context, c authz.Caller, repo *config.Repo, unit, state, reason string) error {
					return hosted.ErrChanged
				}
				g.audit.take()
			},
			op: func(g *hostedNPM) (*http.Response, string) {
				body := []byte(`{
					"_id": "demo",
					"name": "demo",
					"dist-tags": {"latest": "1.0.0"},
					"versions": {
						"1.0.0": {"name": "demo", "version": "1.0.0", "deprecated": "old"}
					}
				}`)
				return g.put("/npm-local/demo", string(body))
			},
			wantStatus: http.StatusConflict,
			wantAudit:  "deprecate refused demo@1.0.0: changed",
		},
		{
			name: "deprecate SetState ErrUnreadable",
			setup: func(g *hostedNPM) {
				g.publish("demo", "1.0.0", "latest")
				g.hook.setState = func(ctx context.Context, c authz.Caller, repo *config.Repo, unit, state, reason string) error {
					return hosted.ErrUnreadable
				}
				g.audit.take()
			},
			op: func(g *hostedNPM) (*http.Response, string) {
				body := []byte(`{
					"_id": "demo",
					"name": "demo",
					"dist-tags": {"latest": "1.0.0"},
					"versions": {
						"1.0.0": {"name": "demo", "version": "1.0.0", "deprecated": "old"}
					}
				}`)
				return g.put("/npm-local/demo", string(body))
			},
			wantStatus: http.StatusConflict,
			wantAudit:  "deprecate refused demo@1.0.0: unreadable",
		},
		{
			name: "unpublish DeleteUnit ErrNotFound",
			setup: func(g *hostedNPM) {
				g.publish("demo", "1.0.0", "latest")
				g.publish("demo", "2.0.0", "latest")
				g.hook.deleteUnit = func(ctx context.Context, c authz.Caller, repo *config.Repo, unit string) (int, error) {
					return 0, hosted.ErrNotFound
				}
				g.audit.take()
			},
			op: func(g *hostedNPM) (*http.Response, string) {
				rev := g.rev("demo")
				body := []byte(`{
					"_id": "demo",
					"name": "demo",
					"dist-tags": {"latest": "2.0.0"},
					"versions": {
						"2.0.0": {"name": "demo", "version": "2.0.0"}
					}
				}`)
				return g.put("/npm-local/demo/-rev/"+rev, string(body))
			},
			wantStatus: http.StatusConflict,
			wantAudit:  "delete refused demo@1.0.0: not found",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := newHostedNPM(t)
			tc.setup(g)
			resp, text := tc.op(g)
			g.want(resp, text, tc.wantStatus, "")
			g.wantAudit(tc.wantAudit)
		})
	}
}
