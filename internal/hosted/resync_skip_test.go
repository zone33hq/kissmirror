package hosted

import (
	"bytes"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/index"
	"github.com/jonhicks/kissmirror/internal/store"
)

// syncBuffer is a log sink the resync can write to while a test reads it.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.String()
}

// logged is the rig's service again, logging to a buffer.
func (g *rig) logged(ix Index) (*Service, *syncBuffer) {
	g.t.Helper()
	logs := &syncBuffer{}
	svc, err := New(Deps{Config: g.cfg, Store: g.st, Index: ix, Engine: g.eng, Audit: g.audit, Now: g.clock.now,
		Logger: slog.New(slog.NewTextHandler(logs, nil))})
	if err != nil {
		g.t.Fatal(err)
	}
	return svc, logs
}

// An unreadable sidecar whose index row stands is what the resync passes
// over, keeping the row as it is, and counts, once per pass (Plan R rulings
// R18, R35, Plan Q re-review R1): the identity checks read the row, which
// is there. Everything else is resynced, and the mark is cleared, so that
// one unreadable sidecar no longer keeps every upload and page refused.
func TestResyncPassesOverAnUnreadableSidecarWithItsRow(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads every file")
	}
	g := newRig(t)
	g.mustPublish("a", "a")
	g.mustPublish("c", "c")
	g.mustPublish("gone", "gone")
	if err := g.svc.Delete(ctx, ci, g.repo, "gone", store.TombstoneDelete); err != nil {
		t.Fatal(err)
	}
	// What the failed writes left: a row never written, a tombstone row
	// never written, and the row of a sidecar that cannot be read.
	if err := g.ix.Delete("tools", store.HostedUpstream, "a"); err != nil {
		t.Fatal(err)
	}
	if err := g.ix.DeleteTombstone("tools", "gone"); err != nil {
		t.Fatal(err)
	}
	sidecar := filepath.Join(g.st.Root(), "meta", "tools", store.HostedUpstream, "c.json")
	if err := os.Chmod(sidecar, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(sidecar, 0o600) })
	if err := g.ix.MarkHostedStale(); err != nil {
		t.Fatal(err)
	}
	svc, logs := g.logged(g.ix)
	if cleared, err := svc.Resync(ctx); !cleared || err != nil {
		t.Fatalf("resync: cleared %v, %v", cleared, err)
	}
	if g.ix.HostedStale() {
		t.Fatal("still stale")
	}
	for _, key := range []string{"a", "c"} {
		if _, ok, _ := g.ix.Get("tools", store.HostedUpstream, key); !ok {
			t.Errorf("the row of %s is gone", key)
		}
	}
	if _, ok, _ := g.ix.GetTombstone("tools", "gone"); !ok {
		t.Error("the tombstone row of gone is not there")
	}
	if n := strings.Count(logs.String(), "passed over"); n != 1 || !strings.Contains(logs.String(), "entries=1") ||
		!strings.Contains(logs.String(), "c.json") {
		t.Errorf("logged %d times:\n%s", n, logs.String())
	}
	os.Chmod(sidecar, 0o600)
	for _, key := range []string{"a", "c"} {
		if _, ok := g.held(key); !ok {
			t.Errorf("%s went", key)
		}
	}
}

