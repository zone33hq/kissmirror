package main

import (
	"encoding/json"
	"io"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// tinyRegistry generates the tiny profile's warm set and serves it.
func tinyRegistry(t *testing.T) (*ociTree, *seedRegistry, string, string) {
	t.Helper()
	dir := t.TempDir()
	tree := filepath.Join(dir, "tree")
	tr, err := writeSet(tree, mustProfile(t, tinyProfile(t, dir)), 1, warmSet, 1, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	reg := newSeedRegistry(tree, tr)
	srv, addr, err := serveRegistry(reg, "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { srv.Close() })
	return tr, reg, "http://" + addr, tree
}

type answer struct {
	status int
	header http.Header
	body   []byte
}

func ask(t *testing.T, method, url string, header map[string]string) answer {
	t.Helper()
	req, err := http.NewRequest(method, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range header {
		req.Header.Set(k, v)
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
	return answer{resp.StatusCode, resp.Header, body}
}

// errorCode is the first code of a registry error document.
func errorCode(t *testing.T, body []byte) string {
	t.Helper()
	var doc struct {
		Errors []struct{ Code string } `json:"errors"`
	}
	if err := json.Unmarshal(body, &doc); err != nil || len(doc.Errors) == 0 {
		t.Fatalf("not a registry error document: %q (%v)", body, err)
	}
	return doc.Errors[0].Code
}

// TestTheRegistryServesManifests: the probe, a tag and a digest, by GET and
// HEAD, with the media type, the digest and the length a client reads; an
// unknown tag, an unknown repository and a method other than a pull.
func TestTheRegistryServesManifests(t *testing.T) {
	tr, _, base, tree := tinyRegistry(t)
	duo := tr.Images[1]

	probe := ask(t, http.MethodGet, base+"/v2/", nil)
	if probe.status != 200 || probe.header.Get("Docker-Distribution-API-Version") != "registry/2.0" || strings.TrimSpace(string(probe.body)) != "{}" {
		t.Errorf("/v2/ answered %d %q %v", probe.status, probe.body, probe.header)
	}

	for _, method := range []string{http.MethodGet, http.MethodHead} {
		a := ask(t, method, base+"/v2/"+duo.Repository+"/manifests/v1", nil)
		if a.status != 200 || a.header.Get("Content-Type") != mediaOCIIndex ||
			a.header.Get("Docker-Content-Digest") != duo.Digest || a.header.Get("Content-Length") != itoa(duo.Size) {
			t.Errorf("%s by tag: %d %v", method, a.status, a.header)
		}
		if method == http.MethodGet && string(a.body) != string(readBlob(t, tree, duo.Digest)) {
			t.Error("GET by tag did not send the index")
		}
		if method == http.MethodHead && len(a.body) != 0 {
			t.Error("HEAD sent a body")
		}
	}
	arm := duo.Platforms[1]
	a := ask(t, http.MethodGet, base+"/v2/"+duo.Repository+"/manifests/"+arm.Digest, nil)
	if a.status != 200 || a.header.Get("Content-Type") != mediaOCIManifest || digestOf(a.body) != arm.Digest {
		t.Errorf("GET by digest: %d %v", a.status, a.header)
	}
	solo := tr.Images[0]
	a = ask(t, http.MethodGet, base+"/v2/"+solo.Repository+"/manifests/v1", nil)
	if a.status != 200 || a.header.Get("Content-Type") != mediaOCIManifest || digestOf(a.body) != solo.Digest {
		t.Errorf("a single-platform tag: %d %v", a.status, a.header)
	}

	for _, path := range []string{
		"/v2/" + duo.Repository + "/manifests/v2",
		"/v2/nobody/here/manifests/v1",
		// The index exists, in another repository.
		"/v2/" + solo.Repository + "/manifests/" + duo.Digest,
	} {
		a := ask(t, http.MethodGet, base+path, nil)
		if a.status != 404 || errorCode(t, a.body) != "MANIFEST_UNKNOWN" {
			t.Errorf("%s: %d %q", path, a.status, a.body)
		}
	}
	a = ask(t, http.MethodPut, base+"/v2/"+duo.Repository+"/manifests/v1", nil)
	if a.status != 405 || a.header.Get("Allow") != "GET, HEAD" {
		t.Errorf("PUT: %d %v", a.status, a.header)
	}
}

// TestTheRegistryServesBlobs: a blob whole, by HEAD and by Range, with its
// digest; a blob of another repository is 404 BLOB_UNKNOWN (membership), and
// so is one nobody has.
func TestTheRegistryServesBlobs(t *testing.T) {
	tr, _, base, tree := tinyRegistry(t)
	solo, duo := tr.Images[0], tr.Images[1]
	layer := solo.Platforms[0].Layers[1]
	url := base + "/v2/" + solo.Repository + "/blobs/" + layer.Digest

	a := ask(t, http.MethodGet, url, nil)
	if a.status != 200 || a.header.Get("Docker-Content-Digest") != layer.Digest || string(a.body) != string(readBlob(t, tree, layer.Digest)) {
		t.Errorf("GET blob: %d %v, %d bytes", a.status, a.header, len(a.body))
	}
	a = ask(t, http.MethodHead, url, nil)
	if a.status != 200 || a.header.Get("Content-Length") != itoa(layer.Size) || len(a.body) != 0 {
		t.Errorf("HEAD blob: %d %v", a.status, a.header)
	}
	a = ask(t, http.MethodGet, url, map[string]string{"Range": "bytes=10-19"})
	if a.status != http.StatusPartialContent || string(a.body) != string(readBlob(t, tree, layer.Digest)[10:20]) {
		t.Errorf("Range: %d, %d bytes", a.status, len(a.body))
	}

	for _, path := range []string{
		"/v2/" + solo.Repository + "/blobs/" + duo.Platforms[0].Layers[0].Digest,
		"/v2/" + solo.Repository + "/blobs/sha256:" + strings.Repeat("0", 64),
		"/v2/nobody/blobs/" + layer.Digest,
	} {
		a := ask(t, http.MethodGet, base+path, nil)
		if a.status != 404 || errorCode(t, a.body) != "BLOB_UNKNOWN" {
			t.Errorf("%s: %d %q", path, a.status, a.body)
		}
	}
}

// TestTheRegistryCounts: every answered request is counted by method and
// path, 404s included and the counts endpoint excluded, and the bytes it
// sent are the bodies it answered.
func TestTheRegistryCounts(t *testing.T) {
	tr, reg, base, _ := tinyRegistry(t)
	duo := tr.Images[1]
	tag := "/v2/" + duo.Repository + "/manifests/v1"
	layer := duo.Platforms[0].Layers[0]
	blob := "/v2/" + duo.Repository + "/blobs/" + layer.Digest
	ask(t, http.MethodHead, base+tag, nil)
	ask(t, http.MethodHead, base+tag, nil)
	ask(t, http.MethodGet, base+tag, nil)
	ask(t, http.MethodGet, base+blob, nil)
	ask(t, http.MethodGet, base+"/v2/nobody/manifests/v1", nil)

	a := ask(t, http.MethodGet, base+countsPath, nil)
	var counts map[string]int
	if err := json.Unmarshal(a.body, &counts); err != nil {
		t.Fatalf("%s: %q: %v", countsPath, a.body, err)
	}
	want := map[string]int{
		"HEAD " + tag: 2, "GET " + tag: 1, "GET " + blob: 1, "GET /v2/nobody/manifests/v1": 1,
	}
	for k, v := range want {
		if counts[k] != v {
			t.Errorf("%s counted %d times, want %d", k, counts[k], v)
		}
	}
	if len(counts) != len(want) {
		t.Errorf("counts %v, want exactly %v", counts, want)
	}
	if got := reg.bytesSent(); got < duo.Size+layer.Size {
		t.Errorf("the registry says it sent %d bytes, and it sent at least %d", got, duo.Size+layer.Size)
	}
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }
