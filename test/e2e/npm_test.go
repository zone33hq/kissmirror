//go:build e2e

package e2e

import (
	"fmt"
	"strings"
	"testing"

	"github.com/zone33hq/kissmirror/test/e2e/fixture"
)

// The npm rows of npm spec §9.2. Two fixture registries stand behind the
// npm repo: the public one, which the registry.npmjs.org preset points at,
// and a private one that holds the @km-internal scope, behind a token, and
// is pinned to it. What a client made the mirror ask is counted over the
// row's own packages, so that rows running at the same time do not see
// each other's traffic.

// npmInternalScope is the scope the npm repo pins to the private registry.
const npmInternalScope = "@km-internal"

// The private npm registry's bearer token reaches the binary through the
// environment, like the other fixtures' credentials.
const (
	npmToken    = "e2e-npm-not-a-real-secret"
	npmTokenEnv = "KM_E2E_NPM_TOKEN"
)

// npmAlias is the Nexus-shaped URL of the npm repo (OCI spec §4.4): an
// existing client configuration that names it keeps working.
const npmAlias = "/repository/npm-group"

// npmRepoConfig is the npm repo of the instance: the pinned registry first,
// the public registry's preset pointed at the public fixture second, so
// that audit and search go where the preset's services say (npm spec §5).
func (in *instance) npmRepoConfig() string {
	return fmt.Sprintf(`  npm:
    format: npm
    aliases: [%q]
    upstreams:
      - name: internal-npm
        url: %q
        names: [%q]
        ttl: 10m
        auth:
          token_env: %s
      - preset: registry.npmjs.org
        url: %q
        ttl: 10m
`, npmAlias, in.npmInternal.URL()+"/", npmInternalScope+"/*", npmTokenEnv, in.npmPublic.URL()+"/")
}

// npmFor is the registry a row's packages live on.
func (in *instance) npmFor(r *Row) *fixture.NPMRegistry {
	if r.Upstream == "internal" {
		return in.npmInternal
	}
	return in.npmPublic
}

// npmNames are a row's packages.
func npmNames(r *Row) fixture.NPMNames {
	if r.Upstream == "internal" {
		return fixture.NPMFamily(npmInternalScope, r.Family)
	}
	return fixture.NPMFamily("", r.Family)
}

// npmOwns reports whether a counted path is about one of the row's
// packages: its document, or one of its tarballs, however requested.
func (v vars) npmOwns(path string) bool {
	path = strings.TrimPrefix(path, fixture.HeadKey(""))
	for _, name := range []string{v.NPMApp, v.NPMLib, v.NPMCore, v.NPMUtil} {
		if path == "/"+name || strings.HasPrefix(path, "/"+name+"/-/") {
			return true
		}
	}
	return false
}

func (v vars) npmTarballs(c fixture.Counts) int {
	return c.Matching(func(p string) bool { return v.npmOwns(p) && fixture.IsNPMTarball(p) })
}

func (v vars) npmDocuments(c fixture.Counts) int {
	return c.Matching(func(p string) bool { return v.npmOwns(p) && !strings.Contains(p, "/-/") })
}

// assertNPM checks what an npm row made the mirror ask the registry: a cold
// install downloads, a warm one downloads no tarball (acceptance criterion
// 1), and no client ever reached the registry around the mirror
// (criterion 2): every request the registry saw for the row's packages
// carried the mirror's User-Agent.
func assertNPM(t *testing.T, r *Row, v vars, first, last, total, clients fixture.Counts) {
	t.Helper()
	f := r.Assert.Fixture
	if n := v.npmTarballs(first); n < f.TarballsFirstMin {
		t.Errorf("the first run made the registry serve %d tarballs, want at least %d (%v)", n, f.TarballsFirstMin, first.Paths())
	}
	if f.TarballsLast != nil {
		if n := v.npmTarballs(last); n != *f.TarballsLast {
			t.Errorf("the last run made the registry serve %d tarballs, want %d (%v)", n, *f.TarballsLast, last.Paths())
		}
	}
	if n := v.npmDocuments(total); n < f.DocumentsMin {
		t.Errorf("the registry served %d documents, want at least %d (%v)", n, f.DocumentsMin, total.Paths())
	}
	if f.DocumentsLast != nil {
		if n := v.npmDocuments(last); n != *f.DocumentsLast {
			t.Errorf("the last run made the registry serve %d documents, want %d (%v)", n, *f.DocumentsLast, last.Paths())
		}
	}
	if n := clients.Matching(v.npmOwns); n != 0 {
		t.Errorf("a client reached the registry %d times without the mirror (%v)", n, clients.Paths())
	}
}

// assertNPMPinsHeld is acceptance criterion 3: the pinned scope never
// reaches the public registry, and the public names never reach the pinned
// one.
func assertNPMPinsHeld(t *testing.T, in *instance) {
	t.Helper()
	for _, p := range in.npmPublic.Snapshot().Paths() {
		if strings.Contains(p, npmInternalScope) {
			t.Errorf("the public npm registry was asked for the pinned scope: %s", p)
		}
	}
	for _, p := range in.npmInternal.Snapshot().Paths() {
		if !strings.Contains(p, npmInternalScope+"/") {
			t.Errorf("the pinned npm registry was asked for a name outside its scope: %s", p)
		}
	}
}
