package adminui

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/zone33hq/kissmirror/internal/audit"
	"github.com/zone33hq/kissmirror/internal/auth"
	"github.com/zone33hq/kissmirror/internal/authz"
)

var secretRE = regexp.MustCompile(`km_[a-z0-9._-]{1,63}_[A-Za-z0-9_-]{43}`)

// A user creates a token on their account page: the secret is shown once,
// with the snippets of the guides rendered with it for the repos the owner
// can read, and appears in no later page, no log line and no audit record
// (auth spec §4.3, §7.2).
func TestCreateATokenOnTheAccountPage(t *testing.T) {
	g := newRig(t)
	g.closeAnonymous()
	g.group("readers", false, map[string]auth.Level{"pypi": auth.Read})
	pw := g.user("alice", "readers")
	s, token := g.signInAs("alice", pw)
	body := wantPage(t, g.get(pathAccount, s), http.StatusOK)
	for _, want := range []string{`value="password"`, `value="token-create"`, `name="days" value="90"`, "readers", "pypi"} {
		if !strings.Contains(body, want) {
			t.Errorf("the account page has no %s", want)
		}
	}
	w := g.post(pathAccount, s, form(token, "do", "token-create", "name", "laptop", "days", "30", "read_only", "on"))
	body = wantPage(t, w, http.StatusOK)
	secret := secretRE.FindString(body)
	if !strings.HasPrefix(secret, "km_alice_") {
		t.Fatalf("no secret on the creation page:\n%s", body)
	}
	for _, want := range []string{
		"Leaving this page loses it",
		"password = " + secret,          // the guides' token snippet, with the secret
		"http://mirror.test:8080/pypi/", // for a repo alice reads
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the creation page has no %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, "/tools/") {
		t.Error("the creation page has snippets for a repo alice cannot read")
	}
	tok, ok := g.az.Snapshot().Token(auth.TokenID(secret))
	if !ok || tok.Owner != "alice" || tok.Name != "laptop" || !tok.ReadOnly || !tok.ExpiresAt.Equal(testTime.Add(30*24*time.Hour)) {
		t.Fatalf("token %+v", tok)
	}
	// Never again.
	body = wantPage(t, g.get(pathAccount, s), http.StatusOK)
	if strings.Contains(body, secret) || !strings.Contains(body, tok.ID) || !strings.Contains(body, "laptop") || !strings.Contains(body, "read-only") {
		t.Errorf("the account page after the creation:\n%s", body)
	}
	if strings.Contains(g.logs.String(), secret) {
		t.Error("the secret reached the log")
	}
	files, _ := filepath.Glob(filepath.Join(g.auditDir, "*.jsonl"))
	for _, f := range files {
		data, _ := os.ReadFile(f)
		if strings.Contains(string(data), secret) || strings.Contains(string(data), auth.TokenHash(secret)) {
			t.Error("the secret or its hash reached the audit log")
		}
	}
	if r, _ := g.lastRecord(audit.ActionTokenCreate); r.Actor != "alice" || r.Via != "ui" || r.Target != "user:alice/token:"+tok.ID {
		t.Errorf("token.create record %+v", r)
	}
	// Revoke it.
	wantRedirect(t, g.post(pathAccount, s, form(token, "do", "token-revoke", "id", tok.ID)), pathAccount+"?done=revoked")
	if tok, _ := g.az.Snapshot().Token(tok.ID); tok.RevokedAt.IsZero() || tok.RevokedBy != "alice" {
		t.Errorf("not revoked: %+v", tok)
	}
}

// Expiry is mandatory and bounded (auth spec §4.3): the form says so.
func TestTokenExpiryBounds(t *testing.T) {
	g := newRig(t)
	pw := g.user("alice")
	s, token := g.signInAs("alice", pw)
	for _, days := range []string{"400", "0", "-1", "soon"} {
		body := wantPage(t, g.post(pathAccount, s, form(token, "do", "token-create", "name", "x", "days", days)), http.StatusBadRequest)
		if !strings.Contains(body, "1 to 365 days") || secretRE.MatchString(body) {
			t.Errorf("%s days:\n%s", days, body)
		}
	}
	if n := len(g.az.Snapshot().Tokens()); n != 0 {
		t.Errorf("%d tokens were made", n)
	}
}

// A user cannot revoke someone else's token from their account page.
func TestAccountRevokesOnlyOwnTokens(t *testing.T) {
	g := newRig(t)
	pw := g.user("alice")
	g.user("bob")
	_, bobs, err := g.az.CreateToken(context.Background(), rootCaller, "bob", authz.TokenSpec{Name: "ci"})
	must(t, err)
	s, token := g.signInAs("alice", pw)
	wantPage(t, g.post(pathAccount, s, form(token, "do", "token-revoke", "id", bobs.ID)), http.StatusForbidden)
	if tok, _ := g.az.Snapshot().Token(bobs.ID); !tok.RevokedAt.IsZero() {
		t.Error("alice revoked bob's token")
	}
}

