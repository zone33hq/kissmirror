package hosted

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jonhicks/kissmirror/internal/audit"
	"github.com/jonhicks/kissmirror/internal/authz"
	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/index"
	"github.com/jonhicks/kissmirror/internal/store"
)

// Pointers (hosted spec §5.1, Plan R ruling R9): npm's dist-tags, and OCI's
// tags in its plan. A pointer is a record, records/<repo>/<kind>/<package>/
// <name>.json, the truth, and a row of the index's pointers table, what a
// page and retention read. Every change of one is made under its package's
// lock, the lock of the versions it points to: its audit record first, fail
// closed (tag.set or tag.delete, with the old and the new target), then its
// record with the commit protocol, then its row (a failed index write marks
// the hosted part stale, for the resync), then the package's generation.

var (
	// ErrLatest is a removal of npm's latest dist-tag (Plan R ruling R9):
	// npm installs a bare name from it, so it is only moved. It is
	// ErrInvalid: 400.
	ErrLatest = fmt.Errorf("%w: the latest dist-tag cannot be removed, only moved to another version", ErrInvalid)
	// ErrPointerNotSet is a publish whose version was committed and one of
	// whose tags could not be written after it (Plan R ruling R9): the
	// version is published, and Publish returns its sidecar with this
	// error; the tag is not set, and the client sets it again (npm
	// dist-tag add).
	ErrPointerNotSet = errors.New("hosted: the version was published, and its dist-tag could not be set")
	// ErrTagged is a retention delete of a version that a dist-tag points
	// to (hosted spec §9.2): a tag moved onto it since the plan protects
	// it, as a hold does.
	ErrTagged = errors.New("hosted: a dist-tag points to the version")
	// ErrTooManyTags is a new tag of a package that holds maxPackageTags
	// already (Plan R final review I1). It is ErrInvalid: 400.
	ErrTooManyTags = fmt.Errorf("%w: too many tags", ErrInvalid)
)

// maxPackageTags is the most dist-tags a package holds (Plan R final review
// I1): a new one past it is refused, and the reads of one package's tags,
// which every packument, _rev and delete of the package make, are bounded
// by it. npm documents no bound; real packages have a handful, and without
// one a write token could grow a package's packument past what a page
// renders, which retention cannot help. A variable, so that tests can lower
// it.
var maxPackageTags = 1000

// TooManyTagsError is a new tag refused because its package holds
// maxPackageTags (Plan R final review I1): its message is what npm prints.
// It is ErrTooManyTags, which is ErrInvalid.
type TooManyTagsError struct {
	Package string
	Limit   int
}

func (e *TooManyTagsError) Error() string {
	return fmt.Sprintf("hosted: %s has %d dist-tags, the most a hosted npm package holds: remove one first", e.Package, e.Limit)
}

func (e *TooManyTagsError) Unwrap() error { return ErrTooManyTags }

// pointerKind is the kind of the pointers of a format: npm's dist-tags, ""
// for a format without any. OCI's tags are added by its plan.
func pointerKind(format string) string {
	if format == config.FormatNPM {
		return store.RecordDistTags
	}
	if format == config.FormatOCI {
		return store.RecordTags
	}
	return ""
}

// maxPointerName is the longest pointer name: npm's bound on a tag, which is
// its bound on a name (Plan R ruling R9).
const maxPointerName = 214

// maxPointerTarget bounds a pointer's target, a version: the record's bound.
const maxPointerTarget = 256

// validPointerName reports whether name can name a pointer (Plan R ruling
// R9): 1 to 214 bytes of the characters encodeURIComponent leaves as they
// are (letters, digits and -_.!~*'()), so that the name is one segment of a
// URL, a record key and a file name, and not "." or "..". The format refuses
// what its clients refuse besides (a tag that is a SemVer range).
func validPointerName(name string) bool {
	if name == "" || len(name) > maxPointerName || name == "." || name == ".." {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		switch {
		case 'a' <= c && c <= 'z', 'A' <= c && c <= 'Z', isDigit(c):
		case c == '-' || c == '_' || c == '.' || c == '!' || c == '~' || c == '*' || c == '\'' || c == '(' || c == ')':
		default:
			return false
		}
	}
	return true
}

