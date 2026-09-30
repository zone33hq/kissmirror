package hf

import (
	"context"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zone33hq/kissmirror/internal/cache"
	"github.com/zone33hq/kissmirror/internal/config"
	"github.com/zone33hq/kissmirror/internal/format"
	"github.com/zone33hq/kissmirror/internal/index"
	"github.com/zone33hq/kissmirror/internal/metrics"
	"github.com/zone33hq/kissmirror/internal/store"
)

var ctx = context.Background()

// hubFile is one file of a fake repo: its bytes, and whether the Hub keeps
// it in LFS (Xet), which decides every header of its resolve answers
// (survey §8.1).
type hubFile struct {
	body []byte
	lfs  bool
}

// hubRepo is one repo of the fake Hub.
type hubRepo struct {
	dataset bool
	id      string
	gated   string            // "" for public, "auto" or "manual"
	refs    map[string]string // branch or ref -> commit; "main" is the default branch
	commits map[string]map[string]hubFile
}

// fakeHub answers as the Hub did on 2026-09-28 (hfprobe/curl): the API
// with weak ETags and 304s, a relative 307 for a regular file's resolve,
// a 302 to a separate CDN listener for an LFS one carrying every Xet
// signal, the error codes of §8.4, tree pages with an absolute next link,
// paths-info, and legacy ids redirected on the API.
type fakeHub struct {
	*httptest.Server
	cdn *httptest.Server

	mu       sync.Mutex
	repos    map[string]*hubRepo // "models/<id>" or "datasets/<id>"
	legacy   map[string]string   // "models/<legacy>" -> "models/<canonical>"
	pageSize int
	token    string // the token a gated file needs
	alter    map[string][]byte
	log      []hubRequest
	// pre, when set, sees each request first and answers it when it
	// returns true (the review of Plan U).
	pre func(w http.ResponseWriter, r *http.Request) bool
}

type hubRequest struct {
	method, path, query, auth, rng, body string
	host                                 string
}

func newHub(t *testing.T) *fakeHub {
	u := &fakeHub{repos: map[string]*hubRepo{}, legacy: map[string]string{}, pageSize: 1000, alter: map[string][]byte{}}
	u.cdn = httptest.NewServer(http.HandlerFunc(u.serveCDN))
	u.Server = httptest.NewServer(http.HandlerFunc(u.serve))
	t.Cleanup(u.Close)
	t.Cleanup(u.cdn.Close)
	return u
}

// add puts a repo on the Hub: one commit per files map, the last one main.
func (u *fakeHub) add(dataset bool, id, gated string, commits ...map[string]hubFile) *hubRepo {
	r := &hubRepo{dataset: dataset, id: id, gated: gated, refs: map[string]string{}, commits: map[string]map[string]hubFile{}}
	for i, files := range commits {
		sha := fmt.Sprintf("%040x", sha1.Sum([]byte(fmt.Sprintf("%s-%d", id, i))))[:40]
		r.commits[sha] = files
		r.refs["main"] = sha
	}
	u.mu.Lock()
	u.repos[typeOf(dataset)+"/"+id] = r
	u.mu.Unlock()
	return r
}

func typeOf(dataset bool) string {
	if dataset {
		return "datasets"
	}
	return "models"
}

// setRef points a ref at a commit.
func (u *fakeHub) setRef(r *hubRepo, name, sha string) {
	u.mu.Lock()
	r.refs[name] = sha
	u.mu.Unlock()
}

func (u *fakeHub) requests(filter func(hubRequest) bool) []hubRequest {
	u.mu.Lock()
	defer u.mu.Unlock()
	var out []hubRequest
	for _, q := range u.log {
		if filter == nil || filter(q) {
			out = append(out, q)
		}
	}
	return out
}

func (u *fakeHub) count(prefix string) int {
	return len(u.requests(func(q hubRequest) bool { return strings.HasPrefix(q.path, prefix) }))
}

func (u *fakeHub) record(r *http.Request, host string) {
	body := ""
	if r.Body != nil {
		b, _ := io.ReadAll(r.Body)
		body = string(b)
		r.Body = io.NopCloser(strings.NewReader(body))
	}
	u.mu.Lock()
	u.log = append(u.log, hubRequest{method: r.Method, path: r.URL.EscapedPath(), query: r.URL.RawQuery,
		auth: r.Header.Get("Authorization"), rng: r.Header.Get("Range"), body: body, host: host})
	u.mu.Unlock()
}