// The Tokens page lists every token with its owner, scope, dates, last use
// and state; filters by state and owner; and revokes (§7.2).
func TestTokensPage(t *testing.T) {
	g := newRig(t)
	g.user("alice")
	g.user("bob")
	ctx := context.Background()
	_, a, err := g.az.CreateToken(ctx, rootCaller, "alice", authz.TokenSpec{Name: "laptop", ReadOnly: true})
	must(t, err)
	_, b, err := g.az.CreateToken(ctx, rootCaller, "bob", authz.TokenSpec{Name: "ci", TTL: 10 * 24 * time.Hour})
	must(t, err)
	_, c, err := g.az.CreateToken(ctx, rootCaller, "bob", authz.TokenSpec{Name: "old"})
	must(t, err)
	must(t, g.az.RevokeToken(ctx, rootCaller, c.ID))
	s, token := g.signIn()
	body := wantPage(t, g.get(pathTokens, s), http.StatusOK)
	for _, want := range []string{a.ID, b.ID, c.ID, "laptop", "read-only", "expiring", "revoked", "never", testTime.Add(90 * 24 * time.Hour).Format(time.DateOnly)} {
		if !strings.Contains(body, want) {
			t.Errorf("the tokens page has no %q", want)
		}
	}
	body = wantPage(t, g.get(pathTokens+"?state=revoked", s), http.StatusOK)
	if !strings.Contains(body, c.ID) || strings.Contains(body, a.ID) {
		t.Errorf("the revoked filter:\n%s", body)
	}
	body = wantPage(t, g.get(pathTokens+"?owner=alice", s), http.StatusOK)
	if !strings.Contains(body, a.ID) || strings.Contains(body, b.ID) {
		t.Errorf("the owner filter:\n%s", body)
	}
	wantPage(t, g.get(pathTokens+"?state=bogus", s), http.StatusBadRequest)
	wantRedirect(t, g.post(pathTokens, s, form(token, "do", "revoke", "id", b.ID)), pathTokens+"?done=revoked")
	if tok, _ := g.az.Snapshot().Token(b.ID); tok.RevokedBy != "root" {
		t.Errorf("not revoked by root: %+v", tok)
	}
	wantPage(t, g.post(pathTokens, s, form(token, "do", "revoke", "id", "000000000000")), http.StatusNotFound)
}

// The Access page: a user, a service account or a token id → its rights per
// repo and the group that grants each, dormant grants flagged (§7.2).
func TestAccessPage(t *testing.T) {
	g := newRig(t)
	g.closeAnonymous()
	g.group("readers", false, map[string]auth.Level{"pypi": auth.Read, "gone": auth.Read})
	g.user("alice", "readers")
	_, tok, err := g.az.CreateToken(context.Background(), rootCaller, "alice", authz.TokenSpec{Name: "laptop", ReadOnly: true})
	must(t, err)
	s, _ := g.signIn()
	body := wantPage(t, g.get(pathAccess, s), http.StatusOK)
	if !strings.Contains(body, `name="target"`) {
		t.Errorf("no form:\n%s", body)
	}
	body = wantPage(t, g.get(pathAccess+"?target=alice", s), http.StatusOK)
	for _, want := range []string{"pypi", "readers", "tools", "none", "gone", "unknown repo"} {
		if !strings.Contains(body, want) {
			t.Errorf("alice's access has no %q:\n%s", want, body)
		}
	}
	body = wantPage(t, g.get(pathAccess+"?target="+tok.ID, s), http.StatusOK)
	if !strings.Contains(body, "read-only") || !strings.Contains(body, "active") {
		t.Errorf("the token's access:\n%s", body)
	}
	wantPage(t, g.get(pathAccess+"?target=nobody", s), http.StatusNotFound)
}

