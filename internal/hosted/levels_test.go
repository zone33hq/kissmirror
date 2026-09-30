package hosted

import (
	"testing"

	"github.com/zone33hq/kissmirror/internal/audit"
	"github.com/zone33hq/kissmirror/internal/auth"
)

// fakeRights is the level of each principal on the repo "tools".
type fakeRights map[string]auth.Level

func (f fakeRights) Allowed(p auth.Principal, repo string, lvl auth.Level) bool {
	return repo == "tools" && f[p.Name] >= lvl
}

// auditorWithRights is an auditor that answers rights too, as
// *authz.Service does.
type auditorWithRights struct {
	*fakeAuditor
	fakeRights
}

// A format checks the level a request needs beyond its method's (Plan R
// ruling R12): npm's unpublish is a PUT that needs delete. A caller without
// it is refused with ErrForbidden, audited with the level it needed; with no
// rights to ask, nothing is allowed; the auditor's rights are taken when
// none are given.
func TestRequireLevel(t *testing.T) {
	g := npmRig(t)
	rights := fakeRights{"ci-bot": auth.Write, "alice": auth.Delete}
	svc, err := New(Deps{Config: g.cfg, Store: g.st, Index: g.ix, Engine: g.eng, Audit: g.audit, Rights: rights, Now: g.clock.now})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.RequireLevel(ctx, admin, g.repo, auth.Delete, audit.ActionDelete, "demo@1.0.0"); err != nil {
		t.Fatal(err)
	}
	if !svc.Allowed(ci, "tools", auth.Write) || svc.Allowed(ci, "tools", auth.Delete) || svc.Allowed(admin, "other", auth.Read) {
		t.Error("Allowed")
	}
	wantErr(t, svc.RequireLevel(ctx, ci, g.repo, auth.Delete, audit.ActionDelete, "demo@1.0.0"), ErrForbidden)
	calls := g.audit.recorded()
	if len(calls) != 1 || calls[0].action != audit.ActionDelete || calls[0].result != audit.ResultRefused ||
		calls[0].key != "demo@1.0.0" || calls[0].detail["reason"] != "delete needed" || calls[0].actor != "ci-bot" {
		t.Fatalf("audit %+v", calls)
	}

	// The rig's auditor answers no rights: nothing is allowed.
	if g.svc.Allowed(admin, "tools", auth.Read) {
		t.Error("allowed without rights")
	}
	wantErr(t, g.svc.RequireLevel(ctx, admin, g.repo, auth.Delete, audit.ActionDelete, "demo@1.0.0"), ErrForbidden)

	both, err := New(Deps{Config: g.cfg, Store: g.st, Index: g.ix, Engine: g.eng, Audit: auditorWithRights{g.audit, rights}, Now: g.clock.now})
	if err != nil {
		t.Fatal(err)
	}
	if !both.Allowed(admin, "tools", auth.Delete) || both.Allowed(ci, "tools", auth.Delete) {
		t.Error("the auditor's rights were not taken")
	}
}
