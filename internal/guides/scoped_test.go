package guides

import (
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/zone33hq/kissmirror/internal/config"
)

// hostedOnly is a guide that applies to hosted repos only, like raw's upload
// guide (Plan P ruling R18).
type hostedOnly struct{ fakeTemplate }

func (hostedOnly) ForRepo(r *config.Repo) bool { return r.Hosted() }

func scopedRig() (*Registry, *config.Config) {
	cfg := &config.Config{Repos: []*config.Repo{
		{Name: "files", Format: config.FormatRaw, Upstreams: []*config.Upstream{{Name: "up", URL: "https://up.example/"}}},
		{Name: "tools", Format: config.FormatRaw, Type: config.TypeHosted},
	}}
	reg := New()
	reg.Add(config.FormatRaw, fakeTemplate{env: "curl", title: "curl", body: "# curl"})
	reg.Add(config.FormatRaw, hostedOnly{fakeTemplate{env: "upload", title: "Upload", body: "# upload"}})
	return reg, cfg
}

// A scoped template is every repo's business in Envs, which is what the
// client matrix walks, and only its own repos' in RepoEnvs and List.
func TestAScopedTemplateAppliesToTheReposItAccepts(t *testing.T) {
	reg, cfg := scopedRig()
	if got := strings.Join(reg.Envs(config.FormatRaw), ","); got != "curl,upload" {
		t.Errorf("Envs: %s", got)
	}
	if got := strings.Join(reg.RepoEnvs(cfg.Repo("files")), ","); got != "curl" {
		t.Errorf("RepoEnvs(files): %s", got)
	}
	if got := strings.Join(reg.RepoEnvs(cfg.Repo("tools")), ","); got != "curl,upload" {
		t.Errorf("RepoEnvs(tools): %s", got)
	}
	var list []string
	for _, e := range reg.List(cfg) {
		list = append(list, e.Repo+"/"+e.Env)
	}
	if want := []string{"files/curl", "tools/curl", "tools/upload"}; !slices.Equal(list, want) {
		t.Errorf("List: %v, want %v", list, want)
	}
}

// Rendering a scoped guide for a repo it does not accept is refused, so that
// no page, CLI or snippet shows a proxy repo how to upload.
func TestAScopedTemplateRefusesAnotherRepo(t *testing.T) {
	reg, cfg := scopedRig()
	_, err := reg.Render(config.FormatRaw, "upload", DataForHost("https://m.example", cfg.Repo("files"), ""))
	if !errors.Is(err, ErrNotForRepo) {
		t.Errorf("Render(files/upload): %v, want ErrNotForRepo", err)
	}
	if _, err := reg.Snippet("upload", "upload.conf", DataForHost("https://m.example", cfg.Repo("files"), "")); !errors.Is(err, ErrNotForRepo) {
		t.Errorf("Snippet(files/upload): %v, want ErrNotForRepo", err)
	}
	g, err := reg.Render(config.FormatRaw, "upload", DataForHost("https://m.example", cfg.Repo("tools"), ""))
	if err != nil || len(g.Snippets) != 1 {
		t.Fatalf("Render(tools/upload): %+v, %v", g, err)
	}
}

// The guides endpoint follows: the index lists the scoped guide under the
// repos it accepts only, and another repo's address is a 404.
func TestTheEndpointHonoursTheScope(t *testing.T) {
	reg, cfg := scopedRig()
	h := Handler(reg, cfg, nil)
	body := get(t, h, Path).Body.String()
	if !strings.Contains(body, `href="/_guides/tools/upload"`) || strings.Contains(body, `href="/_guides/files/upload"`) {
		t.Errorf("index:\n%s", body)
	}
	if w := get(t, h, Path+"files/upload"); w.Code != http.StatusNotFound {
		t.Errorf("files/upload: %d", w.Code)
	}
	if w := get(t, h, Path+"tools/upload"); w.Code != http.StatusOK {
		t.Errorf("tools/upload: %d", w.Code)
	}
}
