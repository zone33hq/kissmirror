package adminui

import (
	"bytes"
	"embed"
	"errors"
	"fmt"
	"html/template"
	"log/slog"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/zone33hq/kissmirror/internal/admin"
	"github.com/zone33hq/kissmirror/internal/audit"
	"github.com/zone33hq/kissmirror/internal/auth"
	"github.com/zone33hq/kissmirror/internal/authz"
	"github.com/zone33hq/kissmirror/internal/config"
	"github.com/zone33hq/kissmirror/internal/dashboard"
	"github.com/zone33hq/kissmirror/internal/guides"
	"github.com/zone33hq/kissmirror/internal/limiter"
	"github.com/zone33hq/kissmirror/internal/metrics"
	"github.com/zone33hq/kissmirror/internal/tunnel"
)

// Paths of the UI (§5, and auth spec §7.2). The server mounts the handler at
// /_admin and /_admin/ without stripping the prefix, so the handler matches
// whole paths and the links it writes need no other prefix, as the guides' do.
// The paths of the lists take a name after a slash: one user, service account
// or group, or one day's audit file.
const (
	pathRoot            = "/_admin/"
	pathConfirm         = "/_admin/confirm"
	pathObjects         = "/_admin/objects"
	pathSearch          = "/_admin/search"
	pathBlobs           = "/_admin/blobs"
	pathEvents          = "/_admin/events"
	pathCleanup         = "/_admin/cleanup"
	pathConfig          = "/_admin/config"
	pathGuides          = "/_admin/guides"
	pathAccount         = "/_admin/account"
	pathUsers           = "/_admin/users"
	pathServiceAccounts = "/_admin/service-accounts"
	pathGroups          = "/_admin/groups"
	pathTokens          = "/_admin/tokens"
	pathAccess          = "/_admin/access"
	pathAudit           = "/_admin/audit"
)

// cookieName is the session cookie of §6.
const cookieName = "kissmirror_admin"

// Body bounds. A sign-in is two fields; a confirmation carries at most
// countCap selected keys, each a few hundred bytes at worst.
const (
	maxLoginBytes = 64 << 10
	maxFormBytes  = 8 << 20
)

// defaultSessionHours is session_hours when a Config built by hand leaves it
// at zero; the loader's own default is the same (§4).
const defaultSessionHours = 12

// defaultLimiterWait is the ten seconds of §6.
const defaultLimiterWait = 10 * time.Second

// Deps are what the UI is built from. Config, Authz and Service are needed
// for anything to work; Status and Guides may be nil, and the pages that read
// them say they have nothing to show, as the dashboard does for an instance
// that is still starting.
type Deps struct {
	Config *config.Config
	// Authz is the one decision point (auth spec §2): it signs people in,
	// says what a session may do, and makes every identity change. Nil: there
	// is no UI, and every path answers 404; serve always passes one.
	Authz *authz.Service
	// Auth checks a sign-in; nil is Authz itself (see Authenticator).
	Auth Authenticator
	// Audit is the log the Audit page reads (§8.5); nil: the page says there
	// is none. AuditDir is its directory, <data>/audit, from which the page
	// offers a day's file as it is on disk, byte for byte, so that it can be
	// compared with the SIEM's copy; "": no download.
	Audit    *audit.Log
	AuditDir string
	// Service is the step-1 admin operations; every page calls them through
	// Authz.Admin with the session's caller, which checks and audits them.
	Service admin.Service
	// Status is the dashboard's document (dashboard.Build over its Deps): the
	// events page and the blobs page's dedup figures read it, so that they
	// cost no query and agree with / and /_status.
	Status func() dashboard.StatusDoc
	Guides *guides.Registry
	// Trusted says which peers may set X-Forwarded-* (`trusted_proxies`):
	// the cross-site check compares Origin with the host they forward, and
	// the guides page prints the host the guides are written for.
	Trusted guides.Trusted
	// ClientAddr is the client's address as the request log computes it
	// (server.ClientAddr with the trusted proxies), which is what the
	// limiter counts failures by and what the audit records. It is a
	// function because this package must not import the server, which
	// mounts it. Nil: the connection's own address.
	ClientAddr func(*http.Request) string
	// Events is the ring /_status and the events page read. A sign-in that
	// sent the password in clear is recorded there, once (§4); nil records
	// nothing, and the log line is still written.
	Events *metrics.Events
	Logger *slog.Logger
	Now    func() time.Time
	// Limiter counts failed sign-ins by address. Serve passes the one the
	// server counts failed tokens with, so that both kinds of failure from
	// one address add up (auth spec §6.2); nil: the UI builds its own, with
	// LimiterWait.
	Limiter *limiter.Limiter
	// LimiterWait is the wait after five failures; 10 s by default, tests shorten it (spec §10).
	LimiterWait time.Duration
	// Hosted is the operations of hosted repos, for the retention pages
	// (retention.go); nil, or no hosted repo configured: there are none.
	Hosted Hosted
	// Tunnels lists the tunnels open now, for the page of §9.4 of the tunnel
	// spec; nil when the instance has no tunnel listener: no page, no link.
	Tunnels func() []tunnel.Open
}

