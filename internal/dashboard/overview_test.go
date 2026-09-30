package dashboard

import (
	"strings"
	"testing"
	"time"

	"github.com/zone33hq/kissmirror/internal/config"
)

// block returns the element that starts with open, up to the first closing
// tag after it, or "" when the page has no such element. The page's
// <details> are never nested, so the first </details> is the right one.
func block(body, open, closing string) string {
	i := strings.Index(body, open)
	if i < 0 {
		return ""
	}
	j := strings.Index(body[i:], closing)
	if j < 0 {
		return body[i:]
	}
	return body[i : i+j+len(closing)]
}

// summaryRow is the summary table's row of one repo, or "".
func summaryRow(body, repo string) string {
	table := block(body, `<table class="overview">`, "</table>")
	for _, row := range strings.Split(table, "<tr")[1:] {
		if strings.Contains(row, `href="#repo-`+repo+`"`) {
			return "<tr" + row
		}
	}
	return ""
}

func idleBlock(body string) string { return block(body, `<details class="fold idle">`, "</details>") }
func availableBlock(body string) string {
	return block(body, `<details class="fold available">`, "</details>")
}

// The page opens with one row per repo (defaults first-run spec §5.1), in
// the order of the configuration, each a link to its card: "is everything
// fine?" without scrolling, whatever the number of repos.
func TestTheSummaryTableHasARowPerRepo(t *testing.T) {
	deps, src := testDeps(t)
	src.snap.Repos[0].LastUsed = testTime.Add(-3 * time.Hour)
	body := render(t, deps).Body.String()

	pypi, tools := summaryRow(body, "pypi"), summaryRow(body, "tools")
	if pypi == "" || tools == "" {
		t.Fatalf("the summary table lacks a repo:\n%s", block(body, `<table class="overview">`, "</table>"))
	}
	if strings.Index(body, `href="#repo-pypi"`) > strings.Index(body, `href="#repo-tools"`) {
		t.Error("the rows are not in the order of the configuration")
	}
	if strings.Index(body, `<table class="overview">`) > strings.Index(body, `<section class="repo" id="repo-pypi">`) {
		t.Error("the summary table is not above the cards")
	}
	for _, id := range []string{`id="repo-pypi"`, `id="repo-tools"`} {
		if !strings.Contains(body, id) {
			t.Errorf("no card carries %s: the row's link leads nowhere", id)
		}
	}
	for _, want := range []string{">pypi<", "pypi.org: breaker open", "4 211", "3.0 GiB", "75.0 %", "3h 0m ago"} {
		if !strings.Contains(pypi, want) {
			t.Errorf("the pypi row lacks %q:\n%s", want, pypi)
		}
	}
	// A bad upstream marks the row, in the card badges' own class.
	if !strings.HasPrefix(pypi, `<tr class="warn">`) || !strings.Contains(pypi, `class="badge warn"`) {
		t.Errorf("the row of a repo whose breaker is open is not marked:\n%s", pypi)
	}
	for _, want := range []string{">raw<", "up: up", "never", "—"} {
		if !strings.Contains(tools, want) {
			t.Errorf("the tools row lacks %q:\n%s", want, tools)
		}
	}
	if strings.Contains(tools, "warn") {
		t.Errorf("the row of a healthy repo is marked:\n%s", tools)
	}
}

// Before the first pass, while the index rebuilds, or until the first pass
// after a rebuild, the last use is not known: "never" would be a claim the
// page cannot make.
func TestTheSummarySaysWhenTheLastUseIsNotKnown(t *testing.T) {
	deps, _ := testDeps(t)
	deps.IndexReady = func() bool { return false }
	row := summaryRow(render(t, deps).Body.String(), "tools")
	if strings.Contains(row, "never") || !strings.Contains(row, "unknown") {
		t.Errorf("the tools row while the index rebuilds:\n%s", row)
	}
	// The rebuild has ended but the last snapshot was built during it: its
	// last uses are all zero until the next pass. The page says what
	// /_status says, which calls nothing idle then.
	deps, src := testDeps(t)
	deps.IndexReady = func() bool { return true }
	src.snap.IndexReady = false
	row = summaryRow(render(t, deps).Body.String(), "tools")
	if strings.Contains(row, "never") || !strings.Contains(row, "unknown") {
		t.Errorf("the tools row after a rebuild, before the next pass:\n%s", row)
	}
}

// A repo gone from the configuration keeps its row, marked as its card is,
// and its card is never folded: its objects take room nobody asked for.
func TestARepoNoLongerConfiguredIsMarkedAndNeverFolded(t *testing.T) {
	deps, src := testDeps(t)
	src.snap.Repos = append(src.snap.Repos, RepoFigures{Repo: "gone", Bytes: 7 << 20, Objects: 12, LastUsed: testTime.Add(-30 * 24 * time.Hour)})
	body := render(t, deps).Body.String()
	row := summaryRow(body, "gone")
	if !strings.HasPrefix(row, `<tr class="warn">`) || !strings.Contains(row, "no longer configured") {
		t.Errorf("the row of an unconfigured repo:\n%s", row)
	}
	if strings.Contains(idleBlock(body), `id="repo-gone"`) || !strings.Contains(body, `id="repo-gone"`) {
		t.Error("the card of an unconfigured repo was folded")
	}
}

