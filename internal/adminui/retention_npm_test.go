package adminui

import (
	"net/http"
	"strings"
	"testing"

	"github.com/zone33hq/kissmirror/internal/config"
	"github.com/zone33hq/kissmirror/internal/hosted"
	"github.com/zone33hq/kissmirror/internal/store"
)

// npmRetentionRig is the rig with a hosted npm repo "js" and a plan of three
// versions: @corp/lib@1.0.0 held with the dist-tags latest and next on it,
// @corp/lib@1.1.0 deprecated, demo@0.1.0 kept by its dist-tag latest.
func npmRetentionRig(t *testing.T) (*rig, *fakeHosted) {
	t.Helper()
	fh := &fakeHosted{npm: &hosted.RetentionPlan{Repo: "js", At: testTime, Total: 3, Bytes: 3000, MaxFraction: 0.5,
		Units: []hosted.Decision{
			{Unit: hosted.Unit{Name: "@corp/lib@1.0.0", Match: "1.0.0", Group: "@corp/lib", Size: 1000, Time: testTime.AddDate(0, 0, -3),
				Protected: "hold: legal", Tags: []string{"latest", "next"}}, Reason: "kept: hold: legal"},
			{Unit: hosted.Unit{Name: "@corp/lib@1.1.0", Match: "1.1.0", Group: "@corp/lib", Size: 1000, Time: testTime.AddDate(0, 0, -2),
				State: store.StateDeprecated, StateReason: "use 2.x: <CVE-2026-1>"}, Reason: "kept: no rule matches"},
			{Unit: hosted.Unit{Name: "demo@0.1.0", Match: "0.1.0", Group: "demo", Size: 1000, Time: testTime.AddDate(0, 0, -1),
				Protected: "dist-tag: latest", Tags: []string{"latest"}}, Reason: "kept: dist-tag: latest"},
		}}}
	g := newRig(t, func(d *Deps) {
		d.Config.Repos = append(d.Config.Repos, &config.Repo{Name: "js", Type: config.TypeHosted, Format: config.FormatNPM, MaxUpload: 1 << 20})
		fh.cfg = d.Config
		d.Hosted = fh
	})
	return g, fh
}

// An npm repo's page (Plan R rulings R10, R13) shows each version as
// <package>@<version> with its dist-tags, latest first, even when a hold is
// what keeps it, and its deprecation with the message, escaped; it has a
// hold or a release per version, which post the unit as it is named, and no
// yank, unyank or deprecate form: a deprecation and the dist-tags are the
// clients' (npm deprecate, npm dist-tag), which the page says.
func TestRetentionPageOfAnNPMRepo(t *testing.T) {
	g, fh := npmRetentionRig(t)
	s, token := g.signIn()
	body := wantPage(t, g.get(pathRetention+"/js", s), http.StatusOK)
	for _, want := range []string{
		"<th>dist-tags</th>", "<th>deprecated</th>",
		`<td class="key">@corp/lib@1.0.0</td>`, "<td>latest, next</td>", "<td>latest</td>",
		"use 2.x: &lt;CVE-2026-1&gt;", "kept: dist-tag: latest",
		`name="do" value="release"><input type="hidden" name="unit" value="@corp/lib@1.0.0">`,
		`name="do" value="hold"><input type="hidden" name="unit" value="demo@0.1.0">`,
		"npm deprecate", "npm dist-tag",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the npm page has no %q:\n%s", want, body)
		}
	}
	for _, not := range []string{"<th>yank</th>", `value="yank"`, `value="unyank"`, `value="deprecate"`} {
		if strings.Contains(body, not) {
			t.Errorf("the npm page has %q:\n%s", not, body)
		}
	}

	w := g.post(pathRetention+"/js", s, form(token, "do", "hold", "unit", "@corp/lib@1.1.0", "reason", "audit"))
	wantRedirect(t, w, pathRetention+"/js?done=held")
	w = g.post(pathRetention+"/js", s, form(token, "do", "release", "unit", "@corp/lib@1.0.0"))
	wantRedirect(t, w, pathRetention+"/js?done=released")
	want := []string{"root hold js @corp/lib@1.1.0 audit", "root release js @corp/lib@1.0.0"}
	if got := fh.recorded(); strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("calls %q, want %q", got, want)
	}

	// The raw repo's page has neither column.
	g2, _ := retentionRig(t, false)
	s2, _ := g2.signIn()
	if body := wantPage(t, g2.get(pathRetention+"/tools", s2), http.StatusOK); strings.Contains(body, "<th>dist-tags</th>") || strings.Contains(body, "<th>deprecated</th>") {
		t.Errorf("the raw page has the npm columns:\n%s", body)
	}
}
