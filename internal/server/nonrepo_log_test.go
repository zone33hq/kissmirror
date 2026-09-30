package server

import (
	"log/slog"
	"net/http"
	"testing"

	"github.com/zone33hq/kissmirror/internal/guides"
)

// lines returns the attributes of every "request" record, newest last.
func (h *logRecorder) lines() []map[string]any {
	h.mu.Lock()
	defer h.mu.Unlock()
	var out []map[string]any
	for _, r := range h.records {
		if r.Message != "request" {
			continue
		}
		attrs := map[string]any{"__level": r.Level}
		r.Attrs(func(a slog.Attr) bool {
			attrs[a.Key] = a.Value.Any()
			return true
		})
		out = append(out, attrs)
	}
	return out
}

// lineFor returns the last line logged for a path.
func (h *logRecorder) lineFor(path string) (map[string]any, bool) {
	all := h.lines()
	for i := len(all) - 1; i >= 0; i-- {
		if all[i]["path"] == path {
			return all[i], true
		}
	}
	return nil, false
}

// A request that names no repo never reached the engine, so until Plan D it
// was not logged at all. One line per client request (spec §11.5).
func TestNonRepoRequestsAreLogged(t *testing.T) {
	g := newRig(t, func(o *rigOptions) { o.Status = textHandler(`{"v":1}`) })
	for _, path := range []string{"/", "/_metrics", "/_status", guides.Path, "/nope/a"} {
		g.get(path)
	}
	for _, tc := range []struct {
		path   string
		status int64
		level  slog.Level
	}{
		// /_metrics is a scrape, like /_health: a machine asking every fifteen
		// seconds for ever is not news (M7).
		{"/", 200, slog.LevelInfo},
		{"/_metrics", 200, slog.LevelDebug},
		{"/_status", 200, slog.LevelInfo},
		{guides.Path, 200, slog.LevelInfo},
		{"/nope/a", 404, slog.LevelInfo},
	} {
		attrs, ok := g.logs.lineFor(tc.path)
		if !ok {
			t.Errorf("%s was not logged", tc.path)
			continue
		}
		if attrs["status"] != tc.status {
			t.Errorf("%s: status %v, want %d", tc.path, attrs["status"], tc.status)
		}
		if attrs["__level"] != tc.level {
			t.Errorf("%s: level %v, want %v", tc.path, attrs["__level"], tc.level)
		}
		if attrs["method"] != http.MethodGet || attrs["client"] == nil || attrs["duration_ms"] == nil {
			t.Errorf("%s: %v", tc.path, attrs)
		}
		// Neither repo nor result: that is what "this named no repo" looks
		// like, and the engine's own lines carry both.
		if _, ok := attrs["repo"]; ok {
			t.Errorf("%s: the line carries a repo", tc.path)
		}
	}
}

// /_health is polled every few seconds by a load balancer and /_metrics every
// fifteen by Prometheus: at info the two would be the whole log.
func TestHealthAndMetricsAreLoggedAtDebug(t *testing.T) {
	g := newRig(t)
	for _, path := range []string{"/_health", "/_metrics"} {
		g.get(path)
		attrs, ok := g.logs.lineFor(path)
		if !ok {
			t.Fatalf("%s was not logged", path)
		}
		if attrs["__level"] != slog.LevelDebug {
			t.Fatalf("%s: level %v, want debug", path, attrs["__level"])
		}
	}
}

// A repo's request is the engine's line, with its repo and its cache result.
// It must not be logged twice.
func TestARepoRequestIsLoggedOnce(t *testing.T) {
	g := newRig(t)
	g.serveFile("/a.txt", "x")
	g.get("/tools/a.txt")
	eventually(t, "the request to be logged", func() bool { return g.requestLines() > 0 })
	if n := g.requestLines(); n != 1 {
		t.Fatalf("%d lines for one request", n)
	}
	attrs, _ := g.logs.lineFor("/tools/a.txt")
	if attrs["repo"] != "tools" || attrs["result"] == nil {
		t.Errorf("the engine's line is missing its repo or result: %v", attrs)
	}
}

// The bytes of the answer are in the line: a scrape that is suddenly empty,
// or a dashboard that renders nothing, is visible.
func TestTheNonRepoLineCountsTheBytes(t *testing.T) {
	g := newRig(t)
	_, body := g.get("/")
	attrs, ok := g.logs.lineFor("/")
	if !ok {
		t.Fatal("/ was not logged")
	}
	if attrs["bytes"] != int64(len(body)) {
		t.Fatalf("bytes %v, want %d", attrs["bytes"], len(body))
	}
}

// The non-repo line follows `log.requests` too: under errors only a status
// of 400 or more is written, under none nothing is.
func TestNonRepoLineFollowsLogRequests(t *testing.T) {
	g := newRig(t, func(o *rigOptions) { o.LogRequests = "errors" })
	g.get("/")
	g.get("/nope/")
	var lines []map[string]any
	eventually(t, "the 404 to be logged", func() bool {
		lines = g.logs.all("request")
		return len(lines) >= 1
	})
	if len(lines) != 1 || lines[0]["path"] != "/nope/" || lines[0]["status"] != int64(404) {
		t.Errorf("lines under errors: %v", lines)
	}

	g = newRig(t, func(o *rigOptions) { o.LogRequests = "none" })
	g.get("/")
	g.get("/nope/")
	if lines := g.logs.all("request"); len(lines) != 0 {
		t.Errorf("%d lines under none: %v", len(lines), lines)
	}
}
