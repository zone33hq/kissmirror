# `dashboard: public` Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** A third value of `dashboard`, `public`, under which anyone sees every eligible repo's figures on `GET /` and the guides of preset repos, while every other endpoint keeps its rules.

**Architecture:** `config.Dashboard` becomes a three-valued mode. `dashboard.Filter` gains a view argument; only the page handler passes the public view, so `/_status` and the admin UI are untouched. A non-readable eligible repo is kept as a reduced copy marked `Public`. The guides endpoint's access check opens eligible preset repos in public mode.

**Tech Stack:** Go, `gopkg.in/yaml.v3`, `html/template`, the existing `internal/dashboard` test harness (`authDeps`, `testDeps`).

**Spec:** `docs/superpowers/specs/2026-12-09-kissmirror-public-dashboard-design.md`

## Global Constraints

- `true` and `false` keep their exact meaning; every existing test stays green unchanged.
- No package, image or file name, path, upstream URL, upstream error text or tunnel host reaches a viewer who cannot read the repo.
- Hosted repos, repos with `HostedBytes > 0`, tunnel repos and unconfigured repos are never shown publicly.
- `/_status`, `/_metrics`, `/_mcp`, the admin UI (health page, objects picker), repo endpoints, `/v2/`, objects and search: unchanged.
- Commits: `git commit -s` (DCO), identity `Jonathan <jonathan@zone33.fr>`, trailer `Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>`.
- Verification: `make test` and `make vet` pass.

## Review Focus

1. A repo with a non-preset upstream (an internal registry URL): its host must appear nowhere in the public page, its card or `/_guides/` — Task 3 and Task 4 tests seed `https://harbor.corp.internal`.
2. An upstream whose last error contains a URL with a package path: absent from the public page, including the badge `title` — Task 3 test.
3. A signed-in user who reads one repo, with `dashboard: public`: the admin UI's objects picker and `/_status` list that repo only — Task 2 test.
4. `dashboard: public` with `anonymous` still open (`*: read`): behaves exactly like `true` for an anonymous viewer (full cards) — Task 2 test.
5. A token that reads nothing (not signed in): gets the public page, not a 403 — Task 3 test.

---

### Task 1: The configuration value

**Files:**
- Modify: `internal/config/config.go`, `internal/config/raw.go`, `internal/config/resolve.go`, `internal/config/show.go`
- Create: `internal/config/dashboard.go`
- Test: `internal/config/dashboard_test.go`; adjust `load_test.go` only where it reads `cfg.Dashboard` as a bool (lines 49, 180).
- Modify callers that read the bool: `cmd/kissmirror/serve_cmd.go:356,420`.

**Interfaces:**
- Produces: `type DashboardMode string`; `const DashboardOff DashboardMode = "false"`, `DashboardOn = "true"`, `DashboardPublic = "public"`; `func (m DashboardMode) Enabled() bool` (On or Public); `func (m DashboardMode) Public() bool`; `func (m *DashboardMode) UnmarshalYAML(n *yaml.Node) error` accepting YAML booleans and the word `public`; `func (m DashboardMode) MarshalYAML() (any, error)` writing `true`/`false` as booleans and `public` as the word. `Config.Dashboard DashboardMode`; `rawConfig.Dashboard` and the show struct use the same type.

- [ ] **Step 1: Write the failing tests** — `TestDashboardModeParses`: `dashboard: true` → `DashboardOn`, `false` → `DashboardOff`, `public` → `DashboardPublic`, absent → `DashboardOn` (the embedded default); `dashboard: yes-please` fails with an error containing `true, false or public`. `TestDashboardModeShowRoundTrips`: `config show` output of each value reloads to the same value.
- [ ] **Step 2: Run** `go test ./internal/config/ -run DashboardMode` — expect a compile failure.
- [ ] **Step 3: Implement** the type in `dashboard.go`, switch the four config files to it, and replace `cfg.Dashboard` bool uses with `cfg.Dashboard.Enabled()` (the slog field logs the mode string).
- [ ] **Step 4: Run** `go test ./internal/config/ ./cmd/...` — PASS, and `go build ./...`.
- [ ] **Step 5: Commit** `config: dashboard accepts public`.

### Task 2: The filter

