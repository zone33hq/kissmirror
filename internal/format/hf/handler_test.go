package hf

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jonhicks/kissmirror/internal/cache"
	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/store"
	"github.com/jonhicks/kissmirror/internal/upstream"
)

var (
	configV1   = []byte(`{"model_type":"bert","v":1}`)
	configV2   = []byte(`{"model_type":"bert","v":2}`)
	weights    = []byte(strings.Repeat("safetensors weights ", 400))
	onnxBytes  = []byte(strings.Repeat("onnx ", 300))
	pickleData = []byte(strings.Repeat("pickle ", 200))
)

// tiny puts org/tiny on the hub: two commits, main on the second. The
// weights are an LFS file, the configuration a regular one.
func tiny(g *rig) (*hubRepo, string, string) {
	r := g.hub.add(false, "org/tiny", "",
		map[string]hubFile{"config.json": {body: configV1}, "model.safetensors": {body: weights, lfs: true}, "README.md": {body: []byte("# tiny")}},
		map[string]hubFile{
			"config.json": {body: configV2}, "model.safetensors": {body: weights, lfs: true}, "README.md": {body: []byte("# tiny")},
			"onnx/model.onnx": {body: onnxBytes, lfs: true}, "pytorch_model.bin": {body: pickleData, lfs: true},
		})
	var first, second string
	for sha, files := range r.commits {
		if string(files["config.json"].body) == string(configV1) {
			first = sha
		} else {
			second = sha
		}
	}
	return r, first, second
}

// hf download's first request (survey §8.5): the info of main, which the
// mirror serves from the info it keeps with blobs=true, then from the
// store; the ref is asked with expand[]=sha&expand[]=gated (U18).
func TestInfo(t *testing.T) {
	g := newRig(t, nil)
	_, _, sha := tiny(g)
	resp, body := g.get("/hf/api/models/org/tiny/revision/main")
	var in struct {
		ID, SHA  string
		Siblings []map[string]any
	}
	if err := json.Unmarshal([]byte(body), &in); err != nil || resp.StatusCode != 200 || in.SHA != sha || len(in.Siblings) != 5 {
		t.Fatalf("%d %s %v", resp.StatusCode, body, err)
	}
	if in.Siblings[0]["blobId"] == nil || resp.Header.Get(cache.CacheHeader) != "miss" || resp.Header.Get("Cache-Control") != "no-cache" {
		t.Errorf("siblings %v, headers %v", in.Siblings[0], resp.Header)
	}
	refs := g.hub.requests(func(q hubRequest) bool { return strings.Contains(q.query, "expand") })
	if len(refs) != 1 || refs[0].path != "/api/models/org/tiny/revision/main" || refs[0].query != "expand%5B%5D=sha&expand%5B%5D=gated" {
		t.Errorf("ref requests %+v", refs)
	}
	infos := g.hub.requests(func(q hubRequest) bool { return q.query == "blobs=true" })
	if len(infos) != 1 || infos[0].path != "/api/models/org/tiny/revision/"+sha {
		t.Errorf("info requests %+v", infos)
	}
	if g.held(refKey(repoID{id: "org/tiny"}, "main")) == nil || g.held(infoKey(repoID{id: "org/tiny"}, sha)) == nil {
		t.Errorf("held %v", g.heldKeys())
	}

	// Warm: from the store, whatever else the query holds (U16).
	before := len(g.hub.requests(nil))
	for _, p := range []string{"/hf/api/models/org/tiny/revision/main", "/hf/api/models/org/tiny/revision/main?blobs=true&securityStatus=true", "/hf/api/models/org/tiny/revision/" + sha} {
		resp, again := g.get(p)
		if resp.StatusCode != 200 || again != body || resp.Header.Get(cache.CacheHeader) != "hit" {
			t.Errorf("%s: %d %s", p, resp.StatusCode, resp.Header.Get(cache.CacheHeader))
		}
	}
	if resp, _ := g.get("/hf/api/models/org/tiny/revision/" + sha); resp.Header.Get("Cache-Control") != immutableCache {
		t.Errorf("a commit's info: %s", resp.Header.Get("Cache-Control"))
	}
	if n := len(g.hub.requests(nil)); n != before {
		t.Errorf("the warm requests reached the upstream %d times", n-before)
	}

	// Past the ttl the ref is revalidated (a 304), and the info is not asked
	// again: it is immutable.
	g.clock.advance(11 * time.Minute)
	if resp, _ := g.get("/hf/api/models/org/tiny/revision/main"); resp.StatusCode != 200 {
		t.Fatal(resp.StatusCode)
	}
	if n := len(g.hub.requests(nil)); n != before+1 {
		t.Errorf("after the ttl: %d upstream requests, want the ref's one", n-before)
	}
}

// A request with no revision is the default branch's ref, ~default (§5.1).
func TestInfoDefaultBranch(t *testing.T) {
	g := newRig(t, nil)
	tiny(g)
	if resp, _ := g.get("/hf/api/models/org/tiny"); resp.StatusCode != 200 {
		t.Fatal(resp.StatusCode)
	}
	if g.held("refs/models/org/tiny/-/~default") == nil {
		t.Errorf("held %v", g.heldKeys())
	}
	if q := g.hub.requests(func(q hubRequest) bool { return strings.Contains(q.query, "expand") }); len(q) != 1 || q[0].path != "/api/models/org/tiny" {
		t.Errorf("%+v", q)
	}
}

// A projection by expand[] is relayed, uncached (U16).
func TestInfoExpandRelayed(t *testing.T) {
	g := newRig(t, nil)
	tiny(g)
	for range 2 {
		resp, body := g.get("/hf/api/models/org/tiny/revision/main?expand[]=downloadsAllTime")
		if resp.StatusCode != 200 || body != `{"_id":"mongo","downloadsAllTime":7,"id":"org/tiny"}` {
			t.Errorf("%d %s", resp.StatusCode, body)
		}
	}
	if n := len(g.hub.requests(func(q hubRequest) bool { return q.query == "expand%5B%5D=downloadsAllTime" })); n != 2 {
		t.Errorf("relayed %d times", n)
	}
	if resp, _ := g.get("/hf/api/models/org/tiny/revision/main?expand[]=a%20b"); resp.StatusCode != 400 {
		t.Errorf("a bad field: %d", resp.StatusCode)
	}
	// A HEAD is answered as the GET, with no body: the upstream is asked a
	// GET, which Forward takes (the review of Plan U, U-M1).
	_, whole := g.get("/hf/api/models/org/tiny?expand[]=sha")
	resp, body := g.do(http.MethodHead, "/hf/api/models/org/tiny?expand[]=sha", "")
	if resp.StatusCode != 200 || body != "" || resp.Header.Get("Content-Length") != fmt.Sprint(len(whole)) {
		t.Errorf("HEAD with expand[]: %d %q %v", resp.StatusCode, body, resp.Header)
	}
}

