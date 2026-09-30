//go:build crash

package crash

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jonhicks/kissmirror/test/e2e/fixture"
)

// The crash legs of AI spec §6.4, against the fixture Hub of the e2e suite:
//
//  1. kill -9 during an LFS file's download from the CDN: no partial blob
//     is ever served, and after the restart the file is fetched again,
//     whole and verified;
//  2. kill -9 during a ref's revalidation, the branch having moved on the
//     Hub: the ref held is the old commit or the new one, never a torn
//     document, and the next request follows the branch to its new commit.

// hfRepo and hfFamily name the repo of the suite's instance and the
// fixture's repositories.
const (
	hfRepo   = "hf"
	hfFamily = "crash"
)

// newHFInstance is an instance with one hf repo in front of the fixture Hub.
// The ttl is long: a ref is revalidated only when the test invalidates it.
func newHFInstance(t *testing.T, hub *fixture.Hub) *instance {
	t.Helper()
	return newInstanceWith(t, fmt.Sprintf(`repos:
  %s:
    format: hf
    upstreams:
      - name: hub
        url: %q
        ttl: 8760h
`, hfRepo, hub.URL()))
}

// hfFile is the mirror's path of a file of the fixture's GPT-2 at a
// revision.
func hfFile(rev, file string) string {
	return "/" + hfRepo + "/" + fixture.HFFamily(hfFamily).GPT2 + "/resolve/" + rev + "/" + file
}

// getHF asks the mirror for a file, following the relative 307 of a branch
// to its commit, and says whether the answer was want, whole.
func getHF(t *testing.T, in *instance, path string, want []byte) (whole bool, status int) {
	t.Helper()
	resp, err := http.Get(in.url(path))
	if err != nil {
		t.Logf("GET %s: %v", path, err)
		return false, 0
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return false, resp.StatusCode
	}
	return resp.StatusCode == http.StatusOK && bytes.Equal(body, want), resp.StatusCode
}

// assertStoreWhole is the walk of TestKillDuringFillsServesNoPartialObject
// over the hf repo's objects: each object matches its sidecar, and one the
// crash left without its bytes is none that a request will be served. It
// returns the objects by key.
func assertStoreWhole(t *testing.T, data string) map[string]object {
	t.Helper()
	out := map[string]object{}
	for _, o := range walkStore(t, data) {
		out[o.meta.Key] = o
		sum, size, ok := hashFile(t, o.path)
		if !ok {
			t.Logf("%s: a sidecar without an object (a kill between the sidecar rename and the object rename)", o.meta.Key)
			continue
		}
		if size != o.meta.Size || sum != o.meta.SHA256 {
			t.Errorf("%s: the object is %d bytes hashing to %s, its sidecar says %d and %s",
				o.meta.Key, size, sum, o.meta.Size, o.meta.SHA256)
		}
	}
	return out
}

// TestHFKillDuringAnLFSDownloadServesNoPartialBlob is leg 1.
func TestHFKillDuringAnLFSDownloadServesNoPartialBlob(t *testing.T) {
	hub := fixture.StartHub(t, fixture.HubOptions{Families: []string{hfFamily}})
	repo := hub.Model(fixture.HFFamily(hfFamily).GPT2)
	commit := repo.Commit(hub.Ref(repo, "main"))
	config, weights := commit.File("config.json"), commit.File("model.safetensors")
	in := newHFInstance(t, hub)
	in.start()

	// A file whole in the store before the crash: the ref, the commit's info
	// and a regular file, so that the walk after it has something to
	// confirm as well as a fill to have discarded.
	if ok, status := getHF(t, in, hfFile("main", "config.json"), config.Bytes); !ok {
		t.Fatalf("GET config.json before the crash: status %d, not the file", status)
	}
	in.waitCached(hfFile(commit.SHA, "config.json"))

	// The CDN sends half of the weights and holds the rest: when Begun says
	// so, the mirror is in the middle of the download, with bytes in tmp/
	// and nothing committed.
	hub.SetBodyMode(fixture.BodySlow)
	done := make(chan struct{})
	go func() {
		defer close(done)
		resp, err := http.Get(in.url(hfFile(commit.SHA, "model.safetensors")))
		if err != nil {
			return // the crash cuts this connection: that is the point
		}
		defer resp.Body.Close()
		io.Copy(io.Discard, resp.Body)
	}()
	if got := <-hub.Begun(); got != repo.CDNPath(weights) {
		t.Fatalf("the CDN held %s, not the weights asked for", got)
	}
	eventually(t, "a temporary file while the weights are downloaded", func() bool {
		return countFiles(t, filepath.Join(in.data, "tmp")) > 0
	})

	in.kill()
	<-done
	hub.Release()
	in.start()

	if n := countFiles(t, filepath.Join(in.data, "tmp")); n != 0 {
		t.Errorf("tmp/ still holds %d files after the restart", n)
	}
	objects := assertStoreWhole(t, in.data)
	if o, ok := objects["blobs/sha256/"+weights.SHA256]; ok {
		if _, _, whole := hashFile(t, o.path); whole {
			t.Errorf("the weights whose download was killed are in the store")
		}
	}
	if _, ok := objects["blobs/gitsha1/"+config.BlobID]; !ok {
		t.Errorf("config.json, stored before the crash, is not in the store after it")
	}

	// A request after the restart fetches the whole weights again, once,
	// verified; the file stored before the crash is still a hit.
	before := hub.Counts(hfFamily)
	if ok, status := getHF(t, in, hfFile(commit.SHA, "model.safetensors"), weights.Bytes); !ok {
		t.Fatalf("GET the weights after the restart: status %d, not the whole file", status)
	}
	key := fixture.HubKey(fixture.HubCDN, http.MethodGet, repo.CDNPath(weights))
	if n := hub.Counts(hfFamily).Since(before)[key]; n != 1 {
		t.Errorf("the CDN was asked for the killed weights %d times after the restart, want 1", n)
	}
	in.waitCached(hfFile(commit.SHA, "model.safetensors"))
	o, ok := assertStoreWhole(t, in.data)["blobs/sha256/"+weights.SHA256]
	if sum, size, whole := hashFile(t, o.path); !ok || !whole || sum != weights.SHA256 || size != int64(len(weights.Bytes)) {
		t.Errorf("the refetched weights are not whole in the store (%v, %d bytes, %s)", whole, size, sum)
	}
	if body, cache, status := in.get(hfFile(commit.SHA, "config.json")); status != http.StatusOK || cache != "hit" || !bytes.Equal(body, config.Bytes) {
		t.Errorf("config.json after the restart: status %d, %q, %d bytes; want a hit of %d", status, cache, len(body), len(config.Bytes))
	}
}

