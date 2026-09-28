package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// Records is the records/ tree of hosted repos (hosted spec §5.1): small
// JSON documents written with the commit protocol and a directory fsync.
//
// A key is the document's path under records/, '/'-separated, and it maps
// one to one onto the S3 store's bucket keys: "<repo>/tags/<image>/<tag>.json",
// "<repo>/dist-tags/<package>/<tag>.json", "<repo>/tombstones/<key>.json"
// (TombstoneKey, PointerKey). Two writes of one key are the caller's to
// order, as for objects: the hosted package holds the package lock.
type Records interface {
	PutRecord(ctx context.Context, key string, doc []byte) error
	GetRecord(ctx context.Context, key string) ([]byte, error) // ErrNotFound
	DeleteRecord(ctx context.Context, key string) error        // absent is not an error
	// DeleteRecords is DeleteRecord for a batch (Plan S ruling S103): it
	// removes the records in order, stops at the first it cannot remove,
	// and makes the removals durable once for the batch rather than once
	// per record. It returns how many records, from the first, are no
	// longer there; the error names the first failure.
	DeleteRecords(ctx context.Context, keys []string) (int, error)
	// WalkRecords calls fn for every record, in the lexical order of the
	// keys. A file that is not a record (a name that is no record key, a
	// directory entry that is not a regular file, a document over
	// MaxRecord) is skipped: it is not ours to report. A directory or a
	// record it cannot read is passed over, and the walk goes on; once it
	// is over it returns an *UnexaminedError that counts them (Plan R
	// ruling R18) and names the first ones, a directory as Dir, a record
	// by its Key (Plan R ruling R35).
	WalkRecords(ctx context.Context, fn func(key string, doc []byte) error) error
}

var _ Records = (*FS)(nil)

// The kinds of records, the second segment of a record key.
const (
	RecordTags       = "tags"       // OCI: a tag, pointing to a manifest digest
	RecordDistTags   = "dist-tags"  // npm: a dist-tag, pointing to a version
	RecordTombstones = "tombstones" // a deleted key (hosted spec §9.3)
)

// MaxRecord is the largest record document. A record is a few hundred bytes;
// the bound keeps a stray file from being read whole into memory.
const MaxRecord = 64 << 10

// recordTempPrefix names the temporary files of PutRecord in tmp/, which
// cleanTmp removes at open.
const recordTempPrefix = "rec-"

// recordSuffix ends every record key.
const recordSuffix = ".json"

// ErrInvalidRecordKey is wrapped by every validation error of a record key.
var ErrInvalidRecordKey = errors.New("store: invalid record key")

// ParseRecordKey checks a record key and splits it: the repo, the kind, and
// the rest without its ".json". For a tombstone the rest is the store key
// that was deleted; for a tag or a dist-tag it is "<scope>/<name>", the image
// or package and then the tag, which is one segment.
func ParseRecordKey(key string) (repo, kind, rest string, err error) {
	bad := func() (string, string, string, error) {
		return "", "", "", fmt.Errorf("%w: %.80q", ErrInvalidRecordKey, key)
	}
	inner, ok := strings.CutSuffix(key, recordSuffix)
	if !ok {
		return bad()
	}
	parts := strings.SplitN(inner, "/", 3)
	if len(parts) != 3 || ValidateRepo(parts[0]) != nil || ValidateKey(parts[2]) != nil {
		return bad()
	}
	switch parts[1] {
	case RecordTombstones:
	case RecordTags, RecordDistTags:
		// A scope and a name: an image or a package has segments of its
		// own (library/nginx, @corp/lib), a tag has none.
		if !strings.Contains(parts[2], "/") {
			return bad()
		}
	default:
		return bad()
	}
	return parts[0], parts[1], parts[2], nil
}

// ValidateRecordKey checks a record key (ParseRecordKey).
func ValidateRecordKey(key string) error {
	_, _, _, err := ParseRecordKey(key)
	return err
}

// TombstoneKey is the record key of the tombstone of a store key.
func TombstoneKey(repo, key string) string {
	return repo + "/" + RecordTombstones + "/" + key + recordSuffix
}

// PointerKey is the record key of a tag (RecordTags) or a dist-tag
// (RecordDistTags): name within scope.
func PointerKey(repo, kind, scope, name string) string {
	return repo + "/" + kind + "/" + scope + "/" + name + recordSuffix
}

