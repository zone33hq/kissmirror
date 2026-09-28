// Package hosted is the engine side of hosted repositories (hosted spec §5,
// §6, §9): the upload pipeline (stage, check, audit, commit), deletes and
// their tombstones, and the disk check of uploads. Formats reach it through
// format.Deps.Hosted and never see the store, the index or the engine's
// primitives; this package may use all three (Plan P ruling R15).
//
// Every write follows two rules. No publish or delete happens without its
// audit record, written first: a record that cannot be written stops the
// change (fail closed, auth spec §8.4). And every write of one package holds
// the package lock, taken before any object lock (cache.Engine.PackageLock).
package hosted

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/jonhicks/kissmirror/internal/audit"
	"github.com/jonhicks/kissmirror/internal/auth"
	"github.com/jonhicks/kissmirror/internal/authz"
	"github.com/jonhicks/kissmirror/internal/cache"
	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/index"
	"github.com/jonhicks/kissmirror/internal/metrics"
	"github.com/jonhicks/kissmirror/internal/store"
)

// Errors of the hosted operations. The formats map them to statuses: 409 for
// ErrExists, ErrTombstone, ErrTombstoneConflict and ErrUnreadable, 200 for ErrIdentical, 405 for ErrReadOnly, 413
// for ErrTooLarge, 507 for ErrNoSpace, 503 for ErrUnaudited, 400 for ErrBody,
// 404 for ErrNotFound. Plan R adds 403 for ErrForbidden, 400 for ErrLatest
// (an ErrInvalid) and ErrNotDeprecated, and npm's own texts: 403 for a
// version published before (ErrExists, ErrTombstone, a *SameFileError),
// never 404 in an unpublish, and ErrPointerNotSet for a version published
// without its tag (pointers.go).
var (
	ErrExists = errors.New("hosted: already exists")
	// ErrUndescribed is an upload over an object that does not match its
	// sidecar (an interrupted write, a copy that lost its times) in a repo
	// that does not allow overwriting (Plan P ruling R25). It wraps
	// ErrExists: it is a conflict with what is stored.
	ErrUndescribed = fmt.Errorf("%w: the stored object does not match its sidecar", ErrExists)
	ErrIdentical   = errors.New("hosted: identical to what is stored")
	ErrTombstone   = errors.New("hosted: the name was used before and deleted")
	ErrReadOnly    = errors.New("hosted: the repo is read-only")
	ErrTooLarge    = errors.New("hosted: larger than max_upload")
	ErrNoSpace     = errors.New("hosted: not enough disk space")
	// ErrUnaudited is a change refused because its audit record could not
	// be written (hosted spec §6.1 step 5). It wraps the Auditor's error as
	// well, authz.ErrAuditUnavailable for the real one.
	ErrUnaudited = errors.New("hosted: the audit record could not be written, so nothing was changed")
	// ErrPackageFull is a publish refused because its package holds the most
	// a package of its format may (Plan R ruling R34): a *PackageFullError.
	ErrPackageFull = errors.New("hosted: the package is full")
	// ErrBody is an upload whose body could not be read whole: the client
	// went away, stalled past UploadIdle, or sent fewer bytes than its
	// Content-Length.
	ErrBody = errors.New("hosted: the upload body could not be read")
	// ErrNotFound is a delete of a key that holds nothing.
	ErrNotFound = errors.New("hosted: not found")
	// ErrIndexNotReady is a listing, a page, a check or a unit operation
	// asked for while the index is being built, or while its hosted part is
	// stale after a failed write (Plan Q final review I2): each reads the
	// hosted rows or tombstones (hosted spec §8.1, §15).
	ErrIndexNotReady = errors.New("hosted: the index is not ready")
	// ErrUnreadable is a change of a hosted key whose sidecar is there but
	// cannot be read, or names another object (Plan P re-review N1): what
	// was published there cannot be told, so nothing replaces or deletes
	// it, whatever the repo allows, and a hold on it can be neither set nor
	// lifted. The operations return it as an *UnreadableError, which says
	// what to do: 409.
	ErrUnreadable = errors.New("hosted: the sidecar is unreadable")
	// ErrLost is an upload of other bytes over a hosted object whose bytes
	// are gone and whose sidecar stands (review I4), in a repo that does
	// not allow overwriting: the sidecar is the evidence of what was
	// published, and only those bytes, a restore, may take the key again,
	// or the operator accepting the loss. It wraps ErrExists: 409.
	ErrLost = fmt.Errorf("%w: the stored object is lost and its sidecar names other bytes", ErrExists)
	// ErrTombstoneConflict is a publish or a delete of a key whose
	// tombstone's record would collide with another key's, "a" and
	// "a.json/b" (review I3): the delete could never leave its tombstone,
	// so neither happens. It wraps store.ErrConflict: 409.
	ErrTombstoneConflict = fmt.Errorf("%w: its tombstone would collide with the tombstone of another path", store.ErrConflict)
	// ErrForbidden is a request whose caller lacks the level it needs, which
	// a format checks with RequireLevel when the request needs more than its
	// method did at the front door (Plan R ruling R12): 403.
	ErrForbidden = errors.New("hosted: the caller lacks the right this needs")
	// ErrInternal is a format's mistake, never the client's: an upload
	// whose package is not its key's (Plan Q ruling Q3), a Check that calls
	// an upload identical when nothing described is stored (Plan P
	// carry-over a). Nothing is changed; the formats answer 500.
	ErrInternal = errors.New("hosted: internal error")
)

