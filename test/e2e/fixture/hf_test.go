package fixture_test

import (
	"archive/zip"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/jonhicks/kissmirror/test/e2e/fixture"
)

// The fixture Hub is what every hf row of the matrix believes the Hub is.
// Its answers are checked here against the shapes the live Hub gave on
// 2026-09-28 (survey §8): a fixture that drifted from them would let a
// mirror pass the matrix and fail on huggingface.co. The real clients were
// run against it too (the lane report says which); these tests keep it
// honest without Python.

const hubToken = "hf_fixture_token"

// hubDo sends a request without following redirects, which is how every
// check below sees the Hub's own answer.
func hubDo(t *testing.T, method, u string, header ...string) (*http.Response, []byte) {
	t.Helper()
	req, err := http.NewRequest(method, u, nil)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i+1 < len(header); i += 2 {
		req.Header.Set(header[i], header[i+1])
	}
	return hubSend(t, req)
}

func hubSend(t *testing.T, req *http.Request) (*http.Response, []byte) {
	t.Helper()
	c := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Transport: &http.Transport{DisableCompression: true}}
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, b
}

func startHub(t *testing.T) (*fixture.Hub, fixture.HFNames) {
	t.Helper()
	return fixture.StartHub(t, fixture.HubOptions{Families: []string{"demo"}, Token: hubToken}), fixture.HFFamily("demo")
}

func wantHeader(t *testing.T, what string, resp *http.Response, name, want string) {
	t.Helper()
	if got := resp.Header.Get(name); got != want {
		t.Errorf("%s: %s = %q, want %q", what, name, got, want)
	}
}

func wantError(t *testing.T, what string, resp *http.Response, status int, code string) {
	t.Helper()
	if resp.StatusCode != status || resp.Header.Get("X-Error-Code") != code {
		t.Errorf("%s: %d %q, want %d %q", what, resp.StatusCode, resp.Header.Get("X-Error-Code"), status, code)
	}
}

func TestHubHashesAreTheHubs(t *testing.T) {
	// `printf 'hello\n' | git hash-object --stdin`.
	if got := fixture.GitBlobSHA1([]byte("hello\n")); got != "ce013625030ba8dba906f756967f9e9ca394464a" {
		t.Errorf("GitBlobSHA1 = %s", got)
	}
	h, n := fixture.NewHub(fixture.HubOptions{Families: []string{"demo"}}), fixture.HFFamily("demo")
	repo := h.Model(n.GPT2)
	c := repo.Commit(h.Ref(repo, "main"))
	st := c.File("model.safetensors")
	if !st.LFS || st.SHA256 != hexSHA256(st.Bytes) || st.ETag() != st.SHA256 {
		t.Errorf("model.safetensors: LFS %v, sha256 %s, ETag %s", st.LFS, st.SHA256, st.ETag())
	}
	// An LFS file's blob id is the git sha1 of its pointer (survey §8.2).
	pointer := fmt.Sprintf("version https://git-lfs.github.com/spec/v1\noid sha256:%s\nsize %d\n", st.SHA256, len(st.Bytes))
	if st.BlobID != fixture.GitBlobSHA1([]byte(pointer)) || st.PointerSize != len(pointer) {
		t.Errorf("model.safetensors: blobId %s, pointerSize %d", st.BlobID, st.PointerSize)
	}
	cfg := c.File("config.json")
	if cfg.LFS || cfg.ETag() != fixture.GitBlobSHA1(cfg.Bytes) {
		t.Errorf("config.json: LFS %v, ETag %s", cfg.LFS, cfg.ETag())
	}

	again := fixture.NewHub(fixture.HubOptions{Families: []string{"demo"}})
	if again.Ref(again.Model(n.GPT2), "main") != c.SHA {
		t.Errorf("the commits must be the same on every run: a row may pin one")
	}
	other := fixture.NewHub(fixture.HubOptions{Families: []string{"other"}})
	seen := map[string]string{}
	for _, id := range []string{n.GPT2, n.Pickle, n.RemoteCode, n.Gated} {
		for _, cm := range h.Model(id).Commits() {
			for _, f := range cm.Files {
				seen[f.ETag()] = id + "/" + f.Path
			}
		}
	}
	on := fixture.HFFamily("other")
	for _, id := range []string{on.GPT2, on.Pickle, on.RemoteCode, on.Gated} {
		for _, cm := range other.Model(id).Commits() {
			for _, f := range cm.Files {
				if s, ok := seen[f.ETag()]; ok {
					t.Errorf("two families share %s (%s): parallel rows would see each other's downloads", f.Path, s)
				}
			}
		}
	}
	// A fork's weights are one blob, and the convert ref's parquet is main's.
	if h.Model(n.GPT2Copy).Commits()[0].File("model.safetensors").SHA256 != st.SHA256 {
		t.Errorf("the copy's model.safetensors must be byte-identical to the GPT-2's")
	}
	ds := h.Dataset(n.Parquet)
	main, conv := ds.Commit(h.Ref(ds, "main")), ds.Commit(h.Ref(ds, "refs/convert/parquet"))
	if main.File("train.parquet").SHA256 != conv.File("default/train/0000.parquet").SHA256 {
		t.Errorf("refs/convert/parquet must hold main's train.parquet bytes")
	}
}

