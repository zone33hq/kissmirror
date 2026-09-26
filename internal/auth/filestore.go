package auth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Store is every read and write of an identity (spec §5.3). The file store
// is the one implementation in this step; the HA step adds PostgreSQL behind
// the same interface.
type Store interface {
	// Snapshot is the current state, read without a lock.
	Snapshot() *Snapshot
	// Apply validates a change against the whole store and makes it
	// durable before it returns; a refused change writes nothing.
	Apply(ctx context.Context, ch Change) error
	// NoteTokenUse records in memory that a token was accepted; it is on the
	// hot path, so it only takes a small lock (ruling 7).
	NoteTokenUse(id, ip string, at time.Time)
	// FlushTokenUses writes the noted uses that are later than the tokens'
	// records: every minute and at shutdown.
	FlushTokenUses(ctx context.Context) error
	// Export writes every record, hashes included, never a secret (§5.4).
	Export(ctx context.Context, w io.Writer) error
	// Import loads an export into a store that holds nothing but the two
	// built-in groups; everything is validated before anything is written.
	Import(ctx context.Context, r io.Reader) error
	// Bootstrapped lists the built-in groups this open created, for authz
	// to audit once (ruling 13); nil after the first start.
	Bootstrapped() []Group
}

// The directories of spec §5.1, one per kind of record.
const (
	dirUsers           = "users"
	dirServiceAccounts = "service-accounts"
	dirGroups          = "groups"
	dirTokens          = "tokens"
	// tmpPrefix names the temporary files of the commit protocol. A record's
	// name never begins with '.', so no record can be mistaken for one.
	tmpPrefix = ".tmp-"
	// ExportVersion is the version of the export document.
	ExportVersion = 1
)

// FileStore keeps one JSON file per record under <data>/auth/ (spec §5.1)
// and the whole store in memory as a Snapshot (§5.2). A change takes the one
// writer lock, writes its files with the step-1 commit protocol (a temporary
// file in the same directory, fsync, rename, fsync of the directory), builds
// a new snapshot and swaps it in; readers never lock.
type FileStore struct {
	dir string
	now func() time.Time

	mu           sync.Mutex // one writer
	snap         atomic.Pointer[Snapshot]
	bootstrapped []Group
	anonClosed   bool
	tightened    []string

	usesMu sync.Mutex
	uses   map[string]tokenUse
}

type tokenUse struct {
	at time.Time
	ip string
}

var _ Store = (*FileStore)(nil)

// OpenFileStore opens the store in dir (<data>/auth), creating it and its
// directories (0700) when they do not exist, and the built-in groups when
// they are missing: at the first start, both (ruling 13). A record that
// cannot be read stops the open with its path (spec §5.2): identities are not
// a cache, and starting without one could silently open or close access.
// Temporary files an interrupted write left behind are removed. A directory
// that already exists open to other users is made 0700 (Tightened lists it):
// MkdirAll leaves an existing one as it is, and these hold password hashes.
func OpenFileStore(dir string, now func() time.Time) (*FileStore, error) {
	if now == nil {
		now = time.Now
	}
	var tightened []string
	for _, d := range []string{"", dirUsers, dirServiceAccounts, dirGroups, dirTokens} {
		path := filepath.Join(dir, d)
		if err := os.MkdirAll(path, 0o700); err != nil {
			return nil, fmt.Errorf("auth: %w", err)
		}
		fi, err := os.Stat(path)
		if err != nil {
			return nil, fmt.Errorf("auth: %w", err)
		}
		if fi.Mode().Perm()&0o077 != 0 {
			if err := os.Chmod(path, 0o700); err != nil {
				return nil, fmt.Errorf("auth: %s is open to other users (%v) and cannot be made private: %w", path, fi.Mode().Perm(), err)
			}
			tightened = append(tightened, path)
		}
	}
	r, problems := load(dir, true)
	if len(problems) > 0 {
		err := problems[0]
		if len(problems) > 1 {
			err = fmt.Errorf("%w (and %d more; `kissmirror auth check` lists them)", err, len(problems)-1)
		}
		return nil, err
	}
	s := &FileStore{dir: dir, now: now, uses: map[string]tokenUse{}, tightened: tightened}
	s.snap.Store(newSnapshot(r))
	var missing []Group
	at := now().UTC()
	// A store is "fresh" when load found no record at all (auth spec §5.2,
	// task review): no users, service accounts, tokens, or groups. On fresh
	// open, both built-in groups are created with their normal grants; on a
	// store that already holds any records, a missing admins is recreated as
	// normal, but a missing anonymous is recreated with no grants — closed,
	// never giving read on every repo.
	fresh := len(r.users) == 0 && len(r.sas) == 0 && len(r.tokens) == 0 && len(r.groups) == 0
	for _, g := range builtinGroups(at, fresh) {
		if _, ok := r.groups[g.Name]; !ok {
			missing = append(missing, g)
		}
	}
	// One commit per group, anonymous first (auth spec §5.2, final review):
	// one Apply sorts its groups, which wrote admins.json before
	// anonymous.json, and a crash or a full disk between the two left a
	// store that the next open found non-fresh and whose anonymous it
	// recreated closed: an upgraded instance came up refusing every client.
	// Written first, anonymous is what an interrupted first start leaves.
	for _, g := range missing {
		if err := s.Apply(context.Background(), Change{PutGroups: []Group{g}}); err != nil {
			return nil, err
		}
		s.bootstrapped = append(s.bootstrapped, g)
		if g.Name == AnonymousGroup && len(g.Grants) == 0 {
			s.anonClosed = true
		}
	}
	return s, nil
}

