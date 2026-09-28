package hosted

import (
	"context"
	"errors"
	"fmt"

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
)

// pointerKind is the kind of the pointers of a format: npm's dist-tags, ""
// for a format without any. OCI's tags are added by its plan.
func pointerKind(format string) string {
	if format == config.FormatNPM {
		return store.RecordDistTags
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
// is no package of its format, is ErrInvalid.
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
	ps, err := s.d.Index.Pointers(repo, kind, pkg)
	if err != nil {
		return nil, fmt.Errorf("hosted: %w", err)
	}
	return ps, nil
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
	if !validPointerTarget(target) {
		return refuse("invalid", fmt.Errorf("%w: version %.80q", ErrInvalid, target))
	}
	if repo.ReadOnly {
		return refuse("read_only", ErrReadOnly)
	}
	defer s.d.Engine.PackageLock(repo.Name, pkg)()
	there, err := s.targets[repo.Format](ctx, repo, index.Pointer{Repo: repo.Name, Kind: kind, Scope: pkg, Name: name, Target: target})
	switch {
	case errors.Is(err, ErrUnreadable):
		return refuse("unreadable", err)
	case err != nil:
		return err
	case !there:
		return refuse("no such version", fmt.Errorf("%w: %s", ErrNotFound, NPMUnit(pkg, target)))
	}
	old, err := s.pointerTarget(ctx, repo.Name, kind, pkg, name)
	if err != nil {
		return err
	}
	if old == target {
		return nil
	}
	changes := []tagChange{{name: name, old: old, new: target}}
	if err := s.auditTags(ctx, c, repo.Name, pkg, changes); err != nil {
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
	case err != nil:
		return err
	case old == "":
		return fmt.Errorf("%w: the tag %s of %s", ErrNotFound, name, pkg)
	}
	changes := []tagChange{{name: name, old: old}}
	if err := s.auditTags(ctx, c, repo.Name, pkg, changes); err != nil {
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
// rebuilt by the next `npm dist-tag add`.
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
	return p.Target, nil
}

// auditTags writes the record of each change, fail closed: when one cannot
// be written none is made (ErrUnaudited). The key of the record is the
// package, and its detail the tag, its old and its new target.
func (s *Service) auditTags(ctx context.Context, c authz.Caller, repo, pkg string, changes []tagChange) error {
	for _, ch := range changes {
		action, detail := audit.ActionTagSet, map[string]any{"tag": ch.name, "new": ch.new}
		if ch.new == "" {
			action, detail = audit.ActionTagDelete, map[string]any{"tag": ch.name}
		}
		if ch.old != "" {
			detail["old"] = ch.old
		}
		if err := s.d.Audit.Audit(ctx, c, action, repo, pkg, audit.ResultOK, detail); err != nil {
			return fmt.Errorf("%w: %w", ErrUnaudited, err)
		}
	}
	return nil
}

// applyTagsLocked makes changes audited by auditTags, the package's lock
// held: each pointer's record with the commit protocol, then its index row,
// whose failed write marks the hosted part stale (Plan Q final review I2).
// The package's pages are rendered again after (Plan Q ruling Q12). A
// record that cannot be written stops there: that change is recorded
// failed, best effort, and the error returned; the changes before it stand.
func (s *Service) applyTagsLocked(ctx context.Context, c authz.Caller, repo *config.Repo, kind, pkg string, changes []tagChange) error {
	if len(changes) == 0 {
		return nil
	}
	defer s.gens.bump(repo.Name, pkg)
	for _, ch := range changes {
		key := store.PointerKey(repo.Name, kind, pkg, ch.name)
		id := store.ID{Repo: repo.Name, Upstream: store.HostedUpstream, Key: key}
		action := audit.ActionTagSet
		var err error
		if ch.new == "" {
			action = audit.ActionTagDelete
			if err = s.d.Store.DeleteRecord(ctx, key); err == nil {
				s.d.Engine.HostedIndexFailed("delete pointer", id, s.d.Index.DeletePointer(repo.Name, kind, pkg, ch.name))
			}
		} else {
			p := store.Pointer{Repo: repo.Name, Kind: kind, Scope: pkg, Name: ch.name, Target: ch.new,
				SetAt: s.now().UTC(), SetBy: publisher(c)}
			var doc []byte
			if doc, err = p.Encode(); err == nil {
				if err = s.d.Store.PutRecord(ctx, key, doc); err == nil {
					s.d.Engine.HostedIndexFailed("put pointer", id, s.d.Index.PutPointer(index.PointerFromRecord(&p)))
				}
			}
		}
		if err != nil {
			fd := map[string]any{"tag": ch.name, "old": ch.old, "new": ch.new, "error": err.Error()}
			if aerr := s.d.Audit.Audit(ctx, c, action, repo.Name, pkg, audit.ResultFailed, fd); aerr != nil {
				s.log.Warn("a failed change of a tag could not be audited", "repo", repo.Name, "package", pkg, "tag", ch.name, "err", aerr)
			}
			return fmt.Errorf("hosted: %s %s of %s: %w", kind, ch.name, pkg, err)
		}
	}
	return nil
}

// publishTags are the changes a publish of version makes to its package's
// pointers (Plan R ruling R9), read from the records under the package's
// lock: each tag asked for that does not point there yet, and npm's latest
// when the package has none and it was not asked for. A format without
// pointers takes no tags (ErrInternal: the format's mistake).
func (s *Service) publishTags(ctx context.Context, repo *config.Repo, pkg, version string, tags []string) ([]tagChange, error) {
	kind := pointerKind(repo.Format)
	if kind == "" {
		if len(tags) > 0 {
			return nil, fmt.Errorf("%w: tags for a %s repo, which has none", ErrInternal, repo.Format)
		}
		return nil, nil
	}
	if !validPointerTarget(version) {
		return nil, fmt.Errorf("%w: tags for the version %.80q", ErrInternal, version)
	}
	var out []tagChange
	asked := map[string]bool{}
	for _, name := range tags {
		if asked[name] {
			continue
		}
		asked[name] = true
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
	return out, nil
}

// retagPlan is what a delete of the versions gone does to the pointers of
// their package (Plan R ruling R9), read under the package's lock from the
// index, which the caller checked is ready: every tag that points to a gone
// version goes, except npm's latest, which moves to the version the
// format's LatestOf picks among those that remain, and goes only with the
// last version. A format that registered no LatestOf cannot move it:
// ErrInternal, before anything is audited.
func (s *Service) retagPlan(ctx context.Context, repo *config.Repo, kind, pkg string, gone map[string]bool) ([]tagChange, error) {
	ps, err := s.d.Index.Pointers(repo.Name, kind, pkg)
	if err != nil {
		return nil, fmt.Errorf("hosted: %w", err)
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
	prefix, _ := packagePrefix(repo, pkg)
	var left []string
	seen := map[string]bool{}
	err = eachPackageRow(ctx, s.d.Index, repo.Name, prefix, func(row index.Row) error {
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
		next = latestOf(left)
		if next != "" && !seen[next] {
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
	changes, err := s.retagPlan(ctx, repo, kind, pkg, gone)
	if err != nil || len(changes) == 0 {
		return err
	}
	if err := s.auditTags(ctx, c, repo.Name, pkg, changes); err != nil {
		return err
	}
	return s.applyTagsLocked(context.WithoutCancel(ctx), c, repo, kind, pkg, changes)
}

// taggedLocked says which of the package's pointers point to one of the
// versions, the package's lock held, from the index: "" for none, or the
// reason a retention delete is skipped (tagReason, latest first).
func (s *Service) taggedLocked(repo *config.Repo, pkg string, versions map[string]bool) (string, error) {
	kind := pointerKind(repo.Format)
	if kind == "" {
		return "", nil
	}
	ps, err := s.d.Index.Pointers(repo.Name, kind, pkg)
	if err != nil {
		return "", fmt.Errorf("hosted: %w", err)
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
