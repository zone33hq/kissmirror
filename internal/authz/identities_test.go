package authz

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zone33hq/kissmirror/internal/audit"
	"github.com/zone33hq/kissmirror/internal/auth"
)

// Sign-in (spec §7.1): root with the configured password, users with
// theirs; every attempt audited, the name tried included, the password never.
func TestLogin(t *testing.T) {
	h := newHarness(t)
	h.users(t, map[string][]string{"dave": nil})
	must(t, h.s.CreateUser(ctx, root, "alice", "alice-password-long", nil))
	must(t, h.s.DisableUser(ctx, root, "dave"))

	p, mustChange, err := h.s.Login(ctx, "root", rootPassword, "10.0.0.1")
	if err != nil || !reflect.DeepEqual(p, auth.Root) || mustChange {
		t.Fatalf("root: %+v, %v, %v", p, mustChange, err)
	}
	r := h.last(t)
	checkRecord(t, r, "root", audit.ActionLogin, "", audit.ResultOK)
	if r.Via != audit.ViaUI || r.IP != "10.0.0.1" || r.ActorKind != "root" {
		t.Fatalf("root's record: %+v", r)
	}

	// A user created by an admin must change their password first.
	p, mustChange, err = h.s.Login(ctx, "alice", "alice-password-long", "10.0.0.1")
	if err != nil || p.Name != "alice" || p.Kind != auth.KindUser || !mustChange {
		t.Fatalf("alice: %+v, %v, %v", p, mustChange, err)
	}
	checkRecord(t, h.last(t), "alice", audit.ActionLogin, "", audit.ResultOK)
	if h.last(t).Detail["must_change"] != true {
		t.Fatalf("must_change is not in the record: %+v", h.last(t))
	}

	failures := map[string][2]string{
		"root, wrong password":  {"root", "nope"},
		"user, wrong password":  {"alice", "alice-password-lonG"},
		"unknown user":          {"zed", "whatever-password"},
		"disabled user":         {"dave", "dave-password-long"},
		"empty":                 {"", ""},
		"a password as a name":  {"some-typed-password", "x"},
		"control in the name":   {"al\nice", "x"},
		"root's password alone": {"alice", rootPassword},
	}
	for name, f := range failures {
		p, _, err := h.s.Login(ctx, f[0], f[1], "10.0.0.2")
		if !errors.Is(err, ErrInvalidCredentials) || !reflect.DeepEqual(p, auth.Principal{}) {
			t.Errorf("%s: %+v, %v", name, p, err)
			continue
		}
		r := h.last(t)
		checkRecord(t, r, "anonymous", audit.ActionLogin, "", audit.ResultFailed)
		if tried, _ := r.Detail["name"].(string); strings.ContainsAny(tried, "\n") || len(tried) > 64 {
			t.Errorf("%s: the name tried is recorded as %q", name, tried)
		}
	}
	if _, _, err := h.s.Login(ctx, "alice", "not-her-password", "10.0.0.2"); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatal(err)
	}
	if r := h.last(t); r.Detail["name"] != "alice" || r.Detail["reason"] != "wrong password" || r.IP != "10.0.0.2" {
		t.Fatalf("the last failure: %+v", r)
	}

	// Without a configured password there is no root to sign in as.
	h.cfg.AdminUI.SetPassword("")
	noRoot := New(Options{Store: h.store, Audit: h.log, Config: h.cfg, Now: h.clock.Now, PasswordIterations: 1})
	if _, _, err := noRoot.Login(ctx, "root", "", "10.0.0.3"); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("root without a password: %v", err)
	}

	// No password and no hash in any record.
	file := h.auditFile(t)
	for _, secret := range []string{rootPassword, "alice-password-long", "dave-password-long", "pbkdf2"} {
		if strings.Contains(file, secret) {
			t.Errorf("the audit log holds %q", secret)
		}
	}

	// An ok sign-in that cannot be audited is refused (spec §8.4).
	h.log.Close()
	if _, _, err := h.s.Login(ctx, "root", rootPassword, "10.0.0.1"); !errors.Is(err, ErrAuditUnavailable) {
		t.Fatalf("a sign-in with the audit log down: %v", err)
	}
}