// Idle cards move into one closed <details> after the others (defaults
// first-run spec §5.2); their rows stay in the summary table.
func TestIdleReposAreFolded(t *testing.T) {
	day := 24 * time.Hour
	for _, tc := range []struct {
		name     string
		pypiUsed time.Duration // ago
		uptime   time.Duration
		ready    bool
		summary  string // "" when nothing is folded
	}{
		{"a repo unused for 8 days", 8 * day, 90 * time.Minute, true, "1 idle repo: pypi"},
		{"a repo used yesterday", day, 90 * time.Minute, true, ""},
		{"an empty repo in the first week", day, 6 * day, true, ""},
		{"an empty repo after a week", day, 8 * day, true, "1 idle repo: tools"},
		{"both", 8 * day, 8 * day, true, "2 idle repos: pypi, tools"},
		{"the index is rebuilding", 8 * day, 8 * day, false, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			deps, src := testDeps(t)
			src.snap.Repos[0].LastUsed = testTime.Add(-tc.pypiUsed)
			deps.Started = testTime.Add(-tc.uptime)
			deps.IndexReady = func() bool { return tc.ready }
			body := render(t, deps).Body.String()
			folded := idleBlock(body)
			if tc.summary == "" {
				if folded != "" {
					t.Fatalf("something was folded:\n%s", folded)
				}
				return
			}
			if !strings.Contains(folded, "<summary>"+tc.summary+"</summary>") {
				t.Fatalf("the fold does not say %q:\n%s", tc.summary, folded)
			}
			for _, repo := range []string{"pypi", "tools"} {
				inFold := strings.Contains(folded, `id="repo-`+repo+`"`)
				if want := strings.Contains(tc.summary, repo); inFold != want {
					t.Errorf("%s folded: %v, want %v", repo, inFold, want)
				}
				if summaryRow(body, repo) == "" {
					t.Errorf("%s lost its row in the summary table", repo)
				}
			}
			// The cards are folded, not trimmed: the guide is still there.
			if strings.Contains(tc.summary, "pypi") && !strings.Contains(folded, "index-url = http://") {
				t.Error("the folded card lost its content")
			}
			if strings.Contains(body, "No repository is enabled.") {
				t.Error("a page whose repos are all idle says that none is enabled")
			}
			if strings.Contains(folded, "<details open") || strings.Contains(folded, `idle" open`) {
				t.Error("the fold is open")
			}
			fold := strings.Index(body, `<details class="fold idle">`)
			for _, repo := range []string{"pypi", "tools"} {
				if !strings.Contains(tc.summary, repo) && strings.Index(body, `id="repo-`+repo+`"`) > fold {
					t.Errorf("the fold is above the card of %s, which is in use", repo)
				}
			}
		})
	}
}

// catalogue is four built-in repos written by hand: the embedded catalogue is
// the configuration's, and this package's tests do not depend on it.
func catalogue() []config.CatalogueEntry {
	return []config.CatalogueEntry{
		{Name: "pypi", Format: config.FormatPyPI, Note: "the Python Package Index"},
		{Name: "docker", Format: config.FormatOCI, Note: "Docker Hub; the default repo for bare /v2/ paths"},
		{Name: "ghcr", Format: config.FormatOCI, Note: "GitHub Container Registry"},
		{Name: "quay", Format: config.FormatOCI, Note: "Red Hat Quay (quay.io)"},
	}
}

// The built-in repos not listed are at the bottom of the repo section, with
// the line to add (defaults first-run spec §5.3); one listed with enabled:
// false says how to switch it back on instead.
func TestThePageListsTheBuiltinReposNotListed(t *testing.T) {
	deps, _ := testDeps(t)
	deps.Catalogue = catalogue()
	deps.Config.Disabled = []string{"quay"}
	body := render(t, deps).Body.String()
	avail := availableBlock(body)
	if !strings.Contains(avail, "<summary>3 more built-in repos available</summary>") {
		t.Fatalf("the list of built-in repos:\n%s", avail)
	}
	for _, want := range []string{
		">docker<", "Docker Hub; the default repo for bare /v2/ paths", "<code>  docker:</code>",
		">ghcr<", "GitHub Container Registry", "<code>  ghcr:</code>",
		">quay<", "<code>remove enabled: false from repos.quay</code>",
		">oci<",
	} {
		if !strings.Contains(avail, want) {
			t.Errorf("the list lacks %q:\n%s", want, avail)
		}
	}
	if strings.Contains(avail, "<code>  quay:</code>") {
		t.Error("a repo listed with enabled: false is offered as a line to add")
	}
	if strings.Contains(avail, ">pypi<") {
		t.Error("a listed repo is offered as available")
	}
	// No guide link: guides exist for listed repos only.
	if strings.Contains(avail, "/_guides/") {
		t.Errorf("the list links to a guide that does not exist:\n%s", avail)
	}
	if strings.Index(body, `<details class="fold available">`) < strings.LastIndex(body, `id="repo-`) {
		t.Error("the list is not at the bottom of the repo section")
	}
	if strings.Index(body, `<details class="fold available">`) > strings.Index(body, "recent events") {
		t.Error("the list is below the events")
	}
	if strings.Contains(avail, "<details open") || strings.Contains(avail, `available" open`) {
		t.Error("the list is open")
	}
	if strings.Contains(strings.ToLower(body), "<script") {
		t.Error("the page grew a script")
	}
}