// UnreadableError is the ErrUnreadable of one key, in the words a client and
// an admin are told.
type UnreadableError struct {
	Key string
}

func (e *UnreadableError) Error() string {
	return "hosted: " + e.Key + ": its sidecar is unreadable: restore it from a backup, or ask an admin (kissmirror admin reconcile)"
}

func (e *UnreadableError) Unwrap() error { return ErrUnreadable }

// UploadIdle is the longest an upload's body may stall between two reads
// (Plan P ruling R8). The server's ReadTimeout bounds every other request's
// whole read; an upload replaces it with this rolling deadline (IdleBody), so
// that a large file on a slow link is never cut while it keeps arriving.
const UploadIdle = 60 * time.Second

// Index is what the hosted package reads from and writes to the index.
// *index.Late implements it. Writes follow the record files, which are the
// truth: an index write that fails is logged, never an error of the
// operation.
type Index interface {
	Ready() bool
	// HostedStale says that a write about a hosted object failed since the
	// last hosted resync (Plan Q final review I2): what reads the hosted
	// rows waits for it to be false, as it waits for Ready. MarkHostedStale
	// sets it, and Resync reads HostedStaleMarks before its walk and hands
	// them to ClearHostedStale after.
	HostedStale() bool
	MarkHostedStale() error
	HostedStaleMarks() uint64
	ClearHostedStale(marks uint64) (bool, error)
	// Delete removes a hosted row the resync found without its sidecar.
	Delete(repo, upstream, key string) error
	HostedRows(repo, afterKey string, limit int) ([]index.Row, error)
	// HostedRowsBare is HostedRows without the summaries (a Summary is "{}"
	// for a JSON object, "" otherwise), and HostedPackageSize counts one
	// package's rows and their summaries' bytes: what the checks that read
	// only keys, versions and states read, and what a publish is held to
	// (Plan R ruling R34).
	HostedRowsBare(repo, afterKey string, limit int) ([]index.Row, error)
	HostedPackageSize(repo, prefix string) (rows int, summaryBytes int64, err error)
	// HostedRowsContaining is HostedRows of a prefix whose summaries hold a
	// substring: the candidates of the referrers API (Plan S ruling S82).
	HostedRowsContaining(repo, prefix, needle, afterKey string, limit int) ([]index.Row, error)
	// HostedNames are the distinct names of a prefix's rows, a page at a
	// time: the images _catalog lists (Plan S ruling S95).
	HostedNames(repo, prefix, afterName string, limit int) ([]string, error)
	// Get is one row, for a unit source's lookup of one unit by its name.
	Get(repo, upstream, key string) (index.Row, bool, error)
	PutTombstone(t index.Tombstone) error
	DeleteTombstone(repo, key string) error
	// Tombstones are a repo's tombstones in key order, which a publish
	// reads for a deleted file of the same identity (Plan Q ruling Q28).
	Tombstones(repo, afterKey string, limit int) ([]index.Tombstone, error)
	// Builds counts the index rebuilds that finished: each can add rows
	// without a change of their package, so the pages' generations add it
	// (Plan Q ruling Q35).
	Builds() uint64
	// Pointers and DeletePointer are the tags and dist-tags reconcile
	// judges and accept-missing removes (hosted spec §11).
	Pointers(repo, kind, scope string) ([]index.Pointer, error)
	// PackagePointers are at most limit pointers of one package, by name:
	// what a page, a _rev, a tag change and retention read, bounded (Plan
	// R final review I1).
	PackagePointers(repo, kind, scope string, limit int) ([]index.Pointer, error)
	DeletePointer(repo, kind, scope, name string) error
	// PutPointer writes a pointer the resync found in records/, or that
	// SetPointer set.
	PutPointer(p index.Pointer) error
	// PointersTo are the pointers of one kind whose target is a version or
	// a digest, any scope's: the dist-tags that protect a version from
	// retention (hosted spec §9.2, Plan R ruling R13).
	PointersTo(repo, kind, target string) ([]index.Pointer, error)
}