// Tombstone says that a key of a hosted repo was deleted (hosted spec §9.3):
// when, by whom, what went, and why. It is a record, not a sidecar: a
// sidecar without its object is an orphan, and a tombstone must survive.
type Tombstone struct {
	Repo      string    `json:"repo"`
	Key       string    `json:"key"`
	DeletedAt time.Time `json:"deleted_at"`
	DeletedBy Publisher `json:"deleted_by"`
	SHA256    string    `json:"sha256"`
	Reason    string    `json:"reason"` // TombstoneDelete, TombstoneRetention, TombstoneOverwrite
}

// The reasons of a Tombstone.
const (
	TombstoneDelete    = "delete"
	TombstoneRetention = "retention"
	TombstoneOverwrite = "overwrite"
)

// RecordKey is the tombstone's key in records/.
func (t *Tombstone) RecordKey() string { return TombstoneKey(t.Repo, t.Key) }

func (t *Tombstone) validate() error {
	id := ID{Repo: t.Repo, Upstream: HostedUpstream, Key: t.Key}
	if err := id.Validate(); err != nil {
		return err
	}
	where := "tombstone of " + id.String()
	switch {
	case t.DeletedAt.IsZero():
		return fmt.Errorf("store: %s: deleted_at is not set", where)
	case t.DeletedBy.Actor == "":
		return fmt.Errorf("store: %s: deleted_by has no actor", where)
	case !sha256RE.MatchString(t.SHA256):
		return fmt.Errorf("store: %s: sha256 is not 64 lower-case hexadecimal digits", where)
	case !kindRE.MatchString(t.Reason):
		return fmt.Errorf("store: %s: malformed reason %.40q", where, t.Reason)
	}
	for _, f := range []struct{ name, v string }{
		{"deleted_by.actor", t.DeletedBy.Actor}, {"deleted_by.token", t.DeletedBy.Token}, {"deleted_by.ip", t.DeletedBy.IP},
	} {
		if err := text(where, f.name, f.v, maxRecordName); err != nil {
			return err
		}
	}
	return nil
}

// Encode validates the tombstone and returns its document. This version
// writes only the reasons it knows.
func (t *Tombstone) Encode() ([]byte, error) {
	if err := t.validate(); err != nil {
		return nil, err
	}
	switch t.Reason {
	case TombstoneDelete, TombstoneRetention, TombstoneOverwrite:
	default:
		return nil, fmt.Errorf("store: tombstone of %s/%s: unknown reason %q", t.Repo, t.Key, t.Reason)
	}
	c := *t
	c.DeletedAt = t.DeletedAt.UTC()
	return encodeRecord(&c)
}

// DecodeTombstone parses and validates a tombstone. Any well-formed reason
// is accepted, so that a later version can add one.
func DecodeTombstone(b []byte) (*Tombstone, error) {
	var t Tombstone
	if err := json.Unmarshal(b, &t); err != nil {
		return nil, fmt.Errorf("store: tombstone: %w", err)
	}
	if err := t.validate(); err != nil {
		return nil, err
	}
	return &t, nil
}

// Pointer is a tag (OCI) or a dist-tag (npm) of a hosted repo: Name within
// Scope points to Target, a manifest digest or a version (hosted spec §5.1).
type Pointer struct {
	Repo   string    `json:"repo"`
	Kind   string    `json:"kind"` // RecordTags or RecordDistTags
	Scope  string    `json:"scope"`
	Name   string    `json:"name"`
	Target string    `json:"target"`
	SetAt  time.Time `json:"set_at"`
	SetBy  Publisher `json:"set_by"`
}

// RecordKey is the pointer's key in records/.
func (p *Pointer) RecordKey() string { return PointerKey(p.Repo, p.Kind, p.Scope, p.Name) }

func (p *Pointer) validate() error {
	repo, kind, rest, err := ParseRecordKey(p.RecordKey())
	if err != nil || repo != p.Repo || kind != p.Kind || kind == RecordTombstones || rest != p.Scope+"/"+p.Name || strings.Contains(p.Name, "/") {
		return fmt.Errorf("store: pointer %.200q: invalid repo, kind, scope or name", p.RecordKey())
	}
	where := "pointer " + p.RecordKey()
	switch {
	case p.Target == "":
		return fmt.Errorf("store: %s: target is not set", where)
	case p.SetAt.IsZero():
		return fmt.Errorf("store: %s: set_at is not set", where)
	case p.SetBy.Actor == "":
		return fmt.Errorf("store: %s: set_by has no actor", where)
	}
	for _, f := range []struct{ name, v string }{
		{"target", p.Target}, {"set_by.actor", p.SetBy.Actor}, {"set_by.token", p.SetBy.Token}, {"set_by.ip", p.SetBy.IP},
	} {
		if err := text(where, f.name, f.v, maxRecordName); err != nil {
			return err
		}
	}
	return nil
}

