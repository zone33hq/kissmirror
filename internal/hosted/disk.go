package hosted

import (
	"context"
	"fmt"
	"time"
)

// cleanupWait is the longest CanStore waits for the cleanup another upload
// runs (review I5): an upload waiting longer would have its client wait for
// an answer it can have now, 507, and retry.
var cleanupWait = 5 * time.Second

// CanStore says whether size more bytes fit on the disk above min_free
// (Plan P ruling R22, hosted spec §6.2): nil, ErrNoSpace, or ctx.Err() when
// the caller goes away while it waits for a cleanup. When they do
// not, it runs a cleanup pass for a full disk (Deps.Cleanup), which evicts
// proxy objects only, at most once per minute whoever asks, and looks again.
// It never waits long for a cleanup (review I5): one another upload runs is
// waited for cleanupWait at most, and Deps.Cleanup does not wait for a pass
// already running (workers.TryCleanup); either way the answer is then
// ErrNoSpace. A disk whose usage cannot be read refuses nothing: the write
// itself then meets ENOSPC, which is a 507 too.
func (s *Service) CanStore(ctx context.Context, size int64) error {
	if size < 0 {
		size = 0
	}
	fits, err := s.fits(ctx, size)
	if err != nil || fits {
		return nil
	}
	// A client that has gone is no disk without space (re-review N5): its
	// upload ends with ctx.Err(), neither audited "no space" nor marking
	// the repo full.
	if err := ctx.Err(); err != nil {
		return err
	}
	wait := time.NewTimer(cleanupWait)
	defer wait.Stop()
	select {
	case s.cleaning <- struct{}{}:
		defer func() { <-s.cleaning }()
	case <-wait.C:
		return ErrNoSpace
	case <-ctx.Done():
		return ctx.Err()
	}
	// A caller that waited for another's cleanup looks again first: that
	// cleanup may have made the room.
	if fits, err := s.fits(ctx, size); err != nil || fits {
		return nil
	}
	if s.d.Cleanup == nil || s.now().Sub(s.lastClean) < cleanupEvery {
		return ErrNoSpace
	}
	prev := s.lastClean
	s.lastClean = s.now()
	if err := s.d.Cleanup(ctx); err != nil {
		// A cleanup refused because a pass runs (workers.ErrCleanupBusy),
		// or one that failed, freed nothing: it does not take the
		// once-a-minute slot, and the next upload short of room asks again
		// (re-review N6).
		s.lastClean = prev
		s.log.Warn("the cleanup an upload asked for failed", "err", err)
	}
	if fits, err := s.fits(ctx, size); err != nil || fits {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return ErrNoSpace
}

// fits reads the disk usage and says whether size bytes fit above min_free.
func (s *Service) fits(ctx context.Context, size int64) (bool, error) {
	u, err := s.d.Store.DiskUsage(ctx)
	if err != nil {
		s.log.Warn("disk usage not read for an upload", "err", err)
		return false, fmt.Errorf("hosted: %w", err)
	}
	need := s.d.Config.Cleanup.MinFree.Threshold(u.TotalBytes)
	return u.FreeBytes >= need && u.FreeBytes-need >= uint64(size), nil
}