// A user's life: created by an admin, their password changed by themself and
// reset by an admin, disabled, enabled, their groups set, deleted with their
// tokens; each step audited.
func TestUserLifecycle(t *testing.T) {
	h := newHarness(t)
	must(t, h.s.CreateGroup(ctx, root, "dev", ""))
	must(t, h.s.CreateUser(ctx, root, "alice", "a-long-password", []string{"dev"}))
	r := h.last(t)
	checkRecord(t, r, "root", audit.ActionUserCreate, "user:alice", audit.ResultOK)
	u, _ := h.s.Snapshot().User("alice")
	if !u.MustChange || !u.PasswordChangedAt.Equal(t0) || !slices.Equal(u.Groups, []string{"dev"}) || !auth.CheckPassword(u.PasswordHash, "a-long-password") {
		t.Fatalf("alice: %+v", u)
	}

	invalid := map[string]error{
		"duplicate":        h.s.CreateUser(ctx, root, "alice", "a-long-password", nil),
		"bad name":         h.s.CreateUser(ctx, root, "Alice", "a-long-password", nil),
		"reserved name":    h.s.CreateUser(ctx, root, "system", "a-long-password", nil),
		"short password":   h.s.CreateUser(ctx, root, "bob", "short", nil),
		"long password":    h.s.CreateUser(ctx, root, "bob", strings.Repeat("p", 257), nil),
		"unknown group":    h.s.CreateUser(ctx, root, "bob", "a-long-password", []string{"nope"}),
		"anonymous member": h.s.CreateUser(ctx, root, "bob", "a-long-password", []string{auth.AnonymousGroup}),
	}
	for name, err := range invalid {
		if !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v", name, err)
		} else if strings.HasPrefix(err.Error(), "auth") {
			t.Errorf("%s: the message is not for a person: %q", name, err)
		}
	}
	checkRecord(t, h.last(t), "root", audit.ActionUserCreate, "user:bob", audit.ResultFailed)

	// Only an admin creates a user; a token never manages identities.
	wantErr(t, h.s.CreateUser(ctx, session("alice"), "bob", "a-long-password", nil), ErrForbidden)
	checkRecord(t, h.last(t), "alice", audit.ActionUserCreate, "user:bob", audit.ResultRefused)
	wantErr(t, h.s.CreateUser(ctx, Caller{Principal: auth.Anonymous, Via: audit.ViaUI}, "bob", "a-long-password", nil), ErrForbidden)
	must(t, h.s.SetUserGroups(ctx, root, "alice", []string{"dev", auth.AdminsGroup}))
	withToken := session("alice")
	withToken.Principal.TokenID = "0123456789ab"
	wantErr(t, h.s.CreateUser(ctx, withToken, "bob", "a-long-password", nil), ErrForbidden)

	// Self change: the old password is required, must_change is cleared.
	h.clock.Add(time.Hour)
	wantErr(t, h.s.SetUserPassword(ctx, session("alice"), "alice", "wrong-old-pass", "a-new-long-password"), ErrInvalid)
	wantErr(t, h.s.SetUserPassword(ctx, session("alice"), "alice", "a-long-password", "short"), ErrInvalid)
	must(t, h.s.SetUserPassword(ctx, session("alice"), "alice", "a-long-password", "a-new-long-password"))
	checkRecord(t, h.last(t), "alice", audit.ActionPasswordChange, "user:alice", audit.ResultOK)
	u, _ = h.s.Snapshot().User("alice")
	if u.MustChange || !u.PasswordChangedAt.Equal(t0.Add(time.Hour)) || !auth.CheckPassword(u.PasswordHash, "a-new-long-password") {
		t.Fatalf("after the change: %+v", u)
	}
	// A token cannot change its owner's password.
	wantErr(t, h.s.SetUserPassword(ctx, withToken, "alice", "a-new-long-password", "another-long-password"), ErrForbidden)

	// An admin's reset sets must_change; a non-admin cannot reset another.
	h.users(t, map[string][]string{"bob": nil})
	wantErr(t, h.s.SetUserPassword(ctx, session("bob"), "alice", "", "a-bobs-long-password"), ErrForbidden)
	h.clock.Add(time.Hour)
	must(t, h.s.SetUserPassword(ctx, session("alice"), "bob", "", "a-reset-long-password"))
	checkRecord(t, h.last(t), "alice", audit.ActionPasswordReset, "user:bob", audit.ResultOK)
	b, _ := h.s.Snapshot().User("bob")
	if !b.MustChange || !b.PasswordChangedAt.Equal(t0.Add(2*time.Hour)) {
		t.Fatalf("bob after the reset: %+v", b)
	}
	wantErr(t, h.s.SetUserPassword(ctx, root, "nobody", "", "a-reset-long-password"), ErrNotFound)

	// Disable, enable, groups.
	must(t, h.s.DisableUser(ctx, root, "bob"))
	checkRecord(t, h.last(t), "root", audit.ActionUserDisable, "user:bob", audit.ResultOK)
	if b, _ := h.s.Snapshot().User("bob"); !b.Disabled {
		t.Fatal("bob is not disabled")
	}
	must(t, h.s.EnableUser(ctx, root, "bob"))
	checkRecord(t, h.last(t), "root", audit.ActionUserEnable, "user:bob", audit.ResultOK)
	must(t, h.s.SetUserGroups(ctx, root, "bob", []string{"dev"}))
	r = h.last(t)
	checkRecord(t, r, "root", audit.ActionUserGroups, "user:bob", audit.ResultOK)
	if !slices.Equal(anyStrings(r.Detail["groups"]), []string{"dev"}) {
		t.Fatalf("the groups record: %+v", r)
	}

	// Deleting a user revokes its tokens, each named in the record. bob
	// changes the password alice reset first: until then he has no token.
	must(t, h.s.SetUserPassword(ctx, session("bob"), "bob", "a-reset-long-password", "bobs-own-long-password"))
	secret1, t1, err := h.s.CreateToken(ctx, session("bob"), "bob", TokenSpec{Name: "one"})
	must(t, err)
	_, t2, err := h.s.CreateToken(ctx, session("bob"), "bob", TokenSpec{Name: "two"})
	must(t, err)
	must(t, h.s.DeleteUser(ctx, root, "bob"))
	r = h.last(t)
	checkRecord(t, r, "root", audit.ActionUserDelete, "user:bob", audit.ResultOK)
	got := anyStrings(r.Detail["tokens_revoked"])
	slices.Sort(got)
	want := []string{t1.ID, t2.ID}
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("tokens revoked: %v, want %v", got, want)
	}
	if _, ok := h.s.Snapshot().Token(t1.ID); ok {
		t.Fatal("bob's token survived him")
	}
	wantErr(t, h.s.DeleteUser(ctx, root, "bob"), ErrNotFound)

	// No password and no hash in any record.
	file := h.auditFile(t)
	for _, secret := range []string{"a-long-password", "a-new-long-password", "a-reset-long-password", "pbkdf2", secret1, auth.TokenHash(secret1)} {
		if strings.Contains(file, secret) {
			t.Errorf("the audit log holds %q", secret)
		}
	}
}