// The errors of §5.4 as U8 corrects them.
func TestLookupErrors(t *testing.T) {
	g := newRig(t, nil)
	_, _, sha := tiny(g)
	for _, c := range []struct {
		path   string
		status int
		code   string
	}{
		{"/hf/api/models/org/none", 404, codeRepoNotFound},
		{"/hf/api/models/org/none/revision/main", 404, codeRepoNotFound},
		{"/hf/org/none/resolve/main/config.json", 404, codeRepoNotFound},
		{"/hf/api/models/org/tiny/revision/no-such-branch", 404, codeRevisionNotFound},
		{"/hf/org/tiny/resolve/no-such-branch/config.json", 404, codeRevisionNotFound},
		{"/hf/org/tiny/resolve/" + strings.Repeat("0", 40) + "/config.json", 404, codeRevisionNotFound},
		{"/hf/org/tiny/resolve/main/missing.json", 404, codeEntryNotFound},
		{"/hf/api/models/org/tiny/xet-read-token/main", 404, codeEntryNotFound},
		{"/hf/api/datasets/org/tiny/parquet", 404, codeEntryNotFound},
		{"/hf/org/tiny/resolve/main/a/../b", 400, ""},
	} {
		resp, _ := g.get(c.path)
		if resp.StatusCode != c.status || resp.Header.Get(headerErrorCode) != c.code || resp.Header.Get(headerErrorMessage) == "" {
			t.Errorf("%s: %d %q %q", c.path, resp.StatusCode, resp.Header.Get(headerErrorCode), resp.Header.Get(headerErrorMessage))
		}
	}
	// The client remembers an absent file by the commit (U8(c)).
	if resp := g.head("/hf/org/tiny/resolve/main/generation_config.json"); resp.StatusCode != 404 || resp.Header.Get(headerRepoCommit) != sha {
		t.Errorf("an absent file: %d %v", resp.StatusCode, resp.Header)
	}
	if n := g.hub.count("/api/models/org/tiny/xet-read-token"); n != 0 {
		t.Errorf("the Xet token was asked %d times", n)
	}
	if n := g.hub.count("/org/tiny/resolve"); n != 0 {
		t.Errorf("a missing file was asked upstream %d times", n)
	}
}

// With a token, a 401 with no code is the token's failure, not a repo
// that does not exist (U8(a)).
func TestAuthenticated401IsAFailure(t *testing.T) {
	g := newRig(t, func(r *config.Repo) { r.Upstreams[0].Auth = tokenAuth(t, "wrong") })
	if resp, _ := g.get("/hf/api/models/org/none/revision/main"); resp.StatusCode != http.StatusBadGateway {
		t.Errorf("%d", resp.StatusCode)
	}
}

// HEAD under a branch is a relative 307 to the commit's URL (U6); under a
// commit it is answered from the info, with no upstream request (U1), with
// the headers huggingface_hub reads (§5.3).
func TestHead(t *testing.T) {
	g := newRig(t, nil)
	_, _, sha := tiny(g)
	resp := g.head("/hf/org/tiny/resolve/main/model.safetensors")
	if resp.StatusCode != http.StatusTemporaryRedirect || resp.Header.Get("Location") != "/hf/org/tiny/resolve/"+sha+"/model.safetensors" {
		t.Fatalf("%d %s", resp.StatusCode, resp.Header.Get("Location"))
	}
	lfs := g.head(resp.Header.Get("Location"))
	want := map[string]string{
		"X-Repo-Commit": sha, "ETag": `"` + sum256(weights) + `"`, "X-Linked-Etag": `"` + sum256(weights) + `"`,
		"X-Linked-Size": fmt.Sprint(len(weights)), "Content-Length": fmt.Sprint(len(weights)), "Accept-Ranges": "bytes",
		"Content-Disposition": `inline; filename*=UTF-8''model.safetensors; filename="model.safetensors";`,
	}
	for k, v := range want {
		if lfs.Header.Get(k) != v {
			t.Errorf("LFS %s: %q, want %q", k, lfs.Header.Get(k), v)
		}
	}
	if lfs.Header.Get("X-KissMirror-Cache") == "" {
		t.Errorf("a HEAD answer carries no X-KissMirror-Cache")
	}
	regular := g.head("/hf/org/tiny/resolve/" + sha + "/config.json")
	if regular.StatusCode != 200 || regular.Header.Get("ETag") != `"`+gitSHA1(configV2)+`"` || regular.Header.Get("X-Linked-Etag") != "" ||
		regular.Header.Get("Content-Length") != fmt.Sprint(len(configV2)) {
		t.Errorf("regular %d %v", regular.StatusCode, regular.Header)
	}
	onnx := g.head("/hf/org/tiny/resolve/" + sha + "/onnx%2Fmodel.onnx")
	if onnx.StatusCode != 200 || onnx.Header.Get("X-Linked-Size") != fmt.Sprint(len(onnxBytes)) {
		t.Errorf("an encoded path: %d", onnx.StatusCode)
	}
	if n := g.hub.count("/org/tiny/resolve") + g.hub.count("/api/resolve-cache"); n != 0 {
		t.Errorf("a HEAD reached the upstream's files %d times", n)
	}
}

// GET of a file: filled from the commit's resolve URL, verified, kept by
// hash, and served from the store after (§6.1 to §6.3, U4, U5).
func TestGetFile(t *testing.T) {
	g := newRig(t, nil)
	_, _, sha := tiny(g)
	resp, body := g.get("/hf/org/tiny/resolve/" + sha + "/model.safetensors")
	if resp.StatusCode != 200 || body != string(weights) || resp.Header.Get("ETag") != `"`+sum256(weights)+`"` ||
		resp.Header.Get("X-Linked-Etag") != `"`+sum256(weights)+`"` || resp.Header.Get("X-Repo-Commit") != sha ||
		resp.Header.Get("Cache-Control") != "public, max-age=31536000, immutable" || resp.Header.Get("Content-Disposition") == "" {
		t.Fatalf("%d %v", resp.StatusCode, resp.Header)
	}
	g.settle()
	m := g.held(sha256Key(sum256(weights)))
	if m == nil || m.Verified != algoSHA256 || m.Name != "org/tiny" {
		t.Fatalf("held %+v", m)
	}
	resp, body = g.get("/hf/org/tiny/resolve/main/config.json")
	if resp.StatusCode != 200 || body != string(configV2) || resp.Header.Get("ETag") != `"`+gitSHA1(configV2)+`"` || resp.Header.Get("Cache-Control") != "no-cache" {
		t.Fatalf("regular %d %v", resp.StatusCode, resp.Header)
	}
	g.settle()
	if m := g.held(gitSHA1Key(gitSHA1(configV2))); m == nil || m.Verified != algoGitSHA1 {
		t.Fatalf("held %+v", m)
	}
	g.settle()
	before := len(g.hub.requests(nil))
	for _, p := range []string{"/hf/org/tiny/resolve/" + sha + "/model.safetensors", "/hf/org/tiny/resolve/main/config.json"} {
		if resp, _ := g.get(p); resp.StatusCode != 200 || resp.Header.Get(cache.CacheHeader) != "hit" {
			t.Errorf("%s: %d %s", p, resp.StatusCode, resp.Header.Get(cache.CacheHeader))
		}
	}
	// A conditional GET with the git sha1 is a 304 (the ETag of U5).
	if resp, _ := g.get("/hf/org/tiny/resolve/main/config.json", "If-None-Match", `"`+gitSHA1(configV2)+`"`); resp.StatusCode != 304 {
		t.Errorf("If-None-Match: %d", resp.StatusCode)
	}
	if n := len(g.hub.requests(nil)); n != before {
		t.Errorf("the hits reached the upstream %d times", n-before)
	}
	if n := g.hub.count("/api/models/org/tiny/xet-read-token"); n != 0 {
		t.Error("the Xet token was asked")
	}
}