func hexSHA256(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

// TestHubFilesAreRealFiles checks the generated files are what their names
// say, the way the libraries that read them start reading.
func TestHubFilesAreRealFiles(t *testing.T) {
	h, n := fixture.NewHub(fixture.HubOptions{Families: []string{"demo"}}), fixture.HFFamily("demo")
	head := func(id string) *fixture.HFCommit {
		r := h.Model(id)
		if r == nil {
			r = h.Dataset(id)
		}
		return r.Commit(h.Ref(r, "main"))
	}
	st := head(n.GPT2).File("model.safetensors").Bytes
	hl := binary.LittleEndian.Uint64(st[:8])
	var header map[string]struct {
		DType   string  `json:"dtype"`
		Shape   []int   `json:"shape"`
		Offsets [2]int  `json:"data_offsets"`
		Format  *string `json:"format"`
	}
	if err := json.Unmarshal(st[8:8+hl], &header); err != nil || hl%8 != 0 {
		t.Fatalf("safetensors header (%d bytes): %v", hl, err)
	}
	end := 0
	for name, tn := range header {
		if name == "__metadata__" {
			continue
		}
		end = max(end, tn.Offsets[1])
		if n := 4 * prod(tn.Shape); tn.DType != "F32" || tn.Offsets[1]-tn.Offsets[0] != n {
			t.Errorf("%s: %s %v at %v", name, tn.DType, tn.Shape, tn.Offsets)
		}
	}
	if _, ok := header["transformer.wte.weight"]; !ok || uint64(len(st)) != 8+hl+uint64(end) {
		t.Errorf("safetensors: %d tensors, %d bytes of data for a %d-byte file", len(header), end, len(st))
	}

	bin := head(n.Pickle).File("pytorch_model.bin").Bytes
	zr, err := zip.NewReader(bytes.NewReader(bin), int64(len(bin)))
	if err != nil {
		t.Fatalf("pytorch_model.bin is not a zip: %v", err)
	}
	names := map[string]bool{}
	for _, f := range zr.File {
		names[f.Name] = true
		if f.Method != zip.Store {
			t.Errorf("%s is compressed: torch reads stored records", f.Name)
		}
	}
	for _, want := range []string{"pytorch_model/data.pkl", "pytorch_model/version", "pytorch_model/data/0"} {
		if !names[want] {
			t.Errorf("pytorch_model.bin has no %s (%v)", want, names)
		}
	}

	var tok struct {
		Model struct {
			Type  string         `json:"type"`
			Vocab map[string]int `json:"vocab"`
		} `json:"model"`
	}
	if err := json.Unmarshal(head(n.GPT2).File("tokenizer.json").Bytes, &tok); err != nil || tok.Model.Type != "WordLevel" ||
		len(tok.Model.Vocab) != 64 || tok.Model.Vocab["demo"] != 3 {
		t.Errorf("tokenizer.json: %v, %s with %d words", err, tok.Model.Type, len(tok.Model.Vocab))
	}

	pq := head(n.Parquet).File("train.parquet").Bytes
	footer := int(binary.LittleEndian.Uint32(pq[len(pq)-8:]))
	if string(pq[:4]) != "PAR1" || string(pq[len(pq)-4:]) != "PAR1" || footer <= 0 || footer > len(pq)-12 ||
		!bytes.Contains(pq, []byte("demo train row 7")) {
		t.Errorf("train.parquet: %d bytes, footer %d", len(pq), footer)
	}
	if got := len(head(n.Many).Files); got != fixture.HFManyFiles+2 {
		t.Errorf("the many-files dataset has %d files", got)
	}
}

func prod(s []int) int {
	n := 1
	for _, d := range s {
		n *= d
	}
	return n
}

var expressETag = regexp.MustCompile(`^W/"[0-9a-f]+-[A-Za-z0-9+/]{27}"$`)

func TestHubInfo(t *testing.T) {
	h, n := startHub(t)
	repo := h.Model(n.GPT2)
	resp, bare := hubDo(t, "GET", h.URL()+"/api/models/"+n.GPT2)
	_, main := hubDo(t, "GET", h.URL()+"/api/models/"+n.GPT2+"/revision/main")
	if resp.StatusCode != 200 || !bytes.Equal(bare, main) {
		t.Errorf("/api/models/<id> and /revision/main must be the same document (survey §8.2)")
	}
	if !expressETag.MatchString(resp.Header.Get("ETag")) || resp.Header.Get("X-Repo-Commit") != "" {
		t.Errorf("info headers: ETag %q, X-Repo-Commit %q", resp.Header.Get("ETag"), resp.Header.Get("X-Repo-Commit"))
	}
	var doc struct {
		ID, SHA  string
		Gated    any
		Siblings []struct {
			RFilename string `json:"rfilename"`
			BlobID    string `json:"blobId"`
			Size      *int   `json:"size"`
			LFS       *struct {
				SHA256 string `json:"sha256"`
			} `json:"lfs"`
		}
	}
	json.Unmarshal(bare, &doc)
	if doc.ID != n.GPT2 || doc.SHA != h.Ref(repo, "main") || doc.Gated != false || doc.Siblings[0].BlobID != "" {
		t.Errorf("info without blobs: %+v", doc)
	}
	_, blobs := hubDo(t, "GET", h.URL()+"/api/models/"+n.GPT2+"/revision/main?blobs=true")
	json.Unmarshal(blobs, &doc)
	for _, s := range doc.Siblings {
		f := repo.Commit(doc.SHA).File(s.RFilename)
		if f == nil || s.BlobID != f.BlobID || s.Size == nil || *s.Size != len(f.Bytes) || (s.LFS != nil) != f.LFS ||
			f.LFS && s.LFS.SHA256 != f.SHA256 {
			t.Errorf("blobs=true sibling %+v", s)
		}
	}

	// The ref query of U2/U18: exactly _id, id and the fields asked, in the
	// order asked, as the live Hub answered it.
	_, ref := hubDo(t, "GET", h.URL()+"/api/models/"+n.GPT2+"/revision/main?expand%5B%5D=sha&expand%5B%5D=gated")
	want := fmt.Sprintf(`{"_id":%q,"id":%q,"sha":%q,"gated":false}`, repo.MongoID, n.GPT2, doc.SHA)
	if string(ref) != want {
		t.Errorf("expand[]=sha&expand[]=gated:\n got %s\nwant %s", ref, want)
	}
	resp, _ = hubDo(t, "GET", h.URL()+"/api/models/"+n.GPT2+"/revision/main?expand%5B%5D=sha&expand%5B%5D=gated")
	etag := resp.Header.Get("ETag")
	resp, body := hubDo(t, "GET", h.URL()+"/api/models/"+n.GPT2+"/revision/main?expand%5B%5D=sha&expand%5B%5D=gated",
		"If-None-Match", etag)
	if resp.StatusCode != http.StatusNotModified || len(body) != 0 {
		t.Errorf("If-None-Match %s: %d", etag, resp.StatusCode)
	}
	_, gated := hubDo(t, "GET", h.URL()+"/api/models/"+n.Gated+"?expand%5B%5D=gated")
	if !strings.HasSuffix(string(gated), `"gated":"manual"}`) {
		t.Errorf("a gated repo's expand[]=gated: %s", gated)
	}

	resp, body = hubDo(t, "GET", h.URL()+"/api/models/"+n.GPT2+"/revision/nope")
	wantError(t, "unknown revision", resp, 404, "RevisionNotFound")
	if string(body) != `{"error":"Invalid rev id: nope"}` {
		t.Errorf("unknown revision body %s", body)
	}
	// An unencoded refs/convert/parquet is no route at all on the API.
	resp, _ = hubDo(t, "GET", h.URL()+"/api/datasets/"+n.Parquet+"/revision/refs/convert/parquet")
	wantError(t, "unencoded revision", resp, 404, "")
	resp, body = hubDo(t, "GET", h.URL()+"/api/datasets/"+n.Parquet+"/revision/refs%2Fconvert%2Fparquet?blobs=true")
	var conv struct{ SHA string }
	json.Unmarshal(body, &conv)
	ds := h.Dataset(n.Parquet)
	if resp.StatusCode != 200 || conv.SHA != h.Ref(ds, "refs/convert/parquet") || conv.SHA == h.Ref(ds, "main") {
		t.Errorf("refs%%2Fconvert%%2Fparquet: %d %s", resp.StatusCode, body)
	}
}

func TestHubGzip(t *testing.T) {
	h, n := startHub(t)
	resp, plain := hubDo(t, "GET", h.URL()+"/api/models/"+n.GPT2+"?blobs=true")
	resp2, gz := hubDo(t, "GET", h.URL()+"/api/models/"+n.GPT2+"?blobs=true", "Accept-Encoding", "gzip")
	if resp2.Header.Get("Content-Encoding") != "gzip" || resp2.Header.Get("ETag") != resp.Header.Get("ETag") ||
		!bytes.Equal(gunzip(t, gz), plain) {
		t.Errorf("API gzip: %q, ETag %q vs %q", resp2.Header.Get("Content-Encoding"), resp2.Header.Get("ETag"),
			resp.Header.Get("ETag"))
	}
	f := h.Model(n.GPT2).Commit(h.Ref(h.Model(n.GPT2), "main")).File("tokenizer.json")
	cache := h.URL() + h.Model(n.GPT2).ResolveCachePath(h.Ref(h.Model(n.GPT2), "main"), "tokenizer.json")
	resp, gz = hubDo(t, "GET", cache, "Accept-Encoding", "gzip")
	if resp.Header.Get("ETag") != `W/"`+f.BlobID+`"` || !bytes.Equal(gunzip(t, gz), f.Bytes) {
		t.Errorf("resolve gzip: ETag %q", resp.Header.Get("ETag"))
	}
	resp, body := hubDo(t, "GET", cache, "Accept-Encoding", "identity")
	if resp.Header.Get("ETag") != `"`+f.BlobID+`"` || !bytes.Equal(body, f.Bytes) {
		t.Errorf("resolve identity: ETag %q", resp.Header.Get("ETag"))
	}
}

func gunzip(t *testing.T, b []byte) []byte {
	t.Helper()
	zr, err := gzip.NewReader(bytes.NewReader(b))
	if err != nil {
		t.Fatalf("not gzip: %v", err)
	}
	out, _ := io.ReadAll(zr)
	return out
}

func TestHubResolveRegularFile(t *testing.T) {
	h, n := startHub(t)
	repo := h.Model(n.GPT2)
	sha := h.Ref(repo, "main")
	f := repo.Commit(sha).File("config.json")
	for _, method := range []string{"HEAD", "GET"} {
		resp, body := hubDo(t, method, h.URL()+"/"+n.GPT2+"/resolve/main/config.json")
		// The live answer, byte for byte in shape (survey §8.1).
		want := "/api/resolve-cache/models/" + n.GPT2 + "/" + sha + "/config.json?%2F" +
			strings.ReplaceAll(n.GPT2, "/", "%2F") + "%2Fresolve%2Fmain%2Fconfig.json=&etag=%22" + f.BlobID + "%22"
		if resp.StatusCode != 307 || resp.Header.Get("Location") != want {
			t.Errorf("%s: %d Location %q\nwant %q", method, resp.StatusCode, resp.Header.Get("Location"), want)
		}
		wantHeader(t, method, resp, "X-Linked-Etag", `"`+f.BlobID+`"`)
		wantHeader(t, method, resp, "X-Repo-Commit", sha)
		wantHeader(t, method, resp, "ETag", "")
		wantHeader(t, method, resp, "X-Linked-Size", "")
		if method == "GET" && string(body) != "Temporary Redirect. Redirecting to "+want {
			t.Errorf("307 body %q", body)
		}
	}
	resp, body := hubDo(t, "GET", h.URL()+repo.ResolveCachePath(sha, "config.json"))
	if resp.StatusCode != 200 || !bytes.Equal(body, f.Bytes) || fixture.GitBlobSHA1(body) != f.BlobID {
		t.Errorf("resolve-cache: %d, %d bytes", resp.StatusCode, len(body))
	}
	wantHeader(t, "resolve-cache", resp, "ETag", `"`+f.BlobID+`"`)
	wantHeader(t, "resolve-cache", resp, "X-Repo-Commit", sha)
	wantHeader(t, "resolve-cache", resp, "Content-Disposition", `inline; filename*=UTF-8''config.json; filename="config.json";`)
	resp, body = hubDo(t, "GET", h.URL()+repo.ResolveCachePath(sha, "config.json"), "Range", "bytes=0-9")
	if resp.StatusCode != 206 || !bytes.Equal(body, f.Bytes[:10]) {
		t.Errorf("resolve-cache range: %d %q", resp.StatusCode, body)
	}
	// An encoded "/" in the file path is the same file; the Location keeps
	// the path as asked (res_enc_path).
	ds := h.Dataset(n.Parquet)
	resp, _ = hubDo(t, "HEAD", h.URL()+"/datasets/"+n.Parquet+"/resolve/main/README.md")
	if !strings.HasPrefix(resp.Header.Get("Location"), "/api/resolve-cache/datasets/"+n.Parquet+"/"+h.Ref(ds, "main")+"/README.md?%2Fdatasets%2F") {
		t.Errorf("dataset Location %q", resp.Header.Get("Location"))
	}
	c := h.Counts("demo")
	if c.Class(fixture.HubResolve) != 5 || c[fixture.HubKey(fixture.HubResolve, "HEAD", "/"+n.GPT2+"/resolve/main/config.json")] != 1 {
		t.Errorf("counts %v", c.Paths())
	}
}

func TestHubResolveLFSFile(t *testing.T) {
	h, n := startHub(t)
	repo := h.Model(n.GPT2)
	sha := h.Ref(repo, "main")
	f := repo.Commit(sha).File("model.safetensors")
	resp, _ := hubDo(t, "HEAD", h.URL()+"/"+n.GPT2+"/resolve/"+sha+"/model.safetensors")
	loc := resp.Header.Get("Location")
	if resp.StatusCode != 302 || !strings.HasPrefix(loc, h.CDNURL()+repo.CDNPath(f)+"?") || h.CDNURL() == h.URL() {
		t.Fatalf("LFS HEAD: %d %q", resp.StatusCode, loc)
	}
	wantHeader(t, "LFS", resp, "X-Linked-Etag", `"`+f.SHA256+`"`)
	wantHeader(t, "LFS", resp, "X-Linked-Size", fmt.Sprint(len(f.Bytes)))
	wantHeader(t, "LFS", resp, "X-Xet-Hash", f.XetHash)
	wantHeader(t, "LFS", resp, "X-Repo-Commit", sha)
	wantHeader(t, "LFS", resp, "ETag", "")
	wantHeader(t, "LFS", resp, "Content-Disposition", "")
	link := resp.Header.Get("Link")
	if !strings.Contains(link, `/api/models/`+n.GPT2+`/xet-read-token/`+sha+`>; rel="xet-auth"`) ||
		!strings.Contains(link, h.CDNURL()+`/v1/reconstructions/`+f.XetHash+`>; rel="xet-reconstruction-info"`) {
		t.Errorf("LFS Link %q", link)
	}

	resp, body := hubDo(t, "GET", loc)
	if resp.StatusCode != 200 || hexSHA256(body) != f.SHA256 {
		t.Errorf("CDN GET: %d, sha256 %s", resp.StatusCode, hexSHA256(body))
	}
	wantHeader(t, "CDN", resp, "ETag", `"`+f.XetHash+`"`)
	wantHeader(t, "CDN", resp, "Content-Disposition", `inline; filename*=UTF-8''model.safetensors; filename="model.safetensors";`)
	resp, body = hubDo(t, "GET", loc, "Range", "bytes=0-15")
	if resp.StatusCode != 206 || !bytes.Equal(body, f.Bytes[:16]) || resp.Header.Get("Content-Range") != fmt.Sprintf("bytes 0-15/%d", len(f.Bytes)) {
		t.Errorf("CDN range: %d %s", resp.StatusCode, resp.Header.Get("Content-Range"))
	}
	u, _ := url.Parse(loc)
	resp, _ = hubDo(t, "GET", h.CDNURL()+u.Path)
	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("an unsigned CDN URL answered %d", resp.StatusCode)
	}
	c := h.Counts("demo")
	if c.Class(fixture.HubCDN) != 3 || c[fixture.HubKey(fixture.HubCDN, "GET", repo.CDNPath(f))] != 3 || c.Class(fixture.HubXet) != 0 {
		t.Errorf("counts %v", c.Paths())
	}
}

