//go:build crash

// Package crash is the crash suite of spec §13.1 and the figures test of the
// same section.
//
//		make crash
//
//	  - `kill -9` during fills, restart, and no partial object is ever served:
//	    every object matches its sidecar's size and hash, and tmp/ is empty
//	    (§13.2 item 6).
//	  - delete index.sqlite, restart, the service is unaffected and the index
//	    comes back (§13.2 item 7).
//	  - the figures test: after a scripted run with known traffic, /_status,
//	    /_metrics and the stats table report the same hits, misses and bytes
//	    (§13.2 item 9) — in figures_test.go.
//
// It needs the real binary and nothing else: the upstream is the offline e2e
// fixture, so there is no Docker and no network. It is behind the `crash` tag
// because a suite that kills processes has no business running inside
// `go test ./...`.
package crash

import (
	"bytes"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/zone33hq/kissmirror/internal/index"
	"github.com/zone33hq/kissmirror/test/e2e/fixture"
)

// cached is what the suite fills before it does anything violent: the three
// files of the fixture's raw tree, whose sizes it knows.
func cachedPaths() []string {
	return []string{fixture.RawExamplePath, fixture.RawLargePath, "notes/README.txt"}
}

// TestKillDuringFillsServesNoPartialObject is §13.2 item 6.
func TestKillDuringFillsServesNoPartialObject(t *testing.T) {
	const holders = 4
	u := startUpstream(t, 16<<20, holders)
	in := newInstance(t, u.url())
	in.start()

	// Something whole in the store first, so that the walk after the crash has
	// objects to confirm as well as fills to have discarded.
	for _, p := range cachedPaths() {
		body, cache, status := in.get("/raw/" + p)
		if status != http.StatusOK {
			t.Fatalf("GET %s: status %d", p, status)
		}
		if cache != "miss" {
			t.Errorf("the first GET of %s said %q, want miss", p, cache)
		}
		if want := u.Blob(p); !bytes.Equal(body, want) {
			t.Errorf("GET %s returned %d bytes, the upstream holds %d", p, len(body), len(want))
		}
		in.waitCached("/raw/" + p)
	}

	// Four clients, four distinct keys, all held by the upstream after their
	// first chunk. When the last channel closes, every one of them is in the
	// middle of a fill, with bytes in tmp/ and nothing committed.
	var wg sync.WaitGroup
	for i := range holders {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			resp, err := http.Get(in.url("/raw/" + slowPath(i)))
			if err != nil {
				return // the crash cuts this connection: that is the point
			}
			defer resp.Body.Close()
			io.Copy(io.Discard, resp.Body)
		}(i)
	}
	for i := range holders {
		<-u.begun(slowPath(i))
	}
	// The upstream closes `begun` as soon as its first chunk is in the socket,
	// and the fill publishes the answer to the client before it asks the store
	// for a temporary file — so the file need not be there the instant the last
	// channel closes. replace_test.go waits for the same effect; waiting here
	// too is what keeps this sanity check from failing a run it would then have
	// killed mid-fill anyway.
	eventually(t, "a temporary file while four fills are in flight", func() bool {
		return countFiles(t, filepath.Join(in.data, "tmp")) > 0
	})

	in.kill()
	wg.Wait()
	u.goFast() // the restarted instance must be able to fill these keys properly

	in.start()

	// tmp/ is empty: the store clears what a crash left behind when it opens
	// (spec §4.5, §13.1).
	if n := countFiles(t, filepath.Join(in.data, "tmp")); n != 0 {
		t.Errorf("tmp/ still holds %d files after the restart", n)
	}

	// Every object matches its own sidecar, in size and in hash. A fill that
	// was cut wrote into tmp/ and never renamed, so it must not appear here at
	// all; one that appeared and was short would be a partial object served as
	// a whole one.
	objects := walkStore(t, in.data)
	if len(objects) < len(cachedPaths()) {
		t.Fatalf("the store holds %d objects, and %d were fetched whole before the crash", len(objects), len(cachedPaths()))
	}
	orphanedSidecar := map[string]bool{}
	for _, o := range objects {
		sum, size, ok := hashFile(t, o.path)
		if !ok {
			// A sidecar whose object is not there: legal after a kill between
			// steps 2 and 3 of §4.5. It is not a partial object — there are no
			// bytes at all — and what must happen is a refetch, asserted below.
			t.Logf("%s: a sidecar without an object (a kill between the sidecar rename and the object rename)", o.meta.Key)
			orphanedSidecar[o.meta.Key] = true
			continue
		}
		if size != o.meta.Size {
			t.Errorf("%s: the object is %d bytes, its sidecar says %d", o.meta.Key, size, o.meta.Size)
		}
		if sum != o.meta.SHA256 {
			t.Errorf("%s: the object hashes to %s, its sidecar says %s", o.meta.Key, sum, o.meta.SHA256)
		}
	}

	// And what is served is what the sidecar describes, byte for byte — or, for
	// a sidecar the crash left without an object, a fresh fetch of the whole
	// file from the upstream.
	for _, o := range objects {
		body, cache, status := in.get("/raw/" + o.meta.Key)
		if status != http.StatusOK {
			t.Errorf("GET %s after the restart: status %d", o.meta.Key, status)
			continue
		}
		if orphanedSidecar[o.meta.Key] {
			if cache != "miss" {
				t.Errorf("GET %s answered %q: a sidecar without an object describes no bytes, so it must be refetched",
					o.meta.Key, cache)
			}
			if want := u.Blob(o.meta.Key); want != nil && !bytes.Equal(body, want) {
				t.Errorf("GET %s returned %d bytes, the upstream holds %d", o.meta.Key, len(body), len(want))
			}
			continue
		}
		if int64(len(body)) != o.meta.Size {
			t.Errorf("GET %s returned %d bytes, the sidecar says %d", o.meta.Key, len(body), o.meta.Size)
		}
		if got := sha256Of(body); got != o.meta.SHA256 {
			t.Errorf("GET %s returned bytes hashing to %s, the sidecar says %s", o.meta.Key, got, o.meta.SHA256)
		}
	}

	// The keys whose fill was killed: whatever the restart does with them, a
	// client asks for one and gets the whole file, never the first chunk.
	for i := range holders {
		p := slowPath(i)
		body, _, status := in.get("/raw/" + p)
		if status != http.StatusOK {
			t.Fatalf("GET %s after the restart: status %d", p, status)
		}
		if want := u.body(p); !bytes.Equal(body, want) {
			t.Errorf("GET %s after the restart returned %d bytes, the upstream holds %d: a fill that was cut "+
				"was served as if it were whole", p, len(body), len(want))
		}
	}
}

