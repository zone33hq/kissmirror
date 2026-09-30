package authz

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"testing"

	"github.com/zone33hq/kissmirror/internal/admin"
	"github.com/zone33hq/kissmirror/internal/audit"
	"github.com/zone33hq/kissmirror/internal/auth"
)

// fakeAdmin records the calls that reach it and answers from a fixed list of
// objects.
type fakeAdmin struct {
	calls   []string
	limits  []int // of every search
	objects []admin.Object
	fail    error
}

func (f *fakeAdmin) Ready() bool { return true }

func (f *fakeAdmin) Objects(_ context.Context, q admin.ObjectsQuery) (admin.ObjectsResult, error) {
	f.calls = append(f.calls, "objects "+q.Repo)
	var objs []admin.Object
	for _, o := range f.objects {
		if o.Repo == q.Repo {
			objs = append(objs, o)
		}
	}
	return admin.ObjectsResult{Source: "index", Count: len(objs), Objects: objs}, nil
}

func (f *fakeAdmin) Search(_ context.Context, text string, limit int, _ bool) (admin.ObjectsResult, error) {
	f.calls = append(f.calls, "search")
	f.limits = append(f.limits, limit)
	objs := f.objects
	if limit > 0 && len(objs) > limit {
		objs = objs[:limit]
	}
	return admin.ObjectsResult{Source: "index", Count: len(objs), Objects: objs}, nil
}

func (f *fakeAdmin) Blobs(context.Context, string, int, bool) (admin.BlobsResult, error) {
	f.calls = append(f.calls, "blobs")
	return admin.BlobsResult{}, nil
}

func (f *fakeAdmin) Purge(_ context.Context, req admin.PurgeRequest) (admin.PurgeResult, error) {
	f.calls = append(f.calls, "purge "+req.Repo)
	return admin.PurgeResult{Source: "index", Deleted: 3, Bytes: 300, Configured: true}, f.fail
}

func (f *fakeAdmin) Invalidate(_ context.Context, req admin.InvalidateRequest) (admin.InvalidateResult, error) {
	f.calls = append(f.calls, "invalidate "+req.Repo)
	return admin.InvalidateResult{Source: "index", Invalidated: 2}, f.fail
}

func (f *fakeAdmin) Cleanup(context.Context, string) (admin.CleanupResult, error) {
	f.calls = append(f.calls, "cleanup")
	return admin.CleanupResult{Cleanup: json.RawMessage(`{}`)}, f.fail
}

// A search by a caller who cannot read every repo is filtered after the
// scan, and the scan is bounded (fix wave M5): ten times the rows asked for,
// at most 10,000, so that a reader of one small repo cannot make every
// search read the whole index. A scan that reached its bound before the page
// was full says so.
func TestFilteredSearchIsBounded(t *testing.T) {
	h := newHarness(t)
	must(t, h.s.RevokeGrant(ctx, root, auth.AnonymousGroup, auth.AllRepos))
	must(t, h.s.CreateGroup(ctx, root, "dev", ""))
	must(t, h.s.Grant(ctx, root, "dev", "pypi", auth.Read))
	h.users(t, map[string][]string{"alice": {"dev"}})
	var objs []admin.Object
	for i := range 30 {
		objs = append(objs, admin.Object{Repo: "docker", Key: fmt.Sprint(i)})
	}
	inner := &fakeAdmin{objects: append(objs, admin.Object{Repo: "pypi", Key: "late"})}
	svc := h.s.Admin(inner, session("alice"))
	res, err := svc.Search(ctx, "x", 2, false)
	must(t, err)
	if len(res.Objects) != 0 || !res.Truncated || inner.limits[0] != 20 {
		t.Fatalf("a page of 2: %+v, scanned %v", res, inner.limits)
	}
	res, err = svc.Search(ctx, "x", 0, false)
	must(t, err)
	if len(res.Objects) != 1 || res.Truncated || inner.limits[1] != 10_000 {
		t.Fatalf("no limit: %+v, scanned %v", res, inner.limits)
	}
	res, err = svc.Search(ctx, "x", 5000, false)
	must(t, err)
	if inner.limits[2] != 10_000 || res.Truncated {
		t.Fatalf("a large page: %+v, scanned %v", res, inner.limits)
	}
}

