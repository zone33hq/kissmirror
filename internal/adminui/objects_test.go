package adminui

import (
	"fmt"
	"html"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jonhicks/kissmirror/internal/admin"
)

func TestObjectsListsARepo(t *testing.T) {
	g := newRig(t)
	s, _ := g.signIn()
	body := wantPage(t, g.get("/_admin/objects?repo=pypi&upstream=pypi.org&glob=files/*", s), http.StatusOK)
	for _, want := range []string{
		"files/numpy-2.1.0.tar.gz", "files/numpy-2.0.0.tar.gz", // the rows
		"2.0 MiB", "1.0 MiB", // sizes
		"pypi.org", // the upstream
		testTime.Add(-time.Hour).Format(time.RFC3339), // the last access
		"Purge selected", "Invalidate selected", "Purge everything matching", "Invalidate everything matching",
		`name="sel"`, "from the index",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the objects page does not contain %q", want)
		}
	}
	if strings.Contains(body, "simple/numpy/") || strings.Contains(body, "requests") {
		t.Error("the glob and the upstream were not applied")
	}
	q := g.svc.queries[len(g.svc.queries)-1]
	if q != (admin.ObjectsQuery{Repo: "pypi", Upstream: "pypi.org", Glob: "files/*", Limit: defaultLimit}) {
		t.Errorf("the service was asked %+v", q)
	}
}

// Without a repo there is nothing to list: the page offers the repos.
func TestObjectsWithoutARepoOffersThem(t *testing.T) {
	g := newRig(t)
	s, _ := g.signIn()
	body := wantPage(t, g.get("/_admin/objects", s), http.StatusOK)
	for _, want := range []string{`href="/_admin/objects?repo=pypi"`, `href="/_admin/objects?repo=tools"`} {
		if !strings.Contains(body, want) {
			t.Errorf("the repo picker has no %s", want)
		}
	}
	if len(g.svc.queries) != 0 {
		t.Error("the service was asked for a listing without a repo")
	}
}

// Every list is bounded: 200 rows by default, at most 5000 (§5).
func TestObjectsLimit(t *testing.T) {
	g := newRig(t)
	s, _ := g.signIn()
	wantPage(t, g.get("/_admin/objects?repo=pypi&limit=5000", s), http.StatusOK)
	if q := g.svc.queries[len(g.svc.queries)-1]; q.Limit != 5000 {
		t.Errorf("limit 5000 was asked as %d", q.Limit)
	}
	for _, bad := range []string{"5001", "0", "-1", "all"} {
		body := wantPage(t, g.get("/_admin/objects?repo=pypi&limit="+bad, s), http.StatusBadRequest)
		if !strings.Contains(body, "5000") {
			t.Errorf("limit %s: the page does not say the bound:\n%s", bad, body)
		}
	}
	if n := len(g.svc.queries); n != 1 {
		t.Errorf("an out-of-range limit reached the service (%d queries)", n)
	}
	// A listing that fills its limit says there may be more.
	body := wantPage(t, g.get("/_admin/objects?repo=pypi&limit=2", s), http.StatusOK)
	if !strings.Contains(body, "limit") || !strings.Contains(body, "may be more") {
		t.Errorf("a full page does not say there may be more:\n%s", body)
	}
}

// While the index rebuilds, the page says so and offers the walk (§5).
func TestObjectsWhileTheIndexRebuilds(t *testing.T) {
	g := newRig(t)
	s, _ := g.signIn()
	g.svc.ready = false
	body := wantPage(t, g.get("/_admin/objects?repo=pypi&glob=files/*", s), http.StatusServiceUnavailable)
	if !strings.Contains(body, "rebuilt") {
		t.Errorf("the page does not say the index is being rebuilt:\n%s", body)
	}
	walk := regexp.MustCompile(`href="([^"]*walk=1[^"]*)"`).FindStringSubmatch(body)
	if walk == nil {
		t.Fatalf("no walk offered:\n%s", body)
	}
	u, err := url.Parse(html.UnescapeString(walk[1]))
	if err != nil || u.Path != "/_admin/objects" || u.Query().Get("repo") != "pypi" || u.Query().Get("glob") != "files/*" {
		t.Fatalf("the walk link %q does not repeat the listing", walk[1])
	}
	body = wantPage(t, g.get(u.String(), s), http.StatusOK)
	if !strings.Contains(body, "a walk of the store") || !strings.Contains(body, "files/numpy-2.1.0.tar.gz") {
		t.Errorf("the walked listing:\n%s", body)
	}
	if q := g.svc.queries[len(g.svc.queries)-1]; !q.Walk {
		t.Error("the walk was not asked of the service")
	}
}

