package hosted

import (
	"context"
	"errors"
	"fmt"

	"github.com/zone33hq/kissmirror/internal/config"
	"github.com/zone33hq/kissmirror/internal/index"
	"github.com/zone33hq/kissmirror/internal/metrics"
	"github.com/zone33hq/kissmirror/internal/store"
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
// written, and each pointer row whose record is gone removed, under its
// package's lock, which every write of a pointer takes (Plan R ruling
// R18). The rows of lost objects stay, for reconcile to judge.
//
// A sidecar it cannot read (a file it may not open or decode, or whose
// object it cannot look at) whose index row stands it passes over, keeping
// the row as it is, and counts (Plan R rulings R18, R35, Plan Q re-review
// R1): the identity checks read that row, and one unreadable sidecar no
// longer keeps the hosted part stale, every upload and page refused, until
// an operator fixes it. It says how many once per pass; reconcile reports
// each. What the identity checks depend on and it cannot read keeps the
// mark (Plan R ruling R35, fail closed): a tombstone or a pointer record, a
// sidecar the index has no row for, a directory under meta/<repo>/_hosted
// or records/ whose contents are unknown. The pass still repairs everything
// else, then returns an error that names the first path, which the worker
// logs, once per pass (what it cannot read of a repo that is not a
// configured hosted repo holds no hosted identity, and is passed over and
// logged once per pass: Plan R Task 7 review, minor); everything that reads the hosted part of the index
// (uploads, pages and package documents, listings, yanks, holds and
// releases, dist-tag adds) answers 503 until an admin makes the file
// readable or restores it (Plan R ruling R44). The mark is cleared when every step worked for
// every entry it could judge and no other hosted write failed while it ran
// (ClearHostedStale): the walk may have passed that object. A pass that
// fails returns its error, which the worker logs, once. The pages'
// generations move once it is done, since rows of any project may have
// changed.
func (s *Service) Resync(ctx context.Context) (bool, error) {
	if !s.resyncing.TryLock() {
		return false, nil
	}
	defer s.resyncing.Unlock()
	if !s.d.Index.Ready() || !s.d.Index.HostedStale() {
		return false, nil
	}
	marks := s.d.Index.HostedStaleMarks()
	skips := resyncSkips{counted: map[string]bool{}, hosted: func(repo string) bool {
		r := s.d.Config.Repo(repo)
		return r != nil && r.Hosted()
	}}
	err := s.resync(ctx, &skips)
	// Whatever it managed to change is rendered again.
	s.gens.resyncs.Add(1)
	if err != nil {
		return false, fmt.Errorf("hosted: resync: %w", err)
	}
	if skips.held > 0 {
		// One line per pass, the worker's (Plan R ruling R18 c).
		return false, fmt.Errorf("hosted: resync: %d entries that the identity checks depend on could not be read (a tombstone or "+
			"pointer record, a sidecar the index has no row for, or a directory whose contents are unknown), so the hosted part "+
			"of the index stays stale: in every hosted repo the uploads, the pages and package documents, the listings, the "+
			"yanks, holds and releases, and the dist-tag adds answer 503 until an admin makes the file readable (its owner or "+
			"permissions) or restores it (%d unreadable sidecars with their rows passed over besides): the first, %s: %v",
			skips.held, skips.n, skips.heldPath, skips.heldErr)
	}
	if skips.n > 0 {
		s.log.Warn("the hosted resync passed over what it could not read, leaving the index as it was for those; reconcile reports them",
			"entries", skips.n, "first", skips.first)
	}
	if skips.foreign > 0 {
		s.log.Warn("the hosted resync passed over what it could not read of repos that are not a configured hosted repo, which hold no hosted identity",
			"entries", skips.foreign, "first", skips.foreignPath)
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

// resyncSkips counts what a resync passed over (n, with the first one's
// error) and what it could not read and keeps the mark for (held, with the
// first one's path and error: Plan R ruling R35). counted are the keys of
// the sidecars already counted, which the pass over the rows does not count
// again; it holds at most store.MaxUnexamined keys. hosted says whether a
// repo is a configured hosted repo: only what the walks could not read of
// one keeps the mark, and the rest is passed over (foreign, with the first
// one's path: Plan R Task 7 review, minor), since the identity checks read
// nothing of another repo.
type resyncSkips struct {
	n           int
	first       error
	counted     map[string]bool
	held        int
	heldPath    string
	heldErr     error
	hosted      func(repo string) bool
	foreign     int
	foreignPath string
}

// other passes over an entry the walk named whose repo is known and is not a
// configured hosted repo, and counts it: true when it did.
func (k *resyncSkips) other(e store.Unexamined) bool {
	if e.Repo == "" || k.hosted == nil || k.hosted(e.Repo) {
		return false
	}
	if k.foreign == 0 {
		k.foreignPath = e.Path
	}
	k.foreign++
	return true
}

// skip counts an unreadable sidecar whose row stands.
func (k *resyncSkips) skip(key string, err error) {
	if k.counted[key] {
		return
	}
	if len(k.counted) < store.MaxUnexamined {
		k.counted[key] = true
	}
	if k.n++; k.first == nil {
		k.first = err
	}
}

// hold counts n entries that keep the mark, the first at path.
func (k *resyncSkips) hold(n int, path string, err error) {
	if k.held == 0 {
		k.heldPath, k.heldErr = path, err
	}
	k.held += n
}

// passRow judges what ReindexHosted could not examine for a key the index
// has a row for (the pass over the rows): the row stays as it is, which the
// identity checks read, so it is passed over and counted. Any other error
// is returned as it is.
func (k *resyncSkips) passRow(key string, err error) error {
	if errors.Is(err, store.ErrUnexamined) {
		k.skip(key, err)
		return nil
	}
	return err
}

// holdRecord judges what could not be read of records/: a tombstone or a
// pointer, which the identity checks read from the index, keeps the mark,
// and so does a directory whose records are unknown, unless it is of a repo
// that is not a configured hosted repo, which is passed over. Any other
// error is returned as it is.
func (k *resyncSkips) holdRecord(err error) error {
	var ue *store.UnexaminedError
	switch {
	case errors.As(err, &ue):
		for _, e := range ue.Entries {
			if !k.other(e) {
				k.hold(1, e.Path, e.Err)
			}
		}
		if rest := ue.Count - len(ue.Entries); rest > 0 {
			k.hold(rest, "(more entries of records/)", ue.First)
		}
		return nil
	case errors.Is(err, store.ErrUnexamined):
		k.hold(1, "records/", err)
		return nil
	}
	return err
}

// passHosted judges what the walk of meta/<repo>/_hosted could not examine
// (Plan R ruling R35): a sidecar whose row the index has is passed over and
// counted; a sidecar without one, a directory whose contents are unknown,
// or an entry past those the walk named keeps the mark, unless it is of a
// repo that is not a configured hosted repo, which is passed over. Any
// other error is returned as it is.
func (s *Service) passHosted(k *resyncSkips, err error) error {
	var ue *store.UnexaminedError
	if !errors.As(err, &ue) {
		return err
	}
	for _, e := range ue.Entries {
		if k.other(e) {
			continue
		}
		if !e.Dir && e.Key != "" {
			_, ok, gerr := s.d.Index.Get(e.Repo, store.HostedUpstream, e.Key)
			if gerr != nil {
				return gerr
			}
			if ok {
				k.skip(e.Key, e.Err)
				continue
			}
		}
		k.hold(1, e.Path, e.Err)
	}
	if rest := ue.Count - len(ue.Entries); rest > 0 {
		k.hold(rest, "(more entries of meta/)", ue.First)
	}
	return nil
}

func (s *Service) resync(ctx context.Context, skips *resyncSkips) error {
	err := s.d.Store.WalkHosted(ctx, func(m *store.Meta) error {
		err := s.d.Engine.ReindexHosted(ctx, m.ID())
		if !errors.Is(err, store.ErrUnexamined) {
			return err
		}
		// Read by the walk, then not by the engine: judged as the walk's.
		return s.passHosted(skips, &store.UnexaminedError{Count: 1, First: err,
			Entries: []store.Unexamined{{Path: "the sidecar of " + m.Repo + "/" + m.Key, Repo: m.Repo, Key: m.Key, Err: err}}})
	})
	if err := s.passHosted(skips, err); err != nil {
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
				if err := skips.passRow(row.Key, s.d.Engine.ReindexHosted(ctx, store.ID{Repo: row.Repo, Upstream: row.Upstream, Key: row.Key})); err != nil {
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
			return skips.holdRecord(s.resyncTombstone(ctx, r, t.Key))
		}
		p, err := store.DecodePointer(doc)
		if err != nil || p.RecordKey() != key {
			return nil
		}
		return skips.holdRecord(s.resyncPointer(ctx, r, p.Kind, p.Scope, p.Name))
	})
	if err := skips.holdRecord(err); err != nil {
		return err
	}
	for _, r := range repos {
		for after := ""; ; {
			ts, err := s.d.Index.Tombstones(r.Name, after, resyncPage)
			if err != nil {
				return err
			}
			for _, t := range ts {
				if err := skips.holdRecord(s.resyncTombstone(ctx, r, t.Key)); err != nil {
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
				if err := skips.holdRecord(s.resyncPointer(ctx, r, p.Kind, p.Scope, p.Name)); err != nil {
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
// skips it; one that cannot be read at all does too, and keeps the mark
// (store.ErrUnexamined, Plan R ruling R35).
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
		return fmt.Errorf("%w: %w", store.ErrUnexamined, err)
	}
	t, err := store.DecodeTombstone(doc)
	if err != nil || t.Repo != repo.Name || t.Key != key {
		return nil
	}
	return s.d.Index.PutTombstone(index.TombstoneFromRecord(t))
}

// resyncPointer writes the row of one pointer as records/ has it, under its
// package's lock, which every write of the pointer holds (Plan R ruling
// R18): the record's, or none when there is no record. A record that
// cannot be decoded, or names another pointer, leaves the row as it is; one
// that cannot be read at all does too, and keeps the mark (Plan R ruling
// R35).
func (s *Service) resyncPointer(ctx context.Context, repo *config.Repo, kind, scope, name string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	defer s.d.Engine.PackageLock(repo.Name, scope)()
	doc, err := s.d.Store.GetRecord(ctx, store.PointerKey(repo.Name, kind, scope, name))
	switch {
	case errors.Is(err, store.ErrNotFound):
		return s.d.Index.DeletePointer(repo.Name, kind, scope, name)
	case err != nil:
		return fmt.Errorf("%w: %w", store.ErrUnexamined, err)
	}
	p, err := store.DecodePointer(doc)
	if err != nil || p.Repo != repo.Name || p.Kind != kind || p.Scope != scope || p.Name != name {
		return nil
	}
	return s.d.Index.PutPointer(index.PointerFromRecord(p))
}
