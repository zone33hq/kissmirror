# KissMirror step 4: npm pull-through

Status: design approved in conversation on 2026-09-25; this document is the spec for the plan that follows.

Related: the step-1 spec `2026-09-18-kissmirror-core-raw-pypi-design.md` (the store, the engine, the upstream client, the workers, the guides and the matrix, which this step extends and does not repeat), the OCI spec `2026-09-24-kissmirror-oci-design.md` (aliases, which apply here too) and the admin UI spec `2026-09-25-kissmirror-admin-ui-design.md` (the operator pages, which count this format like the others).

---

## 1. Goal

`kissmirror serve` becomes a pull-through cache for npm: npm, yarn (classic and berry), pnpm and bun install through it from registry.npmjs.org and from private registries with pinned names. A tarball is fetched once and served from disk after. A lockfile committed by a developer outside the network installs on CI behind the mirror without an edit. The company's scopes never reach the public registry. Nexus-shaped URLs keep working.

## 2. Principles, in addition to step 1's

- **The PyPI shape.** npm has an index document and immutable files, like PyPI. The format reuses the engine's page and file paths and adds no storage primitive; where npm needs something PyPI did not (sha512 verification, a POST pass-through), the engine grows the smallest generic addition.
- **Canonical tarball URLs.** The mirror's tarball URLs have the shape the public registry uses, so that lockfiles work in both directions (§4.3). This is the one place npm departs from PyPI's layout, and it is a client requirement, not a preference.
- **Documents pass through.** The mirror touches one field of the metadata document, the tarball URL. Everything else, known or unknown, reaches the client as the upstream wrote it.
- **Read-only.** Publish, login, users and dist-tag writes are a later hosted step. They answer 405 with one line, never a silent 404.

## 3. Scope

In: the registry read API used by installs and by `npm view`; both metadata variants; tarballs with integrity verification; audit and search forwarded; ping; scoped packages; pinned private upstreams with tokens; presets and the built-in `npm` repo; guides for six environments and the matrix rows; dashboard, `/_status`, admin UI and metrics counting the format like the others.

Out: publish, unpublish, login, whoami, tokens, dist-tag writes, stars, hooks, the `/-/all` legacy listing, the couchdb replication endpoints; merging documents across upstreams; caching audit or search answers; GitHub Packages and other registries as tested presets (they work as user-declared upstreams with `auth` and `file_hosts`, untested).

## 4. Routing

An `npm` repo is served under `/<repo>/` on the main listener, `/npm/` for the built-in repo, plus its aliases. Paths below are relative to that prefix. Anything not listed answers 404; a method not listed for a path answers 405, and a write endpoint (`PUT`, `DELETE`, `POST` other than §4.5) answers 405 with `Allow: GET, HEAD` and the JSON body `{"error":"this mirror is read-only; publishing is not available"}`, because npm prints a JSON body's `error` field and nothing of a plain one (`npm publish` and `npm login` stop on the client side before any request; the guides say so).

### 4.1 Names

