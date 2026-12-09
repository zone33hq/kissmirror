package dashboard

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zone33hq/kissmirror/internal/audit"
	"github.com/zone33hq/kissmirror/internal/auth"
	"github.com/zone33hq/kissmirror/internal/authz"
	"github.com/zone33hq/kissmirror/internal/config"
	"github.com/zone33hq/kissmirror/internal/metrics"
	"github.com/zone33hq/kissmirror/internal/tunnel"
)

var rootCaller = authz.Caller{Principal: auth.Root, Via: audit.ViaCLI}

// authDeps is testDeps with an authz service over a real store: anonymous
// closed, a service account "ci" that reads pypi only, one "ops" in admins,
// a token of each, and one of ci's expiring in three days.
func authDeps(t *testing.T) (Deps, map[string]string) {
	t.Helper()
	deps, _ := testDeps(t)
	deps.Config.Auth = config.AuthSettings{TokenDefaultDays: 90, TokenMaxDays: 365}
	dir := t.TempDir()
	st, err := auth.OpenFileStore(filepath.Join(dir, "auth"), func() time.Time { return testTime })
	if err != nil {
		t.Fatal(err)
	}
	log, err := audit.Open(filepath.Join(dir, "audit"), audit.Options{Now: func() time.Time { return testTime }})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { log.Close() })
	az := authz.New(authz.Options{Store: st, Audit: log, Config: deps.Config, Now: func() time.Time { return testTime }, PasswordIterations: 1})
	ctx := context.Background()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(az.Bootstrap(ctx))
	must(az.RevokeGrant(ctx, rootCaller, auth.AnonymousGroup, auth.AllRepos))
	must(az.CreateGroup(ctx, rootCaller, "python", ""))
	must(az.Grant(ctx, rootCaller, "python", "pypi", auth.Read))
	must(az.CreateServiceAccount(ctx, rootCaller, "ci", "", "", []string{"python"}))
	must(az.CreateServiceAccount(ctx, rootCaller, "ops", "", "", []string{auth.AdminsGroup}))
	secrets := map[string]string{}
	for _, owner := range []string{"ci", "ops"} {
		s, _, err := az.CreateToken(ctx, rootCaller, owner, authz.TokenSpec{Name: "t"})
		must(err)
		secrets[owner] = s
	}
	_, soon, err := az.CreateToken(ctx, rootCaller, "ci", authz.TokenSpec{Name: "soon", TTL: 3 * 24 * time.Hour})
	must(err)
	secrets["soon"] = soon.ID
	deps.Authz = az
	deps.Events.Add(metrics.Event{Time: testTime, Level: "warn", Repo: "tools", Message: "tools went wrong"})
	deps.Events.Add(metrics.Event{Time: testTime, Level: "warn", Message: "a token expires soon", AdminOnly: true})
	return deps, secrets
}

// request is a GET whose caller is what the server would have stored.
func request(t *testing.T, deps Deps, path, secret string) *http.Request {
	t.Helper()
	r := httptest.NewRequest(http.MethodGet, path, nil)
	p := auth.Anonymous
	if secret != "" {
		var err error
		if p, err = deps.Authz.Authenticate(r.Context(), "Bearer "+secret, "10.0.0.1"); err != nil {
			t.Fatal(err)
		}
	}
	return r.WithContext(authz.WithCaller(r.Context(), authz.Caller{Principal: p, Via: audit.ViaAPI}))
}

func statusOf(t *testing.T, deps Deps, secret string) (*httptest.ResponseRecorder, StatusDoc) {
	t.Helper()
	w := httptest.NewRecorder()
	StatusHandler(deps).ServeHTTP(w, request(t, deps, "/_status", secret))
	var doc StatusDoc
	if w.Code == http.StatusOK {
		if err := json.Unmarshal(w.Body.Bytes(), &doc); err != nil {
			t.Fatal(err)
		}
	}
	return w, doc
}

