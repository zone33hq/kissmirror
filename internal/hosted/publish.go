package hosted

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"syscall"

	"github.com/jonhicks/kissmirror/internal/audit"
	"github.com/jonhicks/kissmirror/internal/authz"
	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/store"
)

// Upload is one file arriving for a hosted repo.
type Upload struct {
	Repo *config.Repo
	// Key is the store key the file is committed under.
	Key string
	// Package is the package lock's name (ruling R14) and the record's
	// package: PackageOf(Repo, Key), which for raw is the key itself. A
	// delete takes the lock of the record's package, and a tombstone's
	// removal that of PackageOf, so all three must be the same name.
	Package string
	// Name is the sidecar's package name, the index's; "" for raw, which has
	// no packages (spec §8.1).
	Name    string
	Version string
	// Body is read once, up to the repo's max_upload and one byte more.
	Body io.Reader
	// Length is the Content-Length, -1 when unknown (a chunked body).
	Length int64
	Caller authz.Caller
	Kind   store.Kind
	// ContentType is what a GET answers with; "" for application/octet-stream.
	ContentType string
	// Format is the format's own data for the record (hosted spec §5.2).
	Format json.RawMessage
	// Overwrite lets the upload replace a different file at Key, and reuse a
	// deleted key (raw's `overwrite: true`, hosted spec §8.1, §9.3). Without
	// it an existing key is ErrExists, a tombstoned one ErrTombstone, and
	// identical bytes ErrIdentical either way.
	Overwrite bool
	// Check runs on the staged file under the package lock, after the
	// tombstone and existence checks and before the audit record: the
	// format's own checks (names, digests, what the file says it is). What
	// it derives from the file goes into the record (Plan Q ruling Q2).
	// ErrIdentical says that nothing needs writing, and is honoured only
	// over an object that is stored and described (Plan P carry-over a);
	// ErrBody says that the body failed after the file's bytes (the rest of
	// a form), which is no refusal: it is returned unaudited, as a body
	// that failed during the file is (Plan Q ruling Q34). Any other error
	// refuses the upload and is returned as it is.
	Check func(staged Staged) (Derived, error)
	// SameFile, when set, reports whether another key of the upload's
	// package names the same file as Key, however it is spelt: pypi's file
	// identity (Plan Q ruling Q28), where foo-1.0.tar.gz and Foo-1.0.0.tar.gz
	// are one sdist to pip. Under the package lock, before Check, Publish
	// asks it of every other key of the package that the index lists, live
	// or deleted: one it matches refuses the upload, whatever the repo
	// allows, as a *SameFileError. The index must be ready
	// (ErrIndexNotReady): the keys of a package are listed from it.
	SameFile func(key string) bool
	// Tags are the pointers set to the upload's version once it is
	// committed, under the same package lock: npm's dist-tags (Plan R ruling
	// R9), the body's one tag, and latest too when the package has none.
	// Each is audited tag.set, fail closed, before the commit.
	Tags []string
	// NeedsIndex says that the format's checks read the hosted rows or
	// tombstones (Plan R, survey §1.7): the upload is refused before a
	// byte is read while the index cannot answer (ErrIndexNotReady), as
	// one with SameFile, or of a pypi repo, is.
	NeedsIndex bool
	// RefuseIdentical refuses the same bytes again under a stored key as
	// existing, audited, where the public registry does (Plan R ruling R4:
	// npm answers "cannot publish over" to a retry of the same version), in
	// place of ErrIdentical. A restore of lost bytes is still one.
	RefuseIdentical bool
	// Resolve, when set, names the upload's key, package, name, version and
	// tags from its staged body, for a format that knows them only once the
	// whole body is read: an npm publish's version is in its JSON, which a
	// client may send after the tarball's attachment (yarn does). Publish
	// calls it once the body is staged and hashed, before the package lock,
	// and every check that needs the key runs after it, under the lock, as
	// for any other upload; Key and Package are the refusals' names until
	// then, and may be empty. Its ErrBody is a body that failed (the rest
	// of the document), counted failed and not audited; any other error
	// refuses the upload, audited. Without it, Key and Package are known
	// before a byte is read, as for raw and pypi.
	Resolve func(staged Staged) (Resolved, error)
	// Staged, when set, is the body already received whole into a file of
	// the store's tmp/, and hashed while it was written: an OCI upload
	// session's (Plan S ruling S4), which PATCHes built over many requests.
	// Body and Length are then not read; Publish owns the file from the
	// call, commits it or discards it, whatever it answers.
	Staged *StagedFile
	// Touch, when set, runs under the package lock when Publish answers
	// ErrIdentical: an OCI layer uploaded again is a use, which the blob
	// collection must see before it can take the layer's lock (Plan S
	// ruling S87).
	Touch func()
	// Locked says that the caller holds the package lock of Package, and
	// whatever it takes after it (Plan S ruling S5): an OCI manifest is
	// published under its image's lock and the repo's blob collection lock,
	// taken before its checks, and its tag set under them after. Publish
	// then takes no lock of its own.
	Locked bool
}