// One blob, two repos, two commits: fetched once (§6.1, spec §10).
func TestOneBlobForTwoRepos(t *testing.T) {
	g := newRig(t, nil)
	_, first, second := tiny(g)
	g.hub.add(false, "fork/tiny", "", map[string]hubFile{"model.safetensors": {body: weights, lfs: true}})
	for _, p := range []string{"/hf/org/tiny/resolve/" + first + "/model.safetensors", "/hf/org/tiny/resolve/" + second + "/model.safetensors", "/hf/fork/tiny/resolve/main/model.safetensors"} {
		if resp, body := g.get(p); resp.StatusCode != 200 || body != string(weights) {
			t.Fatalf("%s: %d", p, resp.StatusCode)
		}
	}
	if n := len(g.hub.requests(func(q hubRequest) bool { return q.host == "cdn" })); n != 1 {
		t.Errorf("the weights were fetched %d times", n)
	}
}

// A file whose bytes are not what the info says is discarded (§6.3): a
// wrong git sha1, a wrong sha256, a body that runs past its size.
func TestTamperedFile(t *testing.T) {
	for name, alter := range map[string]struct {
		file string
		body []byte
	}{
		"gitsha1":  {"config.json", []byte(`{"model_type":"evil","v":2}`)},
		"sha256":   {"model.safetensors", []byte(strings.Repeat("safetensors weightz ", 400))},
		"too long": {"model.safetensors", append(append([]byte{}, weights...), "more"...)},
	} {
		t.Run(name, func(t *testing.T) {
			g := newRig(t, nil)
			_, _, sha := tiny(g)
			g.hub.mu.Lock()
			g.hub.alter[alter.file] = alter.body
			g.hub.mu.Unlock()
			resp, err := http.Get(g.front.URL + "/hf/org/tiny/resolve/" + sha + "/" + alter.file)
			if err == nil {
				_, err = io.ReadAll(resp.Body)
				resp.Body.Close()
			}
			if err == nil && resp.StatusCode == 200 {
				t.Errorf("served whole")
			}
			g.settle()
			for _, k := range g.heldKeys() {
				if strings.HasPrefix(k, "blobs/") {
					t.Errorf("stored %s", k)
				}
			}
		})
	}
}

// A tree page: xetHash gone, the next page on the mirror, absolute, under
// the commit, kept under the commit and the query (U11).
func TestTree(t *testing.T) {
	g := newRig(t, nil)
	_, _, sha := tiny(g)
	g.hub.pageSize = 2
	resp, body := g.get(aliasPrefix + "/api/models/org/tiny/tree/main?recursive=true&expand=false")
	if resp.StatusCode != 200 || strings.Contains(body, "xetHash") {
		t.Fatalf("%d %s", resp.StatusCode, body)
	}
	link := resp.Header.Get("Link")
	prefix := "<" + g.front.URL + aliasPrefix + "/api/models/org/tiny/tree/" + sha + "?"
	if !strings.HasPrefix(link, prefix) || !strings.HasSuffix(link, `>; rel="next"`) {
		t.Fatalf("Link %s", link)
	}
	next := strings.TrimSuffix(strings.TrimPrefix(link, "<"+g.front.URL), `>; rel="next"`)
	var all []map[string]any
	json.Unmarshal([]byte(body), &all)
	for pages := 1; next != ""; pages++ {
		if pages > 5 {
			t.Fatal("no end")
		}
		resp, body = g.get(next)
		var page []map[string]any
		if err := json.Unmarshal([]byte(body), &page); err != nil || resp.StatusCode != 200 {
			t.Fatalf("%s: %d %s", next, resp.StatusCode, body)
		}
		all = append(all, page...)
		next = ""
		if l := resp.Header.Get("Link"); l != "" {
			next = strings.TrimSuffix(strings.TrimPrefix(l, "<"+g.front.URL), `>; rel="next"`)
		}
	}
	if len(all) != 6 { // onnx/ and five files
		t.Errorf("%d entries: %v", len(all), all)
	}
	lfs := 0
	for _, e := range all {
		if _, ok := e["xetHash"]; ok {
			t.Errorf("xetHash in %v", e)
		}
		if _, ok := e["lfs"]; ok {
			lfs++
		}
	}
	if lfs != 3 {
		t.Errorf("%d LFS entries", lfs)
	}
	// Warm: the same pages from the store.
	before := len(g.hub.requests(nil))
	if resp, again := g.get("/hf/api/models/org/tiny/tree/" + sha + "?recursive=True&expand=false&foo=bar"); resp.StatusCode != 200 || again == "" || resp.Header.Get(cache.CacheHeader) != "hit" {
		t.Errorf("warm %d %s", resp.StatusCode, resp.Header.Get(cache.CacheHeader))
	}
	if n := len(g.hub.requests(nil)); n != before {
		t.Errorf("the warm page reached the upstream %d times", n-before)
	}
	// A directory, and one the commit does not have: answered from the info.
	if resp, body := g.get("/hf/api/models/org/tiny/tree/main/onnx?recursive=false"); resp.StatusCode != 200 || !strings.Contains(body, "onnx/model.onnx") {
		t.Errorf("onnx: %d %s", resp.StatusCode, body)
	}
	resp, _ = g.get("/hf/api/models/org/tiny/tree/main/additional_chat_templates?recursive=false&expand=false")
	if resp.StatusCode != 404 || resp.Header.Get(headerErrorCode) != codeEntryNotFound || resp.Header.Get(headerRepoCommit) != sha {
		t.Errorf("absent dir: %d %v", resp.StatusCode, resp.Header)
	}
	if n := g.hub.count("/api/models/org/tiny/tree/" + sha + "/additional_chat_templates"); n != 0 {
		t.Error("an absent directory was asked upstream")
	}
	for _, q := range []string{"limit=2000", "recursive=maybe", "cursor=%3C%3E"} {
		if resp, _ := g.get("/hf/api/models/org/tiny/tree/main?" + q); resp.StatusCode != 400 {
			t.Errorf("%s: %d", q, resp.StatusCode)
		}
	}
}

