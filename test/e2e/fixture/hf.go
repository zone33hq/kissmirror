package fixture

import (
	"bytes"
	"compress/gzip"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// Hub is the fixture of the hf rows (AI spec §5 to §10):
// the read side of the Hugging Face Hub over generated repositories,
// answering as the live Hub answered on 2026-09-28, header for header where
// a client reads the header. A second listener is the "CDN" that LFS and Xet
// files redirect to, and it also plays the Xet CAS server. It never reaches
// the network.
//
// What it serves:
//   - GET /api/{models,datasets}/<id>[/revision/<rev>], with ?blobs=true and
//     ?expand[]=..., a weak ETag and a 304 on If-None-Match;
//   - GET .../tree/<rev>[/<path>], pages of at most 1 000 entries (50 with
//     expand=true) and an absolute Link rel="next" with a cursor tied to the
//     commit;
//   - POST .../paths-info/<rev>, GET .../refs, GET .../commits/<rev>, GET
//     .../discussions (none) and GET .../xet-read-token/<rev>;
//   - HEAD and GET /[datasets/]<id>/resolve/<rev>/<path>: a relative 307 to
//     /api/resolve-cache/... for a regular file (X-Linked-Etag the git
//     sha1, X-Linked-Size), a 302 to the CDN for an LFS file (X-Linked-Etag the sha256,
//     X-Linked-Size, X-Xet-Hash and the xet Link rels);
//   - the legacy ids and case variants: a relative 307 to the canonical id,
//     except a legacy model id on resolve, which is served in place;
//   - the errors: 401 with no code for an unknown repository asked
//     anonymously, 404 RepositoryNotFound with the token, 404
//     RevisionNotFound, 404 EntryNotFound (X-Repo-Commit on a HEAD), 401
//     GatedRepo for a gated file without the token, 401 with no code for a
//     wrong token, 400 for a bad tree limit or cursor.
//
// Counts are kept per family (the org of the repository id) and keyed
// "<class> <method> <escaped path>", the class being one of HubAPI,
// HubResolve, HubCDN and HubXet: a row asserts, say, that the warm run
// reached no HubResolve and that HubXet stayed at zero.
type Hub struct {
	Headers // what it and its CDN were sent: the matrix greps it for client tokens

	opts HubOptions

	repos    map[string]*HFRepo // "<type>:<lowercased id>"
	legacy   map[string]*HFRepo // "<type>:<lowercased legacy id>"
	families map[string]string  // lowercased family -> family
	xet      map[string]*hubBlob

	mu      sync.Mutex
	counts  map[string]Counts // family -> counts
	mode    BodyMode
	refMode BodyMode // the answers to a ref's info (SetRefBodyMode)
	release chan struct{}
	begun   chan string

	srv *httptest.Server
	cdn *httptest.Server
}

// hubBlob is an LFS file and the repository it was first built for.
type hubBlob struct {
	repo *HFRepo
	file *HFFile
}

// HubOptions configures a fixture Hub.
type HubOptions struct {
	// Families are the repository sets served, each deterministic in its
	// name, which is also the org of its repositories (HFFamily).
	Families []string
	// Token, when set, is the upstream token: sent as "Authorization: Bearer
	// <Token>", it opens the gated repositories and turns the anonymous 401
	// of an unknown repository into a 404. Any other bearer token is refused
	// with a 401, as the Hub refuses a revoked one.
	Token string
}

// The request classes of Hub counts.
const (
	HubAPI     = "api"     // /api/..., except the two below
	HubResolve = "resolve" // /<id>/resolve/... and /api/resolve-cache/...
	HubCDN     = "cdn"     // the CDN host
	HubXet     = "xet"     // xet-read-token, and the CAS on the CDN host
)

// Class totals the counts of one request class.
func (c Counts) Class(class string) int { return c.WithPrefix(class + " ") }

// HubKey is the count key of a request.
func HubKey(class, method, escapedPath string) string {
	return class + " " + method + " " + escapedPath
}

// hubTreePage and hubTreeExpandPage are the Hub's tree page sizes; a client
// limit above hubTreePage is refused.
const (
	hubTreePage       = 1000
	hubTreeExpandPage = 50
)

// hubMaxPathsInfo bounds a paths-info request body.
const hubMaxPathsInfo = 1 << 20

// NewHub builds a Hub and its repositories without starting a listener.
func NewHub(o HubOptions) *Hub {
	h := &Hub{
		opts: o, repos: map[string]*HFRepo{}, legacy: map[string]*HFRepo{}, families: map[string]string{},
		xet: map[string]*hubBlob{}, counts: map[string]Counts{},
		release: make(chan struct{}), begun: make(chan string, 64),
	}
	for _, f := range o.Families {
		h.families[strings.ToLower(f)] = f
		for _, r := range buildHFFamily(f) {
			h.repos[r.Type+":"+strings.ToLower(r.ID)] = r
			if r.Legacy != "" {
				h.legacy[r.Type+":"+strings.ToLower(r.Legacy)] = r
			}
			for _, c := range r.commits {
				for _, file := range c.Files {
					if _, ok := h.xet[file.XetHash]; file.LFS && !ok {
						h.xet[file.XetHash] = &hubBlob{r, file}
					}
				}
			}
		}
	}
	return h
}

// StartHub runs a Hub and its CDN on loopback listeners for the duration of
// the test. Only KissMirror talks to them, so loopback is enough.
func StartHub(t testing.TB, o HubOptions) *Hub {
	t.Helper()
	h := NewHub(o)
	h.srv = httptest.NewServer(h.wrap(h.Handler()))
	h.cdn = httptest.NewServer(h.wrap(h.CDNHandler()))
	t.Cleanup(h.Stop)
	return h
}

// URL is the Hub's base URL, what an hf upstream points at.
func (h *Hub) URL() string {
	if h.srv == nil {
		return ""
	}
	return h.srv.URL
}

// CDNURL is the base URL of the CDN host, where LFS files redirect to. It
// names the loopback listener "localhost" rather than 127.0.0.1: a
// different host name, as us.aws.cdn.hf.co is, since huggingface_hub
// follows a HEAD's redirect to the same host name, port aside
// (_is_same_or_hub_host), and stops at one to another host.
func (h *Hub) CDNURL() string {
	if h.cdn == nil {
		return ""
	}
	return strings.Replace(h.cdn.URL, "127.0.0.1", "localhost", 1)
}

// Stop closes the listeners. The counts stay readable afterwards. A held
// body is let go first, so that closing the server does not wait on it.
func (h *Hub) Stop() {
	h.Release()
	for _, s := range []**httptest.Server{&h.srv, &h.cdn} {
		if *s != nil {
			(*s).Close()
			*s = nil
		}
	}
}

// Model and Dataset are a repository by its canonical id, or nil.
func (h *Hub) Model(id string) *HFRepo   { return h.repos[HFModel+":"+strings.ToLower(id)] }
func (h *Hub) Dataset(id string) *HFRepo { return h.repos[HFDataset+":"+strings.ToLower(id)] }

// Ref is the commit a ref of a repository points at now, "" when none.
func (h *Hub) Ref(r *HFRepo, ref string) string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return r.refs[ref]
}