// StagedFile is an upload's body received whole before Publish is called
// (Upload.Staged): the file, from Store.TempFile, and the sha256 and the
// size its writer computed as it wrote it.
type StagedFile struct {
	File   *os.File
	SHA256 string
	Size   int64
}

// Resolved is what a format's Resolve read from a staged upload (Plan R
// lane B ruling 1): the Upload's Key and Package, which must agree
// (PackageOf), and its Name, Version and Tags, each replacing the Upload's
// when set.
type Resolved struct {
	Key, Package  string
	Name, Version string
	Tags          []string
}

// SameFileError is an upload refused because another key of its package
// names the same file (Plan Q ruling Q28): Other, stored, which makes it
// ErrExists, or deleted, whose tombstone stands, which makes it ErrTombstone.
type SameFileError struct {
	Key, Other string
	Deleted    bool
}

func (e *SameFileError) Error() string {
	if e.Deleted {
		return fmt.Sprintf("%v: %s is the file %s, which was deleted", ErrTombstone, e.Key, e.Other)
	}
	return fmt.Sprintf("%v: %s is the file %s", ErrExists, e.Key, e.Other)
}

func (e *SameFileError) Unwrap() error {
	if e.Deleted {
		return ErrTombstone
	}
	return ErrExists
}

// Derived is what a format's Check read from the staged file (Plan Q ruling
// Q2): a wheel's METADATA names its project and version, and carries the
// core metadata the record keeps. Each field that is set replaces the
// Upload's before the sidecar is built, so that the record and the index row
// say what the file says; an empty field leaves the Upload's. Summary is the
// record's summary, the few fields of Format the format's pages show, which
// the index row carries (Plan Q ruling Q20); the Upload has none of its own.
type Derived struct {
	Name, Version string
	Format        json.RawMessage
	Summary       json.RawMessage
}

// Staged is an upload's file, received whole and hashed.
type Staged struct {
	SHA256 string
	Size   int64
	// Path is the local path of the staged file, for format checks that open
	// it (a wheel's METADATA); it is gone once Publish returns.
	Path string
}