// Auditor writes one audit record of a hosted action (Plan P design §5.1):
// *authz.Service implements it. It is fail closed: an error means nothing was
// recorded, and the caller makes no change.
type Auditor interface {
	Audit(ctx context.Context, c authz.Caller, action, repo, key, result string, detail map[string]any) error
}

// Rights says what a principal may do on a repo: *authz.Service implements
// it. A format asks it, through Service.Allowed and RequireLevel, for a
// request that needs more than its method did at the front door (Plan R
// ruling R12): npm's unpublish is a PUT that removes a version.
type Rights interface {
	Allowed(p auth.Principal, repo string, lvl auth.Level) bool
}

var _ Rights = (*authz.Service)(nil)

// Store is the store with its records/ tree (hosted spec §5.1).
type Store interface {
	store.Store
	store.Records
	// RecordConflict says whether a record of that key could not be
	// written because a directory of other records is where it goes, or a
	// record file where a directory of its path goes (ErrConflict): a
	// publish or a delete whose tombstone could never be written is refused
	// before it is audited (review I3). *store.FS implements it; a store of
	// keys without directories has no conflict to report.
	RecordConflict(ctx context.Context, key string) error
	// Sidecar returns the sidecar of an ID whether its object is there or
	// not (store.ErrNotFound when there is none, store.ErrUnreadable when it
	// cannot be read): a lost original is told from a free key by it
	// (review I4).
	Sidecar(ctx context.Context, id store.ID) (*store.Meta, error)
	// HasObject reports whether a file is at an ID's object path, whatever
	// its sidecar says: what accept-missing takes for lost is only what is
	// not there (Plan P re-review N2).
	HasObject(ctx context.Context, id store.ID) (bool, error)
	// HashObject returns the sha256 and the time of the file at an ID's
	// object path, whatever its sidecar says: reconcile finishes the delete
	// of bytes that have neither sidecar nor row only when the tombstone
	// names them (Plan P final review I1).
	HashObject(ctx context.Context, id store.ID) (string, time.Time, error)
	// WalkHosted is Walk over the hosted repos' objects only: what the
	// hosted resync reads (Plan Q final review I2).
	WalkHosted(ctx context.Context, fn func(*store.Meta) error) error
	// WalkHostedSidecars is every sidecar of a repo's hosted keys under a
	// directory, its object there or not, and stops at one it cannot read:
	// what a hosted oci repo's blob collection marks from (Plan S ruling
	// S80).
	WalkHostedSidecars(ctx context.Context, repo, dir string, fn func(*store.Meta) error) error
	// WalkHostedObjects is the key and the time of every file of a repo's
	// hosted keys under a directory, its sidecar there or not, and stops at
	// a directory it cannot list: the blob collection finds a manifest
	// whose sidecar is lost by it (Plan S final review I2).
	WalkHostedObjects(ctx context.Context, repo, dir string, fn func(key string, mod time.Time) error) error
	// PointerNames are the names of a scope's pointers in records/, at most
	// limit+1: an image's tags read from the truth (Plan S rulings S81,
	// S84).
	PointerNames(ctx context.Context, repo, kind, scope string, limit int) ([]string, error)
}

