package main

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func testPuller(t *testing.T, mirror, prefix string, verify bool) *puller {
	t.Helper()
	p := newPuller(pullOptions{Mirror: mirror, Prefix: prefix, Timeout: 30 * time.Second, VerifyBlobs: verify})
	t.Cleanup(p.close)
	return p
}

// TestAPullAsARuntimeDoesIt: against the registry directly, a pull of an
// index asks the tag with the full Accept list, then the platform's manifest,
// then the config, then every layer, and each is reported once with its class
// and its length; a single-platform image skips the second manifest.
func TestAPullAsARuntimeDoesIt(t *testing.T) {
	tr, reg, _, _ := tinyRegistry(t)
	var accepts []string
	var mu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/manifests/") {
			mu.Lock()
			accepts = append(accepts, r.Header.Get("Accept"))
			mu.Unlock()
		}
		reg.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)

	duo := &tr.Images[1]
	var got []fetch
	p := testPuller(t, srv.URL, "", true)
	if err := p.pull(context.Background(), duo, "linux/arm64", func(f fetch) { got = append(got, f) }); err != nil {
		t.Fatal(err)
	}
	arm := duo.Platforms[1]
	if len(got) != 2+1+len(arm.Layers) {
		t.Fatalf("%d requests for an index, a manifest, a config and %d layers: %+v", len(got), len(arm.Layers), got)
	}
	if got[0].Class != classManifest || got[0].Digest != duo.Digest || got[1].Class != classManifest || got[1].Digest != arm.Digest {
		t.Errorf("the pull did not start with the tag and the platform's manifest: %+v", got[:2])
	}
	if got[2].Class != classBlob || got[2].Digest != arm.Config.Digest || got[2].N != arm.Config.Size {
		t.Errorf("the third request is not the config: %+v", got[2])
	}
	layers := map[string]bool{}
	for _, f := range got[3:] {
		if f.Class != classBlob || f.Err != nil || f.Elapsed <= 0 {
			t.Errorf("layer fetch %+v", f)
		}
		layers[f.Digest] = true
	}
	for _, l := range arm.Layers {
		if !layers[l.Digest] {
			t.Errorf("layer %s was never fetched", l.Digest)
		}
	}
	for _, a := range accepts {
		for _, want := range []string{mediaOCIIndex, mediaOCIManifest, "manifest.list.v2+json", "distribution.manifest.v2+json"} {
			if !strings.Contains(a, want) {
				t.Errorf("Accept %q does not hold %s", a, want)
			}
		}
	}

	got = nil
	if err := p.pull(context.Background(), &tr.Images[0], "linux/amd64", func(f fetch) { got = append(got, f) }); err != nil {
		t.Fatal(err)
	}
	if len(got) != 1+1+3 || got[1].Class != classBlob {
		t.Errorf("a single-platform image is one manifest, a config and three layers: %+v", got)
	}
	if err := p.pull(context.Background(), &tr.Images[0], "linux/arm64", nil); err == nil {
		t.Error("a platform the image does not have was pulled")
	}
}

// TestAPullThroughAPrefix: with a prefix the paths are /v2/<prefix>/<repo>,
// without one /v2/<repo>, which is the mirror's default repo.
func TestAPullThroughAPrefix(t *testing.T) {
	tr, reg, _, _ := tinyRegistry(t)
	var paths []string
	var mu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		paths = append(paths, r.URL.Path)
		mu.Unlock()
		r.URL.Path = strings.Replace(r.URL.Path, "/v2/bench-oci/", "/v2/", 1)
		reg.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	if err := testPuller(t, srv.URL+"/", "bench-oci", false).pull(context.Background(), &tr.Images[0], "linux/amd64", nil); err != nil {
		t.Fatal(err)
	}
	for _, p := range paths {
		if !strings.HasPrefix(p, "/v2/bench-oci/warm/solo-1/") {
			t.Errorf("%s is not under the prefix", p)
		}
	}
	if got := ociURL("http://m:8080/", "", "warm/solo-1", "blobs", "sha256:ab"); got != "http://m:8080/v2/warm/solo-1/blobs/sha256:ab" {
		t.Errorf("no prefix: %s", got)
	}
}