// validPointerTarget reports whether target can be a pointer's target.
func validPointerTarget(target string) bool {
	if target == "" || len(target) > maxPointerTarget {
		return false
	}
	for i := 0; i < len(target); i++ {
		if c := target[i]; c <= ' ' || c >= 0x7f || c == '/' {
			return false
		}
	}
	return true
}

// tagChange is one change of a pointer: old is "" when it is set anew, new
// "" when it is removed.
type tagChange struct {
	name, old, new string
}

// Pointers returns the pointers of one package of a hosted repo, ordered by
// name: npm's dist-tags, what a packument and `npm dist-tag ls` show (Plan R
// ruling R9). It reads the index, so it answers ErrIndexNotReady while the
// index is being built or its hosted part is stale; read the package's
// Generation first, as for Rows. A format without pointers, or a name that
// is no package of its format, is ErrInvalid. It reads at most
// maxPackageTags of them (Plan R final review I1): a package over the
// bound, which only records written before it can make, is given its first
// maxPackageTags by name, and logged once. An OCI image's tags are all
// given: npm's bound is not an image's (Plan S rulings S84, S120).
func (s *Service) Pointers(ctx context.Context, repo, pkg string) ([]index.Pointer, error) {
	r := s.d.Config.Repo(repo)
	if err := s.hostedRepo(r); err != nil {
		return nil, err
	}
	kind := pointerKind(r.Format)
	if kind == "" {
		return nil, fmt.Errorf("%w: %s is a %s repo, which has no tags", ErrInvalid, repo, r.Format)
	}
	prefix, ok := packagePrefix(r, pkg)
	if !ok {
		return nil, fmt.Errorf("%w: package %q", ErrInvalid, pkg)
	}
	if _, err := hostedID(repo, prefix+"x"); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !s.IndexReady() {
		return nil, ErrIndexNotReady
	}
	if kind == store.RecordTags {
		// An image's tags are not held to npm's dist-tag bound (Plan S
		// rulings S84, S120): an image holds at most maxOCIImageTags, which
		// its tag writes count in records/, and every one is given, as
		// tags/list gives them (OCITags).
		ps, err := s.d.Index.Pointers(repo, kind, pkg)
		if err != nil {
			return nil, fmt.Errorf("hosted: %w", err)
		}
		return ps, nil
	}
	ps, err := s.packagePointers(repo, kind, pkg)
	if err != nil {
		return nil, err
	}
	if len(ps) > maxPackageTags {
		if _, logged := s.overTags.LoadOrStore(repo+"\x00"+pkg, true); !logged {
			s.log.Warn("a hosted package has more dist-tags than a package holds: its first ones by name are served",
				"repo", repo, "package", pkg, "served", maxPackageTags)
		}
		ps = ps[:maxPackageTags]
	}
	return ps, nil
}

// packagePointers reads the pointers of one package from the index, ordered
// by name, at most maxPackageTags+1 of them (Plan R final review I1): one
// more than a package holds, so that a caller can tell a package over the
// bound. The caller checked the index is ready.
func (s *Service) packagePointers(repo, kind, pkg string) ([]index.Pointer, error) {
	ps, err := s.d.Index.PackagePointers(repo, kind, pkg, maxPackageTags+1)
	if err != nil {
		return nil, fmt.Errorf("hosted: %w", err)
	}
	return ps, nil
}

// tagRoom refuses adding new tags to a package that would then hold more
// than maxPackageTags (Plan R final review I1): a *TooManyTagsError. It
// reads the index, under the package's lock: ErrIndexNotReady while the
// index cannot answer. A tag moved, which is there already, adds nothing.
func (s *Service) tagRoom(repo, kind, pkg string, adding int) error {
	if adding == 0 {
		return nil
	}
	if !s.IndexReady() {
		return ErrIndexNotReady
	}
	ps, err := s.packagePointers(repo, kind, pkg)
	if err != nil {
		return err
	}
	if len(ps)+adding > maxPackageTags {
		return &TooManyTagsError{Package: pkg, Limit: maxPackageTags}
	}
	return nil
}