// UI is the admin web UI. It implements dashboard.Operator, so that the
// dashboard renders its signed-in variant for a session, and
// dashboard.FormTokens, so that the dashboard's sign-out form carries the
// session's token; Caller and NavLinks give the dashboard the session's
// principal and its top bar.
type UI struct {
	d        Deps
	az       *authz.Service // nil: there is no UI
	auth     Authenticator
	sessions *sessions
	limit    *limiter.Limiter
	log      *slog.Logger

	mu          sync.Mutex
	lastCleanup *cleanupRun

	// plainHTTP makes the warning of a sign-in over plain HTTP one log line
	// and one event per instance: the finding is that it happens, and
	// fifty attempts would otherwise push every other event out of the
	// ring (§4).
	plainHTTP sync.Once
}

// New builds the UI. It never fails: a UI without an authz service is a UI
// that answers 404 everywhere.
func New(d Deps) *UI {
	if d.Now == nil {
		d.Now = time.Now
	}
	if d.Logger == nil {
		d.Logger = slog.New(slog.DiscardHandler)
	}
	if d.LimiterWait <= 0 {
		d.LimiterWait = defaultLimiterWait
	}
	u := &UI{d: d, az: d.Authz, auth: d.Auth, log: d.Logger}
	if u.auth == nil && u.az != nil {
		u.auth = u.az
	}
	hours := defaultSessionHours
	if d.Config != nil && d.Config.AdminUI.SessionHours > 0 {
		hours = d.Config.AdminUI.SessionHours
	}
	u.sessions = newSessions(time.Duration(hours)*time.Hour, d.Now)
	u.limit = d.Limiter
	if u.limit == nil {
		u.limit = limiter.New(d.Now, d.LimiterWait)
	}
	return u
}

// Handler serves everything under /_admin/.
func (u *UI) Handler() http.Handler { return http.HandlerFunc(u.serve) }

// SignedIn reports whether a request carries a live session that may use
// the pages. It is the dashboard's question on every refresh, so it does not
// count as activity (see sessions.peek). A session that must change its
// password first is not signed in for the dashboard: its only page is the
// password page (auth spec §7.1).
func (u *UI) SignedIn(r *http.Request) bool {
	_, ok := u.dashboardVisit(r)
	return ok
}

// FormToken is the request's session token, for the dashboard's sign-out
// form; "" without a session.
func (u *UI) FormToken(r *http.Request) string {
	if v, ok := u.dashboardVisit(r); ok {
		return v.token
	}
	return ""
}

// Caller is the request's session as authz sees it: the principal, via ui
// and the client's address. The dashboard shows a signed-in caller the repos
// that caller can read (auth spec §6.5); false without a session.
func (u *UI) Caller(r *http.Request) (authz.Caller, bool) {
	if v, ok := u.dashboardVisit(r); ok {
		return v.caller, true
	}
	return authz.Caller{}, false
}

// NavLinks is the top bar of the request's session: the pages its rights let
// it use, in the order every admin page draws them (§7.2: a page the
// principal cannot use is not linked); nil without a session.
func (u *UI) NavLinks(r *http.Request) []dashboard.NavLink {
	if v, ok := u.dashboardVisit(r); ok {
		return u.nav(v)
	}
	return nil
}

// dashboardVisit is the session as the dashboard sees it: none while the
// password must be changed.
func (u *UI) dashboardVisit(r *http.Request) (*visit, bool) {
	v, ok := u.visit(r, false)
	if !ok || v.mustChange {
		return nil, false
	}
	return v, true
}

// visit is a signed-in request: its session, and who and what it is now.
type visit struct {
	// id is the cookie's value, token the session's form token.
	id, token string
	caller    authz.Caller
	// rights are read from the store's snapshot for this request (§7.1).
	rights     auth.Rights
	mustChange bool
	// az answers which repos are hosted, which rights alone do not know
	// (Plan P ruling R6).
	az *authz.Service
}