// Encode validates the pointer and returns its document.
func (p *Pointer) Encode() ([]byte, error) {
	if err := p.validate(); err != nil {
		return nil, err
	}
	c := *p
	c.SetAt = p.SetAt.UTC()
	return encodeRecord(&c)
}

// DecodePointer parses and validates a pointer.
func DecodePointer(b []byte) (*Pointer, error) {
	var p Pointer
	if err := json.Unmarshal(b, &p); err != nil {
		return nil, fmt.Errorf("store: pointer: %w", err)
	}
	if err := p.validate(); err != nil {
		return nil, err
	}
	return &p, nil
}

func encodeRecord(v any) ([]byte, error) {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(b, '\n'), nil
}

func (s *FS) recordPath(key string) string {
	return filepath.Join(s.records, filepath.FromSlash(key))
}

// PointerNames returns the names of the pointers of one kind and scope in
// records/ (the tags of an image: "<repo>/tags/<image>/<name>.json"), read
// from the directory, the truth, not the index: at most limit+1 of them, in
// no order, so that a caller tells a scope over its bound from one at it
// without reading more (Plan S rulings S84, S81). What is not a record file
// (a directory of a deeper scope, a name without ".json") is not counted. A
// scope with no pointer has none; a directory that cannot be listed is an
// error.
func (s *FS) PointerNames(ctx context.Context, repo, kind, scope string, limit int) ([]string, error) {
	dir := repo + "/" + kind + "/" + scope
	if err := ValidateRecordKey(dir + "/x" + recordSuffix); err != nil {
		return nil, err
	}
	f, err := os.Open(s.recordPath(dir))
	if err != nil {
		if absent(err) || errors.Is(err, syscall.ENOTDIR) {
			return nil, nil
		}
		return nil, fmt.Errorf("store: records of %s: %w", dir, err)
	}
	defer f.Close()
	var out []string
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		entries, err := f.ReadDir(256)
		for _, e := range entries {
			name, ok := strings.CutSuffix(e.Name(), recordSuffix)
			if !ok || name == "" || !e.Type().IsRegular() {
				continue
			}
			if out = append(out, name); len(out) > limit {
				return out, nil
			}
		}
		if err == io.EOF || len(entries) == 0 && err == nil {
			return out, nil
		}
		if err != nil {
			return nil, fmt.Errorf("store: records of %s: %w", dir, err)
		}
	}
}

// PutRecord writes a record with the commit protocol (hosted spec §5.1): a
// temporary file in tmp/, fsync, rename into records/, then an fsync of every
// directory from the record's up to records/ itself, so that the record, and
// a directory the rename had to create, survive a power cut once PutRecord
// returns. A record replaces the one of its key.
func (s *FS) PutRecord(ctx context.Context, key string, doc []byte) (err error) {
	if err := ValidateRecordKey(key); err != nil {
		return err
	}
	if len(doc) > MaxRecord || !json.Valid(doc) {
		return fmt.Errorf("store: record %s: not a JSON document of at most %d bytes", key, MaxRecord)
	}
	path := s.recordPath(key)
	tmp, err := os.CreateTemp(s.tmp, recordTempPrefix+"*")
	if err != nil {
		return fmt.Errorf("store: record %s: %w", key, err)
	}
	defer func() {
		if err != nil {
			os.Remove(tmp.Name())
			s.prune(filepath.Dir(path), s.records)
		}
	}()
	_, err = tmp.Write(doc)
	if err == nil {
		err = tmp.Sync()
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = s.renameInto(tmp.Name(), path)
	}
	if err == nil {
		err = s.syncDirs(filepath.Dir(path), s.records)
	}
	if err != nil {
		if errors.Is(err, ErrConflict) {
			return fmt.Errorf("%w: record %s", ErrConflict, key)
		}
		return fmt.Errorf("store: record %s: %w", key, err)
	}
	return nil
}