func gitSHA1(b []byte) string {
	h := sha1.New()
	fmt.Fprintf(h, "blob %d\x00", len(b))
	h.Write(b)
	return hex.EncodeToString(h.Sum(nil))
}

func sum256(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

// xetOf is the fake Xet hash of an LFS file: what the CDN names it by.
func xetOf(b []byte) string { return sum256(append([]byte("xet"), b...)) }

func hubError(w http.ResponseWriter, status int, code, msg, commit string) {
	if code != "" {
		w.Header().Set("X-Error-Code", code)
	}
	w.Header().Set("X-Error-Message", msg)
	if commit != "" {
		w.Header().Set("X-Repo-Commit", commit)
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	fmt.Fprintf(w, `{"error":%q}`, msg)
}

// find reads "<type>/<id>" off a path's segments: the id has two segments
// unless its first is a legacy id the Hub knows.
func (u *fakeHub) find(typ string, segs []string) (*hubRepo, int, string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if len(segs) >= 1 {
		if canon, ok := u.legacy[typ+"/"+segs[0]]; ok {
			return nil, 1, canon
		}
	}
	if len(segs) >= 2 {
		key := typ + "/" + segs[0] + "/" + segs[1]
		if r, ok := u.repos[key]; ok {
			return r, 2, ""
		}
		for k := range u.repos {
			if strings.EqualFold(k, key) {
				return nil, 2, k
			}
		}
	}
	return nil, 0, ""
}

func (u *fakeHub) resolveRev(r *hubRepo, rev string) (string, bool) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if _, ok := r.commits[rev]; ok {
		return rev, true
	}
	sha, ok := r.refs[rev]
	return sha, ok
}

func (u *fakeHub) serve(w http.ResponseWriter, r *http.Request) {
	u.record(r, "hub")
	u.mu.Lock()
	pre := u.pre
	u.mu.Unlock()
	if pre != nil && pre(w, r) {
		return
	}
	path := r.URL.EscapedPath()
	segs := strings.Split(strings.TrimPrefix(path, "/"), "/")
	switch {
	case segs[0] == "api" && len(segs) > 2 && (segs[1] == "models" || segs[1] == "datasets"):
		if len(segs) > 3 && segs[3] == "xet-read-token" || len(segs) > 4 && segs[4] == "xet-read-token" {
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, `{"casUrl":"https://cas-server.xethub.hf.co","exp":1,"accessToken":"t"}`)
			return
		}
		u.serveAPI(w, r, segs[1], segs[2:])
	case segs[0] == "api" && len(segs) > 1 && segs[1] == "resolve-cache":
		u.serveResolveCache(w, r, segs[2:])
	default:
		typ, rest := "models", segs
		if segs[0] == "datasets" {
			typ, rest = "datasets", segs[1:]
		}
		u.serveResolve(w, r, typ, rest)
	}
}

func (u *fakeHub) serveAPI(w http.ResponseWriter, r *http.Request, typ string, segs []string) {
	repo, n, canon := u.find(typ, segs)
	if canon != "" {
		// A legacy id or a case variant: a relative 307 that keeps the
		// query (survey §8.2).
		loc := "/api/" + canon + "/" + strings.Join(segs[n:], "/")
		loc = strings.TrimSuffix(loc, "/")
		if r.URL.RawQuery != "" {
			loc += "?" + r.URL.RawQuery
		}
		http.Redirect(w, r, loc, http.StatusTemporaryRedirect)
		return
	}
	if repo == nil {
		// Anonymous and unknown: 401 with no code (§8.4).
		w.Header().Set("WWW-Authenticate", `Bearer realm="Authentication required"`)
		hubError(w, http.StatusUnauthorized, "", "Invalid username or password.", "")
		return
	}
	rest := segs[n:]
	rev := "main"
	if len(rest) >= 2 {
		rev, _ = url.PathUnescape(rest[1])
	}
	if len(rest) == 1 || (len(rest) >= 2 && rest[0] != "revision" && rest[0] != "tree" && rest[0] != "paths-info") {
		http.NotFound(w, r)
		return
	}
	sha, ok := u.resolveRev(repo, rev)
	if !ok {
		hubError(w, http.StatusNotFound, "RevisionNotFound", "Invalid rev id: "+rev, "")
		return
	}
	u.mu.Lock()
	files := repo.commits[sha]
	u.mu.Unlock()
	switch {
	case len(rest) == 0 || rest[0] == "revision":
		if r.Method != http.MethodGet {
			http.NotFound(w, r)
			return
		}
		u.info(w, r, repo, sha, files)
	case rest[0] == "tree":
		dir, _ := url.PathUnescape(strings.Join(rest[2:], "/"))
		u.tree(w, r, repo, sha, files, dir)
	case rest[0] == "paths-info":
		if r.Method != http.MethodPost {
			http.NotFound(w, r)
			return
		}
		if repo.gated != "" && r.Header.Get("Authorization") != "Bearer "+u.token {
			hubError(w, http.StatusUnauthorized, "GatedRepo", "Access to model "+repo.id+" is restricted.", "")
			return
		}
		b, _ := io.ReadAll(r.Body)
		v, _ := url.ParseQuery(string(b))
		var out []map[string]any
		for _, p := range v["paths"] {
			if f, ok := files[p]; ok {
				out = append(out, entryJSON(p, f))
			}
		}
		writeJSON(w, r, out)
	}
}

