package hosted

import (
	"testing"
	"time"

	"github.com/zone33hq/kissmirror/internal/audit"
)

// The plan and the report of a hosted oci repo say whether the pass
// collects layers (Plan S rulings S6, S31), so that the operators' tools
// say what the plan does not preview and what the pass removed, 0
// included: the plan of an oci repo says so and that of another format
// does not; the report says the collection ran with nothing to collect,
// ran and removed a layer, and did not run when its record could not be
// written.
func TestOCIPlanAndReportSayTheCollection(t *testing.T) {
	g := ociRig(t)
	p, err := g.svc.Plan(ctx, g.repo)
	if err != nil || !p.GC {
		t.Fatalf("the plan of an oci repo: %+v %v", p, err)
	}
	raw := newRig(t)
	if p, err := raw.svc.Plan(ctx, raw.repo); err != nil || p.GC {
		t.Fatalf("the plan of a raw repo: %+v %v", p, err)
	}

	rep, err := g.svc.Run(ctx, admin, g.repo, false)
	if err != nil || !rep.GC || rep.GCBlobs != 0 {
		t.Fatalf("nothing to collect: %+v %v", rep, err)
	}
	orphan := g.blob("orphan layer")
	g.clock.advance(OCIBlobGrace + time.Minute)
	g.audit.failing(audit.ResultOK, true)
	if rep, err := g.svc.Run(ctx, admin, g.repo, false); err != nil || rep.GC || rep.GCBlobs != 0 {
		t.Fatalf("unaudited: %+v %v", rep, err)
	}
	g.audit.failing(audit.ResultOK, false)
	if rep, err := g.svc.Run(ctx, admin, g.repo, false); err != nil || !rep.GC || rep.GCBlobs != 1 || g.blobThere(orphan) {
		t.Fatalf("collected: %+v %v", rep, err)
	}
}
