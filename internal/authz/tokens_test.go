package authz

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jonhicks/kissmirror/internal/audit"
	"github.com/jonhicks/kissmirror/internal/auth"
)

// Tokens (spec §4.3, §7.2): users manage their own, admins any; expiry is
// mandatory and bounded; the secret is returned once and never recorded.
func TestTokens(t *testing.T) {
	h := newHarness(t)
	h.users(t, map[string][]string{"alice": nil, "bob": nil, "carol": {auth.AdminsGroup}})
	must(t, h.s.CreateServiceAccount(ctx, root, "ci", "", "", nil))
	alice, carol := session("alice"), session("carol")

	secret, tok, err := h.s.CreateToken(ctx, alice, "alice", TokenSpec{Name: "laptop", ReadOnly: true})
	must(t, err)
	if !strings.HasPrefix(secret, "km_alice_") || tok.Owner != "alice" || !tok.ReadOnly || tok.CreatedBy != "alice" ||
		!tok.ExpiresAt.Equal(t0.Add(90*24*time.Hour)) || tok.Hash != "" || tok.ID != auth.TokenID(secret) {
		t.Fatalf("the token: %q %+v", secret, tok)
	}
	r := h.last(t)
	checkRecord(t, r, "alice", audit.ActionTokenCreate, "user:alice/token:"+tok.ID, audit.ResultOK)
	if r.Detail["read_only"] != true || r.Detail["expires"] != "2026-12-24" || r.Detail["name"] != "laptop" {
		t.Fatalf("the create record: %+v", r)
	}

	// Another's token: an admin may, a user may not.
	_, _, err = h.s.CreateToken(ctx, alice, "bob", TokenSpec{Name: "x"})
	wantErr(t, err, ErrForbidden)
	_, ciTok, err := h.s.CreateToken(ctx, carol, "ci", TokenSpec{Name: "runners", TTL: 365 * 24 * time.Hour})
	must(t, err)
	checkRecord(t, h.last(t), "carol", audit.ActionTokenCreate, "sa:ci/token:"+ciTok.ID, audit.ResultOK)
	for _, ttl := range []time.Duration{366 * 24 * time.Hour, -time.Hour} {
		_, _, err := h.s.CreateToken(ctx, carol, "ci", TokenSpec{Name: "x", TTL: ttl})
		wantErr(t, err, ErrInvalid)
	}
	_, _, err = h.s.CreateToken(ctx, carol, "nobody", TokenSpec{Name: "x"})
	wantErr(t, err, ErrNotFound)
	_, _, err = h.s.CreateToken(ctx, carol, "ci", TokenSpec{Name: "a\nname"})
	wantErr(t, err, ErrInvalid)
	// A token cannot mint another.
	byToken := alice
	byToken.Principal.TokenID = tok.ID
	_, _, err = h.s.CreateToken(ctx, byToken, "alice", TokenSpec{Name: "x"})
	wantErr(t, err, ErrForbidden)
	// A disabled owner gets none.
	must(t, h.s.DisableServiceAccount(ctx, root, "ci"))
	_, _, err = h.s.CreateToken(ctx, root, "ci", TokenSpec{Name: "x"})
	wantErr(t, err, ErrInvalid)
	must(t, h.s.EnableServiceAccount(ctx, root, "ci"))

	// The secret works, and is in no record.
	if p, err := h.s.Authenticate(ctx, "Bearer "+secret, "10.0.0.1"); err != nil || p.Name != "alice" {
		t.Fatalf("the new token: %+v, %v", p, err)
	}
	file := h.auditFile(t)
	if strings.Contains(file, secret) || strings.Contains(file, auth.TokenHash(secret)) {
		t.Fatal("the audit log holds the secret or its hash")
	}

	// Listing: a user sees their own, an admin all; hashes never leave.
	_, bobTok, err := h.s.CreateToken(ctx, session("bob"), "bob", TokenSpec{Name: "b", TTL: 10 * 24 * time.Hour})
	must(t, err)
	mine, err := h.s.ListTokens(alice, TokenFilter{})
	must(t, err)
	if len(mine) != 1 || mine[0].ID != tok.ID || mine[0].Hash != "" {
		t.Fatalf("alice's tokens: %+v", mine)
	}
	_, err = h.s.ListTokens(alice, TokenFilter{Owner: "bob"})
	wantErr(t, err, ErrForbidden)
	_, err = h.s.ListTokens(Caller{Principal: auth.Anonymous}, TokenFilter{})
	wantErr(t, err, ErrForbidden)
	all, err := h.s.ListTokens(carol, TokenFilter{})
	must(t, err)
	if len(all) != 3 {
		t.Fatalf("all tokens: %+v", all)
	}
	for _, tk := range all {
		if tk.Hash != "" {
			t.Fatalf("a hash left: %+v", tk)
		}
	}
	expiring, err := h.s.ListTokens(carol, TokenFilter{State: auth.TokenExpiring})
	must(t, err)
	if len(expiring) != 1 || expiring[0].ID != bobTok.ID {
		t.Fatalf("expiring: %+v", expiring)
	}
	h.clock.Add(31 * 24 * time.Hour)
	must(t, h.store.FlushTokenUses(ctx))
	unused, err := h.s.ListTokens(carol, TokenFilter{State: FilterUnused})
	must(t, err)
	// Never used, or last used 31 days ago; bob's has expired, which is not
	// the same thing.
	if got := ids(unused); !slices.Equal(got, sortedIDs(ciTok.ID, tok.ID)) {
		t.Fatalf("unused: %v", got)
	}
	expired, err := h.s.ListTokens(carol, TokenFilter{State: auth.TokenExpired})
	must(t, err)
	if len(expired) != 1 || expired[0].ID != bobTok.ID {
		t.Fatalf("expired: %+v", expired)
	}
	_, err = h.s.ListTokens(carol, TokenFilter{State: "stale"})
	wantErr(t, err, ErrInvalid)

	// Revocation: one's own, or an admin; another user's is forbidden.
	wantErr(t, h.s.RevokeToken(ctx, alice, ciTok.ID), ErrForbidden)
	wantErr(t, h.s.RevokeToken(ctx, alice, "000000000000"), ErrNotFound)
	must(t, h.s.RevokeToken(ctx, alice, tok.ID))
	r = h.last(t)
	checkRecord(t, r, "alice", audit.ActionTokenRevoke, "user:alice/token:"+tok.ID, audit.ResultOK)
	got, _ := h.s.Snapshot().Token(tok.ID)
	if got.RevokedBy != "alice" || !got.RevokedAt.Equal(h.clock.Now()) {
		t.Fatalf("revoked: %+v", got)
	}
	// Revoking again changes nothing and says so.
	n := len(h.records(t))
	must(t, h.s.RevokeToken(ctx, alice, tok.ID))
	if len(h.records(t)) != n {
		t.Fatal("a second revocation was recorded")
	}
	must(t, h.s.RevokeToken(ctx, carol, ciTok.ID))
	if _, err := h.s.Authenticate(ctx, "Bearer "+secret, "10.0.0.1"); err == nil {
		t.Fatal("a revoked token still authenticates")
	}
}

