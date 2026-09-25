# KissMirror step 3: the admin web UI

Status: design approved in conversation on 2026-09-25; this document is the spec for the plan that follows.

Related: the step-1 spec `2026-09-18-kissmirror-core-raw-pypi-design.md` (§11.2 the admin API and CLI, §11.3 the dashboard, §11.7 the guides) and the step-2 spec `2026-09-24-kissmirror-oci-design.md` (§9 the blobs and the pull budget on the dashboard). This step changes neither the API nor the CLI.

---

## 1. Goal

An operator does the daily work in a browser, with one password, without SSH and without the loopback socket: find objects and act on them, run housekeeping, read the health of the upstreams, see the effective configuration, reach the guides, and read the figures the dashboard already shows. Users, roles and LDAP come later (step-1 spec §14 item 8); this step leaves one seam for them and nothing else.

## 2. Principles, in addition to step 1's

- **One password, on the main listener.** The admin API stays on the loopback socket for the CLI; the UI is reachable where the dashboard is, behind a password. "Loopback is the credential" stays true for the API; the UI has its own.
- **The dashboard stays public.** Signed out, `/` is the read-only page of step 1 (the same exposure as the package index); signed in, the same pages grow the actions and the operator pages. One UI, no duplicated views.
- **One service, two fronts.** The API's handlers and the UI call the same functions, so a purge from the browser and a purge from the CLI are one code path with one set of tests.
- **No script, no external resource.** `html/template`, embedded CSS, forms, server-side confirmation pages. It works in an air gap and under a strict CSP, like the dashboard.
- **The configuration stays a file.** The UI shows it; it never edits it.

## 3. Scope

In: sign in and sign out; the signed-in dashboard; objects (list, search, purge, invalidate); blobs; events and upstream health; cleanup now; the effective configuration, read-only and redacted; links to the guides; the figures. Out: users, roles, LDAP, OIDC (one interface is the only provision); editing configuration; reconcile or rebuild triggers (they have no API today); per-action permissions; TLS termination changes.

## 4. Configuration

```yaml
admin_ui:
  password_file: /etc/kissmirror/admin-password   # or password_env; unset: no admin UI
  session_hours: 12                                # idle limit; 1 to 168
```

Rules:

