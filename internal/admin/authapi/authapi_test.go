package authapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zone33hq/kissmirror/internal/admin"
	"github.com/zone33hq/kissmirror/internal/audit"
	"github.com/zone33hq/kissmirror/internal/auth"
	"github.com/zone33hq/kissmirror/internal/authz"
	"github.com/zone33hq/kissmirror/internal/config"
)

var ctx = context.Background()

// fakeOps is the step-1 admin service: it records what reached it.
type fakeOps struct{ purged []admin.PurgeRequest }

func (f *fakeOps) Ready() bool { return true }
func (f *fakeOps) Objects(context.Context, admin.ObjectsQuery) (admin.ObjectsResult, error) {
	return admin.ObjectsResult{Source: "index"}, nil
}
func (f *fakeOps) Search(context.Context, string, int, bool) (admin.ObjectsResult, error) {
	return admin.ObjectsResult{Source: "index"}, nil
}
func (f *fakeOps) Blobs(context.Context, string, int, bool) (admin.BlobsResult, error) {
	return admin.BlobsResult{}, nil
}
func (f *fakeOps) Purge(_ context.Context, req admin.PurgeRequest) (admin.PurgeResult, error) {
	f.purged = append(f.purged, req)
	return admin.PurgeResult{Source: "index", Deleted: 2, Configured: true}, nil
}
func (f *fakeOps) Invalidate(context.Context, admin.InvalidateRequest) (admin.InvalidateResult, error) {
	return admin.InvalidateResult{}, nil
}
func (f *fakeOps) Cleanup(context.Context, string) (admin.CleanupResult, error) {
	return admin.CleanupResult{Cleanup: json.RawMessage(`{}`)}, nil
}

// rig is the admin socket of an instance: the API over a real auth store and
// audit log in a data directory, reached with the admin client.
type rig struct {
	t      *testing.T
	data   string
	az     *authz.Service
	store  *auth.FileStore
	log    *audit.Log
	ops    *fakeOps
	client *admin.Client
}

func newRig(t *testing.T, build ...func(*Options)) *rig {
	t.Helper()
	g := &rig{t: t, data: t.TempDir(), ops: &fakeOps{}}
	cfg := &config.Config{
		Auth:  config.AuthSettings{TokenDefaultDays: 90, TokenMaxDays: 365, PasswordMinLength: 12, AuditKeepDays: 400},
		Repos: []*config.Repo{{Name: "tools", Format: config.FormatRaw}, {Name: "pypi", Format: config.FormatPyPI}},
	}
	var err error
	if g.store, err = auth.OpenFileStore(filepath.Join(g.data, "auth"), time.Now); err != nil {
		t.Fatal(err)
	}
	if g.log, err = audit.Open(filepath.Join(g.data, "audit"), audit.Options{}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { g.log.Close() })
	g.az = authz.New(authz.Options{Store: g.store, Audit: g.log, Config: cfg, PasswordIterations: 1})
	if err := g.az.Bootstrap(ctx); err != nil {
		t.Fatal(err)
	}
	status := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, _ := authz.CallerFrom(r.Context())
		admin.WriteJSON(w, http.StatusOK, map[string]string{"caller": c.Principal.Name})
	})
	opts := Options{
		Authz: g.az, Audit: g.log, Store: g.store, Admin: g.ops, Config: cfg, Status: status, Data: g.data,
	}
	for _, b := range build {
		b(&opts)
	}
	srv := httptest.NewServer(Handler(opts))
	t.Cleanup(srv.Close)
	g.client = &admin.Client{Base: srv.URL}
	return g
}

func (g *rig) post(path string, body, out any) error {
	return g.client.Do(ctx, http.MethodPost, path, nil, body, out)
}

func (g *rig) get(path string, q url.Values, out any) error {
	return g.client.Do(ctx, http.MethodGet, path, q, nil, out)
}

func (g *rig) must(err error) {
	g.t.Helper()
	if err != nil {
		g.t.Fatal(err)
	}
}

func httpStatus(err error) int {
	var e *admin.Error
	if errors.As(err, &e) {
		return e.Status
	}
	return 0
}

