package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestMirrorRef(t *testing.T) {
	m := NewMirror("http://kissmirror:8080/")
	if got := m.Ref(); got.URL != "http://kissmirror:8080" || got.Host != "kissmirror:8080" {
		t.Errorf("Ref = %+v", got)
	}
}

// /_status carries far more than the runner reads; the rest is ignored, so a
// new field in the product does not break the demo.
func TestMirrorStatusIgnoresUnknownFields(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"v":1,"version":"v1.2.3","index_ready":true,"store":{"bytes":5,"disk_free_bytes":42,"blob_saved_bytes":7},
			"repos":[{"name":"pypi","format":"pypi","configured":true,"day":{"hits":3},
			"upstreams":[{"name":"pypi.org","breaker_open":false,"ratelimit_remaining":9}]}],"events":[]}`))
	}))
	defer srv.Close()
	st, err := NewMirror(srv.URL).Status(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if st.Version != "v1.2.3" || st.Store.DiskFreeBytes != 42 || len(st.Repos) != 1 ||
		st.Repos[0].Upstreams[0].RateLimitRemaining == nil || *st.Repos[0].Upstreams[0].RateLimitRemaining != 9 {
		t.Errorf("status = %+v", st)
	}
}

func TestMirrorErrorsNameTheEndpoint(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "no", http.StatusServiceUnavailable)
	}))
	defer srv.Close()
	m := NewMirror(srv.URL)
	ctx := context.Background()
	if _, err := m.Metrics(ctx); err == nil || !strings.Contains(err.Error(), "/_metrics answered 503") {
		t.Errorf("Metrics: %v", err)
	}
	if _, err := m.Status(ctx); err == nil || !strings.Contains(err.Error(), "/_status answered 503") {
		t.Errorf("Status: %v", err)
	}
	start := time.Now()
	if err := m.WaitHealthy(ctx, 600*time.Millisecond); err == nil || !strings.Contains(err.Error(), "not healthy") {
		t.Errorf("WaitHealthy: %v", err)
	}
	if time.Since(start) > 5*time.Second {
		t.Error("WaitHealthy did not stop at its deadline")
	}
}

// WaitHealthy keeps asking until the instance is up.
func TestMirrorWaitHealthy(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if calls < 3 {
			w.WriteHeader(http.StatusServiceUnavailable)
		}
	}))
	defer srv.Close()
	if err := NewMirror(srv.URL).WaitHealthy(context.Background(), 5*time.Second); err != nil {
		t.Fatal(err)
	}
	if calls != 3 {
		t.Errorf("calls = %d", calls)
	}
}

// WaitFigures returns once the aggregates pass is later than the given time,
// and gives up at its deadline.
func TestMirrorWaitFigures(t *testing.T) {
	at := time.Date(2026, 9, 25, 10, 0, 0, 0, time.UTC)
	var mu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		fmt.Fprintf(w, `{"figures_at":%q}`, at.Format(time.RFC3339Nano))
		at = at.Add(time.Second)
	}))
	defer srv.Close()
	m := NewMirror(srv.URL)
	if err := m.WaitFigures(context.Background(), time.Date(2026, 9, 25, 10, 0, 1, 500, time.UTC), 10*time.Second); err != nil {
		t.Fatal(err)
	}
	if err := m.WaitFigures(context.Background(), time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC), 1500*time.Millisecond); err == nil {
		t.Error("WaitFigures did not give up")
	}
}
