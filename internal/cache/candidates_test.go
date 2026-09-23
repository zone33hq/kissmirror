package cache

import (
	"testing"

	"github.com/jonhicks/kissmirror/internal/config"
)

func names(ups []*config.Upstream) string {
	s := ""
	for _, u := range ups {
		s += u.Name + " "
	}
	return s
}

func TestCandidates(t *testing.T) {
	repo := &config.Repo{Name: "pypi", Deny: []string{"evil-*", "*.exe"}, Upstreams: []*config.Upstream{
		{Name: "internal", Names: []string{"acme-*", "corp-utils"}},
		{Name: "mirror"},
		{Name: "partner", Names: []string{"acme-partner-*"}},
		{Name: "pypi.org"},
	}}
	for name, want := range map[string]string{
		"requests":         "mirror pypi.org ",  // nobody pins it: the upstreams without names, in order
		"acme-lib":         "internal ",         // pinned: never reaches a public upstream
		"corp-utils":       "internal ",         //
		"acme-partner-sdk": "internal partner ", // pinned twice: both, in configuration order
	} {
		if got := names(Candidates(repo, name)); got != want {
			t.Errorf("Candidates(%q) = %q, want %q", name, got, want)
		}
	}
	if up := Candidate(repo, "pypi.org", "requests"); up == nil || up.Name != "pypi.org" {
		t.Error("pypi.org is a candidate for requests")
	}
	if Candidate(repo, "pypi.org", "acme-lib") != nil {
		t.Error("a pinned name must never be served from another upstream")
	}
	if Candidate(repo, "internal", "requests") != nil || Candidate(repo, "nope", "requests") != nil {
		t.Error("an upstream with names is asked for nothing else")
	}

	onlyPinned := &config.Repo{Upstreams: []*config.Upstream{{Name: "internal", Names: []string{"acme-*"}}}}
	if got := Candidates(onlyPinned, "requests"); len(got) != 0 {
		t.Errorf("no candidate at all: %v", names(got))
	}

	if !Denied(repo, "evil-pkg") || !Denied(repo, "tool", "tool-1.0.exe") || Denied(repo, "requests", "requests-2.0.whl") {
		t.Error("deny list")
	}
}