// SetBranch points a ref, "main" or any other, of the family's repository
// that holds commit sha at that commit: how a repository publishes a new
// commit, or rewinds, under a name a client asks for (AI spec §6.2).
func (h *Hub) SetBranch(family, rev, sha string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, r := range h.repos {
		if r.Family == family && r.byID[sha] != nil {
			r.refs[rev] = sha
			return nil
		}
	}
	return fmt.Errorf("fixture: no repository of family %q holds commit %s", family, sha)
}

// Counts is the request counter of one family as it stands. Requests for no
// family (an id whose org is not a family, the CAS, a bad path) are under "".
func (h *Hub) Counts(family string) Counts {
	h.mu.Lock()
	defer h.mu.Unlock()
	return maps.Clone(h.counts[family])
}

func (h *Hub) count(family, class string, r *http.Request) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.counts[family] == nil {
		h.counts[family] = Counts{}
	}
	h.counts[family][HubKey(class, r.Method, r.URL.EscapedPath())]++
}

// SetBodyMode changes how CDN bodies are sent from now on (the crash suite's
// slow and cut fills, as Registry.SetBodyMode).
func (h *Hub) SetBodyMode(m BodyMode) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.mode = m
	if m == BodySlow {
		select {
		case <-h.release:
			h.release = make(chan struct{})
		default:
		}
	}
}

// SetRefBodyMode changes how the info of a branch or a tag (GET
// .../revision/<rev> with rev no full commit sha) is sent from now on: the
// crash suite holds a ref's revalidation in the middle of its answer. A
// commit's info is never held.
func (h *Hub) SetRefBodyMode(m BodyMode) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.refMode = m
	if m == BodySlow {
		select {
		case <-h.release:
			h.release = make(chan struct{})
		default:
		}
	}
}

// Begun delivers the path of every slow body, a CDN path or a ref's API
// path, once its first half is out.
func (h *Hub) Begun() <-chan string { return h.begun }

// Release lets every held body finish and sends whole bodies from then on.
func (h *Hub) Release() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.mode, h.refMode = BodyWhole, BodyWhole
	select {
	case <-h.release:
	default:
		close(h.release)
	}
}

// Handler is the Hub as an http.Handler. It is not a ServeMux, which would
// clean the paths the Hub is asked for with "//" or "..": the Hub answers
// those itself, and so does the fixture.
func (h *Hub) Handler() http.Handler { return http.HandlerFunc(h.serve) }

// CDNHandler is the CDN host as an http.Handler.
func (h *Hub) CDNHandler() http.Handler { return http.HandlerFunc(h.serveCDN) }

// hubRoute is a request parsed.
type hubRoute struct {
	idSegs  []string // the id as spelled, decoded
	repo    *HFRepo  // nil for an unknown repository
	legacy  bool     // the id is the repository's legacy id
	rawRest []string // the raw segments after the id
	family  string
}

func (rt *hubRoute) spelled() string { return strings.Join(rt.idSegs, "/") }

// canonical reports whether the id was spelled byte for byte as the
// repository's canonical id (or its legacy id).
func (rt *hubRoute) canonical() bool {
	if rt.legacy {
		return rt.spelled() == rt.repo.Legacy
	}
	return rt.spelled() == rt.repo.ID
}

// apiActions are the words after an id on the API, which tell a
// one-segment id from a two-segment one when the repository is unknown.
var apiActions = map[string]bool{"revision": true, "tree": true, "paths-info": true, "refs": true, "commits": true,
	"discussions": true, "xet-read-token": true}

// route finds the repository whose id starts segs: a known two-segment id,
// else a known legacy id, else, for an unknown repository, two segments
// unless the second is an action word.
func (h *Hub) route(typ string, segs []string, isAction func(string) bool) *hubRoute {
	rt := &hubRoute{}
	dec := unescape
	if len(segs) >= 2 {
		id := dec(segs[0]) + "/" + dec(segs[1])
		if r := h.repos[typ+":"+strings.ToLower(id)]; r != nil {
			rt.idSegs, rt.repo, rt.rawRest = []string{dec(segs[0]), dec(segs[1])}, r, segs[2:]
		}
	}
	if rt.repo == nil && len(segs) >= 1 {
		if r := h.legacy[typ+":"+strings.ToLower(dec(segs[0]))]; r != nil {
			rt.idSegs, rt.repo, rt.legacy, rt.rawRest = []string{dec(segs[0])}, r, true, segs[1:]
		}
	}
	if rt.repo == nil {
		if len(segs) >= 2 && !isAction(segs[1]) {
			rt.idSegs, rt.rawRest = []string{dec(segs[0]), dec(segs[1])}, segs[2:]
		} else if len(segs) >= 1 {
			rt.idSegs, rt.rawRest = []string{dec(segs[0])}, segs[1:]
		}
	}
	if rt.repo != nil {
		rt.family = rt.repo.Family
	} else if len(rt.idSegs) > 0 {
		rt.family = h.families[strings.ToLower(rt.idSegs[0])]
	}
	return rt
}

func (h *Hub) serve(w http.ResponseWriter, r *http.Request) {
	segs := strings.Split(strings.TrimPrefix(r.URL.EscapedPath(), "/"), "/")
	switch {
	case segs[0] == "api" && len(segs) > 1 && segs[1] == "resolve-cache":
		h.serveResolveCache(w, r, segs[2:])
	case segs[0] == "api":
		h.serveAPI(w, r, segs[1:])
	case segs[0] == "datasets":
		h.serveResolve(w, r, HFDataset, segs[1:])
	default:
		h.serveResolve(w, r, HFModel, segs)
	}
}