// A request the service calls invalid is a 400 with its message, without
// the package's prefix.
func TestObjectsInvalidRequest(t *testing.T) {
	g := newRig(t)
	s, _ := g.signIn()
	body := wantPage(t, g.get("/_admin/objects?repo=pypi&glob=[", s), http.StatusBadRequest)
	if !strings.Contains(body, "glob &#34;[&#34; is malformed") || strings.Contains(body, "admin: invalid request") {
		t.Errorf("the service's message:\n%s", body)
	}
}

// A key is upstream data: it is escaped like anything else.
func TestObjectsEscapeWhatTheyShow(t *testing.T) {
	g := newRig(t)
	g.svc.objects = append(g.svc.objects, admin.Object{Repo: "tools", Upstream: "up", Key: `bin/<script>alert(1)</script>`, Kind: "file"})
	s, _ := g.signIn()
	body := wantPage(t, g.get("/_admin/objects?repo=tools", s), http.StatusOK)
	if !strings.Contains(body, "&lt;script&gt;") {
		t.Errorf("the key is missing or unescaped:\n%s", body)
	}
}

func TestSearchAcrossRepos(t *testing.T) {
	g := newRig(t)
	s, _ := g.signIn()
	body := wantPage(t, g.get("/_admin/search", s), http.StatusOK)
	if !strings.Contains(body, `name="q"`) || len(g.svc.searches) != 0 {
		t.Error("the empty search page is not a form alone")
	}
	body = wantPage(t, g.get("/_admin/search?q=numpy", s), http.StatusOK)
	for _, want := range []string{"files/numpy-2.1.0.tar.gz", "simple/numpy/", "Purge selected", "Invalidate everything matching"} {
		if !strings.Contains(body, want) {
			t.Errorf("the search page does not contain %q", want)
		}
	}
	if strings.Contains(body, "requests-2.32.0") {
		t.Error("the search shows what it does not match")
	}
	g.svc.ready = false
	body = wantPage(t, g.get("/_admin/search?q=numpy", s), http.StatusServiceUnavailable)
	if !strings.Contains(body, "walk=1") {
		t.Errorf("the search offers no walk while the index rebuilds:\n%s", body)
	}
}

// selection is the checkbox values of the objects a test picks off a page.
func selection(t *testing.T, body string, keys ...string) []string {
	t.Helper()
	var out []string
	for _, m := range regexp.MustCompile(`name="sel" value="([^"]+)"`).FindAllStringSubmatch(body, -1) {
		v := html.UnescapeString(m[1])
		q, err := url.ParseQuery(v)
		if err != nil {
			t.Fatalf("checkbox value %q: %v", v, err)
		}
		if slices.Contains(keys, q.Get("key")) {
			out = append(out, v)
		}
	}
	if len(out) != len(keys) {
		t.Fatalf("found %d of the checkboxes of %v", len(out), keys)
	}
	return out
}

// hiddenForm is the form of the confirmation page, as the browser would
// submit it with its Confirm button.
func hiddenForm(t *testing.T, body string) url.Values {
	t.Helper()
	out := url.Values{}
	for _, m := range regexp.MustCompile(`<input type="hidden" name="([^"]+)" value="([^"]*)">`).FindAllStringSubmatch(body, -1) {
		out.Add(m[1], html.UnescapeString(m[2]))
	}
	if out.Get("step") != "perform" {
		t.Fatalf("the confirmation page has no Confirm form:\n%s", body)
	}
	return out
}