A package name is unscoped (`lodash`) or scoped (`@types/node`). In a path a scoped name arrives as `@scope/name` or with the slash encoded, `@scope%2Fname` or `@scope%2fname`; all three mean the same package, and the mirror uses the decoded form in store keys and in URLs it emits. A name is validated with npm's rules for names that exist, not for new ones: at most 214 characters, URL-safe characters, capitals and `~'!()*` accepted (`JSONStream` and other old packages are in lockfiles), one `/` only after a leading `@`, no leading `.` in either part and no leading `_` in an unscoped name, never `-`, `node_modules` or `favicon.ico`; an invalid name answers 400 before any upstream call.

### 4.2 The metadata document (packument)

`GET /<name>` and `HEAD /<name>` serve the package's metadata document. The variant is chosen from `Accept`:

| `Accept` contains | Variant | Store kind |
|---|---|---|
| `application/vnd.npm.install-v1+json` | abbreviated (what installs read) | `page`, key `<name>/-/abbrev` |
| anything else, `application/json` and `*/*` included | full (what `npm view` and `dist-tag ls` read) | `page`, key `<name>/-/full` |

Each variant is a page in the sense of step 1: fetched from the upstream with the matching `Accept`, stored under its own key per repo and upstream, fresh for the upstream's `ttl`, revalidated with `If-None-Match` and the stored ETag (or `If-Modified-Since`) when stale, served with `Content-Type: application/json`, a `Cache-Control: max-age` capped at the same 600 s as PyPI pages, and an ETag that is the sha256 of the rendered body, so that a client's `If-None-Match` answers 304. A name the upstream answers 404 for is cached as not found for `not_found_ttl`.

The body is the upstream's document with one change: every `versions.<v>.dist.tarball` is rewritten to the mirror's URL of §4.3, spliced into the upstream's bytes, so that every other field, known or unknown, key order and spacing included, reaches the client as the upstream wrote it; a version whose tarball the mirror could not serve (a host outside the upstream's and its `file_hosts`, a denied name, no or malformed `dist`, credentials in the URL, a scheme other than http or https) is dropped from the document, as PyPI's filter drops what it cannot serve, with one event for a foreign host. A document over 64 MiB is refused with 502 and an event naming the package, because a client that installs it would time out anyway and the mirror must not swallow the memory. A document is rendered once per key, under a singleflight, with the tarball URLs' base as a sentinel, so that one rendered copy serves every host, prefix and alias; the base is substituted while the answer is written, the ETag derives from the copy and the base; at most four renders of documents over 1 MiB run at a time, and a render costs about 1.2 times the document beyond the stored page (measured: 24 concurrent cold requests for the full `@types/node` document peak the process at about 60 MB).

`GET /<name>/<version>` (a single version, `npm view name@1.2.3` and older yarn) and `GET /-/package/<name>/dist-tags` are derived from the cached full document, no upstream call of their own: the version's object with its tarball rewritten, or the `dist-tags` object; an unknown version answers 404. `<version>` may also be a dist-tag name (`latest`), resolved through `dist-tags`.

### 4.3 Tarballs

`GET /<name>/-/<file>.tgz` and `HEAD` serve a tarball, an immutable file (`file` kind, key `<name>/-/<file>.tgz`, per repo and upstream). `<file>` is what the upstream's document names, normally `<unscoped-name>-<version>.tgz`; a `<file>` that is not a plain file name (a slash, `..`, control characters, or not ending in `.tgz`) answers 400.

Rewritten tarball URLs are absolute, as npm requires, and canonical: `<scheme>://<host>/<repo>/<name>/-/<file>.tgz` with the request's scheme and host as the guides compute them (`X-Forwarded-Proto` and `X-Forwarded-Host` honoured from a peer in `trusted_proxies`), the repo's own prefix or the alias the request came through, the decoded name (`@scope/name`), and no upstream segment. Two facts fix this shape:

- npm's `replace-registry-host` setting (default `npmjs`) rewrites a lockfile's `resolved` URLs that point at `registry.npmjs.org` to the configured registry at install time, keeping the path. A lockfile committed outside the network therefore installs through the mirror only when the mirror serves the public registry's path shape.
- A lockfile generated behind the mirror then carries `<mirror>/npm/<name>/-/<file>.tgz`, the same shape with another host. npm does not rewrite it back (probed: `replace-registry-host` replaces the host only and keeps the `/npm/` path, which the public registry answers 404 for), so the guides give the search-and-replace of `<mirror>/npm/` by `https://registry.npmjs.org/`; the canonical shape is what makes that a one-line edit.

On a miss the mirror finds the upstream and the URL through its own documents: a name matched by an upstream's `names` is asked from that upstream only; otherwise the upstreams are tried in order and the first whose abbreviated document lists a version with this `<file>` in `dist.tarball` wins (the document is fetched if not cached, which is the case for a lockfile install that skipped the metadata call; the abbreviated variant is the one installs read, so it is the one most likely cached), and the choice is remembered in a bounded origins cache, so that a repo with one candidate upstream reads no document on a hit and a repo with several reads one per package until the cache is warm. The upstream is chosen before the engine's file request, which names its upstream. The tarball is fetched from that URL, subject to the upstream's egress fence (§6), verified (§4.4), and stored; a tarball URL that does not end in `.tgz` (a repository manager's own shape) is served under the name `<unscoped-name>-<version>.tgz`. A `<file>` no upstream's document lists answers 404; the document itself is the negative answer, bounded by its `ttl` and the engine's revalidation floor, so no separate not-found entry is written.

Hits keep `sendfile`, ranges and HEAD, exactly as PyPI files.

### 4.4 Integrity

npm documents carry `dist.integrity` (an SRI string, `sha512-<base64>` in practice) and older ones only `dist.shasum` (hex sha1). The fill verifies the strongest hash present: sha512 when `integrity` has it, sha1 from `shasum` otherwise; a mismatch found before the answer began is a 502 with an event and nothing stored, and one found after the headers went out is an aborted transfer with the same event and nothing stored, as a sha256 mismatch is for PyPI (the client's own integrity check catches the truncated answer and reports it); an SRI `sha256-<base64>` alone is verified as sha256. A version with neither is stored unverified with an `info` event naming the package once per name per start. The engine's file request therefore accepts a hash of any of sha256, sha512 or sha1, one per fill; the store's sidecar records which one was checked. Clients verify integrity themselves from their lockfile too; the mirror's check is what keeps a corrupt download from being cached and served to everyone.

### 4.5 Services: audit, search, ping

- `POST /-/npm/v1/security/advisories/bulk` (npm 7 and later, pnpm, yarn berry) and `POST /-/npm/v1/security/audits/quick` and `.../audits` (npm 6, yarn classic): forwarded to the first upstream with `services: true` (§5.2) with the request's `Content-Type` and `Accept`, the body decoded from gzip when npm sent it so (another `Content-Encoding` answers 415), and with every package name pinned to another upstream removed from the body first (the keys of the bulk object; `requires` and `dependencies` at every level and the `install`/`remove` entries of the legacy shape; a body that is not JSON goes through untouched), because the body is the lockfile's package list and the pinned scopes must not reach the public registry; the legacy body's own root `name` is kept (it is the project's, not a dependency, and the audit needs it), a lockfile v1 alias written as a value (`"version": "npm:@myco/x@1.0.0"`) is not stripped, and the `audit=false` pitfall covers both; the stripper walks the body in one pass and refuses a legacy body nested deeper than 64 levels with 400, because its first version rescanned every subtree per level and a hostile 7.5 KB request nested ten thousand levels cost 25 s of CPU (found by the re-review). The answer's status, `Content-Type`, `Content-Encoding` and body are relayed, with no `Content-Type` invented when the upstream sends none, and every other header dropped. The request body is capped at 8 MiB (413 above); nothing is cached; the request is counted as `passthrough`. Without such an upstream the answer is 404, which `npm install` ignores and `npm audit` reports as an unavailable endpoint.
- `GET /-/v1/search` with its query string: forwarded the same way, never cached.
- `GET /-/ping`: `200 {}` from the mirror itself. `GET /-/whoami`: 401 with `{"error":"this mirror is anonymous"}`, so a client that probes it gets a clear answer rather than a 404 it misreads.

### 4.6 Client credentials

A client configured with an `_authToken` or `_auth` for the mirror's URL sends an `Authorization` header. The mirror ignores it and never forwards it: reads are anonymous, and upstream credentials come from the configuration only.

## 5. Configuration

### 5.1 Presets and the built-in repo

```yaml
presets:
  registry.npmjs.org:
    format: npm
    url: https://registry.npmjs.org/
    services: true
    ttl: 10m
repos:
  npm: { format: npm, upstreams: [{ preset: registry.npmjs.org }] }
```

The built-in repo is enabled by default, like `pypi` and the seven registries; `builtin_repos: false` turns it off with the others. The public registry serves its tarballs from its own host, so the preset needs no `file_hosts`.

> Amended by `2026-09-25-kissmirror-defaults-first-run-design.md` (§7, §8): once that step lands (after Plan G), `npm` is a catalogue entry with a `note:`, which exists only when listed under `repos:`. Plan G itself is unchanged.


### 5.2 Format-specific keys

| Key | Where | Meaning |
|---|---|---|
| `format: npm` | repo | this format |
| `services` | preset or upstream | audit and search are forwarded to the first upstream with `true`; default `false` |
| `file_hosts` | preset or upstream | as step 1: the hosts tarball URLs may name beside the upstream's own |
| `ttl` | upstream | freshness of both document variants; tarballs are immutable. Default `10m` |
| `not_found_ttl` | upstream | as step 1; applies to documents and to tarballs no document lists. Default `10m` |
| `aliases` | any repo | path prefixes, OCI spec §4.4; a Nexus `/repository/npm-group/` alias is the drop-in |

Validation fails the start on `services: true` on a non-npm upstream (a `false` loads, and `config show` writes `services` true or false on every npm upstream only, so that a `false` overriding the preset survives a reload). An `npm` repo with no upstream that has `services: true` starts, with one warning line and one event: audit and search will answer 404.

### 5.3 Private registries and pins

```yaml
repos:
  npm:
    upstreams:
      - name: nexus
        url: https://nexus.corp/repository/npm-hosted/
        auth: { token_file: /etc/kissmirror/nexus-npm-token }
        names: ["@myco/*"]
      - preset: registry.npmjs.org
```

Step 1's rules apply unchanged: the list order is a security decision; a name matched by `names` is asked from that upstream only, even while it is down; a name matched by none goes to the first upstream that has it; documents are never merged across upstreams. Glob matching is on the full decoded name, so `@myco/*` pins the scope and `myco-*` pins a prefix. `auth` is step 1's block: `token_file` or `token_env` sends `Authorization: Bearer`, `username` with `password_file` or `password_env` sends basic auth; an npm token from `npm token create` is the bearer form.

## 6. Upstream client

Unchanged from step 1: `Accept-Encoding: identity`, the breaker, the rate-limit gauges, the redirect rule that drops credentials across hosts, and the egress fence (a tarball is fetched from the upstream's own host or one of its `file_hosts`, anything else is refused with an event). Two additions, generic:

- **POST pass-through** (§4.5): the client gains a bounded-body POST for a named upstream, used by the audit endpoints and by nothing else in this step. The request's `Authorization` is never forwarded; the upstream's own `auth` is applied as for GET.
- **Hash choice** (§4.4): the fill verifies sha256, sha512 or sha1 as the request names, one of them.

Documents are fetched with the variant's `Accept` and with `If-None-Match` on revalidation; a 304 refreshes the fetch time and keeps the stored body.

## 7. Store and index

Keys per repo and upstream: `<name>/-/abbrev` and `<name>/-/full` (pages), `<name>/-/<file>.tgz` (files). `PackageName` maps every key to `<name>`, so the index, the dashboard's package browser, the admin UI's search and `kissmirror admin purge <repo> '<name>/*'` (the glob matches keys) work per package; a scoped name keeps its `@scope/` in the package name. Cleanup, reconcile and the not-found cache apply as in step 1; a purge of a package removes both documents and its tarballs.

## 8. Dashboard, `/_status`, metrics, admin

Nothing format-specific: the `npm` repo appears with hits, misses, stale answers, bytes and upstream health like the others; `kissmirror_requests_total` carries `repo="npm"`; the admin UI's objects, search, purge and invalidate act on the keys of §7. The plain-HTTP guide variant and the events are unchanged.

## 9. Guides and client matrix

### 9.1 Guides

One template per environment, rendered for the instance (host, plain HTTP or TLS, pinned upstreams) and served at `/_guides/npm/<env>` and by `kissmirror client-config npm --env <env>`:

| Env | Snippet |
|---|---|
| `npm` | `.npmrc`: `registry=<mirror>/npm/`; the CI variable `NPM_CONFIG_REGISTRY=<mirror>/npm/`; the check `npm ping --registry <mirror>/npm/` |
| `yarn` (classic 1.x) | `yarn config set registry <mirror>/npm/`, or `.yarnrc`: `registry "<mirror>/npm/"` |
| `yarn-berry` | `.yarnrc.yml`: `npmRegistryServer: "<mirror>/npm/"`, plus `unsafeHttpWhitelist: ["<host>"]` when the mirror is plain HTTP |
| `pnpm` | `.npmrc`: `registry=<mirror>/npm/` |
| `bun` | `bunfig.toml`: `[install]` `registry = "<mirror>/npm/"` |
| `docker` | `ARG NPM_CONFIG_REGISTRY=<mirror>/npm/` before the install step, so that the image build installs through the mirror and the argument leaves no trace in the final image |

Every guide's pitfalls say what its own client does: npm rewrites public-registry URLs in a lockfile to the configured registry by default (`replace-registry-host=npmjs`) but records the mirror's URL in a lockfile it writes and does not rewrite that back, so a lockfile generated behind the mirror installs elsewhere after a search-and-replace; yarn classic and bun record tarball URLs and fetch them verbatim, so a lockfile of theirs naming the public registry goes around the mirror; yarn berry and pnpm record no registry URL, so their lockfiles are portable both ways; a `@myco:registry=` line is unnecessary, the mirror pins the scope; `npm install` and `npm ci` run `npm audit` by default and send the lockfile's package names and versions to the services upstream, the mirror strips the names pinned to other upstreams, and `audit=false` in `.npmrc` (or `--no-audit`) keeps the whole list inside; `npm audit` works only when an upstream has `services`; `npm publish` and `npm login` stop on the client side, there is nothing to log in to.

### 9.2 Client matrix

Rows added to `test/e2e/matrix.yaml`, each a pinned image running its guide's snippets verbatim against the test instance and the fixture registry. The npm rows and the Dockerfile row then install from a lockfile whose `resolved` URLs name `registry.npmjs.org` (proving the canonical-URL rule through `replace-registry-host`) and run a second `ci`; the yarn, pnpm and bun rows install, then run a frozen install from their own lockfile into an empty cache, because those clients either fetch lockfile URLs verbatim or record none; every row asserts that no tarball request came from the client and that the second run produced hits only. Three rows beyond the list: the pinned scope (`npm-pinned`), a Nexus-shaped alias (`npm-nexus-alias`, quick tier) and the Dockerfile build; `npm-node24` is the other quick-tier row:

- npm as shipped by the current Node LTS images (`node:22`, `node:24`; Node 20 reached its end of life on 2026-04-30 and the support policy of step 1 §11.7 removes a row with it), and the `npm` package of Debian stable, the two most recent Ubuntu LTS releases and RHEL 9's `nodejs:22` module;
- yarn 1.22 and the current yarn berry line, both through `corepack` on the newest Node LTS image;
- the current pnpm, through `corepack`;
- bun, the edge column (`edge: true` on the row): run only with `KISSMIRROR_E2E_EDGE=1`, which the nightly job sets; never in the quick tier.

The client support policy of step 1 §11.7 applies: a row is added with a distribution release and removed at the end of its standard support.

## 10. Testing and acceptance

Unit tests, against a fake registry in the format's own harness: both variants and the `Accept` rule; scoped names in all three encodings; the rewrite leaving every other field intact (a document with unknown fields round-trips); the 64 MiB cap; ETag revalidation and 304 both ways; not-found caching; tarball resolution through the document, with the pinned case, the ordered case and the lockfile case (no prior metadata call); sha512, sha1 and unverified fills, and a mismatch; absolute URLs from the request host, from a trusted forwarded host and through an alias; audit forwarded with its body, refused over 8 MiB, 404 without a services upstream; write endpoints answering 405; the client's `Authorization` never reaching the fake. A fuzz test on the document rewriter.

End to end: the fixture gains a registry with a few packages, one scoped and pinned to a second fixture upstream, one with a dependency tree and a lockfile; the instance test runs the matrix rows of §9.2.

Live, opt-in: an install of a small package tree from registry.npmjs.org through the mirror, `npm view` on it, and `npm audit` against it.

Acceptance:

1. Every matrix row is green, bun excepted, and the second run of each is hits only.
2. A lockfile whose `resolved` URLs name registry.npmjs.org installs through the mirror with npm, and the fixture's log shows every tarball request came from the mirror, none from the client.
3. The pinned scope never produces a request to the public fixture; the public names never reach the pinned one.
4. `npm view` and `npm dist-tag ls` answer from the cache with no upstream call on the second try.
5. A tarball altered on the fixture between two fills is refused (integrity), and the previous good copy keeps serving.
6. Hits keep `sendfile` (the step-1 test extended to a tarball).
7. The dashboard, `/_status`, `/_metrics` and the admin UI count and list the `npm` repo like the others; a purge of a package from the admin UI removes its documents and tarballs.
8. `kissmirror config check` refuses `services` on a non-npm upstream with a key-named message.

## 11. Internal components (additions)

- `internal/format/npm`: `New(format.Deps)`, the handler (routing of §4), the name rules (§4.1), the document rewriter (§4.2, §4.3), tarball resolution (§4.3), the services pass-through (§4.5), the guides (§9.1), a fake registry harness and a fuzz test.
- `internal/config`: `FormatNPM`, the `services` key, the preset and built-in repo, the validation of §5.2.
- `internal/cache` and `internal/upstream`: the hash choice on file fills (§4.4) and the bounded POST pass-through (§6); both generic and both tested in their own packages.
- `cmd/kissmirror/formats.go`: the registration.
- `test/e2e/fixture`: the registry fixture; `test/e2e/matrix.yaml`: the rows of §9.2; `test/live`: the npmjs case.

## 12. Departures from earlier documents

| Earlier | Now |
|---|---|
| Step-1 spec §14 lists npm as step 3 after Docker/OCI | The admin UI took step 3 (decision of 2026-09-25); npm is step 4, apt and apk follow, RPM and Maven later |
| PyPI files live under `files/<upstream>/<project>/` | npm tarballs live under `<name>/-/<file>.tgz` with no upstream segment, for the lockfile rule of §4.3; the upstream is recovered from the document |
| Step 1 verifies sha256 only | The fill verifies the hash the format names: sha256, sha512 or sha1 |
| The upstream client is GET and HEAD only | A bounded POST pass-through exists for the audit endpoints |

## 13. Assumptions

- npm, yarn, pnpm and bun all fetch tarballs from the document's `dist.tarball` URL verbatim, and all send `Accept: application/vnd.npm.install-v1+json` for installs; the matrix is the check.
- The public registry's tarball URLs stay on `registry.npmjs.org`; if they ever move to another host, the preset gains a `file_hosts` entry, which is a data change.
- The trusted network of step 1 holds: the mirror is anonymous read, so the audit request's package list, which is the lockfile's content, goes to the public registry only when the operator keeps the npmjs preset's `services: true`, with the names pinned to other upstreams removed (§4.5) and the `audit=false` setting in every guide for operators who want none of it sent.
- Lockfile hosts are the users' concern beyond the guides' pitfalls: the mirror cannot make a yarn lockfile portable.

## 14. Amendments after the drafting and the review (2026-09-25)

The code of Plan G was drafted, integrated against the real clients of the matrix and the public registry, reviewed with a live probe and fixed before the plan was assembled; where it departs from the sections above, the code is right and the sentence is corrected in place (§4 the refusal body, §4.1 names, §4.2 the rewrite, the filter and the render bounds, §4.3 the lockfile rule and the resolution, §4.4 the mismatch, §4.5 the audit bodies, §5.2 `services`, §7 the purge glob, §9.1 the environments and the pitfalls, §9.2 the rows, §13 the audit assumption). What the review found and the fixes changed:

- **Memory (review C1, Critical).** The first draft rendered a document per host and per request, with no deduplication and no bound: 24 concurrent cold requests for the full `@types/node` document took the process to 2.2 GB. The fix renders one copy per document with a sentinel base substituted at write time, deduplicates concurrent renders, bounds renders of documents over 1 MiB to four at a time, and splices the tarball URLs into the upstream's bytes instead of decoding the document (about 1.2 times the document per render); the same burst now peaks at about 60 MB. The operator note in the package comment of `internal/format/npm` states the costs and the `GOMEMLIMIT` advice for a small machine.
- **The audit bodies (review I1).** `npm install` and `npm ci` send the lockfile's package list to the services upstream by default, pinned scopes included, which §1 forbids; the mirror now strips the names pinned to other upstreams from both audit body shapes, and every guide says how to keep the whole list inside. The legacy body's root `name` (the project's own) is still sent, it is not a dependency and the audit needs it; an alias written as a value is not stripped; the stripper is one linear pass, capped at 64 levels of JSON nesting (objects and arrays together, which is about 31 levels of physically nested `node_modules` in a legacy body, far beyond what npm 6 or Yarn 1 produce), after the re-review found its first version quadratic in depth.
- **The refusal body (review I2)** is JSON, so that npm shows the sentence.
- **Relayed answers (review M2)**: no `Content-Type` is invented when the upstream sends none.
- **A request without a `Host`** answers 400 rather than emitting `http:///` URLs (review M4).
- **The engine's generic additions (lane A1)**: file fills verify sha256, sha512 or sha1 as the format names them and record the algorithm in the sidecar (`verified`); a bounded POST in the upstream client and a `Forward` in the engine relay one request to one upstream, never stored; a pypi `sha256` value that is not 64 hex digits now fails before the download rather than after it.
- **Not done in this step**: an upstream document over 64 MiB fails in the upstream client and reaches the format as a plain upstream error, so the 502 carries no event naming the package; a repo with several upstreams reads one document per package after a restart until the origins cache is warm; the abbreviated document is decoded once per tarball miss; the live suite moves its listeners to free ports when the default ones are taken (a change to the step-1 live harness, which otherwise still runs with no configuration file).
