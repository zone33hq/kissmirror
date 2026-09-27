package auth

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

// openStore opens a file store in dir with a fixed clock.
func openStore(t *testing.T, dir string) *FileStore {
	t.Helper()
	s, err := OpenFileStore(dir, func() time.Time { return t0 })
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func apply(t *testing.T, s Store, ch Change) {
	t.Helper()
	if err := s.Apply(context.Background(), ch); err != nil {
		t.Fatal(err)
	}
}

func newUser(name string, groups ...string) User {
	if groups == nil {
		groups = []string{}
	}
	return User{Name: name, PasswordHash: testHash, Groups: groups, PasswordChangedAt: t0, CreatedAt: t0, UpdatedAt: t0}
}

func newToken(t *testing.T, owner string) (string, Token) {
	t.Helper()
	secret, id, hash, err := NewToken(owner)
	if err != nil {
		t.Fatal(err)
	}
	return secret, Token{ID: id, Hash: hash, Owner: owner, Name: "ci", CreatedAt: t0, CreatedBy: "root", ExpiresAt: t0.Add(90 * 24 * time.Hour)}
}

// everything is the whole content of a snapshot, for comparisons.
func everything(s *Snapshot) []any {
	return []any{s.Users(), s.ServiceAccounts(), s.Groups(), s.Tokens()}
}

// An empty directory gets the layout of spec §5.1, private, and the two
// built-in groups (ruling 13), which the store reports once for authz to
// audit.
func TestOpenFileStoreCreatesTheLayoutAndTheBuiltinGroups(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "auth")
	s := openStore(t, dir)
	for _, d := range []string{"", "users", "service-accounts", "groups", "tokens"} {
		fi, err := os.Stat(filepath.Join(dir, d))
		if err != nil || !fi.IsDir() || fi.Mode().Perm() != 0o700 {
			t.Errorf("%s: %v, %v", d, fi.Mode(), err)
		}
	}
	created := s.Bootstrapped()
	// Anonymous first: the bootstrap writes it before admins (auth spec
	// §5.2, final review).
	if len(created) != 2 || created[0].Name != AnonymousGroup || created[1].Name != AdminsGroup {
		t.Fatalf("bootstrapped %v", created)
	}
	anon, ok := s.Snapshot().Group(AnonymousGroup)
	if !ok || anon.Admin || !sameGrants(anon.Grants, map[string]Level{AllRepos: Read}) || !anon.CreatedAt.Equal(t0) {
		t.Fatalf("anonymous: %+v", anon)
	}
	admins, ok := s.Snapshot().Group(AdminsGroup)
	if !ok || !admins.Admin || !sameGrants(admins.Grants, map[string]Level{AllRepos: Delete}) {
		t.Fatalf("admins: %+v", admins)
	}
	fi, err := os.Stat(filepath.Join(dir, "groups", "anonymous.json"))
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("anonymous.json: %v, %v", fi.Mode(), err)
	}
	// A second open creates nothing and reports nothing.
	again := openStore(t, dir)
	if len(again.Bootstrapped()) != 0 {
		t.Fatalf("bootstrapped again: %v", again.Bootstrapped())
	}
	// A built-in group removed by hand comes back, and is reported.
	os.Remove(filepath.Join(dir, "groups", "admins.json"))
	third := openStore(t, dir)
	if b := third.Bootstrapped(); len(b) != 1 || b[0].Name != AdminsGroup {
		t.Fatalf("bootstrapped after a removal: %v", b)
	}
}

// The first start writes anonymous before admins, each in its own commit
// (auth spec §5.2, final review): a crash or a full disk after the first
// write leaves anonymous.json alone, never admins.json alone, which would
// make the next open non-fresh and recreate anonymous closed, so that an
// upgraded instance came up refusing every client.
func TestFirstOpenWritesAnonymousBeforeAdmins(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "auth")
	var written []string
	writeHook = func(kind, key string) error {
		written = append(written, kind+"/"+key)
		if len(written) == 2 {
			return errors.New("no space left on device")
		}
		return nil
	}
	t.Cleanup(func() { writeHook = nil })
	if _, err := OpenFileStore(dir, func() time.Time { return t0 }); err == nil {
		t.Fatal("the open succeeded although the second write failed")
	}
	if want := []string{"groups/anonymous", "groups/admins"}; !slices.Equal(written, want) {
		t.Fatalf("writes %v, want %v", written, want)
	}
	if _, err := os.Stat(filepath.Join(dir, "groups", "anonymous.json")); err != nil {
		t.Fatalf("anonymous.json after the interrupted start: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "groups", "admins.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("admins.json after the interrupted start: %v", err)
	}
}

