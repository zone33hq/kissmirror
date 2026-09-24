package server

import (
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/jonhicks/kissmirror/internal/guides"
)

func textHandler(body string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		io.WriteString(w, body)
	})
}

// The dashboard replaces the one-line page at / (spec §11.3).
func TestDashboardIsServedAtTheRoot(t *testing.T) {
	g := newRig(t, func(o *rigOptions) { o.Dashboard = textHandler("the dashboard") })
	resp, body := g.get("/")
	if resp.StatusCode != http.StatusOK || body != "the dashboard" {
		t.Fatalf("status %d, body %q", resp.StatusCode, body)
	}
}

// `dashboard: false` keeps the one-line page: an instance must still say what
// it is and where its guides are.
func TestWithoutADashboardTheOneLinePageStays(t *testing.T) {
	g := newRig(t)
	resp, body := g.get("/")
	if resp.StatusCode != http.StatusOK || !strings.HasPrefix(body, "KissMirror ") || !strings.Contains(body, guides.Path) {
		t.Fatalf("status %d, body %q", resp.StatusCode, body)
	}
}

func TestStatusIsServed(t *testing.T) {
	g := newRig(t, func(o *rigOptions) { o.Status = textHandler(`{"v":1}`) })
	resp, body := g.get("/_status")
	if resp.StatusCode != http.StatusOK || body != `{"v":1}` {
		t.Fatalf("status %d, body %q", resp.StatusCode, body)
	}
}

// Without one it is a reserved path like any other: 404, never a route to
// something else.
func TestStatusWithoutAHandlerIs404(t *testing.T) {
	g := newRig(t)
	if resp, _ := g.get("/_status"); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("status %d", resp.StatusCode)
	}
}
