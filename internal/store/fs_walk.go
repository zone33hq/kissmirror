package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
)

var _ Store = (*FS)(nil)

// sidecarAt examines the sidecar at path. Exactly one of four things comes
// back: the sidecar of a healthy pair (m); a reason, when the file is
// positively an orphan; nothing at all, when the entry must be left alone
// (it vanished, or a newer version wrote it); or an error, when it could
// not be examined. "I could not read this" never becomes a reason: what is
// reported as an orphan gets deleted.
//
// ErrNotDescribed is the one error with a meaning of its own: the object is
// there and does not carry the stamp. That is not an orphan — deleting the
// pair is what would destroy a store restored by a backup tool that rounds
// timestamps — so the caller counts it and leaves both files alone.
func (s *FS) sidecarAt(path string) (m *Meta, reason string, err error) {
	b, err := os.ReadFile(path)
	if err != nil {
		if absent(err) {
			return nil, "", nil
		}
		return nil, "", err
	}
	m, err = DecodeMeta(b)
	if err != nil {
		if newerSidecar(b) {
			return nil, "", nil
		}
		return nil, ReasonUnreadable, nil
	}
	if s.metaPath(m.ID()) != path {
		return nil, ReasonUnreadable, nil
	}
	switch err := s.checkObject(m); {
	case err == nil:
		return m, "", nil
	case errors.Is(err, ErrNotDescribed):
		return nil, "", ErrNotDescribed
	case errors.Is(err, ErrNotFound):
		return nil, ReasonNoObject, nil
	default:
		return nil, "", err
	}
}

// newerSidecar reports whether b is a sidecar written by a later version of
// the format. Such a file is not garbage: this version leaves it alone.
func newerSidecar(b []byte) bool {
	var probe struct {
		V int `json:"v"`
	}
	return json.Unmarshal(b, &probe) == nil && probe.V > MetaVersion
}

// Walk calls fn for every complete, described object. It is a best-effort
// enumeration for the index: entries that vanish during the walk, and
// entries that cannot be examined, are skipped. Orphans is where the latter
// are reported.
func (s *FS) Walk(ctx context.Context, fn func(*Meta) error) error {
	return s.walkMeta(ctx, s.meta, fn, nil)
}

// WalkHosted is Walk over the hosted repos' objects only, meta/<repo>/_hosted/
// of every repo: what the hosted resync reads (Plan Q final review I2),
// which has no use for the cache's objects. What it cannot examine, a
// directory or a sidecar it may not read, a sidecar that does not decode or
// names another object, or an object it cannot look at, it passes over and
// goes on (Plan R ruling R18, Plan Q re-review R1): once the walk is over it
// returns an *UnexaminedError that counts them, so that one unreadable file
// no longer stops the resync of every other, and names the first ones: a
// directory as Dir, a sidecar by its repo and key, which the resync looks
// up in the index (Plan R ruling R35). An undescribed object is not
// counted: it is restamp's, not a read that failed.
func (s *FS) WalkHosted(ctx context.Context, fn func(*Meta) error) error {
	repos, err := os.ReadDir(s.meta)
	if err != nil {
		if absent(err) {
			return nil
		}
		return fmt.Errorf("store: walk: %w", err)
	}
	var skipped unexamined
	for _, r := range repos {
		if !r.IsDir() {
			continue
		}
		repo, root := r.Name(), filepath.Join(s.meta, r.Name(), HostedUpstream)
		skip := func(path string, dir bool, err error) {
			e := Unexamined{Path: path, Dir: dir, Repo: repo, Err: err}
			if rel, rerr := filepath.Rel(root, path); rerr == nil && !dir && strings.HasSuffix(rel, ".json") {
				e.Repo, e.Key = repo, strings.TrimSuffix(filepath.ToSlash(rel), ".json")
			}
			skipped.add(e)
		}
		if err := s.walkMeta(ctx, root, fn, skip); err != nil {
			return err
		}
	}
	return skipped.err()
}