// paths-info is relayed to the commit, uncached, its form canonical, and
// its answer without xetHash (U9).
func TestPathsInfo(t *testing.T) {
	g := newRig(t, nil)
	_, _, sha := tiny(g)
	for range 2 {
		resp, body := g.do(http.MethodPost, "/hf/api/models/org/tiny/paths-info/main", "paths=model.safetensors&paths=config.json&paths=config.json&expand=true",
			"Content-Type", "application/x-www-form-urlencoded")
		if resp.StatusCode != 200 || strings.Contains(body, "xetHash") || !strings.Contains(body, "model.safetensors") ||
			resp.Header.Get("Content-Length") != fmt.Sprint(len(body)) {
			t.Fatalf("%d %s", resp.StatusCode, body)
		}
	}
	sent := g.hub.requests(func(q hubRequest) bool { return strings.Contains(q.path, "paths-info") })
	if len(sent) != 2 || sent[0].path != "/api/models/org/tiny/paths-info/"+sha || sent[0].body != "expand=true&paths=config.json&paths=model.safetensors" {
		t.Errorf("%+v", sent)
	}
	if resp, _ := g.do(http.MethodPost, "/hf/api/models/org/tiny/paths-info/main", `{"paths":["config.json"],"expand":false}`, "Content-Type", "application/json"); resp.StatusCode != 200 {
		t.Errorf("JSON: %d", resp.StatusCode)
	}
	for _, body := range []string{"", "paths=../x", "expand=maybe&paths=a"} {
		if resp, _ := g.do(http.MethodPost, "/hf/api/models/org/tiny/paths-info/main", body, "Content-Type", "application/x-www-form-urlencoded"); resp.StatusCode != 400 {
			t.Errorf("%q: %d", body, resp.StatusCode)
		}
	}
	if resp, _ := g.do(http.MethodPost, "/hf/api/models/org/tiny/paths-info/main", "paths="+strings.Repeat("a", maxPathsInfoBody), "Content-Type", "application/x-www-form-urlencoded"); resp.StatusCode != 413 {
		t.Errorf("large: %d", resp.StatusCode)
	}
	if resp, _ := g.get("/hf/api/models/org/tiny/paths-info/main"); resp.StatusCode != 404 {
		t.Errorf("GET: %d", resp.StatusCode)
	}
	// A JSON body under the bound whose paths need escaping is a larger
	// form once re-encoded, up to three times: it is still relayed (the
	// review of Plan U, U-M8).
	var paths []string
	for i := 0; len(paths) < maxPathsInfoPaths; i++ {
		paths = append(paths, fmt.Sprintf("d/%s%05d", strings.Repeat("é", 45), i))
	}
	doc, _ := json.Marshal(map[string]any{"paths": paths})
	if len(doc) > maxPathsInfoBody || len(doc) < maxPathsInfoBody*9/10 {
		t.Fatalf("the body is %d bytes", len(doc))
	}
	if resp, _ := g.do(http.MethodPost, "/hf/api/models/org/tiny/paths-info/main", string(doc), "Content-Type", "application/json"); resp.StatusCode != 200 {
		t.Errorf("a JSON body near the bound: %d", resp.StatusCode)
	}
	// The Hub's error code and message come back with its answer, which
	// huggingface_hub reads its errors from (the review of Plan U, U-M2).
	g.hub.pre = func(w http.ResponseWriter, r *http.Request) bool {
		if strings.Contains(r.URL.Path, "paths-info") {
			hubError(w, http.StatusBadRequest, "BadRequest", "too many paths", "")
			return true
		}
		return false
	}
	resp, _ := g.do(http.MethodPost, "/hf/api/models/org/tiny/paths-info/main", "paths=a", "Content-Type", "application/x-www-form-urlencoded")
	if resp.StatusCode != 400 || resp.Header.Get(headerErrorCode) != "BadRequest" || resp.Header.Get(headerErrorMessage) != "too many paths" {
		t.Errorf("an upstream error: %d %v", resp.StatusCode, resp.Header)
	}
}

// Writes answer the read-only line (§5); other methods 405 too.
func TestMethods(t *testing.T) {
	g := newRig(t, nil)
	tiny(g)
	for _, c := range []struct{ method, path string }{
		{http.MethodPut, "/hf/org/tiny/resolve/main/config.json"},
		{http.MethodPost, "/hf/org/tiny/resolve/main/config.json"},
		{http.MethodPost, "/hf/api/models/org/tiny/revision/main"},
		{http.MethodDelete, "/hf/api/models/org/tiny"},
		{http.MethodPost, "/hf/api/repos/create"},
		{http.MethodOptions, "/hf/api/models/org/tiny"},
	} {
		resp, body := g.do(c.method, c.path, "x")
		if resp.StatusCode != http.StatusMethodNotAllowed || resp.Header.Get("Allow") != "GET, HEAD" {
			t.Errorf("%s %s: %d %s", c.method, c.path, resp.StatusCode, body)
		}
		if c.method != http.MethodOptions && !strings.Contains(body, readOnly) {
			t.Errorf("%s %s: %s", c.method, c.path, body)
		}
	}
	if n := len(g.hub.requests(nil)); n != 0 {
		t.Errorf("%d requests reached the upstream", n)
	}
}

// A gated repo that gated does not list is 403 GatedRepo before any file
// (§8.1); a listed one without an upstream token is 403 GatedRepo too, and
// an event (U8(e)); with the token, the file comes.
func TestGated(t *testing.T) {
	files := map[string]hubFile{"config.json": {body: configV1}, "model.safetensors": {body: weights, lfs: true}, "README.md": {body: []byte("# gated")}}
	g := newRig(t, nil)
	g.hub.add(false, "meta/llama", "manual", files)
	for _, p := range []string{"/hf/meta/llama/resolve/main/config.json", "/hf/api/models/meta/llama/revision/main", "/hf/api/models/meta/llama/tree/main"} {
		resp, _ := g.get(p)
		if resp.StatusCode != 403 || resp.Header.Get(headerErrorCode) != codeGatedRepo || !strings.Contains(resp.Header.Get(headerErrorMessage), "gated:") {
			t.Errorf("%s: %d %v", p, resp.StatusCode, resp.Header)
		}
	}
	if n := g.hub.count("/meta/llama/resolve"); n != 0 {
		t.Error("a file of an unlisted gated repo was asked upstream")
	}

	g = newRig(t, func(r *config.Repo) { r.Gated = []string{"Meta/*"} })
	g.hub.add(false, "meta/llama", "manual", files)
	for _, p := range []string{"/hf/meta/llama/resolve/main/model.safetensors", "/hf/meta/llama/resolve/main/config.json"} {
		resp, _ := g.get(p)
		if resp.StatusCode != 403 || resp.Header.Get(headerErrorCode) != codeGatedRepo {
			t.Errorf("listed, no token: %s: %d %v", p, resp.StatusCode, resp.Header)
		}
	}
	// A range of a file not held is relayed, and the upstream's 401 too.
	resp, _ := g.get("/hf/meta/llama/resolve/main/config.json", "Range", "bytes=0-3")
	if resp.StatusCode != 403 || resp.Header.Get(headerErrorCode) != codeGatedRepo {
		t.Errorf("a range: %d %v", resp.StatusCode, resp.Header)
	}
	if ev := g.events.Recent(); len(ev) != 1 || !strings.Contains(ev[0].Message, "meta/llama") {
		t.Errorf("events %+v", ev)
	}
	if resp, _ := g.get("/hf/api/models/meta/llama/revision/main"); resp.StatusCode != 200 {
		t.Errorf("listed info: %d", resp.StatusCode)
	}

	g = newRig(t, func(r *config.Repo) {
		r.Gated = []string{"meta/llama"}
		r.Upstreams[0].Auth = tokenAuth(t, "hub-token")
	})
	g.hub.token = "hub-token"
	g.hub.add(false, "meta/llama", "manual", files)
	if resp, body := g.get("/hf/meta/llama/resolve/main/model.safetensors"); resp.StatusCode != 200 || body != string(weights) {
		t.Errorf("with the token: %d", resp.StatusCode)
	}
}

