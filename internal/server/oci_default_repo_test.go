package server

import (
	"net/http"
	"strings"
	"testing"

	"github.com/zone33hq/kissmirror/internal/config"
)

// Without a default repo, a bare /v2/<name> that names no repo is the
// registry's JSON NAME_UNKNOWN, which a client prints, not a plain-text
// 404; the probe answered in the default repo's place is not sniffed (Plan
// S ruling S98, review 1 m12).
func TestOCIWithoutADefaultRepoAnswersAsARegistry(t *testing.T) {
	g := newRig(t, withOCI(func(c *config.Config) { c.OCI.DefaultRepo = "" }))
	resp, body := g.get("/v2/library/nginx/manifests/latest")
	if resp.StatusCode != http.StatusNotFound || resp.Header.Get("Content-Type") != "application/json" || !strings.Contains(body, `"NAME_UNKNOWN"`) {
		t.Fatalf("%d %q %q", resp.StatusCode, resp.Header.Get("Content-Type"), body)
	}
	if resp, _ := g.get("/v2/"); resp.Header.Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("probe headers %v", resp.Header)
	}
}