// The two-step flow for a selection: the list posts to the confirmation, the
// confirmation shows the action, the repo, the keys and the count, and only
// its Confirm performs (§5).
func TestConfirmPurgeASelection(t *testing.T) {
	g := newRig(t)
	s, token := g.signIn()
	list := wantPage(t, g.get("/_admin/objects?repo=pypi", s), http.StatusOK)
	sel := selection(t, list, "files/numpy-2.0.0.tar.gz", "files/requests-2.32.0.whl")

	body := wantPage(t, g.post("/_admin/confirm", s, url.Values{
		"csrf": {token}, "do": {"purge-selected"}, "from": {"objects"}, "repo": {"pypi"}, "sel": sel,
	}), http.StatusOK)
	for _, want := range []string{"Purge", "2 objects", "pypi", "files/numpy-2.0.0.tar.gz", "files/requests-2.32.0.whl", "1.1 MiB", ">Confirm<", ">Back<"} {
		if !strings.Contains(body, want) {
			t.Errorf("the confirmation page does not contain %q:\n%s", want, body)
		}
	}
	if len(g.svc.purges) != 0 {
		t.Fatal("the confirmation page purged before Confirm")
	}

	form := hiddenForm(t, body)
	res := wantPage(t, g.post("/_admin/confirm", s, form), http.StatusOK)
	// One request per (repo, upstream): the two keys live under two
	// upstreams, and a key is named exactly within its own.
	want := []admin.PurgeRequest{
		{Repo: "pypi", Upstream: "pypi.org", Keys: []string{"files/numpy-2.0.0.tar.gz"}},
		{Repo: "pypi", Upstream: "mirror", Keys: []string{"files/requests-2.32.0.whl"}},
	}
	if fmt.Sprint(g.svc.purges) != fmt.Sprint(want) {
		t.Errorf("purges %+v, want %+v", g.svc.purges, want)
	}
	if !strings.Contains(res, "Deleted 2 objects") {
		t.Errorf("the result page:\n%s", res)
	}
}

// An object that went between the listing and the Confirm is reported as
// skipped, not as a failure: the selection asked for it to be gone.
func TestConfirmReportsSkippedObjects(t *testing.T) {
	g := newRig(t)
	s, token := g.signIn()
	sel := selection(t, g.get("/_admin/objects?repo=pypi", s).Body.String(), "files/numpy-2.0.0.tar.gz", "files/numpy-2.1.0.tar.gz")
	body := g.post("/_admin/confirm", s, url.Values{"csrf": {token}, "do": {"purge-selected"}, "from": {"objects"}, "repo": {"pypi"}, "sel": sel}).Body.String()
	form := hiddenForm(t, body)
	g.svc.objects = slices.DeleteFunc(g.svc.objects, func(o admin.Object) bool { return o.Key == "files/numpy-2.0.0.tar.gz" })
	res := wantPage(t, g.post("/_admin/confirm", s, form), http.StatusOK)
	if !strings.Contains(res, "Deleted 1 object") || !strings.Contains(res, "1 skipped") {
		t.Errorf("the result page:\n%s", res)
	}
}

// A glob: the confirmation shows the count the service reports and the
// bytes, and Confirm sends the glob, not a list of keys.
func TestConfirmPurgeAGlob(t *testing.T) {
	g := newRig(t)
	s, token := g.signIn()
	body := wantPage(t, g.post("/_admin/confirm", s, url.Values{
		"csrf": {token}, "do": {"purge-matching"}, "from": {"objects"}, "repo": {"pypi"}, "upstream": {"pypi.org"}, "glob": {"files/*"},
	}), http.StatusOK)
	for _, want := range []string{"files/*", "pypi.org", "2 objects", "3.0 MiB"} {
		if !strings.Contains(body, want) {
			t.Errorf("the confirmation page does not contain %q:\n%s", want, body)
		}
	}
	if q := g.svc.queries[len(g.svc.queries)-1]; q.Limit != countCap || q.Glob != "files/*" || q.Upstream != "pypi.org" {
		t.Errorf("the count was asked as %+v", q)
	}
	wantPage(t, g.post("/_admin/confirm", s, hiddenForm(t, body)), http.StatusOK)
	want := admin.PurgeRequest{Repo: "pypi", Upstream: "pypi.org", Glob: "files/*"}
	if len(g.svc.purges) != 1 || fmt.Sprint(g.svc.purges[0]) != fmt.Sprint(want) {
		t.Errorf("purges %+v, want %+v", g.svc.purges, want)
	}
}

