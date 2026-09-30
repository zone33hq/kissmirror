package guides

import (
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"github.com/zone33hq/kissmirror/internal/config"
)

// fakeTemplate is a guide written by hand: the guides package cannot import a
// format (a format imports it), so its tests bring their own.
type fakeTemplate struct {
	env, title string
	body       string
	fail       bool
}

func (f fakeTemplate) Env() string   { return f.env }
func (f fakeTemplate) Title() string { return f.title }

func (f fakeTemplate) Render(d Data) (Guide, error) {
	if f.fail {
		return Guide{}, errBroken
	}
	return Guide{
		Purpose:  "Point " + f.env + " at " + d.Host + ".",
		Snippets: []Snippet{{ID: f.env + ".conf", Title: "Configuration", Lang: "ini", Body: f.body + "\nindex = " + d.Host + "/" + d.Repo.Name}},
		Check:    "curl -sI " + d.Host + "/" + d.Repo.Name + "/",
		Pitfalls: []string{"one pitfall <with markup>"},
	}, nil
}

var errBroken = &brokenError{}

type brokenError struct{}

func (*brokenError) Error() string { return "broken" }

func testRig(t *testing.T) (http.Handler, *config.Config) {
	t.Helper()
	cfg := &config.Config{Repos: []*config.Repo{
		{Name: "pkgs", Format: config.FormatRaw, Upstreams: []*config.Upstream{{Name: "up", URL: "https://up.example/"}}},
		{Name: "tools", Format: config.FormatRaw},
	}}
	// httptest.NewRequest connects from 192.0.2.1, so the rig trusts it: the
	// forwarding tests below are about a proxy the operator named.
	if err := cfg.SetTrustedProxies([]string{"192.0.2.1"}); err != nil {
		t.Fatal(err)
	}
	reg := New()
	reg.Add(config.FormatRaw, fakeTemplate{env: "curl", title: "curl", body: "# <b>not markup</b>"})
	reg.Add(config.FormatRaw, fakeTemplate{env: "wget", title: "wget", body: "# wget"})
	return Handler(reg, cfg, nil), cfg
}

func get(t *testing.T, h http.Handler, path string, header ...string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(http.MethodGet, path, nil)
	for i := 0; i+1 < len(header); i += 2 {
		r.Header.Set(header[i], header[i+1])
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func TestIndexListsEveryGuide(t *testing.T) {
	h, _ := testRig(t)
	w := get(t, h, Path)
	if w.Code != http.StatusOK {
		t.Fatalf("status %d", w.Code)
	}
	if ct := w.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/html") {
		t.Errorf("content type %q", ct)
	}
	body := w.Body.String()
	for _, want := range []string{`href="/_guides/pkgs/curl"`, `href="/_guides/pkgs/wget"`, `href="/_guides/tools/curl"`, "client-config"} {
		if !strings.Contains(body, want) {
			t.Errorf("the index does not contain %q", want)
		}
	}
}

// Nothing is fetched from anywhere: the guides work in an air gap (§11.7).
func TestPagesLoadNothingExternal(t *testing.T) {
	h, _ := testRig(t)
	external := regexp.MustCompile(`(?i)(src|href)\s*=\s*"[a-z]+:`)
	for _, path := range []string{Path, Path + "pkgs/curl"} {
		w := get(t, h, path)
		if w.Code != http.StatusOK {
			t.Fatalf("%s: status %d", path, w.Code)
		}
		if m := external.FindString(w.Body.String()); m != "" {
			t.Errorf("%s loads something external: %q", path, m)
		}
		if csp := w.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "default-src 'none'") {
			t.Errorf("%s: policy %q", path, csp)
		}
	}
}

func TestGuidePage(t *testing.T) {
	h, _ := testRig(t)
	w := get(t, h, Path+"pkgs/curl")
	if w.Code != http.StatusOK {
		t.Fatalf("status %d", w.Code)
	}
	body := w.Body.String()
	// The snippet is rendered for the host the client used.
	if !strings.Contains(body, "index = http://example.com/pkgs") {
		t.Errorf("the snippet is not rendered for this instance:\n%s", body)
	}
	// A snippet is text, never markup.
	if strings.Contains(body, "<b>not markup</b>") {
		t.Error("a snippet body must be escaped")
	}
	if !strings.Contains(body, "&lt;b&gt;not markup&lt;/b&gt;") {
		t.Errorf("the escaped snippet is missing:\n%s", body)
	}
	// Without script the plain <pre> stays selectable, so the buttons are
	// hidden until the inline script shows them.
	if !strings.Contains(body, `class="copy"`) || !strings.Contains(body, "hidden>") {
		t.Error("the copy buttons must be there and start hidden")
	}
	if !strings.Contains(body, "navigator.clipboard") {
		t.Error("the inline copy script is missing")
	}
	if !strings.Contains(body, `href="/_guides/"`) {
		t.Error("a guide links back to the index")
	}
}