// Publish stores one upload (hosted spec §6.1): the size against max_upload,
// the disk, the body staged to tmp/ and hashed, then under the package lock
// the tombstone, the existing object and the format's checks, the audit
// record, and the commit of the object, its sidecar with the record, and its
// index row.
//
// It returns the sidecar of what is stored: the new one, or with
// ErrIdentical the one that was already there. Any other error means that
// nothing was stored.
func (s *Service) Publish(ctx context.Context, u Upload) (*store.Meta, error) {
	// A staged file is the call's from here: every answer before it is
	// taken for the commit discards it.
	stagedTaken := false
	if u.Staged != nil {
		defer func() {
			if !stagedTaken {
				store.Discard(u.Staged.File)
			}
		}()
		u.Length = u.Staged.Size
	}
	if err := s.hostedRepo(u.Repo); err != nil {
		return nil, err
	}
	repo := u.Repo.Name
	// The package lock's name is the key's package, which the record names
	// and every later change of the key locks (Plan P carry-over b, Plan Q
	// ruling Q3): an upload that names another would publish under a lock
	// that a delete or a hold of the key never takes. That is the format's
	// mistake, not the client's, and nothing is read.
	packageMismatch := func() error {
		want := PackageOf(u.Repo, u.Key)
		if u.Package == want {
			return nil
		}
		s.uploads.Inc(repo, resultFailed)
		err := fmt.Errorf("%w: the upload of %s names the package %q, and its key's is %q", ErrInternal, u.Key, u.Package, want)
		fd := map[string]any{"reason": "package mismatch", "error": err.Error()}
		if aerr := s.d.Audit.Audit(context.WithoutCancel(ctx), u.Caller, audit.ActionPublish, repo, u.Key, audit.ResultFailed, fd); aerr != nil {
			s.log.Warn("a publish with the wrong package could not be audited", "repo", repo, "key", u.Key, "err", aerr)
		}
		return err
	}
	var id store.ID
	if u.Resolve == nil {
		var err error
		if id, err = hostedID(repo, u.Key); err != nil {
			return nil, err
		}
		if err := packageMismatch(); err != nil {
			return nil, err
		}
	}
	limit := int64(u.Repo.MaxUpload)
	if limit <= 0 {
		limit = math.MaxInt64 - 1
	}
	refuseAs := func(action, result, reason string, err error, detail map[string]any) (*store.Meta, error) {
		s.uploads.Inc(repo, result)
		d := map[string]any{"reason": reason}
		for k, v := range detail {
			d[k] = v
		}
		s.auditRefused(ctx, u.Caller, action, repo, u.Key, d)
		return nil, err
	}
	refuse := func(result, reason string, err error, detail map[string]any) (*store.Meta, error) {
		return refuseAs(audit.ActionPublish, result, reason, err, detail)
	}
	// A read-only repo is frozen (hosted spec §4). The caller passed
	// admission, holding write: the refusal is audited and counted like
	// every other, before a byte is read (Plan P final review, ruling R-T8
	// reversed).
	if u.Repo.ReadOnly {
		return refuse(resultRefused, "read_only", ErrReadOnly, nil)
	}
	if u.Length > limit {
		return refuse(resultTooLarge, "too large", ErrTooLarge, map[string]any{"size": u.Length, "max_upload": limit})
	}
	// The tags are checked before a byte is read (Plan R ruling R9): a
	// format without tags takes none, and a name no pointer can carry is
	// refused, as is a case of npm's latest that is not latest (Plan R
	// ruling R43). Tags that Resolve names are checked once it has.
	checkTags := func(detail map[string]any) (*store.Meta, error) {
		if len(u.Tags) > 0 && pointerKind(u.Repo.Format) == "" {
			return refuse(resultRefused, "tags", fmt.Errorf("%w: tags for a %s repo, which has none", ErrInternal, u.Repo.Format), detail)
		}
		for _, name := range u.Tags {
			if !validPointerName(name) {
				return refuse(resultRefused, "invalid tag", fmt.Errorf("%w: the tag %.220q (1 to %d letters, digits and -_.!~*'())",
					ErrInvalid, name, maxPointerName), detail)
			}
			if err := latestCase(pointerKind(u.Repo.Format), name); err != nil {
				return refuse(resultRefused, "tag case", err, detail)
			}
		}
		return nil, nil
	}
	if _, err := checkTags(nil); err != nil {
		return nil, err
	}

	// An upload whose checks read the index (the same file, a release's
	// yank and hold: Plan Q rulings Q28, Q31) is refused before a byte is
	// read while the index cannot answer them (Plan Q final review M8),
	// audited and counted as it is under the lock, where it is read again.
	// An npm upload's same-version check reads them too (Plan R ruling R3).
	if (u.SameFile != nil || u.NeedsIndex || u.Repo.Format == config.FormatPyPI || u.Repo.Format == config.FormatNPM) && !s.IndexReady() {
		return refuse(resultRefused, "index not ready", ErrIndexNotReady, nil)
	}

	// The disk before the body: a client is told 507 before it sends a
	// byte (ruling R22). A body of unknown length asks only for min_free:
	// max_upload is a cut, not a size, and asking for it would refuse a
	// chunked upload of a few bytes whenever the disk has less than
	// max_upload to spare (review I1). A body that outgrows the disk meets
	// ENOSPC while it is staged, which is a 507 too.
	want := u.Length
	if want < 0 {
		want = 0
	}
	if u.Staged != nil {
		// A session's bytes are on the disk already (Plan S ruling S4):
		// their commit is a rename, and each chunk asked for its room.
		want = 0
	}
	if err := s.CanStore(ctx, want); err != nil {
		if errors.Is(err, ErrNoSpace) {
			s.setFull(repo, true)
			return refuse(resultNoSpace, "no space", err, nil)
		}
		return nil, err
	}

	var tmp *os.File
	var staged Staged
	var err error
	if u.Staged != nil {
		// Received and hashed already (Plan S ruling S4); its size was
		// held to max_upload above, as a declared length is.
		stagedTaken = true
		tmp, staged = u.Staged.File, Staged{SHA256: u.Staged.SHA256, Size: u.Staged.Size, Path: u.Staged.File.Name()}
	} else {
		tmp, staged, err = s.stage(u.Body, u.Length, limit)
	}
	if err != nil {
		switch {
		case errors.Is(err, ErrTooLarge):
			return refuse(resultTooLarge, "too large", err, map[string]any{"max_upload": limit})
		case errors.Is(err, ErrNoSpace):
			s.setFull(repo, true)
			return refuse(resultNoSpace, "no space", err, nil)
		}
		s.uploads.Inc(repo, resultFailed)
		return nil, err
	}
	committed := false
	defer func() {
		if !committed {
			store.Discard(tmp)
		}
	}()
	if u.Resolve != nil {
		// The key is the format's to name once the body is read (Plan R
		// lane B ruling 1), before the lock, which is the key's package's.
		r, err := u.Resolve(staged)
		switch {
		case errors.Is(err, ErrBody):
			s.uploads.Inc(repo, resultFailed)
			return nil, err
		case err != nil:
			return refuse(resultRefused, err.Error(), err, map[string]any{"sha256": staged.SHA256})
		}
		u.Key, u.Package = r.Key, r.Package
		if r.Name != "" {
			u.Name = r.Name
		}
		if r.Version != "" {
			u.Version = r.Version
		}
		if len(r.Tags) > 0 {
			u.Tags = r.Tags
		}
		if id, err = hostedID(repo, u.Key); err != nil {
			return refuse(resultRefused, "invalid key", fmt.Errorf("%w: %w", ErrInvalid, err), map[string]any{"sha256": staged.SHA256})
		}
		if err := packageMismatch(); err != nil {
			return nil, err
		}
		if _, err := checkTags(map[string]any{"sha256": staged.SHA256}); err != nil {
			return nil, err
		}
	}

	// Everything from the checks to the commit happens under the package
	// lock, so that two uploads of one name never both pass (hosted spec
	// §6.1 step 6). The object lock is taken inside, by CommitStaged. A
	// caller that holds it already says so (Upload.Locked).
	if !u.Locked {
		defer s.d.Engine.PackageLock(repo, u.Package)()
	}

	// The same file under another spelling of its name, stored or deleted,
	// is that key's, which neither a new upload nor a reupload of a deleted
	// release may take (Plan Q ruling Q28). Read under the package lock,
	// which every write of the package's keys holds, and before the key's
	// own tombstone and object: on a case-insensitive filesystem
	// Foo-1.0.tar.gz is where foo-1.0.tar.gz is stored, or its tombstone,
	// and is refused as the file it is, as on any other.
	same := u.SameFile
	if same == nil && u.Repo.Format == config.FormatNPM {
		same = npmSameVersion(u.Key)
	}
	if same != nil {
		other, deleted, err := s.sameFile(ctx, u.Repo, u.Key, u.Package, same)
		switch {
		case errors.Is(err, ErrIndexNotReady):
			return refuse(resultRefused, "index not ready", err, map[string]any{"sha256": staged.SHA256})
		case err != nil:
			s.uploads.Inc(repo, resultFailed)
			return nil, err
		case other != "":
			reason := "same file"
			if deleted {
				reason = "same file deleted"
			}
			return refuse(resultRefused, reason, &SameFileError{Key: u.Key, Other: other, Deleted: deleted},
				map[string]any{"sha256": staged.SHA256, "other": other})
		}
	}
	tombstoned, err := s.Tombstoned(ctx, repo, u.Key)
	if err != nil {
		s.uploads.Inc(repo, resultFailed)
		return nil, err
	}
	if tombstoned && !u.Overwrite {
		return refuse(resultRefused, "tombstone", fmt.Errorf("%w: %s", ErrTombstone, u.Key), map[string]any{"sha256": staged.SHA256})
	}
	// A key whose tombstone could not be written would be published and
	// then never deleted (review I3).
	if err := s.tombstoneRoom(ctx, repo, u.Key); err != nil {
		if errors.Is(err, ErrTombstoneConflict) {
			return refuse(resultRefused, "tombstone conflict", err, map[string]any{"sha256": staged.SHA256})
		}
		s.uploads.Inc(repo, resultFailed)
		return nil, err
	}
	existing, err := s.d.Store.Stat(ctx, id)
	undescribed, lost := false, false
	switch {
	case err == nil:
		if existing.SHA256 == staged.SHA256 && existing.Size == staged.Size {
			if u.RefuseIdentical {
				// npm refuses a version published before, the same
				// bytes too (Plan R ruling R4).
				return refuse(resultRefused, "exists", fmt.Errorf("%w: %s", ErrExists, u.Key),
					map[string]any{"sha256": staged.SHA256, "old_sha256": existing.SHA256})
			}
			// A retried job: the answer the public registries give, and
			// nothing written or audited (hosted spec §8.1).
			s.uploads.Inc(repo, resultIdentical)
			if u.Touch != nil {
				u.Touch()
			}
			return existing, ErrIdentical
		}
	case errors.Is(err, store.ErrNotDescribed) && existing != nil:
		// The object is on disk but does not carry its sidecar's stamp: an
		// overwrite that a crash cut between its two renames (Plan P ruling
		// R24), or a copy that lost its times.
		undescribed = true
	case errors.Is(err, store.ErrNotDescribed):
		// A store that says so without the sidecar: nothing tells what is
		// there, so nothing replaces it.
		return refuse(resultRefused, "undescribed", fmt.Errorf("%w: %s", ErrUndescribed, u.Key),
			map[string]any{"sha256": staged.SHA256})
	case errors.Is(err, store.ErrUnreadable):
		// A sidecar that cannot be read says nothing of what the object
		// is, or whether it is there: an original all the same, which no
		// upload replaces, whatever the repo allows (Plan P re-review N1).
		return refuse(resultRefused, "unreadable", &UnreadableError{Key: u.Key},
			map[string]any{"sha256": staged.SHA256})
	case errors.Is(err, store.ErrNotFound):
		// No object: a free key, or a lost original whose sidecar stands
		// (review I4). The sidecar is the evidence of what was published,
		// read here under the package lock, whatever the object says.
		existing, err = s.d.Store.Sidecar(ctx, id)
		switch {
		case err == nil:
			lost = true
		case errors.Is(err, store.ErrUnreadable):
			return refuse(resultRefused, "unreadable", &UnreadableError{Key: u.Key},
				map[string]any{"sha256": staged.SHA256})
		case errors.Is(err, store.ErrNotFound):
			existing = nil
		default:
			s.uploads.Inc(repo, resultFailed)
			return nil, fmt.Errorf("hosted: %w", err)
		}
	default:
		s.uploads.Inc(repo, resultFailed)
		return nil, fmt.Errorf("hosted: %w", err)
	}
	// The same bytes over a lost original bring it back: a restore, from a
	// backup or the client's own copy, audited as a publish that says so,
	// under the record that was there (who published it and when, a hold).
	restore := lost && existing.SHA256 == staged.SHA256 && existing.Size == staged.Size
	// Without overwrite, other bytes over a described object are refused as
	// existing before its hold is read (Plan Q final review M3): nothing
	// could replace it, held or not, and a pypi client recognises PyPI's
	// "File already exists", not a hold.
	if existing != nil && !restore && !lost && !undescribed && !u.Overwrite {
		return refuse(resultRefused, "exists", fmt.Errorf("%w: %s", ErrExists, u.Key),
			map[string]any{"sha256": staged.SHA256, "old_sha256": existing.SHA256})
	}
	// A hold stands against every change of what it holds, an overwrite as
	// much as a delete (Plan P ruling R28, review C1): a legal hold that the
	// write level could replace would not be one. It is read here, under the
	// package lock a hold is written under.
	if existing != nil && !restore && existing.Record != nil && existing.Record.Hold != nil {
		action := audit.ActionPublish
		if u.Overwrite {
			action = audit.ActionOverwrite
		}
		return refuseAs(action, resultRefused, "held", &HeldError{Key: u.Key, Reason: existing.Record.Hold.Reason},
			map[string]any{"sha256": staged.SHA256, "old_sha256": existing.SHA256, "hold_reason": existing.Record.Hold.Reason})
	}
	switch {
	case restore:
	case lost && !u.Overwrite:
		return refuse(resultRefused, "lost", fmt.Errorf("%w: %s", ErrLost, u.Key),
			map[string]any{"sha256": staged.SHA256, "old_sha256": existing.SHA256})
	case undescribed && !u.Overwrite:
		// Without overwrite, what is there is an original all the same, and
		// nothing may replace it unseen: `index restamp` repairs a copy that
		// lost its times, and a delete removes the pair (Plan P ruling R25).
		// A repo that allows overwriting lets a retry replace the pair,
		// audited as an overwrite of what the sidecar describes.
		return refuse(resultRefused, "undescribed", fmt.Errorf("%w: %s", ErrUndescribed, u.Key),
			map[string]any{"sha256": staged.SHA256, "old_sha256": existing.SHA256})
	}
	name, version, formatDoc := u.Name, u.Version, u.Format
	var summary json.RawMessage
	if u.Check != nil {
		derived, err := u.Check(staged)
		switch {
		case errors.Is(err, ErrIdentical) && existing != nil && !undescribed && !lost:
			s.uploads.Inc(repo, resultIdentical)
			if u.Touch != nil {
				u.Touch()
			}
			return existing, ErrIdentical
		case errors.Is(err, ErrIdentical):
			// Nothing described is stored under the key for the upload to
			// be identical to (Plan P carry-over a): a free key, a lost
			// original or bytes that do not match their sidecar. Answering
			// "identical" would tell the client that its file is stored
			// when nothing is, so the upload is refused as the format's
			// mistake.
			err = fmt.Errorf("%w: the check of %s called it identical to what is stored, and nothing stored is: %v", ErrInternal, u.Key, err)
			return refuse(resultRefused, "check: identical to nothing", err, map[string]any{"sha256": staged.SHA256})
		case errors.Is(err, ErrBody):
			s.uploads.Inc(repo, resultFailed)
			return nil, err
		case err != nil:
			return refuse(resultRefused, err.Error(), err, map[string]any{"sha256": staged.SHA256})
		}
		if derived.Name != "" {
			name = derived.Name
		}
		if derived.Version != "" {
			version = derived.Version
		}
		if len(derived.Format) > 0 {
			formatDoc = derived.Format
		}
		summary = derived.Summary
		// The summary is held to its format's bound (Plan R ruling R5):
		// npm's render slice may be 64 KiB, every other format's 1 KiB,
		// which the sidecar alone cannot tell apart. Measured as the
		// sidecar holds it, before the audit record.
		if max := summaryBound(u.Repo.Format); store.SummaryOver(summary, max) {
			return refuse(resultRefused, "invalid record",
				fmt.Errorf("hosted: the record summary of %s is larger than %d bytes", u.Key, max), map[string]any{"sha256": staged.SHA256})
		}
	}
	// A package holds at most what its format's pages can render (Plan R
	// ruling R34): a new version past it is refused, audited, before it is
	// written, rather than published into a package whose every packument
	// and metadata PUT would then fail. Read under the package lock, from
	// the index, which the same-version check found ready.
	if bound, ok := packageBoundOf(u.Repo.Format); ok && existing == nil {
		prefix, prefixOk := packagePrefix(u.Repo, u.Package)
		if !prefixOk {
			return nil, fmt.Errorf("%w: the package %q is not an npm package of repo %s", ErrInternal, u.Package, repo)
		}
		if !s.IndexReady() {
			return refuse(resultRefused, "index not ready", ErrIndexNotReady, map[string]any{"sha256": staged.SHA256})
		}
		n, size, err := s.d.Index.HostedPackageSize(repo, prefix)
		if err != nil {
			s.uploads.Inc(repo, resultFailed)
			return nil, fmt.Errorf("hosted: %w", err)
		}
		var full *PackageFullError
		switch {
		case n >= bound.versions:
			full = &PackageFullError{Package: u.Package, Versions: true, Limit: int64(bound.versions)}
		case size+int64(len(summary)) > bound.summaryBytes:
			full = &PackageFullError{Package: u.Package, Limit: bound.summaryBytes}
		}
		if full != nil {
			return refuse(resultRefused, "package full", full,
				map[string]any{"sha256": staged.SHA256, "versions": n, "summary_bytes": size})
		}
	}
	// A file published into a release takes the release's yank and hold
	// (Plan Q ruling Q31): a yank is of the version, which a resolver would
	// otherwise pick again for the new file, and a legal hold covers the
	// release, whatever is added to it. A restore keeps its own record.
	var in inheritance
	if u.Repo.Format == config.FormatPyPI && !restore && version != "" {
		if in, err = s.releaseState(ctx, u.Repo, u.Package, u.Key, version); err != nil {
			if errors.Is(err, ErrIndexNotReady) {
				return refuse(resultRefused, "index not ready", err, map[string]any{"sha256": staged.SHA256})
			}
			s.uploads.Inc(repo, resultFailed)
			return nil, err
		}
	}

	now := s.now().UTC()
	m := &store.Meta{
		V: store.MetaVersion, Repo: repo, Upstream: store.HostedUpstream, Key: u.Key,
		Kind: u.Kind, Name: name, Size: staged.Size, SHA256: staged.SHA256,
		ContentType: u.ContentType, FetchedAt: now,
		// What a raw GET answers as Last-Modified, and what `curl -z`
		// compares against.
		LastModified: now.Format(http.TimeFormat),
		Record: &store.Record{
			Package: u.Package, Version: version, PublishedAt: now,
			PublishedBy: publisher(u.Caller), Format: formatDoc, Summary: summary,
		},
	}
	if restore && existing.Record != nil {
		// The record and the answers a GET gave stay those of the original
		// publish; only the bytes, and their stamp, are new.
		rec := *existing.Record
		m.Record, m.LastModified, m.ContentType = &rec, existing.LastModified, existing.ContentType
	}
	if y := in.yank; y != nil {
		m.Record.State, m.Record.StateReason, m.Record.StateAt, m.Record.StateBy = y.State, y.StateReason, y.StateAt, y.StateBy
	}
	if in.hold != nil {
		h := *in.hold
		m.Record.Hold = &h
	}
	// The sidecar is validated before the audit record, so that a record
	// that no sidecar can carry (a version too long, a format document too
	// large) is refused rather than audited and then failed.
	if _, err := m.Encode(); err != nil {
		return refuse(resultRefused, "invalid record", fmt.Errorf("hosted: %w", err), nil)
	}
	// The tags the version takes, read from their records under the
	// package lock (Plan R ruling R9): what it is asked for, and npm's
	// latest when the package has none.
	tags, err := s.publishTags(ctx, u.Repo, u.Package, version, u.Tags)
	switch {
	case errors.Is(err, ErrInternal):
		return refuse(resultRefused, "tags", err, map[string]any{"sha256": staged.SHA256})
	case errors.Is(err, ErrInvalid), errors.Is(err, ErrIndexNotReady):
		return refuse(resultRefused, refusalOf(err), err, map[string]any{"sha256": staged.SHA256})
	case err != nil:
		s.uploads.Inc(repo, resultFailed)
		return nil, err
	}

	action := audit.ActionPublish
	detail := map[string]any{"sha256": staged.SHA256, "size": staged.Size}
	switch {
	case restore:
		detail["restore"] = true
	case existing != nil:
		action = audit.ActionOverwrite
		detail = map[string]any{"old_sha256": existing.SHA256, "new_sha256": staged.SHA256, "size": staged.Size}
	}
	if tombstoned {
		detail["tombstone_removed"] = true
	}
	if undescribed {
		detail["undescribed"] = true
	}
	if lost && !restore {
		detail["lost"] = true
	}
	if in.yank != nil {
		detail["inherited_state"] = in.yank.State
	}
	if in.hold != nil {
		detail["inherited_hold"] = in.hold.Reason
	}
	// Step 5: no publish without its record. An upload whose record cannot
	// be written is refused before anything is committed.
	if err := s.d.Audit.Audit(ctx, u.Caller, action, repo, u.Key, audit.ResultOK, detail); err != nil {
		s.uploads.Inc(repo, resultFailed)
		return nil, fmt.Errorf("%w: %w", ErrUnaudited, err)
	}
	// The record is written: the tags' records and the commit go through
	// even if the client has gone in the meantime, which it will see as a
	// retry refused or identical (Plan R ruling R38): a client that leaves
	// is no audit log that cannot be written.
	cctx := context.WithoutCancel(ctx)
	// So is each tag's, before anything is committed: a tag whose record
	// cannot be written stops the publish, and the publish record is
	// followed by the one that says it did not happen, naming the tags
	// whose records were written (Plan R ruling R39): the log never shows a
	// tag moved to a version that does not exist without the record that
	// says the version was not published.
	if n, err := s.auditTags(cctx, u.Caller, repo, u.Package, tags); err != nil {
		s.uploads.Inc(repo, resultFailed)
		fd := map[string]any{"sha256": staged.SHA256, "error": err.Error()}
		if n > 0 {
			fd["tags"] = tagNames(tags[:n])
		}
		if aerr := s.d.Audit.Audit(cctx, u.Caller, audit.ActionPublishFailed, repo, u.Key, audit.ResultFailed, fd); aerr != nil {
			s.log.Warn("publish.failed could not be audited", "repo", repo, "key", u.Key, "err", aerr)
		}
		return nil, err
	}

	committed = true // CommitStaged owns tmp from here, and removes it on failure
	err = s.d.Engine.CommitStaged(cctx, id, tmp, m)
	// The pages of the package are rendered again, after the commit and
	// under its lock (Plan Q ruling Q12); a commit that failed half way can
	// have changed what they show too.
	s.gens.bump(repo, u.Package)
	if err != nil {
		result := resultFailed
		if errors.Is(err, syscall.ENOSPC) {
			result, err = resultNoSpace, fmt.Errorf("%w: %w", ErrNoSpace, err)
			s.d.Engine.SetLowDisk(true)
			s.setFull(repo, true)
		}
		s.uploads.Inc(repo, result)
		// Best effort: the publish record says what was attempted, and this
		// one that it did not happen (hosted spec §6.1).
		fd := map[string]any{"sha256": staged.SHA256, "error": err.Error()}
		if len(tags) > 0 {
			fd["tags"] = tagNames(tags)
		}
		if aerr := s.d.Audit.Audit(cctx, u.Caller, audit.ActionPublishFailed, repo, u.Key, audit.ResultFailed, fd); aerr != nil {
			s.log.Warn("publish.failed could not be audited", "repo", repo, "key", u.Key, "err", aerr)
		}
		return nil, fmt.Errorf("hosted: commit %s: %w", id, err)
	}
	if tombstoned {
		// The key is in use again (overwrite: true). A tombstone left behind
		// by a failure here blocks nothing under overwrite, so it is logged.
		if err := s.d.Store.DeleteRecord(cctx, store.TombstoneKey(repo, u.Key)); err != nil {
			s.log.Warn("tombstone not removed after a publish over it", "repo", repo, "key", u.Key, "err", err)
		} else {
			// A tombstone row left behind is stale: the resync removes it
			// (Plan Q final review I2).
			s.d.Engine.HostedIndexFailed("delete tombstone", id, s.d.Index.DeleteTombstone(repo, u.Key))
		}
	}
	s.setFull(repo, false)
	s.uploads.Inc(repo, resultPublished)
	// The tags land with the version, under its lock (Plan R ruling R9). A
	// crash before them leaves a version without its tags, which loses
	// nothing: a packument's latest falls back to the highest version.
	if err := s.applyTagsLocked(cctx, u.Caller, u.Repo, pointerKind(u.Repo.Format), u.Package, tags); err != nil {
		return m, fmt.Errorf("%w: %w", ErrPointerNotSet, err)
	}
	return m, nil
}

