package hf

import (
	"path"
	"slices"
	"strings"

	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/glob"
)

// classes maps a lower-cased file extension to its class (AI spec §8.2).
// A file is classified by its name, before any byte is served; the rule is
// coarse on purpose, and content inspection belongs to the firewall.
var classes = map[string]string{
	".bin": config.HFClassPickle, ".pt": config.HFClassPickle, ".pth": config.HFClassPickle,
	".ckpt": config.HFClassPickle, ".pkl": config.HFClassPickle, ".pickle": config.HFClassPickle,
	".joblib": config.HFClassPickle, ".dill": config.HFClassPickle, ".npy": config.HFClassPickle,
	".npz": config.HFClassPickle,
	".h5":  config.HFClassKeras, ".keras": config.HFClassKeras,
	".py": config.HFClassRemoteCode,
}

// classWhy is what a refusal says about each class.
var classWhy = map[string]string{
	config.HFClassPickle:     "loading such a file can run code",
	config.HFClassKeras:      "a Lambda layer in such a file can run code",
	config.HFClassRemoteCode: "it is code that trust_remote_code or a dataset loading script runs",
}

// classOf is the class of a file path, "" for none. Hub file names are
// matched without case (survey U7): MODEL.BIN is a pickle too.
func classOf(p string) string {
	return classes[strings.ToLower(path.Ext(p))]
}

// policy is a repo's deny, gated, refuse and allow lists, ready to match
// (AI spec §8.1, §8.2). Hub ids are case-insensitive (the Hub redirects a
// case variant to its canonical id), so every pattern is lower-cased here
// and every id when it is matched (survey U7): what the configuration
// denies or accepts, it does so however a client spells the id.
type policy struct {
	deny, gated []string
	refuse      []string
	allow       []allowRule
}

type allowRule struct {
	repo    string
	classes []string
}

func newPolicy(repo *config.Repo) *policy {
	p := &policy{deny: lower(repo.Deny), gated: lower(repo.Gated), refuse: repo.Refuse}
	for _, a := range repo.Allow {
		p.allow = append(p.allow, allowRule{repo: strings.ToLower(a.Repo), classes: a.Classes})
	}
	return p
}

func lower(in []string) []string {
	out := make([]string, len(in))
	for i, s := range in {
		out[i] = strings.ToLower(s)
	}
	return out
}

// match reports whether one of names, lower-cased, matches a pattern.
func match(patterns []string, names ...string) bool {
	for _, n := range names {
		if glob.MatchAny(patterns, strings.ToLower(n)) {
			return true
		}
	}
	return false
}

// denied reports whether the deny list matches one of the names: the id as
// the client spelled it and, once known, as the Hub names it.
func (p *policy) denied(names ...string) bool { return match(p.deny, names...) }

// accepted reports whether the organisation accepted the licence of a gated
// repo: gated lists it (§8.1).
func (p *policy) accepted(names ...string) bool { return match(p.gated, names...) }

// refused is the class a file is refused for, "" when it is served: its
// class is in refuse and no allow entry for the repo lifts it (§8.2).
func (p *policy) refused(file string, names ...string) string {
	c := classOf(file)
	if c == "" || !slices.Contains(p.refuse, c) {
		return ""
	}
	for _, a := range p.allow {
		if slices.Contains(a.classes, c) && match([]string{a.repo}, names...) {
			return ""
		}
	}
	return c
}
