# KissMirror: a public dashboard (`dashboard: public`)

Status: validated by J on 2026-12-09.

Related: the CI and release spec `2026-09-28-kissmirror-ci-release-design.md` (§8, the demo
instance, which names this change as its own bounded step before launch), the auth spec
`2026-09-25-kissmirror-auth-design.md` (§4.2 grants, §6.5 the instance endpoints), the step-1
spec `2026-09-18-kissmirror-core-raw-pypi-design.md` (§11.3 the dashboard), the step-3 spec
`2026-09-25-kissmirror-admin-ui-design.md` (sign-in), the tunnel spec
`2026-12-07-kissmirror-tunnel-design.md` (§9.4, §18.4).

## 1. Why

Today the dashboard shows each viewer only the repos it can read (auth spec §6.5), and reading
a repo is pulling from it. An instance whose `anonymous` group is closed therefore shows a
visitor the sign-in page, and the only way to show the dashboard to everyone is to let everyone
pull: an open proxy, on the operator's bandwidth, upstream quotas and address.

Two users need the dashboard without the pulls:

- **A public demo instance** (CI spec §8): our own CI pulls through it with a token, and anyone
  can watch the figures move, misses then hits, without being able to pull anything.
- **A company that puts the dashboard on a screen** in an office, or links it from an internal
  page, without giving the screen a token and without publishing what its teams download.

## 2. Goals, non-goals, anti-goals

Goals:
- A third value of `dashboard`: `public`. The dashboard page (`GET /`) and the guides then show
  every eligible repo's figures to anyone, signed in or not.
- What can be pulled, listed or searched does not change: it keeps following read rights.
- What a public viewer sees names no package, image, file or path: only repo names, formats,
  upstream names, counts, sizes, ratios and times.

Non-goals:
- A public `/_status` or `/_metrics`: they keep their current rules. Monitoring has tokens.
- A per-repo choice of what is public. All eligible repos, or none (`true`).
- An option to show the top packages publicly. A later step if a demo needs it.

Anti-goals (failures even if it works):
- Any request without credentials that downloads, lists or searches repo content.
- A package, image or file name, a path, an upstream URL or an upstream error message reaching
  a viewer who cannot read the repo.
- A tunnel repo's hosts, or anything of a hosted repo, reaching such a viewer.
- An existing configuration changing behaviour: `true` and `false` mean what they mean today.

## 3. Approaches

1. **`dashboard: public`, a view filter** (chosen). The dashboard builds one document as today;
   a viewer who cannot read a repo receives that repo's card reduced to its public figures.
   One rule, in `dashboard.Filter`, which the admin UI and MCP already share.
2. **Shared read-only credentials for visitors.** No product change, but read is pull: published
   credentials make the instance an open proxy, and KissMirror has no per-account bandwidth cap.
   Rejected.
3. **A static export** of the figures to a web page. No live view, and glue code that only the
   demo would use. Kept as a fallback only.

## 4. Configuration

```yaml
dashboard: public   # true (default) | false | public
```

- `true` and `false` keep their meaning. `public` implies the dashboard is on.
- `kissmirror config check` and `config show` accept and print the new value; anything else is
  refused with the three allowed values.
- At start with `public`, one `info` event on the dashboard and one log line say that the
  dashboard is public and that pulls still follow read rights.
- With `public` and `anonymous` still holding `*: read` (an open instance), nothing changes for
  the viewer and no warning is added: the instance is already open by the operator's choice.

## 5. Who sees what

The rule extends auth spec §6.5. "Readable" below means: the viewer's rights reach `read` on the
repo, exactly as today.

| Viewer | Repo it can read | Repo it cannot read, eligible | Not eligible |
|---|---|---|---|
| `dashboard: true` (today) | full card | hidden | hidden |
| `dashboard: public` | full card | public card | hidden |

**Eligible**: a configured proxy repo. Not eligible: hosted repos and repos holding hosted bytes
(their objects are originals), tunnel repos (their hosts are egress policy), repos no longer
configured.

**The public card** carries: repo name, format, type; per upstream its name (a preset's own name; any other upstream is shown as "upstream N", since operators name upstreams after their hosts), health (ok / open
breaker) and Docker Hub's announced pull budget; objects, packages and bytes; day and total
counters and the hit ratio; the hourly series; platforms; last used and idle. It omits: top
packages, `UpstreamDoc.LastError` and its time (an error text can carry a URL or a path),
tunnel figures, hosted bytes.