func writeJSON(w http.ResponseWriter, r *http.Request, v any) {
	b, _ := json.Marshal(v)
	etag := `W/"` + sum256(b)[:12] + `"`
	w.Header().Set("ETag", etag)
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	if r.Header.Get("If-None-Match") == etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.Write(b)
}

func entryJSON(p string, f hubFile) map[string]any {
	e := map[string]any{"type": "file", "oid": gitSHA1(f.body), "size": len(f.body), "path": p}
	if f.lfs {
		e["lfs"] = map[string]any{"oid": sum256(f.body), "size": len(f.body), "pointerSize": 131}
		e["xetHash"] = xetOf(f.body)
	}
	return e
}

func (u *fakeHub) info(w http.ResponseWriter, r *http.Request, repo *hubRepo, sha string, files map[string]hubFile) {
	var gated any = false
	if repo.gated != "" {
		gated = repo.gated
	}
	q := r.URL.Query()
	if exp := q["expand[]"]; len(exp) > 0 {
		out := map[string]any{"_id": "mongo", "id": repo.id}
		for _, e := range exp {
			switch e {
			case "sha":
				out["sha"] = sha
			case "gated":
				out["gated"] = gated
			case "downloadsAllTime":
				out["downloadsAllTime"] = 7
			}
		}
		writeJSON(w, r, out)
		return
	}
	var siblings []map[string]any
	names := make([]string, 0, len(files))
	for p := range files {
		names = append(names, p)
	}
	sort.Strings(names)
	for _, p := range names {
		s := map[string]any{"rfilename": p}
		if q.Get("blobs") == "true" {
			f := files[p]
			s["blobId"], s["size"] = gitSHA1(f.body), len(f.body)
			if f.lfs {
				s["lfs"] = map[string]any{"sha256": sum256(f.body), "size": len(f.body), "pointerSize": 131}
			}
		}
		siblings = append(siblings, s)
	}
	writeJSON(w, r, map[string]any{"_id": "mongo", "id": repo.id, "sha": sha, "gated": gated, "downloads": 1, "siblings": siblings})
}

