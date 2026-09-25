package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
)

// The preflight of demo spec §7.2: everything that would make an act fail for
// a reason that is not KissMirror's is checked before Act 1, and a failure
// here exits 2, so that "the demo failed" (1) keeps meaning "a build through
// the mirror failed".

// Disk the run needs on the Docker data root, where both KissMirror's store and
// BuildKit's state live: the full run fills the store with some 400 MB and
// unpacks the wheels and the toolchain in BuildKit, which is emptied before
// each act; the figures leave room for both with a margin.
const (
	diskNeededFull  = 3_000_000_000
	diskNeededQuick = 1_000_000_000
)

// hubPullsNeeded is the Docker Hub pull budget Act 1 must find. Docker Hub
// counts a pull per image fetched: the GETs of one image's manifests (its
// index, then its platform's manifest) are one pull, and a HEAD is none. The
// workloads' one Docker Hub image is python:3.13-slim, which they share and
// BuildKit fetches once per act, so Act 1 costs one pull — the live runs of
// 2026-09-25 measured exactly that — and Acts 2 and 3 none: the manifests are
// in the store. Four leaves room for a retried job whose first attempt died
// before the manifests were stored, and for Docker Hub counting a little
// differently from what it documents, which it has done before.
const hubPullsNeeded = 4

// The probes the preflight sends through KissMirror so that it talks to an
// upstream of each kind before Act 1. Neither touches what a workload uses:
// pip's page is not in any requirements file (and the workloads turn pip's
// version check off), and hello-world is not a base image. The Docker Hub
// probe is a HEAD, which Docker Hub does not count as a pull and which still
// carries the ratelimit headers the budget check reads.
const (
	probePyPI = "/pypi/simple/pip/"
	probeHub  = "/v2/library/hello-world/manifests/latest"
)

// errPreflight marks the errors that exit 2.
var errPreflight = errors.New("preflight")

func preflightError(format string, a ...any) error {
	return fmt.Errorf("%w: %s", errPreflight, fmt.Sprintf(format, a...))
}

