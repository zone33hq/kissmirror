//go:build crash

package crash

import (
	"bytes"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestKillDuringAReplaceNeverServesTheOldBytesUnderTheNewSidecar is the other
// half of §13.2 item 6. The first crash test kills during a *first* fill, where
// a partial object can only ever sit in tmp/ and the store is untouched. The
// dangerous window of spec §4.5 is a **replace**: a revalidation that got a 200
// writes the new sidecar and then renames the new object over the old one, and
// a crash between those two steps leaves the old bytes under a sidecar that
// describes the new ones. That is what the stamp — the object's modification
// time and size, checked against the sidecar on every lookup — exists for, and
// nothing in the suite exercised it.
//
// The test has two legs.
//
//  1. The real crash: the upstream file changes, the held copy is invalidated
//     through the admin API, the fill of the revalidation is held open by the
//     upstream after its first chunk, and the process is killed there. What is
//     on disk afterwards must be a whole pair, and the next GET must give the
//     new bytes.
//  2. The window itself. Between the sidecar rename and the object rename
//     there is no I/O to hold: it is a few microseconds of in-process work, and
//     timing a kill into it would be a race dressed up as a test. So the state
//     is built on disk while nothing is running — the sidecar of the new file
//     over the bytes of the old one, exactly what that crash leaves — and the
//     restarted instance must refuse to serve those bytes: it has no copy it
//     can describe, so it fetches the file again.
func TestKillDuringAReplaceNeverServesTheOldBytesUnderTheNewSidecar(t *testing.T) {
	u := startUpstream(t, 1<<20, 0)
	v1 := fillBytes('1', 512<<10)
	u.setMutable(v1)

	in := newInstance(t, u.url())
	in.start()

	body, cache, status := in.get("/raw/" + mutablePath)
	if status != http.StatusOK || cache != "miss" {
		t.Fatalf("the first GET of %s: status %d, %q", mutablePath, status, cache)
	}
	if !bytes.Equal(body, v1) {
		t.Fatalf("the first GET returned %d bytes, the upstream holds %d", len(body), len(v1))
	}
	in.waitCached("/raw/" + mutablePath)

	// Leg 1: killed in the middle of the replace.
	v2 := fillBytes('2', 768<<10) // a different length as well as different bytes
	u.setMutable(v2)
	in.invalidate("raw", mutablePath)

	begun := u.holdMutable()
	done := make(chan struct{})
	go func() {
		defer close(done)
		resp, err := http.Get(in.url("/raw/" + mutablePath))
		if err != nil {
			return // the crash cuts this connection: that is the point
		}
		defer resp.Body.Close()
		io.Copy(io.Discard, resp.Body)
	}()
	<-begun
	// The upstream holds its body once the headers are out; the fill creates
	// its temporary file a moment later, after it has published the answer.
	eventually(t, "the fill's temporary file", func() bool { return countFiles(t, filepath.Join(in.data, "tmp")) > 0 })
	in.kill()
	<-done
	u.releaseMutable()

	in.start()
	if n := countFiles(t, filepath.Join(in.data, "tmp")); n != 0 {
		t.Errorf("tmp/ still holds %d files after the restart", n)
	}
	assertStoreIsWhole(t, in)

	body, _, status = in.get("/raw/" + mutablePath)
	if status != http.StatusOK {
		t.Fatalf("GET %s after the crash: status %d", mutablePath, status)
	}
	if bytes.Equal(body, v1) {
		t.Fatalf("GET %s after a crash in the middle of a replace returned the OLD bytes", mutablePath)
	}
	if !bytes.Equal(body, v2) {
		t.Fatalf("GET %s after the crash returned %d bytes, the upstream holds %d", mutablePath, len(body), len(v2))
	}
	in.waitCached("/raw/" + mutablePath)

	// Leg 2: the window between the two renames, built on disk. The store now
	// holds v2; the upstream moves to v3 and the sidecar is rewritten to
	// describe v3 while the object still holds v2 — the state a kill between
	// §4.5 steps 2 and 3 leaves behind.
	in.stop()
	v3 := fillBytes('3', 640<<10)
	u.setMutable(v3)
	o := objectOf(t, in.data, mutablePath)
	before, _, ok := hashFile(t, o.path)
	if !ok {
		t.Fatalf("%s has no object to leave behind", mutablePath)
	}
	m := *o.meta
	m.Size = int64(len(v3))
	m.SHA256 = sha256Of(v3)
	m.FetchedAt = time.Now().UTC().Truncate(time.Second)
	sidecar, err := m.Encode()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(o.metaPath, sidecar, 0o600); err != nil {
		t.Fatal(err)
	}

	in.start()
	body, cache, status = in.get("/raw/" + mutablePath)
	if status != http.StatusOK {
		t.Fatalf("GET %s over a sidecar the object does not match: status %d", mutablePath, status)
	}
	if sha256Of(body) == before {
		t.Fatalf("GET %s served the OLD bytes under the NEW sidecar: the stamp check did not run "+
			"(the sidecar said %d bytes, the object held %d)", mutablePath, len(v3), len(v2))
	}
	if cache != "miss" {
		t.Errorf("GET %s answered %q: an object its sidecar does not describe is no copy at all, so it is refetched",
			mutablePath, cache)
	}
	if !bytes.Equal(body, v3) {
		t.Fatalf("GET %s returned %d bytes, the upstream holds %d", mutablePath, len(body), len(v3))
	}

	// And the refetch put a whole pair back: the repair is the ordinary miss
	// path, not something the operator has to run.
	in.waitCached("/raw/" + mutablePath)
	assertStoreIsWhole(t, in)
}

// assertStoreIsWhole checks every pair the store holds: the object is there and
// its sidecar describes it, in size and in hash. A sidecar without an object is
// legal (a kill between the two renames) and is only reported.
func assertStoreIsWhole(t *testing.T, in *instance) {
	t.Helper()
	for _, o := range walkStore(t, in.data) {
		sum, size, ok := hashFile(t, o.path)
		if !ok {
			t.Logf("%s: a sidecar without an object", o.meta.Key)
			continue
		}
		if size != o.meta.Size || sum != o.meta.SHA256 {
			t.Errorf("%s: the object is %d bytes hashing to %s, its sidecar says %d and %s",
				o.meta.Key, size, sum, o.meta.Size, o.meta.SHA256)
		}
	}
}

// objectOf is the pair of one key, read from the store's own files.
func objectOf(t *testing.T, data, key string) object {
	t.Helper()
	for _, o := range walkStore(t, data) {
		if o.meta.Key == key {
			return o
		}
	}
	t.Fatalf("the store holds no object for %q", key)
	return object{}
}

// fillBytes is a body of a known length whose bytes say which version it is,
// so that a failure message can name what was served.
func fillBytes(mark byte, n int) []byte {
	out := make([]byte, n)
	for i := range out {
		out[i] = mark ^ byte(i%251)
	}
	return out
}