func ids(ts []auth.Token) []string {
	out := make([]string, len(ts))
	for i, t := range ts {
		out[i] = t.ID
	}
	slices.Sort(out)
	return out
}

func sortedIDs(s ...string) []string { slices.Sort(s); return s }

// The workers' expiry pass writes token.expire once per token, and returns
// the tokens that expire within seven days for the dashboard's events.
func TestExpireTokens(t *testing.T) {
	h := newHarness(t)
	h.users(t, map[string][]string{"alice": nil})
	_, short, err := h.s.CreateToken(ctx, session("alice"), "alice", TokenSpec{Name: "short", TTL: 24 * time.Hour})
	must(t, err)
	_, week, err := h.s.CreateToken(ctx, session("alice"), "alice", TokenSpec{Name: "week", TTL: 6 * 24 * time.Hour})
	must(t, err)
	_, _, err = h.s.CreateToken(ctx, session("alice"), "alice", TokenSpec{Name: "long"})
	must(t, err)
	_, gone, err := h.s.CreateToken(ctx, session("alice"), "alice", TokenSpec{Name: "revoked", TTL: 24 * time.Hour})
	must(t, err)
	must(t, h.s.RevokeToken(ctx, root, gone.ID))

	soon, err := h.s.ExpireTokens(ctx)
	must(t, err)
	if got := ids(soon); !slices.Equal(got, sortedIDs(short.ID, week.ID)) {
		t.Fatalf("expiring within a week: %v", got)
	}
	h.clock.Add(25 * time.Hour)
	before := len(h.records(t))
	soon, err = h.s.ExpireTokens(ctx)
	must(t, err)
	recs := h.records(t)[before:]
	if len(recs) != 1 {
		t.Fatalf("%d records: %+v", len(recs), recs)
	}
	checkRecord(t, recs[0], "system", audit.ActionTokenExpire, "user:alice/token:"+short.ID, audit.ResultOK)
	if recs[0].Via != audit.ViaSystem {
		t.Fatalf("via %s", recs[0].Via)
	}
	if got := ids(soon); !slices.Equal(got, []string{week.ID}) {
		t.Fatalf("expiring within a week, a day later: %v", got)
	}
	// Once only.
	_, err = h.s.ExpireTokens(ctx)
	must(t, err)
	if n := len(h.records(t)); n != before+1 {
		t.Fatalf("a second pass wrote %d records", n-before-1)
	}
}

