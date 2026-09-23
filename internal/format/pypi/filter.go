package pypi

import (
	"net/url"
	"strings"
	"sync"

	"github.com/jonhicks/kissmirror/internal/cache"
	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/metrics"
	"github.com/jonhicks/kissmirror/internal/store"
)

// Reporter is where Filter says what it dropped: *metrics.Events, or the
// deduplicating wrapper the format puts in front of one.
type Reporter interface {
	Add(metrics.Event)
}

// Filter removes from a page the files KissMirror will not serve (spec §8.3):
//
//   - a file whose host is neither the upstream's own nor one of its
//     file_hosts. This is what makes KissMirror unusable as an open proxy: it
//     only ever fetches URLs an upstream listed, on a host the configuration
//     allows. One event is raised per foreign host, not per file.
//   - a file whose name cannot be a key segment, which could therefore not be
//     stored, and whose name in a link would be a path of its own.
//   - a file the repo's deny list matches.
//
// The page is filtered in place.
func Filter(p *Page, up *config.Upstream, repo *config.Repo, events Reporter) {
	base, err := url.Parse(up.URL)
	if err != nil {
		// An upstream URL that does not parse cannot allow any host: the
		// configuration validated it, so this is a bug, and dropping every
		// file is the safe way to be wrong.
		base = &url.URL{}
	}
	kept := p.Files[:0]
	var foreign []string
	for _, f := range p.Files {
		u, err := url.Parse(f.URL)
		switch {
		case err != nil || (u.Scheme != "http" && u.Scheme != "https"):
			continue
		case u.User != nil:
			// https://user:pw@host/… passes the host check, and Go's client
			// turns userinfo into a Basic header on a request that carries
			// none: an upstream page could hand KissMirror a credential to
			// send, or borrow one. The configuration refuses credentials in
			// `url` (config.normaliseURL) and a link is no different.
			continue
		case !allowedHost(u, base, up.FileHosts):
			if host := u.Hostname(); !contains(foreign, host) {
				foreign = append(foreign, host)
			}
			continue
		case store.ValidateKey(f.Filename) != nil || strings.Contains(f.Filename, "/"):
			continue
		case cache.Denied(repo, f.Filename):
			continue
		}
		kept = append(kept, f)
	}
	// The tail of the original slice still points at the dropped files; it is
	// cleared so that they are not kept alive by a page that outlives them.
	for i := len(kept); i < len(p.Files); i++ {
		p.Files[i] = File{}
	}
	p.Files = kept
	if events == nil {
		return
	}
	for _, host := range foreign {
		events.Add(metrics.Event{
			Level: "warn", Repo: repo.Name, Upstream: up.Name,
			Message: "files hosted on " + host + " are not served: add it to file_hosts if it belongs to this upstream",
		})
	}
}

// allowedHost is the rule the upstream client enforces again before it
// fetches anything (internal/upstream): the upstream's own host, port
// included, or one of the file_hosts by host name.
func allowedHost(u, base *url.URL, fileHosts []string) bool {
	if base.Host != "" && strings.EqualFold(u.Host, base.Host) {
		return true
	}
	for _, h := range fileHosts {
		if strings.EqualFold(u.Hostname(), h) {
			return true
		}
	}
	return false
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

// onceEvents raises each distinct event once. A page holding a hundred files
// on a host that is not allowed is one line for an operator, not a hundred,
// and not one per request for as long as the misconfiguration lasts.
type onceEvents struct {
	to   Reporter
	mu   sync.Mutex
	seen map[string]bool
}

func newOnceEvents(to Reporter) *onceEvents {
	return &onceEvents{to: to, seen: map[string]bool{}}
}

func (o *onceEvents) Add(ev metrics.Event) {
	if o.to == nil {
		return
	}
	k := ev.Level + "\x00" + ev.Repo + "\x00" + ev.Upstream + "\x00" + ev.Message
	o.mu.Lock()
	first := !o.seen[k]
	// The map is bounded by the number of distinct misconfigurations, which
	// is small; a page that keeps inventing hosts is itself the problem, so
	// the map is cleared rather than allowed to grow without end.
	if len(o.seen) > 1024 {
		clear(o.seen)
		first = true
	}
	o.seen[k] = true
	o.mu.Unlock()
	if first {
		o.to.Add(ev)
	}
}