// Deps is what the service is built from. Events, Metrics, Logger, Now,
// Cleanup and Rights can be nil.
type Deps struct {
	Config  *config.Config
	Store   Store
	Index   Index
	Engine  *cache.Engine
	Audit   Auditor
	Events  *metrics.Events
	Metrics *metrics.Registry
	Logger  *slog.Logger
	Now     func() time.Time
	// Cleanup runs a cleanup pass for a full disk (workers.TryCleanup with
	// ReasonDisk), which evicts proxy objects only: CanStore asks it before
	// it refuses an upload (Plan P ruling R22). It must not wait for a pass
	// already running (review I5): it fails at once instead.
	Cleanup func(ctx context.Context) error
	// Rights is who may do what; nil takes Audit when it answers it too, as
	// *authz.Service does, and else allows nothing more than the front
	// door did (Service.Allowed is false).
	Rights Rights
}

// Service is the hosted repositories' engine side.
type Service struct {
	d       Deps
	log     *slog.Logger
	now     func() time.Time
	uploads *metrics.Counter
	// retained counts the units retention deleted, by repo (hosted spec
	// §9.4): kissmirror_retention_deleted_units_total.
	retained *metrics.Counter

	// cleaning is held by the CanStore that runs a cleanup, which runs at
	// most once per cleanupEvery; lastClean, under it, is when the last one
	// started. A channel, so that a waiter can give up (cleanupWait).
	cleaning  chan struct{}
	lastClean time.Time

	// full says, per hosted repo, that its last upload was refused for want
	// of space: the dashboard event is raised when that changes, never per
	// upload. The map holds configured repos only.
	fullMu sync.Mutex
	full   map[string]bool

	// targets are the pointer checks by format (reconcile.go): none for
	// raw, one each for the formats with tags and dist-tags.
	targets map[string]PointerTarget

	// gens are the pages' change counters (pages.go, Plan Q ruling Q12).
	gens *generations

	// resyncing is held by the hosted resync that runs (resync.go): one at
	// a time.
	resyncing sync.Mutex

	// latestOf are the formats' LatestOf (npm.go), registered as they are
	// built, read by a delete under its package lock.
	latestMu sync.RWMutex
	latestOf map[string]LatestOf

	// overTags are the packages, "<repo>\x00<package>", found holding more
	// than maxPackageTags dist-tags, each logged once (Plan R final review
	// I1).
	overTags sync.Map
	// ociUp are the open blob upload sessions of the hosted oci repos
	// (oci_upload.go, Plan S ruling S4).
	ociUp ociUploads
}

// The results of kissmirror_hosted_uploads_total.
const (
	resultPublished = "published"
	resultIdentical = "identical"
	resultRefused   = "refused"
	resultFailed    = "failed"
	resultTooLarge  = "too_large"
	resultNoSpace   = "no_space"
)

var uploadResults = []string{resultPublished, resultIdentical, resultRefused, resultFailed, resultTooLarge, resultNoSpace}

// cleanupEvery is how often CanStore may run a cleanup pass (ruling R22).
const cleanupEvery = time.Minute

