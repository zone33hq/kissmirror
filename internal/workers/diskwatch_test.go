package workers

import (
	"errors"
	"testing"

	"github.com/zone33hq/kissmirror/internal/cache"
	"github.com/zone33hq/kissmirror/internal/store"
)

// usage is a filesystem of 1000 units with the given free bytes and inodes.
func usage(freeBytes, freeInodes uint64) store.Usage {
	return store.Usage{FreeBytes: freeBytes, TotalBytes: 1000, FreeInodes: freeInodes, TotalInodes: 1000}
}

func TestCheckDiskFlipsTheFlagOnBytes(t *testing.T) {
	g := newRig(t) // min_free is 5% of 1000, so 50, and the margin is 10
	w := g.start()

	g.st.setUsage(usage(200, 900))
	if d, err := w.CheckDisk(ctx); err != nil || d.Low || d.CleanupReason != "" {
		t.Fatalf("a healthy disk: %+v, %v", d, err)
	}
	if lowDisk(g) {
		t.Fatal("the flag is set on a healthy disk")
	}

	g.st.setUsage(usage(40, 900))
	d, err := w.CheckDisk(ctx)
	if err != nil || !d.Low || d.CleanupReason != ReasonDisk {
		t.Fatalf("under min_free: %+v, %v", d, err)
	}
	if !lowDisk(g) {
		t.Fatal("the flag must be set under min_free")
	}

	// Back over min_free but inside the margin: the flag stays, or it would
	// flap and raise two events a minute.
	g.st.setUsage(usage(55, 900))
	if _, err := w.CheckDisk(ctx); err != nil {
		t.Fatal(err)
	}
	if !lowDisk(g) {
		t.Fatal("the flag must stay inside the one per cent margin")
	}

	g.st.setUsage(usage(61, 900))
	if _, err := w.CheckDisk(ctx); err != nil {
		t.Fatal(err)
	}
	if lowDisk(g) {
		t.Fatal("the flag must be cleared above min_free plus the margin")
	}
	if v := g.metric("kissmirror_disk_free_bytes"); v != "61" {
		t.Errorf("kissmirror_disk_free_bytes = %q", v)
	}
}

func TestCheckDiskFlipsTheFlagOnInodes(t *testing.T) {
	g := newRig(t)
	w := g.start()

	// Plenty of bytes, no inodes left: a cache of small files runs out of
	// them first, and a commit then fails on a filesystem that is not full.
	g.st.setUsage(usage(900, 40))
	d, err := w.CheckDisk(ctx)
	if err != nil || !d.Low || d.CleanupReason != ReasonDisk {
		t.Fatalf("under min_free in inodes: %+v, %v", d, err)
	}
	if !lowDisk(g) {
		t.Fatal("the flag must be set when the inodes are low")
	}

	g.st.setUsage(usage(900, 55))
	if _, err := w.CheckDisk(ctx); err != nil {
		t.Fatal(err)
	}
	if !lowDisk(g) {
		t.Fatal("the flag must stay inside the margin on inodes too")
	}

	g.st.setUsage(usage(900, 61))
	if _, err := w.CheckDisk(ctx); err != nil {
		t.Fatal(err)
	}
	if lowDisk(g) {
		t.Fatal("the flag must be cleared once the inodes are back")
	}
}

func TestCheckDiskIgnoresInodesWhereThereAreNone(t *testing.T) {
	g := newRig(t)
	w := g.start()
	// A filesystem with no fixed inode count reports zero for both fields.
	g.st.setUsage(store.Usage{FreeBytes: 900, TotalBytes: 1000})
	if d, err := w.CheckDisk(ctx); err != nil || d.Low {
		t.Fatalf("%+v, %v", d, err)
	}
	if lowDisk(g) {
		t.Fatal("zero inodes out of zero must not read as a full disk")
	}
}

func TestCheckDiskAsksForCleanupWhenTheStoreIsOverMaxSize(t *testing.T) {
	g := newRig(t)
	g.cfg.Cleanup.MaxSize = 150
	g.put("tools", "up", "a.txt", 100)
	g.put("tools", "up", "b.txt", 100)
	g.index(base)
	w := g.start()

	g.st.setUsage(usage(900, 900))
	d, err := w.CheckDisk(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !d.Over || d.CleanupReason != ReasonSize {
		t.Fatalf("200 bytes over a 150-byte limit: %+v", d)
	}
	if d.Low {
		t.Error("the disk is fine: only the size rule applies")
	}
}

func TestCheckDiskReportsAFilesystemItCannotRead(t *testing.T) {
	g := newRig(t)
	w := g.start()
	g.st.mu.Lock()
	g.st.err = errors.New("statfs said no")
	g.st.mu.Unlock()
	if _, err := w.CheckDisk(ctx); err == nil {
		t.Fatal("a filesystem that cannot be read must be reported")
	}
}

// lowDisk reads the engine's flag through the status it publishes.
func lowDisk(g *rig) bool {
	type statuser interface{ Status() cache.Status }
	return g.eng.Engine.(statuser).Status().LowDisk
}
