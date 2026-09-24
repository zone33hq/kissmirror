package main

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// A real /_metrics excerpt, with the two families the report follows, a
// histogram (whose series must not be picked up by the delta) and a comment.
const beforeText = `# HELP kissmirror_client_requests_total Client requests, by result.
# TYPE kissmirror_client_requests_total counter
kissmirror_client_requests_total{repo="bench",format="raw",result="hit"} 10
kissmirror_client_requests_total{repo="bench",format="raw",result="miss"} 4
kissmirror_client_requests_total{repo="pypi",format="pypi",result="hit"} 1
# HELP kissmirror_client_response_bytes_total Body bytes sent to clients, by source.
# TYPE kissmirror_client_response_bytes_total counter
kissmirror_client_response_bytes_total{repo="bench",source="cache"} 4096
kissmirror_client_response_bytes_total{repo="bench",source="upstream"} 0
# TYPE kissmirror_client_request_duration_seconds histogram
kissmirror_client_request_duration_seconds_bucket{repo="bench",result="hit",le="0.01"} 9
kissmirror_store_bytes{repo="bench"} 123
`

const afterText = `kissmirror_client_requests_total{repo="bench",format="raw",result="hit"} 1010
kissmirror_client_requests_total{repo="bench",format="raw",result="miss"} 4
kissmirror_client_requests_total{repo="pypi",format="pypi",result="hit"} 1
kissmirror_client_response_bytes_total{repo="bench",source="cache"} 8196096
kissmirror_client_response_bytes_total{repo="bench",source="upstream"} 0
kissmirror_client_request_duration_seconds_bucket{repo="bench",result="hit",le="0.01"} 999
kissmirror_store_bytes{repo="bench"} 123
`

func TestParsePrometheus(t *testing.T) {
	s := parsePrometheus(beforeText)
	if got := s[`kissmirror_client_requests_total{repo="bench",format="raw",result="hit"}`]; got != 10 {
		t.Errorf("hit counter = %v, want 10", got)
	}
	if got := s[`kissmirror_store_bytes{repo="bench"}`]; got != 123 {
		t.Errorf("gauge = %v, want 123", got)
	}
	if _, ok := s["# HELP"]; ok {
		t.Error("a comment became a series")
	}
	// A line with a timestamp, which the format allows.
	s2 := parsePrometheus("some_total{a=\"b\"} 7 1700000000000\n")
	if got := s2[`some_total{a="b"}`]; got != 7 {
		t.Errorf("timestamped sample = %v, want 7", got)
	}
}

func TestDelta(t *testing.T) {
	d := delta(parsePrometheus(beforeText), parsePrometheus(afterText), followed)
	if len(d) != 2 {
		t.Fatalf("delta has %d series, want the two that moved: %v", len(d), d)
	}
	// Sorted by series, so the requests counter comes first.
	if d[0].Series != `kissmirror_client_requests_total{repo="bench",format="raw",result="hit"}` || d[0].Value != 1000 {
		t.Errorf("first delta = %+v", d[0])
	}
	if got := total(d, "kissmirror_client_requests_total"); got != 1000 {
		t.Errorf("requests delta = %v, want 1000", got)
	}
	if got := total(d, "kissmirror_client_response_bytes_total"); got != 8192000 {
		t.Errorf("bytes delta = %v, want 8192000", got)
	}
	if got := total(d, "kissmirror_client_request_duration_seconds_bucket"); got != 0 {
		t.Errorf("a family that is not followed leaked into the delta: %v", got)
	}
}

// A counter that only exists in the second snapshot counts from zero: that is
// what a series created during the run means.
func TestDeltaNewSeries(t *testing.T) {
	d := delta(snapshot{}, parsePrometheus(afterText), followed)
	if got := total(d, "kissmirror_client_requests_total"); got != 1015 {
		t.Errorf("requests delta from an empty snapshot = %v, want 1015", got)
	}
}

func TestMetricsURL(t *testing.T) {
	for in, want := range map[string]string{
		"http://host:8080/bench/":  "http://host:8080/_metrics",
		"http://host:8080/bench":   "http://host:8080/_metrics",
		"https://host:8443/bench/": "https://host:8443/_metrics",
		"http://host:8080/":        "http://host:8080/_metrics",
	} {
		if got := metricsURL(in); got != want {
			t.Errorf("metricsURL(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestScrape(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(beforeText))
	}))
	defer srv.Close()
	s, err := scrape(srv.URL+"/_metrics", false)
	if err != nil {
		t.Fatal(err)
	}
	if len(s) == 0 {
		t.Fatal("the scrape returned nothing")
	}
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "no", http.StatusServiceUnavailable)
	}))
	defer bad.Close()
	if _, err := scrape(bad.URL+"/_metrics", false); err == nil {
		t.Error("a 503 scrape was accepted")
	}
}