func anyStrings(v any) []string {
	var out []string
	switch v := v.(type) {
	case []any:
		for _, s := range v {
			out = append(out, s.(string))
		}
	case []string:
		out = v
	}
	return out
}

// The guards of spec §4.2: an admin cannot disable, delete or remove the
// admin right from themself, and the last enabled admin user keeps it (root
// does not count).
func TestGuards(t *testing.T) {
	h := newHarness(t)
	must(t, h.s.CreateGroup(ctx, root, "ops", ""))
	must(t, h.s.SetGroupAdmin(ctx, root, "ops", true))
	h.users(t, map[string][]string{"carol": {auth.AdminsGroup}, "erin": {"ops"}, "plain": nil})
	carol := session("carol")

	self := map[string]error{
		"disable self":            h.s.DisableUser(ctx, carol, "carol"),
		"delete self":             h.s.DeleteUser(ctx, carol, "carol"),
		"drop own admin group":    h.s.SetUserGroups(ctx, carol, "carol", nil),
		"drop own via members":    h.s.SetGroupMembers(ctx, carol, auth.AdminsGroup, nil),
		"admin flag of own group": h.s.SetGroupAdmin(ctx, session("erin"), "ops", false),
		"delete own admin group":  h.s.DeleteGroup(ctx, session("erin"), "ops"),
	}
	for name, err := range self {
		if !errors.Is(err, ErrForbidden) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// Another admin may do it to them, while one admin is left.
	must(t, h.s.DisableUser(ctx, carol, "erin"))
	// Now carol is the last enabled admin. Root is the recovery path and the
	// guard does not hold it (auth spec §4.2, amended by the fix wave, I7):
	// it can take the right from her, and give it back. A user can only
	// lose the right through another admin, who keeps theirs, or through
	// themself, which the guards above refuse.
	must(t, h.s.SetGroupMembers(ctx, root, auth.AdminsGroup, nil))
	if n := admins(h.s.Snapshot()); n != 0 {
		t.Fatalf("%d admins left after root emptied the admins group", n)
	}
	must(t, h.s.SetUserGroups(ctx, root, "carol", []string{auth.AdminsGroup}))
	must(t, h.s.DisableUser(ctx, root, "carol"))
	must(t, h.s.EnableUser(ctx, root, "carol"))
	must(t, h.s.EnableUser(ctx, root, "erin"))
	must(t, h.s.SetUserGroups(ctx, root, "carol", nil))
	// Without any admin user, the guard does not stand in the way of making
	// one.
	h2 := newHarness(t)
	h2.users(t, map[string][]string{"x": nil})
	must(t, h2.s.SetUserGroups(ctx, root, "x", []string{auth.AdminsGroup}))

	// The anonymous group's limits (spec §4.2) and the built-in groups.
	limits := map[string]error{
		"anonymous writes":   h.s.Grant(ctx, root, auth.AnonymousGroup, "pypi", auth.Write),
		"anonymous admin":    h.s.SetGroupAdmin(ctx, root, auth.AnonymousGroup, true),
		"anonymous members":  h.s.SetGroupMembers(ctx, root, auth.AnonymousGroup, []string{"plain"}),
		"delete anonymous":   h.s.DeleteGroup(ctx, root, auth.AnonymousGroup),
		"delete admins":      h.s.DeleteGroup(ctx, root, auth.AdminsGroup),
		"grant none":         h.s.Grant(ctx, root, "ops", "pypi", auth.None),
		"grant on a bad key": h.s.Grant(ctx, root, "ops", "Py/Pi", auth.Read),
	}
	for name, err := range limits {
		if !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// Anonymous can still read a hosted-to-be repo by name.
	must(t, h.s.Grant(ctx, root, auth.AnonymousGroup, "pypi", auth.Read))
}

// Service accounts and groups: every change audited with its target.
func TestServiceAccountsAndGroups(t *testing.T) {
	h := newHarness(t)
	h.users(t, map[string][]string{"alice": nil, "carol": {auth.AdminsGroup}})
	must(t, h.s.CreateGroup(ctx, root, "ci", "pipelines"))
	checkRecord(t, h.last(t), "root", audit.ActionGroupCreate, "group:ci", audit.ResultOK)
	wantErr(t, h.s.CreateGroup(ctx, root, "ci", ""), ErrInvalid)
	wantErr(t, h.s.CreateGroup(ctx, root, "Bad", ""), ErrInvalid)
	must(t, h.s.Grant(ctx, root, "ci", "pypi", auth.Write))
	r := h.last(t)
	checkRecord(t, r, "root", audit.ActionGroupGrant, "group:ci", audit.ResultOK)
	if r.Detail["repo"] != "pypi" || r.Detail["level"] != "write" {
		t.Fatalf("the grant record: %+v", r)
	}
	// A grant on a repo that is not configured is kept: dormant.
	must(t, h.s.Grant(ctx, root, "ci", "gone", auth.Read))
	must(t, h.s.RevokeGrant(ctx, root, "ci", "gone"))
	checkRecord(t, h.last(t), "root", audit.ActionGroupRevoke, "group:ci", audit.ResultOK)
	wantErr(t, h.s.RevokeGrant(ctx, root, "ci", "gone"), ErrNotFound)
	wantErr(t, h.s.Grant(ctx, root, "nope", "pypi", auth.Read), ErrNotFound)

	must(t, h.s.CreateServiceAccount(ctx, root, "build", "the build", "alice", []string{"ci"}))
	checkRecord(t, h.last(t), "root", audit.ActionSACreate, "sa:build", audit.ResultOK)
	wantErr(t, h.s.CreateServiceAccount(ctx, root, "alice", "", "", nil), ErrInvalid)
	wantErr(t, h.s.CreateServiceAccount(ctx, root, "x", "", "nobody", nil), ErrInvalid)
	wantErr(t, h.s.CreateServiceAccount(ctx, root, "x", strings.Repeat("d", 201), "", nil), ErrInvalid)
	wantErr(t, h.s.CreateServiceAccount(ctx, session("alice"), "x", "", "", nil), ErrForbidden)
	if !h.s.Allowed(auth.Principal{Name: "build", Kind: auth.KindServiceAccount}, "pypi", auth.Write) {
		t.Fatal("build cannot write pypi")
	}
	must(t, h.s.UpdateServiceAccount(ctx, root, "build", "the builds", ""))
	checkRecord(t, h.last(t), "root", audit.ActionSAUpdate, "sa:build", audit.ResultOK)
	if a, _ := h.s.Snapshot().ServiceAccount("build"); a.Description != "the builds" || a.Owner != "" {
		t.Fatalf("build: %+v", a)
	}
	must(t, h.s.DisableServiceAccount(ctx, root, "build"))
	checkRecord(t, h.last(t), "root", audit.ActionSADisable, "sa:build", audit.ResultOK)
	must(t, h.s.EnableServiceAccount(ctx, root, "build"))
	checkRecord(t, h.last(t), "root", audit.ActionSAEnable, "sa:build", audit.ResultOK)
	must(t, h.s.SetServiceAccountGroups(ctx, root, "build", nil))
	checkRecord(t, h.last(t), "root", audit.ActionSAGroups, "sa:build", audit.ResultOK)

	// Members are set from the group's side too (ruling 1).
	must(t, h.s.SetGroupMembers(ctx, root, "ci", []string{"alice", "build"}))
	r = h.last(t)
	checkRecord(t, r, "root", audit.ActionGroupMembers, "group:ci", audit.ResultOK)
	if m := h.s.Snapshot().Members("ci"); len(m) != 2 {
		t.Fatalf("members: %v", m)
	}
	wantErr(t, h.s.SetGroupMembers(ctx, root, "ci", []string{"nobody"}), ErrNotFound)
	must(t, h.s.SetGroupAdmin(ctx, root, "ci", true))
	checkRecord(t, h.last(t), "root", audit.ActionGroupAdmin, "group:ci", audit.ResultOK)
	must(t, h.s.SetGroupAdmin(ctx, root, "ci", false))
	must(t, h.s.DeleteGroup(ctx, root, "ci"))
	r = h.last(t)
	checkRecord(t, r, "root", audit.ActionGroupDelete, "group:ci", audit.ResultOK)
	if !slices.Equal(anyStrings(r.Detail["members"]), []string{"alice", "build"}) {
		t.Fatalf("the members of the deleted group: %+v", r.Detail)
	}
	if u, _ := h.s.Snapshot().User("alice"); len(u.Groups) != 0 {
		t.Fatalf("alice still lists ci: %v", u.Groups)
	}
	wantErr(t, h.s.DeleteGroup(ctx, root, "ci"), ErrNotFound)

	_, tok, err := h.s.CreateToken(ctx, root, "build", TokenSpec{Name: "t"})
	must(t, err)
	must(t, h.s.DeleteServiceAccount(ctx, root, "build"))
	r = h.last(t)
	checkRecord(t, r, "root", audit.ActionSADelete, "sa:build", audit.ResultOK)
	if !slices.Equal(anyStrings(r.Detail["tokens_revoked"]), []string{tok.ID}) {
		t.Fatalf("the sa's tokens: %+v", r.Detail)
	}
}

// Ruling 8: a change whose record cannot be written is undone and refused.
// The members set at once, one out and one in, are restored on both
// principals.
func TestChangesRollBackWhenTheAuditLogFails(t *testing.T) {
	h := newHarness(t)
	must(t, h.s.CreateGroup(ctx, root, "dev", ""))
	h.users(t, map[string][]string{"alice": {"dev"}, "carl": nil})
	before := h.s.Snapshot()
	h.log.Close()

	wantErr(t, h.s.CreateUser(ctx, root, "bob", "a-long-password", nil), ErrAuditUnavailable)
	wantErr(t, h.s.SetGroupMembers(ctx, root, "dev", []string{"carl"}), ErrAuditUnavailable)
	wantErr(t, h.s.SetUserPassword(ctx, session("alice"), "alice", "alice-password-long", "a-new-long-password"), ErrAuditUnavailable)
	_, _, err := h.s.CreateToken(ctx, root, "alice", TokenSpec{Name: "t"})
	wantErr(t, err, ErrAuditUnavailable)

	after := h.s.Snapshot()
	if _, ok := after.User("bob"); ok {
		t.Fatal("bob exists")
	}
	if u, _ := after.User("alice"); !slices.Equal(u.Groups, []string{"dev"}) || !auth.CheckPassword(u.PasswordHash, "alice-password-long") {
		t.Fatalf("alice was not restored: %+v", u)
	}
	if u, _ := after.User("carl"); len(u.Groups) != 0 {
		t.Fatalf("carl kept dev: %+v", u)
	}
	if len(after.Tokens()) != 0 {
		t.Fatal("a token survived")
	}
	// And on disk.
	reopened, err := auth.OpenFileStore(filepath.Join(h.data, "auth"), h.clock.Now)
	must(t, err)
	if len(reopened.Snapshot().Users()) != len(before.Users()) || len(reopened.Snapshot().Groups()) != len(before.Groups()) {
		t.Fatal("the rollback did not reach the disk")
	}
	entries, _ := os.ReadDir(filepath.Join(h.data, "auth", "tokens"))
	if len(entries) != 0 {
		t.Fatalf("token files: %v", entries)
	}
}

// A user whose password must change changes it before anything else (spec
// §4.1, fix wave I1): no token of their own, created or revoked, and no
// identity change even with the admin right; their own password change is
// what stays open, and clears the flag.
func TestMustChangeComesFirst(t *testing.T) {
	h := newHarness(t)
	h.users(t, map[string][]string{"dave": nil})
	must(t, h.s.CreateUser(ctx, root, "carol", "carol-password-long", []string{auth.AdminsGroup}))
	_, tok, err := h.s.CreateToken(ctx, root, "carol", TokenSpec{Name: "made by root"})
	must(t, err)
	carol := session("carol")
	refused := map[string]error{
		"create a token": func() error { _, _, err := h.s.CreateToken(ctx, carol, "carol", TokenSpec{Name: "t"}); return err }(),
		"revoke a token": h.s.RevokeToken(ctx, carol, tok.ID),
		"create a user":  h.s.CreateUser(ctx, carol, "erin", "erin-password-long", nil),
		"disable a user": h.s.DisableUser(ctx, carol, "dave"),
		"reset another":  h.s.SetUserPassword(ctx, carol, "dave", "", "a-new-long-password"),
		"grant":          h.s.Grant(ctx, carol, auth.AnonymousGroup, "pypi", auth.Read),
	}
	for what, err := range refused {
		if !errors.Is(err, ErrForbidden) || !strings.Contains(err.Error(), "change your password first") {
			t.Errorf("%s: %v", what, err)
		}
	}
	checkRecord(t, h.last(t), "carol", audit.ActionGroupGrant, "group:anonymous", audit.ResultRefused)
	if tk, _ := h.s.Snapshot().Token(tok.ID); !tk.RevokedAt.IsZero() {
		t.Fatal("the token was revoked")
	}
	must(t, h.s.SetUserPassword(ctx, carol, "carol", "carol-password-long", "carol-new-password"))
	if u, _ := h.s.Snapshot().User("carol"); u.MustChange {
		t.Fatal("must_change is still set")
	}
	must(t, h.s.RevokeToken(ctx, carol, tok.ID))
	must(t, h.s.DisableUser(ctx, carol, "dave"))
}

// Changes that only take access away stay applied when their record cannot
// be written (auth spec §8.4, amended by the fix wave, I7): refusing them
// would leave a revoked token working because a disk is full. The record
// goes to the log stream at error level, whole, and the caller is told the
// change is applied but not audited (ErrAuditUnrecorded). Everything that
// grants or creates still rolls back (TestChangesRollBackWhenTheAuditLogFails).
func TestAccessRemovalsStayAppliedWhenTheAuditLogFails(t *testing.T) {
	h := newHarness(t)
	var stream bytes.Buffer
	var lost []audit.Record
	// A log whose stream the test reads, closed at once: every write fails.
	dir := filepath.Join(t.TempDir(), "audit")
	l, err := audit.Open(dir, audit.Options{Now: h.clock.Now, Logger: slog.New(slog.NewJSONHandler(&stream, nil)),
		OnUnrecorded: func(r audit.Record) { lost = append(lost, r) }})
	must(t, err)
	must(t, h.s.CreateGroup(ctx, root, "dev", ""))
	must(t, h.s.CreateGroup(ctx, root, "ops", ""))
	must(t, h.s.Grant(ctx, root, "dev", "pypi", auth.Read))
	must(t, h.s.SetGroupAdmin(ctx, root, "ops", true))
	h.users(t, map[string][]string{"alice": {"dev", "ops"}, "bob": {"dev"}, "carl": nil})
	must(t, h.s.CreateServiceAccount(ctx, root, "ci", "", "", []string{"dev"}))
	must(t, h.s.CreateServiceAccount(ctx, root, "old", "", "", nil))
	_, tok, err := h.s.CreateToken(ctx, root, "ci", TokenSpec{Name: "t"})
	must(t, err)
	h.s.log = l
	l.Close()

	removals := map[string]error{
		"token revoke":    h.s.RevokeToken(ctx, root, tok.ID),
		"user disable":    h.s.DisableUser(ctx, root, "bob"),
		"user delete":     h.s.DeleteUser(ctx, root, "carl"),
		"sa disable":      h.s.DisableServiceAccount(ctx, root, "ci"),
		"sa delete":       h.s.DeleteServiceAccount(ctx, root, "old"),
		"grant revoke":    h.s.RevokeGrant(ctx, root, "dev", "pypi"),
		"admin off":       h.s.SetGroupAdmin(ctx, root, "ops", false),
		"sa fewer groups": h.s.SetServiceAccountGroups(ctx, root, "ci", nil),
		"fewer members":   h.s.SetGroupMembers(ctx, root, "dev", []string{"alice"}),
		"fewer groups":    h.s.SetUserGroups(ctx, root, "alice", []string{"ops"}),
		"group delete":    h.s.DeleteGroup(ctx, root, "ops"),
	}
	// The map's values are evaluated in the order they are written: each
	// removal above still has something to remove.
	for what, err := range removals {
		if !errors.Is(err, ErrAuditUnrecorded) || errors.Is(err, ErrAuditUnavailable) {
			t.Errorf("%s: %v", what, err)
		}
	}
	snap := h.s.Snapshot()
	if tk, _ := snap.Token(tok.ID); tk.RevokedAt.IsZero() {
		t.Error("the token revocation was undone")
	}
	if u, _ := snap.User("bob"); !u.Disabled {
		t.Error("bob is enabled again")
	}
	if _, ok := snap.User("carl"); ok {
		t.Error("carl is back")
	}
	if _, ok := snap.Group("ops"); ok {
		t.Error("ops is back")
	}
	if g, _ := snap.Group("dev"); len(g.Grants) != 0 {
		t.Errorf("dev's grants: %v", g.Grants)
	}
	if len(lost) != len(removals) {
		t.Errorf("%d records handed to OnUnrecorded, want %d", len(lost), len(removals))
	}
	for _, want := range []string{`"level":"ERROR"`, `"action":"token.revoke"`, `"target":"sa:ci/token:` + tok.ID + `"`, `"actor":"root"`} {
		if !strings.Contains(stream.String(), want) {
			t.Errorf("the log stream lacks %s:\n%s", want, stream.String())
		}
	}

	// A change that adds a member or a group grants something: it still
	// rolls back, and so does an enable.
	grants := map[string]error{
		"members added": h.s.SetGroupMembers(ctx, root, "dev", []string{"bob"}),
		"groups added":  h.s.SetUserGroups(ctx, root, "alice", []string{"dev"}),
		"enable":        h.s.EnableUser(ctx, root, "bob"),
	}
	for what, err := range grants {
		if !errors.Is(err, ErrAuditUnavailable) {
			t.Errorf("%s: %v", what, err)
		}
	}
	if m := h.s.Snapshot().Members("dev"); len(m) != 0 {
		t.Errorf("dev's members after the refused additions: %v", m)
	}
}

// revertFails is a store whose Apply fails from the nth call on: the undo of
// a change whose record could not be written.
type revertFails struct {
	auth.Store
	calls, failFrom int
}

func (s *revertFails) Apply(ctx context.Context, ch auth.Change) error {
	s.calls++
	if s.calls >= s.failFrom {
		return errors.New("no space left on device")
	}
	return s.Store.Apply(ctx, ch)
}

// A granting change whose record cannot be written, and whose undo fails
// too, is applied with no record (auth spec §8.4, final review): the log
// stream gets it at error level through Unrecorded, which raises the event,
// and the error says it is applied, unrecorded and not undone, never that
// the change was not made.
func TestAGrantThatCannotBeUndoneIsUnrecorded(t *testing.T) {
	h := newHarness(t)
	var stream bytes.Buffer
	var lost []audit.Record
	l, err := audit.Open(filepath.Join(t.TempDir(), "audit"), audit.Options{Now: h.clock.Now, Logger: slog.New(slog.NewJSONHandler(&stream, nil)),
		OnUnrecorded: func(r audit.Record) { lost = append(lost, r) }})
	must(t, err)
	must(t, h.s.CreateGroup(ctx, root, "dev", ""))
	h.s.log = l
	l.Close()
	h.s.store = &revertFails{Store: h.store, failFrom: 2}

	err = h.s.Grant(ctx, root, "dev", "pypi", auth.Read)
	if !errors.Is(err, ErrAuditUnrecorded) || errors.Is(err, ErrAuditUnavailable) {
		t.Fatalf("error %v, want ErrAuditUnrecorded alone", err)
	}
	if want := "the change is applied, but the audit log could not record it and it could not be undone: "; !strings.HasPrefix(err.Error(), want) {
		t.Errorf("message %q, want it to begin %q", err, want)
	}
	if g, _ := h.s.Snapshot().Group("dev"); g.Grants["pypi"] != auth.Read {
		t.Fatalf("dev's grants: %v", g.Grants)
	}
	if len(lost) != 1 || lost[0].Action != audit.ActionGroupGrant || lost[0].Target != "group:dev" {
		t.Fatalf("handed to OnUnrecorded: %+v", lost)
	}
	if !strings.Contains(stream.String(), `"level":"ERROR"`) || !strings.Contains(stream.String(), `"action":"group.grant"`) {
		t.Errorf("the log stream lacks the record:\n%s", stream.String())
	}
}