func (u *fakeHub) tree(w http.ResponseWriter, r *http.Request, repo *hubRepo, sha string, files map[string]hubFile, dir string) {
	q := r.URL.Query()
	recursive := q.Get("recursive") == "true"
	var entries []map[string]any
	dirs := map[string]bool{}
	names := make([]string, 0, len(files))
	for p := range files {
		names = append(names, p)
	}
	sort.Strings(names)
	found := dir == ""
	for _, p := range names {
		rel := p
		if dir != "" {
			if !strings.HasPrefix(p, dir+"/") {
				continue
			}
			found = true
			rel = strings.TrimPrefix(p, dir+"/")
		}
		if i := strings.IndexByte(rel, '/'); i >= 0 {
			d := strings.TrimPrefix(dir+"/"+rel[:i], "/")
			if !dirs[d] {
				dirs[d] = true
				entries = append(entries, map[string]any{"type": "directory", "oid": gitSHA1([]byte(d)), "size": 0, "path": d})
			}
			if !recursive {
				continue
			}
		}
		entries = append(entries, entryJSON(p, files[p]))
	}
	if !found {
		hubError(w, http.StatusNotFound, "EntryNotFound", dir+" does not exist", "")
		return
	}
	size := u.pageSize
	if l, err := strconv.Atoi(q.Get("limit")); err == nil && l < size {
		size = l
	}
	off := 0
	if c := q.Get("cursor"); c != "" {
		b, _ := base64.StdEncoding.DecodeString(c)
		off, _ = strconv.Atoi(string(b))
	}
	end := min(off+size, len(entries))
	if end < len(entries) {
		next := url.Values{"expand": {q.Get("expand")}, "recursive": {q.Get("recursive")}, "limit": {strconv.Itoa(size)},
			"cursor": {base64.StdEncoding.EncodeToString([]byte(strconv.Itoa(end)))}}
		where := ""
		if dir != "" {
			where = "/" + url.PathEscape(dir)
		}
		w.Header().Set("Link", "<"+u.URL+"/api/"+typeOf(repo.dataset)+"/"+repo.id+"/tree/"+sha+where+"?"+next.Encode()+`>; rel="next"`)
	}
	writeJSON(w, r, entries[off:end])
}

// serveResolve answers HEAD and GET of a file the way the Hub does
// (survey §8.1).
func (u *fakeHub) serveResolve(w http.ResponseWriter, r *http.Request, typ string, segs []string) {
	n := 2
	if len(segs) > 1 && segs[1] == "resolve" {
		n = 1
	}
	if len(segs) < n+3 || segs[n] != "resolve" {
		http.NotFound(w, r)
		return
	}
	repo, _, canon := u.find(typ, segs)
	if canon != "" || repo == nil {
		w.Header().Set("WWW-Authenticate", `Bearer realm="Authentication required"`)
		hubError(w, http.StatusUnauthorized, "", "Invalid username or password.", "")
		return
	}
	rev, _ := url.PathUnescape(segs[n+1])
	sha, ok := u.resolveRev(repo, rev)
	if !ok {
		hubError(w, http.StatusNotFound, "RevisionNotFound", "Invalid rev id: "+rev, "")
		return
	}
	p, _ := url.PathUnescape(strings.Join(segs[n+2:], "/"))
	u.mu.Lock()
	f, ok := repo.commits[sha][p]
	u.mu.Unlock()
	if !ok {
		hubError(w, http.StatusNotFound, "EntryNotFound", "Entry not found", sha)
		return
	}
	if repo.gated != "" && p != "README.md" && r.Header.Get("Authorization") != "Bearer "+u.token {
		w.Header().Set("WWW-Authenticate", `Bearer realm="Authentication required"`)
		hubError(w, http.StatusUnauthorized, "GatedRepo", "Access to model "+repo.id+" is restricted.", "")
		return
	}
	h := w.Header()
	h.Set("X-Repo-Commit", sha)
	h.Set("Accept-Ranges", "bytes")
	if f.lfs {
		x := xetOf(f.body)
		h.Set("X-Linked-Size", strconv.Itoa(len(f.body)))
		h.Set("X-Linked-Etag", `"`+sum256(f.body)+`"`)
		h.Set("X-Xet-Hash", x)
		h.Set("Link", "<"+u.URL+"/api/"+typ+"/"+repo.id+"/xet-read-token/"+sha+`>; rel="xet-auth", <https://cas-server.xethub.hf.co/v1/reconstructions/`+x+`>; rel="xet-reconstruction-info"`)
		h.Set("Cache-Control", "no-store")
		http.Redirect(w, r, u.cdn.URL+"/xet-bridge-us/mongo/"+x+"?"+url.Values{"p": {typ + "/" + repo.id + "/" + p}}.Encode(), http.StatusFound)
		return
	}
	h.Set("X-Linked-Etag", `"`+gitSHA1(f.body)+`"`)
	h.Set("Content-Disposition", "inline")
	http.Redirect(w, r, "/api/resolve-cache/"+typ+"/"+repo.id+"/"+sha+"/"+escapePath(p)+"?etag=%22"+gitSHA1(f.body)+"%22", http.StatusTemporaryRedirect)
}

