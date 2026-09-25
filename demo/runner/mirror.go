package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// Mirror is the runner's HTTP client of KissMirror's main listener: the three
// read-only endpoints every instance serves (/_health, /_metrics, /_status),
// and the probe requests of the preflight. The runner reaches it by its name
// on the builders network, as BuildKit does; nothing here needs the admin
// listener, which stays on the container's loopback.
type Mirror struct {
	Base string // "http://kissmirror:8080", no trailing slash
	HTTP *http.Client
}

// NewMirror returns a client with a timeout per request. The figures are read
// every 500 ms while builds run; a slow answer must not stack up requests, and
// ten seconds is far above what a loaded instance takes to render /_metrics.
func NewMirror(base string) *Mirror {
	return &Mirror{
		Base: strings.TrimSuffix(base, "/"),
		HTTP: &http.Client{Timeout: 10 * time.Second},
	}
}

// Ref is the mirror as the workloads' build arguments name it:
// {{.Mirror}} and {{.MirrorHost}}.
func (m *Mirror) Ref() MirrorRef {
	return MirrorRef{URL: m.Base, Host: strings.TrimPrefix(strings.TrimPrefix(m.Base, "http://"), "https://")}
}

// Health answers nil when /_health says 200.
func (m *Mirror) Health(ctx context.Context) error {
	code, _, err := m.do(ctx, http.MethodGet, "/_health")
	if err != nil {
		return err
	}
	if code != http.StatusOK {
		return fmt.Errorf("%s/_health answered %d", m.Base, code)
	}
	return nil
}

// WaitHealthy polls /_health until it answers 200 or the deadline passes:
// run.sh starts the container just before the runner, and a store that opens
// its index takes a moment.
func (m *Mirror) WaitHealthy(ctx context.Context, within time.Duration) error {
	ctx, cancel := context.WithTimeout(ctx, within)
	defer cancel()
	var err error
	for {
		if err = m.Health(ctx); err == nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("KissMirror is not healthy after %s: %w", within, err)
		case <-time.After(250 * time.Millisecond):
		}
	}
}

// Metrics fetches and parses /_metrics.
func (m *Mirror) Metrics(ctx context.Context) (Snapshot, error) {
	code, body, err := m.do(ctx, http.MethodGet, "/_metrics")
	if err != nil {
		return nil, err
	}
	if code != http.StatusOK {
		return nil, fmt.Errorf("%s/_metrics answered %d", m.Base, code)
	}
	return ParseMetrics(body), nil
}

// Status fetches /_status, the dashboard's document. Only the fields the
// runner reads are decoded; the others are ignored, so a new field in the
// product does not break the demo.
func (m *Mirror) Status(ctx context.Context) (Status, error) {
	code, body, err := m.do(ctx, http.MethodGet, "/_status")
	if err != nil {
		return Status{}, err
	}
	if code != http.StatusOK {
		return Status{}, fmt.Errorf("%s/_status answered %d (is the dashboard off in demo/kissmirror.yaml?)", m.Base, code)
	}
	var st Status
	if err := json.Unmarshal([]byte(body), &st); err != nil {
		return Status{}, fmt.Errorf("%s/_status: %w", m.Base, err)
	}
	return st, nil
}

// FiguresAt is /_status's figures_at: when KissMirror's aggregates pass last
// ran. Gauges such as kissmirror_blob_dedup_saved_bytes are refreshed by that
// pass (every 30 seconds, internal/workers), not by the request that changed
// them. Zero before the first pass.
func (m *Mirror) FiguresAt(ctx context.Context) (time.Time, error) {
	code, body, err := m.do(ctx, http.MethodGet, "/_status")
	if err != nil {
		return time.Time{}, err
	}
	if code != http.StatusOK {
		return time.Time{}, fmt.Errorf("%s/_status answered %d", m.Base, code)
	}
	var doc struct {
		FiguresAt *time.Time `json:"figures_at"`
	}
	if err := json.Unmarshal([]byte(body), &doc); err != nil {
		return time.Time{}, fmt.Errorf("%s/_status: %w", m.Base, err)
	}
	if doc.FiguresAt == nil {
		return time.Time{}, nil
	}
	return *doc.FiguresAt, nil
}

// WaitFigures waits until the aggregates pass has run after since, so that
// the gauges it refreshes describe what happened up to since. It gives up
// after within and says so; the caller records the gauge as it stands.
func (m *Mirror) WaitFigures(ctx context.Context, since time.Time, within time.Duration) error {
	ctx, cancel := context.WithTimeout(ctx, within)
	defer cancel()
	for {
		at, err := m.FiguresAt(ctx)
		if err == nil && at.After(since) {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("KissMirror's figures were not refreshed within %s", within)
		case <-time.After(time.Second):
		}
	}
}

// Probe sends one request through a repo and returns the status code: the
// preflight's way of making KissMirror talk to an upstream before any act.
func (m *Mirror) Probe(ctx context.Context, method, path string) (int, error) {
	code, _, err := m.do(ctx, method, path)
	return code, err
}

func (m *Mirror) do(ctx context.Context, method, path string) (int, string, error) {
	req, err := http.NewRequestWithContext(ctx, method, m.Base+path, nil)
	if err != nil {
		return 0, "", err
	}
	resp, err := m.HTTP.Do(req)
	if err != nil {
		return 0, "", err
	}
	defer resp.Body.Close()
	// /_metrics of an instance with every built-in repo is some tens of
	// kilobytes; 16 MiB bounds a misbehaving answer without ever truncating
	// a real one.
	b, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return 0, "", err
	}
	return resp.StatusCode, string(b), nil
}
