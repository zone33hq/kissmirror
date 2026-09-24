package cache

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"testing"
	"time"

	"github.com/jonhicks/kissmirror/internal/index"
	"github.com/jonhicks/kissmirror/internal/store"
)

// TestDeleteRowIfGone is reconcile's delete. The row of an object that is
// really gone goes; the row of one that is there stays, and so does the row
// of one whose stamp a backup broke — that file is on disk, takes room, and
// `index restamp` repairs it.
func TestDeleteRowIfGone(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	ctx := context.Background()

	live := store.ID{Repo: "tools", Upstream: "up", Key: "live.bin"}
	gone := store.ID{Repo: "tools", Upstream: "up", Key: "gone.bin"}
	restamped := store.ID{Repo: "tools", Upstream: "up", Key: "restamped.bin"}
	for _, id := range []store.ID{live, gone, restamped} {
		commitObject(t, g, id, "bytes")
	}
	if err := g.st.Delete(ctx, gone); err != nil {
		t.Fatal(err)
	}
	// What a restore that rounds modification times leaves behind.
	m, err := g.st.Stat(ctx, restamped)
	if err != nil {
		t.Fatal(err)
	}
	rounded := m.FetchedAt.Truncate(time.Second).Add(-time.Second)
	if err := os.Chtimes(g.st.ObjectPath(restamped), rounded, rounded); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		id   store.ID
		want bool
	}{{live, false}, {gone, true}, {restamped, false}} {
		removed, err := g.eng.DeleteRowIfGone(ctx, tc.id)
		if err != nil {
			t.Fatalf("%s: %v", tc.id, err)
		}
		if removed != tc.want {
			t.Errorf("DeleteRowIfGone(%s) = %v, want %v", tc.id, removed, tc.want)
		}
		if _, ok, err := g.ix.Get(tc.id.Repo, tc.id.Upstream, tc.id.Key); err != nil || ok == tc.want {
			t.Errorf("%s: row present %v, want %v", tc.id, ok, !tc.want)
		}
	}
}

// commitObject stores one object with its row, the way a fill does.
func commitObject(t *testing.T, g *rig, id store.ID, body string) {
	t.Helper()
	tmp, err := g.st.TempFile()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tmp.WriteString(body); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(body))
	m := &store.Meta{
		Kind: store.KindRaw, Size: int64(len(body)), ContentType: "application/octet-stream",
		SHA256: hex.EncodeToString(sum[:]),
		URL:    "https://up.invalid/" + id.Key, FetchedAt: g.clock.now(), CheckedAt: g.clock.now(),
	}
	if err := g.st.Commit(context.Background(), id, tmp, m); err != nil {
		t.Fatal(err)
	}
	if err := g.ix.Upsert(index.RowFromMeta(m, g.clock.now())); err != nil {
		t.Fatal(err)
	}
}