// TestLayersThreeAtATime: a counting handler that holds every layer a moment
// sees three layers in flight and never four.
func TestLayersThreeAtATime(t *testing.T) {
	dir := t.TempDir()
	prof := filepath.Join(dir, "wide.json")
	body := `{"v": 1, "images": [{"name": "wide", "source": "test", "platforms": [
	  {"platform": "linux/amd64", "config": 800, "layers": [100, 200, 300, 400, 500, 600, 700]}]}]}`
	if err := os.WriteFile(prof, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	tree := filepath.Join(dir, "tree")
	tr, err := writeSet(tree, mustProfile(t, prof), 1, warmSet, 1, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	reg := newSeedRegistry(tree, tr)
	config := tr.Images[0].Platforms[0].Config.Digest
	var mu sync.Mutex
	inFlight, most := 0, 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		layer := strings.Contains(r.URL.Path, "/blobs/") && !strings.HasSuffix(r.URL.Path, config)
		if layer {
			mu.Lock()
			inFlight++
			most = max(most, inFlight)
			mu.Unlock()
			time.Sleep(50 * time.Millisecond)
		}
		reg.ServeHTTP(w, r)
		if layer {
			mu.Lock()
			inFlight--
			mu.Unlock()
		}
	}))
	t.Cleanup(srv.Close)
	if err := testPuller(t, srv.URL, "", true).pull(context.Background(), &tr.Images[0], "linux/amd64", nil); err != nil {
		t.Fatal(err)
	}
	if most != maxLayerDownloads {
		t.Errorf("at most %d layers were in flight, want %d", most, maxLayerDownloads)
	}
}

// TestAPullChecksWhatItIsServed: a body of the right length and the wrong
// bytes fails a verified pull and passes an unverified one (the warm run
// checks lengths only); a short body and a manifest of the wrong bytes fail
// either way, and a failed layer is one failure.
func TestAPullChecksWhatItIsServed(t *testing.T) {
	tr, reg, _, _ := tinyRegistry(t)
	solo := &tr.Images[0]
	victim := solo.Platforms[0].Layers[1].Digest
	var mode atomic.Value
	mode.Store("flip")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		m := mode.Load().(string)
		switch {
		case m == "flip" && strings.HasSuffix(r.URL.Path, victim):
			w.Write(make([]byte, solo.Platforms[0].Layers[1].Size))
		case m == "short" && strings.HasSuffix(r.URL.Path, victim):
			w.Write([]byte("short"))
		case m == "manifest" && strings.Contains(r.URL.Path, "/manifests/"):
			w.Write(make([]byte, solo.Size))
		default:
			reg.ServeHTTP(w, r)
		}
	}))
	t.Cleanup(srv.Close)

	var errs int
	count := func(f fetch) {
		if f.Err != nil {
			errs++
		}
	}
	if err := testPuller(t, srv.URL, "", true).pull(context.Background(), solo, "linux/amd64", count); err == nil || !strings.Contains(err.Error(), "digest") {
		t.Errorf("a verified pull of wrong bytes: %v", err)
	}
	if errs != 1 {
		t.Errorf("%d fetches failed, want the one bad layer", errs)
	}
	if err := testPuller(t, srv.URL, "", false).pull(context.Background(), solo, "linux/amd64", nil); err != nil {
		t.Errorf("an unverified pull checks lengths only: %v", err)
	}
	mode.Store("short")
	if err := testPuller(t, srv.URL, "", false).pull(context.Background(), solo, "linux/amd64", nil); err == nil || !strings.Contains(err.Error(), "bytes, want") {
		t.Errorf("a short layer: %v", err)
	}
	mode.Store("manifest")
	if err := testPuller(t, srv.URL, "", false).pull(context.Background(), solo, "linux/amd64", nil); err == nil || !strings.Contains(err.Error(), "digest") {
		t.Errorf("a manifest of the wrong bytes: %v", err)
	}
}

// TestARoutingMistakeIsNamed: a tag answered 404 or 502 is what an unseeded
// cache answers and also what a wrong --prefix or a repo URL in --mirror
// gets; the error names both. A --mirror with a path is refused up front.
func TestARoutingMistakeIsNamed(t *testing.T) {
	tr, _, _, _ := tinyRegistry(t)
	for _, status := range []int{http.StatusNotFound, http.StatusBadGateway} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, "no", status)
		}))
		err := testPuller(t, srv.URL, "nope", false).pull(context.Background(), &tr.Images[0], "linux/amd64", nil)
		if !errors.Is(err, errRouting) || !strings.Contains(err.Error(), "seed the cache first") || !strings.Contains(err.Error(), "--prefix") {
			t.Errorf("status %d: %v", status, err)
		}
		// Seed and cold expect the mirror to fetch the image: their first
		// reading is the upstream, not an unseeded cache.
		p := newPuller(pullOptions{Mirror: srv.URL, Timeout: 30 * time.Second, MissHint: hintUpstream})
		err = p.pull(context.Background(), &tr.Images[0], "linux/amd64", nil)
		p.close()
		srv.Close()
		if !errors.Is(err, errRouting) || strings.Contains(err.Error(), "seed the cache first") || !strings.Contains(err.Error(), "seed registry") {
			t.Errorf("status %d with the upstream hint: %v", status, err)
		}
	}
	for _, ok := range []string{"http://host:8080", "http://host:8080/", "https://10.0.0.1:8443"} {
		if err := checkOCIMirror(ok); err != nil {
			t.Errorf("%s: %v", ok, err)
		}
	}
	for _, bad := range []string{"http://host:8080/bench/", "http://host:8080/v2/", "host:8080", ""} {
		if err := checkOCIMirror(bad); err == nil {
			t.Errorf("%q was accepted as a mirror's base URL", bad)
		}
	}
}