// packageBound is the most a package of a format holds (Plan R ruling R34):
// its versions, and the bytes of their summaries.
type packageBound struct {
	versions     int
	summaryBytes int64
}

// npmPackageBound is an npm package's: 10,000 versions, as many as a
// packument lists, and 64 MiB of summaries, the npm format's largest
// packument (its maxDocument). A variable, for the tests.
var npmPackageBound = packageBound{versions: maxProjectFiles, summaryBytes: 64 << 20}

// packageBoundOf is the bound of a format's packages; false for a format
// whose packages are not bounded so (raw, pypi).
func packageBoundOf(format string) (packageBound, bool) {
	if format == config.FormatNPM {
		return npmPackageBound, true
	}
	return packageBound{}, false
}

// summaryBound is the largest record summary of a format (Plan R ruling
// R5): npm's render slice, or the 1 KiB of every other.
func summaryBound(format string) int {
	if format == config.FormatNPM {
		return store.MaxRecordSummaryNPM
	}
	if format == config.FormatOCI {
		return store.MaxRecordSummaryOCI
	}
	return store.MaxRecordSummary
}

// stageWriter is where stage writes the staged file's bytes: the file
// itself. Tests replace it to make a write fail as a full disk does.
var stageWriter = func(f *os.File) io.Writer { return f }

