package hostedapi

import (
	"net/http"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/zone33hq/kissmirror/internal/audit"
	"github.com/zone33hq/kissmirror/internal/auth"
	"github.com/zone33hq/kissmirror/internal/authz"
	"github.com/zone33hq/kissmirror/internal/hosted"
	"github.com/zone33hq/kissmirror/internal/store"
)

// publishNPM stores a version's tarball in the hosted npm repo "js", as the
// npm format writes it: the key <name>/-/<unscoped>-<version>.tgz, the name
// its package, with the dist-tags given (latest too when the package has
// none).
func (g *rig) publishNPM(pkg, version string, tags ...string) {
	g.t.Helper()
	repo := g.ops.Config.Repo("js")
	key := hosted.NPMKey(pkg, version)
	body := "tarball of " + pkg + "@" + version
	if _, err := g.svc.Publish(ctx, hosted.Upload{Repo: repo, Key: key, Package: hosted.PackageOf(repo, key), Name: pkg, Version: version,
		Body: strings.NewReader(body), Length: int64(len(body)), Caller: ci, Kind: store.KindFile, Tags: tags}); err != nil {
		g.t.Fatal(err)
	}
}

// The units of an npm repo through the socket, as root (Plan R ruling
// R13): hold, release and tombstone rm take <package>@<version>, split at
// the last "@" so that a scope stays whole, the version as a person types
// it (a leading "v" or "=", spaces) cleaned to the one the plan lists; the
// plan carries each version's dist-tags, latest first, and its
// deprecation; a pypi-only operation on an npm repo says which npm command
// does it; each refusal has its status.
func TestNPMUnitEndpoints(t *testing.T) {
	g := newRig(t)
	g.publishNPM("@corp/lib", "1.0.0", "next")
	g.publishNPM("@corp/lib", "1.1.0-rc.1", "beta")
	g.publishNPM("demo", "1.0.0")
	g.publishNPM("demo", "1.1.0")
	repo := g.ops.Config.Repo("js")
	if err := g.svc.SetState(ctx, ci, repo, "demo@1.1.0", store.StateDeprecated, "use 2.x"); err != nil {
		t.Fatal(err)
	}

	if err := g.post(PathHold, HoldRequest{Repo: "js", Unit: " @corp/lib@v1.0.0 ", Reason: "legal"}, nil); err != nil {
		t.Fatal(err)
	}
	var p hosted.RetentionPlan
	if err := g.post(PathRetentionPlan, RepoRequest{Repo: "js"}, &p); err != nil {
		t.Fatal(err)
	}
	type shown struct {
		Protected, State, Reason string
		Tags                     []string
	}
	got := map[string]shown{}
	for _, d := range p.Units {
		got[d.Name] = shown{d.Protected, d.State, d.StateReason, d.Tags}
	}
	want := map[string]shown{
		"@corp/lib@1.0.0":      {Protected: "hold: legal", Tags: []string{"latest", "next"}},
		"@corp/lib@1.1.0-rc.1": {Protected: "dist-tag: beta", Tags: []string{"beta"}},
		"demo@1.0.0":           {Protected: "dist-tag: latest", Tags: []string{"latest"}},
		"demo@1.1.0":           {State: store.StateDeprecated, Reason: "use 2.x"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("plan\n got %+v\nwant %+v", got, want)
	}
	if err := g.post(PathRelease, HoldRequest{Repo: "js", Unit: "@corp/lib@=1.0.0"}, nil); err != nil {
		t.Fatal(err)
	}

	// A deleted version's tombstone is removed by its unit, the version
	// cleaned as for a hold, or by its key.
	root := authz.Caller{Principal: auth.Root, Via: audit.ViaCLI, IP: "127.0.0.1"}
	for _, unit := range []string{"demo@1.1.0", "@corp/lib@1.1.0-rc.1"} {
		if _, err := g.svc.DeleteUnit(ctx, root, repo, unit); err != nil {
			t.Fatal(err)
		}
	}
	if err := g.post(PathTombstoneRemove, TombstoneRequest{Repo: "js", Key: "demo@v1.1.0"}, nil); err != nil {
		t.Fatal(err)
	}
	if err := g.post(PathTombstoneRemove, TombstoneRequest{Repo: "js", Key: "@corp/lib/-/lib-1.1.0-rc.1.tgz"}, nil); err != nil {
		t.Fatal(err)
	}

	for _, c := range []struct {
		path string
		body any
		want int
		says string
	}{
		{PathHold, HoldRequest{Repo: "js", Unit: "@corp/lib", Reason: "x"}, http.StatusBadRequest, "<package>@<version>"},
		{PathHold, HoldRequest{Repo: "js", Unit: "@corp/lib@", Reason: "x"}, http.StatusBadRequest, "<package>@<version>"},
		{PathHold, HoldRequest{Repo: "js", Unit: "corp/lib@1.0.0", Reason: "x"}, http.StatusBadRequest, "<package>@<version>"},
		{PathHold, HoldRequest{Repo: "js", Unit: "demo@1.0", Reason: "x"}, http.StatusBadRequest, "not a semver version"},
		{PathHold, HoldRequest{Repo: "js", Unit: "demo==1.0.0", Reason: "x"}, http.StatusBadRequest, "<package>@<version>"},
		{PathHold, HoldRequest{Repo: "js", Unit: "demo@9.9.9", Reason: "x"}, http.StatusNotFound, "demo@9.9.9"},
		{PathRelease, HoldRequest{Repo: "js", Unit: "demo@1.0.0"}, http.StatusConflict, ""},
		{PathTombstoneRemove, TombstoneRequest{Repo: "js", Key: "demo@1.1.0"}, http.StatusNotFound, ""},
		{PathTombstoneRemove, TombstoneRequest{Repo: "js", Key: "demo"}, http.StatusBadRequest, "<package>@<version>"},
		{PathYank, YankRequest{Repo: "js", Project: "demo", Version: "1.0.0"}, http.StatusBadRequest, "npm deprecate"},
		{PathUnyank, YankRequest{Repo: "js", Project: "demo", Version: "1.0.0"}, http.StatusBadRequest, "npm deprecate"},
		{PathPyPIDelete, DeleteRequest{Repo: "js", Project: "demo", Version: "1.0.0"}, http.StatusBadRequest, "npm unpublish"},
	} {
		err := g.post(c.path, c.body, nil)
		if status(err) != c.want || c.says != "" && !strings.Contains(err.Error(), c.says) {
			t.Errorf("%s %+v: %v, want %d saying %q", c.path, c.body, err, c.want, c.says)
		}
	}
	if _, err := g.st.Stat(ctx, store.ID{Repo: "js", Upstream: store.HostedUpstream, Key: hosted.NPMKey("demo", "1.0.0")}); err != nil {
		t.Errorf("a refused operation deleted demo@1.0.0: %v", err)
	}

	// The hold, the release and the tombstone removals are audited under
	// the unit's cleaned name, or the key.
	records, _, err := audit.ReadDir(ctx, filepath.Join(g.data, "audit"), audit.Query{})
	if err != nil {
		t.Fatal(err)
	}
	slices.Reverse(records)
	var ops []string
	for _, r := range records {
		switch r.Action {
		case audit.ActionHold, audit.ActionRelease, audit.ActionTombstoneRemove:
			ops = append(ops, r.Action+" "+r.Target+" "+r.Result)
		}
	}
	wantOps := []string{"hold repo:js ok", "release repo:js ok", "tombstone.remove repo:js ok", "tombstone.remove repo:js ok"}
	if !reflect.DeepEqual(ops, wantOps) {
		t.Errorf("audit %q, want %q", ops, wantOps)
	}
}
