package main

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"
)

// Every preflight failure exits 2, writes an incomplete summary that says why,
// and neither builds nor touches the network.
func TestPreflightFailures(t *testing.T) {
	for _, tc := range []struct {
		name  string
		env   map[string]string
		setup func(h *harness)
		want  string // in summary.json's failure
		ui    string // on the terminal, when not empty
	}{
		{"docker does not answer", map[string]string{"FAKE_FAIL": "version"}, nil, "Docker daemon does not answer", ""},
		{"buildkit is not running", map[string]string{"FAKE_NOT_RUNNING": "kissmirror-demo-buildkit"}, nil,
			"not running: kissmirror-demo-buildkit", ""},
		{"kissmirror is not healthy", nil, func(h *harness) { h.health = http.StatusServiceUnavailable }, "not healthy",
			"fake kissmirror: open /data/index: permission denied"},
		{"kissmirror has no way out", nil, func(h *harness) { h.probeCode = http.StatusBadGateway }, "cannot reach the internet", ""},
		{"an upstream's breaker is open", nil, func(h *harness) {
			h.status.Repos[4].Upstreams[0].BreakerOpen = true
		}, "repo pypi: pypi.org (breaker open)", ""},
		{"an upstream failed after the probe", nil, func(h *harness) {
			at := time.Now().Add(time.Hour)
			h.status.Repos[0].Upstreams[0].LastError = "dial tcp: i/o timeout"
			h.status.Repos[0].Upstreams[0].LastErrorAt = &at
		}, "repo docker: docker.io (dial tcp: i/o timeout)", ""},
		{"the built-in repos are gone", nil, func(h *harness) { h.status.Repos = h.status.Repos[:1] }, `no repo "pypi"`, ""},
		{"the disk is short", nil, func(h *harness) { h.diskFree = 500_000_000 }, "the Docker data root has 500 MB free", ""},
		{"docker hub's budget is spent", nil, func(h *harness) { h.hubLeft = 1 }, "Docker Hub allows this address 1 more pulls", ""},
		{"no workload matches", nil, func(h *harness) {
			for i := range h.status.Repos {
				h.status.Repos[i].Format = "npm"
			}
		}, "no workload", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			for k, v := range tc.env {
				t.Setenv(k, v)
			}
			if tc.setup != nil {
				h.set(tc.setup)
			}
			if code := h.runner(false).execute(context.Background()); code != 2 {
				t.Errorf("exit %d, want 2; output:\n%s", code, h.ui.String())
			}
			s := h.summary()
			if s.Complete || !strings.Contains(s.Failure, tc.want) {
				t.Errorf("complete %v, failure %q, want it to contain %q", s.Complete, s.Failure, tc.want)
			}
			if tc.ui != "" && !strings.Contains(h.ui.String(), tc.ui) {
				t.Errorf("the output lacks %q:\n%s", tc.ui, h.ui.String())
			}
			if strings.HasPrefix(s.Failure, "preflight") {
				t.Errorf("the failure keeps its internal prefix: %q", s.Failure)
			}
			if c := h.calls("docker network", "buildctl --addr tcp://fake:1234 build", "docker stop"); len(c) != 0 {
				t.Errorf("the preflight failed and yet: %v", c)
			}
		})
	}
}

// The quick run needs less disk than the full one, and no ratelimit series at
// all (an account Docker Hub does not limit) is not a failure.
func TestPreflightQuickDiskAndNoRateLimit(t *testing.T) {
	h := newHarness(t)
	h.set(func(h *harness) { h.diskFree, h.hubLeft = 2_000_000_000, -1 })
	if code := h.runner(true).execute(context.Background()); code != 0 {
		t.Errorf("exit %d, want 0; output:\n%s", code, h.ui.String())
	}
}

// M3: an upstream's last error is sticky in /_status. One from before the
// preflight's probes (a blip an hour ago, on a mirror kept with --keep) says
// nothing about the internet now; the probes just went through.
func TestPreflightOldUpstreamErrorIsNotFatal(t *testing.T) {
	h := newHarness(t)
	h.set(func(h *harness) {
		at := time.Now().Add(-time.Hour)
		h.status.Repos[4].Upstreams[0].LastError = "dial tcp: i/o timeout"
		h.status.Repos[4].Upstreams[0].LastErrorAt = &at
	})
	if code := h.runner(true).execute(context.Background()); code != 0 {
		t.Errorf("exit %d, want 0; output:\n%s", code, h.ui.String())
	}
}

// A workload whose format KissMirror does not serve is not run and goes to
// the "coming next" line, as does a served format without a workload.
func TestPreflightDiscovery(t *testing.T) {
	h := newHarness(t)
	h.set(func(h *harness) {
		h.status.Repos[2].Format = "maven" // golang: raw is no longer served
		h.status.Repos = append(h.status.Repos, StatusRepo{Name: "npmjs", Format: "npm", Configured: true})
	})
	if code := h.runner(true).execute(context.Background()); code != 0 {
		t.Fatalf("exit %d; output:\n%s", code, h.ui.String())
	}
	s := h.summary()
	for _, a := range s.Acts {
		if len(a.Rows) != 2 {
			t.Errorf("act %s ran %d rows, want oci and pypi", a.Name, len(a.Rows))
		}
	}
	if got := strings.Join(s.Coming, " "); !strings.Contains(got, "raw") || !strings.Contains(got, "npm") {
		t.Errorf("coming = %v", s.Coming)
	}
}