// stage copies body to a temporary file of the store, hashing it, and cuts it
// past limit bytes (hosted spec §6.1 steps 2 and 3). length is the declared
// Content-Length, -1 when unknown; a body that ends before it is ErrBody.
func (s *Service) stage(body io.Reader, length, limit int64) (*os.File, Staged, error) {
	tmp, err := s.d.Store.TempFile()
	if err != nil {
		if errors.Is(err, syscall.ENOSPC) {
			s.d.Engine.SetLowDisk(true)
			return nil, Staged{}, fmt.Errorf("%w: %w", ErrNoSpace, err)
		}
		return nil, Staged{}, fmt.Errorf("hosted: %w", err)
	}
	h := sha256.New()
	n, err := copyStaged(io.MultiWriter(stageWriter(tmp), h), io.LimitReader(body, limit+1))
	switch {
	case err != nil && errors.Is(err, errWrite) && errors.Is(err, syscall.ENOSPC):
		s.d.Engine.SetLowDisk(true)
		err = fmt.Errorf("%w: %w", ErrNoSpace, err)
	case err != nil && errors.Is(err, errWrite):
		err = fmt.Errorf("hosted: staging: %w", err)
	case err != nil:
		err = fmt.Errorf("%w: %w", ErrBody, err)
	case n > limit:
		err = ErrTooLarge
	case length >= 0 && n != length:
		err = fmt.Errorf("%w: %d bytes of the %d announced", ErrBody, n, length)
	}
	if err != nil {
		store.Discard(tmp)
		return nil, Staged{}, err
	}
	return tmp, Staged{SHA256: hex.EncodeToString(h.Sum(nil)), Size: n, Path: tmp.Name()}, nil
}