func (u *fakeHub) bytesOf(typ, id, sha, p string) ([]byte, bool) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if b, ok := u.alter[p]; ok {
		return b, true
	}
	r, ok := u.repos[typ+"/"+id]
	if !ok {
		return nil, false
	}
	f, ok := r.commits[sha][p]
	return f.body, ok
}

func (u *fakeHub) serveResolveCache(w http.ResponseWriter, r *http.Request, segs []string) {
	if len(segs) < 5 {
		http.NotFound(w, r)
		return
	}
	typ, id, sha := segs[0], segs[1]+"/"+segs[2], segs[3]
	p, _ := url.PathUnescape(strings.Join(segs[4:], "/"))
	b, ok := u.bytesOf(typ, id, sha, p)
	if !ok {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("ETag", `"`+gitSHA1(b)+`"`)
	w.Header().Set("X-Repo-Commit", sha)
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	http.ServeContent(w, r, "", time.Time{}, strings.NewReader(string(b)))
}

// serveCDN is the CDN: it names a file by its Xet hash (survey §8.1).
func (u *fakeHub) serveCDN(w http.ResponseWriter, r *http.Request) {
	u.record(r, "cdn")
	p := r.URL.Query().Get("p")
	segs := strings.SplitN(p, "/", 4)
	if len(segs) < 4 {
		http.NotFound(w, r)
		return
	}
	var body []byte
	u.mu.Lock()
	for _, repo := range u.repos {
		if typeOf(repo.dataset) != segs[0] || repo.id != segs[1]+"/"+segs[2] {
			continue
		}
		for _, files := range repo.commits {
			if f, ok := files[segs[3]]; ok && xetOf(f.body) == strings.TrimPrefix(r.URL.Path, "/xet-bridge-us/mongo/") {
				body = f.body
			}
		}
	}
	if b, ok := u.alter[segs[3]]; ok {
		body = b
	}
	u.mu.Unlock()
	if body == nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("ETag", `"`+xetOf(body)+`"`)
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", "inline")
	http.ServeContent(w, r, "", time.Time{}, strings.NewReader(string(body)))
}

// clock is a time source the tests move by hand.
type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *clock) advance(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

type noIndexer struct{}

func (noIndexer) Upsert(index.Row) error      { return nil }
func (noIndexer) Delete(_, _, _ string) error { return nil }

// aliasPrefix is a second path the rig's front answers the repo under, as
// the server does for an alias.
const aliasPrefix = "/repository/hf-proxy"

// rig is the format over a real engine, a real store and a fake Hub,
// behind a front that strips the repo prefix the way the server does.
type rig struct {
	t      *testing.T
	hub    *fakeHub
	eng    *cache.Engine
	st     *store.FS
	repo   *config.Repo
	fmt    *Format
	reg    *metrics.Registry
	events *metrics.Events
	clock  *clock
	front  *httptest.Server
	h      *repoHandler

	mu      sync.Mutex
	answers []cache.Outcome
}

// newRig builds the rig; edit, when given, changes the repo before the
// engine is built (its policy, its upstream's auth).
func newRig(t *testing.T, edit func(*config.Repo)) *rig {
	t.Helper()
	st, err := store.OpenFS(t.TempDir(), store.FSOptions{AllowCaseInsensitive: true})
	if err != nil {
		t.Fatal(err)
	}
	hub := newHub(t)
	g := &rig{
		t: t, hub: hub, st: st, events: metrics.NewEvents(), reg: metrics.NewRegistry(),
		clock: &clock{t: time.Date(2026, 9, 28, 12, 0, 0, 0, time.UTC)},
		repo: &config.Repo{Name: "hf", Format: config.FormatHF, Refuse: []string{config.HFClassPickle, config.HFClassRemoteCode},
			Upstreams: []*config.Upstream{{
				Name: "huggingface.co", URL: hub.URL + "/", TTL: config.TTL{D: 10 * time.Minute},
				NotFoundTTL: config.Duration(10 * time.Minute), MaxDownloads: 8,
			}}},
	}
	if edit != nil {
		edit(g.repo)
	}
	cfg := &config.Config{Repos: []*config.Repo{g.repo}}
	g.eng, err = cache.New(cache.Options{
		Config: cfg, Store: st, Index: noIndexer{}, Registry: metrics.NewRegistry(),
		Tallies: metrics.NewTallies(), Events: g.events, Now: g.clock.now,
		OnRequest: func(_ *http.Request, _ string, o cache.Outcome, _ time.Duration) {
			g.mu.Lock()
			g.answers = append(g.answers, o)
			g.mu.Unlock()
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	g.fmt = New(format.Deps{Engine: g.eng, Events: g.events, Now: g.clock.now, Registry: g.reg})
	g.h = g.fmt.Handler(g.repo).(*repoHandler)
	h := g.h
	own := http.StripPrefix("/hf", h)
	alias := http.StripPrefix(aliasPrefix, h)
	g.front = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, aliasPrefix+"/") {
			alias.ServeHTTP(w, format.WithPrefix(r, aliasPrefix))
			return
		}
		own.ServeHTTP(w, r)
	}))
	t.Cleanup(func() {
		g.front.Close()
		g.settle()
		g.eng.Close()
		st.Close()
	})
	return g
}