// What the identity checks depend on and the resync cannot read keeps the
// hosted part stale (Plan R ruling R35, review 1 I2): a tombstone record, a
// sidecar the index has no row for, a directory under meta/<repo>/_hosted or
// records/<repo> whose contents are unknown, a pointer record. The resync
// still repairs everything else, does not clear the mark, and returns an
// error naming the path, which the worker logs once per pass; the uploads
// whose checks read the index stay refused. Once the entry is readable,
// the next resync clears the mark.
func TestResyncFailsClosedOnWhatIdentityDependsOn(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads every file")
	}
	for _, tc := range []struct {
		name string
		// lock makes the entry unreadable, and returns its path.
		lock func(g *rig) string
	}{
		{"tombstone record", func(g *rig) string {
			return filepath.Join(g.st.Root(), "records", "tools", store.RecordTombstones, "tomb.json")
		}},
		{"records directory", func(g *rig) string {
			return filepath.Join(g.st.Root(), "records", "tools", store.RecordTombstones, "dir")
		}},
		{"sidecar without a row", func(g *rig) string {
			if err := g.ix.Delete("tools", store.HostedUpstream, "c"); err != nil {
				g.t.Fatal(err)
			}
			return filepath.Join(g.st.Root(), "meta", "tools", store.HostedUpstream, "c.json")
		}},
		{"meta directory", func(g *rig) string {
			return filepath.Join(g.st.Root(), "meta", "tools", store.HostedUpstream, "dir")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := newRig(t)
			for _, key := range []string{"a", "c", "dir/b", "tomb", "dir/gone"} {
				g.mustPublish(key, key)
			}
			for _, key := range []string{"tomb", "dir/gone"} {
				if err := g.svc.Delete(ctx, ci, g.repo, key, store.TombstoneDelete); err != nil {
					t.Fatal(err)
				}
			}
			// A row a failed write left out, which the resync still writes.
			if err := g.ix.Delete("tools", store.HostedUpstream, "a"); err != nil {
				t.Fatal(err)
			}
			path := tc.lock(g)
			if err := os.Chmod(path, 0o000); err != nil {
				t.Fatal(err)
			}
			mode := os.FileMode(0o600)
			if strings.HasSuffix(tc.name, "directory") {
				mode = 0o700
			}
			t.Cleanup(func() { os.Chmod(path, mode) })
			if err := g.ix.MarkHostedStale(); err != nil {
				t.Fatal(err)
			}
			svc, logs := g.logged(g.ix)
			cleared, err := svc.Resync(ctx)
			if cleared || err == nil || !strings.Contains(err.Error(), path) {
				t.Fatalf("resync: cleared %v, %v", cleared, err)
			}
			// The error says what stays refused and for how long (Plan R
			// ruling R44, re-review 1 M1): not only the uploads, and not
			// until the next resync, but until an admin fixes the file.
			for _, want := range []string{"uploads", "pages and package documents", "listings", "yanks, holds and releases",
				"dist-tag adds", "answer 503 until an admin makes the file readable (its owner or permissions) or restores it"} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("the resync's error does not say %q: %v", want, err)
				}
			}
			if logs.String() != "" {
				t.Errorf("the resync logged itself:\n%s", logs.String())
			}
			if !g.ix.HostedStale() || svc.IndexReady() {
				t.Fatal("the mark went")
			}
			if _, ok, _ := g.ix.Get("tools", store.HostedUpstream, "a"); !ok {
				t.Error("the row of a was not written")
			}
			if err := os.Chmod(path, mode); err != nil {
				t.Fatal(err)
			}
			if cleared, err := svc.Resync(ctx); !cleared || err != nil {
				t.Fatalf("resync once readable: cleared %v, %v", cleared, err)
			}
			for _, key := range []string{"tomb", "dir/gone"} {
				if _, ok, _ := g.ix.GetTombstone("tools", key); !ok {
					t.Errorf("the tombstone row of %s is not there", key)
				}
			}
		})
	}
}

// An unreadable pointer record keeps the hosted part stale too (Plan R
// ruling R35): the dist-tag checks read the pointers' rows.
func TestResyncFailsClosedOnAnUnreadablePointerRecord(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads every file")
	}
	g := npmRig(t)
	g.mustPublishNPM("demo", "1.0.0")
	path := filepath.Join(g.st.Root(), "records", "tools", store.RecordDistTags, "demo", "latest.json")
	if err := os.Chmod(path, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(path, 0o600) })
	if err := g.ix.MarkHostedStale(); err != nil {
		t.Fatal(err)
	}
	if cleared, err := g.svc.Resync(ctx); cleared || err == nil || !strings.Contains(err.Error(), path) {
		t.Fatalf("resync: cleared %v, %v", cleared, err)
	}
	if !g.ix.HostedStale() {
		t.Fatal("the mark went")
	}
}

// A tombstone that the resync cannot read is never passed over (Plan R
// ruling R35, review 1 I2): were the mark cleared over it, the index would
// lack the tombstone row that the same-file check reads, and a respelling
// of the deleted file would be published. The mark stays, and the upload is
// refused while it does, as before the resync.
func TestAnUnreadableTombstoneKeepsARespelledDeletedFileOut(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads every file")
	}
	g := pypiRig(t)
	g.mustPublishPyPI("foo", "foo-1.0.tar.gz", "1.0")
	if err := g.svc.Delete(ctx, ci, g.repo, "files/foo/foo-1.0.tar.gz", store.TombstoneDelete); err != nil {
		t.Fatal(err)
	}
	// The PutTombstone of the delete failed (HostedIndexFailed marked the
	// hosted part stale), and the record is not readable at resync time.
	if err := g.ix.DeleteTombstone("tools", "files/foo/foo-1.0.tar.gz"); err != nil {
		t.Fatal(err)
	}
	if err := g.ix.MarkHostedStale(); err != nil {
		t.Fatal(err)
	}
	tomb := filepath.Join(g.st.Root(), "records", "tools", store.RecordTombstones, "files", "foo", "foo-1.0.tar.gz.json")
	if err := os.Chmod(tomb, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(tomb, 0o600) })
	if cleared, err := g.svc.Resync(ctx); cleared || err == nil {
		t.Fatalf("resync: cleared %v, %v", cleared, err)
	}
	u := g.pypiUpload("foo", "Foo-1.0.0.tar.gz", "1.0.0", "other bytes")
	u.SameFile = func(key string) bool {
		return strings.EqualFold(strings.Replace(key, "1.0.0", "1.0", 1), "files/foo/foo-1.0.tar.gz")
	}
	if _, err := g.svc.Publish(ctx, u); !errors.Is(err, ErrIndexNotReady) {
		t.Fatalf("publish of the respelled deleted file: %v", err)
	}
}

