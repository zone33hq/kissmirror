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
	rows, err := ix.r.Query(`SELECT `+pointerColumns+` FROM pointers
		WHERE repo = ? AND kind = ? AND (? = '' OR scope = ?) ORDER BY scope, name`, repo, kind, scope, scope)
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
