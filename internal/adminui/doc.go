// Package adminui is the admin web UI of the step-3 spec: the operator's
// pages under /_admin/ on the main listener, behind one password (§5, §6).
//
// # What it is made of
//
// An Authenticator checks the submitted password (the single-password one is
// the only implementation in this step, and the seam the later user store
// replaces); sessions are opaque random identifiers held in memory; a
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