// A reverse proxy in front decides what the client sees (§11.7).
func TestGuideUsesTheForwardedHost(t *testing.T) {
	h, _ := testRig(t)
	w := get(t, h, Path+"pkgs/curl", "X-Forwarded-Host", "mirror.corp", "X-Forwarded-Proto", "https")
	if !strings.Contains(w.Body.String(), "index = https://mirror.corp/pkgs") {
		t.Errorf("the forwarded host is not used:\n%s", w.Body.String())
	}
}

// A trusted proxy can still pass a client's header on, so a value that is not
// a host[:port] is ignored and the guide keeps rendering the request's own
// Host. A junk header must never end up in a `trusted-host` line or in a
// command a user copies.
func TestGuideIgnoresAJunkForwardedHost(t *testing.T) {
	h, _ := testRig(t)
	for _, bad := range []string{
		"x; curl http://evil/", "mirror.corp/../evil", "mirror corp", `mirror"corp`, "",
		"mirror.corp\nX-Other: 1", strings.Repeat("a", 300),
	} {
		w := get(t, h, Path+"pkgs/curl", "X-Forwarded-Host", bad)
		body := w.Body.String()
		if !strings.Contains(body, "index = http://example.com/pkgs") {
			t.Errorf("X-Forwarded-Host %q was not ignored:\n%s", bad, body)
		}
	}
	// A host name, an IP literal and a port are all still accepted.
	for _, good := range []string{"mirror.corp", "mirror.corp:8080", "10.0.0.1:8080", "[2001:db8::1]:8080"} {
		w := get(t, h, Path+"pkgs/curl", "X-Forwarded-Host", good)
		if !strings.Contains(w.Body.String(), "index = http://"+good+"/pkgs") {
			t.Errorf("X-Forwarded-Host %q was refused:\n%s", good, w.Body.String())
		}
	}
}

// Without trusted_proxies nobody is a proxy: an anonymous client cannot make
// an instance print somebody else's URLs in the snippets a whole organisation
// copies (spec §11.5, recorded for Plan D by Plan C).
func TestGuideIgnoresAForwardedHostFromAnUntrustedPeer(t *testing.T) {
	cfg := &config.Config{Repos: []*config.Repo{{Name: "pkgs", Format: config.FormatRaw}}}
	reg := New()
	reg.Add(config.FormatRaw, fakeTemplate{env: "curl", title: "curl", body: "# curl"})
	h := Handler(reg, cfg, nil)
	w := get(t, h, Path+"pkgs/curl", "X-Forwarded-Host", "evil.example", "X-Forwarded-Proto", "https")
	if body := w.Body.String(); !strings.Contains(body, "index = http://example.com/pkgs") {
		t.Errorf("an untrusted peer's forwarding headers were believed:\n%s", body)
	}
}

func TestUnknownGuidesAre404(t *testing.T) {
	h, _ := testRig(t)
	for _, path := range []string{Path + "nope/curl", Path + "pkgs/nope", Path + "pkgs", Path + "pkgs/curl/extra", "/_guidesx"} {
		if w := get(t, h, path); w.Code != http.StatusNotFound {
			t.Errorf("GET %s: status %d, want 404", path, w.Code)
		}
	}
}

func TestTrailingSlashesAreAccepted(t *testing.T) {
	h, _ := testRig(t)
	if w := get(t, h, Path+"pkgs/curl/"); w.Code != http.StatusOK {
		t.Errorf("a trailing slash must reach the guide: status %d", w.Code)
	}
	w := get(t, h, strings.TrimSuffix(Path, "/"))
	if w.Code != http.StatusMovedPermanently || w.Header().Get("Location") != Path {
		t.Errorf("status %d, location %q", w.Code, w.Header().Get("Location"))
	}
}

func TestMethodNotAllowed(t *testing.T) {
	h, _ := testRig(t)
	r := httptest.NewRequest(http.MethodPost, Path, nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusMethodNotAllowed || w.Header().Get("Allow") != "GET, HEAD" {
		t.Fatalf("status %d, allow %q", w.Code, w.Header().Get("Allow"))
	}
}

// A template that fails is a 404, not a 500 with its error in it: what went
// wrong is the operator's business, not the client's.
func TestBrokenTemplateIsNotLeaked(t *testing.T) {
	cfg := &config.Config{Repos: []*config.Repo{{Name: "pkgs", Format: config.FormatRaw}}}
	reg := New()
	reg.Add(config.FormatRaw, fakeTemplate{env: "curl", title: "curl", fail: true})
	w := get(t, Handler(reg, cfg, nil), Path+"pkgs/curl")
	if w.Code != http.StatusNotFound || strings.Contains(w.Body.String(), "broken") {
		t.Fatalf("status %d, body %q", w.Code, w.Body.String())
	}
}

func TestIndexOfAnInstanceWithNoRepo(t *testing.T) {
	w := get(t, Handler(New(), &config.Config{}, nil), Path)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "No repository is enabled") {
		t.Fatalf("status %d, body %q", w.Code, w.Body.String())
	}
}

