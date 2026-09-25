package adminui

import (
	"errors"
	"net/http"

	"github.com/jonhicks/kissmirror/internal/dashboard"
)

// loginPage is the sign-in form. Refused is the one line a failure gets:
// nothing says whether the password was close, or how many attempts are
// left (§5).
type loginPage struct {
	Refused string
}

// login is GET and POST /_admin/login (§5, §6).
func (u *UI) login(w http.ResponseWriter, r *http.Request) {
	if _, ok := u.peek(r); ok {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	if r.Method == http.MethodGet {
		u.render(w, http.StatusOK, "login", view{Title: "Sign in"})
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxLoginBytes)
	if err := r.ParseForm(); err != nil {
		u.render(w, http.StatusBadRequest, "login", view{Title: "Sign in", Page: loginPage{Refused: "The form could not be read."}})
		return
	}
	addr := u.clientAddr(r)
	// The wait comes before the check and whatever the password: an
	// address past the limit learns nothing faster by guessing right (§6).
	if err := u.limiter.hold(r.Context(), addr); err != nil {
		if errors.Is(err, errTooManyAttempts) {
			u.log.Warn("the admin UI refused a sign-in: too many attempts waiting", "client", addr)
			u.render(w, http.StatusTooManyRequests, "login", view{Title: "Sign in",
				Page: loginPage{Refused: "Too many attempts from this address are waiting. Try again in a minute."}})
		}
		// Otherwise the client went away while it waited: nobody to answer.
		return
	}
	// The password is read here and passed to the authenticator, and goes
	// nowhere else: not into a log line, an error or the page (§9).
	if !u.auth.Authenticate(r.Context(), r.PostForm.Get("password")) {
		u.limiter.failed(addr)
		u.log.Warn("the admin UI refused a sign-in", "client", addr)
		u.render(w, http.StatusForbidden, "login", view{Title: "Sign in", Page: loginPage{Refused: "The password was not accepted."}})
		return
	}
	u.limiter.succeeded(addr)
	s := u.sessions.create()
	http.SetCookie(w, u.cookie(s.id, false))
	u.log.Info("an operator signed in to the admin UI", "client", addr)
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

// logout is POST /_admin/logout: the session ends on the server and the
// cookie is cleared (§6).
func (u *UI) logout(w http.ResponseWriter, r *http.Request, _ string) {
	if c, err := r.Cookie(cookieName); err == nil {
		u.sessions.end(c.Value)
	}
	http.SetCookie(w, u.cookie("", true))
	u.log.Info("an operator signed out of the admin UI", "client", u.clientAddr(r))
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

// cookie is the session cookie of §6: HttpOnly, SameSite=Strict, Path=/,
// Secure when the listener has TLS, and no Max-Age, so that it ends with the
// browser. Path is / rather than /_admin/ because the dashboard at / asks
// for the session too. clear makes the cookie that deletes it.
func (u *UI) cookie(value string, clear bool) *http.Cookie {
	c := &http.Cookie{
		Name: cookieName, Value: value, Path: "/",
		HttpOnly: true, SameSite: http.SameSiteStrictMode,
		Secure: u.d.Config != nil && u.d.Config.TLS.Enabled(),
	}
	if clear {
		c.MaxAge = -1
	}
	return c
}

// The dashboard asks the UI through these two interfaces.
var (
	_ dashboard.Operator   = (*UI)(nil)
	_ dashboard.FormTokens = (*UI)(nil)
)