// Access (spec §7.2): a principal's or a token's rights per configured repo,
// each with its group, and the dormant grants flagged; admin only.
func TestAccess(t *testing.T) {
	h := newHarness(t)
	must(t, h.s.CreateGroup(ctx, root, "dev", ""))
	must(t, h.s.Grant(ctx, root, "dev", "pypi", auth.Write))
	must(t, h.s.Grant(ctx, root, "dev", "gone", auth.Delete))
	h.users(t, map[string][]string{"alice": {"dev"}, "carol": {auth.AdminsGroup}})
	_, tok, err := h.s.CreateToken(ctx, session("alice"), "alice", TokenSpec{Name: "ro", ReadOnly: true})
	must(t, err)

	rep, err := h.s.Access(session("carol"), "alice")
	must(t, err)
	if rep.Principal.Name != "alice" || rep.Principal.Kind != auth.KindUser || rep.Admin || !slices.Equal(rep.Groups, []string{"dev"}) {
		t.Fatalf("report: %+v", rep)
	}
	want := []RepoAccess{
		{Repo: auth.AllRepos, Level: auth.Read, Group: auth.AnonymousGroup},
		{Repo: "docker", Format: "oci", Level: auth.Read, Group: auth.AnonymousGroup},
		{Repo: "npm", Format: "npm", Level: auth.Read, Group: auth.AnonymousGroup},
		{Repo: "pypi", Format: "pypi", Level: auth.Write, Group: "dev"},
	}
	if !slices.Equal(rep.Repos, want) {
		t.Fatalf("repos:\n%+v\nwant\n%+v", rep.Repos, want)
	}
	if !slices.Equal(rep.Dormant, []auth.Grant{{Repo: "gone", Level: auth.Delete, Group: "dev"}}) {
		t.Fatalf("dormant: %+v", rep.Dormant)
	}

	// A token: its owner's rights, capped.
	rep, err = h.s.Access(root, tok.ID)
	must(t, err)
	if rep.Principal.TokenID != tok.ID || !rep.Principal.ReadOnly || rep.TokenState != auth.TokenActive {
		t.Fatalf("token report: %+v", rep)
	}
	for _, r := range rep.Repos {
		if r.Level != auth.Read {
			t.Fatalf("a capped level: %+v", r)
		}
	}
	rep, err = h.s.Access(root, "carol")
	must(t, err)
	if !rep.Admin || rep.AdminGroup != auth.AdminsGroup {
		t.Fatalf("carol: %+v", rep)
	}
	_, err = h.s.Access(session("alice"), "carol")
	wantErr(t, err, ErrForbidden)
	_, err = h.s.Access(root, "nobody")
	wantErr(t, err, ErrNotFound)
	// A read-only admin token may read it (the MCP access tool), not change.
	ro := session("carol")
	ro.Principal.TokenID, ro.Principal.ReadOnly = "0123456789ab", true
	_, err = h.s.Access(ro, "alice")
	wantErr(t, err, ErrForbidden)
	rw := session("carol")
	rw.Principal.TokenID = "0123456789ab"
	_, err = h.s.Access(rw, "alice")
	must(t, err)
}
