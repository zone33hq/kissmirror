package authz

import (
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/jonhicks/kissmirror/internal/admin"
	"github.com/jonhicks/kissmirror/internal/audit"
	"github.com/jonhicks/kissmirror/internal/auth"
	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/store"
)

// withHosted adds a hosted raw repo, tools, to the harness's configuration.
func withHosted(h *harness) {
	h.cfg.Repos = append(h.cfg.Repos, &config.Repo{Name: "tools", Format: config.FormatRaw, Type: config.TypeHosted})
}

// Levels are hosted-aware (Plan P ruling R6): anonymous's '*' reads every
// proxy repo but no hosted one, which it reads only when its grants name
// it; '*' as a whole is "every repo", hosted ones included, once one is
// configured.
func TestLevelIsHostedAware(t *testing.T) {
	h := newHarness(t)
	if got := h.s.Level(auth.Anonymous, auth.AllRepos); got != auth.Read {
		t.Fatalf("anonymous on '*' without a hosted repo: %v", got)
	}
	if h.s.Hosted(auth.AllRepos) || h.s.Hosted("pypi") || h.s.Hosted("tools") {
		t.Fatal("a hosted repo before any is configured")
	}
	withHosted(h)
	if !h.s.Hosted("tools") || !h.s.Hosted(auth.AllRepos) || h.s.Hosted("pypi") || h.s.Hosted("nope") {
		t.Fatal("Hosted")
	}
	for repo, want := range map[string]auth.Level{"pypi": auth.Read, "tools": auth.None, auth.AllRepos: auth.None} {
		if got := h.s.Level(auth.Anonymous, repo); got != want {
			t.Errorf("anonymous on %s: %v, want %v", repo, got, want)
		}
		if got := h.s.Allowed(auth.Anonymous, repo, auth.Read); got != (want >= auth.Read) {
			t.Errorf("Allowed(anonymous, %s) = %v", repo, got)
		}
	}
	// A user whose only '*' is anonymous's reads tools no more than
	// anonymous does; one in admins reaches it through its own '*'.
	h.users(t, map[string][]string{"alice": nil, "carol": {auth.AdminsGroup}})
	if got := h.s.Level(auth.Principal{Name: "alice", Kind: auth.KindUser}, "tools"); got != auth.None {
		t.Errorf("alice on tools: %v", got)
	}
	carol := auth.Principal{Name: "carol", Kind: auth.KindUser}
	if got := h.s.Level(carol, "tools"); got != auth.Delete {
		t.Errorf("carol on tools: %v", got)
	}
	if lvl, group := h.s.SourceIn(h.s.Rights(carol), "tools"); lvl != auth.Delete || group != auth.AdminsGroup {
		t.Errorf("carol's source on tools: %v from %q", lvl, group)
	}
	// Naming the hosted repo in anonymous's grants opens it.
	must(t, h.s.Grant(ctx, root, auth.AnonymousGroup, "tools", auth.Read))
	if got := h.s.Level(auth.Anonymous, "tools"); got != auth.Read {
		t.Errorf("anonymous on a named hosted repo: %v", got)
	}
	if got := h.s.LevelIn(h.s.Rights(auth.Anonymous), auth.AllRepos); got != auth.None {
		t.Errorf("a named grant is not '*': %v", got)
	}
}

// The level a method needs (Plan P ruling R7).
func TestMethodLevel(t *testing.T) {
	h := newHarness(t)
	withHosted(h)
	for _, c := range []struct {
		repo, method string
		want         auth.Level
	}{
		{"tools", http.MethodGet, auth.Read},
		{"tools", http.MethodHead, auth.Read},
		{"tools", http.MethodOptions, auth.Read},
		{"tools", http.MethodPut, auth.Write},
		{"tools", http.MethodPost, auth.Write},
		{"tools", http.MethodPatch, auth.Write},
		{"tools", http.MethodDelete, auth.Delete},
		{"pypi", http.MethodPut, auth.Read},
		{"pypi", http.MethodDelete, auth.Read},
		{"npm", http.MethodPost, auth.Read},
		{"nope", http.MethodDelete, auth.Read},
	} {
		if got := h.s.MethodLevel(c.repo, c.method); got != c.want {
			t.Errorf("%s %s: %v, want %v", c.method, c.repo, got, c.want)
		}
	}
}

