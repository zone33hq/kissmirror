//go:build e2e

package e2e

import (
	"bytes"
	"fmt"
	"io"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zone33hq/kissmirror/test/e2e/fixture"
)

// The rpm rows of rpm spec §8.2. Each row has a repo of its own, named by
// `repo:` (the family by default), with the preset `rpm_preset:` names and
// that preset's URL pointed at the row's family on the rpm fixture: the
// guides are rendered for the real host (dl.rockylinux.org,
// cdn.amazonlinux.com), so the rewrite of a guide is under test, and a row
// counts only what its own client made the fixture serve. The rows that take
// the catalogue's names (rocky, fedora, the third-party repositories) run
// the guides a user of the catalogue reads.
//
// A row keeps the image's own repository files and runs the guide's
// snippets verbatim. The prelude writes the fixture's public key to
// rpmKeyFile; a distribution row imports it with rpm --import in its setup,
// since the image's repository files name the distribution's own key, and a
// third-party row leaves it to dnf, which fetches the key its repository
// file names through the mirror.

// rpmKeyFile is where the prelude of an rpm row puts the fixture's public
// key.
const rpmKeyFile = "/etc/pki/rpm-gpg/" + fixture.RPMKeyName

// rpmDefaultTTL keeps an rpm row's repomd.xml fresh for the length of a row,
// like the other formats' pages: only the push row revalidates.
const rpmDefaultTTL = "10m"

// rpmTamperFamily is the family and the repo of assertRPMTamper, which no
// row owns.
const rpmTamperFamily = "rpm-tamper"

func (r *Row) normaliseRPM() error {
	if r.Registry != "" || r.MoveTag != nil {
		return fmt.Errorf("registry and move_tag are for oci rows")
	}
	if !slices.Contains(fixture.RPMPresets(), r.RPMPreset) {
		return fmt.Errorf("rpm_preset %q is not one of %v", r.RPMPreset, fixture.RPMPresets())
	}
	if r.Repo == "" {
		r.Repo = r.Family
	}
	for repo, preset := range r.RPMRepos {
		if !slices.Contains(fixture.RPMPresets(), preset) || preset == fixture.RPMPrivate {
			return fmt.Errorf("rpm_repos: %s: %q is not a preset of %v", repo, preset, fixture.RPMPresets())
		}
		if repo == r.Repo || repo == rpmTamperFamily {
			return fmt.Errorf("rpm_repos: %s is the row's own repo or the tamper check's", repo)
		}
	}
	for s, repo := range r.SnippetRepos {
		if !slices.Contains(r.Snippets, s) {
			return fmt.Errorf("snippet_repos names %q, which the row does not run", s)
		}
		if _, ok := r.RPMRepos[repo]; !ok && repo != r.Repo {
			return fmt.Errorf("snippet_repos: %s is not a repo of the row", repo)
		}
	}
	if r.Repo == rpmTamperFamily || r.Family == rpmTamperFamily {
		return fmt.Errorf("%s is the tamper check's own repo and family", rpmTamperFamily)
	}
	if r.RPMTTL == "" {
		r.RPMTTL = rpmDefaultTTL
	}
	if _, err := time.ParseDuration(r.RPMTTL); err != nil {
		return fmt.Errorf("rpm_ttl: %w", err)
	}
	switch r.RPMGeneration {
	case "", fixture.RPMGen1, fixture.RPMGen2:
	default:
		return fmt.Errorf("rpm_generation %q is not %s or %s", r.RPMGeneration, fixture.RPMGen1, fixture.RPMGen2)
	}
	if r.RPMGeneration != "" && r.Runs < 2 {
		return fmt.Errorf("rpm_generation moves the repository after the first run: the row needs runs: 2 or more")
	}
	return nil
}

// rpmRows are the rpm rows of the matrix, and rpmFamilies their families
// with the tamper check's.
func rpmRows(m *Matrix) []*Row {
	var out []*Row
	for _, r := range m.Rows {
		if r.Format == "rpm" {
			out = append(out, r)
		}
	}
	return out
}

func rpmFamilies(rows []*Row) []string {
	out := []string{rpmTamperFamily}
	for _, r := range rows {
		if !slices.Contains(out, r.Family) {
			out = append(out, r.Family)
		}
	}
	return out
}

// rpmConfig is the repos: entries of the rpm rows, appended to the
// instance's configuration: one repo per row, and one per entry of its
// rpm_repos, each with its preset pointed at the row's family on the
// fixture, and the tamper check's. A company
// repository (fixture.RPMPrivate) has no preset: its upstream is named, as
// spec §5.3 writes it.
func (in *instance) rpmConfig() string {
	var b strings.Builder
	upstream := func(repo, family, preset, ttl string) {
		fmt.Fprintf(&b, "  %s:\n    format: rpm\n    upstreams:\n", repo)
		if preset == fixture.RPMPrivate {
			fmt.Fprintf(&b, "      - name: company\n")
		} else {
			fmt.Fprintf(&b, "      - preset: %s\n", preset)
		}
		fmt.Fprintf(&b, "        url: %q\n        ttl: %s\n", in.rpm.UpstreamURL(family, preset), ttl)
	}
	for _, r := range in.rpmRows {
		upstream(r.Repo, r.Family, r.RPMPreset, r.RPMTTL)
		for _, repo := range slices.Sorted(maps.Keys(r.RPMRepos)) {
			upstream(repo, r.Family, r.RPMRepos[repo], r.RPMTTL)
		}
	}
	upstream(rpmTamperFamily, rpmTamperFamily, "dl.rockylinux.org", rpmDefaultTTL)
	return b.String()
}