// While no oci repo is on, oci.default_repo is unset, and an oci repo other
// than docker does not load without it (defaults first-run spec §2.4): its
// line to add names it too, as `init` writes it, so that the edit the page
// gives is the whole edit. docker needs none: the defaults name it.
func TestTheLineToAddNamesTheDefaultRepo(t *testing.T) {
	deps, _ := testDeps(t)
	deps.Catalogue = catalogue()
	deps.Config.Disabled = []string{"quay"}
	avail := availableBlock(render(t, deps).Body.String())
	for _, want := range []string{
		"<code>  docker:</code></td>",
		"<code>  ghcr:</code> under repos:<br><code>oci: { default_repo: ghcr }</code> at the top level</td>",
		"<code>remove enabled: false from repos.quay</code><br><code>oci: { default_repo: quay }</code> at the top level</td>",
	} {
		if !strings.Contains(avail, want) {
			t.Errorf("no oci repo on: the list lacks %q:\n%s", want, avail)
		}
	}
	// With an oci repo on, default_repo is set and the name alone is the line.
	deps.Config.Repos = append(deps.Config.Repos, &config.Repo{Name: "docker", Format: config.FormatOCI})
	deps.Config.OCI.DefaultRepo = "docker"
	avail = availableBlock(render(t, deps).Body.String())
	if !strings.Contains(avail, "<code>  ghcr:</code></td>") || strings.Contains(avail, "default_repo") {
		t.Errorf("docker on:\n%s", avail)
	}
}

// With no repo active (repos: {}), the page still lists the built-in repos
// with the line to add (defaults first-run spec §5.3): it is where a user who
// emptied the list finds how to turn one on.
func TestTheListIsShownWithNoRepoActive(t *testing.T) {
	deps, src := testDeps(t)
	deps.Catalogue = catalogue()
	deps.Config.Repos = nil
	src.snap.Repos = nil
	avail := availableBlock(render(t, deps).Body.String())
	if !strings.Contains(avail, "<summary>4 more built-in repos available</summary>") {
		t.Fatalf("no repo active: the list of built-in repos:\n%s", avail)
	}
	for _, want := range []string{"<code>  pypi:</code>", "<code>  docker:</code>", "<code>  ghcr:</code>", "<code>  quay:</code>"} {
		if !strings.Contains(avail, want) {
			t.Errorf("no repo active: the list lacks %q:\n%s", want, avail)
		}
	}
}

func TestOneMoreBuiltinRepo(t *testing.T) {
	deps, _ := testDeps(t)
	deps.Catalogue = catalogue()[:2]
	if avail := availableBlock(render(t, deps).Body.String()); !strings.Contains(avail, "<summary>1 more built-in repo available</summary>") {
		t.Errorf("one repo left:\n%s", avail)
	}
}

// Without a catalogue, or with every entry listed, there is no list at all.
func TestNoListWithoutBuiltinReposToOffer(t *testing.T) {
	deps, _ := testDeps(t)
	if avail := availableBlock(render(t, deps).Body.String()); avail != "" {
		t.Errorf("a list without a catalogue:\n%s", avail)
	}
	deps.Catalogue = catalogue()[:1]
	if avail := availableBlock(render(t, deps).Body.String()); avail != "" {
		t.Errorf("a list with every entry listed:\n%s", avail)
	}
}

func TestLastUsed(t *testing.T) {
	for _, tc := range []struct {
		ago  time.Duration
		want string
	}{
		{0, "just now"},
		{-time.Minute, "just now"}, // a clock that stepped back
		{30 * time.Second, "just now"},
		{3 * time.Hour, "3h 0m ago"},
		{8 * 24 * time.Hour, "8d 0h ago"},
	} {
		used := testTime.Add(-tc.ago)
		if got := lastUsedString(&used, true, testTime); got != tc.want {
			t.Errorf("%s ago: %q, want %q", tc.ago, got, tc.want)
		}
	}
	if got := lastUsedString(nil, true, testTime); got != "never" {
		t.Errorf("no objects: %q", got)
	}
	if got := lastUsedString(nil, false, testTime); got != "unknown" {
		t.Errorf("figures not in: %q", got)
	}
}