// WalkHostedSidecars calls fn with the sidecar of every hosted object of a
// repo whose key starts with dir + "/", whether its object is there or not:
// what a hosted OCI repo's blob collection marks from (Plan S ruling S80),
// the records of its manifests, the truth, never the index, which can miss a
// row after a crash or a restore. It is strict, as a decision to delete
// bytes must be (blob.go): a directory it cannot list, a sidecar it cannot
// read, that does not decode, that a later version wrote or that names
// another object stops it with an error that names the path, since what
// that object references cannot be told. It streams: one sidecar is held at
// a time.
func (s *FS) WalkHostedSidecars(ctx context.Context, repo, dir string, fn func(*Meta) error) error {
	if err := ValidateRepo(repo); err != nil {
		return err
	}
	if err := ValidateKey(dir); err != nil {
		return err
	}
	root := filepath.Join(s.meta, repo, HostedUpstream, filepath.FromSlash(dir))
	return filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			if absent(err) {
				return nil
			}
			return fmt.Errorf("store: walk %s: %w", path, err)
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if d.IsDir() || !strings.HasSuffix(path, ".json") {
			return nil
		}
		b, err := os.ReadFile(path)
		if err != nil {
			if absent(err) {
				return nil // deleted while the walk went by
			}
			return fmt.Errorf("store: walk %s: %w", path, err)
		}
		m, err := DecodeMeta(b)
		if err != nil {
			return fmt.Errorf("store: walk %s: %w", path, ErrUnreadable)
		}
		if s.metaPath(m.ID()) != path {
			return fmt.Errorf("store: walk %s: names %s: %w", path, m.ID(), ErrUnreadable)
		}
		return fn(m)
	})
}

// WalkHostedObjects calls fn with the key and the time of every file under
// objects/ of a repo's hosted keys whose key starts with dir + "/", its
// sidecar there or not: what a hosted OCI repo's blob collection reads to
// find a manifest whose sidecar is lost, whose layers the records alone
// would not mark (Plan S final review I2). It is strict as
// WalkHostedSidecars is: a directory it cannot list stops it with an error
// that names the path.
func (s *FS) WalkHostedObjects(ctx context.Context, repo, dir string, fn func(key string, mod time.Time) error) error {
	if err := ValidateRepo(repo); err != nil {
		return err
	}
	if err := ValidateKey(dir); err != nil {
		return err
	}
	base := filepath.Join(s.objects, repo, HostedUpstream)
	return filepath.WalkDir(filepath.Join(base, filepath.FromSlash(dir)), func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			if absent(err) {
				return nil
			}
			return fmt.Errorf("store: walk %s: %w", path, err)
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		fi, err := d.Info()
		if err != nil {
			if absent(err) {
				return nil // deleted while the walk went by
			}
			return fmt.Errorf("store: walk %s: %w", path, err)
		}
		rel, err := filepath.Rel(base, path)
		if err != nil {
			return fmt.Errorf("store: walk %s: %w", path, err)
		}
		return fn(filepath.ToSlash(rel), fi.ModTime())
	})
}

// walkMeta is Walk under one directory of meta/. With skip set, what cannot
// be examined is handed to it and the walk goes on; without, a directory
// that cannot be read stops the walk, and a sidecar that cannot be read is
// passed over.
func (s *FS) walkMeta(ctx context.Context, root string, fn func(*Meta) error, skip func(path string, dir bool, err error)) error {
	return filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			if absent(err) {
				return nil
			}
			if skip != nil {
				// A directory whose entries could not be listed: what is in
				// it is unknown.
				skip(path, d == nil || d.IsDir(), fmt.Errorf("store: walk: %w", err))
				return nil
			}
			return fmt.Errorf("store: walk: %w", err)
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if d.IsDir() || !strings.HasSuffix(path, ".json") {
			return nil
		}
		m, reason, err := s.sidecarAt(path)
		switch {
		case m != nil:
			return fn(m)
		case skip == nil, errors.Is(err, ErrNotDescribed):
		case err != nil:
			skip(path, false, fmt.Errorf("store: walk: %s: %w", path, err))
		case reason == ReasonUnreadable:
			skip(path, false, fmt.Errorf("store: walk: %s: %w", path, ErrUnreadable))
		}
		return nil
	})
}

// ErrUnexamined is what a walk that went on past entries it could not
// examine returns once it is over, as an *UnexaminedError, and what an
// engine read of one such entry wraps: those entries are left as they are.
var ErrUnexamined = errors.New("store: some entries could not be examined")