// SetPointer points a tag of a package of a hosted repo at a version (Plan R
// ruling R9): `npm dist-tag add`, at the write level. Under the package's
// lock the version must be there, a live tarball whose record names it (a
// deleted version is ErrNotFound), then the tag.set record is written with
// the old and the new target, fail closed (ErrUnaudited), then the pointer.
// A tag that already points there changes nothing, and nothing is audited.
// A read_only repo is ErrReadOnly; a name, a package or a version the
// pointer cannot carry is ErrInvalid; each refusal is audited.
func (s *Service) SetPointer(ctx context.Context, c authz.Caller, repo *config.Repo, pkg, name, target string) error {
	if err := s.hostedRepo(repo); err != nil {
		return err
	}
	if repo.Format == config.FormatOCI {
		return s.SetTag(ctx, c, repo, pkg, name, target) // Plan S rulings S7, S10
	}
	kind := pointerKind(repo.Format)
	if kind == "" {
		return fmt.Errorf("%w: %s is a %s repo, which has no tags", ErrInvalid, repo.Name, repo.Format)
	}
	refuse := func(reason string, err error) error {
		s.auditRefused(ctx, c, audit.ActionTagSet, repo.Name, clip(pkg, maxRefusedName), map[string]any{
			"reason": reason, "tag": clip(name, maxRefusedName), "new": clip(target, maxRefusedName)})
		return err
	}
	if err := s.checkPointer(repo, pkg, name); err != nil {
		return refuse("invalid", err)
	}
	if err := latestCase(kind, name); err != nil {
		return refuse("tag case", err)
	}
	if !validPointerTarget(target) {
		return refuse("invalid", fmt.Errorf("%w: version %.80q", ErrInvalid, target))
	}
	if repo.ReadOnly {
		return refuse("read_only", ErrReadOnly)
	}
	// The tags of the package are read from the index (Plan R ruling R37).
	if !s.IndexReady() {
		return refuse("index not ready", ErrIndexNotReady)
	}
	defer s.d.Engine.PackageLock(repo.Name, pkg)()
	// A version that is another's under ASCII case folding is none, read
	// from the index before the store, whose case-insensitive filesystem
	// would find the other's files (Plan R final review M4).
	switch folded, err := s.FoldedVersion(ctx, repo, NPMKey(pkg, target)); {
	case errors.Is(err, ErrIndexNotReady):
		return refuse("index not ready", err)
	case err != nil:
		return err
	case folded:
		return refuse("no such version", fmt.Errorf("%w: %s", ErrNotFound, NPMUnit(pkg, target)))
	}
	there, err := s.targets[repo.Format](ctx, repo, index.Pointer{Repo: repo.Name, Kind: kind, Scope: pkg, Name: name, Target: target})
	switch {
	case errors.Is(err, ErrUnreadable):
		return refuse("unreadable", err)
	case err != nil:
		return err
	case !there:
		return refuse("no such version", fmt.Errorf("%w: %s", ErrNotFound, NPMUnit(pkg, target)))
	}
	switch err := s.tagCaseClash(repo.Name, kind, pkg, name); {
	case errors.Is(err, ErrInvalid), errors.Is(err, ErrIndexNotReady):
		return refuse(refusalOf(err), err)
	case err != nil:
		return err
	}
	old, err := s.pointerTarget(ctx, repo.Name, kind, pkg, name)
	switch {
	case errors.Is(err, ErrInvalid):
		return refuse("tag case", err)
	case err != nil:
		return err
	}
	if old == target {
		return nil
	}
	// A new tag takes room, which a package has maxPackageTags of; a tag
	// moved takes none (Plan R final review I1).
	if old == "" {
		switch err := s.tagRoom(repo.Name, kind, pkg, 1); {
		case errors.Is(err, ErrTooManyTags), errors.Is(err, ErrIndexNotReady):
			return refuse(refusalOf(err), err)
		case err != nil:
			return err
		}
	}
	changes := []tagChange{{name: name, old: old, new: target}}
	if _, err := s.auditTags(ctx, c, repo.Name, pkg, changes); err != nil {
		return err
	}
	return s.applyTagsLocked(context.WithoutCancel(ctx), c, repo, kind, pkg, changes)
}