// What an interrupted first start leaves, groups/anonymous.json alone, opens
// with anonymous still reading every repo and admins recreated (auth spec
// §5.2, final review): the instance stays open to its clients.
func TestInterruptedFirstStartKeepsAnonymousOpen(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "auth")
	if err := os.MkdirAll(filepath.Join(dir, "groups"), 0o700); err != nil {
		t.Fatal(err)
	}
	anon := Group{Name: AnonymousGroup, Description: "requests without credentials", Grants: map[string]Level{AllRepos: Read}, CreatedAt: t0, UpdatedAt: t0}
	b, _ := json.MarshalIndent(anon, "", "  ")
	if err := os.WriteFile(filepath.Join(dir, "groups", "anonymous.json"), append(b, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	s := openStore(t, dir)
	got, ok := s.Snapshot().Group(AnonymousGroup)
	if !ok || !sameGrants(got.Grants, map[string]Level{AllRepos: Read}) {
		t.Fatalf("anonymous: %+v", got)
	}
	admins, ok := s.Snapshot().Group(AdminsGroup)
	if !ok || !admins.Admin || !sameGrants(admins.Grants, map[string]Level{AllRepos: Delete}) {
		t.Fatalf("admins: %+v", admins)
	}
	if b := s.Bootstrapped(); len(b) != 1 || b[0].Name != AdminsGroup {
		t.Fatalf("bootstrapped %v, want [admins]", b)
	}
	if s.AnonymousClosed() {
		t.Fatal("AnonymousClosed after a recreation of admins only")
	}
}

func sameGrants(a, b map[string]Level) bool { return reflect.DeepEqual(a, b) }

// A store that already has records (users, service accounts, tokens, or groups)
// reopens with a missing anonymous group that has no grants: closed, never '*:
// read'. This prevents accidentally reopening access to all repos when anonymous
// is lost (spec §5.2).
func TestMissingAnonymousInStoredWithRecords(t *testing.T) {
	dir := t.TempDir()
	s := openStore(t, dir)
	// Add a record: a user.
	apply(t, s, Change{PutUsers: []User{newUser("alice")}})
	// Remove the anonymous group file by hand.
	os.Remove(filepath.Join(dir, "groups", "anonymous.json"))
	// Reopen: anonymous should come back with no grants.
	s2 := openStore(t, dir)
	anon, ok := s2.Snapshot().Group(AnonymousGroup)
	if !ok {
		t.Fatal("anonymous group missing after reopen")
	}
	if !sameGrants(anon.Grants, map[string]Level{}) {
		t.Fatalf("anonymous grants are %v, want empty", anon.Grants)
	}
	// Bootstrapped() reports the recreated group.
	if b := s2.Bootstrapped(); len(b) != 1 || b[0].Name != AnonymousGroup {
		t.Fatalf("bootstrapped: %v, want [anonymous]", b)
	}
	// And the start can warn that it came back closed (final review).
	if !s2.AnonymousClosed() {
		t.Fatal("AnonymousClosed is false after a closed recreation")
	}
	if openStore(t, dir).AnonymousClosed() {
		t.Fatal("AnonymousClosed on an open that created nothing")
	}
	// Rights(auth.Anonymous) gives None on every repo.
	if got := s2.Snapshot().Rights(Anonymous).Level("pypi", false); got != None {
		t.Fatalf("Anonymous's level on pypi: %v, want None", got)
	}
	if got := s2.Snapshot().Rights(Anonymous).Level("*", false); got != None {
		t.Fatalf("Anonymous's level on *: %v, want None", got)
	}

	// A store that holds only custom groups (no users, SAs, tokens, or
	// built-in groups) is not fresh either: both built-in groups come back
	// closed (spec §5.2, task review).
	t.Run("only custom group", func(t *testing.T) {
		dir2 := t.TempDir()
		s3 := openStore(t, dir2)
		// Add only a custom group.
		apply(t, s3, Change{PutGroups: []Group{{Name: "dev", Grants: map[string]Level{"pypi": Write}, CreatedAt: t0, UpdatedAt: t0}}})
		// Remove both built-in group files by hand.
		os.Remove(filepath.Join(dir2, "groups", "anonymous.json"))
		os.Remove(filepath.Join(dir2, "groups", "admins.json"))
		// Reopen: both built-ins come back, anonymous closed.
		s4 := openStore(t, dir2)
		anon, ok := s4.Snapshot().Group(AnonymousGroup)
		if !ok {
			t.Fatal("anonymous group missing after reopen")
		}
		if !sameGrants(anon.Grants, map[string]Level{}) {
			t.Fatalf("anonymous grants are %v, want empty", anon.Grants)
		}
		admins, ok := s4.Snapshot().Group(AdminsGroup)
		if !ok {
			t.Fatal("admins group missing after reopen")
		}
		if !admins.Admin || !sameGrants(admins.Grants, map[string]Level{AllRepos: Delete}) {
			t.Fatalf("admins: %+v", admins)
		}
		// Bootstrapped() reports both.
		b := s4.Bootstrapped()
		if len(b) != 2 {
			t.Fatalf("bootstrapped: %v, want 2 groups", b)
		}
		// Rights(auth.Anonymous) gives None on every repo.
		if got := s4.Snapshot().Rights(Anonymous).Level("pypi", false); got != None {
			t.Fatalf("Anonymous's level on pypi: %v, want None", got)
		}
	})
}

// Every kind of change, and the two consequences the store applies itself.
func TestApplyEveryChange(t *testing.T) {
	dir := t.TempDir()
	s := openStore(t, dir)
	_, tok := newToken(t, "alice")
	apply(t, s, Change{
		PutGroups:          []Group{{Name: "dev", Grants: map[string]Level{"pypi": Write}, CreatedAt: t0, UpdatedAt: t0}},
		PutUsers:           []User{newUser("alice", "dev")},
		PutServiceAccounts: []ServiceAccount{{Name: "ci", Owner: "alice", Groups: []string{"dev"}, CreatedAt: t0, UpdatedAt: t0}},
		PutTokens:          []Token{tok},
	})
	snap := s.Snapshot()
	if _, ok := snap.User("alice"); !ok {
		t.Fatal("alice")
	}
	if got, _ := snap.Token(tok.ID); !reflect.DeepEqual(got, tok) {
		t.Fatalf("token %+v", got)
	}
	if snap.Rights(Principal{Name: "ci", Kind: KindServiceAccount}).Level("pypi", false) != Write {
		t.Fatal("ci's rights")
	}
	for _, p := range []string{"users/alice.json", "service-accounts/ci.json", "groups/dev.json", "tokens/" + tok.ID + ".json"} {
		if _, err := os.Stat(filepath.Join(dir, p)); err != nil {
			t.Error(err)
		}
	}
	// A put replaces the record whole.
	u := newUser("alice", "dev")
	u.Disabled = true
	apply(t, s, Change{PutUsers: []User{u}})
	if got, _ := s.Snapshot().User("alice"); !got.Disabled {
		t.Fatal("the put did not replace alice")
	}

	// A group's deletion removes it from every principal that names it.
	apply(t, s, Change{DeleteGroups: []string{"dev"}})
	snap = s.Snapshot()
	if got, _ := snap.User("alice"); len(got.Groups) != 0 || !got.UpdatedAt.Equal(t0) {
		t.Fatalf("alice after dev's deletion: %+v", got)
	}
	if got, _ := snap.ServiceAccount("ci"); len(got.Groups) != 0 {
		t.Fatalf("ci after dev's deletion: %+v", got)
	}
	if _, err := os.Stat(filepath.Join(dir, "groups", "dev.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("dev.json: %v", err)
	}

	// A principal that still owns a token cannot go alone.
	err := s.Apply(context.Background(), Change{DeleteUsers: []string{"alice"}})
	if !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "owns token "+tok.ID) {
		t.Fatalf("deleting alice with her token: %v", err)
	}
	// With its tokens, it goes, and a service account it owned loses its owner.
	apply(t, s, Change{DeleteUsers: []string{"alice"}, DeleteTokens: []string{tok.ID}})
	snap = s.Snapshot()
	if _, ok := snap.User("alice"); ok {
		t.Fatal("alice is still there")
	}
	if _, ok := snap.Token(tok.ID); ok {
		t.Fatal("the token is still there")
	}
	if got, _ := snap.ServiceAccount("ci"); got.Owner != "" {
		t.Fatalf("ci still names its deleted owner: %+v", got)
	}
	apply(t, s, Change{DeleteServiceAccounts: []string{"ci"}})
	if len(s.Snapshot().ServiceAccounts()) != 0 {
		t.Fatal("ci is still there")
	}
}

// Everything a change could get wrong is refused, and nothing is written.
func TestApplyRefusesInvalidChanges(t *testing.T) {
	dir := t.TempDir()
	s := openStore(t, dir)
	_, tok := newToken(t, "alice")
	apply(t, s, Change{PutUsers: []User{newUser("alice")}, PutTokens: []Token{tok},
		PutServiceAccounts: []ServiceAccount{{Name: "ci", Groups: []string{}, CreatedAt: t0, UpdatedAt: t0}}})
	_, other := newToken(t, "alice")
	bob := newUser("bob")
	bob.PasswordHash = "plain"
	cases := map[string]Change{
		"bad user name":            {PutUsers: []User{newUser("Bob")}},
		"reserved user name":       {PutUsers: []User{newUser("root")}},
		"path in a name":           {PutUsers: []User{newUser("../x")}},
		"unknown group":            {PutUsers: []User{newUser("bob", "nope")}},
		"member of anonymous":      {PutUsers: []User{newUser("bob", AnonymousGroup)}},
		"duplicate group":          {PutUsers: []User{newUser("bob", AdminsGroup, AdminsGroup)}},
		"no password hash":         {PutUsers: []User{bob}},
		"name of a service acct":   {PutUsers: []User{newUser("ci")}},
		"sa named as a user":       {PutServiceAccounts: []ServiceAccount{{Name: "alice", Groups: []string{}}}},
		"sa owner unknown":         {PutServiceAccounts: []ServiceAccount{{Name: "x", Owner: "nobody", Groups: []string{}}}},
		"sa description control":   {PutServiceAccounts: []ServiceAccount{{Name: "x", Description: "a\nb", Groups: []string{}}}},
		"bad group name":           {PutGroups: []Group{{Name: "Dev", Grants: map[string]Level{}}}},
		"bad grant repo":           {PutGroups: []Group{{Name: "dev", Grants: map[string]Level{"Py/Pi": Read}}}},
		"grant of none":            {PutGroups: []Group{{Name: "dev", Grants: map[string]Level{"pypi": None}}}},
		"grant out of range":       {PutGroups: []Group{{Name: "dev", Grants: map[string]Level{"pypi": Level(9)}}}},
		"anonymous writes":         {PutGroups: []Group{{Name: AnonymousGroup, Grants: map[string]Level{"pypi": Write}}}},
		"anonymous admin":          {PutGroups: []Group{{Name: AnonymousGroup, Admin: true, Grants: map[string]Level{}}}},
		"delete a builtin group":   {DeleteGroups: []string{AdminsGroup}},
		"delete an unknown user":   {DeleteUsers: []string{"nobody"}},
		"token of nobody":          {PutTokens: []Token{{ID: other.ID, Hash: other.Hash, Owner: "nobody", ExpiresAt: t0}}},
		"token id not its hash":    {PutTokens: []Token{{ID: "000000000000", Hash: other.Hash, Owner: "alice", ExpiresAt: t0}}},
		"token without expiry":     {PutTokens: []Token{{ID: other.ID, Hash: other.Hash, Owner: "alice"}}},
		"token hash not hex":       {PutTokens: []Token{{ID: "zzzzzzzzzzzz", Hash: strings.Repeat("z", 64), Owner: "alice", ExpiresAt: t0}}},
		"token name too long":      {PutTokens: []Token{{ID: other.ID, Hash: other.Hash, Owner: "alice", ExpiresAt: t0, Name: strings.Repeat("n", MaxTokenName+1)}}},
		"user and its tokens kept": {DeleteUsers: []string{"alice"}},
	}
	before := everything(s.Snapshot())
	for name, ch := range cases {
		if err := s.Apply(context.Background(), ch); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v, want ErrInvalid", name, err)
		}
	}
	if after := everything(s.Snapshot()); !reflect.DeepEqual(before, after) {
		t.Fatal("a refused change changed the snapshot")
	}
	again := openStore(t, dir)
	if after := everything(again.Snapshot()); !reflect.DeepEqual(before, after) {
		t.Fatal("a refused change was written")
	}
}