// No glob is the whole repo, which is spelled out on the page and sent as
// "all", never as an empty pattern (the API's rule).
func TestConfirmPurgeAWholeRepo(t *testing.T) {
	g := newRig(t)
	s, token := g.signIn()
	body := wantPage(t, g.post("/_admin/confirm", s, url.Values{
		"csrf": {token}, "do": {"purge-matching"}, "from": {"objects"}, "repo": {"pypi"},
	}), http.StatusOK)
	if !strings.Contains(body, "every object of repo") || !strings.Contains(body, "4 objects") {
		t.Errorf("the whole-repo confirmation:\n%s", body)
	}
	res := wantPage(t, g.post("/_admin/confirm", s, hiddenForm(t, body)), http.StatusOK)
	want := admin.PurgeRequest{Repo: "pypi", All: true}
	if len(g.svc.purges) != 1 || fmt.Sprint(g.svc.purges[0]) != fmt.Sprint(want) {
		t.Errorf("purges %+v, want %+v", g.svc.purges, want)
	}
	if !strings.Contains(res, "Deleted 4 objects") {
		t.Errorf("the result page:\n%s", res)
	}
}

// The count is bounded like every listing: past 5000 the page says "5000 or
// more" and does not pretend to know the bytes.
func TestConfirmCountIsCapped(t *testing.T) {
	g := newRig(t)
	for i := range countCap + 1 {
		g.svc.objects = append(g.svc.objects, admin.Object{Repo: "tools", Upstream: "up", Key: fmt.Sprintf("bulk/%05d", i), Size: 1})
	}
	s, token := g.signIn()
	body := wantPage(t, g.post("/_admin/confirm", s, url.Values{
		"csrf": {token}, "do": {"invalidate-matching"}, "from": {"objects"}, "repo": {"tools"}, "glob": {"bulk/*"},
	}), http.StatusOK)
	if !strings.Contains(body, "5000 or more objects") {
		t.Errorf("a capped count:\n%s", body)
	}
	wantPage(t, g.post("/_admin/confirm", s, hiddenForm(t, body)), http.StatusOK)
	want := admin.InvalidateRequest{Repo: "tools", Glob: "bulk/*"}
	if len(g.svc.invalidates) != 1 || fmt.Sprint(g.svc.invalidates[0]) != fmt.Sprint(want) {
		t.Errorf("invalidates %+v, want %+v", g.svc.invalidates, want)
	}
}

func TestConfirmInvalidateASelection(t *testing.T) {
	g := newRig(t)
	s, token := g.signIn()
	sel := selection(t, g.get("/_admin/objects?repo=tools", s).Body.String(), "bin/tool-1.0")
	body := wantPage(t, g.post("/_admin/confirm", s, url.Values{
		"csrf": {token}, "do": {"invalidate-selected"}, "from": {"objects"}, "repo": {"tools"}, "sel": sel,
	}), http.StatusOK)
	if !strings.Contains(body, "Invalidate") || !strings.Contains(body, "1 object") {
		t.Errorf("the confirmation page:\n%s", body)
	}
	res := wantPage(t, g.post("/_admin/confirm", s, hiddenForm(t, body)), http.StatusOK)
	want := admin.InvalidateRequest{Repo: "tools", Upstream: "up", Keys: []string{"bin/tool-1.0"}}
	if len(g.svc.invalidates) != 1 || fmt.Sprint(g.svc.invalidates[0]) != fmt.Sprint(want) {
		t.Errorf("invalidates %+v, want %+v", g.svc.invalidates, want)
	}
	if !strings.Contains(res, "Invalidated 1 object") {
		t.Errorf("the result page:\n%s", res)
	}
}

