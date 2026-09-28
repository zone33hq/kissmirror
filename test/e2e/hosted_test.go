//go:build e2e

package e2e

import (
	"context"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/jonhicks/kissmirror/internal/audit"
	"github.com/jonhicks/kissmirror/internal/auth"
	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/guides"
)

// The hosted raw repos of hosted spec §8.1, on both instances: tools as a
// release repo is configured (immutable), tools-ro read-only, tools-ow with
// overwrite and tools-small with a max_upload of 1KiB. The rows publish
// under their own family's directory, so that they run at the same time.
// On the open instance anonymous reads every proxy repo and none of these
// (hosted spec §7.1); on the closed one the matrix service account may
// delete in each, and a second token of it reaches scopedRepo alone.

// scopedRepo is the one repo the rows with `auth: scoped` reach.
const scopedRepo = "tools-ow"

// hostedRepos are the hosted repos, in the order of hostedConfig.
var hostedRepos = []string{"tools", "tools-ro", "tools-ow", "tools-small"}

func (in *instance) hostedConfig() string {
	return `  tools:
    type: hosted
    format: raw
  tools-ro:
    type: hosted
    format: raw
    read_only: true
  tools-ow:
    type: hosted
    format: raw
    overwrite: true
  tools-small:
    type: hosted
    format: raw
    max_upload: 1KiB
` + in.hostedPyPIConfig() + in.hostedNPMConfig() + in.hostedOCIConfig()
}

// closeHosted gives the matrix's group the delete level on every hosted repo
// (the "*" read of close reaches them, but reading is all it gives), and
// makes the token scoped to scopedRepo.
func (in *instance) closeHosted(t *testing.T) {
	t.Helper()
	for _, repo := range hostedRepos {
		in.cli(t, "group", "grant", matrixGroup, repo, "delete")
	}
	for _, repo := range hostedPyPIRepos {
		in.cli(t, "group", "grant", matrixGroup, repo, "delete")
	}
	in.closeHostedNPM(t)
	in.closeHostedOCI(t)
	in.scoped = in.cli(t, "token", "create", matrixAccount, "--name", "client matrix, "+scopedRepo+" only", "--repos", scopedRepo)
	t.Logf("closed %s: %s may delete in %s; token %s reaches %s alone",
		in.addr, matrixAccount, strings.Join(append(append([]string{}, hostedRepos...), hostedPyPIRepos...), ", "), auth.TokenID(in.scoped), scopedRepo)
}

// openMetrics makes the open instance's metrics token. Once a hosted repo
// is configured, /_metrics answers only a principal that reads every repo,
// hosted ones included, which the anonymous group no longer does: the
// Tokens guide's advice, a service account in a group granted "*" read.
func (in *instance) openMetrics(t *testing.T) {
	t.Helper()
	for _, args := range [][]string{
		{"group", "create", "e2e-metrics-readers", "--description", "Prometheus: read on every repo"},
		{"group", "grant", "e2e-metrics-readers", auth.AllRepos, "read"},
		{"sa", "create", "e2e-metrics", "--description", "Prometheus"},
		{"sa", "groups", "e2e-metrics", "e2e-metrics-readers"},
	} {
		in.cli(t, args...)
	}
	in.metricsToken = in.cli(t, "token", "create", "e2e-metrics", "--name", "prometheus")
}

// referenceHosted are the hosted repos the reference registry renders a
// scoped guide for (Plan P ruling R18), by name, shaped like hostedConfig's.
func referenceHosted() map[string]*config.Repo {
	hosted := referenceHostedPyPI()
	for name, repo := range referenceHostedNPM() {
		hosted[name] = repo
	}
	for name, repo := range referenceHostedOCI() {
		hosted[name] = repo
	}
	for name, repo := range map[string]*config.Repo{
		"tools":       {Name: "tools", Format: config.FormatRaw, Type: config.TypeHosted, MaxUpload: 10 << 30},
		"tools-ro":    {Name: "tools-ro", Format: config.FormatRaw, Type: config.TypeHosted, MaxUpload: 10 << 30, ReadOnly: true},
		"tools-ow":    {Name: "tools-ow", Format: config.FormatRaw, Type: config.TypeHosted, MaxUpload: 10 << 30, Overwrite: true},
		"tools-small": {Name: "tools-small", Format: config.FormatRaw, Type: config.TypeHosted, MaxUpload: 1 << 10},
	} {
		hosted[name] = repo
	}
	return hosted
}

