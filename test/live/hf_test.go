//go:build live

package live

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"
)

// The hf case of the live suite (AI spec §9.2): the header shapes the mirror
// relies on, asked of the real huggingface.co, anonymously, on one
// tiny public model and one small dataset. The offline matrix runs against
// test/e2e/fixture's Hub, which answers in these shapes; this case is what
// notices when the Hub stops answering in them (another CDN host, an ETag
// on the 302, xetHash in the info, a code on the anonymous 401), so that
// the fixture and the hf format are corrected together.
//
// No binary and no container: the case asks the Hub directly, as the mirror
// does, with Accept-Encoding: identity and without following redirects. It
// sends under 50 requests to the API (the anonymous budget is 500 per five
// minutes) and downloads no file whole: the CDN is asked for 16 bytes.

// hfModel and hfDataset are the repositories asked about. The model is the
// one the client logs were taken with; the dataset has a
// parquet conversion under refs/convert/parquet and a legacy id.
const (
	hfModel         = "hf-internal-testing/tiny-random-bert"
	hfDataset       = "cornell-movie-review-data/rotten_tomatoes"
	hfLegacyModel   = "gpt2"
	hfLegacyTarget  = "openai-community/gpt2"
	hfLegacyDataset = "rotten_tomatoes"
)

// hfCDNHosts are the hosts a resolve redirect was seen to lead to:
// a new one is a finding for the guides' firewall list.
var hfCDNHosts = []string{"us.aws.cdn.hf.co"}

// hfMaxAPI bounds the API requests of one run.
const hfMaxAPI = 50

// hfClient asks huggingface.co and counts what it asks.
type hfClient struct {
	t   *testing.T
	c   *http.Client
	api int
}

