//go:build e2e

package e2e

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jonhicks/kissmirror/test/e2e/fixture"
)

// The apk rows of apk spec §8.2. Each row has a repo of its own, named by
// `repo:` (the family by default), with the preset `apk_preset:` names and
// that preset's URL pointed at the row's family on the apk fixture: the
// guides are rendered for the real host (dl-cdn.alpinelinux.org,
// packages.wolfi.dev), so the rewrite of a guide is under test, and a row
// counts only what its own client made the fixture serve. Two rows take the
// catalogue's names, alpine and wolfi, so that the guides a user of the
// catalogue reads are among those run.
//
// A row writes /etc/apk/repositories naming the real host, with the
// fixture's key in /etc/apk/keys/ where the harness puts it (apkKeyFile),
// then runs the guide's snippets verbatim.

// apkKeyFile is where the prelude of an apk row puts the fixture's public
// key: the name every signature of the fixture carries.
const apkKeyFile = "/etc/apk/keys/" + fixture.APKKeyName

// apkDefaultTTL keeps an apk row's indexes fresh for the length of a row,
// like the other formats' pages: only the push row revalidates.
const apkDefaultTTL = "10m"

// apkTamperFamily is the family and the repo of assertAPKTamper, which no
// row owns.
const apkTamperFamily = "apk-tamper"

func (r *Row) normaliseAPK() error {
	if r.Registry != "" || len(r.SnippetRepos) > 0 || r.MoveTag != nil {
		return fmt.Errorf("registry, snippet_repos and move_tag are for oci rows")
	}
	if !slices.Contains(fixture.APKPresets(), r.APKPreset) {
		return fmt.Errorf("apk_preset %q is not one of %v", r.APKPreset, fixture.APKPresets())
	}
	if r.Repo == "" {
		r.Repo = r.Family
	}
	if r.Repo == apkTamperFamily || r.Family == apkTamperFamily {
		return fmt.Errorf("%s is the tamper check's own repo and family", apkTamperFamily)
	}
	if r.APKTTL == "" {
		r.APKTTL = apkDefaultTTL
	}
	if _, err := time.ParseDuration(r.APKTTL); err != nil {
		return fmt.Errorf("apk_ttl: %w", err)
	}
	switch r.APKGeneration {
	case "", fixture.APKGen1, fixture.APKGen2:
	default:
		return fmt.Errorf("apk_generation %q is not %s or %s", r.APKGeneration, fixture.APKGen1, fixture.APKGen2)
	}
	if r.APKGeneration != "" && r.Runs < 2 {
		return fmt.Errorf("apk_generation moves the repository after the first run: the row needs runs: 2 or more")
	}
	return nil
}

// apkRows are the apk rows of the matrix, and apkFamilies their families
// with the tamper check's.
func apkRows(m *Matrix) []*Row {
	var out []*Row
	for _, r := range m.Rows {
		if r.Format == "apk" {
			out = append(out, r)
		}
	}
	return out
}

func apkFamilies(rows []*Row) []string {
	out := []string{apkTamperFamily}
	for _, r := range rows {
		if !slices.Contains(out, r.Family) {
			out = append(out, r.Family)
		}
	}
	return out
}

// apkConfig is the repos: entries of the apk rows, appended to the
// instance's configuration: one repo per row, each with its preset pointed at
// the row's family on the fixture, and the tamper check's. A company
// repository (fixture.APKPrivate) has no preset: its upstream is named, as
// spec §5.3 writes it.
func (in *instance) apkConfig() string {
	var b strings.Builder
	upstream := func(repo, family, preset, ttl string) {
		fmt.Fprintf(&b, "  %s:\n    format: apk\n    upstreams:\n", repo)
		if preset == fixture.APKPrivate {
			fmt.Fprintf(&b, "      - name: company\n")
		} else {
			fmt.Fprintf(&b, "      - preset: %s\n", preset)
		}
		fmt.Fprintf(&b, "        url: %q\n        ttl: %s\n", in.apk.UpstreamURL(family, preset), ttl)
	}
	for _, r := range in.apkRows {
		upstream(r.Repo, r.Family, r.APKPreset, r.APKTTL)
	}
	upstream(apkTamperFamily, apkTamperFamily, "dl-cdn.alpinelinux.org", apkDefaultTTL)
	return b.String()
}