// "Everything matching" a search is not a glob: the confirmation turns the
// search's matches into a selection, so that Confirm acts on exactly what
// the page showed.
func TestConfirmEverythingASearchMatches(t *testing.T) {
	g := newRig(t)
	s, token := g.signIn()
	body := wantPage(t, g.post("/_admin/confirm", s, url.Values{
		"csrf": {token}, "do": {"purge-matching"}, "from": {"search"}, "q": {"numpy"},
	}), http.StatusOK)
	if !strings.Contains(body, "3 objects") || !strings.Contains(body, "numpy") {
		t.Errorf("the confirmation page:\n%s", body)
	}
	form := hiddenForm(t, body)
	if len(form["sel"]) != 3 {
		t.Fatalf("the confirmation carries %d keys, want the 3 matches", len(form["sel"]))
	}
	wantPage(t, g.post("/_admin/confirm", s, form), http.StatusOK)
	want := []admin.PurgeRequest{{Repo: "pypi", Upstream: "pypi.org", Keys: []string{"files/numpy-2.1.0.tar.gz", "files/numpy-2.0.0.tar.gz", "simple/numpy/"}}}
	if fmt.Sprint(g.svc.purges) != fmt.Sprint(want) {
		t.Errorf("purges %+v, want %+v", g.svc.purges, want)
	}
}

func TestConfirmWithNothingSelected(t *testing.T) {
	g := newRig(t)
	s, token := g.signIn()
	body := wantPage(t, g.post("/_admin/confirm", s, url.Values{
		"csrf": {token}, "do": {"purge-selected"}, "from": {"objects"}, "repo": {"pypi"},
	}), http.StatusBadRequest)
	if !strings.Contains(body, "Nothing was selected") {
		t.Errorf("an empty selection:\n%s", body)
	}
	for _, bad := range []url.Values{
		{"do": {"format-disk"}, "from": {"objects"}, "repo": {"pypi"}},
		{"do": {"purge-matching"}, "from": {"objects"}},
		{"do": {"purge-selected"}, "from": {"objects"}, "repo": {"pypi"}, "sel": {"%zz"}},
	} {
		bad.Set("csrf", token)
		wantPage(t, g.post("/_admin/confirm", s, bad), http.StatusBadRequest)
	}
	if len(g.svc.purges) != 0 {
		t.Error("an invalid confirmation reached the service")
	}
}

// A selection is bounded like the listings it comes from.
func TestConfirmSelectionIsBounded(t *testing.T) {
	g := newRig(t)
	s, token := g.signIn()
	form := url.Values{"csrf": {token}, "do": {"purge-selected"}, "from": {"objects"}, "repo": {"tools"}}
	for i := range countCap + 1 {
		form.Add("sel", url.Values{"repo": {"tools"}, "upstream": {"up"}, "key": {fmt.Sprintf("k%d", i)}}.Encode())
	}
	body := wantPage(t, g.post("/_admin/confirm", s, form), http.StatusBadRequest)
	if !strings.Contains(body, "5000") {
		t.Errorf("an oversized selection:\n%s", body)
	}
}

// A purge that stops half way says how much is already gone and why it
// stopped, as the API does (§5).
func TestConfirmPartialPurge(t *testing.T) {
	g := newRig(t)
	g.svc.purgeFailAfter = 1
	s, token := g.signIn()
	body := g.post("/_admin/confirm", s, url.Values{"csrf": {token}, "do": {"purge-matching"}, "from": {"objects"}, "repo": {"pypi"}, "glob": {"files/*"}}).Body.String()
	res := wantPage(t, g.post("/_admin/confirm", s, hiddenForm(t, body)), http.StatusInternalServerError)
	for _, want := range []string{"Deleted 1 object", "stopped", "disk on fire"} {
		if !strings.Contains(res, want) {
			t.Errorf("the partial result does not contain %q:\n%s", want, res)
		}
	}
}