// The identity endpoints act as root with via cli (spec §6.6): users,
// service accounts, groups and grants, and every change is in the audit log.
func TestIdentities(t *testing.T) {
	g := newRig(t)
	g.must(g.post(PathGroupCreate, GroupRequest{Name: "ci", Description: "runners"}, nil))
	g.must(g.post(PathUserCreate, UserRequest{Name: "alice", Password: "a-long-password", Groups: []string{"ci"}}, nil))
	g.must(g.post(PathGroupGrant, GrantRequest{Group: "ci", Repo: "tools", Level: "read"}, nil))
	g.must(g.post(PathGroupAdmin, GroupAdminRequest{Group: "ci", Admin: false}, nil))
	g.must(g.post(PathSACreate, ServiceAccountRequest{Name: "runner", Description: "gitlab", Owner: "alice", Groups: []string{"ci"}}, nil))
	g.must(g.post(PathSAUpdate, ServiceAccountRequest{Name: "runner", Description: "gitlab runners", Owner: "alice"}, nil))
	g.must(g.post(PathUserDisable, NameRequest{Name: "alice"}, nil))
	g.must(g.post(PathUserEnable, NameRequest{Name: "alice"}, nil))
	g.must(g.post(PathUserPasswd, UserRequest{Name: "alice", Password: "another-long-password"}, nil))

	var users UsersResult
	g.must(g.get(PathUsers, nil, &users))
	if len(users.Users) != 1 || users.Users[0].Name != "alice" || !users.Users[0].MustChange || users.Users[0].Groups[0] != "ci" {
		t.Errorf("users %+v", users)
	}
	var sas ServiceAccountsResult
	g.must(g.get(PathServiceAccounts, nil, &sas))
	if len(sas.ServiceAccounts) != 1 || sas.ServiceAccounts[0].Description != "gitlab runners" {
		t.Errorf("service accounts %+v", sas)
	}
	var groups GroupsResult
	g.must(g.get(PathGroups, nil, &groups))
	var ci *GroupDoc
	for i := range groups.Groups {
		if groups.Groups[i].Name == "ci" {
			ci = &groups.Groups[i]
		}
	}
	if len(groups.Groups) != 3 || ci == nil || ci.Grants["tools"] != auth.Read || len(ci.Members) != 2 {
		t.Errorf("groups %+v", groups)
	}
	var access authz.AccessReport
	g.must(g.get(PathAccess, url.Values{"target": {"runner"}}, &access))
	if access.Principal.Name != "runner" || len(access.Repos) == 0 {
		t.Errorf("access %+v", access)
	}

	var page AuditResult
	g.must(g.get(PathAudit, url.Values{"action": {"user."}}, &page))
	if len(page.Records) != 3 || page.Records[0].Actor != auth.RootName || page.Records[0].Via != audit.ViaCLI {
		t.Errorf("audit %+v", page)
	}

	g.must(g.post(PathGroupRevoke, GrantRequest{Group: "ci", Repo: "tools"}, nil))
	g.must(g.post(PathGroupMembers, MembersRequest{Group: "ci", Members: nil}, nil))
	g.must(g.post(PathSAGroups, GroupsRequest{Name: "runner", Groups: []string{"ci"}}, nil))
	g.must(g.post(PathUserGroups, GroupsRequest{Name: "alice", Groups: nil}, nil))
	g.must(g.post(PathSADisable, NameRequest{Name: "runner"}, nil))
	g.must(g.post(PathSAEnable, NameRequest{Name: "runner"}, nil))
	g.must(g.post(PathSADelete, NameRequest{Name: "runner"}, nil))
	g.must(g.post(PathGroupDelete, NameRequest{Name: "ci"}, nil))
	g.must(g.post(PathUserDelete, NameRequest{Name: "alice"}, nil))
	g.must(g.get(PathUsers, nil, &users))
	if len(users.Users) != 0 {
		t.Errorf("after delete: %+v", users)
	}
}

// A listing never carries a password hash, and a token listing never a
// token hash (§8.1's rule for details, applied to every answer).
func TestNoHashLeavesTheSocket(t *testing.T) {
	g := newRig(t)
	g.must(g.post(PathUserCreate, UserRequest{Name: "alice", Password: "a-long-password"}, nil))
	var created TokenCreated
	g.must(g.post(PathTokenCreate, TokenRequest{Owner: "alice", Name: "laptop"}, &created))
	for _, path := range []string{PathUsers, PathTokens} {
		var raw json.RawMessage
		g.must(g.get(path, nil, &raw))
		if strings.Contains(string(raw), "pbkdf2") || strings.Contains(string(raw), `"hash"`) || strings.Contains(string(raw), created.Secret) {
			t.Errorf("%s: %s", path, raw)
		}
	}
}