**Files:**
- Modify: `internal/dashboard/access.go`, `internal/dashboard/status.go` (`RepoDoc` gains `Public bool \`json:"-"\``), `internal/dashboard/page.go` (`docFor` passes the view), `internal/adminui/ui.go:582` (passes `dashboard.ViewStandard`).
- Test: `internal/dashboard/public_test.go`

**Interfaces:**
- Consumes: `config.DashboardMode.Public()`.
- Produces: `type View int`; `const ViewStandard View = iota; ViewPublic`; `func Filter(doc StatusDoc, az *authz.Service, p auth.Principal, now time.Time, view View) (StatusDoc, bool)`; `func Eligible(c *config.Config, az *authz.Service, rd RepoDoc) bool` (configured, not a tunnel, not hosted, `HostedBytes == 0`); `func publicCard(rd RepoDoc) RepoDoc` (zeroes `TopPackages`, each upstream's `LastError` and `LastErrorAt`, `Tunnel`, `HostedBytes`; sets `Public = true`); `func docFor(d Deps, r *http.Request, view View) (StatusDoc, auth.Principal, bool)`.

Rule in `Filter` under `ViewPublic`: a readable repo keeps its full card as today; a non-readable eligible repo is appended as `publicCard(rd)`; events of public-card repos are dropped; instance-wide events are kept only if the viewer reads at least one repo or is admin; `ok` is true. Under `ViewStandard` nothing changes.

- [ ] **Step 1: Write the failing tests** (on `authDeps`, anonymous closed, `ci` reads `pypi` only):
  - `TestPublicFilterShowsEveryEligibleRepoToAnonymous`: `ok` true; every configured proxy repo present; each non-readable one has `Public == true`, empty `TopPackages`, empty `LastError`; no events.
  - `TestPublicFilterGivesAReaderItsFullCard`: `ci` → `pypi` has `Public == false` and its `TopPackages`; other repos `Public == true`; `pypi` events kept, others dropped.
  - `TestPublicFilterHidesTunnelHostedAndUnconfigured`: those repos are absent for anonymous.
  - `TestStandardViewUnchanged`: `Filter(..., ViewStandard)` for anonymous returns `ok == false` as today.
  - `TestPublicModeLeavesStatusAndAdminUIAlone`: with `Config.Dashboard = DashboardPublic`, `statusOf(t, deps, "")` refuses as with `true`, and `statusOf` with `ci`'s token lists `pypi` only.
  - `TestPublicFilterWithAnonymousOpen`: grant `anonymous *: read` back; anonymous gets full cards (`Public == false`).
- [ ] **Step 2: Run** `go test ./internal/dashboard/ -run 'Public|StandardView'` — compile failure.
- [ ] **Step 3: Implement** as in the Interfaces block; `docFor` callers: page handler passes `ViewPublic` when `d.Config.Dashboard.Public()`, else `ViewStandard`; `StatusHandler` always `ViewStandard`.
- [ ] **Step 4: Run** `go test ./internal/dashboard/ ./internal/adminui/` — PASS (old tests unchanged).
- [ ] **Step 5: Commit** `dashboard: a public view in Filter, for the page only`.

### Task 3: The page

**Files:**
- Modify: `internal/dashboard/page.go`, `internal/dashboard/page.tmpl`
- Test: `internal/dashboard/public_test.go`

**Interfaces:**
- Consumes: `RepoDoc.Public`, `Filter(..., ViewPublic)`.
- Produces: `func presetOnly(r *config.Repo) bool` (every upstream has `Preset != ""`); `pageData.StatusLink, MetricsLink bool`.

Behaviour: the page handler serves the public page to any viewer when the mode is public (no redirect to sign-in, no 401/403). For a `Public` card: no guide snippet and no guide links unless `presetOnly`, no objects link, no guides-admin link, upstream badge `Detail` empty. Footer: `/_status` link only if the viewer reads at least one repo or is admin; `/_metrics` only if `/_metrics` would admit it (anonymous `*: read`, or admin, or a token with `*: read`).

- [ ] **Step 1: Write the failing tests** (HTTP through `Handler(deps)` with `Config.Dashboard = DashboardPublic`; seed via the fake source: a top package `secret-package-name`, an upstream last error `GET https://upstream.example/pkg/secret-path: 500`, a non-preset repo with upstream URL `https://harbor.corp.internal`, a tunnel repo with host `tunnel-host.internal`):
  - `TestPublicPageWithoutCredentials`: 200; body contains every eligible repo name; body contains none of `secret-package-name`, `secret-path`, `harbor.corp.internal`, `tunnel-host.internal`, `/_admin/objects`; contains no `href="/_status"` nor `href="/_metrics"`.
  - `TestPublicPageGuideOnlyForPresetRepos`: the preset repo's card has its snippet; the non-preset repo's card has none.
  - `TestPublicPageForATokenThatReadsNothing`: 200 (not 403).
  - `TestTruePageUnchanged`: with `DashboardOn`, anonymous is redirected or 401 exactly as `TestPageShowsOnlyReadableRepos` expects.
- [ ] **Step 2: Run** `go test ./internal/dashboard/ -run PublicPage` — FAIL.
- [ ] **Step 3: Implement** in `build` (page.go:233 onward): branch on `rd.Public` where the guide, links and upstream detail are set; compute the footer flags; template uses them.
- [ ] **Step 4: Run** `go test ./internal/dashboard/` — PASS.
- [ ] **Step 5: Commit** `dashboard: the public page`.

### Task 4: The guides endpoint, the start event, the documentation

**Files:**
- Modify: `internal/server/auth.go` (`guideAccess.Readable`), `cmd/kissmirror/serve_cmd.go` (start event), `README.md` and the configuration reference that documents `dashboard` (find it with `git grep -n "^dashboard:" docs README.md`), `CHANGELOG.md`, `docs/superpowers/specs/2026-09-28-kissmirror-ci-release-design.md` §8.
- Test: the server package's existing guides tests file (`git grep -ln "_guides" internal/server/*_test.go`), new test there.

**Interfaces:**
- Consumes: `dashboard.Eligible`, `presetOnly` (export it as `dashboard.PresetOnly` for this use).
- Produces: `guideAccess.Readable(r, repo)` = today's rule OR (`Dashboard.Public()` AND `Eligible` AND `PresetOnly`).

- [ ] **Step 1: Write the failing tests**: with `dashboard: public` and anonymous closed, `GET /_guides/` and `GET /_guides/<preset repo>/<env>` without credentials → 200 and no token in the body; `GET /_guides/<non-preset repo>/<env>` → the same refusal as today; with `dashboard: true` all three refuse as today. And a pull without credentials (`GET /<preset repo>/…` of any format the harness serves) → same refusal as with `true`.
- [ ] **Step 2: Run** — FAIL.
- [ ] **Step 3: Implement** `Readable`; in `serve_cmd.go`, when `cfg.Dashboard.Public()`, add `metrics.Event{Level: "info", Message: "the dashboard is public: anyone sees each repo's figures; pulls still follow read rights"}` and log the same line once at start.
- [ ] **Step 4: Documentation**: README/config reference — the value and the §5 table of the spec in one paragraph; `CHANGELOG.md` Unreleased › Added: "`dashboard: public`: anyone can watch the dashboard's figures while pulls keep needing a token; no package name is shown."; CI spec §8 — replace "This needs one product change that does not exist yet…" with a pointer to the public-dashboard spec, and its "Anyone" row with "the dashboard's figures per repo (no events, no package names) and the guides of preset repos".
- [ ] **Step 5: Run** `make vet && make test` — PASS.
- [ ] **Step 6: Commit** `public dashboard: guides of preset repos, start event, docs`.

### Task 5: End to end on a real binary

**Files:** none committed (a scratch config in a temp dir).

- [ ] **Step 1:** `make build`; write a config with `dashboard: public`, repos `pypi` (preset) and `docker`; start `bin/kissmirror serve` on a free port with a temp data dir; close anonymous with `bin/kissmirror group revoke anonymous '*'` (admin socket); create a service account and read-only token.
- [ ] **Step 2:** with the token, `pip download` one small package through `pypi` (or `curl` its simple index) so figures exist.
- [ ] **Step 3:** `curl` without credentials: `/` → 200, contains `pypi`, does not contain the package name downloaded; `/pypi/simple/<pkg>/` → 401; `/_status` → 401; `/_guides/` → 200.
- [ ] **Step 4:** stop the process; nothing to commit. Report the outputs.