// TestIndexDeletedComesBack is §13.2 item 7: the index is disposable.
func TestIndexDeletedComesBack(t *testing.T) {
	u := startUpstream(t, 1<<20, 0)
	in := newInstance(t, u.url())
	in.start()
	for _, p := range cachedPaths() {
		if _, _, status := in.get("/raw/" + p); status != http.StatusOK {
			t.Fatalf("GET %s: status %d", p, status)
		}
		in.waitCached("/raw/" + p)
	}
	objects := walkStore(t, in.data)
	if len(objects) != len(cachedPaths()) {
		t.Fatalf("the store holds %d objects, want %d", len(objects), len(cachedPaths()))
	}
	in.stop()

	// The index is deleted, not corrupted: the store is the truth and the
	// index is rebuilt from it (spec §9.3).
	for _, suffix := range []string{"", "-wal", "-shm"} {
		p := filepath.Join(in.data, index.FileName+suffix)
		if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
			t.Fatalf("removing %s: %v", p, err)
		}
	}

	in.start()
	// Service during the rebuild: /_health answered before this line (start
	// waits for it), and every cached path is served from the store, which
	// needs no index at all.
	for _, o := range objects {
		body, cache, status := in.get("/raw/" + o.meta.Key)
		if status != http.StatusOK {
			t.Errorf("GET %s while the index rebuilds: status %d", o.meta.Key, status)
			continue
		}
		if cache != "hit" {
			t.Errorf("GET %s while the index rebuilds: %q, want hit — the store answers without the index", o.meta.Key, cache)
		}
		if int64(len(body)) != o.meta.Size {
			t.Errorf("GET %s while the index rebuilds: %d bytes, want %d", o.meta.Key, len(body), o.meta.Size)
		}
	}

	// /_status's index_ready is what says the rebuild is over (plan D ruling
	// 3); asserting the index's contents before it would be a race.
	waitIndexReady(t, in)

	in.stop()
	ix, err := index.Open(filepath.Join(in.data, index.FileName))
	if err != nil {
		t.Fatalf("opening the rebuilt index: %v", err)
	}
	defer ix.Close()
	rows := 0
	if err := ix.Each(t.Context(), func(index.Row) error { rows++; return nil }); err != nil {
		t.Fatal(err)
	}
	if rows != len(objects) {
		t.Errorf("the rebuilt index holds %d rows and the store %d objects", rows, len(objects))
	}
}

// countFiles counts the regular files under a directory, which is how tmp/ is
// checked before and after a crash.
func countFiles(t *testing.T, dir string) int {
	t.Helper()
	n := 0
	err := filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() {
			n++
		}
		return nil
	})
	if err != nil && !os.IsNotExist(err) {
		t.Fatalf("walking %s: %v", dir, err)
	}
	return n
}