// The step-1 admin operations through authz (spec §4.2's table): objects and
// search need read, invalidate write, purge delete, cleanup and blobs admin;
// every change is audited before it runs, and refused when it cannot be.
func TestAdminWrapper(t *testing.T) {
	h := newHarness(t)
	must(t, h.s.RevokeGrant(ctx, root, auth.AnonymousGroup, auth.AllRepos))
	must(t, h.s.CreateGroup(ctx, root, "dev", ""))
	must(t, h.s.Grant(ctx, root, "dev", "pypi", auth.Write))
	must(t, h.s.Grant(ctx, root, "dev", "npm", auth.Delete))
	h.users(t, map[string][]string{"alice": {"dev"}})
	alice := session("alice")
	inner := &fakeAdmin{objects: []admin.Object{{Repo: "pypi", Key: "a"}, {Repo: "docker", Key: "b"}, {Repo: "npm", Key: "c"}, {Repo: "docker", Key: "d"}}}
	svc := h.s.Admin(inner, alice)

	_, err := svc.Objects(ctx, admin.ObjectsQuery{Repo: "pypi"})
	must(t, err)
	_, err = svc.Objects(ctx, admin.ObjectsQuery{Repo: "docker"})
	wantErr(t, err, ErrForbidden)

	res, err := svc.Search(ctx, "x", 2, false)
	must(t, err)
	if res.Count != 2 || len(res.Objects) != 2 || res.Objects[0].Key != "a" || res.Objects[1].Key != "c" {
		t.Fatalf("search: %+v", res)
	}

	_, err = svc.Invalidate(ctx, admin.InvalidateRequest{Repo: "pypi"})
	must(t, err)
	r := h.last(t)
	checkRecord(t, r, "alice", audit.ActionInvalidate, "repo:pypi", audit.ResultOK)
	_, err = svc.Invalidate(ctx, admin.InvalidateRequest{Repo: "docker"})
	wantErr(t, err, ErrForbidden)
	checkRecord(t, h.last(t), "alice", audit.ActionInvalidate, "repo:docker", audit.ResultRefused)

	_, err = svc.Purge(ctx, admin.PurgeRequest{Repo: "pypi", All: true})
	wantErr(t, err, ErrForbidden)
	_, err = svc.Purge(ctx, admin.PurgeRequest{Repo: "npm", Glob: "left-pad/*"})
	must(t, err)
	r = h.last(t)
	checkRecord(t, r, "alice", audit.ActionPurge, "repo:npm", audit.ResultOK)
	if r.Detail["glob"] != "left-pad/*" {
		t.Fatalf("the purge's scope: %+v", r.Detail)
	}

	_, err = svc.Cleanup(ctx, "admin")
	wantErr(t, err, ErrForbidden)
	_, err = svc.Blobs(ctx, "", 10, false)
	wantErr(t, err, ErrForbidden)

	if want := []string{"objects pypi", "search", "invalidate pypi", "purge npm"}; !slices.Equal(inner.calls, want) {
		t.Fatalf("calls: %v, want %v", inner.calls, want)
	}

	// Root can do everything; its search is not filtered.
	rs := h.s.Admin(inner, root)
	res, err = rs.Search(ctx, "x", 0, false)
	must(t, err)
	if res.Count != 4 {
		t.Fatalf("root's search: %+v", res)
	}
	_, err = rs.Cleanup(ctx, "admin")
	must(t, err)
	checkRecord(t, h.last(t), "root", audit.ActionCleanupRun, "", audit.ResultOK)
	_, err = rs.Blobs(ctx, "", 10, false)
	must(t, err)

	// A read-only admin token cannot purge (acceptance 4).
	ro := Caller{Principal: auth.Principal{Name: "alice", Kind: auth.KindUser, TokenID: "0123456789ab", ReadOnly: true}, Via: audit.ViaMCP}
	must(t, h.s.SetUserGroups(ctx, root, "alice", []string{auth.AdminsGroup}))
	_, err = h.s.Admin(inner, ro).Purge(ctx, admin.PurgeRequest{Repo: "npm", All: true})
	wantErr(t, err, ErrForbidden)

	// An operation that fails is recorded as failed, after its ok.
	inner.fail = errors.New("disk on fire")
	_, err = rs.Purge(ctx, admin.PurgeRequest{Repo: "npm", All: true})
	if err == nil {
		t.Fatal("the failure was lost")
	}
	checkRecord(t, h.last(t), "root", audit.ActionPurge, "repo:npm", audit.ResultFailed)
	inner.fail = nil

	// Fail closed: with the audit log down, nothing reaches the store.
	h.log.Close()
	n := len(inner.calls)
	_, err = rs.Purge(ctx, admin.PurgeRequest{Repo: "npm", All: true})
	wantErr(t, err, ErrAuditUnavailable)
	_, err = rs.Invalidate(ctx, admin.InvalidateRequest{Repo: "npm"})
	wantErr(t, err, ErrAuditUnavailable)
	_, err = rs.Cleanup(ctx, "admin")
	wantErr(t, err, ErrAuditUnavailable)
	if len(inner.calls) != n {
		t.Fatalf("calls with the audit log down: %v", inner.calls[n:])
	}
}
