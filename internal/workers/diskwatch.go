package workers

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/zone33hq/kissmirror/internal/metrics"
	"github.com/zone33hq/kissmirror/internal/store"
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
	w.watchHostedRoom(usage, needBytes)
	return d, nil
}

// watchHostedRoom is the early warning of hosted spec §6.2 (Plan P ruling
// R22): when the free space comes within a tenth of the filesystem above
// min_free while the hosted repos hold more than the cache, cleanup can
// free too little for long, and uploads will get 507 once the disk is
// full. One event when that starts, listing the hosted repos by size, and
// one when it ends, never one per minute. It ends with a margin on both of
// its conditions (review M10), so that a disk hovering at the line or an
// upload and a cleanup trading places do not flap: free space back above a
// fifth of the filesystem over min_free, or the hosted repos down to half
// the cache. The event is an admin's: it names every hosted repo. The index
// answers the sizes; while it rebuilds, the state waits.
func (w *Workers) watchHostedRoom(usage store.Usage, need uint64) {
	if usage.TotalBytes == 0 || !w.deps.Index.Ready() {
		return
	}
	near := usage.FreeBytes < need+usage.TotalBytes/10
	roomy := usage.FreeBytes >= need+usage.TotalBytes/5
	warned := w.hostedWarned.Load()
	if !near && !warned {
		return
	}
	totals, err := w.deps.Index.HostedTotals()
	if err != nil {
		w.report("disk", err)
		return
	}
	proxy, err := w.deps.Index.ProxyTotalSize()
	if err != nil {
		w.report("disk", err)
		return
	}
	var hostedBytes int64
	for _, n := range totals {
		hostedBytes += n
	}
	heavy := hostedBytes > proxy
	light := hostedBytes <= proxy/2
	switch {
	case near && heavy && !warned:
		w.hostedWarned.Store(true)
		repos := make([]string, 0, len(totals))
		for repo := range totals {
			repos = append(repos, repo)
		}
		sort.Slice(repos, func(i, j int) bool {
			if totals[repos[i]] != totals[repos[j]] {
				return totals[repos[i]] > totals[repos[j]]
			}
			return repos[i] < repos[j]
		})
		listed := make([]string, len(repos))
		for i, repo := range repos {
			listed[i] = repo + " " + approxBytes(totals[repo])
		}
		w.log.Warn("the disk is close to min_free and hosted repos hold most of the store", "free", usage.FreeBytes,
			"hosted_bytes", hostedBytes, "proxy_bytes", proxy)
		w.deps.Events.Add(metrics.Event{Time: w.clock.Now(), Level: "warn", AdminOnly: true, Message: fmt.Sprintf(
			"the disk is within 10%% of min_free and hosted repos hold most of the store (%s): "+
				"their objects are originals that cleanup never evicts, so uploads will get 507 once the disk is full; "+
				"add room, or tighten their retention", strings.Join(listed, ", "))})
	case warned && (roomy || light):
		w.hostedWarned.Store(false)
		w.deps.Events.Add(metrics.Event{Time: w.clock.Now(), Level: "info", AdminOnly: true,
			Message: "the disk has room again above min_free for the hosted repos"})
	}
}

// approxBytes is a size for a person, in binary units with one decimal.
func approxBytes(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for m := n / unit; m >= unit && exp < 4; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMGTP"[exp])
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
