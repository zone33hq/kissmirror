package authz

import (
	"strings"
	"testing"

	"github.com/zone33hq/kissmirror/internal/auth"
	"github.com/zone33hq/kissmirror/internal/config"
)

// The open probe of Plan S ruling S48: a main listener whose anonymous
// group reads an oci repo and that serves a hosted oci repo, which is then
// named with the fix; a hosted repo with a port of its own is not, and the
// state follows the anonymous group's grants as they change.
func TestOpenProbe(t *testing.T) {
	h := newHarness(t)
	if _, ok := h.s.OpenProbe(); ok {
		t.Fatal("an open probe without an oci repo")
	}
	h.cfg.Repos = append(h.cfg.Repos,
		&config.Repo{Name: "docker", Format: config.FormatOCI},
		&config.Repo{Name: "apps", Format: config.FormatOCI, Type: config.TypeHosted},
		&config.Repo{Name: "releases", Format: config.FormatOCI, Type: config.TypeHosted, Listen: "0.0.0.0:8083"},
		&config.Repo{Name: "cache", Format: config.FormatOCI, Type: config.TypeHosted},
	)
	p, ok := h.s.OpenProbe()
	if !ok || p.Open != "docker" || strings.Join(p.Hosted, ",") != "apps,cache" {
		t.Fatalf("anonymous reading the proxy repo: %+v, %v", p, ok)
	}
	w := p.Warning()
	for _, want := range []string{"anonymous may read the oci repo docker", "podman, skopeo and buildah", "to apps, cache fail (authentication required)",
		"give each a port of its own (listen:)"} {
		if !strings.Contains(w, want) {
			t.Errorf("the warning lacks %q: %s", want, w)
		}
	}
	if w := (OpenProbe{Open: "docker", Hosted: []string{"apps"}}).Warning(); !strings.Contains(w, "give it a port of its own") {
		t.Errorf("one repo: %s", w)
	}

	// Closed to anonymous, the probe asks: nothing to warn about.
	must(t, h.s.RevokeGrant(ctx, root, auth.AnonymousGroup, auth.AllRepos))
	if p, ok := h.s.OpenProbe(); ok {
		t.Errorf("a closed instance: %+v", p)
	}
	// A hosted repo anonymous reads opens the probe as well.
	must(t, h.s.Grant(ctx, root, auth.AnonymousGroup, "cache", auth.Read))
	if p, ok := h.s.OpenProbe(); !ok || p.Open != "cache" || strings.Join(p.Hosted, ",") != "apps,cache" {
		t.Errorf("anonymous reading cache: %+v, %v", p, ok)
	}
	// Every hosted repo on a port of its own: nothing is pushed through
	// the main listener.
	for _, r := range h.cfg.Repos {
		if r.Hosted() && r.Format == config.FormatOCI {
			r.Listen = "0.0.0.0:0"
		}
	}
	if p, ok := h.s.OpenProbe(); ok {
		t.Errorf("every hosted repo on its own port: %+v", p)
	}
}