// What was applied is what a restart reads back.
func TestFileStoreRestart(t *testing.T) {
	dir := t.TempDir()
	s := openStore(t, dir)
	_, tok := newToken(t, "ci")
	tok.ReadOnly = true
	apply(t, s, Change{
		PutGroups:          []Group{{Name: "dev", Description: "developers", Grants: map[string]Level{"pypi": Write, AllRepos: Read}, CreatedAt: t0, UpdatedAt: t0}},
		PutUsers:           []User{newUser("alice", "dev", AdminsGroup)},
		PutServiceAccounts: []ServiceAccount{{Name: "ci", Description: "the runners", Owner: "alice", Groups: []string{"dev"}, CreatedAt: t0, UpdatedAt: t0}},
		PutTokens:          []Token{tok},
	})
	again := openStore(t, dir)
	if a, b := everything(s.Snapshot()), everything(again.Snapshot()); !reflect.DeepEqual(a, b) {
		t.Fatalf("restart:\n%v\n%v", a, b)
	}
}

// A crash between the temporary file and the rename leaves a temporary file
// the store ignores and removes at open; the record is the previous one.
func TestFileStoreIgnoresAndRemovesTemporaryFiles(t *testing.T) {
	dir := t.TempDir()
	s := openStore(t, dir)
	apply(t, s, Change{PutUsers: []User{newUser("alice")}})
	leftover := filepath.Join(dir, "users", ".tmp-12345")
	if err := os.WriteFile(leftover, []byte(`{"name":"alice","disab`), 0o600); err != nil {
		t.Fatal(err)
	}
	again := openStore(t, dir)
	if _, ok := again.Snapshot().User("alice"); !ok {
		t.Fatal("alice is gone")
	}
	if _, err := os.Stat(leftover); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the temporary file is still there: %v", err)
	}
	if problems := Check(dir); len(problems) != 0 {
		t.Fatalf("check: %v", problems)
	}
}