// Plain HTTP is a first-class way to run an instance, and navigator.clipboard
// does not exist outside a secure context: the copy button must fall back to
// selecting the snippet, not throw and stay on "Copy".
func TestCopyButtonWorksWithoutTheClipboardAPI(t *testing.T) {
	h, _ := testRig(t)
	page := get(t, h, Path+"pkgs/curl").Body.String()
	if !strings.Contains(page, "if (!navigator.clipboard)") {
		t.Error("the copy handler does not check for the clipboard API")
	}
	if !strings.Contains(page, "Press ctrl-C") || !strings.Contains(page, "selectNodeContents") {
		t.Errorf("the fallback does not select the snippet and say what to press:\n%s", page)
	}
}

// defaultTemplate shows the default oci repo it was rendered with.
type defaultTemplate struct{}

func (defaultTemplate) Env() string   { return "registry" }
func (defaultTemplate) Title() string { return "registry" }

func (defaultTemplate) Render(d Data) (Guide, error) {
	return Guide{Snippets: []Snippet{{ID: "x", Title: "x", Lang: "bash", Body: "default=" + d.DefaultRepo}}}, nil
}

// An oci guide is written for the default repo of the configuration, which
// takes the bare form of a reference while every other repo takes its name
// (OCI spec §4.1): the page renders it with that repo.
func TestGuideKnowsTheDefaultRepo(t *testing.T) {
	cfg := &config.Config{OCI: config.OCI{DefaultRepo: "docker"}, Repos: []*config.Repo{
		{Name: "docker", Format: config.FormatOCI, Upstreams: []*config.Upstream{{Name: "docker.io"}}},
	}}
	reg := New()
	reg.Add(config.FormatOCI, defaultTemplate{})
	w := get(t, Handler(reg, cfg, nil), Path+"docker/registry")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "default=docker") {
		t.Fatalf("%d:\n%s", w.Code, w.Body.String())
	}
}

// fakeAccess reads a repo when the request's X-Test-Reads header names it,
// and refuses the others with a status of its own, so that a test can tell
// its refusal from any answer of the handler's.
type fakeAccess struct{}

func (fakeAccess) Readable(r *http.Request, repo string) bool {
	return strings.Contains(","+r.Header.Get("X-Test-Reads")+",", ","+repo+",")
}

func (fakeAccess) Refuse(w http.ResponseWriter, _ *http.Request, repo string) {
	http.Error(w, "refused "+repo, http.StatusTeapot)
}

// With an Access (auth spec §6.5), the index lists the repos its viewer can
// read and nothing of the others; a guide of a repo the viewer cannot read
// is refused by the Access, whatever the environment asked for; the Tokens
// guide belongs to no repo and stays public.
func TestAccessNarrowsTheGuides(t *testing.T) {
	_, cfg := testRig(t)
	reg := New()
	reg.Add(config.FormatRaw, fakeTemplate{env: "curl", title: "curl", body: "# curl"})
	h := Handler(reg, cfg, fakeAccess{})

	body := get(t, h, Path, "X-Test-Reads", "tools").Body.String()
	if !strings.Contains(body, `href="/_guides/tools/curl"`) || strings.Contains(body, "pkgs") {
		t.Errorf("the index of a viewer who reads tools alone:\n%s", body)
	}
	if body := get(t, h, Path).Body.String(); strings.Contains(body, "pkgs") || strings.Contains(body, "/_guides/tools/") {
		t.Errorf("the index of a viewer who reads nothing:\n%s", body)
	}
	if w := get(t, h, Path+"tools/curl", "X-Test-Reads", "tools"); w.Code != http.StatusOK {
		t.Errorf("a readable repo's guide: %d", w.Code)
	}
	for _, p := range []string{Path + "pkgs/curl", Path + "pkgs/nope"} {
		if w := get(t, h, p, "X-Test-Reads", "tools"); w.Code != http.StatusTeapot || !strings.Contains(w.Body.String(), "refused pkgs") {
			t.Errorf("%s: %d %q, want the Access's refusal", p, w.Code, w.Body.String())
		}
	}
	// A repo the configuration does not have is still a 404: there is
	// nothing to refuse.
	if w := get(t, h, Path+"nope/curl"); w.Code != http.StatusNotFound {
		t.Errorf("an unknown repo: %d", w.Code)
	}
	if w := get(t, h, TokensPath); w.Code != http.StatusOK {
		t.Errorf("the Tokens guide: %d", w.Code)
	}
}