// New builds the service.
func New(d Deps) (*Service, error) {
	if d.Config == nil || d.Store == nil || d.Index == nil || d.Engine == nil || d.Audit == nil {
		return nil, errors.New("hosted: Config, Store, Index, Engine and Audit are required")
	}
	if d.Logger == nil {
		d.Logger = slog.New(slog.DiscardHandler)
	}
	if d.Now == nil {
		d.Now = time.Now
	}
	if d.Events == nil {
		d.Events = metrics.NewEvents()
	}
	if d.Metrics == nil {
		d.Metrics = metrics.NewRegistry()
	}
	if r, ok := d.Audit.(Rights); ok && d.Rights == nil {
		d.Rights = r
	}
	s := &Service{d: d, log: d.Logger, now: d.Now, full: map[string]bool{}, targets: map[string]PointerTarget{},
		cleaning: make(chan struct{}, 1), gens: newGenerations(d.Config), latestOf: map[string]LatestOf{}}
	s.targets[config.FormatNPM] = s.npmTarget
	s.targets[config.FormatOCI] = s.ociTarget
	s.uploads = d.Metrics.Counter("kissmirror_hosted_uploads_total", "Uploads to hosted repos, by result.", "repo", "result")
	s.retained = d.Metrics.Counter("kissmirror_retention_deleted_units_total",
		"Units of hosted repos deleted by retention, by repo.", "repo")
	// Every hosted repo has its series from the start, so that a dashboard
	// draws them before the first upload.
	for _, repo := range d.Config.Repos {
		if repo.Hosted() {
			for _, r := range uploadResults {
				s.uploads.Add(0, repo.Name, r)
			}
			s.retained.Add(0, repo.Name)
		}
	}
	return s, nil
}

// hostedRepo checks that repo is a configured hosted repo.
func (s *Service) hostedRepo(repo *config.Repo) error {
	if repo == nil || !repo.Hosted() {
		return errors.New("hosted: not a hosted repo")
	}
	return nil
}

// publisher is who makes a change, as a record and a tombstone name them.
func publisher(c authz.Caller) store.Publisher {
	return store.Publisher{Actor: c.Principal.Name, Token: c.Principal.TokenID, IP: c.IP}
}

// PackageOf is the package of a key of a hosted repo: the name of the
// package lock every write of the key holds (Plan P ruling R14), and the
// package its record names. Each format has its own; a raw file is its own
// package (review M7), so that the uploads of one directory never wait for
// each other and only two of one path are serialised. keep_last's group of
// raw is still the directory (rawUnits). A PyPI file's package is its
// project, the segment of files/<project>/<file> as the key writes it (Plan
// Q ruling Q3): the pypi format normalises the project before it writes the
// key, and this reads it back unchanged. An npm tarball's package is its
// name, the part of <name>/-/<file> before "/-/", a scope kept (@corp/lib,
// Plan R ruling R1): the scope of its dist-tags, whose lock reconcile takes
// too. A key of no project or package is its own package. The later formats
// add their case, one line each.
func PackageOf(repo *config.Repo, key string) string {
	switch repo.Format {
	case config.FormatPyPI:
		if project, ok := pypiProject(key); ok {
			return project
		}
		return key
	case config.FormatNPM:
		if pkg, ok := npmPackage(key); ok {
			return pkg
		}
		return key
	case config.FormatOCI:
		return ociPackage(key)
	default: // raw
		return key
	}
}

// packagePrefix is the prefix every key of one package of a hosted repo
// starts with, and false for a format of no packages (raw) or a name that is
// no package of its format: files/<project>/ for pypi, <name>/-/ for npm.
func packagePrefix(repo *config.Repo, pkg string) (string, bool) {
	switch repo.Format {
	case config.FormatPyPI:
		if pkg == "" || strings.Contains(pkg, "/") {
			return "", false
		}
		return pypiFiles + pkg + "/", true
	case config.FormatNPM:
		if !npmPackageName(pkg) {
			return "", false
		}
		return pkg + npmSep, true
	case config.FormatOCI:
		if !validOCIImage(pkg) {
			return "", false
		}
		return ociManifests + pkg + ociSep, true
	}
	return "", false
}