// visit looks the request's session up and checks it against the store:
// root while root can sign in; a user while they exist, are enabled, and
// have not had their password changed since the session began (auth spec
// §4.1, §7.1: disabling a user or changing their password ends their
// sessions). A session that fails the check is ended here, so that its
// cookie is worth nothing afterwards. extend counts the request as activity.
func (u *UI) visit(r *http.Request, extend bool) (*visit, bool) {
	if u.az == nil {
		return nil, false
	}
	c, err := r.Cookie(cookieName)
	if err != nil {
		return nil, false
	}
	s, ok := u.sessions.lookup(c.Value, extend)
	if !ok {
		return nil, false
	}
	mustChange, live := u.live(s)
	if !live {
		u.sessions.end(c.Value)
		return nil, false
	}
	// The request line names the person, not anonymous (fix wave M1).
	authz.NoteSession(r.Context(), authz.Caller{Principal: s.principal, Via: audit.ViaUI})
	return &visit{
		id: c.Value, token: s.token, mustChange: mustChange,
		caller: authz.Caller{Principal: s.principal, Via: audit.ViaUI, IP: u.clientAddr(r)},
		rights: u.az.Rights(s.principal), az: u.az,
	}, true
}

// live reports whether a session's principal may still be signed in, and
// whether it must change its password first.
func (u *UI) live(s session) (mustChange, ok bool) {
	switch s.principal.Kind {
	case auth.KindRoot:
		return false, u.az.RootEnabled()
	case auth.KindUser:
		usr, found := u.az.Snapshot().User(s.principal.Name)
		if !found || usr.Disabled || usr.PasswordChangedAt.After(s.created) {
			return false, false
		}
		return usr.MustChange, true
	}
	return false, false
}

// svc is the step-1 admin operations as the visit may use them: authz checks
// each against the session's rights and audits the changes with via ui
// (auth spec §4.2, §8.2).
func (u *UI) svc(v *visit) admin.Service { return u.az.Admin(u.d.Service, v.caller) }

// A right is what a page needs (auth spec §7.2 and §4.2's table).
type right int

const (
	// anyone signed in: the account page, sign-out.
	anyone right = iota
	// reader: read on at least one repo, for the pages about content. Which
	// repo a listing or an action may touch is authz's decision, per call.
	reader
	// adminRight: the admin right.
	adminRight
)

// rightOf is the right each page needs; the router and the top bar both read
// it, so that a page is linked exactly when it can be used.
var rightOf = map[string]right{
	pathObjects: reader, pathSearch: reader, pathBlobs: adminRight, pathEvents: reader,
	pathCleanup: adminRight, pathConfig: adminRight, pathGuides: reader,
	pathUsers: adminRight, pathServiceAccounts: adminRight, pathGroups: adminRight,
	pathTokens: adminRight, pathAccess: adminRight, pathAudit: adminRight,
	pathAccount: anyone, pathConfirm: reader, dashboard.LogoutPath: anyone,
	pathRetention: adminRight, pathTunnels: adminRight,
}

// allows reports whether a visit has a right.
func (u *UI) allows(v *visit, need right) bool {
	switch need {
	case reader:
		return u.readsAny(v)
	case adminRight:
		return v.rights.Admin()
	}
	return true
}

// readsAny reports whether the visit can read at least one repo: '*', or a
// configured one.
func (u *UI) readsAny(v *visit) bool {
	if v.reads(auth.AllRepos) {
		return true
	}
	if u.d.Config != nil {
		for _, r := range u.d.Config.Repos {
			if v.reads(r.Name) {
				return true
			}
		}
	}
	return false
}

// reads reports whether the visit can read a repo, and may reports whether it
// has a level on it, hosted-aware (Plan P ruling R6): anonymous's '*' never
// reaches a hosted repo, and '*' is every repo, hosted ones included.
func (v *visit) reads(repo string) bool               { return v.may(repo, auth.Read) }
func (v *visit) may(repo string, lvl auth.Level) bool { return v.az.LevelIn(v.rights, repo) >= lvl }

