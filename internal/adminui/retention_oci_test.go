package adminui

import (
	"net/http"
	"strings"
	"testing"

	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/hosted"
)

// ociRetentionRig is the rig with a hosted oci repo "images" and a plan of
// four units of the image team/app: the tag v1 held, the tag main, a
// manifest untagged for 9 days that its rule deletes, and one an index
// keeps.
func ociRetentionRig(t *testing.T) (*rig, *fakeHosted) {
	t.Helper()
	hexA, hexB := strings.Repeat("a", 64), strings.Repeat("b", 64)
	fh := &fakeHosted{oci: &hosted.RetentionPlan{Repo: "images", At: testTime, Rules: 1, Total: 4, Bytes: 4000, Deletes: 1,
		DeleteBytes: 1000, MaxFraction: 0.5, GC: true,
		Units: []hosted.Decision{
			{Unit: hosted.Unit{Name: "team/app:main", Match: "main", Group: "team/app", Size: 1000, Time: testTime.AddDate(0, 0, -2)},
				Reason: "kept: no rule matches"},
			{Unit: hosted.Unit{Name: "team/app:v1", Match: "v1", Group: "team/app", Size: 1000, Time: testTime.AddDate(0, 0, -40),
				Protected: "hold: release 1"}, Reason: "kept: hold: release 1"},
			{Unit: hosted.Unit{Name: "team/app@sha256:" + hexA, Group: "team/app", Size: 1000, Time: testTime.AddDate(0, 0, -9), Untagged: true},
				Delete: true, Rule: 1, Reason: "delete: rule 1, untagged for 9 days"},
			{Unit: hosted.Unit{Name: "team/app@sha256:" + hexB, Group: "team/app", Size: 1000, Time: testTime.AddDate(0, 0, -9), Untagged: true,
				Protected: "parent index team/app@sha256:" + hexA}, Rule: 1, Reason: "kept: parent index team/app@sha256:" + hexA},
		}},
		ociRun: hosted.RetentionReport{Repo: "images", Units: 4, Deleted: 1, Keys: 2, Bytes: 1000, GC: true, GCBlobs: 3, GCBytes: 3 << 20}}
	g := newRig(t, func(d *Deps) {
		d.Config.Repos = append(d.Config.Repos, &config.Repo{Name: "images", Type: config.TypeHosted, Format: config.FormatOCI, MaxUpload: 1 << 20,
			Retention: []config.RetentionRule{{UntaggedDays: 7}}})
		fh.cfg = d.Config
		d.Hosted = fh
	})
	return g, fh
}

// An oci repo's page (Plan S rulings S6, S12, S13) shows each unit by its
// image and its tag, or its digest cut short with the whole one as its
// title; an untagged manifest's age as how long it has been untagged; what
// keeps a manifest besides a hold; that layers go by the blob collection
// 24 hours after their upload at the earliest, which the plan does not
// preview; a hold or a release per unit, which post the unit's whole name,
// and no form for what the clients do. A pass run from the page says what
// the collection removed.
func TestRetentionPageOfAnOCIRepo(t *testing.T) {
	g, fh := ociRetentionRig(t)
	s, token := g.signIn()
	hexA := strings.Repeat("a", 64)
	body := wantPage(t, g.get(pathRetention+"/images", s), http.StatusOK)
	for _, want := range []string{
		"<th>image</th><th>tag or digest</th>", "<th>kept by</th>",
		`<td class="key">team/app</td><td class="key">main</td>`,
		`<td class="key" title="sha256:` + hexA + `">sha256:aaaaaaaaaaaa...</td>`,
		"<td>untagged 9 days</td>", "<td>2 days</td>",
		`<td class="key">parent index team/app@sha256:` + hexA + `</td>`,
		"1. untagged_days 7", "24 hours after its upload at the earliest", "the plan does not preview it",
		"kissmirror oci delete images &lt;unit&gt;", "crane delete",
		`name="do" value="release"><input type="hidden" name="unit" value="team/app:v1">`,
		`name="do" value="hold"><input type="hidden" name="unit" value="team/app@sha256:` + hexA + `">`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the oci page has no %q:\n%s", want, body)
		}
	}
	for _, not := range []string{"<th>unit</th>", "<th>yank</th>", "<th>dist-tags</th>", `value="delete"`, `value="untag"`} {
		if strings.Contains(body, not) {
			t.Errorf("the oci page has %q:\n%s", not, body)
		}
	}
	// The hold of the tag v1 is the hold column's, not "kept by".
	if strings.Contains(body, `<td class="key">hold: release 1</td>`) {
		t.Errorf("a hold shown as what keeps a unit:\n%s", body)
	}

	w := g.post(pathRetention+"/images", s, form(token, "do", "hold", "unit", "team/app@sha256:"+hexA, "reason", "incident"))
	wantRedirect(t, w, pathRetention+"/images?done=held")
	body = wantPage(t, g.post(pathRetention+"/images", s, form(token, "do", "run")), http.StatusOK)
	if !strings.Contains(body, "The blob collection removed 3 layers (3.0 MiB).") {
		t.Errorf("the run's notice has no collection:\n%s", body)
	}
	fh.ociRun = hosted.RetentionReport{Repo: "images", Units: 4}
	body = wantPage(t, g.post(pathRetention+"/images", s, form(token, "do", "run")), http.StatusOK)
	if !strings.Contains(body, "The blob collection did not run") {
		t.Errorf("the run's notice does not say the collection did not run:\n%s", body)
	}
	want := []string{"root hold images team/app@sha256:" + hexA + " incident", "root run images false", "root run images false"}
	if got := fh.recorded(); strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("calls %q, want %q", got, want)
	}

	// Another format's page has none of the oci columns, and its run says
	// nothing of a collection.
	g2, _ := retentionRig(t, false)
	s2, token2 := g2.signIn()
	if body := wantPage(t, g2.get(pathRetention+"/tools", s2), http.StatusOK); strings.Contains(body, "<th>kept by</th>") || strings.Contains(body, "blob collection") {
		t.Errorf("the raw page has the oci columns:\n%s", body)
	}
	if body := wantPage(t, g2.post(pathRetention+"/tools", s2, form(token2, "do", "run")), http.StatusOK); strings.Contains(body, "blob collection") {
		t.Errorf("the raw run speaks of a collection:\n%s", body)
	}
}
