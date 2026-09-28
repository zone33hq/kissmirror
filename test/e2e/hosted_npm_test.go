//go:build e2e

package e2e

import (
	"strings"
	"testing"

	"github.com/jonhicks/kissmirror/internal/config"
)

// The hosted npm repos of hosted spec §8.3 (Plan R), on both instances:
// npm-local as a team's registry is configured, npm-local-ro read-only and
// npm-local-small with a max_upload of 1KiB. The rows publish their own
// family's packages under the scope the guides name, @corp/<family>-lib,
// so that they run at the same time; each publishes with one client (npm,
// pnpm, Yarn berry) and installs back with another, every snippet of the
// three guides as it stands.
//
// On the closed instance the matrix service account may delete in each,
// and a second service account, e2e-npm-writer, may only write in
// npm-local: its token is in the containers of the hosted npm rows as
// KISSMIRROR_WRITE_TOKEN, for what write may do there (dist-tags,
// deprecations) and what it may not (unpublish).

// hostedNPMRepos are the hosted npm repos, in the order of hostedNPMConfig.
var hostedNPMRepos = []string{"npm-local", "npm-local-ro", "npm-local-small"}

// npmScope is the scope the hosted npm guides name.
const npmScope = "@corp"

// writeTokenEnv is where a hosted npm row's container finds the token of
// e2e-npm-writer.
const writeTokenEnv = "KISSMIRROR_WRITE_TOKEN"

// npmWriter is the closed instance's service account with write alone on
// npm-local.
const npmWriter = "e2e-npm-writer"

func (in *instance) hostedNPMConfig() string {
	return `  npm-local:
    type: hosted
    format: npm
  npm-local-ro:
    type: hosted
    format: npm
    read_only: true
  npm-local-small:
    type: hosted
    format: npm
    max_upload: 1KiB
`
}

// referenceHostedNPM are the hosted npm repos the reference registry
// renders the hosted guides for (referenceHosted), shaped like
// hostedNPMConfig's.
func referenceHostedNPM() map[string]*config.Repo {
	return map[string]*config.Repo{
		"npm-local":       {Name: "npm-local", Format: config.FormatNPM, Type: config.TypeHosted, MaxUpload: 256 << 20},
		"npm-local-ro":    {Name: "npm-local-ro", Format: config.FormatNPM, Type: config.TypeHosted, MaxUpload: 256 << 20, ReadOnly: true},
		"npm-local-small": {Name: "npm-local-small", Format: config.FormatNPM, Type: config.TypeHosted, MaxUpload: 1 << 10},
	}
}

// hostedNPM reports whether a row publishes to a hosted npm repo: an npm row
// that names its repo. Such a row installs nothing from the fixture
// registries.
func (r *Row) hostedNPM() bool { return r.Format == "npm" && r.Repo != "" }

// closeHostedNPM gives the matrix's group the delete level on every hosted
// npm repo, and makes e2e-npm-writer, whose group may write in npm-local
// alone, and its token.
func (in *instance) closeHostedNPM(t *testing.T) {
	t.Helper()
	for _, repo := range hostedNPMRepos {
		in.cli(t, "group", "grant", matrixGroup, repo, "delete")
	}
	for _, args := range [][]string{
		{"group", "create", "e2e-npm-writers", "--description", "the client matrix: write on npm-local"},
		{"group", "grant", "e2e-npm-writers", "npm-local", "write"},
		{"sa", "create", npmWriter, "--description", "the client matrix, write alone"},
		{"sa", "groups", npmWriter, "e2e-npm-writers"},
	} {
		in.cli(t, args...)
	}
	in.writer = in.cli(t, "token", "create", npmWriter, "--name", "client matrix, write on npm-local")
	t.Logf("closed %s: %s may delete in %s; %s may write in npm-local", in.addr, matrixAccount, strings.Join(hostedNPMRepos, ", "), npmWriter)
}

// hostedNPMVars are the vars of a hosted npm row: the repo's registry URL,
// as the guides write it, and the row's packages under the guides' scope.
// No fixture registry holds them, so the counters of assertNPM stay at
// zero for them.
func (v *vars) hostedNPMVars(r *Row, host string) {
	v.Registry = host + "/" + r.Repo + "/"
	v.NPMApp, v.NPMLib = npmScope+"/"+r.Family+"-app", npmScope+"/"+r.Family+"-lib"
	v.NPMCore, v.NPMUtil = npmScope+"/"+r.Family+"-core", npmScope+"/"+r.Family+"-util"
}