// TestHFKillDuringARefRevalidation is leg 2. The Hub moves main back to the
// model's first commit; the mirror's ref is invalidated, and the Hub holds
// the ref's new answer halfway when the mirror asks for it. The ref is a
// document committed whole or not at all (§6.2), so after the kill the store
// holds the old ref, readable, and the next request, the Hub answering
// again, follows main to the first commit.
func TestHFKillDuringARefRevalidation(t *testing.T) {
	hub := fixture.StartHub(t, fixture.HubOptions{Families: []string{hfFamily}})
	repo := hub.Model(fixture.HFFamily(hfFamily).GPT2)
	first, second := repo.Commits()[0], repo.Commits()[1]
	if hub.Ref(repo, "main") != second.SHA {
		t.Fatalf("the fixture's main is not its second commit")
	}
	in := newHFInstance(t, hub)
	in.start()

	if ok, status := getHF(t, in, hfFile("main", "config.json"), second.File("config.json").Bytes); !ok {
		t.Fatalf("GET config.json of main: status %d, not the second commit's", status)
	}
	in.waitCached(hfFile(second.SHA, "config.json"))
	// A ref's key: its own first segment, the id lowercased (AI spec §6.1 as
	// the re-review of Plan U, R-M3, amends it).
	refKey := "refs/models/" + strings.ToLower(repo.ID) + "/-/main"
	old, ok := assertStoreWhole(t, in.data)[refKey]
	if !ok {
		t.Fatalf("no ref %s in the store after a request of main", refKey)
	}
	oldSum, _, _ := hashFile(t, old.path)

	if err := hub.SetBranch(hfFamily, "main", first.SHA); err != nil {
		t.Fatal(err)
	}
	in.invalidate(hfRepo, refKey)
	hub.SetRefBodyMode(fixture.BodySlow)
	done := make(chan struct{})
	go func() {
		defer close(done)
		resp, err := http.Get(in.url(hfFile("main", "config.json")))
		if err != nil {
			return // the crash cuts this connection
		}
		defer resp.Body.Close()
		io.Copy(io.Discard, resp.Body)
	}()
	if got := <-hub.Begun(); got != repo.APIPath()+"/revision/main" {
		t.Fatalf("the Hub held %s, not the ref of main", got)
	}

	in.kill()
	<-done
	hub.Release()
	in.start()

	if n := countFiles(t, filepath.Join(in.data, "tmp")); n != 0 {
		t.Errorf("tmp/ still holds %d files after the restart", n)
	}
	ref, ok := assertStoreWhole(t, in.data)[refKey]
	if !ok {
		t.Fatalf("the ref %s is gone after the crash", refKey)
	}
	if sum, _, whole := hashFile(t, ref.path); !whole || sum != oldSum {
		t.Errorf("the ref after the crash is not the one held before it (%v, %s, want %s)", whole, sum, oldSum)
	}

	// The next request revalidates (the invalidation outlived the crash, or
	// the ref's answer is asked again) and follows main to the first commit.
	if ok, status := getHF(t, in, hfFile("main", "config.json"), first.File("config.json").Bytes); !ok {
		t.Errorf("GET config.json of main after the restart: status %d, not the first commit's", status)
	}
	in.waitCached(hfFile(first.SHA, "config.json"))
	assertStoreWhole(t, in.data)
}