// /_status shows only the repos the caller can read, and the events of
// those repos and of the instance (auth spec §6.5).
func TestStatusShowsOnlyReadableRepos(t *testing.T) {
	deps, secrets := authDeps(t)
	w, doc := statusOf(t, deps, secrets["ci"])
	if w.Code != http.StatusOK {
		t.Fatalf("status %d", w.Code)
	}
	if len(doc.Repos) != 1 || doc.Repos[0].Name != "pypi" {
		t.Errorf("repos %+v", doc.Repos)
	}
	for _, e := range doc.Events {
		if e.Repo == "tools" || e.Message == "a token expires soon" {
			t.Errorf("event %+v shown to ci", e)
		}
	}
	if len(doc.Events) != 2 || doc.Store.Bytes == 0 {
		t.Errorf("events %+v, store %+v", doc.Events, doc.Store)
	}
	if strings.Contains(w.Body.String(), "tokens_expiring") {
		t.Errorf("a plain caller sees the expiring tokens:\n%s", w.Body)
	}
}

// Token ids and owners are for admins only (ruling of the brief): /_status
// lists the tokens expiring within 14 days to an admin, and the admin-only
// events with them.
func TestStatusListsExpiringTokensToAnAdmin(t *testing.T) {
	deps, secrets := authDeps(t)
	w, doc := statusOf(t, deps, secrets["ops"])
	if w.Code != http.StatusOK || len(doc.Repos) != 2 {
		t.Fatalf("status %d, repos %+v", w.Code, doc.Repos)
	}
	if len(doc.TokensExpiring) != 1 || doc.TokensExpiring[0].ID != secrets["soon"] || doc.TokensExpiring[0].Owner != "ci" ||
		!doc.TokensExpiring[0].ExpiresAt.Equal(testTime.Add(3*24*time.Hour)) {
		t.Errorf("tokens_expiring %+v", doc.TokensExpiring)
	}
	if len(doc.Events) != 4 {
		t.Errorf("events %+v", doc.Events)
	}
}

// Nothing readable: anonymous is asked for credentials, a token is refused.
func TestStatusWithNothingReadable(t *testing.T) {
	deps, _ := authDeps(t)
	w, _ := statusOf(t, deps, "")
	if w.Code != http.StatusUnauthorized || w.Header().Get("WWW-Authenticate") != `Basic realm="KissMirror"` {
		t.Errorf("anonymous: %d %q", w.Code, w.Header().Get("WWW-Authenticate"))
	}
	ctx := context.Background()
	if err := deps.Authz.RevokeGrant(ctx, rootCaller, "python", "pypi"); err != nil {
		t.Fatal(err)
	}
	s, _, err := deps.Authz.CreateToken(ctx, rootCaller, "ci", authz.TokenSpec{Name: "t2"})
	if err != nil {
		t.Fatal(err)
	}
	if w, _ := statusOf(t, deps, s); w.Code != http.StatusForbidden {
		t.Errorf("token: %d", w.Code)
	}
}