// builtinGroups returns the two built-in groups of spec §4.2: admins with the
// admin right and delete on every repo, and anonymous (auth spec §5.2, task
// review). On a fresh store (no users, service accounts, or tokens found),
// anonymous reads every repo, so that an upgraded instance changes nothing for
// its clients (§2). On a store that already holds records, anonymous is created
// with no grants — closed, never reopening access to all repos when lost and
// recreated by hand.
func builtinGroups(at time.Time, fresh bool) []Group {
	admins := Group{Name: AdminsGroup, Description: "administrators", Admin: true, Grants: map[string]Level{AllRepos: Delete}, CreatedAt: at, UpdatedAt: at}
	anonGrants := map[string]Level{}
	if fresh {
		anonGrants = map[string]Level{AllRepos: Read}
	}
	anon := Group{Name: AnonymousGroup, Description: "requests without credentials", Grants: anonGrants, CreatedAt: at, UpdatedAt: at}
	// Anonymous first: OpenFileStore writes them in this order (final review).
	return []Group{anon, admins}
}

// Check reads every record of dir without opening the store, and returns one
// error per file that would stop the start, each naming its path: `kissmirror
// auth check`. A directory that does not exist holds nothing wrong.
func Check(dir string) []error {
	_, problems := load(dir, false)
	return problems
}

// load reads the whole directory. Every record is checked on its own; what
// it says about the others is not, because nothing an Apply writes can leave
// a reference to nothing (see commit's order) and only a hand edit can. A
// group a principal lists that does not exist is dropped from the record in
// memory, so that it grants nothing and the next write of the record
// repairs it.
func load(dir string, clean bool) (records, []error) {
	r := newRecords()
	var problems []error
	// In the order of their names, so that the first problem is the same
	// from one run to the next.
	for _, kind := range []string{dirGroups, dirServiceAccounts, dirTokens, dirUsers} {
		d := filepath.Join(dir, kind)
		entries, err := os.ReadDir(d)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			problems = append(problems, fmt.Errorf("auth: %w", err))
			continue
		}
		for _, e := range entries {
			name := e.Name()
			path := filepath.Join(d, name)
			if strings.HasPrefix(name, tmpPrefix) {
				if clean && e.Type().IsRegular() {
					if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
						problems = append(problems, fmt.Errorf("auth: %w", err))
					}
				}
				continue
			}
			key, ok := strings.CutSuffix(name, ".json")
			if !ok || strings.HasPrefix(name, ".") {
				continue
			}
			// A symlink or a directory where a record belongs is refused,
			// not skipped: skipping a token or a group changes access as
			// silently as a record that cannot be read, and a symlink would
			// read a record from outside the private directory.
			if !e.Type().IsRegular() {
				problems = append(problems, fmt.Errorf("auth: %s: not a regular file (%v): a record is a file of its own; remove it or put the record in its place", path, e.Type()))
				continue
			}
			if err := r.read(kind, key, path); err != nil {
				problems = append(problems, fmt.Errorf("auth: %s: %w", path, err))
			}
		}
	}
	for name, u := range r.users {
		if kept := r.existingGroups(u.Groups); len(kept) != len(u.Groups) {
			u.Groups = kept
			r.users[name] = u
		}
	}
	for name, a := range r.sas {
		if kept := r.existingGroups(a.Groups); len(kept) != len(a.Groups) {
			a.Groups = kept
			r.sas[name] = a
		}
	}
	return r, problems
}