// A ref whose answer carries no gated member (the Hub dropping the
// expand, or a Hub-compatible upstream that ignores it) does not open an
// unlisted gated repo: the info has the last word (AI spec §8.1; U-I1).
func TestARefWithoutGatedLeavesItToTheInfo(t *testing.T) {
	files := map[string]hubFile{"config.json": {body: configV1}, "model.safetensors": {body: weights, lfs: true}}
	g := newRig(t, func(r *config.Repo) { r.Upstreams[0].Auth = tokenAuth(t, "hub-token") })
	g.hub.token = "hub-token"
	g.hub.add(false, "meta/llama", "manual", files)
	g.hub.pre = func(w http.ResponseWriter, r *http.Request) bool {
		r.URL.RawQuery = strings.ReplaceAll(r.URL.RawQuery, "&expand%5B%5D=gated", "")
		return false
	}
	for _, p := range []string{"/hf/meta/llama/resolve/main/model.safetensors", "/hf/api/models/meta/llama/tree/main"} {
		resp, _ := g.get(p)
		if resp.StatusCode != 403 || resp.Header.Get(headerErrorCode) != codeGatedRepo {
			t.Errorf("%s: %d %v (want 403 GatedRepo)", p, resp.StatusCode, resp.Header.Get(headerErrorCode))
		}
	}
	if n := len(g.hub.requests(func(q hubRequest) bool { return q.host == "cdn" || strings.Contains(q.path, "/resolve/") })); n != 0 {
		t.Errorf("%d file requests reached the upstream", n)
	}
}

// A listed gated repo whose files cannot be had because the upstream is
// down is a 502, which a client retries, not a GatedRepo 403 that blames
// the token: only the upstream's 401 or 403 is its refusal (survey U8(e);
// the review of Plan U, U-I2). The upstream's refusal stays a GatedRepo.
func TestAnOutageOfAGatedRepoIsNoGatedRefusal(t *testing.T) {
	files := map[string]hubFile{"config.json": {body: configV1}, "model.safetensors": {body: weights, lfs: true}}
	g := newRig(t, func(r *config.Repo) {
		r.Gated = []string{"meta/llama"}
		r.Upstreams[0].Auth = tokenAuth(t, "hub-token")
	})
	g.hub.token = "hub-token"
	g.hub.add(false, "meta/llama", "manual", files)
	g.hub.cdn.Close()
	resp, _ := g.get("/hf/meta/llama/resolve/main/model.safetensors")
	if resp.StatusCode != http.StatusBadGateway || resp.Header.Get(headerErrorCode) != "" {
		t.Errorf("CDN down: %d %s %q (want 502)", resp.StatusCode, resp.Header.Get(headerErrorCode), resp.Header.Get(headerErrorMessage))
	}
	for _, ev := range g.events.Recent() {
		if strings.Contains(ev.Message, "gated") {
			t.Errorf("event %+v", ev)
		}
	}

	// A token the Hub refuses (403 GatedRepo, the licence not accepted) is
	// the upstream's refusal, on a fill and on a relayed range alike.
	g = newRig(t, func(r *config.Repo) {
		r.Gated = []string{"meta/llama"}
		r.Upstreams[0].Auth = tokenAuth(t, "hub-token")
	})
	g.hub.add(false, "meta/llama", "manual", files)
	g.hub.pre = func(w http.ResponseWriter, r *http.Request) bool {
		if strings.Contains(r.URL.Path, "/resolve/") {
			hubError(w, http.StatusForbidden, codeGatedRepo, "not accepted", "")
			return true
		}
		return false
	}
	for _, rng := range []string{"", "bytes=0-3"} {
		resp, _ := g.get("/hf/meta/llama/resolve/main/model.safetensors", "Range", rng)
		if resp.StatusCode != 403 || resp.Header.Get(headerErrorCode) != codeGatedRepo {
			t.Errorf("a 403 GatedRepo, range %q: %d %v", rng, resp.StatusCode, resp.Header)
		}
	}
}

// What reads as the upstream's refusal of a gated file (U-I2).
func TestUpstreamRefused(t *testing.T) {
	status := func(s int, code string) error {
		h := http.Header{}
		if code != "" {
			h.Set(headerErrorCode, code)
		}
		return fmt.Errorf("fill: %w", &cache.UpstreamStatusError{Status: s, Header: h})
	}
	for err, want := range map[error]bool{
		status(401, codeGatedRepo): true, status(403, codeGatedRepo): true, status(401, ""): true,
		status(401, codeRepoNotFound): false, status(500, ""): false, status(404, ""): false,
		errors.New("connection refused"): false, nil: false,
	} {
		if upstreamRefused(err) != want {
			t.Errorf("%v: %v", err, !want)
		}
	}
}

// A Hub answer the mirror cannot read (a document of another shape, an
// info over 64 MiB, U17) is one event per repo that says why, and is not
// asked again before the upstream's not_found_ttl: a client cannot make the
// mirror download it again and again (the review of Plan U, U-I3).
func TestAnUnreadableAnswerIsRememberedAndSaid(t *testing.T) {
	g := newRig(t, nil)
	_, _, sha := tiny(g)
	g.hub.pre = func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Query().Get("blobs") == "true" {
			io.WriteString(w, `{"id":"org/tiny","siblings":"not a list"}`)
			return true
		}
		return false
	}
	infos := func() int {
		return len(g.hub.requests(func(q hubRequest) bool { return strings.Contains(q.query, "blobs=true") }))
	}
	for i := 0; i < 3; i++ {
		if resp, _ := g.get("/hf/org/tiny/resolve/" + sha + "/config.json"); resp.StatusCode != http.StatusBadGateway {
			t.Fatalf("%d", resp.StatusCode)
		}
	}
	if n := infos(); n != 1 {
		t.Errorf("the info was asked %d times within the ttl", n)
	}
	var said []string
	for _, ev := range g.events.Recent() {
		said = append(said, ev.Message)
	}
	if len(said) != 1 || !strings.Contains(said[0], "org/tiny") || !strings.Contains(said[0], "not what the mirror reads") {
		t.Errorf("events %q", said)
	}
	g.clock.advance(11 * time.Minute)
	g.get("/hf/org/tiny/resolve/" + sha + "/config.json")
	if n := infos(); n != 2 {
		t.Errorf("after the ttl, the info was asked %d times in all", n)
	}
}

// What an answer the mirror cannot read tells the operator (U17, U-I3).
func TestUnreadableSaysWhy(t *testing.T) {
	for err, want := range map[error]string{
		fmt.Errorf("%w: %w", cache.ErrUpstream, upstream.ErrPageTooLarge): "larger than 64 MiB",
		fmt.Errorf("%w: %w", cache.ErrUpstream, errJSON):                  "not what the mirror reads",
		fmt.Errorf("%w: %w", cache.ErrUpstream, errOtherID):               "",
		cache.ErrUpstream: "",
	} {
		if got := unreadable(err); (want == "") != (got == "") || !strings.Contains(got, want) {
			t.Errorf("%v: %q", err, got)
		}
	}
}

