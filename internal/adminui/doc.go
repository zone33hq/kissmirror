// Package adminui is the admin web UI of the step-3 spec: the pages under
// /_admin/ on the main listener (§5, §6), and, since the auth spec, the
// pages of people and credentials: My account, Users, Service accounts,
// Groups, Tokens, Access and Audit (auth spec §7.2).
//
// # Who is signed in, and what they may do
//
// A sign-in is a name and a password, checked by an Authenticator: the
// step-3 seam, which *authz.Service now implements (root with the configured
// password, a user with theirs, every attempt audited); a test or, later, a
// directory can put another behind it. A session holds a name and a kind,
// never rights: every request reads the principal's rights from the store's
// current snapshot, and a session whose user was disabled, deleted or had
// their password changed since it began is ended on its next request (auth
// spec §7.1). Each page needs a right (anyone signed in, read on some repo,
// or admin), and the top bar links exactly the pages the session can use.
// Every change, the step-1 operations included, goes through authz, which
// checks it, applies it and audits it with via ui; this package reads forms
// and renders authz's answers and refusals, and decides nothing itself.
//
// # What it is made of
//
// Sessions are opaque random identifiers held in memory; a
// limiter slows down an address that keeps failing; every form carries a
// per-session token; a POST is refused when its headers say that another
// site sent it, and so is a GET that another site sent and that is not a
// top-level navigation (Sec-Fetch-Site "cross-site" or "same-site" passes
// only with Sec-Fetch-Mode "navigate" and a Sec-Fetch-Dest absent or
// "document"; a destination of "iframe", "frame", "embed", "object" or any
// other non-document one is refused, since browsers send "navigate" for a
// frame too). A request with no Sec-Fetch-* headers at all, from an older
// browser, goes through. The pages call admin.Service, the same functions
// the loopback API's handlers call (§7), so this package renders and routes
// and decides nothing about what a purge means.
//
// # Why there is no script
//
// Like the dashboard, every page is server-side html/template with the
// dashboard's own CSS and a Content-Security-Policy that forbids scripts and
// every fetch: it works in an air gap, and a strict policy is what would
// catch an external resource slipping into a template. A confirmation is a
// page, not a dialog (§5).
package adminui
