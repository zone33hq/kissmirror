package cache

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/zone33hq/kissmirror/internal/config"
	"github.com/zone33hq/kissmirror/internal/store"
	"github.com/zone33hq/kissmirror/internal/upstream"
)

// serveOnce runs ServeFile for files/<name> of the upstream "up" and
// returns what the client got and the Outcome the engine returned.
func serveOnce(g *rig, name, hash string) (*httptest.ResponseRecorder, Outcome) {
	up := g.upstream("up")
	rec := httptest.NewRecorder()
	out := g.eng.ServeFile(rec, httptest.NewRequest(http.MethodGet, "/file/up/"+name, nil), FileRequest{
		Repo: g.repo, Upstream: up, Key: "files/pkg/" + name, Kind: store.KindFile, Package: "pkg",
		Resolve: func(context.Context) (string, string, error) { return up.URL + "files/" + name, hash, nil },
	})
	return rec, out
}

// A fill the upstream refuses fails with a 502 as before, and the Outcome
// carries why: the upstream's status and headers, which a format reads to
// tell a refusal from an outage (the hf format's gated repos; the review
// of Plan U, U-I2). An upstream that cannot be reached has no status.
func TestAFailedFillCarriesTheUpstreamStatus(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	g.ups["up"].handle("/files/gated.bin", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Error-Code", "GatedRepo")
		http.Error(w, "restricted", http.StatusUnauthorized)
	})
	rec, out := serveOnce(g, "gated.bin", "sha256:"+sum("x"))
	var se *UpstreamStatusError
	if rec.Code != http.StatusBadGateway || out.Status != http.StatusBadGateway || out.Result != Failed ||
		!strings.Contains(rec.Body.String(), "the upstream failed") {
		t.Fatalf("the answer changed: %d %q %+v", rec.Code, rec.Body.String(), out)
	}
	if !errors.As(out.Err, &se) || se.Status != http.StatusUnauthorized || se.Header.Get("X-Error-Code") != "GatedRepo" || se.Upstream != "up" {
		t.Fatalf("the cause: %v", out.Err)
	}

	// A fill that answers is an Outcome with no error.
	g.ups["up"].serve("/files/ok.bin", "ok")
	if rec, out = serveOnce(g, "ok.bin", "sha256:"+sum("ok")); rec.Code != 200 || out.Err != nil {
		t.Errorf("a fill: %d %v", rec.Code, out.Err)
	}
	// A 500 is a status too, which the format reads as an outage.
	g.ups["up"].setDown(true)
	if rec, out = serveOnce(g, "down.bin", "sha256:"+sum("x")); rec.Code != http.StatusBadGateway || !errors.As(out.Err, &se) || se.Status != http.StatusInternalServerError {
		t.Errorf("a 500: %d %v", rec.Code, out.Err)
	}
	// An upstream that cannot be reached answers no status at all.
	g.ups["up"].Close()
	if rec, out = serveOnce(g, "cut.bin", "sha256:"+sum("x")); rec.Code != http.StatusBadGateway || out.Err == nil || errors.As(out.Err, &se) {
		t.Errorf("an outage: %d %v", rec.Code, out.Err)
	}
}

// A page lookup that fails with nothing held still gives ErrUpstream, and
// wraps what failed: the upstream's status, the format's Transform refusal,
// or a page over 64 MiB, so that a format can say which (the review of
// Plan U, U-I3).
func TestAFailedPageCarriesItsCause(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	up := g.ups["up"]
	up.handle("/simple/refused/", func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "no", http.StatusForbidden)
	})
	var se *UpstreamStatusError
	_, err := g.eng.Page(ctx, pageRequest(g, "refused"), nil)
	if !errors.Is(err, ErrUpstream) || !errors.As(err, &se) || se.Status != http.StatusForbidden {
		t.Errorf("a 403: %v", err)
	}

	up.serve("/simple/odd/", "not json")
	errShape := errors.New("not the shape the format reads")
	q := pageRequest(g, "odd")
	q.Transform = func(*upstream.PageResponse) (*upstream.PageResponse, error) { return nil, errShape }
	if _, err := g.eng.Page(ctx, q, nil); !errors.Is(err, ErrUpstream) || !errors.Is(err, errShape) {
		t.Errorf("a Transform refusal: %v", err)
	}

	big := pageRequest(g, "big")
	big.fetch = func(context.Context, *config.Upstream, *store.Meta) (*upstream.PageResponse, error) {
		return nil, upstream.ErrPageTooLarge
	}
	if _, err := g.eng.PageFrom(ctx, big, g.upstream("up"), nil, false); !errors.Is(err, ErrUpstream) || !errors.Is(err, upstream.ErrPageTooLarge) {
		t.Errorf("a page over the bound: %v", err)
	}

	// A held copy still wins over any cause (spec §6.3 step 5).
	up.serve("/simple/held/", "one")
	if _, err := g.eng.Page(ctx, pageRequest(g, "held"), nil); err != nil {
		t.Fatal(err)
	}
	up.handle("/simple/held/", func(w http.ResponseWriter, r *http.Request) { http.Error(w, "no", http.StatusForbidden) })
	g.advance(2 * time.Hour)
	if p, err := g.eng.Page(ctx, pageRequest(g, "held"), nil); err != nil || p.Result != Stale {
		t.Errorf("a held copy: %+v %v", p, err)
	}
}