// UnexaminedError counts the entries a walk passed over, with the first
// one's error, and names the first MaxUnexamined of them (Plan R ruling
// R35): the hosted resync passes over an unreadable sidecar whose index row
// stands, and keeps the hosted part stale for anything else, which it must
// tell apart. Count past len(Entries) are entries it cannot judge.
type UnexaminedError struct {
	Count   int
	First   error
	Entries []Unexamined
}

// MaxUnexamined bounds the entries an UnexaminedError names.
const MaxUnexamined = 100

// Unexamined is one entry a walk passed over: a directory whose entries are
// unknown (Dir), or a file at Path. Repo is the repo whose directory the
// entry is in, meta/<repo> or records/<repo>, which the hosted resync
// judges by (Plan R Task 7 review, minor); Key names the hosted object of
// a sidecar (WalkHosted) or the record key (WalkRecords). Each is empty
// when the walk could not tell.
type Unexamined struct {
	Path      string
	Dir       bool
	Repo, Key string
	Err       error
}

func (e *UnexaminedError) Error() string {
	return fmt.Sprintf("store: %d entries could not be examined and were left alone, the first: %v", e.Count, e.First)
}

func (e *UnexaminedError) Is(target error) bool { return target == ErrUnexamined }

func (e *UnexaminedError) Unwrap() error { return e.First }

// unexamined counts what a walk passed over, naming the first
// MaxUnexamined entries.
type unexamined struct {
	n       int
	first   error
	entries []Unexamined
}

func (u *unexamined) add(e Unexamined) {
	if u.n++; u.first == nil {
		u.first = e.Err
	}
	if len(u.entries) < MaxUnexamined {
		u.entries = append(u.entries, e)
	}
}

// err is the walk's *UnexaminedError, nil when it passed nothing over.
func (u *unexamined) err() error {
	if u.n == 0 {
		return nil
	}
	return &UnexaminedError{Count: u.n, First: u.first, Entries: u.entries}
}

// Orphans calls fn for every file of meta/ and objects/ that is positively
// not part of a complete, described object and is older than olderThan.
// Files that could not be examined are never reported; the walk goes on, and
// Orphans returns an error that counts them once it is over.
//
// A pair whose object is there but does not carry the stamp is neither: it
// is counted in the Notices and both files are left alone. A whole store in
// that state is the one a backup restored, and `index restamp` repairs it —
// removing it as "sidecars without objects" would be a data loss.
//
// The age is the file's modification time. For a sidecar that is when it
// was written, so the grace period protects a commit in progress. For an
// object it is the fetched_at stamp, which says nothing about when the file
// arrived; that is sound here, because the sidecar is always written first:
// an object without a sidecar is never a commit in progress.
//
// The blobs/ tree is walked after meta/ (OCI spec §6.4): a blob no sidecar
// references is an orphan. A blob is the one file written before its sidecar,
// so a young one can be a commit in progress and the grace period is what
// protects it; a commit that has held its download for longer than that is
// protected by RemoveOrphan, which counts the references again under the
// digest's stripe. A reference whose blob is gone is reported from meta/ as
// ReasonNoObject, like any sidecar without its object, before the blobs are
// examined: a caller that removes what it is told, as reconcile does, clears
// the references of a damaged blob and then the blob itself in one pass.
func (s *FS) Orphans(ctx context.Context, olderThan time.Duration, fn func(Orphan) error) (Notices, error) {
	cutoff := time.Now().Add(-olderThan)
	var notices Notices
	var unexamined int
	var first error
	visit := func(root string, check func(path string) (string, error)) error {
		return filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				if absent(err) {
					return nil
				}
				return fmt.Errorf("store: orphans: %w", err)
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			if d.IsDir() {
				return nil
			}
			info, err := d.Info()
			if err != nil || info.ModTime().After(cutoff) {
				return nil
			}
			reason, err := check(path)
			if err != nil {
				if unexamined++; first == nil {
					first = err
				}
				return nil
			}
			if reason != "" {
				o := Orphan{Path: path, Reason: reason, ModTime: info.ModTime()}
				o.ID, o.Hosted = hostedID(root, path, root == s.meta)
				return fn(o)
			}
			return nil
		})
	}
	if err := visit(s.meta, func(path string) (string, error) {
		_, reason, err := s.sidecarAt(path)
		if errors.Is(err, ErrNotDescribed) {
			notices.Undescribed++
			return "", nil
		}
		return reason, err
	}); err != nil {
		return notices, err
	}
	if err := visit(s.blobs, func(path string) (string, error) { return s.blobOrphan(ctx, path) }); err != nil {
		return notices, err
	}
	if err := visit(s.objects, func(path string) (string, error) {
		rel, err := filepath.Rel(s.objects, path)
		if err != nil {
			return "", err
		}
		parts := strings.SplitN(filepath.ToSlash(rel), "/", 3)
		if len(parts) < 3 {
			return ReasonNoSidecar, nil
		}
		id := ID{Repo: parts[0], Upstream: parts[1], Key: parts[2]}
		// A sidecar that does not describe this object is reported from the
		// meta tree; once it is gone, the object is reported here.
		if _, err := os.Lstat(s.metaPath(id)); err != nil {
			if absent(err) {
				return ReasonNoSidecar, nil
			}
			return "", err
		}
		return "", nil
	}); err != nil {
		return notices, err
	}
	if unexamined > 0 {
		return notices, fmt.Errorf("store: orphans: %d entries could not be examined and were left alone, the first: %w", unexamined, first)
	}
	return notices, nil
}

