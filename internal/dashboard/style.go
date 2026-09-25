package dashboard

// CSS is the dashboard's stylesheet, shared with the admin UI so that its
// pages look like the page they grow out of (step-3 spec §5). It is a
// constant rather than a file the pages link to: a stylesheet fetched by URL
// would need the CSP to allow a fetch, and the page must fetch nothing.
const CSS = `:root {
  color-scheme: light dark;
  --bg: #fbfbfa; --panel: #ffffff; --ink: #1c1c1a; --dim: #6b6b64;
  --line: #e2e1dc; --accent: #2f6f4f; --warn: #a1421f; --spark: #2f6f4f;
}
@media (prefers-color-scheme: dark) {
  :root {
    --bg: #16171a; --panel: #1d1e22; --ink: #e8e8e4; --dim: #9a9a93;
    --line: #2c2e33; --accent: #6fbf95; --warn: #e28a6b; --spark: #6fbf95;
  }
}
* { box-sizing: border-box; }
body {
  margin: 0; padding: 1.5rem 1rem 3rem; background: var(--bg); color: var(--ink);
  font: 15px/1.5 system-ui, -apple-system, "Segoe UI", Roboto, sans-serif;
}
main { max-width: 68rem; margin: 0 auto; }
h1 { font-size: 1.35rem; margin: 0; letter-spacing: -0.01em; }
h1 span { color: var(--dim); font-weight: 400; font-size: 0.85rem; margin-left: 0.5rem; }
h2 { font-size: 1.05rem; margin: 0; }
h3 { font-size: 0.8rem; margin: 1.2rem 0 0.4rem; text-transform: uppercase; letter-spacing: 0.08em; color: var(--dim); }
a { color: var(--accent); }
header { display: flex; flex-wrap: wrap; align-items: baseline; gap: 0.75rem; margin-bottom: 1rem; }
.facts { display: flex; flex-wrap: wrap; gap: 0.5rem 1.5rem; padding: 0.85rem 1rem; margin-bottom: 1.5rem;
  background: var(--panel); border: 1px solid var(--line); border-radius: 8px; }
.fact { display: flex; flex-direction: column; min-width: 7rem; }
.fact b { font-weight: 600; font-variant-numeric: tabular-nums; }
.fact small { color: var(--dim); font-size: 0.75rem; text-transform: uppercase; letter-spacing: 0.06em; }
.badge { display: inline-block; padding: 0.1rem 0.5rem; border-radius: 999px; font-size: 0.75rem;
  border: 1px solid var(--line); color: var(--dim); }
.badge.warn { color: var(--warn); border-color: var(--warn); }
.repo { background: var(--panel); border: 1px solid var(--line); border-radius: 8px;
  padding: 1rem 1.15rem 1.25rem; margin-bottom: 1.25rem; }
.repo-head { display: flex; flex-wrap: wrap; align-items: baseline; gap: 0.6rem; }
.grid { display: grid; grid-template-columns: repeat(auto-fit, minmax(9rem, 1fr)); gap: 0.6rem 1rem; }
.sparks { display: grid; grid-template-columns: repeat(auto-fit, minmax(16rem, 1fr)); gap: 1rem; }
.spark { width: 100%; height: 44px; display: block; }
.spark polyline { fill: none; stroke: var(--spark); stroke-width: 1.6; stroke-linejoin: round; stroke-linecap: round; vector-effect: non-scaling-stroke; }
.spark circle { fill: var(--spark); }
.sparkbox { border: 1px solid var(--line); border-radius: 6px; padding: 0.5rem 0.6rem; }
table { border-collapse: collapse; width: 100%; font-variant-numeric: tabular-nums; }
th, td { text-align: left; padding: 0.25rem 0.6rem 0.25rem 0; border-bottom: 1px solid var(--line); font-size: 0.9rem; }
th { color: var(--dim); font-weight: 500; font-size: 0.78rem; text-transform: uppercase; letter-spacing: 0.06em; }
td.n, th.n { text-align: right; }
pre { background: var(--bg); border: 1px solid var(--line); border-radius: 6px; padding: 0.7rem 0.8rem;
  overflow-x: auto; font: 13px/1.5 ui-monospace, SFMono-Regular, Menlo, Consolas, monospace; }
.links { display: flex; flex-wrap: wrap; gap: 0.4rem 0.9rem; font-size: 0.85rem; }
.muted { color: var(--dim); }
.dedup { flex-basis: 100%; margin: 0.25rem 0 0; font-size: 0.9rem; }
footer { color: var(--dim); font-size: 0.8rem; margin-top: 2rem; }
.events td:first-child { white-space: nowrap; color: var(--dim); font-size: 0.8rem; }
.events tr.warn td:last-child { color: var(--warn); }
/* A long message must wrap inside its column rather than widen the document:
   on a phone the whole page would otherwise scroll sideways. The box scrolls
   too, for the timestamp column, which cannot be broken. */
.events td:last-child { overflow-wrap: anywhere; }
/* The summary table, the fold of idle repos and the list of built-in repos
   not listed (defaults first-run spec §5). <details> is HTML's own
   disclosure: folding takes no script. */
.overview td { white-space: nowrap; }
.overview .badge { margin: 0.05rem 0.2rem 0.05rem 0; }
.overview tr.warn td:first-child a { color: var(--warn); }
details.fold { margin-bottom: 1.25rem; }
details.fold > summary { cursor: pointer; color: var(--dim); padding: 0.35rem 0; }
details.fold[open] > summary { margin-bottom: 0.6rem; }
details.available { background: var(--panel); border: 1px solid var(--line); border-radius: 8px; padding: 0.4rem 1.15rem; }
/* The line to add keeps its leading spaces ("  npm:"). Scoped: the admin UI
   draws from this sheet, and its inline <code> must still wrap. */
details.available code { font: 13px/1.5 ui-monospace, SFMono-Regular, Menlo, Consolas, monospace; white-space: pre; }
/* The operator's top bar and forms (step-3 spec §5): the signed-in
   dashboard and every page of the admin UI draw them from this sheet. */
nav.topbar { display: flex; flex-wrap: wrap; align-items: center; gap: 0.35rem 1rem; padding: 0.55rem 0.9rem;
  margin-bottom: 1.25rem; background: var(--panel); border: 1px solid var(--line); border-radius: 8px; font-size: 0.9rem; }
nav.topbar a { text-decoration: none; }
nav.topbar a[aria-current] { color: var(--ink); font-weight: 600; }
nav.topbar .home { color: var(--ink); font-weight: 600; margin-right: 0.5rem; }
nav.topbar form { margin: 0 0 0 auto; }
button, input, select { font: inherit; }
button { padding: 0.3rem 0.85rem; border: 1px solid var(--line); border-radius: 6px;
  background: var(--panel); color: var(--ink); cursor: pointer; }
button:hover { border-color: var(--accent); }
button.danger { color: var(--warn); border-color: var(--warn); }
input[type=text], input[type=password], input[type=search], input[type=number] { padding: 0.3rem 0.5rem;
  border: 1px solid var(--line); border-radius: 6px; background: var(--bg); color: var(--ink); }
.signin { margin-left: auto; font-size: 0.85rem; }
`

// CSP is the dashboard's Content-Security-Policy: the machine-readable form
// of "works in an air gap". The page's own inline style, and nothing else;
// it is what would catch an external font, image or script slipping into a
// template. Inline SVG is part of the document, not a fetch, so nothing has
// to allow it. It posts no form anywhere, which is what form-action 'none'
// says of the public page (step-3 spec §5).
const CSP = "default-src 'none'; style-src 'unsafe-inline'; base-uri 'none'; " +
	"form-action 'none'; frame-ancestors 'none'"

// CSPForms is CSP for a page with forms: the signed-in dashboard, every page
// of the admin UI and its login page post to this instance and nowhere else
// (step-3 spec §5). Everything else is the same policy.
const CSPForms = "default-src 'none'; style-src 'unsafe-inline'; base-uri 'none'; " +
	"form-action 'self'; frame-ancestors 'none'"

// HumanBytes prints a size the way the dashboard does, for the admin UI's
// pages: one figure must read the same on both.
func HumanBytes(n int64) string { return humanBytes(n) }

// Count prints a number the way the dashboard does, digits grouped.
func Count(n int64) string { return count(n) }