- The UI exists only when a password is configured; without one, `/_admin/` answers 404 and `/` is exactly the step-1 dashboard.
- The secret is read like an upstream's `auth`: from a file (whole content, trailing newline stripped; unreadable file fails the start) or an environment variable (unset fails the start). Exactly one of the two. It never appears in `config show`, `/_status`, a log, an event or an error.
- `session_hours` outside 1 to 168 fails the start.
- With the UI enabled, `tls` empty and `trusted_proxies` empty, no sign-in can arrive protected, and `serve` logs a warning at start (a log line, no event): `the admin UI is enabled over plain HTTP: every sign-in will send the password in clear on the network; put TLS on the listener, or in front of it with the proxy in trusted_proxies forwarding X-Forwarded-Proto`. With a trusted proxy, which may be terminating TLS, the start says nothing.
- A sign-in that arrives without TLS (neither the listener's nor that of a proxy in `trusted_proxies` sending `X-Forwarded-Proto: https`), whether the password is right or wrong, is logged and recorded as an event, once per instance: `the admin UI was signed in to over plain HTTP: the password travelled in clear on the network; put TLS on the listener, or in front of it with the proxy in trusted_proxies forwarding X-Forwarded-Proto`. The dashboard's signed-out page carries no hint of it; `/_status`, a document for monitoring, keeps it.

## 5. Pages

Every page is one `html/template`, with the dashboard's CSS and the dashboard's CSP, except that signed-in pages allow `form-action 'self'` (the dashboard's `form-action 'none'` stays for the signed-out page). No script anywhere: confirmation is a page, not a dialog.

| Path | Signed out | Signed in |
|---|---|---|
| `/` | the step-1 dashboard, plus a "Sign in" link | the dashboard, plus a top bar (objects, search, blobs, events, cleanup, configuration, guides, sign out) and, per repo, links to its objects and its guides |
| `/_admin/login` | the form: password, one field; on failure the same page with one line and no detail | redirects to `/` |
| `/_admin/logout` | 404 | POST: ends the session, redirects to `/` |
| `/_admin/objects` | redirects to login | list by `repo` (required), `upstream`, `glob`, `limit` (default 200, at most 5000), from the index, or from a store walk (`walk=1`, offered when the index is rebuilding, with the API's bounds); each row a checkbox, key, kind, size, upstream, last access, hits; below the table: "Purge selected", "Invalidate selected", "Purge everything matching" and "Invalidate everything matching" |
| `/_admin/search` | redirects to login | `q` across repos, same rows and actions |
| `/_admin/confirm` | 404 | POST from the lists: shows what will be done (the action, the repo, the glob or the selection, the count the service reports, the bytes when known), then "Confirm" or "Back"; the confirm POST performs it and shows the result (deleted, invalidated, skipped, partial with the reason) |
| `/_admin/blobs` | redirects to login | hex, size, references, last access; paged with `after`; the dedup figures on top |
| `/_admin/events` | redirects to login | the 50-event ring, newest first; every upstream with its state, breaker, last error and time, pull budget when seen |
| `/_admin/cleanup` | redirects to login | GET: the last report and the rules in force; POST: runs cleanup now (the API's semantics: refused while the index rebuilds, one at a time), then shows the report |
| `/_admin/config` | redirects to login | the effective configuration as `config show` prints it, secrets redacted, in a `<pre>` |
| `/_admin/guides` | redirects to login | the guides index of §11.7 with the operator's links (the guides themselves stay public at `/_guides/`) |

Every list is bounded: objects and search take `limit` (200 by default, 5000 at most, 0 refused) and say "there may be more" when the page is full; blobs are paged with `after`. `walk=1` may be asked for directly. Every action answers with a page that says what happened; nothing happens on a GET. A signed-in page that meets a 503 from the service (the index rebuilding) says so and offers the walk.

Figures: the dashboard already shows storage against `max_size`, free disk, objects, packages, hits, misses, stale, not found, errors, bytes served and fetched, bytes saved, the 24-hour sparkline, blobs and the pull budget; the signed-in dashboard adds nothing to them and links each repo's figures to its objects page. Every figure is also in `/_metrics` (step-1 §11.4, step-2 §9).

## 6. Sign-in and sessions

- **Check.** The submitted password is compared in constant time with the configured secret. The form has one field; there is no username in this step (`admin` is implied, and the later user store adds the field).
- **Rate limit.** Per client address (as the request log computes it, `trusted_proxies` honoured): after five attempts within ten minutes that did not succeed, every further attempt from that address waits ten seconds before it is answered, whatever the password; attempts are counted when admitted, so a same-instant burst cannot buy more than five unpenalised checks; penalised attempts are answered one wait apart, at most five waiting per address and the next answered 429 (on a shared address an attacker who keeps the queue full makes the operator see 429 rather than a wait); the counter resets on success or after ten minutes of quiet measured from the last attempt; the address table holds at most 10,000 entries, the quiet-longest evicted. Failures are logged with the address and never the password.
- **Session.** On success a fresh random 256-bit identifier is issued as the cookie `kissmirror_admin`, `HttpOnly`, `SameSite=Strict`, `Path=/`, `Secure` when the request arrived over TLS (the listener's, or that of a proxy in `trusted_proxies` sending `X-Forwarded-Proto: https`; the cookie that clears it on sign-out follows the same rule), no `Max-Age` (a browser session). Sessions live in memory, keyed by the SHA-256 of the identifier: idle limit `session_hours`, absolute limit seven days, at most 100 sessions (the oldest by creation goes). The dashboard's lookups (`SignedIn`, `FormToken`) do not count as activity, only the operator pages do, so a dashboard tab refreshing every 30 seconds cannot keep a session alive. A restart ends every session; signing in again is the whole cost.
- **CSRF.** Every form carries a per-session token checked on POST; every `/_admin/` **POST** is refused (403) when `Sec-Fetch-Site` says `cross-site` or `same-site`, or when `Origin` names a host other than `Host` or the host a trusted proxy forwards in `X-Forwarded-Host` (browsers send `Origin` on every form POST, so the admin API's rule of refusing any `Origin` does not carry over); the refusal names the two hosts it compared and the remedy. A GET from another site (`Sec-Fetch-Site` `cross-site` or `same-site`) is refused unless it is a top-level navigation: `Sec-Fetch-Mode` `navigate` with `Sec-Fetch-Dest` absent or `document`; an image, a fetch, and a frame, iframe, embed or object on a sibling host (which `SameSite=Strict` would still let carry the cookie, and which browsers load with `Sec-Fetch-Mode: navigate` too) are refused before any work is done; a top-level navigation, or a request from a browser that sends no `Sec-Fetch-*` headers, goes through to the login page or the operator page, so that a link from a wiki does not dead-end (amendments of 2026-09-25, the destination rule after the execution's review). `SameSite=Strict` is the third layer. **Behind a reverse proxy**, the proxy must pass `Host` through, or send `X-Forwarded-Host` and be listed in `trusted_proxies`, or every form is refused.
- **Sign out** invalidates the session server-side and clears the cookie.
- **The seam for later.** One interface, `Authenticator`, with one method that takes the submitted credentials and returns a principal or a refusal; the single-password implementation is the only one in this step. Nothing else anticipates users.

## 7. One service, two fronts

The admin API's handlers of step 1 and step 2 become thin wrappers over a service (`internal/admin`'s exported functions or a small `Service` type): `Status`, `Objects`, `Search`, `Blobs`, `Purge`, `Invalidate`, `Cleanup`, each with the same arguments and the same results the API documents (counts, partial results with the reason, `ErrIndexNotReady`, the walk bound). The UI calls the service; the API keeps its JSON. A behaviour tested once for the API holds for the UI, and the UI's tests cover rendering and the flows, not the semantics.

## 8. Server

`/_admin/` is a reserved path (step-1 §8.1) served on the main listener only; repo listeners (step-2 §4.4) answer 404 for it. The dashboard handler receives the session lookup so that `/` renders its signed-in variant. Request logging and metrics treat `/_admin/` like the other non-repo paths (no repo, no cache result). The UI is never mounted on the admin socket.

## 9. Security summary

The password is read from a file or the environment and lives only in memory; it is compared in constant time and never written anywhere. Sessions are opaque random identifiers, never derived from the password. Cookies carry `HttpOnly`, `SameSite=Strict` and `Secure` when the request arrived over TLS, the listener's or a trusted proxy's. Forms carry a CSRF token; cross-site requests are refused by header; GETs change nothing. Login is rate-limited per address. Enabling the UI with neither TLS nor a trusted proxy is warned about at start, because the trusted network is then the only protection the password has; a sign-in that did send the password in clear is recorded as an event. The signed-out surface is exactly step 1's. Every list is bounded and every destructive action passes a confirmation page that shows its scope.

## 10. Testing and acceptance

Tests, in the step-1 tiers:

- Unit: the secret loading and its failures; the rate limiter (five failures, the ten-second wait, the reset) with a fake clock; sessions (idle and absolute limits, the cap, sign out, a restart); CSRF (a missing or stale token, a cross-site `Origin`); redaction of the configuration.
- Handlers, over a fake service: every page signed out and signed in; the confirmation flow for a selection, a glob and a whole repo; the walk offer under `ErrIndexNotReady`; the CSP of each page; `form-action` differs between the signed-out and signed-in dashboard; no page contains a `<script>`.
- Integration, against the real binary: sign in, list a repo, purge one object through the confirmation page, invalidate a glob, run cleanup, read the configuration, sign out, and a second browser context being refused; the rate limit hit and released (the limiter's wait is configurable so that the test does not sleep ten seconds).
- The step-2 matrix and crash suites are unchanged.

Acceptance criteria:

1. With `admin_ui` unset, the binary behaves exactly as step 2: the same headers and the same markup on every page (the stylesheet carries the operator's rules and nothing else changes), `/_admin/` is 404.
2. With a password set, an operator on the network signs in from a browser, finds a package by name, purges its files through the confirmation page, sees them gone from the dashboard's figures, and signs out; the CLI observes the same purge.
3. Five wrong passwords from one address make the sixth attempt wait ten seconds; the right password after that succeeds.
4. Every `/_admin/` page and `/` carry the CSP; no page references a script or an external resource; the guides, `/_status` and `/_metrics` stay public.
5. A cross-site POST to any action is refused, with or without the cookie.
6. Enabling the UI with neither TLS nor a trusted proxy logs the warning at start; the first sign-in over plain HTTP records the event, and later ones add none; with TLS on the listener, or behind a trusted proxy forwarding `X-Forwarded-Proto: https`, the cookie is `Secure` and nothing is recorded.
7. On the internal instance, the operator's daily routine (find, purge, invalidate, cleanup, read the config) needs neither SSH nor the CLI.

## 11. Internal components (additions)

| Package | Job | Depends on |
|---|---|---|
| `config` | the `admin_ui` block, its secret, its validation, its redaction | — |
| `admin` | the service layer under the API (the API's handlers become wrappers) | as today |
| `adminui` | the authenticator interface and the password implementation, sessions, the rate limiter, CSRF, the handlers and templates of §5 | `admin`, `dashboard`, `guides`, `config`, `metrics` (the event ring) |
| `dashboard` | the signed-in variant of `/` (top bar, per-repo links) and the `form-action` switch | `adminui`'s session lookup, through an interface |
| `server` | mounts `/_admin/` on the main listener; repo listeners answer 404 | `adminui` |
| `cmd/kissmirror` | wires it; the plain-HTTP warning at start | everything |

## 12. Assumptions

- The network between the operator's browser and the mirror is the trusted network of step 1; TLS on the listener is recommended and available (step-1 §11.1) but not required for this step to ship.
- One operator at a time is the common case; the session cap of 100 is a bound, not a feature.
- The later user store replaces the single password behind `Authenticator` without changing the pages.

---

## 13. Amendments after the drafting and the review (2026-09-25)

The code of Plan F was drafted, reviewed with a live probe and fixed before the plan was assembled; where it departs from the sections above, the code is right and the section is amended here (the sentences that were wrong are also corrected in place: §5 lists, §6 sessions, rate limit and CSRF, §10 criterion 1).

- §4: `session_hours` is validated even when no password is set; an empty secret fails the start; `config check` and `client-config` read the secret too, exactly as they read an upstream's `auth`.
- §5: the login page carries `form-action 'self'` (it is a form); every `/_admin/` answer, redirects and refusals included, carries the CSP, `Cache-Control: no-store` and `X-Content-Type-Options: nosniff`; `/_admin` (no slash) is 301 to `/_admin/`, which is 303 to `/` signed in and to the login signed out; HEAD and other methods are 405; a wrong password answers 403 with one line.
- §5 objects and search: the search page adds a repo column; "everything matching" on a search becomes an exact selection of the first 5000 matches; a selection is exact keys per (repo, upstream), so a key is never touched under an upstream it was not listed from; a glob or whole-repo confirmation shows the count at review time ("5000 or more" when capped, bytes then not claimed) and Confirm acts on what matches at Confirm time, as the CLI does; the review step is not nonce-bound (a same-session form carrying the perform step performs); the result page shows what was deleted or invalidated, what was skipped because no longer in the store, and, for a stop half way, the reason and what is already gone.
- §5 cleanup: "the last report" is the last pass run from this page since the start, held in memory (200 entries); the scheduled passes are in the events.
- §6 as corrected in place: the queue, the attempt counting, the reverse-proxy requirement, a GET from another site refused unless it is a top-level document navigation (mode `navigate`, destination absent or `document`), the session store keyed by digest, the dashboard's lookups not counting as activity; refusal pages carry no top bar and no token.
- §7: `admin.ErrUnavailable` ("this instance runs no cleanup") is exported and answers 503 from both fronts; `Walk` rides on the purge and invalidate requests (`json:"-"`, set from the query by the API's wrapper); `Keys` are exact, cover every upstream unless one is given, drop duplicates, ignore unknown keys, and refuse an empty key or `Keys` with `Glob` or `All`.
- §8: `/_admin/` request-log lines carry method, path, status, bytes, duration and client, and neither repo, result nor query; every action logs one line with the action, repo, upstream, glob, selected, done, bytes, walk and client.
- §10: the integration test runs `serve` in-process and shortens the limiter's wait through a package variable, not a flag or an environment variable.
- §4, §6, §9, §10 criterion 6, after the execution's final review (corrected in place): behind a reverse proxy that terminates TLS and speaks plain HTTP to the listener (nginx, Caddy, the common deployment), the listener's own configuration said nothing true about the browser's leg. The cookie was never `Secure`, so a proxy that also answers on port 80 could see it sent in clear once before its redirect; and the start-up warning and its event sat on `/_status`, the events page and the signed-in dashboard for the life of the instance while no password crossed the network in clear, which trains the operator to ignore the one warning that matters where it is true. `Secure` is now decided per request from the scheme the guides already derive (`guides.HostFrom`: the listener's TLS, or `X-Forwarded-Proto: https` from a peer in `trusted_proxies`); the start-up warning is a log line only, and only with neither `tls` nor `trusted_proxies`; the event is recorded, once per instance, by the first sign-in that did arrive in clear, so that it is there exactly when a password travelled unprotected.