// DeletePointer removes a tag of a package of a hosted repo (Plan R ruling
// R9): `npm dist-tag rm`, at the write level. npm's latest is never removed
// (ErrLatest): it is moved. Under the package's lock the tag.delete record
// is written with the target it had, fail closed, then the pointer goes. A
// tag that is not there is ErrNotFound. A read_only repo is ErrReadOnly;
// each refusal but ErrNotFound is audited.
func (s *Service) DeletePointer(ctx context.Context, c authz.Caller, repo *config.Repo, pkg, name string) error {
	if err := s.hostedRepo(repo); err != nil {
		return err
	}
	if repo.Format == config.FormatOCI {
		return s.Untag(ctx, c, repo, pkg, name) // Plan S ruling S14
	}
	kind := pointerKind(repo.Format)
	if kind == "" {
		return fmt.Errorf("%w: %s is a %s repo, which has no tags", ErrInvalid, repo.Name, repo.Format)
	}
	refuse := func(reason string, err error) error {
		s.auditRefused(ctx, c, audit.ActionTagDelete, repo.Name, clip(pkg, maxRefusedName), map[string]any{
			"reason": reason, "tag": clip(name, maxRefusedName)})
		return err
	}
	if err := s.checkPointer(repo, pkg, name); err != nil {
		return refuse("invalid", err)
	}
	if kind == store.RecordDistTags && name == npmLatest {
		return refuse("latest", ErrLatest)
	}
	if repo.ReadOnly {
		return refuse("read_only", ErrReadOnly)
	}
	defer s.d.Engine.PackageLock(repo.Name, pkg)()
	old, err := s.pointerTarget(ctx, repo.Name, kind, pkg, name)
	switch {
	case errors.Is(err, ErrInvalid):
		return refuse("tag case", err)
	case err != nil:
		return err
	case old == "":
		return fmt.Errorf("%w: the tag %s of %s", ErrNotFound, name, pkg)
	}
	changes := []tagChange{{name: name, old: old}}
	if _, err := s.auditTags(ctx, c, repo.Name, pkg, changes); err != nil {
		return err
	}
	return s.applyTagsLocked(context.WithoutCancel(ctx), c, repo, kind, pkg, changes)
}