// authorised applies the token: none is anonymous, the configured one opens
// everything, any other is refused as the Hub refuses a bad token.
func (h *Hub) authorised(w http.ResponseWriter, r *http.Request, asJSON bool) (token, ok bool) {
	a := r.Header.Get("Authorization")
	if a == "" {
		return false, true
	}
	tok, isBearer := strings.CutPrefix(a, "Bearer ")
	if isBearer && h.opts.Token != "" && subtle.ConstantTimeCompare([]byte(tok), []byte(h.opts.Token)) == 1 {
		return true, true
	}
	w.Header().Set("WWW-Authenticate", `Bearer realm="Authentication required", charset="UTF-8"`)
	hubError(w, r, http.StatusUnauthorized, "", "Invalid credentials in Authorization header", asJSON)
	return false, false
}

// unknownRepo is the Hub's answer for a repository it does not show: to an
// anonymous client a 401 with no error code, the same as a private
// repository; with a token, a 404 RepositoryNotFound.
func unknownRepo(w http.ResponseWriter, r *http.Request, token, asJSON bool) {
	if token {
		hubError(w, r, http.StatusNotFound, "RepoNotFound", "Repository not found", asJSON)
		return
	}
	w.Header().Set("WWW-Authenticate", `Bearer realm="Authentication required", charset="UTF-8"`)
	hubError(w, r, http.StatusUnauthorized, "", "Invalid username or password.", asJSON)
}

// gatedRefusal is the Hub's refusal of a gated file (401, not 403).
func gatedRefusal(w http.ResponseWriter, r *http.Request, repo *HFRepo, asJSON bool) {
	w.Header().Set("WWW-Authenticate", `Bearer realm="Authentication required", charset="UTF-8"`)
	hubError(w, r, http.StatusUnauthorized, "GatedRepo", fmt.Sprintf("Access to %s %s is restricted. You must have access "+
		"to it and be authenticated to access it. Please log in.", repo.Type, repo.ID), asJSON)
}

// gatedPublic are the files of a gated repository anyone may read.
func gatedPublic(file string) bool { return file == "README.md" }

func (h *Hub) serveAPI(w http.ResponseWriter, r *http.Request, segs []string) {
	var typ string
	switch segs[0] {
	case "models":
		typ = HFModel
	case "datasets":
		typ = HFDataset
	default:
		h.count("", HubAPI, r)
		pageNotFound(w, r)
		return
	}
	rt := h.route(typ, segs[1:], func(s string) bool { return apiActions[s] })
	class := HubAPI
	if len(rt.rawRest) > 0 && rt.rawRest[0] == "xet-read-token" {
		class = HubXet
	}
	h.count(rt.family, class, r)
	token, ok := h.authorised(w, r, true)
	if !ok {
		return
	}
	if len(rt.idSegs) == 0 {
		pageNotFound(w, r)
		return
	}
	if rt.repo == nil {
		unknownRepo(w, r, token, true)
		return
	}
	if rt.legacy || !rt.canonical() {
		// A legacy id or a case variant: a relative 307 to the canonical
		// id that keeps the rest of the path and the query.
		loc := "/api/" + typ + "s/" + rt.repo.ID
		if len(rt.rawRest) > 0 {
			loc += "/" + strings.Join(rt.rawRest, "/")
		}
		if r.URL.RawQuery != "" {
			loc += "?" + r.URL.RawQuery
		}
		redirect(w, r, http.StatusTemporaryRedirect, loc)
		return
	}
	repo, rest := rt.repo, rt.rawRest
	if len(rest) == 0 {
		h.serveInfo(w, r, repo, "main")
		return
	}
	switch {
	case rest[0] == "revision" && len(rest) == 2:
		h.serveInfo(w, r, repo, unescape(rest[1]))
	case rest[0] == "tree" && len(rest) >= 2:
		h.serveTree(w, r, repo, unescape(rest[1]), rest[2:])
	case rest[0] == "paths-info" && len(rest) == 2 && r.Method == http.MethodPost:
		h.servePathsInfo(w, r, repo, token, unescape(rest[1]))
	case rest[0] == "refs" && len(rest) == 1:
		h.serveRefs(w, r, repo)
	case rest[0] == "commits" && len(rest) == 2:
		h.serveCommits(w, r, repo, unescape(rest[1]))
	case rest[0] == "discussions" && len(rest) == 1:
		// None: transformers lists them looking for a safetensors
		// conversion of a pickle-only model.
		writeJSON(w, r, []byte(`{"discussions":[],"count":0,"start":0,"numClosedDiscussions":0}`))
	case rest[0] == "xet-read-token" && len(rest) == 2:
		h.serveXetToken(w, r, repo, token, unescape(rest[1]))
	default:
		pageNotFound(w, r)
	}
}

func unescape(s string) string {
	d, err := url.PathUnescape(s)
	if err != nil {
		return s
	}
	return d
}

// commitOf resolves a revision: a ref by name, or a full commit sha of the
// repository.
func (h *Hub) commitOf(repo *HFRepo, rev string) *HFCommit {
	h.mu.Lock()
	sha, ok := repo.refs[rev]
	h.mu.Unlock()
	if ok {
		return repo.byID[sha]
	}
	return repo.byID[rev]
}

var fullSHA = regexp.MustCompile(`^[0-9a-f]{40}$`)

func (h *Hub) serveInfo(w http.ResponseWriter, r *http.Request, repo *HFRepo, rev string) {
	c := h.commitOf(repo, rev)
	if c == nil {
		hubError(w, r, http.StatusNotFound, "RevisionNotFound", "Invalid rev id: "+rev, true)
		return
	}
	q := r.URL.Query()
	doc := h.info(repo, c, q.Get("blobs") == "true", q.Get("securityStatus") == "true")
	if expand := q["expand[]"]; len(expand) > 0 {
		var all map[string]json.RawMessage
		json.Unmarshal(doc, &all)
		var b bytes.Buffer
		b.WriteString(`{"_id":` + string(all["_id"]) + `,"id":` + string(all["id"]))
		for _, k := range expand {
			v, known := all[k]
			if !known {
				hubError(w, r, http.StatusBadRequest, "", "Invalid expand parameter: "+k, true)
				return
			}
			name, _ := json.Marshal(k)
			b.WriteString("," + string(name) + ":" + string(v))
		}
		b.WriteString("}")
		doc = b.Bytes()
	}
	h.mu.Lock()
	mode, release := h.refMode, h.release
	h.mu.Unlock()
	if mode != BodyWhole && r.Method == http.MethodGet && !fullSHA.MatchString(rev) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("ETag", expressETag(doc))
		h.hold(w, r, r.URL.EscapedPath(), doc, mode, release)
		return
	}
	writeJSON(w, r, doc)
}

// hfSibling is one file of an info document; blobs=true adds the hashes.
type hfSibling struct {
	RFilename string  `json:"rfilename"`
	BlobID    string  `json:"blobId,omitempty"`
	Size      *int    `json:"size,omitempty"`
	LFS       *hfLFS1 `json:"lfs,omitempty"`
}