// GetRecord returns the document of a record, or ErrNotFound.
func (s *FS) GetRecord(ctx context.Context, key string) ([]byte, error) {
	if err := ValidateRecordKey(key); err != nil {
		return nil, err
	}
	b, err := readRecord(s.recordPath(key))
	if err != nil {
		if absent(err) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("store: record %s: %w", key, err)
	}
	return b, nil
}

// errNotARecord is readRecord's answer for a path that holds no record: not
// a regular file, or larger than MaxRecord.
var errNotARecord = errors.New("not a record file")

// readRecord reads a record file, refusing anything but a regular file of at
// most MaxRecord bytes.
func readRecord(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if fi.IsDir() {
		// The directory of other records (the tombstones of "a.json/…"
		// where "a" is asked): no record at all, which absent() says.
		return nil, fmt.Errorf("%s: %w", path, syscall.EISDIR)
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("%s: %w", path, errNotARecord)
	}
	b, err := io.ReadAll(io.LimitReader(f, MaxRecord+1))
	if err != nil {
		return nil, err
	}
	if len(b) > MaxRecord {
		return nil, fmt.Errorf("%s: %w", path, errNotARecord)
	}
	return b, nil
}

// DeleteRecord removes a record and the directories it leaves empty. A
// record that is not there is not an error. The directory is synced, so that
// a removed tombstone stays removed.
func (s *FS) DeleteRecord(ctx context.Context, key string) error {
	if err := ValidateRecordKey(key); err != nil {
		return err
	}
	path := s.recordPath(key)
	fi, err := os.Lstat(path)
	if err != nil {
		if absent(err) {
			return nil
		}
		return fmt.Errorf("store: record %s: %w", key, err)
	}
	if fi.IsDir() {
		// Not a record but the directory of others: removing nothing and
		// saying it went would pass for a removal that did not happen.
		return fmt.Errorf("%w: record %s is a directory of other records", ErrConflict, key)
	}
	if err := os.Remove(path); err != nil && !absent(err) {
		return fmt.Errorf("store: record %s: %w", key, err)
	}
	if err := s.syncDirs(filepath.Dir(path), s.records); err != nil && !absent(err) {
		return fmt.Errorf("store: record %s: %w", key, err)
	}
	s.prune(filepath.Dir(path), s.records)
	return nil
}

// DeleteRecords removes a batch of records, in order, as DeleteRecord does
// each (Plan S ruling S103): a record that is not there counts as removed,
// and the first that cannot be removed (a directory of other records, a
// failed removal) stops the batch, the ones after it untouched. Every key
// is checked before anything is removed. Each directory a removal was
// made in, and each parent up to records/, is then synced once for the
// whole batch, not once per record: a delete by digest of a manifest with
// 800 tags spent 16 s in directory syncs under its image's lock (four per
// tag). n is how many records, from the first, are no longer there, which
// holds when the error is the sync's too: they are gone from the tree, and
// only their durability is in doubt, as for DeleteRecord.
func (s *FS) DeleteRecords(ctx context.Context, keys []string) (n int, err error) {
	for _, key := range keys {
		if err := ValidateRecordKey(key); err != nil {
			return 0, err
		}
	}
	var dirs []string
	seen := map[string]bool{}
	for _, key := range keys {
		path := s.recordPath(key)
		fi, lerr := os.Lstat(path)
		switch {
		case lerr != nil && !absent(lerr):
			err = fmt.Errorf("store: record %s: %w", key, lerr)
		case lerr == nil && fi.IsDir():
			err = fmt.Errorf("%w: record %s is a directory of other records", ErrConflict, key)
		case lerr == nil:
			if rerr := os.Remove(path); rerr != nil && !absent(rerr) {
				err = fmt.Errorf("store: record %s: %w", key, rerr)
			}
		}
		if err != nil {
			break
		}
		n++
		if dir := filepath.Dir(path); lerr == nil && !seen[dir] {
			seen[dir] = true
			dirs = append(dirs, dir)
		}
	}
	if serr := s.syncDirSet(dirs, s.records); serr != nil && err == nil {
		err = fmt.Errorf("store: records: %w", serr)
	}
	for _, dir := range dirs {
		s.prune(dir, s.records)
	}
	return n, err
}

