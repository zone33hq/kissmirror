package hosted

import (
	"reflect"
	"testing"

	"github.com/zone33hq/kissmirror/internal/store"
)

// An npm unit carries what the operators' listings show of it (Plan R
// ruling R13): its deprecation with the message (ruling R10), and the
// dist-tags that point to it, latest first then the others in order, even
// when a hold, not a tag, is what protects it. Unit, the one-unit read,
// says the same.
func TestNPMUnitsCarryStateAndTags(t *testing.T) {
	g := npmRig(t)
	g.mustPublishNPM("@corp/lib", "1.0.0", "next", "beta")
	g.mustPublishNPM("@corp/lib", "2.0.0")
	if err := g.svc.SetPointer(ctx, ci, g.repo, "@corp/lib", "latest", "1.0.0"); err != nil {
		t.Fatal(err)
	}
	if err := g.svc.Hold(ctx, admin, g.repo, "@corp/lib@1.0.0", "legal"); err != nil {
		t.Fatal(err)
	}
	if err := g.svc.SetState(ctx, ci, g.repo, "@corp/lib@2.0.0", store.StateDeprecated, "use 3.x: CVE-2026-1"); err != nil {
		t.Fatal(err)
	}
	units, err := g.svc.Units(ctx, g.repo)
	if err != nil || len(units) != 2 {
		t.Fatalf("units %+v %v", units, err)
	}
	type shown struct {
		Protected, State, Reason string
		Tags                     []string
	}
	want := map[string]shown{
		"@corp/lib@1.0.0": {Protected: "hold: legal", Tags: []string{"latest", "beta", "next"}},
		"@corp/lib@2.0.0": {State: store.StateDeprecated, Reason: "use 3.x: CVE-2026-1"},
	}
	src, err := g.svc.source(g.repo)
	if err != nil {
		t.Fatal(err)
	}
	for _, u := range units {
		got := shown{u.Protected, u.State, u.StateReason, u.Tags}
		if !reflect.DeepEqual(got, want[u.Name]) {
			t.Errorf("%s: %+v, want %+v", u.Name, got, want[u.Name])
		}
		one, err := src.Unit(ctx, g.repo, u.Name)
		if err != nil {
			t.Fatal(err)
		}
		if got := (shown{one.Protected, one.State, one.StateReason, one.Tags}); !reflect.DeepEqual(got, want[u.Name]) {
			t.Errorf("Unit %s: %+v, want %+v", u.Name, got, want[u.Name])
		}
	}
	if err := g.svc.SetState(ctx, ci, g.repo, "@corp/lib@2.0.0", "", ""); err != nil {
		t.Fatal(err)
	}
	u, err := src.Unit(ctx, g.repo, "@corp/lib@2.0.0")
	if err != nil || u.State != "" || u.StateReason != "" {
		t.Fatalf("after the undeprecate: %+v %v", u, err)
	}
}
