package cache

import "time"

// Status is what the engine can tell an operator about itself: what is
// downloading and how every upstream is doing (spec §11.3). It is a snapshot,
// safe to render as it is.
type Status struct {
	LowDisk bool // what is not held is proxied, not cached
	Repos   []RepoStatus
}

// RepoStatus is one configured repo, in the order of the configuration.
type RepoStatus struct {
	Name              string
	Format            string
	DownloadsInFlight int
	Upstreams         []UpstreamStatus
}

// UpstreamStatus is one upstream of a repo.
type UpstreamStatus struct {
	Name        string
	BreakerOpen bool
	LastError   string    // the last failure, "" while the upstream has not failed
	LastErrorAt time.Time // when it happened
	// Docker Hub's pull budget as the upstream last announced it (OCI spec
	// §7.3): zero while it has sent none.
	RateLimit     int64
	RateRemaining int64
	RateLimitAt   time.Time
}

// Status reports the state of every configured repo and upstream.
func (e *Engine) Status() Status {
	st := Status{LowDisk: e.lowDisk.Load(), Repos: make([]RepoStatus, 0, len(e.cfg.Repos))}
	for _, repo := range e.cfg.Repos {
		rs := RepoStatus{
			Name: repo.Name, Format: repo.Format,
			DownloadsInFlight: int(e.m.inFlight.Value(repo.Name)),
			Upstreams:         make([]UpstreamStatus, 0, len(repo.Upstreams)),
		}
		for _, up := range repo.Upstreams {
			us := UpstreamStatus{Name: up.Name}
			if c := e.clients[clientKey{repo.Name, up.Name}]; c != nil {
				us.BreakerOpen = c.BreakerOpen()
				us.LastError, us.LastErrorAt = c.LastError()
				us.RateLimit, us.RateRemaining, us.RateLimitAt = c.RateLimit()
			}
			rs.Upstreams = append(rs.Upstreams, us)
		}
		st.Repos = append(st.Repos, rs)
	}
	return st
}