// identityNav is the top bar's part for auth spec §7.2, after step 3's pages;
// the account comes last, beside sign-out.
var identityNav = []dashboard.NavLink{
	{Name: "users", URL: pathUsers},
	{Name: "service accounts", URL: pathServiceAccounts},
	{Name: "groups", URL: pathGroups},
	{Name: "tokens", URL: pathTokens},
	{Name: "access", URL: pathAccess},
	{Name: "audit", URL: pathAudit},
	{Name: "account", URL: pathAccount},
}

// nav is the top bar of a visit: every page it can use, and only those. A
// session that must change its password has its account page alone.
func (u *UI) nav(v *visit) []dashboard.NavLink {
	var out []dashboard.NavLink
	links := dashboard.OperatorNav()
	// The retention pages exist once a hosted repo does (hosted spec §9.4).
	if u.hostedRepos() {
		links = append(links, dashboard.NavLink{Name: "retention", URL: pathRetention})
	}
	// The tunnel page exists once a tunnel listener does (tunnel spec §9.4).
	if u.hasTunnels() {
		links = append(links, dashboard.NavLink{Name: "tunnels", URL: pathTunnels})
	}
	for _, l := range append(links, identityNav...) {
		if v.mustChange && l.URL != pathAccount {
			continue
		}
		if u.allows(v, rightOf[l.URL]) {
			out = append(out, l)
		}
	}
	return out
}

// page is one operator page: the handler of a path once the session, the
// method, the form token and the right have been checked.
type page func(w http.ResponseWriter, r *http.Request, v *visit)

func (u *UI) serve(w http.ResponseWriter, r *http.Request) {
	if u.az == nil {
		http.NotFound(w, r)
		return
	}
	// Set before anything is written, so that every answer carries them:
	// redirects and refusals included.
	h := w.Header()
	h.Set("Content-Security-Policy", dashboard.CSPForms)
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	// The refusals below answer requests that may have been forged, so their
	// pages carry no session token: no top bar, no sign-out form.
	if r.Method != http.MethodGet && r.Method != http.MethodPost {
		h.Set("Allow", "GET, POST")
		u.fail(w, nil, http.StatusMethodNotAllowed, "Method not allowed", "The admin UI answers GET and POST only.")
		return
	}
	// A POST must come from this instance's own pages; a GET only must not
	// be another site's subresource (sameOrigin and fromAPage say why).
	check := sameOrigin
	if r.Method == http.MethodGet {
		check = fromAPage
	}
	if c, ok := check(r, u.d.Trusted); !ok {
		u.log.Warn("the admin UI refused a cross-site request", "client", u.clientAddr(r), "method", r.Method, "path", r.URL.Path,
			"origin", c.Origin, "host", c.Host, "forwarded_host", c.Forwarded, "sec_fetch_site", c.Site, "sec_fetch_mode", c.Mode,
			"reason", c.String())
		u.fail(w, nil, http.StatusForbidden, "Refused", "This request came from another site: "+c.String())
		return
	}
	switch path := r.URL.Path; path {
	case "/_admin":
		// The server hands the path over unstripped; the UI lives under the
		// slash, like the guides.
		http.Redirect(w, r, pathRoot, http.StatusMovedPermanently)
	case pathRoot:
		// The signed-in home is the dashboard itself (§2: one UI).
		switch v, ok := u.visit(r, false); {
		case !ok:
			http.Redirect(w, r, dashboard.LoginPath, http.StatusSeeOther)
		case v.mustChange:
			http.Redirect(w, r, pathAccount, http.StatusSeeOther)
		default:
			http.Redirect(w, r, "/", http.StatusSeeOther)
		}
	case dashboard.LoginPath:
		u.login(w, r)
	case dashboard.LogoutPath:
		u.operator(w, r, path, http.MethodPost, false, u.logout)
	case pathConfirm:
		u.operator(w, r, path, http.MethodPost, false, u.confirm)
	case pathObjects:
		u.operator(w, r, path, http.MethodGet, true, u.objects)
	case pathSearch:
		u.operator(w, r, path, http.MethodGet, true, u.search)
	case pathBlobs:
		u.operator(w, r, path, http.MethodGet, true, u.blobs)
	case pathEvents:
		u.operator(w, r, path, http.MethodGet, true, u.events)
	case pathCleanup:
		u.operator(w, r, path, "GET, POST", true, u.cleanup)
	case pathConfig:
		u.operator(w, r, path, http.MethodGet, true, u.config)
	case pathGuides:
		u.operator(w, r, path, http.MethodGet, true, u.guides)
	case pathAccount:
		u.operator(w, r, path, "GET, POST", true, u.account)
	case pathUsers:
		u.operator(w, r, path, "GET, POST", true, u.users)
	case pathServiceAccounts:
		u.operator(w, r, path, "GET, POST", true, u.serviceAccounts)
	case pathGroups:
		u.operator(w, r, path, "GET, POST", true, u.groups)
	case pathTokens:
		u.operator(w, r, path, "GET, POST", true, u.tokens)
	case pathAccess:
		u.operator(w, r, path, http.MethodGet, true, u.access)
	case pathAudit:
		u.operator(w, r, path, http.MethodGet, true, u.auditPage)
	case pathRetention:
		u.operator(w, r, path, http.MethodGet, true, u.retention)
	case pathTunnels:
		u.operator(w, r, path, http.MethodGet, true, u.tunnels)
	default:
		// One record's page: /_admin/users/<name> and the like, with the
		// right of its list. The page looks the name up in the store: a
		// name the grammar refuses is one that does not exist.
		for _, sub := range []struct {
			base, methods string
			p             page
		}{
			{pathUsers, "GET, POST", u.user},
			{pathServiceAccounts, "GET, POST", u.serviceAccount},
			{pathGroups, "GET, POST", u.group},
			{pathAudit, http.MethodGet, u.auditFile},
			{pathRetention, "GET, POST", u.retentionRepo},
		} {
			if name, ok := strings.CutPrefix(path, sub.base+"/"); ok && name != "" && !strings.Contains(name, "/") {
				u.operator(w, r, sub.base, sub.methods, true, sub.p)
				return
			}
		}
		// A mistyped address is not a forged request: the user keeps the
		// top bar, so as not to be stranded.
		v, _ := u.visit(r, false)
		u.fail(w, v, http.StatusNotFound, "Not found", "There is no admin page at this address.")
	}
}

