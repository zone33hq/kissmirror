//go:build live

package live

import (
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

// TestProbeRetries checks the reachability checks' client offline: a 429 or
// a 503 is asked again, after Retry-After when the host gives one, and an
// answer that stays refused is returned as it is, for the check to fail on.
func TestProbeRetries(t *testing.T) {
	for _, tc := range []struct {
		name       string
		refusals   int32
		status     int
		retryAfter string
		want       int
		wantCalls  int32
	}{
		{"a 429 that clears", 2, http.StatusTooManyRequests, "0", 200, 3},
		{"a 503 that clears", 1, http.StatusServiceUnavailable, "", 200, 2},
		{"a 429 that stays", 99, http.StatusTooManyRequests, "0", 429, probeAttempts},
		{"a 404 is not retried", 99, http.StatusNotFound, "", 404, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if calls.Add(1) <= tc.refusals {
					if tc.retryAfter != "" {
						w.Header().Set("Retry-After", tc.retryAfter)
					}
					w.WriteHeader(tc.status)
				}
			}))
			defer srv.Close()
			c := probeClient()
			c.Transport.(*probeTransport).pause = func(int) time.Duration { return 0 }
			resp, err := c.Head(srv.URL)
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			if resp.StatusCode != tc.want || calls.Load() != tc.wantCalls {
				t.Errorf("%d after %d requests, want %d after %d", resp.StatusCode, calls.Load(), tc.want, tc.wantCalls)
			}
		})
	}
}

func TestProbeRetryAfter(t *testing.T) {
	h := http.Header{}
	if got := retryAfter(h, 5*time.Second); got != 5*time.Second {
		t.Errorf("no Retry-After: %s, want the fallback", got)
	}
	h.Set("Retry-After", "7")
	if got := retryAfter(h, 5*time.Second); got != 7*time.Second {
		t.Errorf("Retry-After: 7: %s", got)
	}
	h.Set("Retry-After", "3600")
	if got := retryAfter(h, 5*time.Second); got != probeMaxPause {
		t.Errorf("Retry-After: 3600: %s, want the cap %s", got, probeMaxPause)
	}
}