// errWrite marks a failure of the staged file's side of the copy, which is
// the disk's fault, not the client's.
var errWrite = errors.New("write")

// copyStaged is io.Copy that tells a failed write from a failed read.
func copyStaged(dst io.Writer, src io.Reader) (int64, error) {
	buf := make([]byte, 64<<10)
	var n int64
	for {
		nr, rerr := src.Read(buf)
		if nr > 0 {
			nw, werr := dst.Write(buf[:nr])
			n += int64(nw)
			if werr == nil && nw != nr {
				werr = io.ErrShortWrite
			}
			if werr != nil {
				return n, fmt.Errorf("%w: %w", errWrite, werr)
			}
		}
		if rerr == io.EOF {
			return n, nil
		}
		if rerr != nil {
			return n, rerr
		}
	}
}

// tombstoneRoom checks that the tombstone of a key could be written: nil,
// ErrTombstoneConflict, or the error of a store that could not look.
func (s *Service) tombstoneRoom(ctx context.Context, repo, key string) error {
	if s.noTombstones(repo) {
		return nil // no tombstone is ever written (Plan S ruling S2)
	}
	switch err := s.d.Store.RecordConflict(ctx, store.TombstoneKey(repo, key)); {
	case errors.Is(err, store.ErrConflict):
		return fmt.Errorf("%w: %s", ErrTombstoneConflict, key)
	case err != nil:
		return fmt.Errorf("hosted: tombstone of %s/%s: %w", repo, key, err)
	}
	return nil
}