// hostedID reports whether path, inside the tree root, is in a repo's
// _hosted slot, <root>/<repo>/_hosted/<key>, and returns the ID it names; a
// sidecar's path ends in ".json", which is not part of the key. The blobs/
// tree has no slot and is never hosted: a layer belongs to every reference.
func hostedID(root, path string, sidecar bool) (ID, bool) {
	rel, err := filepath.Rel(root, path)
	if err != nil {
		return ID{}, false
	}
	parts := strings.SplitN(filepath.ToSlash(rel), "/", 3)
	if len(parts) != 3 || parts[1] != HostedUpstream {
		return ID{}, false
	}
	key := parts[2]
	if sidecar {
		key = strings.TrimSuffix(key, ".json")
	}
	return ID{Repo: parts[0], Upstream: HostedUpstream, Key: key}, true
}

// RemoveOrphan removes a file that Orphans reported, and the directories
// that became empty. It refuses any path outside objects/, meta/ and blobs/,
// and anything that is not a file.
//
// records/ is outside too: Orphans never visits it, and a record is never
// garbage (hosted spec §5.1).
//
// A file whose modification time is no longer the one Orphans reported is
// refused with ErrOrphanChanged: it is a new file at an old path, which a
// commit wrote while the caller was working through its list. An Orphan with
// no ModTime — one the caller built itself rather than received — skips that
// check, because there is nothing to compare against. A blob is also refused
// when it has gained a reference since the report, which a commit in another
// repo gives it without writing the blob again (removeOrphanBlob).
func (s *FS) RemoveOrphan(ctx context.Context, o Orphan) error {
	if filepath.Clean(o.Path) == o.Path {
		switch {
		case strings.HasPrefix(o.Path, s.blobs+string(filepath.Separator)):
			return s.removeOrphanBlob(ctx, o)
		case strings.HasPrefix(o.Path, s.objects+string(filepath.Separator)):
			return s.removeFile(o, s.objects)
		case strings.HasPrefix(o.Path, s.meta+string(filepath.Separator)):
			return s.removeFile(o, s.meta)
		}
	}
	return fmt.Errorf("store: remove orphan: %s is outside the store", o.Path)
}

// removeFile removes the file of an orphan inside root, unless it changed
// since it was reported, and prunes the directories it leaves empty.
func (s *FS) removeFile(o Orphan, root string) error {
	fi, err := os.Lstat(o.Path)
	if err != nil {
		if absent(err) {
			return nil
		}
		return fmt.Errorf("store: remove orphan: %w", err)
	}
	if fi.IsDir() {
		return fmt.Errorf("store: remove orphan: %s is a directory", o.Path)
	}
	if !o.ModTime.IsZero() && !fi.ModTime().Equal(o.ModTime) {
		return fmt.Errorf("%w: %s", ErrOrphanChanged, o.Path)
	}
	if err := os.Remove(o.Path); err != nil && !absent(err) {
		return fmt.Errorf("store: remove orphan: %w", err)
	}
	s.prune(filepath.Dir(o.Path), root)
	return nil
}