func (r records) existingGroups(names []string) []string {
	return slices.DeleteFunc(slices.Clone(names), func(g string) bool { _, ok := r.groups[g]; return !ok })
}

// read decodes one file into its map.
func (r records) read(kind, key, path string) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	switch kind {
	case dirUsers:
		var u User
		if err := json.Unmarshal(b, &u); err != nil {
			return err
		}
		u = u.normal()
		if err := checkUser(key, u); err != nil {
			return err
		}
		r.users[key] = u
	case dirServiceAccounts:
		var a ServiceAccount
		if err := json.Unmarshal(b, &a); err != nil {
			return err
		}
		a = a.normal()
		if err := checkServiceAccount(key, a); err != nil {
			return err
		}
		r.sas[key] = a
	case dirGroups:
		var g Group
		if err := json.Unmarshal(b, &g); err != nil {
			return err
		}
		g = g.normal()
		if err := checkGroup(key, g); err != nil {
			return err
		}
		r.groups[key] = g
	case dirTokens:
		var t Token
		if err := json.Unmarshal(b, &t); err != nil {
			return err
		}
		if err := checkToken(key, t); err != nil {
			return err
		}
		r.tokens[key] = t
	}
	return nil
}

// normal gives empty lists and maps rather than nil ones, so that a record
// reads back from its file equal to what was written.
func (u User) normal() User {
	if u.Groups == nil {
		u.Groups = []string{}
	}
	return u
}

func (a ServiceAccount) normal() ServiceAccount {
	if a.Groups == nil {
		a.Groups = []string{}
	}
	return a
}

func (g Group) normal() Group {
	if g.Grants == nil {
		g.Grants = map[string]Level{}
	}
	return g
}

// Snapshot returns the current state.
func (s *FileStore) Snapshot() *Snapshot { return s.snap.Load() }

// Bootstrapped lists the built-in groups this open created, for authz to
// audit once (ruling 13): admins if it was missing, and/or anonymous if it
// was missing. Anonymous is created with no grants if the store already held
// records (auth spec §5.2, task review).
func (s *FileStore) Bootstrapped() []Group { return slices.Clone(s.bootstrapped) }

// AnonymousClosed reports whether this open recreated a missing anonymous
// group with no grants (auth spec §5.2, final review), for the start to warn
// that every repo now needs a token: an instance that was open is closed
// until an administrator grants anonymous read again.
func (s *FileStore) AnonymousClosed() bool { return s.anonClosed }

// Tightened lists the directories this open found open to other users and
// made 0700, for the start to warn about: a sign that the data directory was
// copied or created by hand with a looser umask.
func (s *FileStore) Tightened() []string { return slices.Clone(s.tightened) }

// Apply validates the change against the store it would leave and writes it.
func (s *FileStore) Apply(ctx context.Context, ch Change) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	cur := s.snap.Load()
	next, err := cur.r.apply(ch, s.now().UTC())
	if err != nil {
		return err
	}
	return s.commit(cur.r, next)
}