type hfLFS1 struct {
	SHA256      string `json:"sha256"`
	Size        int    `json:"size"`
	PointerSize int    `json:"pointerSize"`
}

// info is the Hub's info document of a commit, in the Hub's field order.
func (h *Hub) info(repo *HFRepo, c *HFCommit, blobs, security bool) []byte {
	var siblings []hfSibling
	var used int64
	for _, f := range c.Files {
		s := hfSibling{RFilename: f.Path}
		used += int64(len(f.Bytes))
		if blobs {
			size := len(f.Bytes)
			s.BlobID, s.Size = f.BlobID, &size
			if f.LFS {
				s.LFS = &hfLFS1{f.SHA256, size, f.PointerSize}
			}
		}
		siblings = append(siblings, s)
	}
	var gated any = false
	if repo.Gated != "" {
		gated = repo.Gated
	}
	author := repo.ID[:strings.IndexByte(repo.ID, '/')]
	stamp := func(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05.000Z") }
	type kv struct {
		k string
		v any
	}
	var fields []kv
	if repo.Type == HFModel {
		fields = []kv{{"_id", repo.MongoID}, {"id", repo.ID}, {"private", false}}
		for _, k := range []string{"pipeline_tag", "library_name"} {
			if v, ok := repo.card[k]; ok {
				fields = append(fields, kv{k, v})
			}
		}
		fields = append(fields, kv{"tags", []string{"transformers", "region:us"}}, kv{"downloads", 0}, kv{"likes", 0},
			kv{"modelId", repo.ID}, kv{"author", author}, kv{"sha", c.SHA}, kv{"lastModified", stamp(c.Date)},
			kv{"gated", gated}, kv{"disabled", false})
		if v, ok := repo.card["config"]; ok {
			fields = append(fields, kv{"config", v})
		}
		fields = append(fields, kv{"siblings", siblings}, kv{"spaces", []string{}}, kv{"createdAt", stamp(wheelEpoch)})
		if v, ok := repo.card["safetensors"]; ok {
			fields = append(fields, kv{"safetensors", v})
		}
	} else {
		fields = []kv{{"_id", repo.MongoID}, {"id", repo.ID}, {"author", author}, {"sha", c.SHA},
			{"lastModified", stamp(c.Date)}, {"private", false}, {"gated", gated}, {"disabled", false},
			{"tags", []string{"format:parquet", "region:us"}}, {"downloads", 0}, {"likes", 0},
			{"siblings", siblings}, {"createdAt", stamp(wheelEpoch)}}
	}
	fields = append(fields, kv{"usedStorage", used})
	if security {
		fields = append(fields, kv{"securityRepoStatus", map[string]any{"scansDone": true, "filesWithIssues": []any{}}})
	}
	var b bytes.Buffer
	b.WriteString("{")
	for i, f := range fields {
		if i > 0 {
			b.WriteString(",")
		}
		b.Write(mustJSON(f.k))
		b.WriteString(":")
		b.Write(mustJSON(f.v))
	}
	b.WriteString("}")
	return b.Bytes()
}

// hfEntry is one entry of a tree page or a paths-info answer.
type hfEntry struct {
	Type    string    `json:"type"`
	OID     string    `json:"oid"`
	Size    int       `json:"size"`
	LFS     *hfLFS2   `json:"lfs,omitempty"`
	XetHash string    `json:"xetHash,omitempty"`
	Path    string    `json:"path"`
	Last    *hfLast   `json:"lastCommit,omitempty"`
	Scan    *hfStatus `json:"securityFileStatus,omitempty"`
}

type hfLFS2 struct {
	OID         string `json:"oid"`
	Size        int    `json:"size"`
	PointerSize int    `json:"pointerSize"`
}

type hfLast struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	Date  string `json:"date"`
}

type hfStatus struct {
	Status string `json:"status"`
}

func (h *Hub) entry(c *HFCommit, p string, expand bool) hfEntry {
	var e hfEntry
	if f := c.byPath[p]; f != nil {
		e = hfEntry{Type: "file", OID: f.BlobID, Size: len(f.Bytes), Path: p}
		if f.LFS {
			e.LFS, e.XetHash = &hfLFS2{f.SHA256, len(f.Bytes), f.PointerSize}, f.XetHash
		}
	} else {
		e = hfEntry{Type: "directory", OID: c.treeOID(p), Path: p}
	}
	if expand {
		last := lastCommit(c, p)
		e.Last = &hfLast{last.SHA, last.Title, last.Date.UTC().Format("2006-01-02T15:04:05.000Z")}
		if e.Type == "file" {
			e.Scan = &hfStatus{"safe"}
		}
	}
	return e
}

// lastCommit is the oldest commit of c's history from which p is unchanged.
func lastCommit(c *HFCommit, p string) *HFCommit {
	f := c.byPath[p]
	for c.parent != nil {
		pf := c.parent.byPath[p]
		if f != nil && (pf == nil || pf.BlobID != f.BlobID) || f == nil && !c.parent.dirs[p] {
			break
		}
		c = c.parent
	}
	return c
}

// listing is what a tree of dir holds: directories first, then files, each
// sorted by path, as the Hub lists them.
func (c *HFCommit) listing(dir string, recursive bool) []string {
	under := func(p string) bool {
		if dir == "" {
			return recursive || !strings.Contains(p, "/")
		}
		rest, ok := strings.CutPrefix(p, dir+"/")
		return ok && (recursive || !strings.Contains(rest, "/"))
	}
	var dirs, files []string
	for d := range c.dirs {
		if under(d) {
			dirs = append(dirs, d)
		}
	}
	for _, f := range c.Files {
		if under(f.Path) {
			files = append(files, f.Path)
		}
	}
	sort.Strings(dirs)
	return append(dirs, files...)
}

// treeCursor is the Hub's cursor: base64 of base64({"file_name","tree_oid"})
// and the offset, so it is only good for one tree of one
// commit.
func treeCursor(last, treeOID string, offset int) string {
	inner := base64.StdEncoding.EncodeToString(mustJSON(map[string]string{"file_name": last, "tree_oid": treeOID}))
	return base64.StdEncoding.EncodeToString([]byte(inner + ":" + strconv.Itoa(offset)))
}