// checkPointer checks a pointer's package and name against its repo's
// format: ErrInvalid.
func (s *Service) checkPointer(repo *config.Repo, pkg, name string) error {
	prefix, ok := packagePrefix(repo, pkg)
	if !ok {
		return fmt.Errorf("%w: package %.220q", ErrInvalid, pkg)
	}
	if _, err := hostedID(repo.Name, prefix+"x"); err != nil {
		return fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	if !validPointerName(name) {
		return fmt.Errorf("%w: the tag %.220q (1 to %d letters, digits and -_.!~*'())", ErrInvalid, name, maxPointerName)
	}
	return nil
}

// pointerTarget reads the target of a pointer from its record, the truth:
// "" when there is none. A record that cannot be decoded is taken for none,
// and is replaced by the next change: a pointer is no original, it is
// rebuilt by the next `npm dist-tag add`. A record of another pointer is
// ErrInvalid (Plan R ruling R37): what a case-insensitive filesystem answers
// for LATEST is latest's record, which a change of LATEST must not replace
// or remove.
func (s *Service) pointerTarget(ctx context.Context, repo, kind, pkg, name string) (string, error) {
	doc, err := s.d.Store.GetRecord(ctx, store.PointerKey(repo, kind, pkg, name))
	switch {
	case errors.Is(err, store.ErrNotFound):
		return "", nil
	case err != nil:
		return "", fmt.Errorf("hosted: %s %s of %s: %w", kind, name, pkg, err)
	}
	p, err := store.DecodePointer(doc)
	if err != nil {
		s.log.Warn("a pointer record could not be decoded: it is taken for none", "repo", repo, "kind", kind, "package", pkg, "name", name, "err", err)
		return "", nil
	}
	if p.Name != name || p.Scope != pkg {
		return "", fmt.Errorf("%w: the tag %q of %s is stored where the tag %q of %s is (a case-insensitive filesystem keeps them as one)",
			ErrInvalid, name, pkg, p.Name, p.Scope)
	}
	return p.Target, nil
}

// tagCaseClash refuses a pointer name that differs from another pointer of
// the package only by ASCII case (Plan R ruling R37), as ErrInvalid: the
// index tells LATEST from latest, and a case-insensitive filesystem keeps
// one record for both, whose change would change the other's behind the
// index's back. It reads the index, under the package's lock:
// ErrIndexNotReady while the index cannot answer.
func (s *Service) tagCaseClash(repo, kind, pkg, name string) error {
	if !s.IndexReady() {
		return ErrIndexNotReady
	}
	ps, err := s.packagePointers(repo, kind, pkg)
	if err != nil {
		return err
	}
	for _, p := range ps {
		if p.Name != name && strings.EqualFold(p.Name, name) {
			return fmt.Errorf("%w: the tag %q differs only by case from the tag %q of %s, and a case-insensitive filesystem keeps them as one",
				ErrInvalid, name, p.Name, pkg)
		}
	}
	return nil
}

// latestCase refuses a dist-tag that is npm's latest under ASCII case
// folding but is not latest (Plan R ruling R43, re-review 1 I1), as
// ErrInvalid: every package has latest, or takes it with its first
// version, so such a tag always differs only by case from one the package
// has or is given. A package's first publish tagged LATEST would otherwise
// set LATEST and latest together, one record on a case-insensitive
// filesystem, and every later publish with the default tag would be
// refused. A removal is not refused: the tag cannot be set any more, and
// on a case-sensitive filesystem one set before can still go.
func latestCase(kind, name string) error {
	if kind == store.RecordDistTags && name != npmLatest && strings.EqualFold(name, npmLatest) {
		return fmt.Errorf("%w: the tag %q differs only by case from the tag latest, which every package has, and a case-insensitive filesystem keeps them as one",
			ErrInvalid, name)
	}
	return nil
}

// changeSetCase refuses a change set of a publish two of whose names differ
// only by ASCII case (Plan R ruling R43), as ErrInvalid: the tags asked for
// and, for npm, latest, which the package has or the publish gives it. The
// index cannot see such a clash, as none of the names is there yet.
func changeSetCase(kind, pkg string, names []string) error {
	seen := make(map[string]string, len(names)+1)
	if kind == store.RecordDistTags {
		seen[npmLatest] = npmLatest
	}
	for _, name := range names {
		folded := strings.ToLower(name)
		if other, ok := seen[folded]; ok && other != name {
			return fmt.Errorf("%w: the tag %q differs only by case from the tag %q of %s, and a case-insensitive filesystem keeps them as one",
				ErrInvalid, name, other, pkg)
		}
		seen[folded] = name
	}
	return nil
}

// refusalOf is the audit reason of a refusal by tagCaseClash or tagRoom.
func refusalOf(err error) string {
	switch {
	case errors.Is(err, ErrIndexNotReady):
		return "index not ready"
	case errors.Is(err, ErrTooManyTags):
		return "too many tags"
	}
	return "tag case"
}

// auditTags writes the record of each change, fail closed: when one cannot
// be written none is made (ErrUnaudited). The key of the record is the
// package, and its detail the tag, its old and its new target. It returns
// how many records were written, the first changes', which a publish that
// fails names in its publish.failed (Plan R ruling R39).
func (s *Service) auditTags(ctx context.Context, c authz.Caller, repo, pkg string, changes []tagChange) (int, error) {
	for i, ch := range changes {
		action, detail := audit.ActionTagSet, map[string]any{"tag": ch.name, "new": ch.new}
		if ch.new == "" {
			action, detail = audit.ActionTagDelete, map[string]any{"tag": ch.name}
		}
		if ch.old != "" {
			detail["old"] = ch.old
		}
		if err := s.d.Audit.Audit(ctx, c, action, repo, pkg, audit.ResultOK, detail); err != nil {
			return i, fmt.Errorf("%w: %w", ErrUnaudited, err)
		}
	}
	return len(changes), nil
}

// tagNames are the names of changes, as a publish.failed detail gives them.
func tagNames(changes []tagChange) []string {
	out := make([]string, len(changes))
	for i, ch := range changes {
		out[i] = ch.name
	}
	return out
}

// applyTagsLocked makes changes audited by auditTags, the package's lock
// held: each pointer's record with the commit protocol, then its index row,
// whose failed write marks the hosted part stale (Plan Q final review I2).
// The package's pages are rendered again after (Plan Q ruling Q12). A
// record that cannot be written stops there: that change is recorded
// failed, best effort, and the error returned; the changes before it stand.
//
// A run of removals is one store batch (Plan S ruling S103): every record
// of the run is removed, each directory synced once, then the rows of the
// ones removed are deleted. A delete by digest of a manifest with N tags
// otherwise synced four directories per tag under the image's lock. The
// batch stops at the first record it cannot remove, and reports how many
// it removed, so the rule above holds: those before stand, rows and all.
func (s *Service) applyTagsLocked(ctx context.Context, c authz.Caller, repo *config.Repo, kind, pkg string, changes []tagChange) error {
	if len(changes) == 0 {
		return nil
	}
	defer s.gens.bump(repo.Name, pkg)
	for i := 0; i < len(changes); {
		if changes[i].new == "" {
			j := i
			for j < len(changes) && changes[j].new == "" {
				j++
			}
			if err := s.deleteTagsLocked(ctx, c, repo, kind, pkg, changes[i:j]); err != nil {
				return err
			}
			i = j
			continue
		}
		ch := changes[i]
		key := store.PointerKey(repo.Name, kind, pkg, ch.name)
		id := store.ID{Repo: repo.Name, Upstream: store.HostedUpstream, Key: key}
		p := store.Pointer{Repo: repo.Name, Kind: kind, Scope: pkg, Name: ch.name, Target: ch.new,
			SetAt: s.now().UTC(), SetBy: publisher(c)}
		doc, err := p.Encode()
		if err == nil {
			if err = s.d.Store.PutRecord(ctx, key, doc); err == nil {
				s.d.Engine.HostedIndexFailed("put pointer", id, s.d.Index.PutPointer(index.PointerFromRecord(&p)))
			}
		}
		if err != nil {
			return s.tagChangeFailed(ctx, c, repo, kind, pkg, audit.ActionTagSet, ch, err)
		}
		i++
	}
	return nil
}

// deleteTagsLocked removes a run of pointers, applyTagsLocked's batch (Plan
// S ruling S103): their records in one store batch, then the rows of those
// it removed. A record the batch could not remove is recorded failed and
// the error returned; the ones after it are left as they are.
func (s *Service) deleteTagsLocked(ctx context.Context, c authz.Caller, repo *config.Repo, kind, pkg string, run []tagChange) error {
	keys := make([]string, len(run))
	for i, ch := range run {
		keys[i] = store.PointerKey(repo.Name, kind, pkg, ch.name)
	}
	n, err := s.d.Store.DeleteRecords(ctx, keys)
	for i := range min(n, len(run)) {
		id := store.ID{Repo: repo.Name, Upstream: store.HostedUpstream, Key: keys[i]}
		s.d.Engine.HostedIndexFailed("delete pointer", id, s.d.Index.DeletePointer(repo.Name, kind, pkg, run[i].name))
	}
	if err == nil {
		return nil
	}
	// The change that failed: the first not removed, or, when every record
	// went and only their directories' sync failed, the last.
	return s.tagChangeFailed(ctx, c, repo, kind, pkg, audit.ActionTagDelete, run[min(n, len(run)-1)], err)
}

// tagChangeFailed records a change of a pointer that could not be made as
// failed, best effort, and returns its error.
func (s *Service) tagChangeFailed(ctx context.Context, c authz.Caller, repo *config.Repo, kind, pkg, action string, ch tagChange, err error) error {
	fd := map[string]any{"tag": ch.name, "old": ch.old, "new": ch.new, "error": err.Error()}
	if aerr := s.d.Audit.Audit(ctx, c, action, repo.Name, pkg, audit.ResultFailed, fd); aerr != nil {
		s.log.Warn("a failed change of a tag could not be audited", "repo", repo.Name, "package", pkg, "tag", ch.name, "err", aerr)
	}
	return fmt.Errorf("hosted: %s %s of %s: %w", kind, ch.name, pkg, err)
}

// publishTags are the changes a publish of version makes to its package's
// pointers (Plan R ruling R9), read from the records under the package's
// lock: each tag asked for that does not point there yet, and npm's latest
// when the package has none and it was not asked for. A format without
// pointers takes no tags (ErrInternal: the format's mistake); a tag that
// differs from another only by case, one the index holds or one of the
// change set, latest included, is ErrInvalid (Plan R rulings R37, R43), and
// so are new tags past maxPackageTags, a *TooManyTagsError (Plan R final
// review I1).
func (s *Service) publishTags(ctx context.Context, repo *config.Repo, pkg, version string, tags []string) ([]tagChange, error) {
	kind := pointerKind(repo.Format)
	if kind == "" {
		if len(tags) > 0 {
			return nil, fmt.Errorf("%w: tags for a %s repo, which has none", ErrInternal, repo.Format)
		}
		return nil, nil
	}
	if kind == store.RecordTags {
		// An OCI blob or manifest publish sets no tag itself: a manifest's
		// is set after it, under the same locks, where immutable_tags is
		// read (Plan S ruling S10).
		if len(tags) > 0 {
			return nil, fmt.Errorf("%w: an oci publish sets its tag with SetTag", ErrInternal)
		}
		return nil, nil
	}
	if !validPointerTarget(version) {
		return nil, fmt.Errorf("%w: tags for the version %.80q", ErrInternal, version)
	}
	// The case check runs over the whole change set first (Plan R ruling
	// R43): the index holds none of its new names yet.
	if err := changeSetCase(kind, pkg, tags); err != nil {
		return nil, err
	}
	var out []tagChange
	asked := map[string]bool{}
	for _, name := range tags {
		if asked[name] {
			continue
		}
		asked[name] = true
		if err := s.tagCaseClash(repo.Name, kind, pkg, name); err != nil {
			return nil, err
		}
		old, err := s.pointerTarget(ctx, repo.Name, kind, pkg, name)
		if err != nil {
			return nil, err
		}
		if old != version {
			out = append(out, tagChange{name: name, old: old, new: version})
		}
	}
	if kind == store.RecordDistTags && !asked[npmLatest] {
		old, err := s.pointerTarget(ctx, repo.Name, kind, pkg, npmLatest)
		if err != nil {
			return nil, err
		}
		if old == "" {
			out = append(out, tagChange{name: npmLatest, new: version})
		}
	}
	adding := 0
	for _, ch := range out {
		if ch.old == "" {
			adding++
		}
	}
	if err := s.tagRoom(repo.Name, kind, pkg, adding); err != nil {
		return nil, err
	}
	return out, nil
}

// retagPlan is what a delete of the versions gone does to the pointers of
// their package (Plan R ruling R9), read under the package's lock from the
// index: every tag that points to a gone version goes, except npm's
// latest, which moves to the version the format's LatestOf picks among
// those that remain, and goes only with the last version. A format that
// registered no LatestOf cannot move it: ErrInternal, before anything is
// audited. The index is asked for again here, under the lock, as
// SetPointer and Publish ask for it (Plan R final review M1): a caller's
// check before the lock does not say that it is still ready, and a plan
// read from a stale index would move tags by rows that may be wrong, so
// it is ErrIndexNotReady and nothing changes.
func (s *Service) retagPlan(ctx context.Context, repo *config.Repo, kind, pkg string, gone map[string]bool) ([]tagChange, error) {
	prefix, ok := packagePrefix(repo, pkg)
	if pkg == "" || !ok {
		return nil, fmt.Errorf("%w: the package %q is not an npm package of repo %s", ErrInternal, pkg, repo.Name)
	}
	if !s.IndexReady() {
		return nil, ErrIndexNotReady
	}
	// Bounded (Plan R final review I1): a package holds at most
	// maxPackageTags.
	ps, err := s.packagePointers(repo.Name, kind, pkg)
	if err != nil {
		return nil, err
	}
	var out []tagChange
	latest := ""
	for _, p := range ps {
		switch {
		case !gone[p.Target]:
		case p.Name == npmLatest && kind == store.RecordDistTags:
			latest = p.Target
		default:
			out = append(out, tagChange{name: p.Name, old: p.Target})
		}
	}
	if latest == "" {
		return out, nil
	}
	latestOf := s.latestOfFormat(repo.Format)
	if latestOf == nil {
		return nil, fmt.Errorf("%w: the %s format registered no LatestOf, and latest must move off %s", ErrInternal, repo.Format, latest)
	}
	var left []string
	seen := map[string]bool{}
	err = eachPackageRowBare(ctx, s.d.Index, repo.Name, prefix, func(row index.Row) error {
		if v := row.Version; v != "" && !gone[v] && !seen[v] {
			seen[v] = true
			left = append(left, v)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	next := ""
	if len(left) > 0 {
		// A pick of none while versions are left would remove latest from
		// a package that still installs, so it is the format's mistake as
		// an unknown pick is (Plan R Task 8 review, minor).
		next = latestOf(left)
		if next == "" {
			return nil, fmt.Errorf("%w: the %s format's LatestOf picked none of the %d versions left", ErrInternal, repo.Format, len(left))
		}
		if !seen[next] {
			return nil, fmt.Errorf("%w: the %s format's LatestOf picked %q, which the package does not have", ErrInternal, repo.Format, next)
		}
	}
	return append(out, tagChange{name: npmLatest, old: latest, new: next}), nil
}

// retagLocked moves the pointers of a package away from the versions a
// delete takes (retagPlan), the package's lock held: every change audited
// first, fail closed, then made. The tags go before the versions: a crash
// in between leaves versions that nothing points to, which lose nothing,
// where the reverse would leave tags that point to nothing.
func (s *Service) retagLocked(ctx context.Context, c authz.Caller, repo *config.Repo, pkg string, gone map[string]bool) error {
	kind := pointerKind(repo.Format)
	if kind == "" || len(gone) == 0 {
		return nil
	}
	_, ok := packagePrefix(repo, pkg)
	if pkg == "" || !ok {
		return fmt.Errorf("%w: the package %q is not an npm package of repo %s", ErrInternal, pkg, repo.Name)
	}
	changes, err := s.retagPlan(ctx, repo, kind, pkg, gone)
	if err != nil || len(changes) == 0 {
		return err
	}
	if _, err := s.auditTags(ctx, c, repo.Name, pkg, changes); err != nil {
		return err
	}
	return s.applyTagsLocked(context.WithoutCancel(ctx), c, repo, kind, pkg, changes)
}

// taggedLocked says which of the package's pointers point to one of the
// versions, the package's lock held, from the index: "" for none, or the
// reason a retention delete is skipped (tagReason, latest first). The index
// is asked for under the lock (Plan R final review M1): ErrIndexNotReady
// while it cannot answer, and nothing is deleted.
func (s *Service) taggedLocked(repo *config.Repo, pkg string, versions map[string]bool) (string, error) {
	kind := pointerKind(repo.Format)
	if kind == "" {
		return "", nil
	}
	_, ok := packagePrefix(repo, pkg)
	if pkg == "" || !ok {
		return "", fmt.Errorf("%w: the package %q is not an npm package of repo %s", ErrInternal, pkg, repo.Name)
	}
	if !s.IndexReady() {
		return "", ErrIndexNotReady
	}
	ps, err := s.packagePointers(repo.Name, kind, pkg)
	if err != nil {
		return "", err
	}
	var tags []string
	for _, p := range ps {
		if versions[p.Target] {
			tags = append(tags, p.Name)
		}
	}
	if len(tags) == 0 {
		return "", nil
	}
	return tagReason(tags), nil
}