func TestHubXetIsCounted(t *testing.T) {
	h, n := startHub(t)
	repo := h.Model(n.GPT2)
	sha := h.Ref(repo, "main")
	resp, body := hubDo(t, "GET", h.URL()+"/api/models/"+n.GPT2+"/xet-read-token/"+sha)
	var tok struct{ CasURL string }
	json.Unmarshal(body, &tok)
	if resp.StatusCode != 200 || tok.CasURL != h.CDNURL() || resp.Header.Get("X-Xet-Access-Token") == "" {
		t.Errorf("xet-read-token: %d %s", resp.StatusCode, body)
	}
	f := repo.Commit(sha).File("model.safetensors")
	for _, v := range []string{"v1", "v2"} {
		if resp, _ := hubDo(t, "GET", h.CDNURL()+"/"+v+"/reconstructions/"+f.XetHash); resp.StatusCode != http.StatusForbidden {
			t.Errorf("the CAS answered %d", resp.StatusCode)
		}
	}
	if got := h.Counts("demo").Class(fixture.HubXet); got != 3 {
		t.Errorf("xet count %d, want 3: %v", got, h.Counts("demo").Paths())
	}
}

func TestHubErrors(t *testing.T) {
	h, n := startHub(t)
	sha := h.Ref(h.Model(n.GPT2), "main")
	for _, c := range []struct {
		what, method, path string
		header             []string
		status             int
		code, commit       string
	}{
		{"unknown repo, anonymous", "HEAD", "/demo/nope/resolve/main/config.json", nil, 401, "", ""},
		{"unknown repo on the API", "GET", "/api/models/demo/nope", nil, 401, "", ""},
		{"unknown repo with the token", "GET", "/api/models/demo/nope", []string{"Authorization", "Bearer " + hubToken}, 404, "RepoNotFound", ""},
		{"a wrong token", "GET", "/api/models/" + n.GPT2, []string{"Authorization", "Bearer hf_revoked"}, 401, "", ""},
		{"unknown revision", "HEAD", "/" + n.GPT2 + "/resolve/nope-branch/config.json", nil, 404, "RevisionNotFound", ""},
		{"unencoded refs/convert/parquet", "HEAD", "/datasets/" + n.Parquet + "/resolve/refs/convert/parquet/README.md", nil, 404, "RevisionNotFound", ""},
		{"unknown commit", "HEAD", "/" + n.GPT2 + "/resolve/" + strings.Repeat("0", 40) + "/config.json", nil, 404, "EntryNotFound", strings.Repeat("0", 40)},
		{"unknown file, HEAD", "HEAD", "/" + n.GPT2 + "/resolve/main/added_tokens.json", nil, 404, "EntryNotFound", sha},
		{"unknown file, GET", "GET", "/" + n.GPT2 + "/resolve/main/added_tokens.json", nil, 404, "EntryNotFound", ""},
		{"a directory", "HEAD", "/datasets/" + n.Many + "/resolve/main/data", nil, 404, "EntryNotFound", h.Ref(h.Dataset(n.Many), "main")},
		{"a double slash", "HEAD", "/" + n.GPT2 + "/resolve/main//config.json", nil, 404, "EntryNotFound", sha},
		{"gated file", "HEAD", "/" + n.Gated + "/resolve/main/config.json", nil, 401, "GatedRepo", ""},
		{"gated paths-info", "POST", "/api/models/" + n.Gated + "/paths-info/main", nil, 401, "GatedRepo", ""},
		{"POST on resolve", "POST", "/" + n.GPT2 + "/resolve/main/config.json", nil, 404, "", ""},
		{"tree of a missing path", "GET", "/api/models/" + n.GPT2 + "/tree/main/additional_chat_templates", nil, 404, "EntryNotFound", ""},
		{"a tree limit too high", "GET", "/api/models/" + n.GPT2 + "/tree/main?limit=2000", nil, 400, "", ""},
		{"a bad cursor", "GET", "/api/models/" + n.GPT2 + "/tree/main?cursor=bogus", nil, 400, "", ""},
		{"paths-info as a GET", "GET", "/api/models/" + n.GPT2 + "/paths-info/main", nil, 404, "", ""},
	} {
		resp, _ := hubDo(t, c.method, h.URL()+c.path, c.header...)
		wantError(t, c.what, resp, c.status, c.code)
		wantHeader(t, c.what, resp, "X-Repo-Commit", c.commit)
	}
	resp, body := hubDo(t, "GET", h.URL()+"/"+n.Gated+"/resolve/main/config.json")
	if !strings.HasPrefix(string(body), "Access to model "+n.Gated+" is restricted.") ||
		resp.Header.Get("WWW-Authenticate") != `Bearer realm="Authentication required", charset="UTF-8"` {
		t.Errorf("gated refusal %q", body)
	}
	resp, _ = hubDo(t, "HEAD", h.URL()+"/"+n.Gated+"/resolve/main/README.md")
	if resp.StatusCode != 307 {
		t.Errorf("a gated repo's README must be public: %d", resp.StatusCode)
	}
	resp, _ = hubDo(t, "HEAD", h.URL()+"/"+n.Gated+"/resolve/main/model.safetensors", "Authorization", "Bearer "+hubToken)
	if resp.StatusCode != 302 {
		t.Errorf("a gated file with the token: %d", resp.StatusCode)
	}
	resp, body = hubDo(t, "GET", h.URL()+"/api/models/"+n.GPT2+"/tree/main?limit=2000")
	if string(body) != `{"error":"✖ Invalid limit for index tree pagination"}` ||
		resp.Header.Get("X-Error-Message") != "* Invalid limit for index tree pagination" {
		t.Errorf("tree limit: %s %q", body, resp.Header.Get("X-Error-Message"))
	}
}

