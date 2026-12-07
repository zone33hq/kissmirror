package tunnel

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/zone33hq/kissmirror/internal/config"
	"github.com/zone33hq/kissmirror/internal/format"
)

// A tunnel repo has no path on the main listener (ruling V3): whatever is
// asked under /<repo>/ is a 404 that tells the client where tunnels are
// opened, rather than a bare not-found that would send it looking for a
// missing file.
func TestHandler404(t *testing.T) {
	f := New(format.Deps{})
	if f.Name() != config.FormatTunnel {
		t.Errorf("Name %q", f.Name())
	}
	if f.PackageName("x") != "" || len(f.Guides()) != 6 {
		t.Errorf("PackageName %q, Guides %v", f.PackageName("x"), f.Guides())
	}
	h := f.Handler(&config.Repo{Name: "payments", Format: config.FormatTunnel})
	for _, method := range []string{http.MethodGet, http.MethodHead, http.MethodPut, http.MethodConnect} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(method, "/x", nil))
		if rec.Code != http.StatusNotFound {
			t.Errorf("%s: %d", method, rec.Code)
		}
		if method == http.MethodHead {
			continue
		}
		want := "payments is a tunnel repo: it has no path here; point the client's HTTPS proxy at the tunnel listener"
		if got := strings.TrimSpace(rec.Body.String()); got != want {
			t.Errorf("%s: body %q", method, got)
		}
	}
}
