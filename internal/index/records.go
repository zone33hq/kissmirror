package index

import (
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/jonhicks/kissmirror/internal/store"
)

// The tables of records/ (hosted spec §5.1, §5.3): the tags and dist-tags of
// hosted repos, and the tombstones of their deleted keys. Like the objects
// table they are a cache: the record files are the truth, and Rebuild reads
// them back. Every write here follows a write of the record file.

// Pointer is a tag (OCI) or a dist-tag (npm), as the index holds it. Kind is
// store.RecordTags or store.RecordDistTags; Scope is the image or the
// package, Name the tag, Target a manifest digest or a version. SetBy is the
// actor who last set it. Times have second precision and are in UTC.
type Pointer struct {
	Repo, Kind, Scope, Name string
	Target                  string
	SetAt                   time.Time
	SetBy                   string
}

// PointerFromRecord projects a pointer record onto a Pointer.
func PointerFromRecord(p *store.Pointer) Pointer {
	return Pointer{Repo: p.Repo, Kind: p.Kind, Scope: p.Scope, Name: p.Name, Target: p.Target,
		SetAt: p.SetAt.UTC(), SetBy: p.SetBy.Actor}
}

// Tombstone is a deleted key of a hosted repo (hosted spec §9.3), as the
// index holds it. DeletedBy is the actor.
type Tombstone struct {
	Repo, Key string
	DeletedAt time.Time
	DeletedBy string
	SHA256    string
	Reason    string
}

// TombstoneFromRecord projects a tombstone record onto a Tombstone.
func TombstoneFromRecord(t *store.Tombstone) Tombstone {
	return Tombstone{Repo: t.Repo, Key: t.Key, DeletedAt: t.DeletedAt.UTC().Truncate(time.Second),
		DeletedBy: t.DeletedBy.Actor, SHA256: t.SHA256, Reason: t.Reason}
}

const pointerColumns = "repo, kind, scope, name, target, set_at, set_by"

func scanPointer(s interface{ Scan(...any) error }) (Pointer, error) {
	var p Pointer
	var at int64
	err := s.Scan(&p.Repo, &p.Kind, &p.Scope, &p.Name, &p.Target, &at, &p.SetBy)
	p.SetAt = time.Unix(0, at).UTC()
	return p, err
}

const tombstoneColumns = "repo, key, deleted_at, deleted_by, sha256, reason"

func scanTombstone(s interface{ Scan(...any) error }) (Tombstone, error) {
	var t Tombstone
	var at int64
	err := s.Scan(&t.Repo, &t.Key, &at, &t.DeletedBy, &t.SHA256, &t.Reason)
	t.DeletedAt = time.Unix(at, 0).UTC()
	return t, err
}

type execer interface {
	Exec(query string, args ...any) (sql.Result, error)
}

func putPointer(e execer, p Pointer) error {
	_, err := e.Exec(`INSERT INTO pointers (`+pointerColumns+`) VALUES (?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (repo, kind, scope, name) DO UPDATE SET
		  target = excluded.target, set_at = excluded.set_at, set_by = excluded.set_by`,
		p.Repo, p.Kind, p.Scope, p.Name, p.Target, p.SetAt.UnixNano(), p.SetBy)
	if err != nil {
		return fmt.Errorf("index: pointer %s/%s/%s/%s: %w", p.Repo, p.Kind, p.Scope, p.Name, err)
	}
	return nil
}

func putTombstone(e execer, t Tombstone) error {
	_, err := e.Exec(`INSERT INTO tombstones (`+tombstoneColumns+`) VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT (repo, key) DO UPDATE SET
		  deleted_at = excluded.deleted_at, deleted_by = excluded.deleted_by,
		  sha256 = excluded.sha256, reason = excluded.reason`,
		t.Repo, t.Key, t.DeletedAt.Unix(), t.DeletedBy, t.SHA256, t.Reason)
	if err != nil {
		return fmt.Errorf("index: tombstone %s/%s: %w", t.Repo, t.Key, err)
	}
	return nil
}

// PutPointer records a tag or a dist-tag, replacing the one of its name.
func (ix *Index) PutPointer(p Pointer) error { return putPointer(ix.w, p) }

// DeletePointer forgets a tag or a dist-tag. A missing row is not an error.
func (ix *Index) DeletePointer(repo, kind, scope, name string) error {
	_, err := ix.w.Exec(`DELETE FROM pointers WHERE repo = ? AND kind = ? AND scope = ? AND name = ?`, repo, kind, scope, name)
	if err != nil {
		return fmt.Errorf("index: delete pointer %s/%s/%s/%s: %w", repo, kind, scope, name, err)
	}
	return nil
}

