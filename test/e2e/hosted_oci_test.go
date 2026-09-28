//go:build e2e

package e2e

import (
	"net"
	"slices"
	"testing"

	"github.com/jonhicks/kissmirror/internal/config"
)

// The hosted oci repos of hosted spec §8.4 (Plan S), on both instances,
// laid out as the Hosted guide lays them out: apps, a release repo on a
// port of its own with immutable release tags, and buildcache, BuildKit's
// registry cache on the main listener, whose retention removes what each
// build leaves untagged. The rows run against the closed instance, where
// the matrix service account may delete in both; each pushes its own
// family's images (<family>, <family>/app, charts/<family>, ...), so that
// the rows run at the same time. On the open instance anonymous reads the
// proxy repo docker of the main listener, so its /v2/ is open and its log
// carries the warning of Plan S ruling S48 for buildcache.

// hostedOCIRepos are the hosted oci repos, in the order of hostedOCIConfig.
var hostedOCIRepos = []string{"apps", "buildcache"}

// hostedOCIListeners are the hosted oci repos with a listener of their
// own, port 0 like the main one: the harness reads the port each took from
// the log (instance_test.go).
var hostedOCIListeners = []string{"apps"}

func (in *instance) hostedOCIConfig() string {
	return `  apps:
    type: hosted
    format: oci
    listen: "0.0.0.0:0"
    immutable_tags: 'v\d+\.\d+\.\d+'
  buildcache:
    type: hosted
    format: oci
    retention:
      - untagged_days: 1
      - keep_days: 14
        keep_if_used_days: 7
`
}

// referenceHostedOCI are the hosted oci repos the reference registry
// renders the push guides for (referenceHosted), shaped like
// hostedOCIConfig's, apps with a port so that its guides name it.
func referenceHostedOCI() map[string]*config.Repo {
	return map[string]*config.Repo{
		"apps":       {Name: "apps", Format: config.FormatOCI, Type: config.TypeHosted, MaxUpload: 10 << 30, Listen: ":8083"},
		"buildcache": {Name: "buildcache", Format: config.FormatOCI, Type: config.TypeHosted, MaxUpload: 10 << 30},
	}
}

// hostedOCI reports whether a row pushes to a hosted oci repo.
func (r *Row) hostedOCI() bool { return r.Format == "oci" && slices.Contains(hostedOCIRepos, r.Repo) }

// closeHostedOCI gives the matrix's group the delete level on every hosted
// oci repo: pushes need write, and crane delete and oras manifest delete
// need delete.
func (in *instance) closeHostedOCI(t *testing.T) {
	t.Helper()
	for _, repo := range hostedOCIRepos {
		in.cli(t, "group", "grant", matrixGroup, repo, "delete")
	}
}

// hostedOCIVars are the vars of a row of a hosted oci repo: Push, where
// its images are named as its guides write it, the repo's own port for a
// repo with a listener (Plan S ruling S48), host:port/<repo> otherwise.
func (v *vars) hostedOCIVars(in *instance, r *Row) {
	if !r.hostedOCI() {
		return
	}
	if port := in.repoPorts[r.Repo]; port != "" {
		v.Push = net.JoinHostPort(v.Hostname, port)
		return
	}
	v.Push = v.HostPort + "/" + r.Repo
}

// repoListeners are the repos whose own listener the harness waits for:
// the docker repo's and the hosted oci repos'.
func repoListeners() []string {
	return append([]string{"docker"}, hostedOCIListeners...)
}

// setRepoListeners gives the repos with a listener of their own the port
// each took, as a user's own configuration would name it, so that their
// guides are rendered for it.
func (in *instance) setRepoListeners() {
	for name, port := range in.repoPorts {
		if r := in.byName[name]; r != nil {
			r.Listen = net.JoinHostPort("0.0.0.0", port)
		}
	}
}