// preflight checks the stack and returns KissMirror's status and the
// workloads that will run, with the "coming next" formats.
func (r *runner) preflight(ctx context.Context) (Status, []Workload, []string, error) {
	if v, err := r.docker.ServerVersion(ctx); err != nil {
		return Status{}, nil, nil, preflightError("the Docker daemon does not answer on the mounted socket: %v", err)
	} else {
		r.ui.Note("Docker " + v)
	}
	if err := r.docker.Running(ctx, r.stack.KissMirror, r.stack.BuildKit); err != nil {
		return Status{}, nil, nil, preflightError("%v", err)
	}
	if err := r.mirror.WaitHealthy(ctx, r.healthWait); err != nil {
		// What KissMirror printed is the diagnosis: a configuration it
		// refused, a data volume it cannot write (SELinux, user namespaces).
		if logs, lerr := r.docker.Logs(ctx, r.stack.KissMirror, 20); lerr == nil && logs != "" {
			r.ui.Note("docker logs --tail 20 " + r.stack.KissMirror + ":\n  " + strings.ReplaceAll(logs, "\n", "\n  "))
		}
		return Status{}, nil, nil, preflightError("%v", err)
	}

	// Internet: one request through each of the two kinds of upstream, then
	// /_status must show their upstreams answering. A 404 from pypi.org would
	// still prove the path; a 502 or a timeout is the mirror having no way out.
	probed := time.Now()
	for _, p := range []struct{ method, path string }{
		{http.MethodGet, probePyPI},
		{http.MethodHead, probeHub},
	} {
		code, err := r.mirror.Probe(ctx, p.method, p.path)
		if err != nil {
			return Status{}, nil, nil, preflightError("%s %s: %v", p.method, p.path, err)
		}
		if code >= 500 {
			return Status{}, nil, nil, preflightError("KissMirror answered %d to %s %s: it cannot reach the internet "+
				"(docker logs %s says why)", code, p.method, p.path, r.stack.KissMirror)
		}
	}
	st, err := r.mirror.Status(ctx)
	if err != nil {
		return Status{}, nil, nil, preflightError("%v", err)
	}
	for _, repo := range []string{"pypi", "docker"} {
		if err := upstreamsUp(st, repo, probed); err != nil {
			return Status{}, nil, nil, preflightError("%v", err)
		}
	}

	snap, err := r.mirror.Metrics(ctx)
	if err != nil {
		return Status{}, nil, nil, preflightError("%v", err)
	}
	// Disk: KissMirror's own figure (R5), because its data volume is on the
	// Docker data root — inside the Docker Desktop VM on a Mac — and that, not
	// the machine's disk, is what fills.
	need := uint64(diskNeededFull)
	if r.opts.quick {
		need = diskNeededQuick
	}
	if free := uint64(snap.Sum("kissmirror_disk_free_bytes", nil)); free < need {
		return Status{}, nil, nil, preflightError("the Docker data root has %s free and this run needs %s "+
			"(docker system df shows what takes the room)", HumanBytes(int64(free)), HumanBytes(int64(need)))
	}
	// Docker Hub's budget, when Docker Hub reported one: anonymous pulls are
	// counted per address over a rolling window. KissMirror's status does not
	// carry the window, so the message says what Docker Hub's anonymous
	// window is rather than inventing a reset time.
	if left, ok := hubRemaining(snap); ok && left < hubPullsNeeded {
		return Status{}, nil, nil, preflightError("Docker Hub allows this address %d more pulls and Act 1 needs %d; "+
			"its anonymous budget refills over a rolling window of up to 6 hours, so try again later", left, hubPullsNeeded)
	}

	ws, err := LoadWorkloads(r.opts.workloads)
	if err != nil {
		return Status{}, nil, nil, preflightError("workloads: %v", err)
	}
	run, coming := Discover(st, ws)
	if len(run) == 0 {
		return Status{}, nil, nil, preflightError("no workload in %s matches a format KissMirror serves", r.opts.workloads)
	}
	return st, run, coming, nil
}

// upstreamsUp fails when a repo is missing from the status, or one of its
// upstreams has its breaker open or an error since the probes began. An older
// error is history: /_status keeps an upstream's last error until the next
// one, and a mirror kept from an earlier run (--keep) may show a blip of an
// hour ago that the probes, which just went through, contradict.
func upstreamsUp(st Status, repo string, since time.Time) error {
	for _, rp := range st.Repos {
		if rp.Name != repo {
			continue
		}
		var bad []string
		for _, u := range rp.Upstreams {
			switch {
			case u.BreakerOpen:
				bad = append(bad, u.Name+" (breaker open)")
			case u.LastError != "" && (u.LastErrorAt == nil || !u.LastErrorAt.Before(since)):
				bad = append(bad, u.Name+" ("+u.LastError+")")
			}
		}
		if len(bad) > 0 {
			return fmt.Errorf("KissMirror cannot reach the internet: repo %s: %s", repo, strings.Join(bad, ", "))
		}
		return nil
	}
	return fmt.Errorf("KissMirror has no repo %q: demo/kissmirror.yaml must keep the built-in repos", repo)
}

// hubRemaining is kissmirror_upstream_ratelimit_remaining for Docker Hub, and
// whether Docker Hub reported it at all (a logged-in or unlimited account may
// send no header).
func hubRemaining(s Snapshot) (int64, bool) {
	found := false
	v := s.Sum("kissmirror_upstream_ratelimit_remaining", func(l map[string]string) bool {
		if l["upstream"] == hubUpstream {
			found = true
			return true
		}
		return false
	})
	return int64(v), found
}

// hubUpstream is the name of Docker Hub's preset in
// internal/config/defaults.yaml, which is the `upstream` label of its series.
const hubUpstream = "docker.io"
