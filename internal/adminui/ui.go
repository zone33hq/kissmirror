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

	"github.com/jonhicks/kissmirror/internal/admin"
	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/dashboard"
	"github.com/jonhicks/kissmirror/internal/guides"
	"github.com/jonhicks/kissmirror/internal/limiter"
	"github.com/jonhicks/kissmirror/internal/metrics"
)

// Paths of the UI (§5). The server mounts the handler at /_admin and
// /_admin/ without stripping the prefix, so the handler matches whole paths
// and the links it writes need no other prefix, as the guides' do.
const (
	pathRoot    = "/_admin/"
	pathConfirm = "/_admin/confirm"
	pathObjects = "/_admin/objects"
	pathSearch  = "/_admin/search"
	pathBlobs   = "/_admin/blobs"
	pathEvents  = "/_admin/events"
	pathCleanup = "/_admin/cleanup"
	pathConfig  = "/_admin/config"
	pathGuides  = "/_admin/guides"
)

// cookieName is the session cookie of §6.
const cookieName = "kissmirror_admin"

// Body bounds. A sign-in is one field; a confirmation carries at most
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

// Deps are what the UI is built from. Config and Service are needed for
// anything to work; Status and Guides may be nil, and the pages that read
// them say they have nothing to show, as the dashboard does for an instance
// that is still starting.
type Deps struct {
	Config *config.Config
	// Auth checks a sign-in. Nil is the password of Config.AdminUI, which is
	// the only implementation in this step (§6). With neither, there is no
	// UI: every path answers 404 (§4).
	Auth    Authenticator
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
	// limiter counts failures by. It is a function because this package
	// must not import the server, which mounts it. Nil: the connection's
	// own address.
	ClientAddr func(*http.Request) string
	// Events is the ring /_status and the events page read. A sign-in that
	// sent the password in clear is recorded there, once (§4); nil records
	// nothing, and the log line is still written.
	Events *metrics.Events
	Logger *slog.Logger
	Now    func() time.Time
	// LimiterWait is the wait after five failures; 10 s by default, tests shorten it (spec §10).
	LimiterWait time.Duration
}

// UI is the admin web UI. It implements dashboard.Operator, so that the
// dashboard renders its signed-in variant for a session, and
// dashboard.FormTokens, so that the dashboard's sign-out form carries the
// session's token.
type UI struct {
	d        Deps
	auth     Authenticator // nil: there is no UI (§4)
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

// New builds the UI. It never fails: a UI without a password is a UI that
// answers 404 everywhere, which is what §4 asks of an instance without one.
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
	u := &UI{d: d, auth: d.Auth, log: d.Logger}
	hours := defaultSessionHours
	if d.Config != nil {
		if d.Config.AdminUI.SessionHours > 0 {
			hours = d.Config.AdminUI.SessionHours
		}
		if u.auth == nil && d.Config.AdminUI.Enabled() {
			u.auth = PasswordAuthenticator(d.Config.AdminUI.Password())
		}
	}
	u.sessions = newSessions(time.Duration(hours)*time.Hour, d.Now)
	u.limit = limiter.New(d.Now, d.LimiterWait)
	return u
}

// Handler serves everything under /_admin/.
func (u *UI) Handler() http.Handler { return http.HandlerFunc(u.serve) }

// SignedIn reports whether a request carries a live session. It is the
// dashboard's question on every refresh, so it does not count as activity
// (see sessions.peek).
func (u *UI) SignedIn(r *http.Request) bool {
	_, ok := u.peek(r)
	return ok
}

// FormToken is the request's session token, for the dashboard's sign-out
// form; "" without a session.
func (u *UI) FormToken(r *http.Request) string {
	token, _ := u.peek(r)
	return token
}

func (u *UI) peek(r *http.Request) (string, bool) {
	if u.auth == nil {
		return "", false
	}
	c, err := r.Cookie(cookieName)
	if err != nil {
		return "", false
	}
	return u.sessions.peek(c.Value)
}

// touch is peek for an operator's action, which extends the session.
func (u *UI) touch(r *http.Request) (string, bool) {
	c, err := r.Cookie(cookieName)
	if err != nil {
		return "", false
	}
	return u.sessions.touch(c.Value)
}

// page is one operator page: the handler of a path once the session, the
// method and the form token have been checked.
type page func(w http.ResponseWriter, r *http.Request, token string)

func (u *UI) serve(w http.ResponseWriter, r *http.Request) {
	if u.auth == nil {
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
		u.fail(w, "", http.StatusMethodNotAllowed, "Method not allowed", "The admin UI answers GET and POST only.")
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
		u.fail(w, "", http.StatusForbidden, "Refused", "This request came from another site: "+c.String())
		return
	}
	switch r.URL.Path {
	case "/_admin":
		// The server hands the path over unstripped; the UI lives under the
		// slash, like the guides.
		http.Redirect(w, r, pathRoot, http.StatusMovedPermanently)
	case pathRoot:
		// The signed-in home is the dashboard itself (§2: one UI).
		if _, ok := u.peek(r); ok {
			http.Redirect(w, r, "/", http.StatusSeeOther)
			return
		}
		http.Redirect(w, r, dashboard.LoginPath, http.StatusSeeOther)
	case dashboard.LoginPath:
		u.login(w, r)
	case dashboard.LogoutPath:
		u.operator(w, r, http.MethodPost, false, u.logout)
	case pathConfirm:
		u.operator(w, r, http.MethodPost, false, u.confirm)
	case pathObjects:
		u.operator(w, r, http.MethodGet, true, u.objects)
	case pathSearch:
		u.operator(w, r, http.MethodGet, true, u.search)
	case pathBlobs:
		u.operator(w, r, http.MethodGet, true, u.blobs)
	case pathEvents:
		u.operator(w, r, http.MethodGet, true, u.events)
	case pathCleanup:
		u.operator(w, r, "GET, POST", true, u.cleanup)
	case pathConfig:
		u.operator(w, r, http.MethodGet, true, u.config)
	case pathGuides:
		u.operator(w, r, http.MethodGet, true, u.guides)
	default:
		// A mistyped address is not a forged request: the operator keeps the
		// top bar, so as not to be stranded.
		token, _ := u.peek(r)
		u.fail(w, token, http.StatusNotFound, "Not found", "There is no admin page at this address.")
	}
}