// Audit writes the hosted package's records (hosted spec §7.3): target
// repo:<repo>, the key and the caller's token in the detail, the caller's
// map left alone; and it is fail closed.
func TestAudit(t *testing.T) {
	h := newHarness(t)
	withHosted(h)
	c := Caller{Principal: auth.Principal{Name: "ci", Kind: auth.KindServiceAccount, TokenID: "0123456789ab"}, Via: audit.ViaAPI, IP: "10.0.0.9"}
	detail := map[string]any{"sha256": strings.Repeat("a", 64), "size": 12}
	must(t, h.s.Audit(ctx, c, audit.ActionPublish, "tools", "dir/f.txt", audit.ResultOK, detail))
	r := h.last(t)
	checkRecord(t, r, "ci", audit.ActionPublish, "repo:tools", audit.ResultOK)
	if r.ActorKind != string(auth.KindServiceAccount) || r.Via != audit.ViaAPI || r.IP != "10.0.0.9" ||
		r.Detail["key"] != "dir/f.txt" || r.Detail["token"] != "0123456789ab" || r.Detail["sha256"] != strings.Repeat("a", 64) {
		t.Fatalf("record %+v", r)
	}
	if !reflect.DeepEqual(detail, map[string]any{"sha256": strings.Repeat("a", 64), "size": 12}) {
		t.Fatalf("the caller's detail was changed: %v", detail)
	}
	must(t, h.s.Audit(ctx, c, audit.ActionPublishFailed, "tools", "dir/f.txt", audit.ResultFailed, nil))
	checkRecord(t, h.last(t), "ci", audit.ActionPublishFailed, "repo:tools", audit.ResultFailed)

	h.log.Close()
	err := h.s.Audit(ctx, c, audit.ActionPublish, "tools", "dir/g.txt", audit.ResultOK, nil)
	wantErr(t, err, ErrAuditUnavailable)
}

// A token's scope (hosted spec §7.2): sorted and deduplicated at creation,
// recorded in token.create, narrowing the owner's rights and never widening
// them, without the admin right, and shown by Access with its repos that
// are not configured.
func TestTokenScope(t *testing.T) {
	h := newHarness(t)
	withHosted(h)
	must(t, h.s.CreateServiceAccount(ctx, root, "ci", "", "", []string{auth.AdminsGroup}))
	secret, tok, err := h.s.CreateToken(ctx, root, "ci", TokenSpec{Name: "apps push", Repos: []string{"tools", "later", "tools"}})
	must(t, err)
	if !slices.Equal(tok.Repos, []string{"later", "tools"}) {
		t.Fatalf("the scope: %v", tok.Repos)
	}
	r := h.last(t)
	checkRecord(t, r, "root", audit.ActionTokenCreate, "sa:ci/token:"+tok.ID, audit.ResultOK)
	if got, _ := r.Detail["repos"].([]any); len(got) != 2 || got[0] != "later" || got[1] != "tools" {
		t.Fatalf("token.create's detail: %+v", r.Detail)
	}
	if got := h.s.Dormant(tok.Repos); !slices.Equal(got, []string{"later"}) {
		t.Fatalf("dormant: %v", got)
	}

	p, err := h.s.Authenticate(ctx, "Bearer "+secret, "10.0.0.1")
	must(t, err)
	if !slices.Equal(p.Repos, tok.Repos) {
		t.Fatalf("the principal's scope: %+v", p)
	}
	for repo, want := range map[string]auth.Level{"tools": auth.Delete, "pypi": auth.None, "docker": auth.None, auth.AllRepos: auth.None} {
		if got := h.s.Level(p, repo); got != want {
			t.Errorf("the scoped token on %s: %v, want %v", repo, got, want)
		}
	}
	if h.s.Rights(p).Admin() {
		t.Error("a scoped token of an admin has the admin right")
	}
	if _, err := h.s.Access(Caller{Principal: p, Via: audit.ViaMCP}, "ci"); err == nil {
		t.Error("a scoped token read the Access report")
	}

	rep, err := h.s.Access(root, tok.ID)
	must(t, err)
	if !slices.Equal(rep.Principal.Repos, tok.Repos) || rep.Admin || !slices.Equal(rep.DormantScope, []string{"later"}) {
		t.Fatalf("access: %+v", rep)
	}
	for _, ra := range rep.Repos {
		want := auth.None
		if ra.Repo == "tools" {
			want = auth.Delete
		}
		if ra.Level != want || ra.Hosted != (ra.Repo == "tools") {
			t.Errorf("access row %+v", ra)
		}
	}

	// The token of an owner with less than the scope names gets the
	// owner's level, never more.
	must(t, h.s.CreateServiceAccount(ctx, root, "reader", "", "", nil))
	must(t, h.s.CreateGroup(ctx, root, "tools-read", ""))
	must(t, h.s.Grant(ctx, root, "tools-read", "tools", auth.Read))
	must(t, h.s.SetServiceAccountGroups(ctx, root, "reader", []string{"tools-read"}))
	s2, _, err := h.s.CreateToken(ctx, root, "reader", TokenSpec{Repos: []string{"tools", "pypi"}})
	must(t, err)
	p2, err := h.s.Authenticate(ctx, "Bearer "+s2, "")
	must(t, err)
	if h.s.Level(p2, "tools") != auth.Read || h.s.Level(p2, "pypi") != auth.Read || h.s.Allowed(p2, "tools", auth.Write) {
		t.Error("a scope widened its owner's rights")
	}

	// A scope that is not a list of repo names is refused, and recorded.
	for _, bad := range [][]string{{"*"}, {"Tools"}, {"a/b"}} {
		_, _, err := h.s.CreateToken(ctx, root, "ci", TokenSpec{Repos: bad})
		wantErr(t, err, ErrInvalid)
		if r := h.last(t); r.Action != audit.ActionTokenCreate || r.Result != audit.ResultFailed {
			t.Errorf("the refusal of %v: %+v", bad, r)
		}
	}
	// No scope is every repo of the owner, as before.
	_, full, err := h.s.CreateToken(ctx, root, "ci", TokenSpec{})
	must(t, err)
	if full.Repos != nil {
		t.Fatalf("an unscoped token: %v", full.Repos)
	}
	if _, has := h.last(t).Detail["repos"]; has {
		t.Error("an unscoped token's record names repos")
	}
}

