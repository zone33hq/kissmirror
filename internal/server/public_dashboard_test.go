package server

import (
	"net/http"
	"strings"
	"testing"

	"github.com/zone33hq/kissmirror/internal/config"
	"github.com/zone33hq/kissmirror/internal/guides"
)

// Under `dashboard: public` the guides of an eligible repo whose upstreams
// are all presets are open to anyone; every other guide, and every pull,
// keeps the rules of the auth spec (public dashboard spec §5).
func TestPublicDashboardOpensPresetGuidesOnly(t *testing.T) {
	for _, mode := range []config.DashboardMode{config.DashboardPublic, config.DashboardOn} {
		g := newRig(t, func(o *rigOptions) {
			o.Auth = true
			o.Configure = func(c *config.Config) {
				c.Dashboard = mode
				c.Repo("tools").Upstreams[0].Preset = "a-preset"
				// files: a preset pointed at an internal registry.
				c.Repos = append(c.Repos, &config.Repo{Name: "files", Format: config.FormatRaw,
					Upstreams: []*config.Upstream{{Name: "up", Preset: "a-preset", URL: "https://harbor.corp.internal/", URLOverridden: true}}})
			}
		})
		g.closeAnonymous()
		public := mode == config.DashboardPublic
		resp, body := g.get(guides.Path + "tools/curl")
		if (resp.StatusCode == http.StatusOK) != public {
			t.Errorf("%s: the preset repo's guide without credentials: %d", mode, resp.StatusCode)
		}
		if public && strings.Contains(body, "harbor.corp.internal") {
			t.Errorf("%s: a public guide names the internal upstream", mode)
		}
		if resp, _ := g.get(guides.Path + "files/curl"); resp.StatusCode != http.StatusUnauthorized {
			t.Errorf("%s: the non-preset repo's guide without credentials: %d", mode, resp.StatusCode)
		}
		if _, body := g.get(guides.Path); strings.Contains(body, "/_guides/files/") || strings.Contains(body, "/_guides/tools/curl") != public {
			t.Errorf("%s: the index:\n%s", mode, body)
		}
		if resp, _ := g.get("/tools/a.txt"); resp.StatusCode != http.StatusUnauthorized {
			t.Errorf("%s: a pull without credentials: %d", mode, resp.StatusCode)
		}
		if resp, _ := g.get("/_status"); resp.StatusCode == http.StatusOK {
			t.Errorf("%s: /_status without credentials: %d", mode, resp.StatusCode)
		}
	}
}
