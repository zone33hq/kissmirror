//go:build e2e

package e2e

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zone33hq/kissmirror/test/e2e/fixture"
)

// The hf rows of AI spec §9.2. The fixture Hub (fixture.StartHub) serves one
// family of repositories per row, the org of their ids, so that rows running
// at the same time count only what their own clients made it serve. Two hf
// repos stand in front of it, both with the Hub's token as their upstream
// credential, the way a site that accepted a gated licence configures it
// (§8.1, §8.3):
//
//   - huggingface, the catalogue's name and default policy: refuse pickle and
//     remote_code, no gated repo accepted, no exception;
//   - huggingface-policy, with the exceptions of the limits guide: every
//     family's gated model accepted, and every family's pickle-only model
//     allowed its pickle.
//
// A row's snippets are rendered for its repo (repo:, huggingface by
// default), so that HF_ENDPOINT in them names it as a user reads it.

// The hf repos of the instance.
const (
	hfRepo       = "huggingface"
	hfPolicyRepo = "huggingface-policy"
)

var hfRepos = []string{hfRepo, hfPolicyRepo}

// The fixture Hub's token: what an hf upstream sends as its Bearer
// credential, from the environment like the other fixtures' secrets. The
// Hub opens its gated repositories to it alone.
const (
	hfToken    = "hf_e2e-not-a-real-token"
	hfTokenEnv = "KM_E2E_HF_TOKEN"
)

// hfFamilyRE is what a family must be to be an org of the fixture Hub, and
// the first half of a legacy id.
var hfFamilyRE = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)

// HFExpect is what an hf row made the fixture Hub serve, counted over the
// row's family only. Whatever the row, no Xet route is ever asked (AI spec
// §5.3, §10): that is asserted on every hf row, not configured.
type HFExpect struct {
	// FilesFirstMin is the least number of file bodies the first run made
	// the Hub serve, from /api/resolve-cache/ and the CDN: a cold download
	// really went upstream.
	FilesFirstMin int `yaml:"hf_files_first_min"`
	// RequestsLast is how many requests of any kind the last run may make
	// the Hub answer. Zero is the warm run of AI spec §9.2 and acceptance
	// §10: the second client reaches no upstream.
	RequestsLast *int `yaml:"hf_requests_last"`
	// FileRepeatsMax is how many times one file body may be served over the
	// whole row: 1 is "each file once" (§6.1).
	FileRepeatsMax int `yaml:"hf_file_repeats_max"`
	// Refused are the refusals the mirror must have logged for the row
	// (§8.2), "<id> <file> <class>", templated: what transformers does not
	// print (survey U23) is in the mirror's log.
	Refused []string `yaml:"hf_refused"`
}

func (r *Row) normaliseHF() error {
	if r.Registry != "" || len(r.SnippetRepos) > 0 || r.MoveTag != nil {
		return fmt.Errorf("registry, snippet_repos and move_tag are for oci rows")
	}
	if r.Repo == "" {
		r.Repo = hfRepo
	}
	if !slices.Contains(hfRepos, r.Repo) {
		return fmt.Errorf("repo %q is not one of the hf repos %v", r.Repo, hfRepos)
	}
	if !hfFamilyRE.MatchString(r.Family) {
		return fmt.Errorf("family %q is not a Hub org: lowercase letters and digits with dashes", r.Family)
	}
	return nil
}

// hfFamilies are the families of the hf rows.
func hfFamilies(m *Matrix) []string {
	var out []string
	for _, r := range m.Rows {
		if r.Format == "hf" && !slices.Contains(out, r.Family) {
			out = append(out, r.Family)
		}
	}
	return out
}

// hfConfig is the repos: entries of the hf rows, appended to the instance's
// configuration. The preset keeps its name, with its URL pointed at the
// fixture Hub, as the other formats' presets are.
func (in *instance) hfConfig() string {
	upstream := fmt.Sprintf(`    upstreams:
      - preset: huggingface.co
        url: %q
        ttl: 10m
        auth: { token_env: %s }
`, in.hub.URL(), hfTokenEnv)
	return "  " + hfRepo + ":\n    format: hf\n" + upstream +
		"  " + hfPolicyRepo + ":\n    format: hf\n" + upstream + `    gated: ["*/tiny-gated"]
    allow:
      - { repo: "*/tiny-pickle", classes: [pickle], reason: "the e2e suite's pickle-only model" }
`
}

// hubFamily is the fixture Hub's counts of one family, as a row counts them.
type hubFamily struct {
	hub    *fixture.Hub
	family string
}

func (h hubFamily) Snapshot() fixture.Counts { return h.hub.Counts(h.family) }

// hfFiles are the file bodies of a count: the regular files after the
// Hub's relative 307, and the LFS files on the CDN.
func hfFiles(c fixture.Counts) map[string]int {
	out := map[string]int{}
	for k, n := range c {
		if strings.HasPrefix(k, fixture.HubKey(fixture.HubResolve, "GET", "/api/resolve-cache/")) ||
			strings.HasPrefix(k, fixture.HubKey(fixture.HubCDN, "GET", "")) {
			out[k] += n
		}
	}
	return out
}

func hfTotal(m map[string]int) int {
	n := 0
	for _, v := range m {
		n += v
	}
	return n
}

// assertHF checks what an hf row made the fixture Hub serve, and what the
// mirror logged for it.
func (in *instance) assertHF(t *testing.T, r *Row, v vars, first, last, all fixture.Counts) {
	t.Helper()
	f := r.Assert.Fixture.HFExpect
	if n := all.Class(fixture.HubXet); n != 0 {
		t.Errorf("the Hub's Xet routes were asked %d times: the mirror let a Xet signal through (%v)", n, all.Paths())
	}
	if n := hfTotal(hfFiles(first)); n < f.FilesFirstMin {
		t.Errorf("the first run made the Hub serve %d files, want at least %d (%v)", n, f.FilesFirstMin, first.Paths())
	}
	if f.RequestsLast != nil {
		if n := hfTotal(last); n != *f.RequestsLast {
			t.Errorf("the last run made the Hub answer %d requests, want %d (%v)", n, *f.RequestsLast, last)
		}
	}
	if f.FileRepeatsMax > 0 {
		for k, n := range hfFiles(all) {
			if n > f.FileRepeatsMax {
				t.Errorf("the Hub served %s %d times, want at most %d", k, n, f.FileRepeatsMax)
			}
		}
	}
	for i, want := range f.Refused {
		want = render(t, fmt.Sprintf("%s.hf_refused[%d]", r.ID, i), want, v)
		id, rest, _ := strings.Cut(want, " ")
		file, class, _ := strings.Cut(rest, " ")
		in.waitLog(t, "the mirror's refusal of "+want, func(line map[string]any) bool {
			return line["msg"] == "hf: file refused" && line["repo"] == r.Repo &&
				line["id"] == id && line["file"] == file && line["class"] == class
		})
	}
}

// waitLog waits for a log line of the instance: a line is written once its
// answer is sent, which may be after the client printed it.
func (in *instance) waitLog(t *testing.T, what string, keep func(map[string]any) bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for len(in.logLines(keep)) == 0 {
		if time.Now().After(deadline) {
			t.Errorf("the instance never logged %s", what)
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
}