// do sends one request to the front and reads the whole answer; header is
// name, value pairs. Redirects are not followed.
func (g *rig) do(method, path, body string, header ...string) (*http.Response, string) {
	g.t.Helper()
	var rd io.Reader
	if body != "" {
		rd = strings.NewReader(body)
	}
	req, err := http.NewRequest(method, g.front.URL+path, rd)
	if err != nil {
		g.t.Fatal(err)
	}
	for i := 0; i+1 < len(header); i += 2 {
		req.Header.Set(header[i], header[i+1])
	}
	resp, err := http.DefaultTransport.RoundTrip(req)
	if err != nil {
		g.t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		g.t.Fatalf("%s %s: %v", method, path, err)
	}
	g.checkDiscipline(path, resp)
	return resp, string(b)
}

func (g *rig) get(path string, header ...string) (*http.Response, string) {
	g.t.Helper()
	return g.do(http.MethodGet, path, "", header...)
}

func (g *rig) head(path string, header ...string) *http.Response {
	g.t.Helper()
	resp, _ := g.do(http.MethodHead, path, "", header...)
	return resp
}

// checkDiscipline is spec §10's check on every answer the tests see: no
// Xet header, no xet link, no Location off the mirror (U24).
func (g *rig) checkDiscipline(path string, resp *http.Response) {
	g.t.Helper()
	for k := range resp.Header {
		if strings.HasPrefix(strings.ToLower(k), "x-xet") {
			g.t.Errorf("%s: answered with %s", path, k)
		}
	}
	for _, l := range resp.Header.Values("Link") {
		if strings.Contains(l, "xet") || !strings.HasPrefix(l, "<"+g.front.URL+"/") {
			g.t.Errorf("%s: answered with Link %s", path, l)
		}
	}
	if loc := resp.Header.Get("Location"); loc != "" && !onMirror(loc) {
		g.t.Errorf("%s: answered with Location %s", path, loc)
	}
}

// settle waits until the engine has no download in progress, the
// background fills included.
func (g *rig) settle() {
	g.t.Helper()
	eventually(g.t, "the downloads to end", func() bool {
		for _, r := range g.eng.Status().Repos {
			if r.DownloadsInFlight != 0 {
				return false
			}
		}
		return len(g.h.background) == 0
	})
}

func (g *rig) held(key string) *store.Meta {
	m, err := g.st.Stat(ctx, store.ID{Repo: "hf", Upstream: "huggingface.co", Key: key})
	if err != nil {
		return nil
	}
	return m
}

func (g *rig) heldKeys() []string {
	var out []string
	err := g.st.Walk(ctx, func(m *store.Meta) error {
		out = append(out, m.Key)
		return nil
	})
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		g.t.Fatal(err)
	}
	sort.Strings(out)
	return out
}

func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

// tokenAuth builds a resolved bearer credential through the configuration
// loader, the only way to set its secret.
func tokenAuth(t *testing.T, token string) *config.Auth {
	t.Helper()
	path := filepath.Join(t.TempDir(), "k.yaml")
	text := "data: /d\nrepos: { tools: { format: raw, upstreams: [ { name: a, url: \"https://x.example/\", auth: { token_env: TOK } } ] } }\n"
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(config.Options{Path: path, Getenv: func(k string) (string, bool) { return token, k == "TOK" }})
	if err != nil {
		t.Fatal(err)
	}
	return cfg.Repo("tools").Upstreams[0].Auth
}