// operator runs an operator page, with the right of the page at base.
// Without a session, a page redirects to the login and an action (the
// confirmation, sign-out) does not exist (§5). With one, the method must be
// one the page takes, a POST must carry the session's form token (§6), a
// session that must change its password is sent to the password page (auth
// spec §7.1), and the session must have the page's right (§7.2).
func (u *UI) operator(w http.ResponseWriter, r *http.Request, base, methods string, redirect bool, p page) {
	v, ok := u.visit(r, true)
	if !ok {
		if redirect {
			http.Redirect(w, r, dashboard.LoginPath, http.StatusSeeOther)
			return
		}
		u.fail(w, nil, http.StatusNotFound, "Not found", "There is no admin page at this address.")
		return
	}
	// The method, the form and the token are refused without the session's
	// token on the page: until the token has been checked, the request may
	// have been sent by another site.
	if !slices.Contains(strings.Split(methods, ", "), r.Method) {
		w.Header().Set("Allow", methods)
		u.fail(w, nil, http.StatusMethodNotAllowed, "Method not allowed", "This page takes "+methods+".")
		return
	}
	if r.Method == http.MethodPost {
		r.Body = http.MaxBytesReader(w, r.Body, maxFormBytes)
		if err := r.ParseForm(); err != nil {
			status := http.StatusBadRequest
			var tooBig *http.MaxBytesError
			if errors.As(err, &tooBig) {
				status = http.StatusRequestEntityTooLarge
			}
			u.fail(w, nil, status, "Form refused", "The form could not be read.")
			return
		}
		if !validToken(v.token, r.PostForm.Get(dashboard.TokenField)) {
			u.log.Warn("the admin UI refused a form without its session's token", "client", u.clientAddr(r), "path", r.URL.Path)
			u.fail(w, nil, http.StatusForbidden, "Form refused",
				"This form did not come from this session's pages. Go back, reload the page and try again.")
			return
		}
	}
	if v.mustChange && base != pathAccount && base != dashboard.LogoutPath {
		http.Redirect(w, r, pathAccount, http.StatusSeeOther)
		return
	}
	if need := rightOf[base]; !u.allows(v, need) {
		why := "This page needs the admin right."
		if need == reader {
			why = "This page needs read on at least one repo, which none of your groups gives."
		}
		u.fail(w, v, http.StatusForbidden, "Refused", why)
		return
	}
	p(w, r, v)
}

func (u *UI) clientAddr(r *http.Request) string {
	if u.d.ClientAddr != nil {
		return u.d.ClientAddr(r)
	}
	if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
		return host
	}
	return r.RemoteAddr
}

func (u *UI) now() time.Time { return u.d.Now() }