// A record that cannot be read stops the start with its path (spec §5.2),
// and Check reports every such file without opening the store.
func TestUnreadableRecordsStopTheStart(t *testing.T) {
	dir := t.TempDir()
	s := openStore(t, dir)
	apply(t, s, Change{PutUsers: []User{newUser("alice"), newUser("bob")}})
	bad := map[string]string{
		"users/alice.json":           `{"name": "alice", `,
		"users/bob.json":             `{"name": "carol", "password_hash": "` + testHash + `", "groups": []}`,
		"groups/dev.json":            `{"name": "dev", "grants": {"pypi": "admin"}}`,
		"tokens/abc.json":            `[]`,
		"service-accounts/Bad.json":  `{"name": "Bad", "groups": []}`,
		"service-accounts/good.json": `{"name": "good", "groups": [], "created_at": "2026-09-25T12:00:00Z", "updated_at": "2026-09-25T12:00:00Z"}`,
	}
	for p, body := range bad {
		if err := os.WriteFile(filepath.Join(dir, p), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	_, err := OpenFileStore(dir, func() time.Time { return t0 })
	if err == nil {
		t.Fatal("the store opened with unreadable records")
	}
	problems := Check(dir)
	var paths []string
	for _, p := range problems {
		for f := range bad {
			if strings.Contains(p.Error(), filepath.Join(dir, f)) {
				paths = append(paths, f)
			}
		}
	}
	slices.Sort(paths)
	want := []string{"groups/dev.json", "service-accounts/Bad.json", "tokens/abc.json", "users/alice.json", "users/bob.json"}
	if !slices.Equal(paths, want) {
		t.Fatalf("check reported %v\n%v", paths, problems)
	}
	if !strings.Contains(err.Error(), filepath.Join(dir, "groups/dev.json")) {
		t.Fatalf("open's error does not name the first bad file: %v", err)
	}
}

// A record is a file of its own: a symlink or a directory where a record
// belongs stops the start, named, rather than being skipped (a skipped
// token or group would change access silently, spec §5.2); Check reports
// it too.
func TestNonRegularRecordsStopTheStart(t *testing.T) {
	for name, plant := range map[string]func(path string) error{
		"symlink": func(path string) error {
			target := filepath.Join(filepath.Dir(filepath.Dir(path)), "elsewhere.json")
			if err := os.WriteFile(target, []byte(`{}`), 0o600); err != nil {
				return err
			}
			return os.Symlink(target, path)
		},
		"directory": func(path string) error { return os.Mkdir(path, 0o700) },
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			openStore(t, dir)
			path := filepath.Join(dir, "groups", "dev.json")
			if err := plant(path); err != nil {
				t.Fatal(err)
			}
			_, err := OpenFileStore(dir, func() time.Time { return t0 })
			if err == nil || !strings.Contains(err.Error(), path) || !strings.Contains(err.Error(), "not a regular file") {
				t.Fatalf("open: %v", err)
			}
			if problems := Check(dir); len(problems) != 1 || !strings.Contains(problems[0].Error(), path) {
				t.Fatalf("check: %v", problems)
			}
		})
	}
}

