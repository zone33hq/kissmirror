package oci

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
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
// "action result key: reason"; down makes every write fail.
type hostedAudit struct {
	mu    sync.Mutex
	calls []string
	down  bool
}

func (a *hostedAudit) Audit(_ context.Context, _ authz.Caller, action, _, key, result string, detail map[string]any) error {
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

// take returns the records written since the last take.
func (a *hostedAudit) take() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := a.calls
	a.calls = nil
	return out
}

// rights is who may do what in the tests: "ci-bot" may delete everywhere,
// "writer" write, "reader" read, all but in the repo "secret", which only
// ci-bot reads; anyone else reads the repo "apps" alone.
type rights struct{}

func (rights) Allowed(p auth.Principal, repo string, lvl auth.Level) bool {
	switch {
	case p.Name == "ci-bot":
		return true
	case repo == "secret":
		return false
	case p.Name == "writer":
		return lvl <= auth.Write
	case p.Name == "reader":
		return lvl <= auth.Read
	}
	return repo == "apps" && lvl <= auth.Read
}

// readyIndex lets a test say that the index is being built.
type readyIndex struct {
	*index.Index
	unready atomic.Bool
}

func (x *readyIndex) Ready() bool { return !x.unready.Load() && x.Index.Ready() }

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

// hostedRig is a hosted oci repo "apps" over a real engine, store, index
// and hosted service, with a second hosted oci repo "secret" and a proxy
// oci repo "hub", behind a front server that routes /v2/<repo>/... to the
// repo as the server's rule 1 does and puts a caller in the context as
// admission does: the header X-Test-Caller names a user, "anonymous" for
// none, and ci-bot by default. The hosted handler is also mounted bare, as
// the default repo, under /bare/v2/....
type hostedRig struct {
	t      testing.TB
	repo   *config.Repo
	secret *config.Repo
	cfg    *config.Config
	fs     *store.FS
	ix     *readyIndex
	eng    *cache.Engine
	svc    *hosted.Service
	audit  *hostedAudit
	reg    *metrics.Registry
	f      *Format
	front  *httptest.Server
	log    logBuf
	// skew is added to the hosted service's clock: a test moves it to
	// expire upload sessions.
	skew atomic.Int64
}

func newHostedRig(t testing.TB, mods ...func(*config.Repo)) *hostedRig {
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
	g := &hostedRig{t: t, fs: fs, ix: &readyIndex{Index: ix}, audit: &hostedAudit{}, reg: metrics.NewRegistry()}
	g.repo = &config.Repo{Name: "apps", Type: config.TypeHosted, Format: config.FormatOCI, MaxUpload: 4 << 20}
	for _, m := range mods {
		m(g.repo)
	}
	g.secret = &config.Repo{Name: "secret", Type: config.TypeHosted, Format: config.FormatOCI, MaxUpload: 4 << 20}
	hub := &config.Repo{Name: "hub", Format: config.FormatOCI, Upstreams: []*config.Upstream{hubUpstream()}}
	g.cfg = &config.Config{Repos: []*config.Repo{g.repo, g.secret, hub}}
	g.eng, err = cache.New(cache.Options{
		Config: g.cfg, Store: fs, Index: g.ix, Registry: g.reg, Tallies: metrics.NewTallies(), Events: metrics.NewEvents(),
	})
	if err != nil {
		t.Fatal(err)
	}
	g.svc, err = hosted.New(hosted.Deps{Config: g.cfg, Store: fs, Index: g.ix, Engine: g.eng, Audit: g.audit, Metrics: g.reg, Rights: rights{},
		Now: func() time.Time { return time.Now().Add(time.Duration(g.skew.Load())) }})
	if err != nil {
		t.Fatal(err)
	}
	g.f = New(format.Deps{Engine: g.eng, Index: g.ix, Hosted: g.svc, Config: g.cfg, Logger: slog.New(slog.NewTextHandler(&g.log, nil))})
	handlers := map[string]http.Handler{}
	for _, r := range g.cfg.Repos {
		handlers[r.Name] = g.f.Handler(r)
		if h, ok := handlers[r.Name].(*hostedHandler); ok {
			h.idle = time.Second
		}
	}
	g.front = httptest.NewServer(withCaller(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if rest, ok := strings.CutPrefix(r.URL.Path, "/bare"); ok {
			r2 := r.Clone(r.Context())
			r2.URL.Path, r2.URL.RawPath = rest, ""
			handlers["apps"].ServeHTTP(w, r2)
			return
		}
		rest := strings.TrimPrefix(r.URL.Path, "/v2/")
		first, after, _ := strings.Cut(rest, "/")
		h := handlers[first]
		if h == nil {
			http.NotFound(w, r)
			return
		}
		r2 := r.Clone(r.Context())
		r2.URL.Path, r2.URL.RawPath = "/v2/"+after, ""
		h.ServeHTTP(w, format.WithPrefix(r2, "/v2/"+first))
	})))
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
			p = auth.Principal{Name: name, Kind: auth.KindUser, TokenID: "tok-" + name}
		}
		h.ServeHTTP(w, r.WithContext(authz.WithCaller(r.Context(), authz.Caller{Principal: p, Via: "http", IP: "10.0.0.9"})))
	})
}