// rpmPush is the push of the rpm-push row: the family moves to the row's
// generation, every layout at once. The row's repo has a ttl of 0s, so the
// next dnf makecache revalidates repomd.xml and sees it.
func (in *instance) rpmPush(t *testing.T, r *Row) {
	t.Helper()
	if err := in.rpm.SetGeneration(r.Family, r.RPMGeneration); err != nil {
		t.Fatal(err)
	}
	t.Logf("the rpm fixture moved %s to %s: a push", r.Family, r.RPMGeneration)
}

// rpmPrelude puts the fixture's key where a row's setup imports it from.
func rpmPrelude(b *strings.Builder) {
	fmt.Fprintf(b, "mkdir -p %s\n", rpmKeyFile[:strings.LastIndexByte(rpmKeyFile, '/')])
	heredoc(b, rpmKeyFile, string(fixture.RPMKey()))
}

// assertRPM checks what an rpm row made the fixture serve (acceptance
// criterion 1: the second install fetched no package file).
func assertRPM(t *testing.T, r *Row, first, last, total fixture.Counts) {
	t.Helper()
	for _, msg := range r.Assert.Fixture.RPMExpect.Check(r.Family, first, last, total) {
		t.Error(msg)
	}
}

// rpmPrimaryRE finds the primary index's location in a repomd.xml.
var rpmPrimaryRE = regexp.MustCompile(`(?s)<data type="primary">.*?<location href="([^"]+)"`)

// assertRPMTamper is acceptance criterion 2: a package file altered on the
// upstream behind the primary.xml the mirror served is refused and not
// stored, however often it is asked for: with a 502 when the fill failed
// before the answer started, and otherwise with a transfer broken before its
// last byte, which the engine withholds until the checksum passed, so that
// no client takes the altered file for a whole one; the good file, once the
// upstream has it again, is stored, and keeps being served from the store
// while the upstream is altered once more. It needs no container: the
// requests are the harness's own, on the tamper check's repo.
//
// The client keeps no connection alive: after a transfer the mirror broke,
// a kept connection is the next request's EOF, which is not the answer
// under test. A request that fails outright (EOF, a reset) is the broken
// transfer, as a short body is.
func assertRPMTamper(t *testing.T, in *instance) {
	t.Run(rpmTamperFamily, func(t *testing.T) {
		dir := "/" + fixture.RPMRepoPath("dl.rockylinux.org", "x86_64")
		pkg := dir + "Packages/k/km-hello-1.0-1.x86_64.rpm"
		mirror := "http://" + in.addr + "/" + rpmTamperFamily
		upstream := strings.TrimPrefix(in.rpm.UpstreamURL(rpmTamperFamily, "dl.rockylinux.org"), in.rpm.URL()) +
			strings.TrimPrefix(pkg, "/")
		client := &http.Client{Timeout: 30 * time.Second, Transport: &http.Transport{DisableKeepAlives: true}}
		// get answers the status and the body, or 0 for a transfer that
		// broke before its end or a request that failed.
		get := func(p string) (int, []byte) {
			t.Helper()
			resp, err := client.Get(mirror + p)
			if err != nil {
				return 0, nil
			}
			defer resp.Body.Close()
			body, err := io.ReadAll(resp.Body)
			if err != nil {
				return 0, nil
			}
			return resp.StatusCode, body
		}
		defer in.rpm.TamperPackages(rpmTamperFamily, false)

		// repomd.xml and the primary index first, as dnf asks for them: the
		// mirror then holds the table the package file is verified against
		// (spec §4.4).
		code, repomd := get(dir + "repodata/repomd.xml")
		if code != http.StatusOK {
			t.Fatalf("repomd.xml answered %d", code)
		}
		m := rpmPrimaryRE.FindSubmatch(repomd)
		if m == nil {
			t.Fatalf("repomd.xml names no primary index:\n%s", repomd)
		}
		if code, _ := get(dir + string(m[1])); code != http.StatusOK {
			t.Fatalf("the primary index answered %d", code)
		}
		in.rpm.TamperPackages(rpmTamperFamily, true)
		before := in.rpm.Snapshot()
		for i := 1; i <= 2; i++ {
			if code, _ := get(pkg); code != http.StatusBadGateway && code != 0 {
				t.Errorf("fill %d of the altered file answered %d, want 502 or a broken transfer", i, code)
			}
		}
		if n := in.rpm.Snapshot().Since(before)[upstream]; n != 2 {
			t.Errorf("the upstream was asked %d times for the altered file, want 2: a refused fill stores nothing", n)
		}

		in.rpm.TamperPackages(rpmTamperFamily, false)
		code, good := get(pkg)
		if code != http.StatusOK {
			t.Fatalf("the good file answered %d", code)
		}
		in.rpm.TamperPackages(rpmTamperFamily, true)
		before = in.rpm.Snapshot()
		if code, again := get(pkg); code != http.StatusOK || !bytes.Equal(again, good) {
			t.Errorf("with the upstream altered again, the stored copy answered %d, same bytes %v", code, bytes.Equal(again, good))
		}
		if n := in.rpm.Snapshot().Since(before)[upstream]; n != 0 {
			t.Errorf("the stored copy went to the upstream %d times", n)
		}
		in.assertMetrics(t, &Row{Assert: Assert{Metrics: []MetricAssert{{
			Name: "kissmirror_hash_mismatch_total", Labels: []string{`repo="` + rpmTamperFamily + `"`}, Value: 2,
		}}}})
	})
}
