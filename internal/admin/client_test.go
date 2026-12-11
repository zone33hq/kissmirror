package admin

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/zone33hq/kissmirror/internal/store"
)

// serve puts the rig's handler behind a real listener, so that the client is
// exercised over HTTP the way `kissmirror admin` uses it.
func (g *rig) serve() *Client {
	g.t.Helper()
	srv := httptest.NewServer(g.h)
	g.t.Cleanup(srv.Close)
	return New(srv.URL)
}

func TestClientRoundTrip(t *testing.T) {
	g := newRig(t, func(d *Deps) {
		d.Status = http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Write([]byte(`{"v":1,"version":"test"}`))
		})
		d.Cleanup = func(context.Context, string) (any, error) { return nil, nil }
	})
	seed(g)
	c := g.serve()

	raw, err := c.Status(ctx)
	if err != nil || !strings.Contains(string(raw), `"v":1`) {
		t.Fatalf("status %s, %v", raw, err)
	}

	res, err := c.Objects(ctx, ObjectsQuery{Repo: "tools", Glob: "dist/*"})
	if err != nil || res.Count != 3 {
		t.Fatalf("objects %+v, %v", res, err)
	}
	res, err = c.Search(ctx, "readme", 0, false)
	if err != nil || res.Count != 1 {
		t.Fatalf("search %+v, %v", res, err)
	}
	inv, err := c.Invalidate(ctx, InvalidateRequest{Repo: "tools", Glob: "dist/*"}, false)
	if err != nil || inv.Invalidated != 3 {
		t.Fatalf("invalidate %+v, %v", inv, err)
	}
	purge, err := c.Purge(ctx, PurgeRequest{Repo: "tools", All: true}, false)
	if err != nil || purge.Deleted != 4 {
		t.Fatalf("purge %+v, %v", purge, err)
	}
	if g.exists(store.ID{Repo: "tools", Upstream: "up", Key: "dist/a-1.0.tgz"}) {
		t.Error("the purge deleted nothing")
	}
}

func TestClientCleanup(t *testing.T) {
	g := newRig(t, func(d *Deps) {
		d.Cleanup = func(_ context.Context, reason string) (any, error) {
			return map[string]any{"objects": 2, "reason": reason}, nil
		}
	})
	raw, err := g.serve().Cleanup(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if got["reason"] != "admin" {
		t.Fatalf("%v", got)
	}
}

// A failure carries the instance's own message and its status: the command
// tells an operator to retry a 503, and to fix a 400.
func TestClientReportsTheInstancesMessage(t *testing.T) {
	g := newRig(t, func(d *Deps) { d.Index = notReadyIndex{d.Index} })
	c := g.serve()

	_, err := c.Objects(ctx, ObjectsQuery{Repo: "tools"})
	var e *Error
	if !errors.As(err, &e) {
		t.Fatalf("err %v", err)
	}
	if !e.NotReady() || !strings.Contains(e.Message, "walk=1") {
		t.Fatalf("%+v", e)
	}
	// And the walk goes through.
	res, err := c.Objects(ctx, ObjectsQuery{Repo: "tools", Walk: true})
	if err != nil || res.Source != "store" {
		t.Fatalf("%+v, %v", res, err)
	}
}

// Something other than KissMirror on the admin port (another service took
// 127.0.0.1:8081) gets a short error that says so, not its whole page.
func TestClientNamesAForeignListener(t *testing.T) {
	page := "<!DOCTYPE html>\n<html><head><title>Some other app</title></head><body>" + strings.Repeat("<p>lorem ipsum</p>", 500) + "</body></html>\n"
	for _, status := range []int{http.StatusOK, http.StatusNotFound, http.StatusServiceUnavailable} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.WriteHeader(status)
			_, _ = w.Write([]byte(page))
		}))
		_, err := New(srv.URL).Status(ctx)
		srv.Close()
		if err == nil {
			t.Fatalf("%d: no error", status)
		}
		msg := err.Error()
		if len(msg) > 400 || !strings.Contains(msg, "does not look like KissMirror") ||
			!strings.Contains(msg, strconv.Itoa(status)) || !strings.Contains(msg, "<!DOCTYPE html>") {
			t.Errorf("%d: %d bytes: %s", status, len(msg), msg)
		}
		var e *Error
		if errors.As(err, &e) && e.NotReady() {
			t.Errorf("%d: a foreign 503 is not an instance that is not ready", status)
		}
	}
}

func TestClientWithoutABase(t *testing.T) {
	c := &Client{}
	if _, err := c.Status(ctx); err == nil || !strings.Contains(err.Error(), "--admin") {
		t.Fatalf("err %v", err)
	}
}

// `admin_listen` is a listen address, not a URL, and --admin is usually
// pasted as one: both reach the same instance.
func TestURLFor(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"127.0.0.1:8081", "http://127.0.0.1:8081"},
		{":8081", "http://127.0.0.1:8081"},
		{"0.0.0.0:8081", "http://127.0.0.1:8081"},
		{"[::]:8081", "http://127.0.0.1:8081"},
		{"[::1]:8081", "http://[::1]:8081"},
		{"http://mirror.corp:8081", "http://mirror.corp:8081"},
		{"https://mirror.corp/", "https://mirror.corp"},
		{"mirror.corp:8081", "http://mirror.corp:8081"},
		{"", ""},
	} {
		if got := URLFor(tc.in); got != tc.want {
			t.Errorf("URLFor(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}