// A search is hosted-aware (Plan P ruling R6): a principal whose only '*'
// is anonymous's does not get the unfiltered search once a hosted repo is
// configured, and sees no hosted row, even of a repo no longer configured.
func TestSearchIsHostedAware(t *testing.T) {
	h := newHarness(t)
	withHosted(h)
	inner := &fakeAdmin{objects: []admin.Object{
		{Repo: "pypi", Upstream: "pypi-org", Key: "a"},
		{Repo: "tools", Upstream: store.HostedUpstream, Key: "secret.txt"},
		{Repo: "gone", Upstream: store.HostedUpstream, Key: "old.txt"},
		{Repo: "gone", Upstream: "up", Key: "cached"},
	}}
	res, err := h.s.Admin(inner, Caller{Principal: auth.Anonymous, Via: audit.ViaAPI}).Search(ctx, "x", 10, false)
	must(t, err)
	var keys []string
	for _, o := range res.Objects {
		keys = append(keys, o.Key)
	}
	if !slices.Equal(keys, []string{"a", "cached"}) || inner.limits[0] != 100 {
		t.Fatalf("anonymous's search: %v, scanned %v", keys, inner.limits)
	}
	res, err = h.s.Admin(inner, root).Search(ctx, "x", 10, false)
	must(t, err)
	if res.Count != 4 {
		t.Fatalf("root's search: %+v", res)
	}
}

// With no hosted repo configured, anonymous's '*' gets the full search, and
// still sees no hosted row a removed hosted repo left behind (review M3);
// root sees them.
func TestFullSearchHidesLeftoverHostedRowsFromAnonymous(t *testing.T) {
	h := newHarness(t)
	inner := &fakeAdmin{objects: []admin.Object{
		{Repo: "pypi", Upstream: "pypi-org", Key: "a"},
		{Repo: "gone", Upstream: store.HostedUpstream, Key: "old.txt"},
		{Repo: "gone", Upstream: "up", Key: "cached"},
	}}
	res, err := h.s.Admin(inner, Caller{Principal: auth.Anonymous, Via: audit.ViaAPI}).Search(ctx, "x", 10, false)
	must(t, err)
	var keys []string
	for _, o := range res.Objects {
		keys = append(keys, o.Key)
	}
	if !slices.Equal(keys, []string{"a", "cached"}) || res.Count != 2 || inner.limits[0] != 10 {
		t.Fatalf("anonymous's search: %v, asked for %v", keys, inner.limits)
	}
	res, err = h.s.Admin(inner, root).Search(ctx, "x", 10, false)
	must(t, err)
	if res.Count != 3 {
		t.Fatalf("root's search: %+v", res)
	}
}