// status is the dashboard's document as the visit may see it: the Status
// closure gives the whole of it, and dashboard.Filter keeps the repos the
// visit can read, their events and the instance's, and what is an admin's
// alone (the token events) for an admin (auth spec §6.5). One rule for /,
// /_status, MCP and these pages.
func (u *UI) status(v *visit) dashboard.StatusDoc {
	if u.d.Status == nil {
		return dashboard.StatusDoc{}
	}
	doc, _ := dashboard.Filter(u.d.Status(), u.az, v.caller.Principal, u.now(), dashboard.ViewStandard)
	return doc
}

//go:embed templates/*.tmpl
var templateFS embed.FS

// pageNames are the templates of §5 and of auth spec §7.2, one per page, each
// parsed over the layout and the partials (the pieces several pages share)
// so that it defines only its "content".
var pageNames = []string{
	"login", "message", "notready", "objects", "search", "confirm", "result",
	"blobs", "events", "cleanup", "config", "guides",
	"account", "users", "user", "serviceaccounts", "serviceaccount", "groups", "group",
	"tokens", "tokencreated", "access", "audit", "delete",
	"retention", "retentionrepo", "retentionrun", "tunnels",
}

var funcs = template.FuncMap{
	// unitTable gives the retention page's unit rows the form token and the
	// action their hold, release, yank and unyank forms post to, and whether
	// the repo's units are PyPI versions, which have a yank column, npm
	// versions or OCI tags and manifests, which have columns of their own,
	// and its writes frozen, which leaves the yank column without forms.
	"unitTable": func(rows []unitRow, csrf, action string, pypi, npm, oci, frozen bool) unitTable {
		return unitTable{Rows: rows, CSRF: csrf, Action: action, PyPI: pypi, NPM: npm, OCI: oci, Frozen: frozen}
	},
	// objects says "1 object" and "3 objects". Counts on these pages are
	// plain integers: "5000 or more" must read as the bound it is.
	"objects": func(n int) string {
		if n == 1 {
			return "1 object"
		}
		return strconv.Itoa(n) + " objects"
	},
}

var pages = func() map[string]*template.Template {
	layout := template.Must(template.New("layout.tmpl").Funcs(funcs).ParseFS(templateFS, "templates/layout.tmpl", "templates/partials.tmpl"))
	out := make(map[string]*template.Template, len(pageNames))
	for _, name := range pageNames {
		out[name] = template.Must(template.Must(layout.Clone()).ParseFS(templateFS, "templates/"+name+".tmpl"))
	}
	return out
}()

// view is what every template is executed with: the layout's part (the
// title, the top bar, the stylesheet) and the page's own data.
type view struct {
	Title string
	// Nav is the top bar entry of this page, "" for none.
	Nav string
	// Token is the session's form token. The layout draws the top bar only
	// when there is one: the login page and a signed-out error have none.
	// render sets it, and the links, from who.
	Token  string
	Links  []dashboard.NavLink
	Logout string
	CSS    template.CSS
	Page   any
	// who is the visit the page is rendered for; nil for none.
	who *visit
}

// css is the dashboard's sheet and the few rules only these pages need.
var css = template.CSS(dashboard.CSS + extraCSS)

// extraCSS styles what only the admin pages have: filters, the checkbox
// column, confirmation and report lists.
const extraCSS = `
.panel { background: var(--panel); border: 1px solid var(--line); border-radius: 8px;
  padding: 1rem 1.15rem 1.25rem; margin-bottom: 1.25rem; }
.panel h1 { margin-bottom: 0.75rem; }
.scroll { overflow-x: auto; }
form.filters { display: flex; flex-wrap: wrap; gap: 0.5rem 0.9rem; align-items: flex-end; margin-bottom: 1rem; }
form.filters label { display: flex; flex-direction: column; gap: 0.15rem; font-size: 0.78rem; color: var(--dim); }
form.filters label.check { flex-direction: row; align-items: center; gap: 0.35rem; }
.actions { display: flex; flex-wrap: wrap; align-items: center; gap: 0.5rem 0.75rem; margin-top: 1rem; }
td.key, li.key { overflow-wrap: anywhere; font: 13px/1.45 ui-monospace, SFMono-Regular, Menlo, Consolas, monospace; }
ul.keys { padding-left: 1.1rem; max-height: 24rem; overflow-y: auto; }
.notice { padding: 0.6rem 0.8rem; border: 1px solid var(--line); border-radius: 6px; margin: 0 0 1rem; }
.notice.warn { color: var(--warn); border-color: var(--warn); }
dl.report { display: grid; grid-template-columns: max-content 1fr; gap: 0.3rem 1.2rem; margin: 0; }
dl.report dt { color: var(--dim); }
dl.report dd { margin: 0; font-variant-numeric: tabular-nums; overflow-wrap: anywhere; }
.login { max-width: 24rem; margin: 3rem auto; }
.login form { display: flex; flex-direction: column; gap: 0.75rem; margin: 1rem 0; }
.login label { display: flex; flex-direction: column; gap: 0.25rem; }
select { padding: 0.3rem 0.5rem; border: 1px solid var(--line); border-radius: 6px; background: var(--bg); color: var(--ink); }
.notice:not(.warn) { color: var(--accent); border-color: var(--accent); }
/* A new token's secret and the snippets that carry it (auth spec §7.2): the
   page has no script, so no copy button; one click selects the whole block,
   ready to copy. */
pre.secret { user-select: all; -webkit-user-select: all; white-space: pre-wrap; overflow-wrap: anywhere; }
details.panel > summary { cursor: pointer; }
`