func cursorOffset(cursor, treeOID string) (int, bool) {
	outer, err := base64.StdEncoding.DecodeString(cursor)
	if err != nil {
		return 0, false
	}
	inner, off, ok := strings.Cut(string(outer), ":")
	if !ok {
		return 0, false
	}
	doc, err := base64.StdEncoding.DecodeString(inner)
	if err != nil {
		return 0, false
	}
	var c struct {
		TreeOID string `json:"tree_oid"`
	}
	n, err := strconv.Atoi(off)
	if json.Unmarshal(doc, &c) != nil || err != nil || n < 0 || c.TreeOID != treeOID {
		return 0, false
	}
	return n, true
}

func (h *Hub) serveTree(w http.ResponseWriter, r *http.Request, repo *HFRepo, rev string, rawPath []string) {
	c := h.commitOf(repo, rev)
	if c == nil {
		hubError(w, r, http.StatusNotFound, "RevisionNotFound", "Invalid rev id: "+rev, true)
		return
	}
	var parts []string
	for _, s := range rawPath {
		if s != "" {
			parts = append(parts, unescape(s))
		}
	}
	dir := strings.Join(parts, "/")
	if dir != "" && !c.dirs[dir] {
		hubError(w, r, http.StatusNotFound, "EntryNotFound", fmt.Sprintf("%s does not exist on %q", dir, rev), true)
		return
	}
	q := r.URL.Query()
	recursive, expand := q.Get("recursive") == "true", q.Get("expand") == "true"
	limit := hubTreePage
	if expand {
		limit = hubTreeExpandPage
	}
	if l := q.Get("limit"); l != "" {
		n, err := strconv.Atoi(l)
		if err != nil || n < 1 || n > hubTreePage {
			hubError(w, r, http.StatusBadRequest, "", "✖ Invalid limit for index tree pagination", true)
			return
		}
		limit = n
	}
	all := c.listing(dir, recursive)
	offset := 0
	if cur := q.Get("cursor"); cur != "" {
		n, ok := cursorOffset(cur, c.treeOID(dir))
		if !ok || n > len(all) {
			hubError(w, r, http.StatusBadRequest, "", "Invalid cursor", true)
			return
		}
		offset = n
	}
	end := min(offset+limit, len(all))
	entries := []hfEntry{}
	for _, p := range all[offset:end] {
		entries = append(entries, h.entry(c, p, expand))
	}
	if end < len(all) {
		// The next link is absolute, with the query normalised and the
		// path and revision percent-encoded: huggingface_hub
		// follows it as it is, with no base URL.
		next := "http://" + r.Host + "/api/" + repo.Type + "s/" + repo.ID + "/tree/" + pathEscape(rev)
		if dir != "" {
			next += "/" + pathEscape(dir)
		}
		next += fmt.Sprintf("?expand=%t&recursive=%t&limit=%d&cursor=%s", expand, recursive, limit,
			url.QueryEscape(treeCursor(all[end-1], c.treeOID(dir), end)))
		w.Header().Set("Link", "<"+next+`>; rel="next"`)
	}
	writeJSON(w, r, mustJSON(entries))
}

func (h *Hub) servePathsInfo(w http.ResponseWriter, r *http.Request, repo *HFRepo, token bool, rev string) {
	if repo.Gated != "" && !token {
		gatedRefusal(w, r, repo, true)
		return
	}
	c := h.commitOf(repo, rev)
	if c == nil {
		hubError(w, r, http.StatusNotFound, "RevisionNotFound", "Invalid rev id: "+rev, true)
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, hubMaxPathsInfo+1))
	if err != nil || len(body) > hubMaxPathsInfo {
		hubError(w, r, http.StatusRequestEntityTooLarge, "", "request entity too large", true)
		return
	}
	var req struct {
		Paths  []string `json:"paths"`
		Expand bool     `json:"expand"`
	}
	if strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
		if json.Unmarshal(body, &req) != nil {
			hubError(w, r, http.StatusBadRequest, "", "Invalid JSON body", true)
			return
		}
	} else {
		form, err := url.ParseQuery(string(body))
		if err != nil {
			hubError(w, r, http.StatusBadRequest, "", "Invalid form body", true)
			return
		}
		req.Paths, req.Expand = form["paths"], form.Get("expand") == "true"
	}
	// Unknown paths are dropped silently.
	entries, seen := []hfEntry{}, map[string]bool{}
	for _, p := range req.Paths {
		p = strings.Trim(p, "/")
		if seen[p] || c.byPath[p] == nil && !c.dirs[p] {
			continue
		}
		seen[p] = true
		entries = append(entries, h.entry(c, p, req.Expand))
	}
	writeJSON(w, r, mustJSON(entries))
}

func (h *Hub) serveRefs(w http.ResponseWriter, r *http.Request, repo *HFRepo) {
	type ref struct {
		Name         string `json:"name"`
		Ref          string `json:"ref"`
		TargetCommit string `json:"targetCommit"`
	}
	branches, converts := []ref{}, []ref{}
	h.mu.Lock()
	for name, sha := range repo.refs {
		if conv, ok := strings.CutPrefix(name, "refs/convert/"); ok {
			converts = append(converts, ref{conv, name, sha})
		} else {
			branches = append(branches, ref{name, "refs/heads/" + name, sha})
		}
	}
	h.mu.Unlock()
	sort.Slice(branches, func(i, j int) bool { return branches[i].Name < branches[j].Name })
	sort.Slice(converts, func(i, j int) bool { return converts[i].Name < converts[j].Name })
	writeJSON(w, r, mustJSON(map[string]any{"tags": []ref{}, "branches": branches, "converts": converts}))
}

// serveCommits is a revision's history, newest first: transformers asks
// for it before it loads a pickle-only model, looking for a safetensors
// conversion.
func (h *Hub) serveCommits(w http.ResponseWriter, r *http.Request, repo *HFRepo, rev string) {
	c := h.commitOf(repo, rev)
	if c == nil {
		hubError(w, r, http.StatusNotFound, "RevisionNotFound", "Invalid rev id: "+rev, true)
		return
	}
	type author struct {
		User string `json:"user"`
	}
	type commit struct {
		ID      string   `json:"id"`
		Title   string   `json:"title"`
		Message string   `json:"message"`
		Authors []author `json:"authors"`
		Date    string   `json:"date"`
	}
	var out []commit
	for ; c != nil; c = c.parent {
		out = append(out, commit{c.SHA, c.Title, "", []author{{"kissmirror"}}, c.Date.UTC().Format("2006-01-02T15:04:05.000Z")})
	}
	writeJSON(w, r, mustJSON(out))
}