// The admin socket's requests carry root: everything, tokens included.
// Without authz, the document is what it always was.
func TestStatusForRootAndWithoutAuthz(t *testing.T) {
	deps, _ := authDeps(t)
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, "/status", nil)
	StatusHandler(deps).ServeHTTP(w, r.WithContext(authz.WithCaller(r.Context(), rootCaller)))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"tokens_expiring"`) {
		t.Errorf("root: %d\n%s", w.Code, w.Body)
	}
	deps.Authz = nil
	w = httptest.NewRecorder()
	StatusHandler(deps).ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/_status", nil))
	var doc StatusDoc
	json.Unmarshal(w.Body.Bytes(), &doc)
	if w.Code != http.StatusOK || len(doc.Repos) != 2 || doc.TokensExpiring != nil {
		t.Errorf("no authz: %d %+v", w.Code, doc)
	}
}

// The page follows the same rule; with nothing readable it sends a browser
// to the sign-in page when there is one, and asks for credentials when not.
func TestPageShowsOnlyReadableRepos(t *testing.T) {
	deps, secrets := authDeps(t)
	w := httptest.NewRecorder()
	Handler(deps).ServeHTTP(w, request(t, deps, "/", secrets["ci"]))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "pypi") || strings.Contains(w.Body.String(), "tools went wrong") {
		t.Fatalf("status %d\n%s", w.Code, w.Body)
	}
	if strings.Contains(w.Body.String(), `id="repo-tools"`) {
		t.Error("the page shows tools to ci")
	}

	w = httptest.NewRecorder()
	Handler(deps).ServeHTTP(w, request(t, deps, "/", ""))
	if w.Code != http.StatusUnauthorized {
		t.Errorf("no UI, anonymous: %d", w.Code)
	}
	deps.Operator = sessionOperator{}
	w = httptest.NewRecorder()
	Handler(deps).ServeHTTP(w, request(t, deps, "/", ""))
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != LoginPath {
		t.Errorf("UI, anonymous: %d %q", w.Code, w.Header().Get("Location"))
	}
}

// A signed-in session's caller is the viewer (Callers): the page shows what
// that person can read, whatever the request's own caller; and its top bar
// is the one the UI draws for that session (Navigator).
func TestPageReadsTheSession(t *testing.T) {
	deps, _ := authDeps(t)
	deps.Operator = sessionOperator{principal: &auth.Principal{Name: "ops", Kind: auth.KindServiceAccount}}
	w := httptest.NewRecorder()
	Handler(deps).ServeHTTP(w, request(t, deps, "/", ""))
	body := w.Body.String()
	if w.Code != http.StatusOK || !strings.Contains(body, "tools went wrong") {
		t.Errorf("status %d\n%s", w.Code, body)
	}
	if !strings.Contains(body, `href="/_admin/tokens"`) || strings.Contains(body, `href="/_admin/blobs"`) {
		t.Errorf("the top bar is not the session's:\n%s", body)
	}
}

// A signed-in person whose groups read nothing gets the page's shell, with
// the top bar their session has and a sentence saying why it is empty, not
// a refusal: the sign-in worked, and sending them back to it would loop.
func TestPageForASessionThatReadsNothing(t *testing.T) {
	deps, _ := authDeps(t)
	if err := deps.Authz.CreateServiceAccount(context.Background(), rootCaller, "nobody", "", "", nil); err != nil {
		t.Fatal(err)
	}
	deps.Operator = sessionOperator{principal: &auth.Principal{Name: "nobody", Kind: auth.KindServiceAccount}}
	w := httptest.NewRecorder()
	Handler(deps).ServeHTTP(w, request(t, deps, "/", ""))
	body := w.Body.String()
	if w.Code != http.StatusOK || !strings.Contains(body, "You can read no repository; ask an administrator") {
		t.Fatalf("status %d\n%s", w.Code, body)
	}
	if !strings.Contains(body, `href="/_admin/tokens"`) {
		t.Errorf("no top bar:\n%s", body)
	}
	// Nor a badge of an index being rebuilt, which the empty document would
	// claim (final review).
	for _, hidden := range []string{"pypi", "tools", "uptime", "recent events", "No repository is enabled", "index rebuilding"} {
		if strings.Contains(body, hidden) {
			t.Errorf("the shell shows %q", hidden)
		}
	}
}

// sessionOperator is an admin UI of this step: signed in when it has a
// principal, with a top bar of its own.
type sessionOperator struct{ principal *auth.Principal }

func (f sessionOperator) SignedIn(*http.Request) bool { return f.principal != nil }

func (f sessionOperator) Caller(*http.Request) (authz.Caller, bool) {
	if f.principal == nil {
		return authz.Caller{}, false
	}
	return authz.Caller{Principal: *f.principal, Via: audit.ViaUI}, true
}

func (f sessionOperator) NavLinks(*http.Request) []NavLink {
	if f.principal == nil {
		return nil
	}
	return []NavLink{{"tokens", "/_admin/tokens"}}
}

// A hosted repo is not shown through anonymous's '*' (Plan P ruling R6):
// the document of anonymous, or of a principal whose only '*' is
// anonymous's, has the proxy repos without the hosted one and without its
// events; naming it in anonymous's grants shows it.
func TestFilterIsHostedAware(t *testing.T) {
	deps, _ := testDeps(t)
	deps.Config.Repos[1].Type = config.TypeHosted // tools
	dir := t.TempDir()
	st, err := auth.OpenFileStore(filepath.Join(dir, "auth"), func() time.Time { return testTime })
	if err != nil {
		t.Fatal(err)
	}
	log, err := audit.Open(filepath.Join(dir, "audit"), audit.Options{Now: func() time.Time { return testTime }})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { log.Close() })
	az := authz.New(authz.Options{Store: st, Audit: log, Config: deps.Config, Now: func() time.Time { return testTime }, PasswordIterations: 1})
	if err := az.Bootstrap(context.Background()); err != nil {
		t.Fatal(err)
	}
	doc := StatusDoc{
		Repos:  []RepoDoc{{Name: "pypi"}, {Name: "tools"}},
		Events: []EventDoc{{Repo: "tools", Message: "tools: 3 hosted objects are missing"}, {Repo: "pypi", Message: "pypi"}},
	}
	names := func(d StatusDoc) string {
		var s []string
		for _, r := range d.Repos {
			s = append(s, r.Name)
		}
		for _, e := range d.Events {
			s = append(s, "event "+e.Repo)
		}
		return strings.Join(s, ",")
	}
	got, ok := Filter(doc, az, auth.Anonymous, testTime, ViewStandard)
	if !ok || names(got) != "pypi,event pypi" {
		t.Fatalf("anonymous sees %q", names(got))
	}
	if err := az.Grant(context.Background(), rootCaller, auth.AnonymousGroup, "tools", auth.Read); err != nil {
		t.Fatal(err)
	}
	if got, _ := Filter(doc, az, auth.Anonymous, testTime, ViewStandard); names(got) != "pypi,tools,event tools,event pypi" {
		t.Fatalf("anonymous with tools named sees %q", names(got))
	}
}

// With no hosted repo configured, the hosted bytes a proxy repo still holds
// (it was hosted once) are not shown through anonymous's '*' (review M3);
// root sees them.
func TestFilterHidesLeftoverHostedBytesFromAnonymous(t *testing.T) {
	deps, _ := testDeps(t)
	dir := t.TempDir()
	st, err := auth.OpenFileStore(filepath.Join(dir, "auth"), func() time.Time { return testTime })
	if err != nil {
		t.Fatal(err)
	}
	log, err := audit.Open(filepath.Join(dir, "audit"), audit.Options{Now: func() time.Time { return testTime }})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { log.Close() })
	az := authz.New(authz.Options{Store: st, Audit: log, Config: deps.Config, Now: func() time.Time { return testTime }, PasswordIterations: 1})
	if err := az.Bootstrap(context.Background()); err != nil {
		t.Fatal(err)
	}
	doc := StatusDoc{Repos: []RepoDoc{{Name: "pypi"}, {Name: "tools", HostedBytes: 4096}}}
	got, ok := Filter(doc, az, auth.Anonymous, testTime, ViewStandard)
	if !ok || len(got.Repos) != 2 || got.Repos[1].HostedBytes != 0 || got.Store.HostedBytes != 0 {
		t.Fatalf("anonymous sees %+v", got)
	}
	got, _ = Filter(doc, az, auth.Root, testTime, ViewStandard)
	if got.Repos[1].HostedBytes != 4096 || got.Store.HostedBytes != 4096 {
		t.Fatalf("root sees %+v", got)
	}
}

// The events of a repo that has left the configuration, a removed hosted
// repo's losses among them, are an admin's only (Plan P final review M5):
// anonymous's '*' reads the repo's leftover rows, never its events. The
// events of configured repos are unchanged.
func TestFilterHidesTheEventsOfAnUnconfiguredRepoFromNonAdmins(t *testing.T) {
	deps, _ := testDeps(t)
	dir := t.TempDir()
	st, err := auth.OpenFileStore(filepath.Join(dir, "auth"), func() time.Time { return testTime })
	if err != nil {
		t.Fatal(err)
	}
	log, err := audit.Open(filepath.Join(dir, "audit"), audit.Options{Now: func() time.Time { return testTime }})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { log.Close() })
	az := authz.New(authz.Options{Store: st, Audit: log, Config: deps.Config, Now: func() time.Time { return testTime }, PasswordIterations: 1})
	if err := az.Bootstrap(context.Background()); err != nil {
		t.Fatal(err)
	}
	doc := StatusDoc{
		Repos: []RepoDoc{{Name: "pypi", Configured: true}, {Name: "releases"}},
		Events: []EventDoc{
			{Repo: "releases", Level: "warn", Message: "releases: 2 hosted objects are missing from the store"},
			{Repo: "pypi", Level: "info", Message: "pypi event"},
		},
	}
	got, ok := Filter(doc, az, auth.Anonymous, testTime, ViewStandard)
	if !ok || len(got.Events) != 1 || got.Events[0].Repo != "pypi" {
		t.Fatalf("anonymous sees %+v", got.Events)
	}
	got, _ = Filter(doc, az, auth.Root, testTime, ViewStandard)
	if len(got.Events) != 2 {
		t.Fatalf("root sees %+v", got.Events)
	}
}

// Visibility is not egress (tunnel spec §18.4): an admin sees a tunnel
// repo, its card and its events, though it opens no tunnel without a grant
// by name; a viewer reading every repo through '*' does not see it, and a
// viewer granted it by name does (tunnel spec §9.4).
func TestFilterShowsTunnelReposToAdmins(t *testing.T) {
	deps, _ := testDeps(t)
	deps.Config.Repos = append(deps.Config.Repos, &config.Repo{Name: "payments", Format: config.FormatTunnel})
	dir := t.TempDir()
	st, err := auth.OpenFileStore(filepath.Join(dir, "auth"), func() time.Time { return testTime })
	if err != nil {
		t.Fatal(err)
	}
	log, err := audit.Open(filepath.Join(dir, "audit"), audit.Options{Now: func() time.Time { return testTime }})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { log.Close() })
	az := authz.New(authz.Options{Store: st, Audit: log, Config: deps.Config, Now: func() time.Time { return testTime }, PasswordIterations: 1})
	ctx := context.Background()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(az.Bootstrap(ctx))
	must(az.CreateGroup(ctx, rootCaller, "readers", ""))
	must(az.Grant(ctx, rootCaller, "readers", auth.AllRepos, auth.Read))
	must(az.CreateServiceAccount(ctx, rootCaller, "star", "", "", []string{"readers"}))
	must(az.CreateGroup(ctx, rootCaller, "payers", ""))
	must(az.Grant(ctx, rootCaller, "payers", "payments", auth.Read))
	must(az.CreateServiceAccount(ctx, rootCaller, "payer", "", "", []string{"payers"}))
	must(az.CreateServiceAccount(ctx, rootCaller, "ops", "", "", []string{auth.AdminsGroup}))

	doc := StatusDoc{
		Repos:  []RepoDoc{{Name: "pypi"}, {Name: "payments"}},
		Events: []EventDoc{{Repo: "payments", Message: "tunnel warning"}},
	}
	sa := func(name string) auth.Principal { return auth.Principal{Name: name, Kind: auth.KindServiceAccount} }
	for _, c := range []struct {
		who  string
		p    auth.Principal
		want bool
	}{
		{"root", auth.Root, true},
		{"an admins member", sa("ops"), true},
		{"a '*: read' viewer", sa("star"), false},
		{"a viewer granted payments by name", sa("payer"), true},
	} {
		got, _ := Filter(doc, az, c.p, testTime, ViewStandard)
		sees := slices.ContainsFunc(got.Repos, func(r RepoDoc) bool { return r.Name == "payments" })
		event := slices.ContainsFunc(got.Events, func(e EventDoc) bool { return e.Repo == "payments" })
		if sees != c.want || event != c.want {
			t.Errorf("%s: sees payments %v, its event %v, want %v", c.who, sees, event, c.want)
		}
	}
	// Seeing it opens nothing: the admins member still has no read on it.
	if az.LevelIn(az.Rights(sa("ops")), "payments") >= auth.Read {
		t.Error("an admins member reads the tunnel repo")
	}
}

// A viewer that reads every repo through '*' sees no tunnel card, no tunnel
// event and no tunnel figure; one granted the repo by name does (tunnel spec
// §9.4). The admin side is TestFilterShowsTunnelReposToAdmins.
func TestFilterHidesTunnelFromStar(t *testing.T) {
	deps, _ := testDeps(t)
	deps.Config.Repos = append(deps.Config.Repos, &config.Repo{Name: "payments", Format: config.FormatTunnel})
	dir := t.TempDir()
	st, err := auth.OpenFileStore(filepath.Join(dir, "auth"), func() time.Time { return testTime })
	if err != nil {
		t.Fatal(err)
	}
	log, err := audit.Open(filepath.Join(dir, "audit"), audit.Options{Now: func() time.Time { return testTime }})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { log.Close() })
	az := authz.New(authz.Options{Store: st, Audit: log, Config: deps.Config, Now: func() time.Time { return testTime }, PasswordIterations: 1})
	ctx := context.Background()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(az.Bootstrap(ctx))
	must(az.CreateGroup(ctx, rootCaller, "readers", ""))
	must(az.Grant(ctx, rootCaller, "readers", auth.AllRepos, auth.Read))
	must(az.CreateServiceAccount(ctx, rootCaller, "star", "", "", []string{"readers"}))
	must(az.CreateGroup(ctx, rootCaller, "payers", ""))
	must(az.Grant(ctx, rootCaller, "payers", "payments", auth.Read))
	must(az.CreateServiceAccount(ctx, rootCaller, "payer", "", "", []string{"payers"}))

	doc := StatusDoc{
		Repos:  []RepoDoc{{Name: "pypi"}, {Name: "payments", Type: "tunnel", Tunnel: &TunnelDoc{Opened24h: 3}}},
		Events: []EventDoc{{Repo: "payments", Message: "tunnel warning"}},
	}
	sa := func(name string) auth.Principal { return auth.Principal{Name: name, Kind: auth.KindServiceAccount} }
	star, _ := Filter(doc, az, sa("star"), testTime, ViewStandard)
	for _, r := range star.Repos {
		if r.Name == "payments" || r.Tunnel != nil {
			t.Errorf("a '*: read' viewer sees %+v", r)
		}
	}
	if len(star.Events) != 0 {
		t.Errorf("a '*: read' viewer sees events %+v", star.Events)
	}
	payer, _ := Filter(doc, az, sa("payer"), testTime, ViewStandard)
	i := slices.IndexFunc(payer.Repos, func(r RepoDoc) bool { return r.Name == "payments" })
	if i < 0 || payer.Repos[i].Tunnel == nil || len(payer.Events) != 1 {
		t.Errorf("a viewer granted payments sees %+v, events %+v", payer.Repos, payer.Events)
	}
}

// An admin sees a tunnel repo's card without reading the repo (tunnel spec
// §18.4), and /_guides/<repo>/ refuses whoever cannot read it: the card
// links and shows the guides only to a viewer granted the repo by name.
func TestTunnelCardGuidesOnlyForReaders(t *testing.T) {
	deps, _ := testDeps(t)
	payments := &config.Repo{Name: "payments", Format: config.FormatTunnel}
	if err := payments.SetTunnel([]string{"api.stripe.com:443"}, nil); err != nil {
		t.Fatal(err)
	}
	deps.Config.Repos = append(deps.Config.Repos, payments)
	deps.Guides.Add(config.FormatTunnel, fakeTemplate{env: "curl", title: "curl"})
	deps.Tunnels = func(string) tunnel.Figures { return tunnel.Figures{Open: 1} }
	dir := t.TempDir()
	st, err := auth.OpenFileStore(filepath.Join(dir, "auth"), func() time.Time { return testTime })
	if err != nil {
		t.Fatal(err)
	}
	log, err := audit.Open(filepath.Join(dir, "audit"), audit.Options{Now: func() time.Time { return testTime }})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { log.Close() })
	az := authz.New(authz.Options{Store: st, Audit: log, Config: deps.Config, Now: func() time.Time { return testTime }, PasswordIterations: 1})
	ctx := context.Background()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(az.Bootstrap(ctx))
	must(az.CreateGroup(ctx, rootCaller, "payers", ""))
	must(az.Grant(ctx, rootCaller, "payers", "payments", auth.Read))
	must(az.CreateServiceAccount(ctx, rootCaller, "payer", "", "", []string{"payers"}))
	must(az.CreateServiceAccount(ctx, rootCaller, "ops", "", "", []string{auth.AdminsGroup}))
	deps.Authz = az

	sa := func(name string) auth.Principal { return auth.Principal{Name: name, Kind: auth.KindServiceAccount} }
	for _, c := range []struct {
		who    string
		p      auth.Principal
		guides bool
	}{
		{"an admins member", sa("ops"), false},
		{"a viewer granted payments by name", sa("payer"), true},
	} {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r = r.WithContext(authz.WithCaller(r.Context(), authz.Caller{Principal: c.p, Via: audit.ViaAPI}))
		w := httptest.NewRecorder()
		Handler(deps).ServeHTTP(w, r)
		body := w.Body.String()
		i := strings.Index(body, `id="repo-payments"`)
		if w.Code != http.StatusOK || i < 0 {
			t.Fatalf("%s: status %d, no card for payments", c.who, w.Code)
		}
		card := body[i:]
		if j := strings.Index(card[1:], `id="repo-`); j >= 0 {
			card = card[:j+1]
		}
		links := strings.Contains(card, "/_guides/payments/")
		shown := strings.Contains(card, "point a client at this repo")
		if links != c.guides || shown != c.guides {
			t.Errorf("%s: guide links %v, guide shown %v, want %v", c.who, links, shown, c.guides)
		}
	}
}
