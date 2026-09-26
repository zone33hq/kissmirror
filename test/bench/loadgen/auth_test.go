package main

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

// With KISSMIRROR_TOKEN set, every request of every phase carries it as a
// Bearer token: the file GETs and HEADs, the image pulls and the scrape of
// /_metrics, which a closed instance guards too (auth spec §6.5, the
// benchmark of §12.1). Without it, none carries an Authorization header.
func TestTheTokenIsOnEveryRequest(t *testing.T) {
	var mu sync.Mutex
	seen := map[string]string{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen[r.Method+" "+r.URL.Path] = r.Header.Get("Authorization")
		mu.Unlock()
		w.Header().Set(cacheHeader, "hit")
		w.Header().Set("Content-Length", "4")
		io.WriteString(w, "abcd")
	}))
	defer srv.Close()

	for _, env := range []string{"km_bench_0123456789abcdefghijklmnopqrstuvwxyzABCDEFG", ""} {
		t.Setenv(tokenEnv, env)
		if err := dispatch([]string{"-h"}, io.Discard, io.Discard); err != nil {
			t.Fatal(err)
		}
		want := ""
		if env != "" {
			want = "Bearer " + env
		}
		clear(seen)
		ctx := context.Background()
		c := newClient(false, 1)
		f := seedie{Path: "small/000000.bin", Size: 4}
		if _, err := get(ctx, c, srv.URL+"/bench/", f, make([]byte, 64), time.Minute); err != nil {
			t.Fatal(err)
		}
		if _, err := head(ctx, c, srv.URL+"/bench/", f, time.Minute); err != nil {
			t.Fatal(err)
		}
		p := &puller{o: pullOptions{Timeout: time.Minute}, client: c}
		p.get(ctx, 0, classBlob, srv.URL+"/v2/warm/blobs/sha256:00", "", 4, false)
		if _, err := scrape(srv.URL+"/_metrics", false); err != nil {
			t.Fatal(err)
		}
		for _, req := range []string{"GET /bench/small/000000.bin", "HEAD /bench/small/000000.bin", "GET /v2/warm/blobs/sha256:00", "GET /_metrics"} {
			got, ok := seen[req]
			if !ok {
				t.Errorf("%s was never sent", req)
			} else if got != want {
				t.Errorf("%s with %s=%.12q: Authorization %.19q, want %.19q", req, tokenEnv, env, got, want)
			}
		}
	}
}
