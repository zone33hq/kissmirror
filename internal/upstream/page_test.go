package upstream

import (
	"compress/gzip"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zone33hq/kissmirror/internal/config"
)

// noSleep records the waits between attempts instead of sleeping.
func noSleep(c *Client) *[]time.Duration {
	var waits []time.Duration
	c.sleep = func(_ context.Context, d time.Duration) error {
		waits = append(waits, d)
		return nil
	}
	return &waits
}

func TestPageDecodesGzip(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
			t.Errorf("pages are asked with transparent gzip: %v", r.Header)
		}
		w.Header().Set("Content-Encoding", "gzip")
		w.Header().Set("ETag", `"v1"`)
		zw := gzip.NewWriter(w)
		io.WriteString(zw, `{"name":"requests"}`)
		zw.Close()
	}))
	defer srv.Close()
	c := newClient(t, newDeps(), srv.URL, nil, config.Egress{})
	page, err := c.Page(ctx, srv.URL+"/simple/requests/", http.Header{"Accept": {"application/vnd.pypi.simple.v1+json"}})
	if err != nil || page.Status != 200 || string(page.Body) != `{"name":"requests"}` || page.Header.Get("ETag") != `"v1"` {
		t.Fatalf("page %+v, %v", page, err)
	}
}

func TestPageRetries(t *testing.T) {
	var hits atomic.Int32
	answers := []int{503, 502, 200}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		status := answers[min(int(hits.Add(1))-1, len(answers)-1)]
		w.WriteHeader(status)
		if status == 200 {
			io.WriteString(w, "page")
		}
	}))
	defer srv.Close()
	c := newClient(t, newDeps(), srv.URL, nil, config.Egress{})
	waits := noSleep(c)
	page, err := c.Page(ctx, srv.URL+"/x", nil)
	if err != nil || page.Status != 200 || string(page.Body) != "page" {
		t.Fatalf("page %+v, %v", page, err)
	}
	if hits.Load() != 3 || !reflect.DeepEqual(*waits, []time.Duration{200 * time.Millisecond, time.Second}) {
		t.Fatalf("%d attempts, waits %v", hits.Load(), *waits)
	}
}

func TestPageGivesUpAfterThreeAttempts(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srv.Close()
	c := newClient(t, newDeps(), srv.URL, nil, config.Egress{})
	noSleep(c)
	page, err := c.Page(ctx, srv.URL+"/x", nil)
	if err != nil || page.Status != 503 || hits.Load() != 3 {
		t.Fatalf("page %+v, %v, %d attempts; an HTTP answer is not an error", page, err, hits.Load())
	}
}

func TestPageDoesNotRetryAnAnswer(t *testing.T) {
	for _, status := range []int{304, 404, 410, 403, 500} {
		var hits atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			w.WriteHeader(status)
		}))
		c := newClient(t, newDeps(), srv.URL, nil, config.Egress{})
		noSleep(c)
		page, err := c.Page(ctx, srv.URL+"/x", nil)
		if err != nil || page.Status != status || page.Body != nil || hits.Load() != 1 {
			t.Errorf("status %d: page %+v, %v, %d attempts", status, page, err, hits.Load())
		}
		srv.Close()
	}
}

func TestPageTransportErrorsAreRetriedThenReturned(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	url := srv.URL
	srv.Close()
	d := newDeps()
	c := newClient(t, d, url, nil, config.Egress{})
	waits := noSleep(c)
	if _, err := c.Page(ctx, url+"/x", nil); err == nil {
		t.Fatal("want an error")
	}
	if len(*waits) != 2 || d.m.Requests.Value("pypi", "up", "error") != 3 {
		t.Fatalf("waits %v, errors %d", *waits, d.m.Requests.Value("pypi", "up", "error"))
	}
}

func TestPageStopsWhenTheBreakerOpens(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	url := srv.URL
	srv.Close()
	c := newClient(t, newDeps(), url, nil, config.Egress{})
	noSleep(c)
	c.Page(ctx, url+"/x", nil) // three failures
	_, err := c.Page(ctx, url+"/x", nil)
	if err == nil {
		t.Fatal("want an error")
	}
	if _, err := c.Page(ctx, url+"/x", nil); !errors.Is(err, ErrBreakerOpen) {
		t.Fatalf("got %v, want ErrBreakerOpen without any retry", err)
	}
}

func TestPageTooLarge(t *testing.T) {
	old := maxPage
	maxPage = 16
	t.Cleanup(func() { maxPage = old })
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, strings.Repeat("x", 17))
	}))
	defer srv.Close()
	c := newClient(t, newDeps(), srv.URL, nil, config.Egress{})
	if _, err := c.Page(ctx, srv.URL+"/x", nil); !errors.Is(err, ErrPageTooLarge) {
		t.Fatalf("got %v", err)
	}
}

func TestPageCallerGivesUp(t *testing.T) {
	arrived := make(chan struct{}, breakerThreshold+1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		arrived <- struct{}{}
		<-r.Context().Done()
	}))
	defer srv.Close()
	d := newDeps()
	c := newClient(t, d, srv.URL, nil, config.Egress{})
	for i := 0; i < breakerThreshold+1; i++ {
		cctx, cancel := context.WithCancel(ctx)
		done := make(chan error, 1)
		go func() {
			_, err := c.Page(cctx, srv.URL+"/x", nil)
			done <- err
		}()
		<-arrived // the request is on its way before the caller gives up
		cancel()
		if err := <-done; err == nil {
			t.Fatal("want an error")
		}
	}
	if c.BreakerOpen() || d.tallies.Snapshot()["pypi"].UpstreamErrors != 0 || d.m.Requests.Value("pypi", "up", "error") != 0 {
		t.Error("a caller who gives up says nothing about the upstream and is not counted")
	}
}

// A body that is not read to the end must not cost the connection: the error
// pages of a repository manager are a few KiB, and a run of 404s would
// otherwise open one connection per request. Draining to EOF puts the
// connection back in the pool before the reader is handed EOF, so the ten
// answers share one connection.
func TestUnreadBodiesKeepTheConnection(t *testing.T) {
	var conns atomic.Int32
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, strings.Repeat("not here ", 600), http.StatusNotFound)
	}))
	srv.Config.ConnState = func(_ net.Conn, s http.ConnState) {
		if s == http.StateNew {
			conns.Add(1)
		}
	}
	srv.Start()
	defer srv.Close()
	c := newClient(t, newDeps(), srv.URL, nil, config.Egress{})
	for i := 0; i < 10; i++ {
		page, err := c.Page(ctx, srv.URL+"/x", nil)
		if err != nil || page.Status != http.StatusNotFound {
			t.Fatalf("%+v, %v", page, err)
		}
	}
	if conns.Load() > 1 {
		t.Errorf("ten answers that are not read used %d connections", conns.Load())
	}
}

// A page on a host the configuration does not name is refused, like a file.
func TestPageRefusesAnotherHost(t *testing.T) {
	var seen atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { seen.Add(1) }))
	defer other.Close()
	c := newClient(t, newDeps(), "https://nexus.corp.example", nil, config.Egress{})
	if _, err := c.Page(ctx, other.URL+"/simple/x/", nil); err == nil {
		t.Error("a page on another host must be refused")
	}
	if seen.Load() != 0 {
		t.Error("the request was sent anyway")
	}
}