// apply builds the records a change leaves, or says why it is refused. Puts
// come first, then deletes and their consequences, then every reference of
// what was put or deleted is checked against the result.
func (r records) apply(ch Change, now time.Time) (records, error) {
	next := r.clone()
	seen := map[string]bool{}
	once := func(kind, key string) error {
		if seen[kind+"/"+key] {
			return invalid("%s %q appears twice in one change", strings.TrimSuffix(kind, "s"), key)
		}
		seen[kind+"/"+key] = true
		return nil
	}
	for _, g := range ch.PutGroups {
		g = g.clone().normal()
		if err := errors.Join(once(dirGroups, g.Name), checkGroup(g.Name, g)); err != nil {
			return records{}, err
		}
		next.groups[g.Name] = g
	}
	for _, u := range ch.PutUsers {
		u = u.clone().normal()
		if err := errors.Join(once(dirUsers, u.Name), checkUser(u.Name, u)); err != nil {
			return records{}, err
		}
		next.users[u.Name] = u
	}
	for _, a := range ch.PutServiceAccounts {
		a = a.clone().normal()
		if err := errors.Join(once(dirServiceAccounts, a.Name), checkServiceAccount(a.Name, a)); err != nil {
			return records{}, err
		}
		next.sas[a.Name] = a
	}
	for _, t := range ch.PutTokens {
		if err := errors.Join(once(dirTokens, t.ID), checkToken(t.ID, t)); err != nil {
			return records{}, err
		}
		// A put never takes the last use back. authz puts a copy of the
		// token it read before the change (a revocation) or of an earlier
		// snapshot (Revert), and FlushTokenUses, which takes this lock but
		// not authz's, may have written a later use in between.
		if cur, ok := r.tokens[t.ID]; ok && cur.LastUsedAt.After(t.LastUsedAt) {
			t.LastUsedAt, t.LastUsedIP = cur.LastUsedAt, cur.LastUsedIP
		}
		next.tokens[t.ID] = t
	}

	for _, id := range ch.DeleteTokens {
		if _, ok := next.tokens[id]; !ok {
			return records{}, invalid("there is no token %q", id)
		}
		delete(next.tokens, id)
	}
	for _, name := range ch.DeleteServiceAccounts {
		if _, ok := next.sas[name]; !ok {
			return records{}, invalid("there is no service account %q", name)
		}
		delete(next.sas, name)
	}
	for _, name := range ch.DeleteUsers {
		if _, ok := next.users[name]; !ok {
			return records{}, invalid("there is no user %q", name)
		}
		delete(next.users, name)
		// The owner of a service account is informational: it goes with
		// the user rather than holding the deletion up.
		for sn, a := range next.sas {
			if a.Owner == name {
				a.Owner, a.UpdatedAt = "", now
				next.sas[sn] = a
			}
		}
	}
	for _, name := range ch.DeleteGroups {
		g, ok := next.groups[name]
		switch {
		case !ok:
			return records{}, invalid("there is no group %q", name)
		case g.Builtin():
			return records{}, invalid("the %s group is built in and cannot be deleted", name)
		}
		delete(next.groups, name)
		// Ruling 1: membership is on the principal, so it goes here.
		for un, u := range next.users {
			if slices.Contains(u.Groups, name) {
				u = u.clone()
				u.Groups, u.UpdatedAt = slices.DeleteFunc(u.Groups, func(g string) bool { return g == name }), now
				next.users[un] = u
			}
		}
		for sn, a := range next.sas {
			if slices.Contains(a.Groups, name) {
				a = a.clone()
				a.Groups, a.UpdatedAt = slices.DeleteFunc(a.Groups, func(g string) bool { return g == name }), now
				next.sas[sn] = a
			}
		}
	}

	for _, u := range ch.PutUsers {
		if u, ok := next.users[u.Name]; ok {
			if err := next.checkUserRefs(u); err != nil {
				return records{}, err
			}
		}
	}
	for _, a := range ch.PutServiceAccounts {
		if a, ok := next.sas[a.Name]; ok {
			if err := next.checkServiceAccountRefs(a); err != nil {
				return records{}, err
			}
		}
	}
	for _, t := range ch.PutTokens {
		if t, ok := next.tokens[t.ID]; ok {
			if err := next.checkTokenRefs(t); err != nil {
				return records{}, err
			}
		}
	}
	for _, name := range slices.Concat(ch.DeleteUsers, ch.DeleteServiceAccounts) {
		for _, t := range next.tokens {
			if t.Owner == name {
				return records{}, invalid("%q owns token %s; its tokens go in the same change", name, t.ID)
			}
		}
	}
	return next, nil
}