// Tombstoned reports whether a key of a hosted repo was deleted and its
// tombstone stands (hosted spec §9.3). It reads the record file, which is the
// truth, never the index (a directory of other tombstones at its path is no
// tombstone, review I3): an index write can fail or be behind a rebuild, and
// a name freed by mistake is a republished release.
func (s *Service) Tombstoned(ctx context.Context, repo, key string) (bool, error) {
	if _, err := hostedID(repo, key); err != nil {
		return false, err
	}
	if s.noTombstones(repo) {
		return false, nil // content-addressed: none stands (Plan S ruling S2)
	}
	_, err := s.d.Store.GetRecord(ctx, store.TombstoneKey(repo, key))
	switch {
	case err == nil:
		return true, nil
	case errors.Is(err, store.ErrNotFound):
		return false, nil
	}
	return false, fmt.Errorf("hosted: tombstone of %s/%s: %w", repo, key, err)
}

// PackageFullError is a publish refused because its package holds the most
// a package of its format may (Plan R ruling R34): Versions when it has as
// many versions as it may (Limit), else its summaries would pass Limit
// bytes. It is ErrPackageFull.
type PackageFullError struct {
	Package  string
	Versions bool
	Limit    int64
}

func (e *PackageFullError) Error() string {
	if e.Versions {
		return fmt.Sprintf("hosted: the package %s has %d versions, the most a hosted package of its format holds", e.Package, e.Limit)
	}
	return fmt.Sprintf("hosted: the metadata of the package %s would pass %d MiB, the most a hosted package of its format holds",
		e.Package, e.Limit>>20)
}

func (e *PackageFullError) Unwrap() error { return ErrPackageFull }

// noTombstones reports whether the keys of a hosted repo are content
// addressed, and so leave no tombstone (hosted spec §9.3, Plan S ruling S2):
// an OCI digest names its bytes, and the same bytes pushed again after a
// delete, a BuildKit cache's layer or a re-pushed image, are the same object.
// Its deletes write none, and its publishes read none: a per-format
// property, not Overwrite, which audits an overwrite and removes a
// tombstone.
func (s *Service) noTombstones(repo string) bool {
	r := s.d.Config.Repo(repo)
	return r != nil && r.Format == config.FormatOCI
}