func (h *hfClient) do(method, u string, header ...string) (*http.Response, []byte) {
	h.t.Helper()
	if !strings.HasPrefix(u, "https://") {
		u = "https://huggingface.co" + u
	}
	if strings.HasPrefix(u, "https://huggingface.co/api/") {
		h.api++
	}
	req, err := http.NewRequest(method, u, nil)
	if err != nil {
		h.t.Fatal(err)
	}
	req.Header.Set("Accept-Encoding", "identity")
	req.Header.Set("User-Agent", "kissmirror-live-test")
	for i := 0; i+1 < len(header); i += 2 {
		req.Header.Set(header[i], header[i+1])
	}
	resp, err := h.c.Do(req)
	if err != nil {
		h.t.Fatalf("%s %s: %v", method, u, err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	return resp, b
}

// want checks one header, "" meaning absent.
func (h *hfClient) want(what string, resp *http.Response, name, want string) {
	h.t.Helper()
	if got := resp.Header.Get(name); got != want {
		h.t.Errorf("%s: %s = %q, want %q", what, name, got, want)
	}
}

func (h *hfClient) status(what string, resp *http.Response, status int, code string) {
	h.t.Helper()
	if resp.StatusCode != status || resp.Header.Get("X-Error-Code") != code {
		h.t.Errorf("%s: %d X-Error-Code %q, want %d %q", what, resp.StatusCode, resp.Header.Get("X-Error-Code"), status, code)
	}
}

var hubWeakETag = regexp.MustCompile(`^W/"[0-9a-f]+-[A-Za-z0-9+/]{27}"$`)

type hfSibling struct {
	RFilename string `json:"rfilename"`
	BlobID    string `json:"blobId"`
	Size      *int64 `json:"size"`
	LFS       *struct {
		SHA256 string `json:"sha256"`
		Size   int64  `json:"size"`
	} `json:"lfs"`
	XetHash *string `json:"xetHash"`
}

func TestLiveHF(t *testing.T) {
	requireHF(t)
	h := &hfClient{t: t, c: &http.Client{Timeout: 60 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
	defer func() {
		t.Logf("%d API requests", h.api)
		if h.api >= hfMaxAPI {
			t.Errorf("%d API requests: the budget of this case is under %d", h.api, hfMaxAPI)
		}
	}()
	t.Run("model", func(t *testing.T) { h.t = t; liveHFModel(h) })
	t.Run("dataset", func(t *testing.T) { h.t = t; liveHFDataset(h) })
	t.Run("legacy", func(t *testing.T) { h.t = t; liveHFLegacy(h) })
}

// ref asks the ref query, checks its exact shape and the 304
// of its revalidation, and returns the commit.
func (h *hfClient) ref(typ, id, rev string) string {
	t := h.t
	t.Helper()
	path := "/api/" + typ + "s/" + id + "/revision/" + url.PathEscape(rev) + "?expand%5B%5D=sha&expand%5B%5D=gated"
	resp, body := h.do("GET", path)
	var keys []string
	dec := json.NewDecoder(strings.NewReader(string(body)))
	var doc map[string]json.RawMessage
	if resp.StatusCode != 200 || json.Unmarshal(body, &doc) != nil {
		t.Fatalf("%s: %d %s", path, resp.StatusCode, body)
	}
	dec.Token()
	for dec.More() {
		k, _ := dec.Token()
		keys = append(keys, k.(string))
		var skip json.RawMessage
		dec.Decode(&skip)
	}
	if strings.Join(keys, ",") != "_id,id,sha,gated" {
		t.Errorf("%s: keys %v, want _id,id,sha,gated in that order (the fixture writes them so)", path, keys)
	}
	var sha string
	json.Unmarshal(doc["sha"], &sha)
	if !regexp.MustCompile(`^[0-9a-f]{40}$`).MatchString(sha) {
		t.Fatalf("%s: sha %q", path, sha)
	}
	etag := resp.Header.Get("ETag")
	if !hubWeakETag.MatchString(etag) {
		t.Errorf("%s: ETag %q is not the web server's weak W/\"<len>-<sha1 base64>\"", path, etag)
	}
	h.want(path, resp, "X-Repo-Commit", "")
	resp, _ = h.do("GET", path, "If-None-Match", etag)
	if resp.StatusCode != http.StatusNotModified {
		t.Errorf("%s with If-None-Match: %d, want 304 (a ref revalidates for free)", path, resp.StatusCode)
	}
	return sha
}

func (h *hfClient) siblings(typ, id, sha string) []hfSibling {
	h.t.Helper()
	resp, body := h.do("GET", "/api/"+typ+"s/"+id+"/revision/"+sha+"?blobs=true")
	var info struct {
		SHA      string      `json:"sha"`
		Siblings []hfSibling `json:"siblings"`
	}
	if resp.StatusCode != 200 || json.Unmarshal(body, &info) != nil || info.SHA != sha {
		h.t.Fatalf("info with blobs=true: %d %s", resp.StatusCode, body)
	}
	for _, s := range info.Siblings {
		if s.BlobID == "" || s.Size == nil {
			h.t.Errorf("sibling %s has no blobId or size: the mirror derives every entry from them", s.RFilename)
		}
		if s.XetHash != nil {
			h.t.Errorf("sibling %s carries xetHash: the info is served as stored, so the mirror must now strip it", s.RFilename)
		}
	}
	return info.Siblings
}

// regular checks a regular file's resolve: a relative 307 to the resolve
// cache with the git sha1 in X-Linked-Etag, then the bytes' headers.
func (h *hfClient) regular(prefix, rev, sha string, f hfSibling) {
	t := h.t
	t.Helper()
	what := "HEAD resolve " + f.RFilename
	resp, _ := h.do("HEAD", prefix+"/resolve/"+url.PathEscape(rev)+"/"+f.RFilename)
	loc := resp.Header.Get("Location")
	if resp.StatusCode != http.StatusTemporaryRedirect || !strings.HasPrefix(loc, "/api/resolve-cache/") ||
		!strings.Contains(loc, "/"+sha+"/"+f.RFilename+"?") || !strings.Contains(loc, "&etag=%22"+f.BlobID+"%22") {
		t.Errorf("%s: %d Location %q: want a relative 307 to /api/resolve-cache/.../%s/%s?...&etag=%%22<sha1>%%22",
			what, resp.StatusCode, loc, sha, f.RFilename)
	}
	h.want(what, resp, "X-Linked-Etag", `"`+f.BlobID+`"`)
	h.want(what, resp, "X-Repo-Commit", sha)
	h.want(what, resp, "ETag", "")
	// Absent until December 2026: X-Linked-Size no longer marks an LFS
	// file, which the mirror tells by the info's lfs (AI spec §5.3).
	h.want(what, resp, "X-Linked-Size", fmt.Sprint(*f.Size))
	if loc == "" {
		return
	}
	resp, _ = h.do("HEAD", loc)
	if resp.StatusCode != 200 {
		t.Fatalf("HEAD %s: %d", loc, resp.StatusCode)
	}
	h.want("resolve-cache", resp, "ETag", `"`+f.BlobID+`"`)
	h.want("resolve-cache", resp, "Content-Length", fmt.Sprint(*f.Size))
	h.want("resolve-cache", resp, "X-Repo-Commit", sha)
	h.want("resolve-cache", resp, "Content-Disposition",
		fmt.Sprintf(`inline; filename*=UTF-8''%s; filename="%s";`, f.RFilename, f.RFilename))
}

// lfs checks an LFS file's resolve: a 302 to the CDN with the hashes in
// X-Linked-*, the Xet signals, and no ETag; then 16 bytes from the CDN,
// whose ETag is the Xet hash, not the sha256.
func (h *hfClient) lfs(prefix, rev, sha string, f hfSibling) {
	t := h.t
	t.Helper()
	what := "HEAD resolve " + f.RFilename
	resp, _ := h.do("HEAD", prefix+"/resolve/"+url.PathEscape(rev)+"/"+f.RFilename)
	loc := resp.Header.Get("Location")
	u, err := url.Parse(loc)
	if resp.StatusCode != http.StatusFound || err != nil || u.Scheme != "https" {
		t.Fatalf("%s: %d Location %q: want a 302 to an absolute https URL", what, resp.StatusCode, loc)
	}
	known := false
	for _, host := range hfCDNHosts {
		known = known || u.Host == host
	}
	if !known {
		t.Errorf("%s: redirected to %s, not one of %v: add it to the guides' host list and here", what, u.Host, hfCDNHosts)
	}
	h.want(what, resp, "X-Repo-Commit", sha)
	h.want(what, resp, "X-Linked-Etag", `"`+f.LFS.SHA256+`"`)
	h.want(what, resp, "X-Linked-Size", fmt.Sprint(f.LFS.Size))
	h.want(what, resp, "ETag", "")
	h.want(what, resp, "Content-Disposition", "")
	h.want(what, resp, "Cache-Control", "no-store")
	xet := resp.Header.Get("X-Xet-Hash")
	link := resp.Header.Get("Link")
	if xet == "" || !strings.Contains(link, `rel="xet-auth"`) || !strings.Contains(link, `rel="xet-reconstruction-info"`) {
		t.Errorf("%s: X-Xet-Hash %q, Link %q: the Xet signals the mirror strips", what, xet, link)
	}
	if resp.Header.Get("X-Xet-Refresh-Route") != "" {
		t.Errorf("%s: X-Xet-Refresh-Route is new: strip it too", what)
	}
	resp, body := h.do("GET", loc, "Range", "bytes=0-15")
	if resp.StatusCode != http.StatusPartialContent || len(body) != 16 {
		t.Fatalf("CDN range: %d, %d bytes", resp.StatusCode, len(body))
	}
	h.want("CDN", resp, "Content-Range", fmt.Sprintf("bytes 0-15/%d", f.LFS.Size))
	if xet != "" {
		h.want("CDN", resp, "ETag", `"`+xet+`"`)
	}
}

func liveHFModel(h *hfClient) {
	t := h.t
	sha := h.ref("model", hfModel, "main")
	sibs := h.siblings("model", hfModel, sha)
	var cfg, lfs *hfSibling
	for i, s := range sibs {
		switch {
		case s.RFilename == "config.json":
			cfg = &sibs[i]
		case s.LFS != nil && (lfs == nil || s.LFS.Size < lfs.LFS.Size):
			lfs = &sibs[i]
		}
	}
	if cfg == nil || lfs == nil {
		t.Fatalf("%s has no config.json or no LFS file: pick another model", hfModel)
	}
	h.regular("/"+hfModel, "main", sha, *cfg)
	h.lfs("/"+hfModel, sha, sha, *lfs)

	resp, _ := h.do("HEAD", "/"+hfModel+"/resolve/main/added_tokens.json")
	h.status("a missing file", resp, 404, "EntryNotFound")
	h.want("a missing file", resp, "X-Repo-Commit", sha)
	resp, _ = h.do("HEAD", "/"+hfModel+"/resolve/no-such-branch/config.json")
	h.status("an unknown revision", resp, 404, "RevisionNotFound")
	resp, _ = h.do("HEAD", "/hf-internal-testing/kissmirror-no-such-repo/resolve/main/config.json")
	h.status("an unknown repository", resp, 401, "")
	resp, _ = h.do("GET", "/api/models/hf-internal-testing/kissmirror-no-such-repo")
	h.status("an unknown repository on the API", resp, 401, "")

	// The tree: pages linked by an absolute URL whose query is normalised,
	// xetHash on the LFS entries, a limit above 1 000 refused.
	resp, _ = h.do("GET", "/api/models/"+hfModel+"/tree/"+sha+"?limit=2")
	next := regexp.MustCompile(`^<([^>]+)>; rel="next"$`).FindStringSubmatch(resp.Header.Get("Link"))
	wantNext := "https://huggingface.co/api/models/" + hfModel + "/tree/" + sha + "?expand=false&recursive=false&limit=2&cursor="
	if resp.StatusCode != 200 || next == nil || !strings.HasPrefix(next[1], wantNext) {
		t.Errorf("tree page: %d Link %q, want <%s...>; rel=\"next\"", resp.StatusCode, resp.Header.Get("Link"), wantNext)
	} else if resp, _ = h.do("GET", next[1]); resp.StatusCode != 200 {
		t.Errorf("the next page: %d", resp.StatusCode)
	}
	_, body := h.do("GET", "/api/models/"+hfModel+"/tree/"+sha+"?recursive=true")
	var entries []struct {
		Type    string          `json:"type"`
		LFS     json.RawMessage `json:"lfs"`
		XetHash string          `json:"xetHash"`
	}
	json.Unmarshal(body, &entries)
	for _, e := range entries {
		if e.LFS != nil && e.XetHash == "" {
			t.Errorf("a tree entry with lfs and no xetHash: the mirror's stripper has nothing to strip")
		}
	}
	resp, _ = h.do("GET", "/api/models/"+hfModel+"/tree/"+sha+"?limit=2000")
	h.status("tree limit=2000", resp, 400, "")
	resp, body = h.do("GET", "/api/models/"+hfModel+"/xet-read-token/"+sha)
	if resp.StatusCode != 200 || !strings.Contains(string(body), `"casUrl"`) {
		t.Errorf("xet-read-token: %d %s", resp.StatusCode, body)
	}
	// A case variant is redirected, relative, with its query.
	variant := "/api/models/HF-Internal-Testing/Tiny-Random-Bert/revision/main?expand%5B%5D=sha"
	resp, _ = h.do("GET", variant)
	if resp.StatusCode != http.StatusTemporaryRedirect ||
		resp.Header.Get("Location") != "/api/models/"+hfModel+"/revision/main?expand%5B%5D=sha" {
		t.Errorf("case variant: %d %q", resp.StatusCode, resp.Header.Get("Location"))
	}
}

func liveHFDataset(h *hfClient) {
	t := h.t
	sha := h.ref("dataset", hfDataset, "main")
	conv := h.ref("dataset", hfDataset, "refs/convert/parquet")
	if conv == sha {
		t.Errorf("refs/convert/parquet is main's commit: the fixture's separate history is then wrong")
	}
	var readme, train *hfSibling
	sibs := h.siblings("dataset", hfDataset, sha)
	for i, s := range sibs {
		switch s.RFilename {
		case "README.md":
			readme = &sibs[i]
		case "train.parquet":
			train = &sibs[i]
		}
	}
	if readme == nil || train == nil || train.LFS == nil {
		t.Fatalf("%s has no README.md or no LFS train.parquet", hfDataset)
	}
	h.regular("/datasets/"+hfDataset, "main", sha, *readme)
	h.lfs("/datasets/"+hfDataset, sha, sha, *train)

	// The convert ref: README.md is absent there, and the 404 names the
	// commit, which is how datasets learns it. Its train
	// file is main's bytes.
	resp, _ := h.do("HEAD", "/datasets/"+hfDataset+"/resolve/refs%2Fconvert%2Fparquet/README.md")
	h.status("README.md on refs/convert/parquet", resp, 404, "EntryNotFound")
	h.want("README.md on refs/convert/parquet", resp, "X-Repo-Commit", conv)
	resp, _ = h.do("HEAD", "/datasets/"+hfDataset+"/resolve/refs%2Fconvert%2Fparquet/default/train/0000.parquet")
	h.want("the converted train split", resp, "X-Linked-Etag", `"`+train.LFS.SHA256+`"`)
	resp, _ = h.do("HEAD", "/datasets/"+hfDataset+"/resolve/refs/convert/parquet/README.md")
	h.status("an unencoded refs/convert/parquet", resp, 404, "RevisionNotFound")
	h.want("an unencoded refs/convert/parquet", resp, "X-Error-Message", "Invalid rev id: refs")
}

func liveHFLegacy(h *hfClient) {
	t := h.t
	// A legacy model id: redirected on the API, served in place on resolve.
	resp, _ := h.do("GET", "/api/models/"+hfLegacyModel+"/revision/main?expand%5B%5D=sha")
	if resp.StatusCode != http.StatusTemporaryRedirect ||
		resp.Header.Get("Location") != "/api/models/"+hfLegacyTarget+"/revision/main?expand%5B%5D=sha" {
		t.Errorf("legacy model on the API: %d %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	resp, _ = h.do("HEAD", "/"+hfLegacyModel+"/resolve/main/config.json")
	if resp.StatusCode != 200 || !regexp.MustCompile(`^"[0-9a-f]{40}"$`).MatchString(resp.Header.Get("ETag")) ||
		resp.Header.Get("X-Repo-Commit") == "" {
		t.Errorf("legacy model resolve: %d ETag %q, want a 200 in place with the git sha1", resp.StatusCode, resp.Header.Get("ETag"))
	}
	// A legacy dataset id: redirected on resolve too.
	resp, _ = h.do("HEAD", "/datasets/"+hfLegacyDataset+"/resolve/main/README.md")
	if resp.StatusCode != http.StatusTemporaryRedirect ||
		resp.Header.Get("Location") != "/datasets/"+hfDataset+"/resolve/main/README.md" {
		t.Errorf("legacy dataset resolve: %d %q", resp.StatusCode, resp.Header.Get("Location"))
	}
}

// requireHF skips the case when huggingface.co cannot be reached.
func requireHF(t *testing.T) {
	t.Helper()
	c := &http.Client{Timeout: 15 * time.Second}
	resp, err := c.Head("https://huggingface.co/api/models/" + hfModel + "/revision/main?expand%5B%5D=sha")
	if err != nil {
		skipOrFail(t, fmt.Sprintf("huggingface.co is not reachable: %v", err))
		return
	}
	resp.Body.Close()
	if resp.StatusCode >= 500 || resp.StatusCode == http.StatusTooManyRequests {
		skipOrFail(t, fmt.Sprintf("huggingface.co answered %d", resp.StatusCode))
	}
}