// Purge and invalidate of a hosted repo are refused (Plan P ruling R9), as
// an invalid request, before anything runs and without an ok record; a
// caller without the level is refused for that first.
func TestPurgeAndInvalidateRefuseHosted(t *testing.T) {
	h := newHarness(t)
	withHosted(h)
	inner := &fakeAdmin{}
	rs := h.s.Admin(inner, root)
	_, err := rs.Purge(ctx, admin.PurgeRequest{Repo: "tools", All: true})
	wantErr(t, err, admin.ErrInvalid)
	if !strings.Contains(err.Error(), "repo tools is hosted: delete with DELETE /tools/<path> (the delete level), which leaves a tombstone") {
		t.Errorf("purge: %v", err)
	}
	checkRecord(t, h.last(t), "root", audit.ActionPurge, "repo:tools", audit.ResultFailed)
	_, err = rs.Invalidate(ctx, admin.InvalidateRequest{Repo: "tools"})
	wantErr(t, err, admin.ErrInvalid)
	checkRecord(t, h.last(t), "root", audit.ActionInvalidate, "repo:tools", audit.ResultFailed)
	for _, r := range h.records(t) {
		if (r.Action == audit.ActionPurge || r.Action == audit.ActionInvalidate) && r.Result == audit.ResultOK {
			t.Errorf("an ok record for a refused operation: %+v", r)
		}
	}
	if len(inner.calls) != 0 {
		t.Fatalf("calls: %v", inner.calls)
	}
	h.users(t, map[string][]string{"alice": nil})
	_, err = h.s.Admin(inner, session("alice")).Purge(ctx, admin.PurgeRequest{Repo: "tools", All: true})
	wantErr(t, err, ErrForbidden)
	// A proxy repo is purged as ever.
	_, err = rs.Purge(ctx, admin.PurgeRequest{Repo: "pypi", All: true})
	must(t, err)
}

// Objects of a repo that is not configured as hosted hides the hosted rows
// it still holds from a principal whose '*' is anonymous's (lane B's open
// issue, Plan P ruling R6); a principal that reads it as hosted sees them.
func TestObjectsHidesHostedRowsOfAnUnconfiguredRepo(t *testing.T) {
	h := newHarness(t)
	withHosted(h)
	inner := &fakeAdmin{objects: []admin.Object{
		{Repo: "gone", Upstream: store.HostedUpstream, Key: "old.txt"},
		{Repo: "gone", Upstream: "up", Key: "cached"},
	}}
	res, err := h.s.Admin(inner, Caller{Principal: auth.Anonymous, Via: audit.ViaAPI}).Objects(ctx, admin.ObjectsQuery{Repo: "gone"})
	must(t, err)
	if res.Count != 1 || res.Objects[0].Key != "cached" {
		t.Fatalf("anonymous: %+v", res)
	}
	res, err = h.s.Admin(inner, root).Objects(ctx, admin.ObjectsQuery{Repo: "gone"})
	must(t, err)
	if res.Count != 2 {
		t.Fatalf("root: %+v", res)
	}
}

// RequireAdmin: the admin right, the password changed; a refused change is
// audited, a refused read is not.
func TestRequireAdmin(t *testing.T) {
	h := newHarness(t)
	withHosted(h)
	h.users(t, map[string][]string{"alice": nil, "carol": {auth.AdminsGroup}})
	must(t, h.s.RequireAdmin(ctx, root, audit.ActionHold, "tools"))
	must(t, h.s.RequireAdmin(ctx, session("carol"), audit.ActionHold, "tools"))
	n := len(h.records(t))
	wantErr(t, h.s.RequireAdmin(ctx, session("alice"), "", "tools"), ErrForbidden)
	if len(h.records(t)) != n {
		t.Error("a refused read was audited")
	}
	err := h.s.RequireAdmin(ctx, session("alice"), audit.ActionHold, "tools")
	wantErr(t, err, ErrForbidden)
	checkRecord(t, h.last(t), "alice", audit.ActionHold, "repo:tools", audit.ResultRefused)
}