// failingRowsIndex fails every read of the hosted rows.
type failingRowsIndex struct{ *index.Index }

func (failingRowsIndex) HostedRows(string, string, int) ([]index.Row, error) {
	return nil, errors.New("index: disk I/O error")
}

// A resync that fails is logged once, by the worker that ran it (Plan R
// ruling R18, Plan Q re-review R2): it returns its error and logs nothing
// itself, and the mark stays.
func TestAFailedResyncIsLoggedOnce(t *testing.T) {
	g := newRig(t)
	g.mustPublish("a", "a")
	if err := g.ix.MarkHostedStale(); err != nil {
		t.Fatal(err)
	}
	svc, logs := g.logged(failingRowsIndex{g.ix})
	if cleared, err := svc.Resync(ctx); cleared || err == nil {
		t.Fatalf("resync: cleared %v, %v", cleared, err)
	}
	if logs.String() != "" {
		t.Errorf("the resync logged:\n%s", logs.String())
	}
	if !g.ix.HostedStale() {
		t.Error("the mark went")
	}
}

// The resync writes a pointer's row under its package's lock (Plan R ruling
// R18), the lock every write of the pointer holds: it never puts back a tag
// that a change in progress is removing.
func TestResyncWritesPointersUnderTheirPackageLock(t *testing.T) {
	g := npmRig(t)
	g.mustPublishNPM("@corp/lib", "1.0.0")
	if err := g.ix.MarkHostedStale(); err != nil {
		t.Fatal(err)
	}
	if err := g.ix.DeletePointer("tools", store.RecordDistTags, "@corp/lib", "latest"); err != nil {
		t.Fatal(err)
	}
	unlock := g.eng.PackageLock("tools", "@corp/lib")
	done := make(chan error, 1)
	go func() {
		_, err := g.svc.Resync(ctx)
		done <- err
	}()
	if !blocked(done) {
		unlock()
		t.Fatal("the resync did not wait for the package lock")
	}
	unlock()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if g.ix.HostedStale() {
		t.Fatal("still stale")
	}
	wantTags(t, g.tags("@corp/lib"), map[string]string{"latest": "1.0.0"})
}

// What the resync cannot read of a repo that is not a configured hosted
// repo keeps nothing stale (Plan R Task 7 review, minor, hosted spec §16):
// an unreadable meta/<repo> or records/<repo> of a proxy repo, or of a repo
// no longer configured, holds no hosted identity. It is passed over, and
// logged once per pass; the mark is cleared.
func TestResyncPassesOverWhatIsNotAHostedRepos(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads every file")
	}
	for _, repo := range []string{"mirror", "gone"} {
		t.Run(repo, func(t *testing.T) {
			g := newRig(t)
			g.cfg.Repos = append(g.cfg.Repos, &config.Repo{Name: "mirror", Type: config.TypeProxy, Format: config.FormatNPM})
			g.mustPublish("a", "a")
			if err := g.ix.Delete("tools", store.HostedUpstream, "a"); err != nil {
				t.Fatal(err)
			}
			var paths []string
			for _, dir := range []string{filepath.Join("meta", repo, store.HostedUpstream), filepath.Join("records", repo, store.RecordTombstones)} {
				path := filepath.Join(g.st.Root(), dir)
				if err := os.MkdirAll(filepath.Join(path, "x"), 0o700); err != nil {
					t.Fatal(err)
				}
				paths = append(paths, path)
			}
			// meta/<repo> itself, and a directory under records/<repo>.
			for _, path := range []string{filepath.Dir(paths[0]), paths[1]} {
				if err := os.Chmod(path, 0o000); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { os.Chmod(path, 0o700) })
			}
			if err := g.ix.MarkHostedStale(); err != nil {
				t.Fatal(err)
			}
			svc, logs := g.logged(g.ix)
			if cleared, err := svc.Resync(ctx); !cleared || err != nil {
				t.Fatalf("resync: cleared %v, %v", cleared, err)
			}
			if _, ok, _ := g.ix.Get("tools", store.HostedUpstream, "a"); !ok {
				t.Error("the row of a was not written")
			}
			if n := strings.Count(logs.String(), "not a configured hosted repo"); n != 1 {
				t.Errorf("logged %d times:\n%s", n, logs.String())
			}
		})
	}
}