**Events**: a viewer sees the events of the repos it can read, and the instance-wide events once
it can read at least one repo, as today. A viewer who sees a repo only through its public card
sees none of that repo's events, and a viewer who reads nothing sees no events table. (Messages
are free text built by each format, and several name what was requested; filtering their text is
not reliable.)

**Instance figures** (store size, disk, dedup savings): shown to a public viewer, as they name
nothing.

**Guides**: the guides index, a repo's guide and the card's "point a client at this repo" snippet
are served publicly only for an eligible repo **whose upstreams are all presets**: a guide prints
its upstream's registry host (OCI `registryOf`, the rpm rewrite), which for a preset is public and
for an operator's own upstream (an internal Harbor), or a preset given another `url`, is not. A public viewer of any other eligible
repo gets its card without a guide. For a viewer without credentials guides render with the token
placeholder, as they do today for a signed-out reader, and say that pulls need a token.

**The page around it**: the footer links only what the viewer can open (`/_status` and
`/_metrics` only when they would answer it). The objects link of a repo card stays only for
viewers who can read the repo. The sign-in link stays in the top bar.

**What does not change**: every repo endpoint, `GET /v2/` and its probe, `/_status`,
`/_metrics`, `/_mcp`, the objects pages and search keep exactly the rules of the auth spec. A
viewer who reads nothing and is not signed in now gets the public page instead of the redirect
to sign-in or the 401; with `dashboard: true` the redirect and the 401 stay.

## 6. Implementation notes for the builder

- `config.Config.Dashboard` becomes a small type (off / on / public) with YAML that accepts the
  booleans and the word; `resolve.go` and `show.go` follow.
- **Public mode applies to `GET /` and the guides only.** `dashboard.Filter` takes a mode
  argument; the page handler passes the configured one, and every other caller passes the
  standard mode, so they behave exactly as today: `/_status` (`StatusHandler`, through
  `docFor`), the admin UI (`u.status`, which feeds the events/health page and the objects page's
  repo picker `repoNames`) and anything else. MCP's status tool has its own `visible` rule and is
  not touched. In public mode, for a non-readable eligible repo `Filter` appends a reduced copy of
  the `RepoDoc` (the omitted fields zeroed) instead of skipping it, and `ok` is true.
- The page template needs nothing new for the card if the omitted fields are empty; the upstream
  badge's `title` is the last error, so it is empty too.
- Guides: `guideAccess.Readable` answers true for an eligible repo in public mode; the guide
  renderer already handles a viewer without a token.

## 7. Tests

At least, with `anonymous` closed and `dashboard: public`:

- `GET /` without credentials: 200, every eligible repo is listed, no top package name appears,
  no upstream error text appears, no tunnel host appears, no hosted repo appears.
- The same request to a repo path, `/v2/<repo>/manifests/<ref>`, an objects page, search and
  `/_status`: refused exactly as with `dashboard: true` (same status codes as today's tests).
- A token reading one repo sees that repo's full card and the others' public cards.
- An admin sees everything, as today.
- `dashboard: true` with a viewer that reads nothing: the redirect to sign-in and the 401 of
  today, unchanged (the existing tests stay green unchanged).
- `config check` accepts `true`, `false`, `public`, refuses `yes-please` with the allowed values.
- The guides of an eligible preset repo answer 200 without credentials and contain no token; a
  repo with a non-preset upstream shows no guide and no snippet to a public viewer, and its
  upstream host appears nowhere in the public page.
- `/_status` without credentials, and the admin UI's health page and objects picker for a
  signed-in user who reads one repo, are identical with `dashboard: public` and `true`.
- A string search over the rendered public page and its guides for a seeded package name, an
  upstream error message containing a URL, and a tunnel host finds none of them.

## 8. Documentation

- README and the configuration reference: the new value, with the table of §5 in one paragraph.
- `CHANGELOG.md`, Unreleased, Added: "`dashboard: public`: anyone can watch the dashboard's
  figures while pulls keep needing a token; no package name is shown."
- CI spec §8: the sentence "This needs one product change that does not exist yet" is updated to
  point here, and its table's "Anyone" row becomes "the dashboard's figures per repo (no events,
  no package names) and the guides of preset repos": this spec wins over that table.
