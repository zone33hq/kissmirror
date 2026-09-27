package hosted

import (
	"context"
	"errors"
	"fmt"

	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/store"
)

// The package lock of what is already stored (Plan P carry-overs b and c,
// Plan Q rulings Q3 and Q4). A change of a stored object holds the lock of
// the package its record names: Publish wrote that name from the upload's,
// which is PackageOf the key. The name is read before the lock is taken, to
// know which lock to take, and again under it: a record rewritten in between
// under another package's lock would otherwise be changed under the wrong
// lock. The order is always the package lock, then the object's lock, which
// the engine's primitives take inside: an upload holds its package lock
// while it waits for the object's, so the reverse order would deadlock
// against it.

// lockRecord takes the package lock of one stored object. look reads its
// sidecar; lockRecord calls it once to learn the package, then again under
// that package's lock. When the package it reads there is another (the
// record was rewritten meanwhile), the lock is released and the other one
// taken, once; a package that changes again is ErrChanged. It returns the
// sidecar read under the lock, and the function that releases the lock; on
// an error no lock is held.
func (s *Service) lockRecord(repo string, look func() (*store.Meta, error)) (func(), *store.Meta, error) {
	m, err := look()
	if err != nil {
		return nil, nil, err
	}
	for try := 0; ; try++ {
		pkg := packageOf(m)
		unlock := s.d.Engine.PackageLock(repo, pkg)
		if m, err = look(); err != nil {
			unlock()
			return nil, nil, err
		}
		if packageOf(m) == pkg {
			return unlock, m, nil
		}
		unlock()
		if try == 1 {
			return nil, nil, fmt.Errorf("%w: %s: its package changed twice while its lock was taken", ErrChanged, m.Key)
		}
	}
}

// unitObject is one object of a unit as it is under the unit's lock.
type unitObject struct {
	ID          store.ID
	Meta        *store.Meta
	Undescribed bool
}

// lockedUnit is a unit read under its package lock: the unit as its source
// lists it now, and its objects that are there (a file removed since the
// listing is left out).
type lockedUnit struct {
	Unit
	pkg     string
	objects []unitObject
}

// lockUnit takes the package lock of a unit once, for every change of its
// objects (Plan P carry-over c, Plan Q ruling Q4): a hold, a release, a yank
// or a retention delete of a PyPI version changes every file of it under one
// lock, so that no change of one file lands between the changes of two
// others (a hold between two deletes left a version half deleted). The lock
// is not reentrant: what runs under it calls the lock-held variants.
//
// The unit is looked up by name, then again under the lock, fresh from its
// source, with its objects' sidecars: a file published into the unit since
// the first look is part of it. The lock's name is the package its objects'
// records name, which must be one; when it changed meanwhile, the lock is
// taken again once, as for one object (lockRecord). A sidecar that cannot be
// read is an *UnreadableError, a unit with no object left ErrNotFound. On an
// error no lock is held.
func (s *Service) lockUnit(ctx context.Context, repo *config.Repo, name string) (func(), lockedUnit, error) {
	src, err := s.source(repo)
	if err != nil {
		return nil, lockedUnit{}, err
	}
	look := func() (lockedUnit, error) {
		u, err := src.Unit(ctx, repo, name)
		if err != nil {
			return lockedUnit{}, err
		}
		return s.lookUnit(ctx, u)
	}
	lu, err := look()
	if err != nil {
		return nil, lockedUnit{}, err
	}
	for try := 0; ; try++ {
		pkg := lu.pkg
		unlock := s.d.Engine.PackageLock(repo.Name, pkg)
		if lu, err = look(); err != nil {
			unlock()
			return nil, lockedUnit{}, err
		}
		if lu.pkg == pkg {
			return unlock, lu, nil
		}
		unlock()
		if try == 1 {
			return nil, lockedUnit{}, fmt.Errorf("%w: %s: its package changed twice while its lock was taken", ErrChanged, name)
		}
	}
}

// lookUnit reads the sidecars of a unit's objects. The objects must name one
// package; a unit whose records name two is not one this version wrote, and
// nothing is changed in it.
func (s *Service) lookUnit(ctx context.Context, u Unit) (lockedUnit, error) {
	lu := lockedUnit{Unit: u}
	for _, k := range u.Keys {
		m, undescribed, err := s.statDescribed(ctx, k.ID)
		switch {
		case errors.Is(err, ErrNotFound):
			continue
		case err != nil:
			return lockedUnit{}, err
		}
		switch p := packageOf(m); {
		case len(lu.objects) == 0:
			lu.pkg = p
		case p != lu.pkg:
			return lockedUnit{}, fmt.Errorf("%w: the files of %s name two packages, %q and %q", ErrInternal, u.Name, lu.pkg, p)
		}
		lu.objects = append(lu.objects, unitObject{ID: k.ID, Meta: m, Undescribed: undescribed})
	}
	if len(lu.objects) == 0 {
		return lockedUnit{}, fmt.Errorf("%w: %s", ErrNotFound, u.Name)
	}
	return lu, nil
}

// source is the unit source of a hosted repo's format.
func (s *Service) source(repo *config.Repo) (UnitSource, error) {
	if err := s.hostedRepo(repo); err != nil {
		return nil, err
	}
	if !s.d.Index.Ready() {
		return nil, ErrIndexNotReady
	}
	src, ok := s.sources()[repo.Format]
	if !ok {
		return nil, fmt.Errorf("%w: %s", ErrNoSource, repo.Format)
	}
	return src, nil
}

// updateRecordLocked changes the record of one hosted object, its package
// lock held by the caller; UpdateHosted takes the object's lock inside.
func (s *Service) updateRecordLocked(ctx context.Context, id store.ID, edit func(r *store.Record)) error {
	err := s.d.Engine.UpdateHosted(ctx, id, func(m *store.Meta) error {
		if m.Record == nil {
			return fmt.Errorf("hosted: %s has no record", id)
		}
		edit(m.Record)
		return nil
	})
	switch {
	case errors.Is(err, store.ErrUnreadable):
		return &UnreadableError{Key: id.Key}
	case errors.Is(err, store.ErrNotFound):
		return fmt.Errorf("%w: %s", ErrNotFound, id.Key)
	}
	return err
}