// Tokens: create returns the secret once, list shows the record and its
// state, revoke ends it; the expiry is days, bounded by the configuration.
func TestTokens(t *testing.T) {
	g := newRig(t)
	g.must(g.post(PathSACreate, ServiceAccountRequest{Name: "ci-build"}, nil))
	var created TokenCreated
	g.must(g.post(PathTokenCreate, TokenRequest{Owner: "ci-build", Name: "runners", ReadOnly: true, Days: 30}, &created))
	if !regexp.MustCompile(`^km_ci-build_[A-Za-z0-9_-]{43}$`).MatchString(created.Secret) ||
		created.Token.ID != auth.TokenID(created.Secret) || !created.Token.ReadOnly || created.Token.State != auth.TokenActive {
		t.Fatalf("created %+v", created)
	}
	if d := created.Token.ExpiresAt.Sub(created.Token.CreatedAt); d != 30*24*time.Hour {
		t.Errorf("expires after %v", d)
	}
	if err := g.post(PathTokenCreate, TokenRequest{Owner: "ci-build", Days: 400}, nil); httpStatus(err) != http.StatusBadRequest {
		t.Errorf("400 days: %v", err)
	}
	if err := g.post(PathTokenCreate, TokenRequest{Owner: "nobody"}, nil); httpStatus(err) != http.StatusNotFound {
		t.Errorf("unknown owner: %v", err)
	}
	var list TokensResult
	g.must(g.get(PathTokens, url.Values{"owner": {"ci-build"}}, &list))
	if len(list.Tokens) != 1 || list.Tokens[0].ID != created.Token.ID || list.Tokens[0].Name != "runners" {
		t.Errorf("list %+v", list)
	}
	g.must(g.post(PathTokenRevoke, TokenIDRequest{ID: created.Token.ID}, nil))
	g.must(g.get(PathTokens, url.Values{"state": {auth.TokenRevoked}}, &list))
	if len(list.Tokens) != 1 || list.Tokens[0].State != auth.TokenRevoked || list.Tokens[0].RevokedBy != auth.RootName {
		t.Errorf("revoked %+v", list)
	}
}

// Every refusal carries authz's sentence and the status its kind maps to.
func TestErrors(t *testing.T) {
	g := newRig(t)
	err := g.post(PathUserCreate, UserRequest{Name: "Bad Name", Password: "a-long-password"}, nil)
	if httpStatus(err) != http.StatusBadRequest || !strings.Contains(err.Error(), "admin: ") {
		t.Errorf("bad name: %v", err)
	}
	if err := g.post(PathUserDisable, NameRequest{Name: "ghost"}, nil); httpStatus(err) != http.StatusNotFound {
		t.Errorf("unknown user: %v", err)
	}
	if err := g.post(PathGroupGrant, GrantRequest{Group: auth.AnonymousGroup, Repo: "tools", Level: "sometimes"}, nil); httpStatus(err) != http.StatusBadRequest {
		t.Errorf("bad level: %v", err)
	}
	if err := g.post(PathUserCreate, map[string]any{"name": "x", "passwd": "y"}, nil); httpStatus(err) != http.StatusBadRequest {
		t.Errorf("unknown field: %v", err)
	}
	// Fail closed (§8.4): with the audit log gone, a change is refused.
	g.log.Close()
	if err := g.post(PathGroupCreate, GroupRequest{Name: "late"}, nil); httpStatus(err) != http.StatusServiceUnavailable {
		t.Errorf("audit down: %v", err)
	}
	if _, ok := g.az.Snapshot().Group("late"); ok {
		t.Error("the group was created without its audit record")
	}
	// A change that only takes access away stays applied (§8.4 as amended,
	// I7): still a 503, whose sentence says the change is made.
	err = g.post(PathGroupRevoke, GrantRequest{Group: auth.AnonymousGroup, Repo: auth.AllRepos}, nil)
	if httpStatus(err) != http.StatusServiceUnavailable || !strings.Contains(err.Error(), "the change is applied, but the audit log could not record it") {
		t.Errorf("a revocation with the audit log down: %v", err)
	}
	if g2, _ := g.az.Snapshot().Group(auth.AnonymousGroup); len(g2.Grants) != 0 {
		t.Errorf("the revocation was undone: %v", g2.Grants)
	}
}