// serveXetToken is the Xet read token: counted, since a client that asks for
// one through the mirror went around it (AI spec §5.3).
func (h *Hub) serveXetToken(w http.ResponseWriter, r *http.Request, repo *HFRepo, token bool, rev string) {
	if repo.Gated != "" && !token {
		gatedRefusal(w, r, repo, true)
		return
	}
	if h.commitOf(repo, rev) == nil {
		hubError(w, r, http.StatusNotFound, "RevisionNotFound", "Invalid rev id: "+rev, true)
		return
	}
	exp := time.Now().Add(10 * time.Minute).Unix()
	w.Header().Set("X-Xet-Cas-Url", h.CDNURL())
	w.Header().Set("X-Xet-Token-Expiration", strconv.FormatInt(exp, 10))
	w.Header().Set("X-Xet-Access-Token", "fixture-xet-access-token")
	writeJSON(w, r, mustJSON(map[string]any{"casUrl": h.CDNURL(), "exp": exp, "accessToken": "fixture-xet-access-token"}))
}

// cleanFile resolves "." and ".." in a file path as the Hub does, and
// reports an empty segment ("//"), which the Hub answers EntryNotFound.
func cleanFile(raw []string) (string, bool) {
	var out []string
	for _, s := range raw {
		switch d := unescape(s); d {
		case "":
			return "", false
		case ".":
		case "..":
			if len(out) > 0 {
				out = out[:len(out)-1]
			}
		default:
			out = append(out, d)
		}
	}
	return strings.Join(out, "/"), len(out) > 0
}

func (h *Hub) serveResolve(w http.ResponseWriter, r *http.Request, typ string, segs []string) {
	// /<org>/<name>/resolve/... or the legacy /<name>/resolve/...:
	// "resolve" as the third segment wins.
	var idLen int
	switch {
	case len(segs) > 3 && segs[2] == "resolve":
		idLen = 2
	case len(segs) > 2 && segs[1] == "resolve":
		idLen = 1
	default:
		h.count("", HubResolve, r)
		cannot(w, r)
		return
	}
	rt := h.route(typ, segs, func(s string) bool { return s == "resolve" })
	if len(rt.idSegs) != idLen {
		// The id the path spells is not the one a lookup found: an
		// <org>/resolve/... whose org names a legacy id.
		rt = &hubRoute{rawRest: segs[idLen:]}
		for _, s := range segs[:idLen] {
			rt.idSegs = append(rt.idSegs, unescape(s))
		}
		rt.family = h.families[strings.ToLower(rt.idSegs[0])]
	}
	h.count(rt.family, HubResolve, r)
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		cannot(w, r)
		return
	}
	token, ok := h.authorised(w, r, false)
	if !ok {
		return
	}
	if rt.repo == nil {
		unknownRepo(w, r, token, false)
		return
	}
	repo := rt.repo
	inPlace := rt.legacy && repo.Type == HFModel && rt.canonical()
	if !rt.canonical() || rt.legacy && !inPlace {
		// A case variant, or a legacy dataset id: a relative 307 to the
		// canonical id.
		redirect(w, r, http.StatusTemporaryRedirect, repo.webPrefix()+"/"+strings.Join(rt.rawRest, "/"))
		return
	}
	rawRev, rawFile := rt.rawRest[1], rt.rawRest[2:]
	rev := unescape(rawRev)
	c := h.commitOf(repo, rev)
	if c == nil && fullSHA.MatchString(rev) {
		// An unknown commit is an unknown entry at that commit.
		notEntry(w, r, rev)
		return
	}
	if c == nil {
		hubError(w, r, http.StatusNotFound, "RevisionNotFound", "Invalid rev id: "+rev, false)
		return
	}
	file, ok := cleanFile(rawFile)
	if repo.Gated != "" && !token && !gatedPublic(file) {
		gatedRefusal(w, r, repo, false)
		return
	}
	f := c.byPath[file]
	if !ok || f == nil {
		notEntry(w, r, c.SHA)
		return
	}
	hdr := w.Header()
	hdr.Set("X-Repo-Commit", c.SHA)
	hdr.Set("Accept-Ranges", "bytes")
	resolversRateLimit(hdr)
	if f.LFS {
		h.redirectLFS(w, r, repo, c, f)
		return
	}
	if inPlace {
		serveRegular(w, r, f)
		return
	}
	// A regular file: a relative 307 to the resolve cache, which keeps the
	// file path as it was asked and names the request in its query.
	asked := "/" + strings.TrimPrefix(repo.webPrefix(), "/") + "/resolve/" + rev + "/" + file
	loc := repo.ResolveCachePath(c.SHA, strings.Join(rawFile, "/")) + "?" + encodeURIComponent(asked) + "=&etag=" +
		encodeURIComponent(`"`+f.BlobID+`"`)
	if r.Method == http.MethodHead {
		hdr.Set("Content-Disposition", contentDisposition(file))
	}
	// The Hub sends the size on a regular file's 307 too since December
	// 2026: X-Linked-Size no longer tells an LFS file from another.
	hdr.Set("X-Linked-Etag", `"`+f.BlobID+`"`)
	hdr.Set("X-Linked-Size", strconv.Itoa(len(f.Bytes)))
	redirect(w, r, http.StatusTemporaryRedirect, loc)
}

// redirectLFS is the Hub's answer for an LFS file: a 302 to a signed CDN
// URL, with the hashes in X-Linked-* and the Xet signals.
func (h *Hub) redirectLFS(w http.ResponseWriter, r *http.Request, repo *HFRepo, c *HFCommit, f *HFFile) {
	cdnPath := repo.CDNPath(f)
	expires := strconv.FormatInt(time.Now().Add(time.Hour).Unix(), 10)
	q := "X-Xet-Cas-Uid=public&response-content-disposition=" + url.QueryEscape(contentDisposition(f.Path)) +
		"&Expires=" + expires + "&Signature=" + cdnSignature(cdnPath, expires)
	hdr := w.Header()
	hdr.Set("X-Linked-Size", strconv.Itoa(len(f.Bytes)))
	hdr.Set("X-Linked-Etag", `"`+f.SHA256+`"`)
	hdr.Set("Cache-Control", "no-store")
	hdr.Set("X-Xet-Hash", f.XetHash)
	hdr.Set("Link", fmt.Sprintf(`<http://%s/api/%ss/%s/xet-read-token/%s>; rel="xet-auth", <%s/v1/reconstructions/%s>; rel="xet-reconstruction-info"`,
		r.Host, repo.Type, repo.ID, c.SHA, h.CDNURL(), f.XetHash))
	redirect(w, r, http.StatusFound, h.CDNURL()+cdnPath+"?"+q)
}