// commit writes the difference between two states, in an order that no
// crash can turn into a reference to nothing: groups are written before the
// principals that list them and deleted after the principals that listed them
// are rewritten; tokens are deleted before their owners. A write that fails
// leaves the snapshot describing what is on disk, and returns its error.
func (s *FileStore) commit(old, next records) error {
	ch := diff(old, next)
	done := old.clone()
	fail := func(err error) error {
		s.snap.Store(newSnapshot(done))
		return err
	}
	for _, g := range ch.PutGroups {
		if err := s.write(dirGroups, g.Name, g); err != nil {
			return fail(err)
		}
		done.groups[g.Name] = g
	}
	for _, u := range ch.PutUsers {
		if err := s.write(dirUsers, u.Name, u); err != nil {
			return fail(err)
		}
		done.users[u.Name] = u
	}
	for _, a := range ch.PutServiceAccounts {
		if err := s.write(dirServiceAccounts, a.Name, a); err != nil {
			return fail(err)
		}
		done.sas[a.Name] = a
	}
	for _, t := range ch.PutTokens {
		if err := s.write(dirTokens, t.ID, t); err != nil {
			return fail(err)
		}
		done.tokens[t.ID] = t
	}
	for _, id := range ch.DeleteTokens {
		if err := s.remove(dirTokens, id); err != nil {
			return fail(err)
		}
		delete(done.tokens, id)
	}
	for _, name := range ch.DeleteServiceAccounts {
		if err := s.remove(dirServiceAccounts, name); err != nil {
			return fail(err)
		}
		delete(done.sas, name)
	}
	for _, name := range ch.DeleteUsers {
		if err := s.remove(dirUsers, name); err != nil {
			return fail(err)
		}
		delete(done.users, name)
	}
	for _, name := range ch.DeleteGroups {
		if err := s.remove(dirGroups, name); err != nil {
			return fail(err)
		}
		delete(done.groups, name)
	}
	s.snap.Store(newSnapshot(next))
	return nil
}

// diff is the change that turns from into to: every record of to that from
// lacks or holds differently, and every record of from that to lacks, each
// list sorted.
func diff(from, to records) Change {
	var ch Change
	ch.PutGroups, ch.DeleteGroups = diffMap(from.groups, to.groups)
	ch.PutUsers, ch.DeleteUsers = diffMap(from.users, to.users)
	ch.PutServiceAccounts, ch.DeleteServiceAccounts = diffMap(from.sas, to.sas)
	ch.PutTokens, ch.DeleteTokens = diffMap(from.tokens, to.tokens)
	return ch
}

func diffMap[V any](from, to map[string]V) (puts []V, deletes []string) {
	for _, k := range sortedKeys(to) {
		if old, ok := from[k]; !ok || !reflect.DeepEqual(old, to[k]) {
			puts = append(puts, to[k])
		}
	}
	for _, k := range sortedKeys(from) {
		if _, ok := to[k]; !ok {
			deletes = append(deletes, k)
		}
	}
	return puts, deletes
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

// Revert is the change that takes the store from after back to before:
// what authz applies when the audit record of a change cannot be written
// (ruling 8).
func Revert(before, after *Snapshot) Change { return diff(after.r, before.r) }

// write puts one record with the commit protocol. The file is created 0600
// by CreateTemp; the directory is synced after the rename, so that the new
// name survives a power cut.
func (s *FileStore) write(kind, key string, v any) error {
	if writeHook != nil {
		if err := writeHook(kind, key); err != nil {
			return fmt.Errorf("auth: %w", err)
		}
	}
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return fmt.Errorf("auth: %w", err)
	}
	d := filepath.Join(s.dir, kind)
	tmp, err := os.CreateTemp(d, tmpPrefix+"*")
	if err != nil {
		return fmt.Errorf("auth: %w", err)
	}
	_, err = tmp.Write(append(b, '\n'))
	if err == nil {
		err = tmp.Sync()
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp.Name(), filepath.Join(d, key+".json"))
	}
	if err != nil {
		os.Remove(tmp.Name())
		return fmt.Errorf("auth: %w", err)
	}
	return syncDir(d)
}