// referenceFor is the repo a guide environment is rendered for in
// TestMatrixRunsEverySnippet: the format's reference repo, or, for a scoped
// environment that does not apply to it, the first hosted reference repo by
// name that it applies to.
func referenceFor(reg *guides.Registry, env string, repo *config.Repo, hosted map[string]*config.Repo) *config.Repo {
	if slices.Contains(reg.RepoEnvs(repo), env) {
		return repo
	}
	names := make([]string, 0, len(hosted))
	for name := range hosted {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		if h := hosted[name]; h.Format == repo.Format && slices.Contains(reg.RepoEnvs(h), env) {
			return h
		}
	}
	return repo
}

// AuditAssert is one record a row's writes must have left in the audit log
// of the instance it ran against: the action, the repo (the target
// "repo:<repo>"), the key, templated like the script, and the result
// ("ok" when empty). An empty key is a record without one: a refusal before
// the upload named a file (a read_only pypi repo's 405).
type AuditAssert struct {
	Action string `yaml:"action"`
	Repo   string `yaml:"repo"`
	Key    string `yaml:"key"`
	Result string `yaml:"result"`
}

// assertAudit finds each of the row's audit records (hosted spec §7.3,
// acceptance criterion 4). The record of a publish is written before its
// answer, so it is there when the row ends; a refusal's is written after
// the answer is decided, so it is waited for a moment.
func (in *instance) assertAudit(t *testing.T, r *Row, v vars) {
	t.Helper()
	for _, want := range r.Assert.Audit {
		result := want.Result
		if result == "" {
			result = audit.ResultOK
		}
		key := render(t, r.ID+".audit.key", want.Key, v)
		deadline := time.Now().Add(5 * time.Second)
		for !in.audited(t, want.Action, want.Repo, key, result) {
			if time.Now().After(deadline) {
				t.Errorf("no audit record %s %s on repo:%s key %s", want.Action, result, want.Repo, key)
				break
			}
			time.Sleep(100 * time.Millisecond)
		}
	}
}

func (in *instance) audited(t *testing.T, action, repo, key, result string) bool {
	t.Helper()
	for cursor := ""; ; {
		recs, next, err := audit.ReadDir(context.Background(), filepath.Join(in.data, "audit"),
			audit.Query{Action: action, Result: result, Cursor: cursor})
		if err != nil {
			t.Fatal(err)
		}
		for _, rec := range recs {
			if rec.Target == "repo:"+repo && (rec.Detail["key"] == key || key == "" && rec.Detail["key"] == nil) {
				return true
			}
		}
		if next == "" {
			return false
		}
		cursor = next
	}
}

// Hold is a hold set by the harness between a row's runs: Key, templated
// like the script, in the row's repo, with Reason.
type Hold struct {
	Key    string `yaml:"key"`
	Reason string `yaml:"reason"`
}

// hold holds the row's key as an admin does, through the CLI on the admin
// listener (hosted spec §9.5): what the row's next run meets is a legal hold
// that the delete level cannot pass (Plan P ruling R28).
func (in *instance) hold(t *testing.T, r *Row, v vars) {
	t.Helper()
	key := render(t, r.ID+".hold.key", r.Hold.Key, v)
	in.cli(t, "hold", r.Repo, key, "--reason", r.Hold.Reason)
	t.Logf("held %s/%s: %s", r.Repo, key, r.Hold.Reason)
}