// syncDirSet is syncDirs for several directories under one root: each of
// them and each parent up to and including root is synced once, deepest
// first along each chain. A directory that is gone was pruned by another
// removal, which synced its parent; it is not an error.
func (s *FS) syncDirSet(dirs []string, root string) error {
	s.mu.RLock()
	defer s.mu.RUnlock()
	done := map[string]bool{}
	for _, dir := range dirs {
		for !done[dir] {
			done[dir] = true
			if s.fault != nil {
				if err := s.fault("sync", dir); err != nil {
					return err
				}
			}
			if err := syncDir(dir); err != nil && !absent(err) {
				return err
			}
			if dir == root || !strings.HasPrefix(dir, root+string(filepath.Separator)) {
				break
			}
			dir = filepath.Dir(dir)
		}
	}
	return nil
}

// RecordConflict reports whether a record of that key could not be written
// because the tree holds the other half of a file-and-directory pair
// (review I3): ErrConflict when a directory is where the record would be (the
// tombstones of "a.json/…" when "a" is asked), or a record file is where a
// directory of its path would be (the tombstone of "a" when "a.json/b" is
// asked). It looks and creates nothing. A record that is there already is
// no conflict: PutRecord replaces it.
func (s *FS) RecordConflict(ctx context.Context, key string) error {
	if err := ValidateRecordKey(key); err != nil {
		return err
	}
	dir := s.records
	parts := strings.Split(key, "/")
	for i, part := range parts {
		dir = filepath.Join(dir, part)
		fi, err := os.Lstat(dir)
		switch {
		case absent(err):
			return nil
		case err != nil:
			return fmt.Errorf("store: record %s: %w", key, err)
		case i == len(parts)-1 && fi.IsDir(), i < len(parts)-1 && !fi.IsDir():
			return fmt.Errorf("%w: record %s", ErrConflict, key)
		}
	}
	return nil
}

// WalkRecords calls fn for every record under records/. A record that
// vanishes during the walk is skipped; a directory or a record it cannot
// read is passed over, and named in the *UnexaminedError it returns once it
// is over, so that a rebuild or a resync that went on never loses a
// tombstone from the index without a word (Plan R rulings R18, R35).
func (s *FS) WalkRecords(ctx context.Context, fn func(key string, doc []byte) error) error {
	var skipped unexamined
	// repoOf is the repo whose records/<repo> path is under, "" for
	// records/ itself.
	repoOf := func(path string) string {
		rel, err := filepath.Rel(s.records, path)
		if err != nil || rel == "." || strings.HasPrefix(rel, "..") {
			return ""
		}
		repo, _, _ := strings.Cut(filepath.ToSlash(rel), "/")
		return repo
	}
	err := filepath.WalkDir(s.records, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			if absent(err) {
				return nil
			}
			// A directory whose entries could not be listed: which records
			// it holds is unknown.
			skipped.add(Unexamined{Path: path, Dir: d == nil || d.IsDir(), Repo: repoOf(path), Err: fmt.Errorf("store: walk records: %w", err)})
			return nil
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if d.IsDir() || !d.Type().IsRegular() {
			return nil
		}
		rel, err := filepath.Rel(s.records, path)
		if err != nil {
			return fmt.Errorf("store: walk records: %w", err)
		}
		key := filepath.ToSlash(rel)
		if ValidateRecordKey(key) != nil {
			return nil
		}
		doc, err := readRecord(path)
		switch {
		case err == nil:
			return fn(key, doc)
		case absent(err), errors.Is(err, errNotARecord):
			return nil
		}
		skipped.add(Unexamined{Path: path, Repo: repoOf(path), Key: key, Err: fmt.Errorf("store: walk records: %w", err)})
		return nil
	})
	if err != nil {
		return err
	}
	return skipped.err()
}

// syncDirs fsyncs dir and each of its parents up to and including root, so
// that a rename into dir, and every directory MkdirAll created for it, is
// durable. It holds the read side of s.mu, so that prune cannot remove a
// directory between the rename and its sync.
func (s *FS) syncDirs(dir, root string) error {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for {
		if s.fault != nil {
			// A test sees which directories are made durable ("sync").
			if err := s.fault("sync", dir); err != nil {
				return err
			}
		}
		if err := syncDir(dir); err != nil {
			return err
		}
		if dir == root || !strings.HasPrefix(dir, root+string(filepath.Separator)) {
			return nil
		}
		dir = filepath.Dir(dir)
	}
}

// syncDir fsyncs one directory: what makes a rename or a removal in it
// durable.
func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}