// do sends one request, with headers in pairs, to a path of the front
// server or to an absolute URL, and returns its answer.
func (g *hostedRig) do(method, path string, body io.Reader, header ...string) (*http.Response, string) {
	g.t.Helper()
	u := path
	if strings.HasPrefix(path, "/") {
		u = g.front.URL + path
	}
	req, err := http.NewRequest(method, u, body)
	if err != nil {
		g.t.Fatal(err)
	}
	for i := 0; i+1 < len(header); i += 2 {
		req.Header.Add(header[i], header[i+1])
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		g.t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, string(b)
}

// want checks a status, and the error document's code when code is not "".
func (g *hostedRig) want(resp *http.Response, body string, status int, code ErrorCode) {
	g.t.Helper()
	if resp.StatusCode != status {
		g.t.Fatalf("%s %s: status %d, want %d (%q)\n%s", resp.Request.Method, resp.Request.URL, resp.StatusCode, status, body, g.log.String())
	}
	if code == "" {
		return
	}
	var doc struct {
		Errors []struct{ Code ErrorCode }
	}
	if json.Unmarshal([]byte(body), &doc) != nil || len(doc.Errors) != 1 || doc.Errors[0].Code != code {
		g.t.Fatalf("%s %s: %q, want the code %s", resp.Request.Method, resp.Request.URL, body, code)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "application/json" {
		g.t.Fatalf("an error as %q", ct)
	}
}

// wantAudit checks the audit records written since the last check.
func (g *hostedRig) wantAudit(want ...string) {
	g.t.Helper()
	got := g.audit.take()
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		g.t.Fatalf("audit records:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// uploads is the kissmirror_hosted_uploads_total of one result.
func (g *hostedRig) uploads(result string) int {
	var b bytes.Buffer
	g.reg.WriteText(&b)
	m := regexp.MustCompile(`kissmirror_hosted_uploads_total\{repo="apps",result="` + result + `"\} (\d+)`).FindStringSubmatch(b.String())
	if m == nil {
		return 0
	}
	n, _ := strconv.Atoi(m[1])
	return n
}

func digestOf(b []byte) string {
	s := sha256.Sum256(b)
	return "sha256:" + hex.EncodeToString(s[:])
}

// pushBlob pushes a blob to an image of apps as docker does: POST, one
// streamed PATCH, then the PUT with the digest; it returns the digest.
func (g *hostedRig) pushBlob(image, body string, header ...string) string {
	g.t.Helper()
	resp, text := g.do(http.MethodPost, "/v2/apps/"+image+"/blobs/uploads/", nil, header...)
	g.want(resp, text, http.StatusAccepted, "")
	loc := resp.Header.Get("Location")
	resp, text = g.do(http.MethodPatch, loc, strings.NewReader(body), header...)
	g.want(resp, text, http.StatusAccepted, "")
	d := digestOf([]byte(body))
	resp, text = g.do(http.MethodPut, resp.Header.Get("Location")+"?digest="+d, nil, header...)
	g.want(resp, text, http.StatusCreated, "")
	return d
}

// descriptor is a manifest's descriptor, as a client writes it.
type descriptor struct {
	MediaType    string            `json:"mediaType"`
	Digest       string            `json:"digest"`
	Size         int64             `json:"size"`
	ArtifactType string            `json:"artifactType,omitempty"`
	Platform     map[string]string `json:"platform,omitempty"`
	Annotations  map[string]string `json:"annotations,omitempty"`
}

// manifestDoc is a manifest or an index, as a client writes it.
type manifestDoc struct {
	SchemaVersion int               `json:"schemaVersion"`
	MediaType     string            `json:"mediaType,omitempty"`
	ArtifactType  string            `json:"artifactType,omitempty"`
	Config        *descriptor       `json:"config,omitempty"`
	Layers        []descriptor      `json:"layers,omitempty"`
	Manifests     []descriptor      `json:"manifests,omitempty"`
	Subject       *descriptor       `json:"subject,omitempty"`
	Annotations   map[string]string `json:"annotations,omitempty"`
}

func (m manifestDoc) bytes() []byte {
	b, err := json.Marshal(m)
	if err != nil {
		panic(err)
	}
	return b
}

// image is an OCI image manifest of a config and layers, each pushed to
// the image first.
func (g *hostedRig) image(img, seed string, layers int) manifestDoc {
	g.t.Helper()
	cfg := `{"architecture":"amd64","os":"linux","seed":"` + seed + `"}`
	m := manifestDoc{SchemaVersion: 2, MediaType: MediaTypeImageManifest,
		Config: &descriptor{MediaType: "application/vnd.oci.image.config.v1+json", Digest: g.pushBlob(img, cfg), Size: int64(len(cfg))}}
	for i := range layers {
		l := fmt.Sprintf("layer %d of %s", i, seed)
		m.Layers = append(m.Layers, descriptor{MediaType: "application/vnd.oci.image.layer.v1.tar+gzip", Digest: g.pushBlob(img, l), Size: int64(len(l))})
	}
	return m
}

// putManifest PUTs a manifest by reference, with its media type as the
// Content-Type.
func (g *hostedRig) putManifest(img, ref string, m manifestDoc, header ...string) (*http.Response, string) {
	g.t.Helper()
	ct := m.MediaType
	if ct == "" {
		ct = MediaTypeImageManifest
	}
	return g.do(http.MethodPut, "/v2/apps/"+img+"/manifests/"+ref, bytes.NewReader(m.bytes()), append([]string{"Content-Type", ct}, header...)...)
}

// mustPut PUTs a manifest and checks the 201; it returns the digest.
func (g *hostedRig) mustPut(img, ref string, m manifestDoc) string {
	g.t.Helper()
	resp, text := g.putManifest(img, ref, m)
	g.want(resp, text, http.StatusCreated, "")
	return resp.Header.Get("Docker-Content-Digest")
}