// The index can start rebuilding between the confirmation and Confirm: the
// action is refused with the page that says so, and that page offers the
// same action over a walk of the store (§5), counted again before Confirm.
func TestConfirmWhileTheIndexRebuilds(t *testing.T) {
	g := newRig(t)
	s, token := g.signIn()
	ask := url.Values{"csrf": {token}, "do": {"purge-matching"}, "from": {"objects"}, "repo": {"pypi"}, "glob": {"files/*"}}
	body := g.post("/_admin/confirm", s, ask).Body.String()
	g.svc.ready = false
	res := wantPage(t, g.post("/_admin/confirm", s, hiddenForm(t, body)), http.StatusServiceUnavailable)
	if !strings.Contains(res, "rebuilt") {
		t.Errorf("the refusal:\n%s", res)
	}
	if len(g.svc.purges) != 1 || g.svc.purges[0].Walk {
		t.Fatalf("purges %+v, want one over the index", g.svc.purges)
	}

	// The count asked while it rebuilds says so too, and offers the walk.
	res = wantPage(t, g.post("/_admin/confirm", s, ask), http.StatusServiceUnavailable)
	walk := walkForm(t, res)
	if walk.Get("walk") != "1" || walk.Get("glob") != "files/*" || walk.Get("step") != "" {
		t.Fatalf("the walk offer posts %v", walk)
	}
	body = wantPage(t, g.post("/_admin/confirm", s, walk), http.StatusOK)
	if !strings.Contains(body, "a walk of the store") || !strings.Contains(body, "3 objects") {
		t.Errorf("the walked confirmation:\n%s", body)
	}
	if q := g.svc.queries[len(g.svc.queries)-1]; !q.Walk {
		t.Error("the count did not walk the store")
	}
	wantPage(t, g.post("/_admin/confirm", s, hiddenForm(t, body)), http.StatusOK)
	want := admin.PurgeRequest{Repo: "pypi", Glob: "files/*", Walk: true}
	if len(g.svc.purges) != 2 || fmt.Sprint(g.svc.purges[1]) != fmt.Sprint(want) {
		t.Errorf("purges %+v, want %+v last", g.svc.purges, want)
	}
}

// A selection made from a walked listing is purged over a walk too.
func TestConfirmASelectionFromAWalk(t *testing.T) {
	g := newRig(t)
	g.svc.ready = false
	s, token := g.signIn()
	list := wantPage(t, g.get("/_admin/objects?repo=tools&walk=1", s), http.StatusOK)
	if !strings.Contains(list, `<input type="hidden" name="walk" value="1">`) {
		t.Fatalf("the walked listing's actions do not carry the walk:\n%s", list)
	}
	body := wantPage(t, g.post("/_admin/confirm", s, url.Values{
		"csrf": {token}, "do": {"purge-selected"}, "from": {"objects"}, "repo": {"tools"}, "walk": {"1"},
		"sel": selection(t, list, "bin/tool-1.0"),
	}), http.StatusOK)
	wantPage(t, g.post("/_admin/confirm", s, hiddenForm(t, body)), http.StatusOK)
	want := admin.PurgeRequest{Repo: "tools", Upstream: "up", Keys: []string{"bin/tool-1.0"}, Walk: true}
	if len(g.svc.purges) != 1 || fmt.Sprint(g.svc.purges[0]) != fmt.Sprint(want) {
		t.Errorf("purges %+v, want %+v", g.svc.purges, want)
	}
}

// walkForm is the not-ready page's form, as the browser would post it.
func walkForm(t *testing.T, body string) url.Values {
	t.Helper()
	i := strings.Index(body, `action="/_admin/confirm"`)
	if i < 0 {
		t.Fatalf("no walk offered:\n%s", body)
	}
	out := url.Values{}
	for _, m := range regexp.MustCompile(`<input type="hidden" name="([^"]+)" value="([^"]*)">`).FindAllStringSubmatch(body[i:], -1) {
		out.Add(m[1], html.UnescapeString(m[2]))
	}
	return out
}