// render executes a page into memory first, as the dashboard does: a
// failure half way must not leave half a page under a 200.
func (u *UI) render(w http.ResponseWriter, status int, name string, v view) {
	v.CSS, v.Logout = css, dashboard.LogoutPath
	if v.who != nil {
		v.Token, v.Links = v.who.token, u.nav(v.who)
	}
	var b bytes.Buffer
	if err := pages[name].ExecuteTemplate(&b, "layout", v); err != nil {
		u.log.Error("adminui: a page could not be rendered", "page", name, "err", err)
		http.Error(w, "adminui: the page could not be rendered", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	w.Write(b.Bytes())
}

// messagePage is a page that says one thing: a refusal, an error, "nothing
// to do".
type messagePage struct {
	Heading, Text, Back string
}

// fail answers with a message page. v is the visit when the page may carry
// the top bar, nil when it must not: a refusal of a request that may have
// been forged (another site, a wrong method, a form without its token) never
// writes the session's token into its answer.
func (u *UI) fail(w http.ResponseWriter, v *visit, status int, heading, text string) {
	u.render(w, status, "message", view{Title: heading, who: v, Page: messagePage{Heading: heading, Text: text}})
}

// notReadyPage says that the index is being rebuilt (§5) and offers the
// walk: Walk is a listing's own address asking for a walk of the store, and
// Fields are an action's form, posted back to the confirmation with the
// walk asked for. Neither is set where no walk applies (a cleanup). Back
// returns to where the operator came from.
type notReadyPage struct {
	Walk   string
	Fields []field
	Back   string
}

// notReady reports whether an error is the index rebuilding.
func notReady(err error) (notReadyPage, bool) {
	return notReadyPage{}, errors.Is(err, admin.ErrIndexNotReady)
}

// serviceFailed renders an error of the service: ErrIndexNotReady as the
// page that offers the walk, ErrInvalid as a 400 with the service's own
// sentence, ErrUnavailable (a piece this instance does not run) as a 503
// with its sentence, as the API answers it; authz's refusals as theirs
// (authFailed); anything else as a 500 with the error.
func (u *UI) serviceFailed(w http.ResponseWriter, v *visit, err error, walk, back string) {
	if nr, ok := notReady(err); ok {
		nr.Walk, nr.Back = walk, back
		u.render(w, http.StatusServiceUnavailable, "notready", view{Title: "Index rebuilding", who: v, Page: nr})
		return
	}
	switch {
	case errors.Is(err, admin.ErrInvalid):
		u.render(w, http.StatusBadRequest, "message", view{Title: "Invalid request", who: v,
			Page: messagePage{Heading: "Invalid request", Text: invalidText(err), Back: back}})
	case errors.Is(err, admin.ErrUnavailable):
		u.render(w, http.StatusServiceUnavailable, "message", view{Title: "Unavailable", who: v,
			Page: messagePage{Heading: "Unavailable", Text: strings.TrimPrefix(err.Error(), admin.ErrUnavailable.Error()+": "), Back: back}})
	case u.authFailed(w, v, err, back):
	default:
		u.log.Error("adminui: the admin service failed", "err", err)
		u.render(w, http.StatusInternalServerError, "message", view{Title: "Failed", who: v,
			Page: messagePage{Heading: "The request failed", Text: err.Error(), Back: back}})
	}
}

// authFailed renders authz's refusals, and reports whether err was one
// (auth spec §7.2): ErrForbidden is a 403 with authz's sentence, ErrNotFound
// a 404, ErrInvalid a 400, ErrAuditUnavailable a 503 that names the audit
// log, since nothing was done for want of its record (§8.4).
func (u *UI) authFailed(w http.ResponseWriter, v *visit, err error, back string) bool {
	var status int
	heading := "Refused"
	switch {
	case errors.Is(err, authz.ErrAuditUnavailable):
		u.log.Error("adminui: a change was refused: the audit log cannot be written", "err", err)
		u.render(w, http.StatusServiceUnavailable, "message", view{Title: "Audit log unavailable", who: v,
			Page: messagePage{Heading: "Audit log unavailable", Back: back,
				Text: "The audit log cannot be written, so nothing was changed: every change must be recorded before it counts. " +
					"Check the disk that holds the data directory's audit/ directory, and the log stream, then try again."}})
		return true
	case errors.Is(err, authz.ErrAuditUnrecorded):
		u.log.Error("adminui: a change was applied, but the audit log could not record it", "err", err)
		u.render(w, http.StatusServiceUnavailable, "message", view{Title: "Audit log unavailable", who: v,
			Page: messagePage{Heading: "Audit log unavailable", Back: back,
				Text: "The change is applied, but the audit log could not record it: it takes access away, which is never undone for want of a record. " +
					"The log stream holds the record. Check the disk that holds the data directory's audit/ directory."}})
		return true
	case errors.Is(err, authz.ErrForbidden):
		status = http.StatusForbidden
	case errors.Is(err, authz.ErrNotFound):
		status, heading = http.StatusNotFound, "Not found"
	case errors.Is(err, authz.ErrInvalid):
		status, heading = http.StatusBadRequest, "Invalid request"
	default:
		return false
	}
	u.render(w, status, "message", view{Title: heading, who: v, Page: messagePage{Heading: heading, Text: sentence(err), Back: back}})
	return true
}

// sentence is an error as a line of a page: authz's own sentence, with a
// capital and a full stop.
func sentence(err error) string {
	s := err.Error()
	if s == "" {
		return s
	}
	s = strings.ToUpper(s[:1]) + s[1:]
	if !strings.HasSuffix(s, ".") {
		s += "."
	}
	return s
}

// invalidText is the service's sentence without the "admin: invalid
// request: " it is wrapped in: the operator reads what was wrong, as the
// API's 400 says it.
func invalidText(err error) string {
	return strings.TrimPrefix(err.Error(), admin.ErrInvalid.Error()+": ")
}

// statusOf maps a service error onto a status, as the API does.
func statusOf(err error) int {
	switch {
	case errors.Is(err, admin.ErrIndexNotReady), errors.Is(err, admin.ErrUnavailable), errors.Is(err, authz.ErrAuditUnavailable):
		return http.StatusServiceUnavailable
	case errors.Is(err, admin.ErrInvalid), errors.Is(err, authz.ErrInvalid):
		return http.StatusBadRequest
	case errors.Is(err, authz.ErrForbidden):
		return http.StatusForbidden
	case errors.Is(err, authz.ErrNotFound):
		return http.StatusNotFound
	}
	return http.StatusInternalServerError
}

// Listing bounds (§5): 200 rows by default and at most 5000, the count on a
// confirmation page is bounded by the same figure, and a confirmation names
// at most maxShown keys.
const (
	defaultLimit = 200
	maxLimit     = 5000
	countCap     = maxLimit
	maxShown     = 100
)

// limitOf parses a listing's limit. Zero, which the API reads as "no
// limit", is refused: every list of the UI is bounded (§5).
func limitOf(s string) (int, string) {
	if s == "" {
		return defaultLimit, ""
	}
	n, err := strconv.Atoi(s)
	if err != nil || n < 1 || n > maxLimit {
		return defaultLimit, fmt.Sprintf("The limit must be a number of rows from 1 to %d.", maxLimit)
	}
	return n, ""
}

// walkAsked reports whether a listing asks for a walk of the store.
func walkAsked(s string) bool {
	switch s {
	case "1", "true", "yes", "on":
		return true
	}
	return false
}

// withWalk is a listing's own address asking for a walk of the store: the
// offer of the page that says the index is being rebuilt.
func withWalk(r *http.Request) string {
	q := r.URL.Query()
	q.Set("walk", "1")
	return r.URL.Path + "?" + q.Encode()
}