// operator runs an operator page. Without a session, a page redirects to the
// login and an action (the confirmation, sign-out) does not exist (§5). With
// one, the method must be one the page takes, and a POST must carry the
// session's form token (§6).
func (u *UI) operator(w http.ResponseWriter, r *http.Request, methods string, redirect bool, p page) {
	token, ok := u.touch(r)
	if !ok {
		if redirect {
			http.Redirect(w, r, dashboard.LoginPath, http.StatusSeeOther)
			return
		}
		u.fail(w, "", http.StatusNotFound, "Not found", "There is no admin page at this address.")
		return
	}
	// The method, the form and the token are refused without the session's
	// token on the page: until the token has been checked, the request may
	// have been sent by another site.
	if !slices.Contains(strings.Split(methods, ", "), r.Method) {
		w.Header().Set("Allow", methods)
		u.fail(w, "", http.StatusMethodNotAllowed, "Method not allowed", "This page takes "+methods+".")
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
			u.fail(w, "", status, "Form refused", "The form could not be read.")
			return
		}
		if !validToken(token, r.PostForm.Get(dashboard.TokenField)) {
			u.log.Warn("the admin UI refused a form without its session's token", "client", u.clientAddr(r), "path", r.URL.Path)
			u.fail(w, "", http.StatusForbidden, "Form refused",
				"This form did not come from this session's pages. Go back, reload the page and try again.")
			return
		}
	}
	p(w, r, token)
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

func (u *UI) status() dashboard.StatusDoc {
	if u.d.Status == nil {
		return dashboard.StatusDoc{}
	}
	return u.d.Status()
}

//go:embed templates/*.tmpl
var templateFS embed.FS

// pageNames are the templates of §5, one per page, each parsed over the
// layout so that it defines only its "content".
var pageNames = []string{
	"login", "message", "notready", "objects", "search", "confirm", "result",
	"blobs", "events", "cleanup", "config", "guides",
}

var funcs = template.FuncMap{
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
	layout := template.Must(template.New("layout.tmpl").Funcs(funcs).ParseFS(templateFS, "templates/layout.tmpl"))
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
	Token  string
	Links  []dashboard.NavLink
	Logout string
	CSS    template.CSS
	Page   any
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
`

// render executes a page into memory first, as the dashboard does: a
// failure half way must not leave half a page under a 200.
func (u *UI) render(w http.ResponseWriter, status int, name string, v view) {
	v.CSS, v.Logout = css, dashboard.LogoutPath
	if v.Token != "" {
		v.Links = dashboard.OperatorNav()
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

// fail answers with a message page. token is the session's form token when
// the page may carry the top bar, "" when it must not: a refusal of a
// request that may have been forged (another site, a wrong method, a form
// without its token) never writes the token into its answer.
func (u *UI) fail(w http.ResponseWriter, token string, status int, heading, text string) {
	u.render(w, status, "message", view{Title: heading, Token: token, Page: messagePage{Heading: heading, Text: text}})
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
// with its sentence, as the API answers it, anything else as a 500 with the
// error.
func (u *UI) serviceFailed(w http.ResponseWriter, token string, err error, walk, back string) {
	if nr, ok := notReady(err); ok {
		nr.Walk, nr.Back = walk, back
		u.render(w, http.StatusServiceUnavailable, "notready", view{Title: "Index rebuilding", Token: token, Page: nr})
		return
	}
	switch {
	case errors.Is(err, admin.ErrInvalid):
		u.render(w, http.StatusBadRequest, "message", view{Title: "Invalid request", Token: token,
			Page: messagePage{Heading: "Invalid request", Text: invalidText(err), Back: back}})
	case errors.Is(err, admin.ErrUnavailable):
		u.render(w, http.StatusServiceUnavailable, "message", view{Title: "Unavailable", Token: token,
			Page: messagePage{Heading: "Unavailable", Text: strings.TrimPrefix(err.Error(), admin.ErrUnavailable.Error()+": "), Back: back}})
	default:
		u.log.Error("adminui: the admin service failed", "err", err)
		u.render(w, http.StatusInternalServerError, "message", view{Title: "Failed", Token: token,
			Page: messagePage{Heading: "The request failed", Text: err.Error(), Back: back}})
	}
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
	case errors.Is(err, admin.ErrIndexNotReady), errors.Is(err, admin.ErrUnavailable):
		return http.StatusServiceUnavailable
	case errors.Is(err, admin.ErrInvalid):
		return http.StatusBadRequest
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
