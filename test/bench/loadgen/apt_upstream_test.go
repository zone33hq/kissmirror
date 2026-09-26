package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// aptTinyUpstream serves the tiny profile's warm set and cold round 1, one
// copy each, through the counting upstream.
func aptTinyUpstream(t *testing.T) (*pkgTree, *pkgUpstream, *httptest.Server, string) {
	t.Helper()
	dir := t.TempDir()
	tree := filepath.Join(dir, "tree")
	prof := mustAPTProfile(t, aptTinyProfile(t, dir))
	if _, err := writePkgSet(tree, aptFormat{}, prof, "apt-tiny", 1, warmSet, 1, io.Discard); err != nil {
		t.Fatal(err)
	}
	tr, err := writePkgSet(tree, aptFormat{}, prof, "apt-tiny", 1, coldSet(1), 1, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	up := newPkgUpstream(aptFormat{}.handler(tree, tr))
	srv := httptest.NewServer(up)
	t.Cleanup(srv.Close)
	return tr, up, srv, tree
}

func aptAsk(t *testing.T, method, url string, header http.Header) answer {
	t.Helper()
	req, err := http.NewRequest(method, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range header {
		req.Header[k] = v
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return answer{status: resp.StatusCode, header: resp.Header, body: body}
}

// TestTheAPTUpstreamServesAnUpdate: as apt-get update and the mirror read
// the archive — for the warm suite and the cold round's — the InRelease is
// clearsigned, and every index its SHA256 table lists is served at its path
// and at its by-hash name with the listed size and sha256.
func TestTheAPTUpstreamServesAnUpdate(t *testing.T) {
	_, _, srv, _ := aptTinyUpstream(t)
	for _, suite := range []string{"bench1", "cold1-bench1"} {
		a := aptAsk(t, http.MethodGet, srv.URL+"/dists/"+suite+"/InRelease", nil)
		if a.status != http.StatusOK || !strings.HasPrefix(a.header.Get("Content-Type"), "text/plain") {
			t.Fatalf("%s: InRelease %d %s", suite, a.status, a.header.Get("Content-Type"))
		}
		text := aptSigned(t, a.body)
		if r := aptAsk(t, http.MethodGet, srv.URL+"/dists/"+suite+"/Release", nil); r.status != http.StatusOK || !bytes.Equal(r.body, text) {
			t.Errorf("%s: Release %d is not the InRelease's text", suite, r.status)
		}
		_, table, _ := strings.Cut(string(text), "\nSHA256:\n")
		listed := 0
		for _, line := range strings.Split(table, "\n") {
			f := strings.Fields(line)
			if !strings.HasPrefix(line, " ") || len(f) != 3 {
				continue
			}
			listed++
			dir := "/dists/" + suite + "/" + filepath.Dir(f[2])
			for _, p := range []string{"/dists/" + suite + "/" + f[2], dir + "/by-hash/SHA256/" + f[0]} {
				r := aptAsk(t, http.MethodGet, srv.URL+p, nil)
				sum := sha256.Sum256(r.body)
				if r.status != http.StatusOK || strconv.Itoa(len(r.body)) != f[1] || hex.EncodeToString(sum[:]) != f[0] {
					t.Errorf("GET %s: %d, %d bytes, not the %s bytes of %s the table lists", p, r.status, len(r.body), f[1], f[0])
				}
			}
		}
		if listed != 2 || !strings.Contains(table, "Acquire-By-Hash: yes") {
			t.Errorf("%s: the table lists %d indexes:\n%s", suite, listed, table)
		}
	}
	gz := aptAsk(t, http.MethodHead, srv.URL+"/dists/bench1/main/binary-amd64/Packages.gz", nil)
	if gz.status != http.StatusOK || len(gz.body) != 0 || gz.header.Get("Content-Type") != "application/gzip" || gz.header.Get("Content-Length") == "" {
		t.Errorf("HEAD Packages.gz: %d, %s, length %q", gz.status, gz.header.Get("Content-Type"), gz.header.Get("Content-Length"))
	}
}

// TestTheAPTUpstreamServesThePool: the sampled .debs, whatever their name
// holds ("g++"), by the Filename the index gives, with Range; what the
// archive does not hold answers 404 — a stanza listed and never sampled, a
// by-hash name of no index, Release.gpg, a listing — and a write 405.
// Every request is counted under its decoded path.
func TestTheAPTUpstreamServesThePool(t *testing.T) {
	tr, up, srv, tree := aptTinyUpstream(t)
	var deb pkgObject
	for _, p := range tr.packagesOf(warmSet) {
		for _, o := range p.Files {
			if strings.Contains(o.Path, "g++") {
				deb = o
			}
		}
	}
	if deb.Path != "pool/main/b/bench1-g++/bench1-g++_1.0-1_amd64.deb" || deb.Upstream != "/"+deb.Path {
		t.Fatalf("the g++ .deb is %+v", deb)
	}
	body := mustReadFile(t, filepath.Join(tree, deb.File))
	for _, p := range []string{deb.Path, strings.ReplaceAll(deb.Path, "+", "%2B")} {
		a := aptAsk(t, http.MethodGet, srv.URL+"/"+p, nil)
		if a.status != http.StatusOK || !bytes.Equal(a.body, body) || a.header.Get("Content-Type") != "application/vnd.debian.binary-package" {
			t.Errorf("GET %s: %d %s, %d bytes of %d", p, a.status, a.header.Get("Content-Type"), len(a.body), len(body))
		}
	}
	a := aptAsk(t, http.MethodGet, srv.URL+"/"+deb.Path, http.Header{"Range": {"bytes=10-19"}})
	if a.status != http.StatusPartialContent || !bytes.Equal(a.body, body[10:20]) {
		t.Errorf("Range: %d, %q", a.status, a.body)
	}
	for _, p := range []string{
		"/" + aptFilename("bench1-filler00001"),
		"/dists/bench1/main/binary-amd64/by-hash/SHA256/" + strings.Repeat("0", 64),
		"/dists/bench1/Release.gpg",
		"/dists/bench1/main/binary-amd64/Packages.xz",
		"/dists/bench2/InRelease",
		"/pool/main/b/",
	} {
		if a := aptAsk(t, http.MethodGet, srv.URL+p, nil); a.status != http.StatusNotFound {
			t.Errorf("GET %s: %d", p, a.status)
		}
	}
	if a := aptAsk(t, http.MethodPost, srv.URL+"/dists/bench1/InRelease", nil); a.status != http.StatusMethodNotAllowed {
		t.Errorf("POST: %d", a.status)
	}
	counts := up.snapshot()
	if counts["GET /"+deb.Path] != 3 || counts["GET /dists/bench1/Release.gpg"] != 1 || counts["POST /dists/bench1/InRelease"] != 1 {
		t.Errorf("counts = %v", counts)
	}
	a = aptAsk(t, http.MethodGet, srv.URL+countsPath, nil)
	var published map[string]int
	if err := json.Unmarshal(a.body, &published); err != nil || published["GET /"+deb.Path] != 3 {
		t.Errorf("/_seed/counts = %s, %v", a.body, err)
	}
}