// Pointers returns the pointers of one kind in a repo, ordered by scope and
// name. An empty scope means every scope: every tag of every image.
func (ix *Index) Pointers(repo, kind, scope string) ([]Pointer, error) {
	return ix.pointers(repo, kind, scope, -1)
}

// PackagePointers returns at most limit pointers of one kind of one scope
// (a package, an image) in a repo, ordered by name: the bounded read of a
// package's dist-tags that a page, a _rev, a tag change and retention make
// (Plan R final review I1). A limit of zero or less reads none.
func (ix *Index) PackagePointers(repo, kind, scope string, limit int) ([]Pointer, error) {
	if limit <= 0 {
		return nil, nil
	}
	return ix.pointers(repo, kind, scope, limit)
}

// pointers is Pointers with at most limit rows, -1 for all of them.
func (ix *Index) pointers(repo, kind, scope string, limit int) ([]Pointer, error) {
	rows, err := ix.r.Query(`SELECT `+pointerColumns+` FROM pointers
		WHERE repo = ? AND kind = ? AND (? = '' OR scope = ?) ORDER BY scope, name LIMIT ?`, repo, kind, scope, scope, limit)
	if err != nil {
		return nil, fmt.Errorf("index: %w", err)
	}
	defer rows.Close()
	var out []Pointer
	for rows.Next() {
		p, err := scanPointer(rows)
		if err != nil {
			return nil, fmt.Errorf("index: %w", err)
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// PointersTo returns the pointers of one kind in a repo whose target is
// target, ordered by scope and name: the tags of a manifest, the dist-tags of
// a version. Retention asks it before it deletes (hosted spec §9.2).
func (ix *Index) PointersTo(repo, kind, target string) ([]Pointer, error) {
	rows, err := ix.r.Query(`SELECT `+pointerColumns+` FROM pointers
		WHERE repo = ? AND kind = ? AND target = ? ORDER BY scope, name`, repo, kind, target)
	if err != nil {
		return nil, fmt.Errorf("index: %w", err)
	}
	defer rows.Close()
	var out []Pointer
	for rows.Next() {
		p, err := scanPointer(rows)
		if err != nil {
			return nil, fmt.Errorf("index: %w", err)
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// PutTombstone records a tombstone, replacing the one of its key.
func (ix *Index) PutTombstone(t Tombstone) error { return putTombstone(ix.w, t) }

// DeleteTombstone forgets a tombstone. A missing row is not an error.
func (ix *Index) DeleteTombstone(repo, key string) error {
	_, err := ix.w.Exec(`DELETE FROM tombstones WHERE repo = ? AND key = ?`, repo, key)
	if err != nil {
		return fmt.Errorf("index: delete tombstone %s/%s: %w", repo, key, err)
	}
	return nil
}

// GetTombstone returns the tombstone of one key.
func (ix *Index) GetTombstone(repo, key string) (Tombstone, bool, error) {
	t, err := scanTombstone(ix.r.QueryRow(`SELECT `+tombstoneColumns+` FROM tombstones WHERE repo = ? AND key = ?`, repo, key))
	if errors.Is(err, sql.ErrNoRows) {
		return Tombstone{}, false, nil
	}
	if err != nil {
		return Tombstone{}, false, fmt.Errorf("index: %w", err)
	}
	return t, true, nil
}

// Tombstones returns up to limit tombstones of a repo ordered by key,
// starting after the key given ("" starts at the beginning); limit <= 0
// means no limit.
func (ix *Index) Tombstones(repo, afterKey string, limit int) ([]Tombstone, error) {
	rows, err := ix.r.Query(`SELECT `+tombstoneColumns+` FROM tombstones
		WHERE repo = ? AND key > ? ORDER BY key LIMIT ?`, repo, afterKey, sqlLimit(limit))
	if err != nil {
		return nil, fmt.Errorf("index: %w", err)
	}
	defer rows.Close()
	var out []Tombstone
	for rows.Next() {
		t, err := scanTombstone(rows)
		if err != nil {
			return nil, fmt.Errorf("index: %w", err)
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// HostedRows returns up to limit rows of one hosted repo ordered by key,
// starting after the key given ("" starts at the beginning); limit <= 0
// means no limit. It is what a hosted listing and a retention source read
// (hosted spec §8.1, §9.1): only the _hosted slot, never a proxy's rows.
func (ix *Index) HostedRows(repo, afterKey string, limit int) ([]Row, error) {
	return ix.queryRows(`SELECT `+rowColumns+` FROM objects
		WHERE repo = ? AND upstream = `+hostedUpstream+` AND key > ? ORDER BY key LIMIT ?`, repo, afterKey, sqlLimit(limit))
}

// bareRowColumns are rowColumns with the summary read as "{}" when it is a
// JSON object and "" otherwise, never whole.
const bareRowColumns = "repo, upstream, key, kind, name, size, sha256, fetched_at, last_access, hits, platform, " +
	"version, published_at, state, hold, state_reason, " +
	"CASE WHEN json_valid(summary) THEN CASE WHEN json_type(summary) = 'object' THEN '{}' ELSE '' END ELSE '' END"

// HostedRowsBare is HostedRows without the summaries (Plan R ruling R34):
// each row's Summary is "{}" when the summary it has is a JSON object, and
// "" otherwise, which is all that a caller that does not render a page
// needs to know of it. An npm package's summaries may be 64 KiB each, and a
// check that reads a package's keys, versions and states would otherwise
// hold them all.
func (ix *Index) HostedRowsBare(repo, afterKey string, limit int) ([]Row, error) {
	return ix.queryRows(`SELECT `+bareRowColumns+` FROM objects
		WHERE repo = ? AND upstream = `+hostedUpstream+` AND key > ? ORDER BY key LIMIT ?`, repo, afterKey, sqlLimit(limit))
}

// HostedRowsContaining returns up to limit hosted rows of a repo whose keys
// start with prefix and follow afterKey, ordered by key, whose summary holds
// needle as a substring: what the referrers API reads of an image (Plan S
// ruling S82), the rows whose summary may name a subject, filtered where
// the rows are, so that the others' summaries are never read into memory.
// A match is a candidate only: the caller decodes it. The prefix must not
// be empty.
func (ix *Index) HostedRowsContaining(repo, prefix, needle, afterKey string, limit int) ([]Row, error) {
	if prefix == "" || prefix[len(prefix)-1] == 0xff {
		return nil, fmt.Errorf("index: package prefix %q", prefix)
	}
	end := prefix[:len(prefix)-1] + string([]byte{prefix[len(prefix)-1] + 1})
	if afterKey < prefix {
		afterKey = prefix
	}
	return ix.queryRows(`SELECT `+rowColumns+` FROM objects
		WHERE repo = ? AND upstream = `+hostedUpstream+` AND key >= ? AND key > ? AND key < ? AND instr(summary, ?) > 0
		ORDER BY key LIMIT ?`, repo, prefix, afterKey, end, needle, sqlLimit(limit))
}

// HostedNames returns up to limit distinct names (the name column: an OCI
// manifest's image) of the hosted rows of a repo whose keys start with
// prefix, after afterName, in byte order: what _catalog pages through
// (Plan S ruling S95), one query a page, read from the (repo, name) index
// rather than one query per name. The prefix must not be empty.
func (ix *Index) HostedNames(repo, prefix, afterName string, limit int) ([]string, error) {
	if prefix == "" || prefix[len(prefix)-1] == 0xff {
		return nil, fmt.Errorf("index: package prefix %q", prefix)
	}
	end := prefix[:len(prefix)-1] + string([]byte{prefix[len(prefix)-1] + 1})
	rows, err := ix.r.Query(`SELECT DISTINCT name FROM objects INDEXED BY objects_name
		WHERE repo = ? AND name > ? AND upstream = `+hostedUpstream+` AND key >= ? AND key < ?
		ORDER BY name LIMIT ?`, repo, afterName, prefix, end, sqlLimit(limit))
	if err != nil {
		return nil, fmt.Errorf("index: %w", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, fmt.Errorf("index: %w", err)
		}
		out = append(out, name)
	}
	return out, rows.Err()
}

// HostedPackageSize counts the hosted rows of a repo whose keys start with
// prefix, one package's, and the bytes of their summaries: what a publish
// into the package is held to (Plan R ruling R34). The prefix must not be
// empty.
func (ix *Index) HostedPackageSize(repo, prefix string) (rows int, summaryBytes int64, err error) {
	if prefix == "" || prefix[len(prefix)-1] == 0xff {
		return 0, 0, fmt.Errorf("index: package prefix %q", prefix)
	}
	// The keys that start with prefix are those from prefix up to, not
	// including, prefix with its last byte one higher (keys compare as
	// bytes).
	end := prefix[:len(prefix)-1] + string([]byte{prefix[len(prefix)-1] + 1})
	err = ix.r.QueryRow(`SELECT COUNT(*), COALESCE(SUM(LENGTH(CAST(summary AS BLOB))), 0) FROM objects
		WHERE repo = ? AND upstream = `+hostedUpstream+` AND key >= ? AND key < ?`, repo, prefix, end).Scan(&rows, &summaryBytes)
	if err != nil {
		return 0, 0, fmt.Errorf("index: %w", err)
	}
	return rows, summaryBytes, nil
}