// The step-1 endpoints go through authz as root: a purge is audited with
// via cli, and an audit log that cannot be written stops it (503).
func TestStepOneEndpointsAreAudited(t *testing.T) {
	g := newRig(t)
	var res admin.PurgeResult
	g.must(g.post(admin.PathPurge, admin.PurgeRequest{Repo: "tools", All: true}, &res))
	if len(g.ops.purged) != 1 || res.Deleted != 2 {
		t.Fatalf("purged %+v, result %+v", g.ops.purged, res)
	}
	var page AuditResult
	g.must(g.get(PathAudit, url.Values{"action": {audit.ActionPurge}}, &page))
	if len(page.Records) != 1 || page.Records[0].Via != audit.ViaCLI || page.Records[0].Target != "repo:tools" {
		t.Errorf("audit %+v", page)
	}
	var status map[string]string
	g.must(g.get(admin.PathStatus, nil, &status))
	if status["caller"] != auth.RootName {
		t.Errorf("the status document was not asked for as root: %v", status)
	}
	g.log.Close()
	if err := g.post(admin.PathPurge, admin.PurgeRequest{Repo: "tools", All: true}, nil); httpStatus(err) != http.StatusServiceUnavailable {
		t.Errorf("audit down: %v", err)
	}
	if len(g.ops.purged) != 1 {
		t.Error("a purge ran without its audit record")
	}
}

