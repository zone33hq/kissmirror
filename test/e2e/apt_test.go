//go:build e2e

package e2e

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zone33hq/kissmirror/test/e2e/fixture"
)

// The apt rows of apt spec §9.3. Each row has a repo of its own, named by
// `repo:` (the family by default), with the preset `apt_preset:` names and
// that preset's URL pointed at the row's family on the apt fixture: the
// guides are rendered for the real host (deb.debian.org, archive.ubuntu.com,
// download.docker.com...), so the sed of a distribution guide is under test,
// and a row counts only what its own client made the fixture serve.
//
// A row writes a sources file that names the real host with the suite
// kmtest and `Signed-By` the fixture's key, which the harness puts at
// aptKeyFile, then runs the guide's snippets verbatim. A third-party guide
// takes its suite from /etc/os-release, so its rows switch the suite to
// kmtest after the snippet.

// aptKeyFile is where the prelude of an apt row puts the fixture archive's
// public key, ASCII-armored: what the rows' own sources files name in
// Signed-By.
const aptKeyFile = "/etc/apt/keyrings/km-test.asc"

// aptDefaultTTL keeps an apt row's release files fresh for the length of a
// row, like the other formats' pages: only the push row revalidates.
const aptDefaultTTL = "10m"

func (r *Row) normaliseAPT() error {
	if r.Registry != "" || len(r.SnippetRepos) > 0 || r.MoveTag != nil {
		return fmt.Errorf("registry, snippet_repos and move_tag are for oci rows")
	}
	if !slices.Contains(fixture.APTPresets(), r.APTPreset) {
		return fmt.Errorf("apt_preset %q is not one of %v", r.APTPreset, fixture.APTPresets())
	}
	if r.Repo == "" {
		r.Repo = r.Family
	}
	if r.APTTTL == "" {
		r.APTTTL = aptDefaultTTL
	}
	if _, err := time.ParseDuration(r.APTTTL); err != nil {
		return fmt.Errorf("apt_ttl: %w", err)
	}
	switch r.APTGeneration {
	case "", fixture.APTGen1, fixture.APTGen2:
	default:
		return fmt.Errorf("apt_generation %q is not %s or %s", r.APTGeneration, fixture.APTGen1, fixture.APTGen2)
	}
	if r.APTGeneration != "" && r.Runs < 2 {
		return fmt.Errorf("apt_generation moves the archive after the first run: the row needs runs: 2 or more")
	}
	return nil
}

// aptRows are the apt rows of the matrix, and aptFamilies their families.
func aptRows(m *Matrix) []*Row {
	var out []*Row
	for _, r := range m.Rows {
		if r.Format == "apt" {
			out = append(out, r)
		}
	}
	return out
}

func aptFamilies(rows []*Row) []string {
	var out []string
	for _, r := range rows {
		if !slices.Contains(out, r.Family) {
			out = append(out, r.Family)
		}
	}
	return out
}

// aptConfig is the repos: entries of the apt rows, appended to the
// instance's configuration: one repo per row, each with its preset pointed
// at the row's family on the fixture. Every apt repo is listed here
// explicitly: none is built in.
func (in *instance) aptConfig() string {
	var b strings.Builder
	for _, r := range in.aptRows {
		fmt.Fprintf(&b, "  %s:\n    format: apt\n    upstreams:\n      - preset: %s\n        url: %q\n        ttl: %s\n",
			r.Repo, r.APTPreset, in.apt.UpstreamURL(r.Family, r.APTPreset), r.APTTTL)
	}
	return b.String()
}

// aptPush is the archive push of the apt-push row: the family moves to the
// row's generation, every layout at once. The row's repo has a ttl of 0s,
// so the next apt-get update revalidates InRelease and sees it.
func (in *instance) aptPush(t *testing.T, r *Row) {
	t.Helper()
	if err := in.apt.SetGeneration(r.Family, r.APTGeneration); err != nil {
		t.Fatal(err)
	}
	t.Logf("the apt fixture moved %s to %s: an archive push", r.Family, r.APTGeneration)
}

// aptPrelude puts the fixture archive's key where the rows' sources files
// name it.
func aptPrelude(b *strings.Builder) {
	fmt.Fprintf(b, "mkdir -p %s\n", aptKeyFile[:strings.LastIndexByte(aptKeyFile, '/')])
	heredoc(b, aptKeyFile, string(fixture.APTKey()))
	fmt.Fprintf(b, "chmod a+r %s\n", aptKeyFile)
}

// assertAPT checks what an apt row made the fixture serve (acceptance
// criterion 1: the second install fetched no package file).
func assertAPT(t *testing.T, r *Row, first, last, total fixture.Counts) {
	t.Helper()
	for _, msg := range r.Assert.Fixture.APTExpect.Check(r.Family, first, last, total) {
		t.Error(msg)
	}
}

// insertAfterFrom puts a build row's own lines after the first FROM line of
// the snippet's Dockerfile.
func insertAfterFrom(t *testing.T, dockerfile, lines string) string {
	t.Helper()
	if lines == "" {
		return dockerfile
	}
	var out []string
	done := false
	for _, l := range strings.Split(dockerfile, "\n") {
		out = append(out, l)
		if !done && strings.HasPrefix(strings.ToUpper(strings.TrimSpace(l)), "FROM ") {
			out = append(out, strings.TrimRight(lines, "\n"))
			done = true
		}
	}
	if !done {
		t.Fatal("the Dockerfile snippet has no FROM line to insert after")
	}
	return strings.Join(out, "\n")
}
