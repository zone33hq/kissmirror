package hosted

import (
	"context"
	"errors"
	"fmt"

	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/index"
	"github.com/jonhicks/kissmirror/internal/metrics"
	"github.com/jonhicks/kissmirror/internal/store"
)

// resyncPage is how many rows or tombstones the resync reads from the index
// at a time.
const resyncPage = 1000

// Resync restores the hosted part of the index from the store after a
// hosted index write failed (index.MarkHostedStale), and clears the mark
// (hosted spec §15, Plan Q final review I2). The rebuild worker runs it
// every minute while the mark stands, a mark kept in the database included,
// so that a restart resyncs too. It reports whether it ran and cleared the
// mark; it does nothing while the index is not ready (the rebuild comes
// first) or not stale, or while another resync runs.
//
// It walks the hosted sidecars and writes the row of each object it finds,
// then reads every hosted row of the configured hosted repos and removes
// those whose sidecar is gone (cache.Engine.ReindexHosted, under the
// object's lock, which every other write of the row takes); a row keeps
// its last access and its hits, never reset to now as a rebuild does. It
// then reads records/: each tombstone found is written to the index, each
// tombstone row whose record is gone removed, under the key's package
// lock, which every write of a tombstone takes; each pointer found is
// written, and each pointer row whose record is gone removed. The rows of
// lost objects stay, for reconcile to judge.
//
// The mark is cleared only when every step worked and no other hosted
// write failed while it ran (ClearHostedStale): the walk may have passed
// that object. The pages' generations move once it is done, since rows of
// any project may have changed.
func (s *Service) Resync(ctx context.Context) (bool, error) {
	if !s.resyncing.TryLock() {
		return false, nil
	}
	defer s.resyncing.Unlock()
	if !s.d.Index.Ready() || !s.d.Index.HostedStale() {
		return false, nil
	}
	marks := s.d.Index.HostedStaleMarks()
	err := s.resync(ctx)
	// Whatever it managed to change is rendered again.
	s.gens.resyncs.Add(1)
	if err != nil {
		if ctx.Err() == nil {
			s.log.Error("the hosted part of the index could not be resynced; its checks stay refused until it is", "err", err)
		}
		return false, fmt.Errorf("hosted: resync: %w", err)
	}
	cleared, err := s.d.Index.ClearHostedStale(marks)
	if err != nil {
		return false, fmt.Errorf("hosted: resync: %w", err)
	}
	if cleared {
		s.log.Info("the hosted part of the index was resynced from the store")
		s.d.Events.Add(metrics.Event{Level: "info", Message: "the hosted part of the index was resynced from the store"})
	}
	return cleared, nil
}

func (s *Service) resync(ctx context.Context) error {
	err := s.d.Store.WalkHosted(ctx, func(m *store.Meta) error {
		return s.d.Engine.ReindexHosted(ctx, m.ID())
	})
	if err != nil {
		return err
	}
	var repos []*config.Repo
	for _, r := range s.d.Config.Repos {
		if r.Hosted() {
			repos = append(repos, r)
		}
	}
	for _, r := range repos {
		for after := ""; ; {
			rows, err := s.d.Index.HostedRows(r.Name, after, resyncPage)
			if err != nil {
				return err
			}
			for _, row := range rows {
				if err := ctx.Err(); err != nil {
					return err
				}
				if err := s.d.Engine.ReindexHosted(ctx, store.ID{Repo: row.Repo, Upstream: row.Upstream, Key: row.Key}); err != nil {
					return err
				}
			}
			if len(rows) < resyncPage {
				break
			}
			after = rows[len(rows)-1].Key
		}
	}
	err = s.d.Store.WalkRecords(ctx, func(key string, doc []byte) error {
		repo, kind, _, err := store.ParseRecordKey(key)
		if err != nil {
			return nil
		}
		r := s.d.Config.Repo(repo)
		if r == nil || !r.Hosted() {
			return nil
		}
		if kind == store.RecordTombstones {
			t, err := store.DecodeTombstone(doc)
			if err != nil || t.RecordKey() != key {
				return nil
			}
			return s.resyncTombstone(ctx, r, t.Key)
		}
		p, err := store.DecodePointer(doc)
		if err != nil || p.RecordKey() != key {
			return nil
		}
		return s.d.Index.PutPointer(index.PointerFromRecord(p))
	})
	if err != nil {
		return err
	}
	for _, r := range repos {
		for after := ""; ; {
			ts, err := s.d.Index.Tombstones(r.Name, after, resyncPage)
			if err != nil {
				return err
			}
			for _, t := range ts {
				if err := s.resyncTombstone(ctx, r, t.Key); err != nil {
					return err
				}
			}
			if len(ts) < resyncPage {
				break
			}
			after = ts[len(ts)-1].Key
		}
		for _, kind := range pointerKinds {
			ps, err := s.d.Index.Pointers(r.Name, kind, "")
			if err != nil {
				return err
			}
			for _, p := range ps {
				switch _, err := s.d.Store.GetRecord(ctx, store.PointerKey(p.Repo, p.Kind, p.Scope, p.Name)); {
				case errors.Is(err, store.ErrNotFound):
					if err := s.d.Index.DeletePointer(p.Repo, p.Kind, p.Scope, p.Name); err != nil {
						return err
					}
				case err != nil:
					return err
				}
			}
		}
	}
	return nil
}

// resyncTombstone writes the tombstone row of one key as records/ has it,
// under the key's package lock, which every write of its tombstone holds:
// the record's, or none when there is no record. A record that cannot be
// decoded, or names another key, leaves the row as it is, as a rebuild
// skips it.
func (s *Service) resyncTombstone(ctx context.Context, repo *config.Repo, key string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	defer s.d.Engine.PackageLock(repo.Name, PackageOf(repo, key))()
	doc, err := s.d.Store.GetRecord(ctx, store.TombstoneKey(repo.Name, key))
	switch {
	case errors.Is(err, store.ErrNotFound):
		return s.d.Index.DeleteTombstone(repo.Name, key)
	case err != nil:
		return err
	}
	t, err := store.DecodeTombstone(doc)
	if err != nil || t.Repo != repo.Name || t.Key != key {
		return nil
	}
	return s.d.Index.PutTombstone(index.TombstoneFromRecord(t))
}