func TestHubLegacyIDsAndCase(t *testing.T) {
	h, n := startHub(t)
	repo := h.Model(n.GPT2)
	sha := h.Ref(repo, "main")
	// The API redirects, relative, and keeps the query.
	resp, _ := hubDo(t, "GET", h.URL()+"/api/models/"+n.LegacyModel+"/revision/main?expand%5B%5D=sha")
	if resp.StatusCode != 307 || resp.Header.Get("Location") != "/api/models/"+n.GPT2+"/revision/main?expand%5B%5D=sha" {
		t.Errorf("legacy API: %d %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	resp, _ = hubDo(t, "GET", h.URL()+"/api/models/"+strings.ToUpper(n.GPT2)+"/tree/"+sha+"?recursive=true")
	if resp.StatusCode != 307 || resp.Header.Get("Location") != "/api/models/"+n.GPT2+"/tree/"+sha+"?recursive=true" {
		t.Errorf("case variant on the API: %d %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	// A legacy model id is served in place on resolve, a regular file as a
	// 200 with its git sha1 and an LFS file as the usual 302.
	f := repo.Commit(sha).File("config.json")
	resp, body := hubDo(t, "GET", h.URL()+"/"+n.LegacyModel+"/resolve/main/config.json")
	if resp.StatusCode != 200 || resp.Header.Get("ETag") != `"`+f.BlobID+`"` || !bytes.Equal(body, f.Bytes) ||
		resp.Header.Get("X-Repo-Commit") != sha {
		t.Errorf("legacy resolve: %d %q", resp.StatusCode, resp.Header.Get("ETag"))
	}
	resp, _ = hubDo(t, "HEAD", h.URL()+"/"+n.LegacyModel+"/resolve/main/model.safetensors")
	if resp.StatusCode != 302 {
		t.Errorf("legacy LFS resolve: %d", resp.StatusCode)
	}
	// A legacy dataset id and a case variant are redirected on resolve.
	resp, _ = hubDo(t, "HEAD", h.URL()+"/datasets/"+n.LegacyDataset+"/resolve/main/README.md")
	if resp.StatusCode != 307 || resp.Header.Get("Location") != "/datasets/"+n.Parquet+"/resolve/main/README.md" {
		t.Errorf("legacy dataset resolve: %d %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	resp, _ = hubDo(t, "HEAD", h.URL()+"/Demo/Tiny-GPT2/resolve/main/config.json")
	if resp.StatusCode != 307 || resp.Header.Get("Location") != "/"+n.GPT2+"/resolve/main/config.json" {
		t.Errorf("case variant on resolve: %d %q", resp.StatusCode, resp.Header.Get("Location"))
	}
}

func TestHubTreePages(t *testing.T) {
	h, n := startHub(t)
	ds := h.Dataset(n.Many)
	u := h.URL() + "/api/datasets/" + n.Many + "/tree/main?recursive=true&expand=false"
	var all []string
	pages := 0
	for u != "" {
		resp, body := hubDo(t, "GET", u)
		if resp.StatusCode != 200 {
			t.Fatalf("%s: %d %s", u, resp.StatusCode, body)
		}
		var page []struct{ Type, Path, OID string }
		json.Unmarshal(body, &page)
		if len(page) > 1000 {
			t.Errorf("a page of %d entries", len(page))
		}
		for _, e := range page {
			all = append(all, e.Path)
		}
		pages++
		u = ""
		if m := regexp.MustCompile(`^<([^>]+)>; rel="next"$`).FindStringSubmatch(resp.Header.Get("Link")); m != nil {
			u = m[1]
			if !strings.HasPrefix(u, h.URL()+"/api/datasets/"+n.Many+"/tree/main?expand=false&recursive=true&limit=1000&cursor=") {
				t.Errorf("next link %q: absolute, the query normalised", u)
			}
		}
	}
	if pages != 2 || len(all) != fixture.HFManyFiles+3 || all[0] != "data" {
		t.Errorf("%d pages, %d entries, first %q", pages, len(all), all[0])
	}

	// A cursor is tied to its commit's tree.
	resp, _ := hubDo(t, "GET", h.URL()+"/api/datasets/"+n.Many+"/tree/main?recursive=true")
	next := regexp.MustCompile(`cursor=([^>]+)`).FindStringSubmatch(resp.Header.Get("Link"))[1]
	resp, _ = hubDo(t, "GET", h.URL()+"/api/datasets/"+n.Many+"/tree/main/data?cursor="+next)
	wantError(t, "a cursor of another tree", resp, 400, "")
	raw, _ := url.QueryUnescape(next)
	if outer, err := base64.StdEncoding.DecodeString(raw); err != nil || !strings.HasSuffix(string(outer), ":1000") {
		t.Errorf("cursor %q is not base64 of <base64>:<offset>", raw)
	}

	resp, body := hubDo(t, "GET", h.URL()+"/api/datasets/"+n.Many+"/tree/main?expand=true")
	var page []struct {
		LastCommit struct{ ID string } `json:"lastCommit"`
	}
	json.Unmarshal(body, &page)
	if len(page) != 3 || page[0].LastCommit.ID != h.Ref(ds, "main") || resp.Header.Get("Link") != "" {
		t.Errorf("expand=true: %d entries, %s", len(page), body)
	}
	_, body = hubDo(t, "GET", h.URL()+"/api/datasets/"+n.Many+"/tree/main/data?expand=true")
	json.Unmarshal(body, &page)
	if len(page) != 50 {
		t.Errorf("an expand=true page holds %d entries, want 50", len(page))
	}

	// xetHash on LFS entries, an encoded path, the directories first.
	_, body = hubDo(t, "GET", h.URL()+"/api/datasets/"+n.Parquet+"/tree/refs%2Fconvert%2Fparquet?recursive=true")
	var conv []map[string]any
	json.Unmarshal(body, &conv)
	if len(conv) != 6 || conv[0]["path"] != "default" || conv[5]["xetHash"] == nil || conv[3]["xetHash"] != nil {
		t.Errorf("convert tree %s", body)
	}
	_, enc := hubDo(t, "GET", h.URL()+"/api/datasets/"+n.Parquet+"/tree/refs%2Fconvert%2Fparquet/default%2Ftrain")
	if !strings.Contains(string(enc), `"path":"default/train/0000.parquet"`) {
		t.Errorf("an encoded tree path: %s", enc)
	}
}

func TestHubPathsInfo(t *testing.T) {
	h, n := startHub(t)
	post := func(ctype, body string) []map[string]any {
		req, _ := http.NewRequest("POST", h.URL()+"/api/models/"+n.GPT2+"/paths-info/main", strings.NewReader(body))
		req.Header.Set("Content-Type", ctype)
		resp, b := hubSend(t, req)
		var out []map[string]any
		if resp.StatusCode != 200 || json.Unmarshal(b, &out) != nil {
			t.Fatalf("paths-info: %d %s", resp.StatusCode, b)
		}
		return out
	}
	form := post("application/x-www-form-urlencoded", "paths=config.json&paths=model.safetensors&paths=nope&paths=config.json&expand=false")
	if len(form) != 2 || form[0]["path"] != "config.json" || form[1]["xetHash"] == nil {
		t.Errorf("form paths-info %v", form)
	}
	js := post("application/json", `{"paths":["model.safetensors"],"expand":true}`)
	if len(js) != 1 || js[0]["lastCommit"] == nil || js[0]["securityFileStatus"] == nil {
		t.Errorf("JSON paths-info %v", js)
	}
}

func TestHubSetBranch(t *testing.T) {
	h, n := startHub(t)
	repo := h.Model(n.GPT2)
	old := repo.Commits()[0].SHA
	refURL := h.URL() + "/api/models/" + n.GPT2 + "/revision/main?expand%5B%5D=sha"
	resp, _ := hubDo(t, "GET", refURL)
	etag := resp.Header.Get("ETag")
	if err := h.SetBranch("demo", "main", old); err != nil {
		t.Fatal(err)
	}
	resp, body := hubDo(t, "GET", refURL, "If-None-Match", etag)
	if resp.StatusCode != 200 || !strings.Contains(string(body), old) {
		t.Errorf("after the move: %d %s", resp.StatusCode, body)
	}
	resp, _ = hubDo(t, "HEAD", h.URL()+"/"+n.GPT2+"/resolve/main/generation_config.json")
	wantError(t, "a file the old commit lacks", resp, 404, "EntryNotFound")
	wantHeader(t, "old commit", resp, "X-Repo-Commit", old)
	if err := h.SetBranch("demo", "main", strings.Repeat("a", 40)); err == nil {
		t.Errorf("SetBranch to a commit no repository holds must fail")
	}
	if err := h.SetBranch("demo", "v1", old); err != nil || h.Ref(repo, "v1") != old {
		t.Errorf("a new branch: %v", err)
	}
}

// TestHubSlowCDNBody holds a CDN body halfway, which the crash suite kills
// a fill in the middle of.
func TestHubSlowCDNBody(t *testing.T) {
	h, n := startHub(t)
	repo := h.Model(n.GPT2)
	f := repo.Commit(h.Ref(repo, "main")).File("model.safetensors")
	resp, _ := hubDo(t, "HEAD", h.URL()+"/"+n.GPT2+"/resolve/main/model.safetensors")
	loc := resp.Header.Get("Location")
	h.SetBodyMode(fixture.BodySlow)
	done := make(chan []byte)
	go func() {
		r, err := http.Get(loc)
		if err != nil {
			done <- nil
			return
		}
		b, _ := io.ReadAll(r.Body)
		r.Body.Close()
		done <- b
	}()
	if got := <-h.Begun(); got != repo.CDNPath(f) {
		t.Errorf("Begun %q", got)
	}
	h.Release()
	if b := <-done; !bytes.Equal(b, f.Bytes) {
		t.Errorf("the released body is %d bytes, want %d", len(b), len(f.Bytes))
	}
}

// TestHubSlowRefBody holds the info of a branch halfway, which the crash
// suite kills a ref's revalidation in the middle of. A commit's info, asked
// by its full sha, is not held.
func TestHubSlowRefBody(t *testing.T) {
	h, n := startHub(t)
	repo := h.Model(n.GPT2)
	sha := h.Ref(repo, "main")
	h.SetRefBodyMode(fixture.BodySlow)
	resp, body := hubDo(t, "GET", h.URL()+"/api/models/"+n.GPT2+"/revision/"+sha+"?blobs=true")
	if resp.StatusCode != 200 || !strings.Contains(string(body), sha) {
		t.Fatalf("a commit's info while refs are held: %d %s", resp.StatusCode, body)
	}
	done := make(chan []byte)
	go func() {
		r, err := http.Get(h.URL() + "/api/models/" + n.GPT2 + "/revision/main?expand%5B%5D=sha&expand%5B%5D=gated")
		if err != nil {
			done <- nil
			return
		}
		b, _ := io.ReadAll(r.Body)
		r.Body.Close()
		done <- b
	}()
	if got := <-h.Begun(); got != "/api/models/"+n.GPT2+"/revision/main" {
		t.Errorf("Begun %q", got)
	}
	h.Release()
	if b := <-done; !strings.Contains(string(b), `"sha":"`+sha+`"`) {
		t.Errorf("the released ref is %s", b)
	}
}

// TestHubCommitsAndDiscussions are what transformers asks before it loads a
// pickle-only model, looking for a safetensors conversion.
func TestHubCommitsAndDiscussions(t *testing.T) {
	h, n := startHub(t)
	repo := h.Model(n.GPT2)
	resp, body := hubDo(t, "GET", h.URL()+"/api/models/"+n.GPT2+"/commits/main")
	var commits []struct{ ID, Title string }
	json.Unmarshal(body, &commits)
	if resp.StatusCode != 200 || len(commits) != 2 || commits[0].ID != h.Ref(repo, "main") || commits[1].ID != repo.Commits()[0].SHA {
		t.Errorf("commits/main: %d %s", resp.StatusCode, body)
	}
	resp, body = hubDo(t, "GET", h.URL()+"/api/models/"+n.Pickle+"/discussions?p=0")
	if resp.StatusCode != 200 || !strings.Contains(string(body), `"discussions":[]`) {
		t.Errorf("discussions: %d %s", resp.StatusCode, body)
	}
}

// TestHubGGUFIsAGGUF reads the GGUF model's file the way llama.cpp's and
// Ollama's loaders start reading one (GGUF v3): the header, every key, every
// tensor's shape and offset, and the data aligned and in bounds. Ollama's
// create and show read no more than this; its run loads the tensors, which
// the ollama-gguf row does.
func TestHubGGUFIsAGGUF(t *testing.T) {
	h, n := fixture.NewHub(fixture.HubOptions{Families: []string{"demo"}}), fixture.HFFamily("demo")
	repo := h.Model(n.GGUF)
	if repo == nil {
		t.Fatalf("no model %s", n.GGUF)
	}
	f := repo.Commit(h.Ref(repo, "main")).File(fixture.HFGGUFFile)
	if f == nil || !f.LFS {
		t.Fatalf("%s: no LFS file %s", n.GGUF, fixture.HFGGUFFile)
	}
	b := f.Bytes
	r := bytes.NewReader(b)
	u32 := func() uint32 { var v uint32; binary.Read(r, binary.LittleEndian, &v); return v }
	u64 := func() uint64 { var v uint64; binary.Read(r, binary.LittleEndian, &v); return v }
	str := func() string { s := make([]byte, u64()); io.ReadFull(r, s); return string(s) }
	var value func(typ uint32) any
	value = func(typ uint32) any {
		switch typ {
		case 4, 5, 6: // uint32, int32, float32
			return u32()
		case 7: // bool
			c, _ := r.ReadByte()
			return c != 0
		case 8:
			return str()
		case 9:
			et, n := u32(), u64()
			out := make([]any, n)
			for i := range out {
				out[i] = value(et)
			}
			return out
		}
		t.Fatalf("value type %d", typ)
		return nil
	}
	if magic := u32(); magic != 0x46554747 || u32() != 3 {
		t.Fatalf("not a GGUF v3: %x", b[:8])
	}
	tensors, kvs := u64(), u64()
	kv := map[string]any{}
	for range kvs {
		k := str()
		kv[k] = value(u32())
	}
	if kv["general.architecture"] != "llama" || kv["tokenizer.ggml.model"] != "llama" {
		t.Errorf("architecture %v, tokenizer %v", kv["general.architecture"], kv["tokenizer.ggml.model"])
	}
	for _, k := range []string{"llama.context_length", "llama.embedding_length", "llama.block_count", "llama.feed_forward_length",
		"llama.attention.head_count", "llama.attention.head_count_kv", "llama.attention.layer_norm_rms_epsilon",
		"tokenizer.ggml.scores", "tokenizer.ggml.token_type", "tokenizer.ggml.eos_token_id"} {
		if kv[k] == nil {
			t.Errorf("no %s", k)
		}
	}
	toks, _ := kv["tokenizer.ggml.tokens"].([]any)
	if len(toks) < 259 || toks[3] != "<0x00>" || !slices.Contains(toks, any("▁ok")) {
		t.Errorf("%d tokens", len(toks))
	}
	type info struct {
		dims []uint64
		off  uint64
	}
	infos := map[string]info{}
	for range tensors {
		name := str()
		dims := make([]uint64, u32())
		for i := range dims {
			dims[i] = u64()
		}
		if typ := u32(); typ != 0 {
			t.Errorf("%s: type %d, want F32", name, typ)
		}
		infos[name] = info{dims, u64()}
	}
	data := (len(b) - r.Len() + 31) / 32 * 32
	for name, in := range infos {
		n := uint64(4)
		for _, d := range in.dims {
			n *= d
		}
		if in.off%32 != 0 || uint64(data)+in.off+n > uint64(len(b)) {
			t.Errorf("%s: %v at %d, %d bytes of data", name, in.dims, in.off, len(b)-data)
		}
	}
	for _, want := range []string{"token_embd.weight", "output_norm.weight", "output.weight", "blk.0.attn_q.weight", "blk.0.ffn_down.weight"} {
		if _, ok := infos[want]; !ok {
			t.Errorf("no tensor %s", want)
		}
	}
}
