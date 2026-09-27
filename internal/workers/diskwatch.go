package workers

import (
	"context"
	"fmt"

	"github.com/jonhicks/kissmirror/internal/store"
)

// Disk is what one look at the filesystem saw.
type Disk struct {
	Usage store.Usage
	// Low says that free bytes or free inodes are under min_free. It is what
	// the engine's low-disk pass-through follows (spec §10).
	Low bool
	// Over says that the proxy objects hold more than max_size.
	Over bool
	// CleanupReason is why cleanup must run now, or "" when it need not.
	CleanupReason string
}

// CheckDisk compares the filesystem and the store against the limits of spec
// §10, sets or clears the engine's low-disk flag, and says whether cleanup
// must run. It runs every minute.
//
// Inodes count as much as bytes: a cache of many small files runs out of
// them while the free space still looks healthy, and a commit then fails
// with ENOSPC on a filesystem that is not full. min_free can be a size
// rather than a percentage, which says nothing about inodes, so the inode
// threshold is the same fraction of the inode table that min_free asks of
// the bytes. A filesystem with no fixed inode count reports zero for both
// and is judged on bytes alone.
//
// The flag is set as soon as either figure is under the threshold and
// cleared only once both are a whole percent of the filesystem above it. The
// engine itself sets the flag on ENOSPC and never clears it; without that
// margin a disk sitting exactly on the threshold would raise two events per
// minute for ever.
func (w *Workers) CheckDisk(ctx context.Context) (Disk, error) {
	usage, err := w.deps.Store.DiskUsage(ctx)
	if err != nil {
		return Disk{}, fmt.Errorf("workers: disk watch: %w", err)
	}
	d := Disk{Usage: usage}
	w.m.diskFree.Set(float64(usage.FreeBytes))

	needBytes := w.freeBytesWanted(usage)
	marginBytes := usage.TotalBytes / 100
	lowBytes := usage.FreeBytes < needBytes
	clearBytes := usage.FreeBytes >= needBytes+marginBytes

	lowInodes, clearInodes := false, true
	if usage.TotalInodes > 0 && usage.TotalBytes > 0 {
		needInodes := scale(needBytes, usage.TotalBytes, usage.TotalInodes)
		marginInodes := usage.TotalInodes / 100
		lowInodes = usage.FreeInodes < needInodes
		clearInodes = usage.FreeInodes >= needInodes+marginInodes
	}

	d.Low = lowBytes || lowInodes
	switch {
	case d.Low:
		w.deps.Engine.SetLowDisk(true)
	case clearBytes && clearInodes:
		w.deps.Engine.SetLowDisk(false)
	}

	// The store figures come from the index, so a rebuild that is still
	// running hides rule 2 for a while. That is the same wait cleanup makes,
	// and the disk half of the check works meanwhile. max_size is held
	// against proxy bytes, as rule 2 holds it (Plan P ruling R4): hosted
	// bytes over the limit would otherwise ask for a cleanup every minute
	// that can free none of them.
	max := int64(w.deps.Config.Cleanup.MaxSize)
	if max > 0 && w.deps.Index.Ready() {
		total, err := w.deps.Index.ProxyTotalSize()
		if err != nil {
			return d, fmt.Errorf("workers: disk watch: %w", err)
		}
		d.Over = total > max
	}
	switch {
	case d.Over:
		d.CleanupReason = ReasonSize
	case d.Low:
		d.CleanupReason = ReasonDisk
	}
	return d, nil
}

// freeBytesWanted is min_free of the filesystem the store lives on.
func (w *Workers) freeBytesWanted(usage store.Usage) uint64 {
	return w.deps.Config.Cleanup.MinFree.Threshold(usage.TotalBytes)
}

// scale returns part/whole of total, in float64 so that a filesystem of many
// terabytes does not overflow the multiplication.
func scale(part, whole, total uint64) uint64 {
	if whole == 0 {
		return 0
	}
	return uint64(float64(part) / float64(whole) * float64(total))
}
