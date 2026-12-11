package adminui

import (
	"errors"
	"net/http"
	"strings"

	"github.com/zone33hq/kissmirror/internal/auth"
	"github.com/zone33hq/kissmirror/internal/authz"
	"github.com/zone33hq/kissmirror/internal/dashboard"
	"github.com/zone33hq/kissmirror/internal/guides"
	"github.com/zone33hq/kissmirror/internal/limiter"
	"github.com/zone33hq/kissmirror/internal/metrics"
)

// loginPage is the sign-in form (auth spec §7.1). Refused is the one line a
// failure gets: nothing says whether the name exists, whether the password
// was close, or how many attempts are left (§5). Closed says that no account
// can sign in yet, neither root nor a user, and there is then no form: the
// page says how to create the first user (§10).
type loginPage struct {
	Name    string
	Refused string
	Closed  bool
}

// The sentences of the sign-in page.
const (
	loginRefused = "The name or password was not accepted."
	loginAudit   = "The sign-in could not be recorded in the audit log, so it was refused: every sign-in must be recorded. " +
		"Check the disk that holds the data directory's audit/ directory."
)

// loginForm is the form as it is first shown: the name is root while root is
// the only account there is.
func (u *UI) loginForm() loginPage {
	users := len(u.az.Snapshot().Users())
	p := loginPage{Closed: !u.az.RootEnabled() && users == 0}
	if u.az.RootEnabled() && users == 0 {
		p.Name = auth.RootName
	}
	return p
}

// login is GET and POST /_admin/login (§5, §6, auth spec §7.1).
func (u *UI) login(w http.ResponseWriter, r *http.Request) {
	if v, ok := u.visit(r, false); ok {
		if v.mustChange {
			http.Redirect(w, r, pathAccount, http.StatusSeeOther)
			return
		}
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	p := u.loginForm()
	if r.Method == http.MethodGet {
		u.render(w, http.StatusOK, "login", view{Title: "Sign in", Page: p})
		return
	}
	if p.Closed {
		// Nothing can succeed, so nothing is checked, counted or audited.
		u.render(w, http.StatusForbidden, "login", view{Title: "Sign in", Page: p})
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxLoginBytes)
	if err := r.ParseForm(); err != nil {
		p.Refused = "The form could not be read."
		u.render(w, http.StatusBadRequest, "login", view{Title: "Sign in", Page: p})
		return
	}
	// The name tried is shown again in the form, escaped like everything
	// else; the password never is.
	p.Name = strings.TrimSpace(r.PostForm.Get("name"))
	if r.PostForm.Has("password") && !u.overTLS(r) {
		u.warnPlainHTTP()
	}
	addr := u.clientAddr(r)
	// The wait comes before the check and whatever the password: an
	// address past the limit learns nothing faster by guessing right (§6).
	// The name tried is counted too, so that an account under attack is
	// held whatever the address (auth spec §19).
	if err := u.limit.Hold(r.Context(), addr, p.Name); err != nil {
		if errors.Is(err, limiter.ErrTooManyAttempts) {
			u.log.Warn("the admin UI refused a sign-in: too many attempts waiting", "client", addr, "name", p.Name)
			p.Refused = "Too many attempts from this address or on this account are waiting. Try again in a minute."
			u.render(w, http.StatusTooManyRequests, "login", view{Title: "Sign in", Page: p})
		}
		// Otherwise the client went away while it waited: nobody to answer.
		return
	}
	// The password is read here and passed to the authenticator, and goes
	// nowhere else: not into a log line, an error or the page (§9). The
	// authenticator audits the attempt.
	who, mustChange, err := u.auth.Login(r.Context(), p.Name, r.PostForm.Get("password"), addr)
	switch {
	case errors.Is(err, authz.ErrAuditUnavailable):
		// Not a wrong password: the limiter does not count it.
		u.log.Error("the admin UI refused a sign-in: the audit log cannot be written", "client", addr, "err", err)
		p.Refused = loginAudit
		u.render(w, http.StatusServiceUnavailable, "login", view{Title: "Sign in", Page: p})
		return
	case err != nil:
		u.limit.Failed(addr, p.Name)
		u.log.Warn("the admin UI refused a sign-in", "client", addr)
		p.Refused = loginRefused
		u.render(w, http.StatusForbidden, "login", view{Title: "Sign in", Page: p})
		return
	}
	u.limit.Succeeded(addr, p.Name)
	s := u.sessions.create(who)
	http.SetCookie(w, u.cookie(r, s.id, false))
	u.log.Info("signed in to the admin UI", "name", who.Name, "kind", string(who.Kind), "client", addr)
	if mustChange {
		http.Redirect(w, r, pathAccount, http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

// logout is POST /_admin/logout: the session ends on the server and the
// cookie is cleared (§6); the sign-out is audited, best effort (auth §8.2).
func (u *UI) logout(w http.ResponseWriter, r *http.Request, v *visit) {
	u.sessions.end(v.id)
	u.az.Logout(r.Context(), v.caller)
	http.SetCookie(w, u.cookie(r, "", true))
	u.log.Info("signed out of the admin UI", "name", v.caller.Principal.Name, "client", v.caller.IP)
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

// renew replaces the visit's session with a new one for the same principal,
// begun now: what a user's own password change leaves them with, since the
// change ends every session begun before it (auth spec §7.1).
func (u *UI) renew(w http.ResponseWriter, r *http.Request, v *visit) {
	u.sessions.end(v.id)
	s := u.sessions.create(v.caller.Principal)
	http.SetCookie(w, u.cookie(r, s.id, false))
}

// cookie is the session cookie of §6: HttpOnly, SameSite=Strict, Path=/,
// Secure when the request arrived over TLS, and no Max-Age, so that it ends
// with the browser. Path is / rather than /_admin/ because the dashboard at /
// asks for the session too. clear makes the cookie that deletes it.
func (u *UI) cookie(r *http.Request, value string, clear bool) *http.Cookie {
	c := &http.Cookie{
		Name: cookieName, Value: value, Path: "/",
		HttpOnly: true, SameSite: http.SameSiteStrictMode,
		Secure: u.overTLS(r),
	}
	if clear {
		c.MaxAge = -1
	}
	return c
}

// overTLS reports whether the request arrived over TLS: the listener's own,
// or a reverse proxy's in `trusted_proxies` that says so in
// X-Forwarded-Proto. Behind a proxy that terminates TLS the listener itself
// speaks plain HTTP while the browser's leg is encrypted, so the listener's
// configuration cannot answer (§6). The scheme is the one the guides are
// written for, derived in one place.
func (u *UI) overTLS(r *http.Request) bool {
	return strings.HasPrefix(guides.HostFrom(r, u.d.Trusted), "https://")
}

// warnPlainHTTP logs and records, once per instance, that a password was
// sent in clear (§4). It is called for every sign-in that carried one and did
// not arrive over TLS, whether the password was right or wrong, because it
// crossed the network either way; and only then, so that an instance behind
// a proxy that terminates TLS never shows it. The sentence is the
// dashboard's, which leaves the event off its signed-out page.
func (u *UI) warnPlainHTTP() {
	u.plainHTTP.Do(func() {
		u.log.Warn(dashboard.AdminUIPlainHTTP)
		if u.d.Events != nil {
			u.d.Events.Add(metrics.Event{Level: "warn", Message: dashboard.AdminUIPlainHTTP})
		}
	})
}

// The dashboard asks the UI through these two interfaces.
var (
	_ dashboard.Operator   = (*UI)(nil)
	_ dashboard.FormTokens = (*UI)(nil)
)