// refuse and allow (§8.2): a refused class is 403 PolicyRefused, counted,
// on HEAD and GET; a missing file of a refused class is a 404 first (U22);
// allow lifts it.
func TestPolicyRefused(t *testing.T) {
	g := newRig(t, nil)
	_, _, sha := tiny(g)
	for _, m := range []string{http.MethodGet, http.MethodHead} {
		resp, _ := g.do(m, "/hf/org/tiny/resolve/"+sha+"/pytorch_model.bin", "")
		if resp.StatusCode != 403 || resp.Header.Get(headerErrorCode) != codePolicyRefused ||
			!strings.Contains(resp.Header.Get(headerErrorMessage), "classes: [pickle]") {
			t.Errorf("%s: %d %v", m, resp.StatusCode, resp.Header)
		}
	}
	if got := g.fmt.refused.Value("hf", config.HFClassPickle); got != 2 {
		t.Errorf("counted %d", got)
	}
	if resp, _ := g.get("/hf/org/tiny/resolve/main/tiny.py"); resp.StatusCode != 404 {
		t.Errorf("a missing script: %d", resp.StatusCode)
	}
	if n := len(g.hub.requests(func(q hubRequest) bool { return q.host == "cdn" })); n != 0 {
		t.Error("a refused file was fetched")
	}

	g = newRig(t, func(r *config.Repo) {
		r.Allow = []config.HFAllow{{Repo: "ORG/*", Classes: []string{config.HFClassPickle}, Reason: "reviewed"}}
	})
	_, _, sha = tiny(g)
	if resp, body := g.get("/hf/org/tiny/resolve/" + sha + "/pytorch_model.bin"); resp.StatusCode != 200 || body != string(pickleData) {
		t.Errorf("allowed: %d", resp.StatusCode)
	}
}

// deny matches the id however it is spelled (U7), before anything is asked.
func TestDeny(t *testing.T) {
	g := newRig(t, func(r *config.Repo) { r.Deny = []string{"Org/*"} })
	tiny(g)
	for _, p := range []string{"/hf/org/tiny/resolve/main/config.json", "/hf/ORG/tiny/resolve/main/config.json", "/hf/api/models/org/tiny"} {
		if resp, _ := g.get(p); resp.StatusCode != 403 || !strings.Contains(resp.Header.Get(headerErrorMessage), "deny") {
			t.Errorf("%s: %d", p, resp.StatusCode)
		}
	}
	if n := len(g.hub.requests(nil)); n != 0 {
		t.Errorf("%d requests reached the upstream", n)
	}
}

// A legacy id and a case variant are sent to the canonical id, on the
// mirror, the query kept (U7); keys are the canonical id's only.
func TestCanonicalRedirect(t *testing.T) {
	g := newRig(t, nil)
	_, _, sha := tiny(g)
	g.hub.legacy["models/tinylegacy"] = "models/org/tiny"
	for path, want := range map[string]string{
		"/hf/api/models/tinylegacy/revision/main?blobs=true": "/hf/api/models/org/tiny/revision/main?blobs=true",
		"/hf/tinylegacy/resolve/main/config.json":            "/hf/org/tiny/resolve/main/config.json",
		"/hf/Org/Tiny/resolve/main/config.json":              "/hf/org/tiny/resolve/main/config.json",
		aliasPrefix + "/api/models/ORG/tiny/tree/main":       aliasPrefix + "/api/models/org/tiny/tree/main",
		"/hf/Org/Tiny/resolve/" + sha + "/config.json":       "/hf/org/tiny/resolve/" + sha + "/config.json",
	} {
		resp, _ := g.get(path)
		if resp.StatusCode != http.StatusTemporaryRedirect || resp.Header.Get("Location") != want {
			t.Errorf("%s: %d %s", path, resp.StatusCode, resp.Header.Get("Location"))
		}
	}
	for _, k := range g.heldKeys() {
		if strings.Contains(k, "/commits/") && !strings.HasPrefix(k, "models/org/tiny/") {
			t.Errorf("a key under a variant: %s", k)
		}
	}
}

// A commit asked under a legacy id while the default branch's ref cannot be
// had (a 429, a 5xx) must not be stored under that id: the info the Hub
// gives through its redirect names another id, and keyed under the legacy
// one it would answer every later request with no ref asked, past a deny of
// the canonical id's org (U7; the review of Plan U, U-C1).
func TestARefFailureNeverOpensADeniedLegacyID(t *testing.T) {
	g := newRig(t, func(r *config.Repo) { r.Deny = []string{"org/*"} })
	_, _, sha := tiny(g)
	g.hub.legacy["models/tinylegacy"] = "models/org/tiny"
	fail := true
	g.hub.pre = func(w http.ResponseWriter, r *http.Request) bool {
		if fail && strings.Contains(r.URL.RawQuery, "expand") {
			w.WriteHeader(http.StatusInternalServerError)
			return true
		}
		return false
	}
	if resp, _ := g.get("/hf/api/models/tinylegacy/revision/" + sha); resp.StatusCode != http.StatusBadGateway {
		t.Errorf("the ref failing: %d (want 502)", resp.StatusCode)
	}
	g.hub.mu.Lock()
	fail = false
	g.hub.mu.Unlock()
	for _, p := range []string{"/hf/api/models/tinylegacy/revision/" + sha, "/hf/api/models/tinylegacy/tree/" + sha, "/hf/tinylegacy/resolve/" + sha + "/config.json"} {
		if resp, body := g.get(p); resp.StatusCode != 403 {
			t.Errorf("%s: %d (want 403, org/* is denied) %.80s", p, resp.StatusCode, body)
		}
	}
	if keys := g.heldKeys(); slices.ContainsFunc(keys, func(k string) bool { return strings.HasPrefix(k, "models/tinylegacy/-/commits/") }) {
		t.Errorf("held %v", keys)
	}
}

// Keys are built from canonical ids only (U7): a commit asked under a case
// variant while the default branch's ref cannot be had stores nothing under
// the variant (U-C1).
func TestACommitUnderAVariantIsNeverKeyed(t *testing.T) {
	g := newRig(t, nil)
	_, _, sha := tiny(g)
	g.hub.pre = func(w http.ResponseWriter, r *http.Request) bool {
		if strings.Contains(r.URL.RawQuery, "expand") {
			w.WriteHeader(http.StatusInternalServerError)
			return true
		}
		return false
	}
	resp, _ := g.get("/hf/ORG/tiny/resolve/" + sha + "/config.json")
	for _, k := range g.heldKeys() {
		if strings.HasPrefix(k, "models/ORG/") {
			t.Errorf("answered %d, and the variant keyed %s", resp.StatusCode, k)
		}
	}
}

// A commit asked under a case variant after the canonical id's info is held
// is sent to the canonical id: the variant's info key finds nothing, the
// store reading a sidecar back only under its own key, and the shared,
// lowercased ref names the canonical id (U7, U-C1, U-M6).
func TestACommitUnderAVariantIsSentToTheCanonicalID(t *testing.T) {
	g := newRig(t, nil)
	_, _, sha := tiny(g)
	if resp, _ := g.get("/hf/org/tiny/resolve/" + sha + "/config.json"); resp.StatusCode != 200 {
		t.Fatal(resp.StatusCode)
	}
	resp, _ := g.get("/hf/ORG/tiny/resolve/" + sha + "/config.json")
	if resp.StatusCode != http.StatusTemporaryRedirect || resp.Header.Get("Location") != "/hf/org/tiny/resolve/"+sha+"/config.json" {
		t.Errorf("variant after canonical: %d %s (want 307)", resp.StatusCode, resp.Header.Get("Location"))
	}
}