// hostedID is the store ID of a key of a hosted repo, validated.
func hostedID(repo, key string) (store.ID, error) {
	id := store.ID{Repo: repo, Upstream: store.HostedUpstream, Key: key}
	if err := id.Validate(); err != nil {
		return store.ID{}, fmt.Errorf("hosted: %w", err)
	}
	return id, nil
}

// IndexReady reports whether the hosted rows and tombstones of the index
// describe the store: the index is ready, and no hosted write failed since
// the last hosted resync (Plan Q final review I2). Every check, listing,
// page and unit operation that reads them answers ErrIndexNotReady
// otherwise, and a format asks it before it serves a cached page.
func (s *Service) IndexReady() bool {
	return s.d.Index.Ready() && !s.d.Index.HostedStale()
}

// List returns up to limit objects of a hosted repo ordered by key, after
// afterKey: what a hosted listing renders (hosted spec §8.1). It answers
// ErrIndexNotReady while the index is being built or its hosted part is
// stale, rather than a listing that looks empty or wrong.
func (s *Service) List(repo string, afterKey string, limit int) ([]index.Row, error) {
	if !s.IndexReady() {
		return nil, ErrIndexNotReady
	}
	return s.d.Index.HostedRows(repo, afterKey, limit)
}

// Allowed reports whether a caller holds a level on a repo (Plan R ruling
// R12): what a format asks before it serves a request at a level above its
// method's. Without Rights, nothing is allowed.
func (s *Service) Allowed(c authz.Caller, repo string, lvl auth.Level) bool {
	return s.d.Rights != nil && s.d.Rights.Allowed(c.Principal, repo, lvl)
}

// RequireLevel checks that a caller holds a level on a hosted repo, and
// refuses the request otherwise, audited as refused under action and key
// with the level it needed (Plan R ruling R12): npm's unpublish is a PUT,
// which the front door admitted at the write level, that removes a version,
// which needs delete (hosted spec §7.1). The refusal is ErrForbidden: 403.
func (s *Service) RequireLevel(ctx context.Context, c authz.Caller, repo *config.Repo, lvl auth.Level, action, key string) error {
	if err := s.hostedRepo(repo); err != nil {
		return err
	}
	if s.Allowed(c, repo.Name, lvl) {
		return nil
	}
	s.auditRefused(ctx, c, action, repo.Name, clip(key, maxRefusedName), map[string]any{"reason": lvl.String() + " needed"})
	return fmt.Errorf("%w: %s may not %s in repo %s (%s needed)", ErrForbidden, c.Principal.Name, lvl.String(), repo.Name, lvl.String())
}

// auditRefused records a refused write, best effort: the write is refused
// whether the record is written or not, so its failure is only logged.
func (s *Service) auditRefused(ctx context.Context, c authz.Caller, action, repo, key string, detail map[string]any) {
	if err := s.d.Audit.Audit(context.WithoutCancel(ctx), c, action, repo, key, audit.ResultRefused, detail); err != nil {
		s.log.Warn("a refused write could not be audited", "repo", repo, "key", key, "action", action, "err", err)
	}
}

// setFull records whether a repo's uploads are refused for want of space,
// and raises the event when that changes (hosted spec §6.2).
func (s *Service) setFull(repo string, full bool) {
	s.fullMu.Lock()
	was := s.full[repo]
	if was != full {
		if full {
			s.full[repo] = true
		} else {
			delete(s.full, repo)
		}
	}
	s.fullMu.Unlock()
	switch {
	case full && !was:
		s.d.Events.Add(metrics.Event{Time: s.now(), Level: "warn", Repo: repo,
			Message: "uploads are refused: the disk is full and cleanup freed nothing (507); reads continue"})
	case !full && was:
		s.d.Events.Add(metrics.Event{Time: s.now(), Level: "info", Repo: repo, Message: "uploads are accepted again"})
	}
}
