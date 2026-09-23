// Package cache is the engine of spec §6: which upstream answers, freshness,
// the lookup algorithm, the negative cache, one download for many readers,
// and the serving of cached objects.
package cache

import (
	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/glob"
)

// Denied reports whether one of the names matches the repo's deny list
// (spec §6.5). A format passes the project name and, for a file, its name.
func Denied(repo *config.Repo, names ...string) bool {
	for _, name := range names {
		if glob.MatchAny(repo.Deny, name) {
			return true
		}
	}
	return false
}

// Candidates returns the upstreams that may answer for name, in the order
// of the configuration (spec §6.1). If at least one upstream pins the name
// through `names`, only those upstreams are candidates; otherwise the
// candidates are the upstreams without `names`. An upstream with `names` is
// therefore never asked for anything else.
func Candidates(repo *config.Repo, name string) []*config.Upstream {
	var pinned, open []*config.Upstream
	for _, up := range repo.Upstreams {
		switch {
		case len(up.Names) == 0:
			open = append(open, up)
		case glob.MatchAny(up.Names, name):
			pinned = append(pinned, up)
		}
	}
	if len(pinned) > 0 {
		return pinned
	}
	return open
}

// Candidate returns the upstream of that name if it is a candidate for
// name, or nil: a hand-made URL cannot pull a pinned name from the wrong
// upstream (spec §8.4).
func Candidate(repo *config.Repo, upstream, name string) *config.Upstream {
	for _, up := range Candidates(repo, name) {
		if up.Name == upstream {
			return up
		}
	}
	return nil
}