// A branch git allows whose escaped name does not fit a key segment is
// kept like any other: its ref is asked once per ttl, not on every request
// (the review of Plan U, U-M3).
func TestALongRevisionIsKept(t *testing.T) {
	g := newRig(t, nil)
	r, _, sha := tiny(g)
	long := strings.Repeat("!", 90)
	g.hub.setRef(r, long, sha)
	for i := 0; i < 2; i++ {
		if resp, _ := g.get("/hf/org/tiny/resolve/" + url.PathEscape(long) + "/config.json"); resp.StatusCode != 200 {
			t.Fatalf("%d", resp.StatusCode)
		}
	}
	if n := len(g.hub.requests(func(q hubRequest) bool { return strings.Contains(q.query, "expand") })); n != 1 {
		t.Errorf("the ref was asked %d times in a ttl, want 1", n)
	}
}

// The case variants a client invents share the canonical id's ref: one
// object and one upstream request per ttl, not one each (U-M6).
func TestCaseVariantsShareOneRef(t *testing.T) {
	g := newRig(t, nil)
	tiny(g)
	for _, id := range []string{"ORG/tiny", "Org/Tiny", "org/TINY", "org/tiny"} {
		g.get("/hf/" + id + "/resolve/main/config.json")
	}
	// One lookup: the first variant's, whose request the Hub redirects.
	asked := g.hub.requests(func(q hubRequest) bool { return strings.Contains(q.query, "expand") })
	if len(asked) != 2 || asked[0].path != "/api/models/ORG/tiny/revision/main" {
		t.Errorf("the ref was asked %+v", asked)
	}
	for _, k := range g.heldKeys() {
		if isRefKey(k) && k != "refs/models/org/tiny/-/main" {
			t.Errorf("a ref under %s", k)
		}
	}
}

// A held info that no longer parses (one kept by an older version, which
// read less of it) is not a 502 for good: it is fetched once more and
// replaced (the review of Plan U, U-M7).
func TestAHeldInfoThatNoLongerParsesIsFetchedAgain(t *testing.T) {
	g := newRig(t, nil)
	_, _, sha := tiny(g)
	body := []byte(`{"id":"org/tiny","siblings":[]}`)
	tmp, err := g.st.TempFile()
	if err != nil {
		t.Fatal(err)
	}
	tmp.Write(body)
	id := store.ID{Repo: "hf", Upstream: "huggingface.co", Key: infoKey(repoID{id: "org/tiny"}, sha)}
	if err := g.st.Commit(ctx, id, tmp, &store.Meta{Kind: store.KindPage, Name: "org/tiny", Size: int64(len(body)),
		SHA256: sum256(body), ContentType: "application/json", FetchedAt: g.clock.now(), CheckedAt: g.clock.now()}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if resp, _ := g.get("/hf/org/tiny/resolve/" + sha + "/config.json"); resp.StatusCode != 200 {
			t.Errorf("%d: %d", i, resp.StatusCode)
		}
	}
	if n := len(g.hub.requests(func(q hubRequest) bool { return strings.Contains(q.query, "blobs=true") })); n != 1 {
		t.Errorf("the info was fetched %d times", n)
	}
}

// refs/convert/parquet is one revision, one key segment, whichever way it
// is escaped (U12).
func TestConvertedRevision(t *testing.T) {
	g := newRig(t, nil)
	pq := []byte(strings.Repeat("PAR1", 100))
	r := g.hub.add(true, "o/rt", "", map[string]hubFile{"train.parquet": {body: pq, lfs: true}})
	g.hub.add(true, "o/rt-conv", "", map[string]hubFile{"default/train/0000.parquet": {body: pq, lfs: true}})
	conv := g.hub.repos["datasets/o/rt-conv"]
	for sha, files := range conv.commits {
		r.commits[sha] = files
		g.hub.setRef(r, "refs/convert/parquet", sha)
	}
	for _, p := range []string{"/hf/datasets/o/rt/resolve/refs%2Fconvert%2Fparquet/default/train/0000.parquet", "/hf/datasets/o/rt/resolve/refs%2fconvert%2fparquet/default%2Ftrain%2F0000.parquet"} {
		if resp, body := g.get(p); resp.StatusCode != 200 || body != string(pq) {
			t.Errorf("%s: %d", p, resp.StatusCode)
		}
	}
	if resp, body := g.get("/hf/datasets/o/rt/resolve/main/train.parquet"); resp.StatusCode != 200 || body != string(pq) {
		t.Errorf("main: %d", resp.StatusCode)
	}
	if g.held("refs/datasets/o/rt/-/refs%2Fconvert%2Fparquet") == nil {
		t.Errorf("held %v", g.heldKeys())
	}
	if n := len(g.hub.requests(func(q hubRequest) bool {
		return strings.Contains(q.path, "refs%2Fconvert") && strings.Contains(q.query, "expand")
	})); n != 1 {
		t.Errorf("the ref was asked %d times: %+v", n, g.hub.requests(nil))
	}
	if n := len(g.hub.requests(func(q hubRequest) bool { return q.host == "cdn" })); n != 1 {
		t.Errorf("one parquet file for main and the conversion: fetched %d times", n)
	}
}

// A Range on a file not held is relayed, with the file's ETag, and the
// whole file is fetched in the background: the next request is a hit (U13).
func TestRangeFillsInBackground(t *testing.T) {
	g := newRig(t, nil)
	_, _, sha := tiny(g)
	resp, body := g.get("/hf/org/tiny/resolve/"+sha+"/model.safetensors", "Range", "bytes=0-10")
	if resp.StatusCode != 206 || body != string(weights[:11]) || resp.Header.Get("ETag") != `"`+sum256(weights)+`"` ||
		resp.Header.Get(cache.CacheHeader) != "passthrough" || resp.Header.Get("X-Repo-Commit") != sha {
		t.Fatalf("%d %q %v", resp.StatusCode, body, resp.Header)
	}
	eventually(t, "the background fill", func() bool { return g.held(sha256Key(sum256(weights))) != nil })
	g.settle()
	resp, body = g.get("/hf/org/tiny/resolve/"+sha+"/model.safetensors", "Range", "bytes=5-9")
	if resp.StatusCode != 206 || body != string(weights[5:10]) || resp.Header.Get(cache.CacheHeader) != "hit" {
		t.Errorf("then: %d %s", resp.StatusCode, resp.Header.Get(cache.CacheHeader))
	}
}

// A relayed range is sent with the file's ETag only when its size is the
// file's: an error page or another object's bytes from the CDN, which a
// resumed download would trust under that ETag, is a 502 (the review of
// Plan U, U-M4).
func TestARelayOfAnotherSizeIsRefused(t *testing.T) {
	for name, answer := range map[string]func(w http.ResponseWriter){
		"a 206 of another size": func(w http.ResponseWriter) {
			w.Header().Set("Content-Range", "bytes 0-3/9999")
			w.WriteHeader(http.StatusPartialContent)
			io.WriteString(w, "oops")
		},
		"a 200 of another size": func(w http.ResponseWriter) { io.WriteString(w, "<html>an error page</html>") },
		// A relayed multipart 206 names no total: its size cannot be checked,
		// so it is refused on purpose (R-M2).
		"a multipart 206": func(w http.ResponseWriter) {
			w.Header().Set("Content-Type", "multipart/byteranges; boundary=b")
			w.WriteHeader(http.StatusPartialContent)
			io.WriteString(w, "--b\r\nContent-Range: bytes 0-3/27\r\n\r\n{\"mo\r\n--b--\r\n")
		},
	} {
		g := newRig(t, nil)
		_, _, sha := tiny(g)
		g.hub.pre = func(w http.ResponseWriter, r *http.Request) bool {
			if r.Header.Get("Range") == "" || !strings.Contains(r.URL.Path, "resolve-cache") {
				return false
			}
			answer(w)
			return true
		}
		resp, _ := g.get("/hf/org/tiny/resolve/"+sha+"/config.json", "Range", "bytes=0-3")
		if resp.StatusCode != http.StatusBadGateway || resp.Header.Get("ETag") != "" {
			t.Errorf("%s: %d %v", name, resp.StatusCode, resp.Header)
		}
	}
}