// serveResolveCache is the second hop of a regular file:
// /api/resolve-cache/<type>s/<id>/<commit>/<path>.
func (h *Hub) serveResolveCache(w http.ResponseWriter, r *http.Request, segs []string) {
	var typ string
	if len(segs) > 0 {
		typ = strings.TrimSuffix(segs[0], "s")
	}
	if typ != HFModel && typ != HFDataset || len(segs) < 5 {
		h.count("", HubResolve, r)
		pageNotFound(w, r)
		return
	}
	rt := h.route(typ, segs[1:], func(string) bool { return false })
	h.count(rt.family, HubResolve, r)
	token, ok := h.authorised(w, r, false)
	if !ok {
		return
	}
	if rt.repo == nil || rt.legacy || len(rt.rawRest) < 2 {
		unknownRepo(w, r, token, false)
		return
	}
	repo := rt.repo
	c := repo.byID[unescape(rt.rawRest[0])]
	file, ok := cleanFile(rt.rawRest[1:])
	if repo.Gated != "" && !token && !gatedPublic(file) {
		gatedRefusal(w, r, repo, false)
		return
	}
	if c == nil || !ok || c.byPath[file] == nil || c.byPath[file].LFS {
		sha := unescape(rt.rawRest[0])
		notEntry(w, r, sha)
		return
	}
	w.Header().Set("X-Repo-Commit", c.SHA)
	w.Header().Set("Accept-Ranges", "bytes")
	resolversRateLimit(w.Header())
	serveRegular(w, r, c.byPath[file])
}

// serveRegular answers a regular file's bytes: its git sha1 as a strong
// ETag, Range and conditional requests through ServeContent, and gzip with
// a weak ETag when a client asks for it and not for a range.
func serveRegular(w http.ResponseWriter, r *http.Request, f *HFFile) {
	hdr := w.Header()
	hdr.Set("Content-Type", hubContentType(f.Path))
	hdr.Set("Content-Disposition", contentDisposition(f.Path))
	hdr.Set("Vary", "Origin")
	if len(f.Bytes) >= 1024 && r.Header.Get("Range") == "" && acceptsGzip(r) {
		hdr.Set("ETag", `W/"`+f.BlobID+`"`)
		hdr.Set("Content-Encoding", "gzip")
		hdr.Add("Vary", "Accept-Encoding")
		w.WriteHeader(http.StatusOK)
		if r.Method != http.MethodHead {
			gz := gzip.NewWriter(w)
			gz.Write(f.Bytes)
			gz.Close()
		}
		return
	}
	hdr.Set("ETag", `"`+f.BlobID+`"`)
	http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(f.Bytes))
}

// serveCDN is the second host: the bytes of LFS files by Xet hash, on a
// signed URL that expires, and the Xet CAS, which is only counted.
func (h *Hub) serveCDN(w http.ResponseWriter, r *http.Request) {
	p := r.URL.EscapedPath()
	if !strings.HasPrefix(p, "/xet-bridge-us/") {
		// The CAS: hf_xet asks /v1/reconstructions/<hash>, then
		// /v2/reconstructions/<hash>, and the family is the hash's.
		family := ""
		if b := h.xet[p[strings.LastIndexByte(p, '/')+1:]]; b != nil {
			family = b.repo.Family
		}
		h.count(family, HubXet, r)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		w.Write([]byte(`{"error":"the fixture's CAS serves nothing: a client reached it around the mirror"}` + "\n"))
		return
	}
	parts := strings.Split(strings.TrimPrefix(p, "/xet-bridge-us/"), "/")
	var b *hubBlob
	if len(parts) == 2 {
		if b = h.xet[parts[1]]; b != nil && h.repoByMongo(parts[0]) == nil {
			b = nil
		}
	}
	family := ""
	if b != nil {
		family = b.repo.Family
	}
	h.count(family, HubCDN, r)
	if b == nil || (r.Method != http.MethodGet && r.Method != http.MethodHead) {
		http.NotFound(w, r)
		return
	}
	q := r.URL.Query()
	exp, err := strconv.ParseInt(q.Get("Expires"), 10, 64)
	if err != nil || time.Now().Unix() > exp || q.Get("Signature") != cdnSignature(p, q.Get("Expires")) {
		// CloudFront refuses a URL that is unsigned, altered or expired:
		// a mirror that kept a redirect's Location instead of the bytes
		// finds out here.
		w.Header().Set("Content-Type", "text/xml")
		w.WriteHeader(http.StatusForbidden)
		w.Write([]byte("<?xml version=\"1.0\" encoding=\"UTF-8\"?><Error><Code>AccessDenied</Code><Message>Access denied</Message></Error>"))
		return
	}
	hdr := w.Header()
	hdr.Set("Content-Type", "application/octet-stream")
	hdr.Set("Accept-Ranges", "bytes")
	if cd := q.Get("response-content-disposition"); cd != "" {
		hdr.Set("Content-Disposition", cd)
	}
	hdr.Set("ETag", `"`+b.file.XetHash+`"`)
	h.mu.Lock()
	mode, release := h.mode, h.release
	h.mu.Unlock()
	body := b.file.Bytes
	if mode == BodyWhole || r.Method == http.MethodHead || r.Header.Get("Range") != "" {
		http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(body))
		return
	}
	h.hold(w, r, p, body, mode, release)
}

// hold sends the first half of a body and then, in BodySlow, reports p on
// Begun and holds the rest until release is closed; in BodyCut it drops the
// connection instead.
func (h *Hub) hold(w http.ResponseWriter, r *http.Request, p string, body []byte, mode BodyMode, release chan struct{}) {
	half := len(body) / 2
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	w.WriteHeader(http.StatusOK)
	w.Write(body[:half])
	if f, ok := w.(http.Flusher); ok {
		f.Flush()
	}
	if mode == BodyCut {
		panic(http.ErrAbortHandler)
	}
	select {
	case h.begun <- p:
	default:
	}
	select {
	case <-release:
		w.Write(body[half:])
	case <-r.Context().Done():
	}
}

func (h *Hub) repoByMongo(id string) *HFRepo {
	for _, r := range h.repos {
		if r.MongoID == id {
			return r
		}
	}
	return nil
}

// cdnSignature stands in for CloudFront's signature: a function of the path
// and the expiry, so that a URL is only good as the Hub wrote it.
func cdnSignature(p, expires string) string {
	s := sha256.Sum256([]byte("cdn\x00" + p + "\x00" + expires))
	return hex.EncodeToString(s[:16])
}