// apkPush is the push of the apk-push row: the family moves to the row's
// generation, every layout at once. The row's repo has a ttl of 0s, so the
// next apk update revalidates the index and sees it.
func (in *instance) apkPush(t *testing.T, r *Row) {
	t.Helper()
	if err := in.apk.SetGeneration(r.Family, r.APKGeneration); err != nil {
		t.Fatal(err)
	}
	t.Logf("the apk fixture moved %s to %s: a push", r.Family, r.APKGeneration)
}

// apkPrelude puts the fixture's key where apk looks for it.
func apkPrelude(b *strings.Builder) {
	fmt.Fprintf(b, "mkdir -p %s\n", apkKeyFile[:strings.LastIndexByte(apkKeyFile, '/')])
	heredoc(b, apkKeyFile, string(fixture.APKKey()))
}

// assertAPK checks what an apk row made the fixture serve (acceptance
// criterion 1: the second install fetched no package file).
func assertAPK(t *testing.T, r *Row, first, last, total fixture.Counts) {
	t.Helper()
	for _, msg := range r.Assert.Fixture.APKExpect.Check(r.Family, first, last, total) {
		t.Error(msg)
	}
}

// assertAPKTamper is acceptance criterion 2: a package file altered on the
// upstream behind the index the mirror served is refused and not stored,
// however often it is asked for: with a 502 when the verifier failed before
// the answer started, and otherwise with a transfer broken before its last
// byte, which the engine withholds until the verifier passed (apk spec §6),
// so that no client takes the altered file for a whole one; the good file, once the upstream
// has it again, is stored, and keeps being served from the store while the
// upstream is altered once more. It needs no container: the requests are
// the harness's own, on the tamper check's repo.
//
// The client keeps no connection alive: after a transfer the mirror broke,
// a kept connection is the next request's EOF, which is not the answer
// under test. A request that fails outright (EOF, a reset) is the broken
// transfer, as a short body is.
func assertAPKTamper(t *testing.T, in *instance) {
	t.Run(apkTamperFamily, func(t *testing.T) {
		dir := "/v3.24/main/x86_64/"
		pkg := dir + "km-hello-1.0-r0.apk"
		mirror := "http://" + in.addr + "/" + apkTamperFamily
		upstream := "/" + apkTamperFamily + "/alpine" + pkg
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
		defer in.apk.TamperPackages(apkTamperFamily, false)

		// The index first, as apk asks for it: the mirror then holds the
		// table the package file is verified against (spec §4.4).
		if code, _ := get(dir + "APKINDEX.tar.gz"); code != http.StatusOK {
			t.Fatalf("the index answered %d", code)
		}
		in.apk.TamperPackages(apkTamperFamily, true)
		before := in.apk.Snapshot()
		for i := 1; i <= 2; i++ {
			if code, _ := get(pkg); code != http.StatusBadGateway && code != 0 {
				t.Errorf("fill %d of the altered file answered %d, want 502 or a broken transfer", i, code)
			}
		}
		if n := in.apk.Snapshot().Since(before)[upstream]; n != 2 {
			t.Errorf("the upstream was asked %d times for the altered file, want 2: a refused fill stores nothing", n)
		}

		in.apk.TamperPackages(apkTamperFamily, false)
		code, good := get(pkg)
		if code != http.StatusOK {
			t.Fatalf("the good file answered %d", code)
		}
		in.apk.TamperPackages(apkTamperFamily, true)
		before = in.apk.Snapshot()
		if code, again := get(pkg); code != http.StatusOK || !bytes.Equal(again, good) {
			t.Errorf("with the upstream altered again, the stored copy answered %d, same bytes %v", code, bytes.Equal(again, good))
		}
		if n := in.apk.Snapshot().Since(before)[upstream]; n != 0 {
			t.Errorf("the stored copy went to the upstream %d times", n)
		}
		in.assertMetrics(t, &Row{Assert: Assert{Metrics: []MetricAssert{{
			Name: "kissmirror_hash_mismatch_total", Labels: []string{`repo="` + apkTamperFamily + `"`}, Value: 2,
		}}}})
	})
}
