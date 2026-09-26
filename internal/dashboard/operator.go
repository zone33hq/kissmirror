package dashboard

import "net/http"

// The admin UI's paths and form field that the signed-in dashboard needs to
// draw its top bar (step-3 spec §5). They live here rather than in adminui
// because adminui imports this package, not the other way round.
const (
	// LoginPath is where the signed-out page's "Sign in" link goes.
	LoginPath = "/_admin/login"
	// LogoutPath takes the top bar's sign-out form, a POST.
	LogoutPath = "/_admin/logout"
	// TokenField is the name of the per-session form token every POST form
	// carries (step-3 spec §6).
	TokenField = "csrf"
)

// AdminUIPlainHTTP is the warning of step-3 spec §4: the admin UI logs it and
// records it as an event, once per instance, when a sign-in arrived without
// TLS, neither the listener's nor that of a trusted proxy forwarding
// X-Forwarded-Proto: https, so that a password really crossed the network in
// clear. It lives here, like config.AdminNotLoopback lives in the
// configuration, so that the one sentence is written once: the signed-out
// page leaves this event out ("the dashboard's signed-out page carries no
// hint of it"), and it can only recognise the event by its text.
const AdminUIPlainHTTP = "the admin UI was signed in to over plain HTTP: the password travelled in clear on the network; put TLS on the listener, or in front of it with the proxy in trusted_proxies forwarding X-Forwarded-Proto"

// NavLink is one entry of the operator's top bar.
type NavLink struct {
	Name, URL string
}

// OperatorNav is the top bar of the signed-in pages, in the order of the
// step-3 spec §5, without sign-out, which is a form. The dashboard and every
// admin UI page draw it from this one list, so that the two cannot drift. It
// returns a fresh slice, so that no caller can change it for the others.
func OperatorNav() []NavLink {
	return []NavLink{
		{"objects", "/_admin/objects"},
		{"search", "/_admin/search"},
		{"blobs", "/_admin/blobs"},
		{"events", "/_admin/events"},
		{"cleanup", "/_admin/cleanup"},
		{"configuration", "/_admin/config"},
		{"guides", "/_admin/guides"},
	}
}

// FormTokens is implemented by an Operator whose forms carry a per-session
// token (step-3 spec §6): the signed-in page's sign-out form is one of them,
// and it can only carry the token the UI hands out. It is a separate
// interface, asked for by type assertion, so that Operator stays the one
// question the page needs to decide which variant to render.
type FormTokens interface {
	// FormToken is the request's session token, "" without a session.
	FormToken(r *http.Request) string
}