// An existing auth/ directory, or one of its own, that others can enter is
// made private at open (0700, spec §5.1: it holds the password hashes), and
// the store says which it tightened, for the start to warn.
func TestOpenFileStoreTightensLooseDirectories(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "auth")
	openStore(t, dir)
	for _, d := range []string{"", "tokens"} {
		if err := os.Chmod(filepath.Join(dir, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	s := openStore(t, dir)
	for _, d := range []string{"", "tokens"} {
		if fi, err := os.Stat(filepath.Join(dir, d)); err != nil || fi.Mode().Perm() != 0o700 {
			t.Errorf("%q: %v, %v", d, fi.Mode(), err)
		}
	}
	if got, want := s.Tightened(), []string{dir, filepath.Join(dir, "tokens")}; !slices.Equal(got, want) {
		t.Errorf("tightened %v, want %v", got, want)
	}
	if again := openStore(t, dir); len(again.Tightened()) != 0 {
		t.Errorf("tightened again: %v", again.Tightened())
	}
}

// Export writes every record, hashes included; Import into an empty store
// gives the same store (spec §5.4, acceptance 7).
func TestExportImportRoundTrip(t *testing.T) {
	s := openStore(t, t.TempDir())
	_, tok := newToken(t, "alice")
	// A scoped token travels with its scope (hosted spec §7.2): an import
	// that dropped it would widen the token.
	_, scoped := newToken(t, "ci")
	scoped.Repos = []string{"apps", "tools"}
	anon, _ := s.Snapshot().Group(AnonymousGroup)
	anon.Grants = map[string]Level{"pypi": Read}
	apply(t, s, Change{
		PutGroups:          []Group{anon, {Name: "dev", Grants: map[string]Level{"pypi": Write}, CreatedAt: t0, UpdatedAt: t0}},
		PutUsers:           []User{newUser("alice", "dev")},
		PutServiceAccounts: []ServiceAccount{{Name: "ci", Owner: "alice", Groups: []string{"dev"}, CreatedAt: t0, UpdatedAt: t0}},
		PutTokens:          []Token{tok, scoped},
	})
	var out bytes.Buffer
	if err := s.Export(context.Background(), &out); err != nil {
		t.Fatal(err)
	}
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(out.Bytes(), &doc); err != nil || string(doc["version"]) != "1" {
		t.Fatalf("export: %v\n%s", err, out.String())
	}
	for _, k := range []string{"users", "service_accounts", "groups", "tokens"} {
		if doc[k] == nil {
			t.Errorf("export lacks %s", k)
		}
	}
	if !strings.Contains(out.String(), tok.Hash) || !strings.Contains(out.String(), testHash) {
		t.Error("export lacks the hashes")
	}

	dir := t.TempDir()
	fresh := openStore(t, dir)
	if err := fresh.Import(context.Background(), bytes.NewReader(out.Bytes())); err != nil {
		t.Fatal(err)
	}
	if a, b := everything(s.Snapshot()), everything(fresh.Snapshot()); !reflect.DeepEqual(a, b) {
		t.Fatalf("import:\n%v\n%v", a, b)
	}
	if a, b := everything(s.Snapshot()), everything(openStore(t, dir).Snapshot()); !reflect.DeepEqual(a, b) {
		t.Fatal("the import was not written")
	}
	if got, _ := openStore(t, dir).Snapshot().Token(scoped.ID); !slices.Equal(got.Repos, []string{"apps", "tools"}) {
		t.Fatalf("the imported token's scope is %v", got.Repos)
	}
	// A store that holds anything is refused.
	if err := fresh.Import(context.Background(), bytes.NewReader(out.Bytes())); !errors.Is(err, ErrNotEmpty) {
		t.Fatalf("import into a non-empty store: %v", err)
	}
}

// An import is validated whole before anything is written.
func TestImportValidatesEverythingFirst(t *testing.T) {
	cases := map[string]string{
		"version":        `{"version": 2, "users": [], "service_accounts": [], "groups": [], "tokens": []}`,
		"unknown field":  `{"version": 1, "users": [], "service_accounts": [], "groups": [], "tokens": [], "extra": 1}`,
		"dangling group": `{"version": 1, "users": [{"name": "bob", "password_hash": "` + testHash + `", "groups": ["nope"]}], "service_accounts": [], "groups": [], "tokens": []}`,
		"bad name":       `{"version": 1, "users": [{"name": "Bob", "password_hash": "` + testHash + `", "groups": []}], "service_accounts": [], "groups": [], "tokens": []}`,
		"duplicate":      `{"version": 1, "users": [{"name": "bob", "password_hash": "` + testHash + `", "groups": []}, {"name": "bob", "password_hash": "` + testHash + `", "groups": []}], "service_accounts": [], "groups": [], "tokens": []}`,
		"not json":       `{`,
	}
	for name, doc := range cases {
		dir := t.TempDir()
		s := openStore(t, dir)
		before := everything(s.Snapshot())
		if err := s.Import(context.Background(), strings.NewReader(doc)); err == nil {
			t.Errorf("%s: imported", name)
		}
		if after := everything(openStore(t, dir).Snapshot()); !reflect.DeepEqual(before, after) {
			t.Errorf("%s: a refused import wrote something", name)
		}
	}
}

// Last use is kept in memory and written by FlushTokenUses, later uses only
// (ruling 7).
func TestTokenUses(t *testing.T) {
	dir := t.TempDir()
	s := openStore(t, dir)
	_, tok := newToken(t, "alice")
	apply(t, s, Change{PutUsers: []User{newUser("alice")}, PutTokens: []Token{tok}})
	ctx := context.Background()

	s.NoteTokenUse(tok.ID, "10.0.0.1", t0.Add(time.Minute))
	s.NoteTokenUse(tok.ID, "10.0.0.2", t0.Add(2*time.Minute))
	s.NoteTokenUse(tok.ID, "10.0.0.3", t0.Add(90*time.Second)) // older: ignored
	s.NoteTokenUse("000000000000", "10.0.0.9", t0)             // unknown: ignored at flush
	if got, _ := s.Snapshot().Token(tok.ID); !got.LastUsedAt.IsZero() {
		t.Fatal("last use written before the flush")
	}
	if err := s.FlushTokenUses(ctx); err != nil {
		t.Fatal(err)
	}
	got, _ := openStore(t, dir).Snapshot().Token(tok.ID)
	if !got.LastUsedAt.Equal(t0.Add(2*time.Minute)) || got.LastUsedIP != "10.0.0.2" {
		t.Fatalf("last use: %v from %q", got.LastUsedAt, got.LastUsedIP)
	}
	// A flush with nothing new writes nothing.
	info, _ := os.Stat(filepath.Join(dir, "tokens", tok.ID+".json"))
	os.Chtimes(filepath.Join(dir, "tokens", tok.ID+".json"), t0, t0)
	if err := s.FlushTokenUses(ctx); err != nil {
		t.Fatal(err)
	}
	if again, _ := os.Stat(filepath.Join(dir, "tokens", tok.ID+".json")); !again.ModTime().Equal(t0) || info == nil {
		t.Fatal("an empty flush rewrote the token")
	}
	// A token deleted before the flush is not written back.
	s.NoteTokenUse(tok.ID, "10.0.0.4", t0.Add(time.Hour))
	apply(t, s, Change{DeleteTokens: []string{tok.ID}})
	if err := s.FlushTokenUses(ctx); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.Snapshot().Token(tok.ID); ok {
		t.Fatal("the flush brought a deleted token back")
	}
}

// Revert gives the change that takes a snapshot back to an earlier one:
// what authz applies when an audit record cannot be written (ruling 8).
func TestRevert(t *testing.T) {
	s := openStore(t, t.TempDir())
	_, tok := newToken(t, "alice")
	apply(t, s, Change{
		PutGroups: []Group{{Name: "dev", Grants: map[string]Level{"pypi": Write}, CreatedAt: t0, UpdatedAt: t0}},
		PutUsers:  []User{newUser("alice", "dev")}, PutTokens: []Token{tok},
	})
	before := s.Snapshot()
	u := newUser("bob")
	apply(t, s, Change{DeleteGroups: []string{"dev"}, PutUsers: []User{u}, DeleteUsers: []string{"alice"}, DeleteTokens: []string{tok.ID}})
	back := Revert(before, s.Snapshot())
	apply(t, s, back)
	if a, b := everything(before), everything(s.Snapshot()); !reflect.DeepEqual(a, b) {
		t.Fatalf("revert:\n%v\n%v", a, b)
	}
	if !Revert(before, s.Snapshot()).Empty() {
		t.Fatal("a snapshot differs from itself")
	}
}

// A token put never takes the token's last use back. authz puts a copy of
// the token it read before the change (a revocation) or of an earlier
// snapshot (Revert), and a flush of a later use can land in between: the
// put keeps the later use, and changes the rest.
func TestAPutKeepsTheLaterLastUse(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	s := openStore(t, dir)
	_, tok := newToken(t, "alice")
	apply(t, s, Change{PutUsers: []User{newUser("alice")}, PutTokens: []Token{tok}})
	used := func(want time.Time, ip string) {
		t.Helper()
		for _, snap := range []*Snapshot{s.Snapshot(), openStore(t, dir).Snapshot()} {
			if got, _ := snap.Token(tok.ID); !got.LastUsedAt.Equal(want) || got.LastUsedIP != ip {
				t.Fatalf("last use %v from %q, want %v from %q", got.LastUsedAt, got.LastUsedIP, want, ip)
			}
		}
	}

	// A revocation: read, a flush, then the put.
	before := s.Snapshot()
	stale, _ := before.Token(tok.ID)
	s.NoteTokenUse(tok.ID, "10.0.0.7", t0.Add(time.Hour))
	if err := s.FlushTokenUses(ctx); err != nil {
		t.Fatal(err)
	}
	stale.RevokedAt, stale.RevokedBy = t0.Add(2*time.Hour), "root"
	apply(t, s, Change{PutTokens: []Token{stale}})
	if got, _ := s.Snapshot().Token(tok.ID); !got.RevokedAt.Equal(t0.Add(2 * time.Hour)) {
		t.Fatalf("not revoked: %+v", got)
	}
	used(t0.Add(time.Hour), "10.0.0.7")

	// A rollback to the snapshot before it, after a later use.
	s.NoteTokenUse(tok.ID, "10.0.0.8", t0.Add(3*time.Hour))
	if err := s.FlushTokenUses(ctx); err != nil {
		t.Fatal(err)
	}
	apply(t, s, Revert(before, s.Snapshot()))
	if got, _ := s.Snapshot().Token(tok.ID); !got.RevokedAt.IsZero() {
		t.Fatalf("the revocation was not rolled back: %+v", got)
	}
	used(t0.Add(3*time.Hour), "10.0.0.8")
}

// Preview is the snapshot a change would leave, validated, with nothing
// written: what authz checks its guards against (the last admin, the self
// guards of spec §4.2).
func TestPreview(t *testing.T) {
	dir := t.TempDir()
	s := openStore(t, dir)
	apply(t, s, Change{PutUsers: []User{newUser("carol", AdminsGroup)}})
	cur := s.Snapshot()
	u := newUser("carol")
	next, err := cur.Preview(Change{PutUsers: []User{u}}, t0)
	if err != nil {
		t.Fatal(err)
	}
	if !cur.Rights(user("carol")).Admin() || next.Rights(user("carol")).Admin() {
		t.Fatal("the preview is not the change")
	}
	if got, _ := openStore(t, dir).Snapshot().User("carol"); len(got.Groups) != 1 {
		t.Fatal("the preview wrote the change")
	}
	if _, err := cur.Preview(Change{DeleteGroups: []string{AdminsGroup}}, t0); !errors.Is(err, ErrInvalid) {
		t.Fatalf("an invalid preview: %v", err)
	}
}