// A request's level is its method's, but for npm's dist-tag removal on a
// hosted npm repo, which needs write (Plan R ruling R12): a DELETE of
// /-/package/<name>/dist-tags/<tag>, the name scoped or not; and for npm's
// audit and search POSTs there, which read (ruling R31). Anything else of
// that repo, and the same path on another repo, is its method's.
func TestRequestLevel(t *testing.T) {
	h := newHarness(t)
	withHosted(h)
	h.cfg.Repos = append(h.cfg.Repos, &config.Repo{Name: "js", Format: config.FormatNPM, Type: config.TypeHosted},
		&config.Repo{Name: "apps", Format: config.FormatOCI, Type: config.TypeHosted})
	for _, c := range []struct {
		repo, method, path string
		want               auth.Level
	}{
		{"js", http.MethodDelete, "/js/-/package/demo/dist-tags/beta", auth.Write},
		{"js", http.MethodDelete, "/js/-/package/@corp/lib/dist-tags/beta", auth.Write},
		{"js", http.MethodPut, "/js/-/package/@corp/lib/dist-tags/beta", auth.Write},
		{"js", http.MethodGet, "/js/-/package/@corp/lib/dist-tags", auth.Read},
		{"js", http.MethodDelete, "/js/-/package/demo/dist-tags/", auth.Delete},
		{"js", http.MethodDelete, "/js/-/package/demo/dist-tags", auth.Delete},
		{"js", http.MethodDelete, "/js/-/package/demo/dist-tags/beta/x", auth.Delete},
		{"js", http.MethodDelete, "/js/-/package/a/b/dist-tags/beta", auth.Delete},
		{"js", http.MethodDelete, "/js/-/package/@corp/@lib/dist-tags/beta", auth.Delete},
		{"js", http.MethodDelete, "/js/-/package/../dist-tags/beta", auth.Delete},
		{"js", http.MethodDelete, "/js/-/package/demo/other/beta", auth.Delete},
		{"js", http.MethodDelete, "/js/demo/-rev/1-abc", auth.Delete},
		{"js", http.MethodDelete, "/js/demo/-/demo-1.0.0.tgz/-rev/1-abc", auth.Delete},
		{"js", http.MethodDelete, "/js/x/-/package/demo/dist-tags/beta", auth.Delete},
		{"tools", http.MethodDelete, "/tools/-/package/demo/dist-tags/beta", auth.Delete},
		{"npm", http.MethodDelete, "/npm/-/package/demo/dist-tags/beta", auth.Read},
		// npm install's bulk audit and npm search POST on every repo they
		// meet: on a hosted npm repo they read (Plan R ruling R31), and the
		// format answers them 404, which npm install takes quietly.
		{"js", http.MethodPost, "/js/-/npm/v1/security/advisories/bulk", auth.Read},
		{"js", http.MethodPost, "/js/-/npm/v1/security/audits/quick", auth.Read},
		{"js", http.MethodPost, "/js/-/v1/search", auth.Read},
		{"js", http.MethodGet, "/js/-/v1/search", auth.Read},
		{"js", http.MethodPut, "/js/-/npm/v1/security/advisories/bulk", auth.Write},
		{"js", http.MethodDelete, "/js/-/npm/v1/security/advisories/bulk", auth.Delete},
		{"js", http.MethodPost, "/js/-/npm/v1/security", auth.Write},
		{"js", http.MethodPost, "/js/-/npm/v1/security/", auth.Write},
		{"js", http.MethodPost, "/js/-/v1/search/x", auth.Write},
		{"js", http.MethodPost, "/js/x/-/npm/v1/security/advisories/bulk", auth.Write},
		{"js", http.MethodPost, "/js/-/npm/v1/security/../../../demo", auth.Write},
		{"tools", http.MethodPost, "/tools/-/npm/v1/security/advisories/bulk", auth.Write},
		// The DELETE of a blob upload session of a hosted oci repo cancels
		// a push: write (Plan S ruling S4), by either route; anything else
		// it deletes needs delete.
		{"apps", http.MethodDelete, "/v2/apps/app/blobs/uploads/0f1e2d3c-0000-4000-8000-000000000000", auth.Write},
		{"apps", http.MethodDelete, "/v2/org/app/blobs/uploads/abc", auth.Write},
		{"apps", http.MethodDelete, "/v2/apps/app/blobs/uploads/", auth.Delete},
		{"apps", http.MethodDelete, "/v2/apps/app/blobs/sha256:abc", auth.Delete},
		{"apps", http.MethodDelete, "/v2/apps/app/manifests/v1", auth.Delete},
		{"apps", http.MethodDelete, "/v2/apps/app/blobs/uploads/../x", auth.Delete},
		{"apps", http.MethodDelete, "/v2//blobs/uploads/abc", auth.Delete},
		{"apps", http.MethodPatch, "/v2/apps/app/blobs/uploads/abc", auth.Write},
		{"tools", http.MethodDelete, "/v2/tools/app/blobs/uploads/abc", auth.Delete},
	} {
		r := httptest.NewRequest(c.method, "http://h"+c.path, nil)
		if got := h.s.RequestLevel(c.repo, r); got != c.want {
			t.Errorf("%s %s: %v, want %v", c.method, c.path, got, c.want)
		}
	}
	// A scope's "/" encoded as %2f arrives decoded in the path.
	r := httptest.NewRequest(http.MethodDelete, "http://h/js/-/package/@corp%2flib/dist-tags/beta", nil)
	if got := h.s.RequestLevel("js", r); got != auth.Write {
		t.Errorf("%%2f: %v", got)
	}
}