// notEntry is EntryNotFound on resolve. X-Repo-Commit is on a HEAD, which
// is what clients cache an absence by; the live Hub's GET did not carry it
// (err_file_get).
func notEntry(w http.ResponseWriter, r *http.Request, commit string) {
	if r.Method == http.MethodHead {
		w.Header().Set("X-Repo-Commit", commit)
	}
	hubError(w, r, http.StatusNotFound, "EntryNotFound", "Entry not found", false)
}

// hubError is the Hub's error answer: the code in X-Error-Code when there is
// one, the message in X-Error-Message (ASCII, as a header must be) and in
// the body, as JSON on the API and as text on resolve.
func hubError(w http.ResponseWriter, r *http.Request, status int, code, message string, asJSON bool) {
	if code != "" {
		w.Header().Set("X-Error-Code", code)
	}
	w.Header().Set("X-Error-Message", strings.ReplaceAll(message, "✖", "*"))
	if asJSON {
		writeBody(w, r, status, "application/json; charset=utf-8", mustJSON(map[string]string{"error": message}))
		return
	}
	writeBody(w, r, status, "text/plain; charset=utf-8", []byte(message))
}

// pageNotFound is the Hub's answer for a path it has no route for.
func pageNotFound(w http.ResponseWriter, r *http.Request) {
	hubError(w, r, http.StatusNotFound, "", "Sorry, we can't find the page you are looking for.", true)
}

// cannot is the web server's own 404 for a method or path it has no route
// for, such as a POST on resolve.
func cannot(w http.ResponseWriter, r *http.Request) {
	body := fmt.Sprintf("<!DOCTYPE html>\n<html lang=\"en\">\n<head>\n<meta charset=\"utf-8\">\n<title>Error</title>\n"+
		"</head>\n<body>\n<pre>Cannot %s %s</pre>\n</body>\n</html>\n", r.Method, r.URL.EscapedPath())
	writeBody(w, r, http.StatusNotFound, "text/html; charset=utf-8", []byte(body))
}

// redirect writes a redirect the way the Hub's web server does: the
// Location as given (relative or absolute) and a one-line text body.
func redirect(w http.ResponseWriter, r *http.Request, status int, loc string) {
	w.Header().Set("Location", loc)
	word := "Found"
	if status == http.StatusTemporaryRedirect {
		word = "Temporary Redirect"
	}
	writeBody(w, r, status, "text/plain; charset=utf-8", []byte(word+". Redirecting to "+loc))
}

// writeJSON answers a 200 JSON document with the Hub's weak ETag, a 304 on
// a matching If-None-Match, gzip when the client accepts it and the body is
// over the web server's 1 KiB threshold, and the API's rate-limit headers.
func writeJSON(w http.ResponseWriter, r *http.Request, body []byte) {
	hdr := w.Header()
	hdr.Set("Vary", "Origin")
	hdr.Set("RateLimit", `"api";r=499;t=300`)
	hdr.Set("RateLimit-Policy", `"fixed window";"api";q=500;w=300`)
	if r.Header.Get("Authorization") == "" {
		hdr.Set("X-Hf-Warning", "unauthenticated")
	}
	etag := expressETag(body)
	hdr.Set("ETag", etag)
	if inm := r.Header.Get("If-None-Match"); inm != "" && weakMatch(inm, etag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	if len(body) >= 1024 && acceptsGzip(r) {
		hdr.Set("Content-Type", "application/json; charset=utf-8")
		hdr.Set("Content-Encoding", "gzip")
		hdr.Add("Vary", "Accept-Encoding")
		w.WriteHeader(http.StatusOK)
		if r.Method != http.MethodHead {
			gz := gzip.NewWriter(w)
			gz.Write(body)
			gz.Close()
		}
		return
	}
	writeBody(w, r, http.StatusOK, "application/json; charset=utf-8", body)
}

// writeBody writes a whole answer with its length and the web server's
// ETag, and no body on a HEAD.
func writeBody(w http.ResponseWriter, r *http.Request, status int, ctype string, body []byte) {
	hdr := w.Header()
	hdr.Set("Content-Type", ctype)
	hdr.Set("Content-Length", strconv.Itoa(len(body)))
	if hdr.Get("ETag") == "" && status != http.StatusFound && status != http.StatusTemporaryRedirect {
		hdr.Set("ETag", expressETag(body))
	}
	w.WriteHeader(status)
	if r.Method != http.MethodHead {
		w.Write(body)
	}
}

// expressETag is the weak ETag of the Hub's web server:
// W/"<length in hex>-<the first 27 characters of the base64 sha1>", which
// the live answers match.
func expressETag(b []byte) string {
	s := sha1.Sum(b)
	return fmt.Sprintf(`W/"%x-%s"`, len(b), base64.StdEncoding.EncodeToString(s[:])[:27])
}

func weakMatch(inm, etag string) bool {
	strip := func(s string) string { return strings.TrimPrefix(strings.TrimSpace(s), "W/") }
	for _, v := range strings.Split(inm, ",") {
		if strip(v) == strip(etag) || strings.TrimSpace(v) == "*" {
			return true
		}
	}
	return false
}

func acceptsGzip(r *http.Request) bool {
	return strings.Contains(r.Header.Get("Accept-Encoding"), "gzip")
}

func resolversRateLimit(hdr http.Header) {
	hdr.Set("RateLimit", `"resolvers";r=2999;t=300`)
	hdr.Set("RateLimit-Policy", `"fixed window";"resolvers";q=3000;w=300`)
}

// contentDisposition is the Hub's Content-Disposition for a file.
func contentDisposition(file string) string {
	name := path.Base(file)
	return fmt.Sprintf(`inline; filename*=UTF-8''%s; filename="%s";`, encodeURIComponent(name), name)
}

// hubContentType is what the Hub answers a regular file with: text for what
// is text, bytes otherwise.
func hubContentType(file string) string {
	switch path.Ext(file) {
	case ".json", ".txt", ".md", ".py", ".jinja", ".csv", ".yaml", ".yml", "":
		return "text/plain; charset=utf-8"
	}
	if strings.HasPrefix(path.Base(file), ".git") {
		return "text/plain; charset=utf-8"
	}
	return "application/octet-stream"
}

// encodeURIComponent is JavaScript's, which the Hub's query strings use:
// every byte escaped but letters, digits and -_.!~*'().
func encodeURIComponent(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' || strings.IndexByte("-_.!~*'()", c) >= 0 {
			b.WriteByte(c)
			continue
		}
		fmt.Fprintf(&b, "%%%02X", c)
	}
	return b.String()
}

// pathEscape escapes a revision or a path as one segment, "/" included.
func pathEscape(s string) string { return url.PathEscape(s) }