// Every route's answer passes the header discipline of U24; the rig checks
// it on each (checkDiscipline), and this sweeps the routes once more with
// the Hub's own headers in play: a pass-through of an LFS file relays the
// CDN's answer, whose hop carried every Xet signal.
func TestNoXetSignalAnywhere(t *testing.T) {
	g := newRig(t, nil)
	_, _, sha := tiny(g)
	for _, p := range []string{
		"/hf/api/models/org/tiny", "/hf/api/models/org/tiny/tree/main?recursive=true",
		"/hf/org/tiny/resolve/main/model.safetensors", "/hf/org/tiny/resolve/" + sha + "/onnx/model.onnx",
		"/hf/api/models/org/tiny/xet-read-token/" + sha,
	} {
		g.get(p)
		g.get(p, "Range", "bytes=0-1")
		g.head(p)
	}
	g.do(http.MethodPost, "/hf/api/models/org/tiny/paths-info/main", "paths=model.safetensors", "Content-Type", "application/x-www-form-urlencoded")
	if n := g.hub.count("/api/models/org/tiny/xet-read-token"); n != 0 {
		t.Error("the Xet token was asked")
	}
}

// A multi-range request of a held file is answered by the store, whose
// bytes are verified: a 206 multipart/byteranges, which names no total in a
// Content-Range, is not a relay and is not checked against the file's size
// (the re-review of Plan U, R-M2).
func TestAMultiRangeHitIsServed(t *testing.T) {
	g := newRig(t, nil)
	_, _, sha := tiny(g)
	p := "/hf/org/tiny/resolve/" + sha + "/config.json"
	if resp, _ := g.get(p); resp.StatusCode != 200 {
		t.Fatal(resp.StatusCode)
	}
	g.settle()
	resp, body := g.get(p, "Range", "bytes=0-1,3-4")
	if resp.StatusCode != http.StatusPartialContent || !strings.HasPrefix(resp.Header.Get("Content-Type"), "multipart/byteranges") ||
		resp.Header.Get(cache.CacheHeader) != "hit" || !strings.Contains(body, string(configV2[:2])) || !strings.Contains(body, string(configV2[3:5])) {
		t.Errorf("%d %v %q", resp.StatusCode, resp.Header, body)
	}
}

// A mixed-case id's objects are all found by the store's walk, and none is
// an orphan, on a store that ignores case (the rig's, on APFS) as on any
// other: the ref, keyed by the id lowercased, lives apart from the id's
// infos and tree pages, so its directory is never theirs spelled another
// way (the re-review of Plan U, R-M3). Before, the walk passed over the
// info, and reconcile removed it as an orphan.
func TestAMixedCaseIDKeepsEveryObjectOnTheWalk(t *testing.T) {
	g := newRig(t, nil)
	r := g.hub.add(false, "Org/Mixed", "", map[string]hubFile{"config.json": {body: configV1}, "model.safetensors": {body: weights, lfs: true}})
	var sha string
	for s := range r.commits {
		sha = s
	}
	for _, p := range []string{"/hf/Org/Mixed/resolve/main/config.json", "/hf/api/models/Org/Mixed/tree/main", "/hf/Org/Mixed/resolve/main/model.safetensors"} {
		if resp, _ := g.get(p); resp.StatusCode != 200 {
			t.Fatalf("%s: %d", p, resp.StatusCode)
		}
	}
	g.settle()
	keys := g.heldKeys()
	for _, want := range []string{refKey(repoID{id: "Org/Mixed"}, "main"), infoKey(repoID{id: "Org/Mixed"}, sha), sha256Key(sum256(weights)), gitSHA1Key(gitSHA1(configV1))} {
		if !slices.Contains(keys, want) {
			t.Errorf("the walk passes over %s: %v", want, keys)
		}
	}
	if !slices.ContainsFunc(keys, func(k string) bool { return strings.Contains(k, "/tree/") }) {
		t.Errorf("the walk passes over the tree page: %v", keys)
	}
	var orphans []store.Orphan
	if _, err := g.st.Orphans(ctx, 0, func(o store.Orphan) error { orphans = append(orphans, o); return nil }); err != nil {
		t.Fatal(err)
	}
	if len(orphans) != 0 {
		t.Errorf("orphans %+v", orphans)
	}
}

// An info stored under an id it does not name, which only a version before
// the Transform's id check could write, is never trusted as that id's: its
// own id is the canonical one, deny is matched on it and the request is
// sent to it (U7; the re-review of Plan U, R-M5).
func TestAnInfoHeldUnderAnotherIDNamesTheCanonicalOne(t *testing.T) {
	for _, deny := range []bool{true, false} {
		g := newRig(t, func(r *config.Repo) {
			if deny {
				r.Deny = []string{"org/*"}
			}
		})
		_, _, sha := tiny(g)
		resp, err := http.Get(g.hub.URL + "/api/models/org/tiny/revision/" + sha + "?blobs=true")
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		tmp, err := g.st.TempFile()
		if err != nil {
			t.Fatal(err)
		}
		tmp.Write(body)
		id := store.ID{Repo: "hf", Upstream: "huggingface.co", Key: infoKey(repoID{id: "tinylegacy"}, sha)}
		if err := g.st.Commit(ctx, id, tmp, &store.Meta{Kind: store.KindPage, Name: "tinylegacy", Size: int64(len(body)),
			SHA256: sum256(body), ContentType: "application/json", FetchedAt: g.clock.now(), CheckedAt: g.clock.now()}); err != nil {
			t.Fatal(err)
		}
		before := len(g.hub.requests(nil))
		for _, p := range []string{"/tinylegacy/resolve/" + sha + "/config.json", "/api/models/tinylegacy/revision/" + sha, "/api/models/tinylegacy/tree/" + sha} {
			resp, _ := g.get("/hf" + p)
			switch {
			case deny && resp.StatusCode != http.StatusForbidden:
				t.Errorf("%s: %d (want 403, org/* is denied)", p, resp.StatusCode)
			case !deny && (resp.StatusCode != http.StatusTemporaryRedirect || resp.Header.Get("Location") != "/hf"+strings.Replace(p, "tinylegacy", "org/tiny", 1)):
				t.Errorf("%s: %d %s (want a 307 to org/tiny)", p, resp.StatusCode, resp.Header.Get("Location"))
			}
		}
		if n := len(g.hub.requests(nil)) - before; n != 0 {
			t.Errorf("deny %v: %d requests reached the upstream", deny, n)
		}
	}
}