// The admin API's guards cover the new endpoints: a page cannot create a
// user through the operator's browser.
func TestGuards(t *testing.T) {
	g := newRig(t)
	req, _ := http.NewRequest(http.MethodPost, g.client.Base+PathUserCreate,
		strings.NewReader(`{"name":"eve","password":"a-long-password"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "https://evil.example")
	resp, err := http.DefaultClient.Do(req)
	g.must(err)
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("status %d", resp.StatusCode)
	}
	if err := g.client.Do(ctx, http.MethodGet, PathUserCreate, nil, nil, nil); httpStatus(err) != http.StatusMethodNotAllowed {
		t.Errorf("GET of a POST endpoint: %v", err)
	}
}

// Export, then import into an empty data directory, gives the same records
// (acceptance criterion 7); import refuses a store that holds identities,
// and is audited.
func TestExportImport(t *testing.T) {
	g := newRig(t)
	g.must(g.post(PathUserCreate, UserRequest{Name: "alice", Password: "a-long-password"}, nil))
	g.must(g.post(PathTokenCreate, TokenRequest{Owner: "alice"}, nil))
	var doc json.RawMessage
	g.must(g.get(PathExport, nil, &doc))
	if !strings.Contains(string(doc), "pbkdf2-sha256$") {
		t.Fatalf("the export carries no password hash: %s", doc)
	}
	if err := g.post(PathImport, doc, nil); httpStatus(err) != http.StatusConflict {
		t.Errorf("import into a store that holds identities: %v", err)
	}

	h := newRig(t)
	var res ImportResult
	h.must(h.post(PathImport, doc, &res))
	if res.Users != 1 || res.Tokens != 1 {
		t.Errorf("import %+v", res)
	}
	a, _ := g.az.Snapshot().User("alice")
	b, _ := h.az.Snapshot().User("alice")
	if a.PasswordHash != b.PasswordHash || len(h.az.Snapshot().Tokens()) != 1 {
		t.Errorf("imported %+v", b)
	}
	var page AuditResult
	h.must(h.get(PathAudit, url.Values{"action": {audit.ActionAuthImport}}, &page))
	if len(page.Records) != 1 || page.Records[0].Result != audit.ResultOK {
		t.Errorf("audit %+v", page)
	}
}

// A failed import writes both ok and failed records to the audit log, even
// if the failed record cannot be written (auth spec §8.4 as amended, I7).
func TestInvalidImport(t *testing.T) {
	g := newRig(t)
	g.must(g.post(PathUserCreate, UserRequest{Name: "alice", Password: "a-long-password"}, nil))
	g.must(g.post(PathTokenCreate, TokenRequest{Owner: "alice"}, nil))
	var doc json.RawMessage
	g.must(g.get(PathExport, nil, &doc))

	// Corrupt the export by removing alice but keeping her token.
	var export struct {
		Users           []json.RawMessage `json:"users"`
		ServiceAccounts []json.RawMessage `json:"service_accounts"`
		Groups          []json.RawMessage `json:"groups"`
		Tokens          []json.RawMessage `json:"tokens"`
	}
	if err := json.Unmarshal(doc, &export); err != nil {
		t.Fatal(err)
	}
	export.Users = []json.RawMessage{} // Remove alice but keep her token
	corrupted, _ := json.Marshal(export)

	h := newRig(t)
	if err := h.post(PathImport, json.RawMessage(corrupted), nil); httpStatus(err) != http.StatusBadRequest {
		t.Errorf("invalid import status: %v", err)
	}

	// The audit log should have both ok and failed records (newest first).
	var page AuditResult
	h.must(h.get(PathAudit, url.Values{"action": {audit.ActionAuthImport}}, &page))
	if len(page.Records) != 2 {
		t.Fatalf("expected 2 audit records for auth.import, got %d", len(page.Records))
	}
	if page.Records[0].Result != audit.ResultFailed {
		t.Errorf("record 0 should be failed, got %s", page.Records[0].Result)
	}
	if page.Records[1].Result != audit.ResultOK {
		t.Errorf("record 1 should be ok, got %s", page.Records[1].Result)
	}
	if _, ok := page.Records[0].Detail["error"]; !ok {
		t.Error("failed record missing error detail")
	}

	// The store should be empty (the import was rejected before writing).
	if !h.az.Snapshot().Empty() {
		t.Error("the store was modified after a failed import")
	}
}

// check and verify read the data directory, as the offline commands do.
func TestCheckAndVerify(t *testing.T) {
	g := newRig(t)
	g.must(g.post(PathUserCreate, UserRequest{Name: "alice", Password: "a-long-password"}, nil))
	var check CheckResult
	g.must(g.get(PathCheck, nil, &check))
	if len(check.Problems) != 0 {
		t.Errorf("check %+v", check)
	}
	var v audit.Verification
	g.must(g.get(PathVerify, nil, &v))
	if v.Problem != nil || v.Checked < 2 {
		t.Errorf("verify %+v", v)
	}
	if err := os.WriteFile(filepath.Join(g.data, "auth", "users", "bob.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	g.must(g.get(PathCheck, nil, &check))
	if len(check.Problems) != 1 || !strings.Contains(check.Problems[0], "bob.json") {
		t.Errorf("check %+v", check)
	}
}

// Times on the audit endpoints: RFC 3339, a date, or a duration ago.
func TestParseTime(t *testing.T) {
	now := time.Date(2026, 9, 25, 14, 0, 0, 0, time.UTC)
	for in, want := range map[string]time.Time{
		"":                     {},
		"2026-09-01":           time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC),
		"2026-09-01T10:00:00Z": time.Date(2026, 9, 1, 10, 0, 0, 0, time.UTC),
		"90m":                  now.Add(-90 * time.Minute),
		"7d":                   now.Add(-7 * 24 * time.Hour),
	} {
		got, err := ParseTime(in, now)
		if err != nil || !got.Equal(want) {
			t.Errorf("%q: %v %v, want %v", in, got, err, want)
		}
	}
	for _, bad := range []string{"yesterday", "-3d", "7x"} {
		if _, err := ParseTime(bad, now); err == nil {
			t.Errorf("%q was accepted", bad)
		}
	}
}

// A token's repos (hosted spec §7.2) through the socket: sorted and
// deduplicated, the ones not configured listed as dormant, in the creation's
// answer and in the list; a scope that is not repo names is a 400.
func TestTokenRepos(t *testing.T) {
	g := newRig(t)
	g.must(g.post(PathSACreate, ServiceAccountRequest{Name: "ci"}, nil))
	var created TokenCreated
	g.must(g.post(PathTokenCreate, TokenRequest{Owner: "ci", Repos: []string{"tools", "gone", "tools"}}, &created))
	if !slices.Equal(created.Token.Repos, []string{"gone", "tools"}) || !slices.Equal(created.Token.Dormant, []string{"gone"}) {
		t.Fatalf("created %+v", created.Token)
	}
	var list TokensResult
	g.must(g.get(PathTokens, nil, &list))
	if len(list.Tokens) != 1 || !slices.Equal(list.Tokens[0].Repos, []string{"gone", "tools"}) || !slices.Equal(list.Tokens[0].Dormant, []string{"gone"}) {
		t.Fatalf("list %+v", list)
	}
	if err := g.post(PathTokenCreate, TokenRequest{Owner: "ci", Repos: []string{"*"}}, nil); httpStatus(err) != http.StatusBadRequest {
		t.Errorf("a scope of '*': %v", err)
	}
	// An unscoped token has neither field.
	var raw json.RawMessage
	g.must(g.post(PathTokenCreate, TokenRequest{Owner: "ci"}, &raw))
	if strings.Contains(string(raw), `"repos"`) || strings.Contains(string(raw), `"dormant"`) {
		t.Errorf("an unscoped token: %s", raw)
	}
}