// The Audit page reads the log newest first, filters by actor, action,
// result and time, pages by 100, and offers a day's file as it is on disk
// (§8.5).
func TestAuditPage(t *testing.T) {
	g := newRig(t)
	g.user("alice")
	for i := range 110 {
		must(t, g.az.CreateGroup(context.Background(), rootCaller, fmt.Sprintf("g%03d", i), ""))
	}
	s, _ := g.signIn()
	body := wantPage(t, g.get(pathAudit, s), http.StatusOK)
	if n := strings.Count(body, "<tr class=\"rec"); n != audit.MaxPage {
		t.Errorf("the first page has %d records, want %d", n, audit.MaxPage)
	}
	if strings.Index(body, "group:g109") > strings.Index(body, "group:g100") {
		t.Error("the records are not newest first")
	}
	m := regexp.MustCompile(`href="(/_admin/audit\?[^"]*cursor=[^"]*)"`).FindStringSubmatch(body)
	if m == nil {
		t.Fatalf("no link to older records:\n%s", body)
	}
	older := wantPage(t, g.get(strings.ReplaceAll(m[1], "&amp;", "&"), s), http.StatusOK)
	if !strings.Contains(older, "group:g000") || strings.Contains(older, "group:g109") {
		t.Error("the older page is not the rest")
	}
	body = wantPage(t, g.get(pathAudit+"?actor=alice", s), http.StatusOK)
	if !strings.Contains(body, "password.change") || strings.Contains(body, "group.create") {
		t.Errorf("the actor filter:\n%s", body)
	}
	body = wantPage(t, g.get(pathAudit+"?action=user.", s), http.StatusOK)
	if !strings.Contains(body, "user.create") || strings.Contains(body, "group.create") {
		t.Error("the action prefix filter")
	}
	body = wantPage(t, g.get(pathAudit+"?result=failed", s), http.StatusOK)
	if strings.Contains(body, "group.create") {
		t.Error("the result filter")
	}
	day := testTime.Format(time.DateOnly)
	body = wantPage(t, g.get(pathAudit+"?since="+testTime.Add(24*time.Hour).Format(time.DateOnly), s), http.StatusOK)
	if strings.Contains(body, "group.create") {
		t.Error("the since filter")
	}
	body = wantPage(t, g.get(pathAudit+"?until="+day, s), http.StatusOK)
	if !strings.Contains(body, "group.create") {
		t.Error("until is inclusive of its day")
	}
	wantPage(t, g.get(pathAudit+"?since=yesterday", s), http.StatusBadRequest)
	if !strings.Contains(body, `href="/_admin/audit/`+day+`.jsonl"`) {
		t.Errorf("no download of today's file:\n%s", body)
	}
	w := g.get(pathAudit+"/"+day+".jsonl", s)
	want, _ := os.ReadFile(filepath.Join(g.auditDir, day+".jsonl"))
	if w.Code != http.StatusOK || !strings.HasPrefix(w.Body.String(), string(want[:200])) ||
		!strings.Contains(w.Header().Get("Content-Disposition"), "attachment") {
		t.Errorf("the download: status %d, %q", w.Code, w.Header().Get("Content-Disposition"))
	}
	for _, bad := range []string{"2026-13-01.jsonl", "..%2fx.jsonl", "2020-01-01.jsonl", "today"} {
		if w := g.get(pathAudit+"/"+bad, s); w.Code != http.StatusNotFound {
			t.Errorf("GET %s: status %d", bad, w.Code)
		}
	}
}

// No page but the creation page shows a secret, and none shows a password
// hash or a token hash (auth spec §12.1, §8.1).
func TestNoSecretOrHashOnAnyPage(t *testing.T) {
	g := newRig(t)
	g.user("alice", auth.AdminsGroup)
	ctx := context.Background()
	must(t, g.az.CreateServiceAccount(ctx, rootCaller, "ci", "", "alice", nil))
	secret, tok, err := g.az.CreateToken(ctx, rootCaller, "ci", authz.TokenSpec{Name: "runner"})
	must(t, err)
	hash := auth.TokenHash(secret)
	s, _ := g.signIn()
	for _, p := range []string{
		pathAccount, pathUsers, pathUsers + "/alice", pathServiceAccounts, pathServiceAccounts + "/ci",
		pathGroups, pathGroups + "/admins", pathTokens, pathAccess + "?target=ci", pathAccess + "?target=" + tok.ID,
		pathAudit, "/_admin/objects?repo=pypi", "/_admin/events",
	} {
		body := wantPage(t, g.get(p, s), http.StatusOK)
		if strings.Contains(body, secret) || strings.Contains(body, hash) || strings.Contains(body, "pbkdf2-sha256$") {
			t.Errorf("%s shows a secret or a hash", p)
		}
	}
}

// While the password must be changed, the account page takes the password
// form alone (auth spec §7.1): a token cannot be made or revoked with the
// one-time password an administrator set.
func TestMustChangeCannotCreateOrRevokeTokens(t *testing.T) {
	g := newRig(t)
	must(t, g.az.CreateUser(context.Background(), rootCaller, "carol", "one-time-password", nil))
	_, tok, err := g.az.CreateToken(context.Background(), rootCaller, "carol", authz.TokenSpec{Name: "ci"})
	must(t, err)
	w := g.post("/_admin/login", nil, url.Values{"name": {"carol"}, "password": {"one-time-password"}})
	s := sessionCookie(w)
	token := tokenOf(wantPage(t, g.get(pathAccount, s), http.StatusOK))
	body := wantPage(t, g.post(pathAccount, s, form(token, "do", "token-create", "name", "laptop", "days", "30")), http.StatusForbidden)
	if !strings.Contains(body, "change your password first") || secretRE.MatchString(body) {
		t.Errorf("token-create with must_change:\n%s", body)
	}
	wantPage(t, g.post(pathAccount, s, form(token, "do", "token-revoke", "id", tok.ID)), http.StatusForbidden)
	if n := len(g.az.Snapshot().Tokens()); n != 1 {
		t.Errorf("%d tokens, want the one root made", n)
	}
	if tok, _ := g.az.Snapshot().Token(tok.ID); !tok.RevokedAt.IsZero() {
		t.Error("a session that must change its password revoked a token")
	}
}
