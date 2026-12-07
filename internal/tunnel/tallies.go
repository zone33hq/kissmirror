package tunnel

import (
	"sync"
	"time"
)

// Figures are what a tunnel repo's card and its /_status entry show (spec
// §9.4): tunnels open now, and over the last 24 hours the tunnels opened,
// the refusals and the bytes each way. They are tunnel figures only: the
// stub format's 404s are request tallies of the engine, which a tunnel
// repo never shows (§19.2).
type Figures struct {
	Open, Opened, Refused int
	In, Out               int64
}

// refused is what the card calls a refusal (§19.2): the audited results of
// §6.2, §7.3 and §8.2 that name the repo, limit and auth_limited included.
// client_gone and shutdown are tunnels nobody refused, and a record with no
// repo (denied_host) belongs to no card.
var refused = map[string]bool{
	"auth_required": true, "auth_failed": true, "denied_actor": true, "denied_client": true,
	"denied_address": true, "dns_error": true, "dial_error": true, "limit": true, "auth_limited": true,
}

// bucket is one hour of one repo. hour is the hour it holds, so a bucket
// reused a day later is told from a stale one and cleared.
type bucket struct {
	hour            int64
	opened, refused int
	in, out         int64
}

// Tallies counts the last 24 hours per repo, in memory: the figures are a
// glance at today, not a record (the request log and /_metrics are).
type Tallies struct {
	now   func() time.Time
	mu    sync.Mutex
	repos map[string]*[24]bucket
}

// NewTallies returns empty tallies reading the clock now.
func NewTallies(now func() time.Time) *Tallies {
	return &Tallies{now: now, repos: map[string]*[24]bucket{}}
}

func (t *Tallies) hour() int64 { return t.now().Unix() / 3600 }

// Opened is Options.Opened: a tunnel admitted and opened counts in the
// hour it opens (§19.2), so that a tunnel still open is on the card.
func (t *Tallies) Opened(repo string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.current(repo).opened++
}

// Observe is Options.Observe: an ended tunnel adds its bytes, in the hour
// it ends, and a refusal counts in the hour it is answered (§19.2).
func (t *Tallies) Observe(r Record) {
	if r.Repo == "" || (r.Result != "tunnel" && !refused[r.Result]) {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	b := t.current(r.Repo)
	if r.Result == "tunnel" {
		b.in += r.In
		b.out += r.Out
	} else {
		b.refused++
	}
}

// current is repo's bucket for this hour, cleared when it held an older
// hour. t.mu is held.
func (t *Tallies) current(repo string) *bucket {
	h := t.hour()
	bs := t.repos[repo]
	if bs == nil {
		bs = new([24]bucket)
		t.repos[repo] = bs
	}
	b := &bs[h%24]
	if b.hour != h {
		*b = bucket{hour: h}
	}
	return b
}

// Figures sums repo's last 24 hours, this hour included. Open is left for
// the caller, which holds the bounds.
func (t *Tallies) Figures(repo string) Figures {
	h := t.hour()
	t.mu.Lock()
	defer t.mu.Unlock()
	var f Figures
	if bs := t.repos[repo]; bs != nil {
		for _, b := range bs {
			if b.hour > h-24 && b.hour <= h {
				f.Opened += b.opened
				f.Refused += b.refused
				f.In += b.in
				f.Out += b.out
			}
		}
	}
	return f
}