// writeHook, when a test sets it, runs before every record is written and
// fails the write with its error: how the tests prove the order of the
// bootstrap's writes (auth spec §5.2, final review). Always nil outside tests.
var writeHook func(kind, key string) error

// remove deletes one record; a record already gone is not an error.
func (s *FileStore) remove(kind, key string) error {
	d := filepath.Join(s.dir, kind)
	if err := os.Remove(filepath.Join(d, key+".json")); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("auth: %w", err)
	}
	return syncDir(d)
}

func syncDir(d string) error {
	f, err := os.Open(d)
	if err != nil {
		return fmt.Errorf("auth: %w", err)
	}
	err = f.Sync()
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return fmt.Errorf("auth: sync %s: %w", d, err)
	}
	return nil
}

// NoteTokenUse keeps the latest use of a token in memory.
func (s *FileStore) NoteTokenUse(id, ip string, at time.Time) {
	s.usesMu.Lock()
	if u, ok := s.uses[id]; !ok || at.After(u.at) {
		s.uses[id] = tokenUse{at: at, ip: ip}
	}
	s.usesMu.Unlock()
}

// FlushTokenUses writes the noted uses later than their tokens' records, in
// one commit. A token revoked or deleted meanwhile is written as it now is,
// with its last use, or not at all. Uses that could not be written are kept
// for the next flush.
func (s *FileStore) FlushTokenUses(ctx context.Context) error {
	s.usesMu.Lock()
	uses := s.uses
	s.uses = map[string]tokenUse{}
	s.usesMu.Unlock()
	if len(uses) == 0 {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	cur := s.snap.Load()
	next := cur.r.clone()
	changed := false
	for id, u := range uses {
		t, ok := next.tokens[id]
		if !ok || !u.at.After(t.LastUsedAt) {
			continue
		}
		t.LastUsedAt, t.LastUsedIP = u.at.UTC(), u.ip
		next.tokens[id] = t
		changed = true
	}
	if !changed {
		return nil
	}
	if err := ctx.Err(); err != nil {
		s.renote(uses)
		return err
	}
	if err := s.commit(cur.r, next); err != nil {
		s.renote(uses)
		return err
	}
	return nil
}

func (s *FileStore) renote(uses map[string]tokenUse) {
	for id, u := range uses {
		s.NoteTokenUse(id, u.ip, u.at)
	}
}

// exportDoc is the document of `kissmirror auth export` (spec §5.4).
type exportDoc struct {
	Version         int              `json:"version"`
	Users           []User           `json:"users"`
	ServiceAccounts []ServiceAccount `json:"service_accounts"`
	Groups          []Group          `json:"groups"`
	Tokens          []Token          `json:"tokens"`
}

// Export writes the current state as one JSON document.
func (s *FileStore) Export(ctx context.Context, w io.Writer) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	snap := s.Snapshot()
	doc := exportDoc{Version: ExportVersion, Users: snap.Users(), ServiceAccounts: snap.ServiceAccounts(),
		Groups: snap.Groups(), Tokens: snap.Tokens()}
	if doc.Tokens == nil {
		doc.Tokens = []Token{}
	}
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(doc)
}

// Import loads an export into a store holding only the built-in groups,
// which the document's own versions replace. The document is decoded
// strictly and validated whole, references included, before the first file
// is written.
func (s *FileStore) Import(ctx context.Context, r io.Reader) error {
	dec := json.NewDecoder(r)
	dec.DisallowUnknownFields()
	var doc exportDoc
	if err := dec.Decode(&doc); err != nil {
		return fmt.Errorf("%w: the export does not decode: %v", ErrInvalid, err)
	}
	if doc.Version != ExportVersion {
		return invalid("export version %d is not supported (want %d)", doc.Version, ExportVersion)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	cur := s.snap.Load()
	if !cur.Empty() {
		return ErrNotEmpty
	}
	next, err := cur.r.apply(Change{PutUsers: doc.Users, PutServiceAccounts: doc.ServiceAccounts,
		PutGroups: doc.Groups, PutTokens: doc.Tokens}, s.now().UTC())
	if err != nil {
		return err
	}
	return s.commit(cur.r, next)
}
