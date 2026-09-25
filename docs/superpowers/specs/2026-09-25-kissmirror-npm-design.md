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

An `npm` repo is served under `/<repo>/` on the main listener, `/npm/` for the built-in repo, plus its aliases. Paths below are relative to that prefix. Anything not listed answers 404; a method not listed for a path answers 405, and a write endpoint (`PUT`, `DELETE`, `POST` other than §4.5) answers 405 with the body `this mirror is read-only; publishing is not available` and `Allow: GET, HEAD`.

### 4.1 Names

A package name is unscoped (`lodash`) or scoped (`@types/node`). In a path a scoped name arrives as `@scope/name` or with the slash encoded, `@scope%2Fname` or `@scope%2fname`; all three mean the same package, and the mirror uses the decoded form in store keys and in URLs it emits. A name is validated with npm's rules (lower case, at most 214 characters, no leading `.` or `_`, URL-safe characters, one `/` only after a leading `@`); an invalid name answers 400 before any upstream call.

### 4.2 The metadata document (packument)

`GET /<name>` and `HEAD /<name>` serve the package's metadata document. The variant is chosen from `Accept`:

| `Accept` contains | Variant | Store kind |
|---|---|---|
| `application/vnd.npm.install-v1+json` | abbreviated (what installs read) | `page`, key `<name>/-/abbrev` |
| anything else, `application/json` and `*/*` included | full (what `npm view` and `dist-tag ls` read) | `page`, key `<name>/-/full` |

Each variant is a page in the sense of step 1: fetched from the upstream with the matching `Accept`, stored under its own key per repo and upstream, fresh for the upstream's `ttl`, revalidated with `If-None-Match` and the stored ETag (or `If-Modified-Since`) when stale, served with `Content-Type: application/json`, a `Cache-Control: max-age` capped at the same 600 s as PyPI pages, and an ETag that is the sha256 of the rendered body, so that a client's `If-None-Match` answers 304. A name the upstream answers 404 for is cached as not found for `not_found_ttl`.

The body is the upstream's document re-serialised with one change: every `versions.<v>.dist.tarball` is rewritten to the mirror's URL of §4.3. Top-level fields and per-version fields, known or unknown, pass through; key order may change, whitespace is not preserved. A document over 64 MiB is refused with 502 and an event naming the package, because a client that installs it would time out anyway and the mirror must not swallow the memory.

`GET /<name>/<version>` (a single version, `npm view name@1.2.3` and older yarn) and `GET /-/package/<name>/dist-tags` are derived from the cached full document, no upstream call of their own: the version's object with its tarball rewritten, or the `dist-tags` object; an unknown version answers 404. `<version>` may also be a dist-tag name (`latest`), resolved through `dist-tags`.

### 4.3 Tarballs

`GET /<name>/-/<file>.tgz` and `HEAD` serve a tarball, an immutable file (`file` kind, key `<name>/-/<file>.tgz`, per repo and upstream). `<file>` is what the upstream's document names, normally `<unscoped-name>-<version>.tgz`; a `<file>` that is not a plain file name (a slash, `..`, control characters, or not ending in `.tgz`) answers 400.

Rewritten tarball URLs are absolute, as npm requires, and canonical: `<scheme>://<host>/<repo>/<name>/-/<file>.tgz` with the request's scheme and host as the guides compute them (`X-Forwarded-Proto` and `X-Forwarded-Host` honoured from a peer in `trusted_proxies`), the repo's own prefix or the alias the request came through, the decoded name (`@scope/name`), and no upstream segment. Two facts fix this shape:

- npm's `replace-registry-host` setting (default `npmjs`) rewrites a lockfile's `resolved` URLs that point at `registry.npmjs.org` to the configured registry at install time, keeping the path. A lockfile committed outside the network therefore installs through the mirror only when the mirror serves the public registry's path shape.
- A lockfile generated behind the mirror then carries `<mirror>/npm/<name>/-/<file>.tgz`, the same shape with another host, which npm rewrites back the other way for a developer configured against the public registry.

On a miss the mirror finds the upstream and the URL through its own documents: a name matched by an upstream's `names` is asked from that upstream only; otherwise the upstreams are tried in order and the first whose cached full or abbreviated document lists a version with this `<file>` in `dist.tarball` wins (the document is fetched if not cached, which is the case for a lockfile install that skipped the metadata call). The tarball is fetched from that URL, subject to the upstream's egress fence (§6), verified (§4.4), and stored. A `<file>` no upstream's document lists answers 404, cached for `not_found_ttl`.

Hits keep `sendfile`, ranges and HEAD, exactly as PyPI files.

### 4.4 Integrity

npm documents carry `dist.integrity` (an SRI string, `sha512-<base64>` in practice) and older ones only `dist.shasum` (hex sha1). The fill verifies the strongest hash present: sha512 when `integrity` has it, sha1 from `shasum` otherwise; a mismatch fails the fill (502, an event, nothing stored), as a sha256 mismatch does for PyPI. A version with neither is stored unverified with an `info` event naming the package once per name per start. The engine's file request therefore accepts a hash of any of sha256, sha512 or sha1, one per fill; the store's sidecar records which one was checked. Clients verify integrity themselves from their lockfile too; the mirror's check is what keeps a corrupt download from being cached and served to everyone.

### 4.5 Services: audit, search, ping

- `POST /-/npm/v1/security/advisories/bulk` (npm 7 and later, pnpm, yarn berry) and `POST /-/npm/v1/security/audits/quick` and `.../audits` (npm 6, yarn classic): forwarded as received, body and `Content-Type` included, to the first upstream with `services: true` (§5.2); the answer's status, `Content-Type` and body are relayed. The request body is capped at 8 MiB (413 above); nothing is cached; the request is counted as `passthrough`. Without such an upstream the answer is 404, which `npm install` ignores and `npm audit` reports as an unavailable endpoint.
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

Validation fails the start on `services` on a non-npm upstream. An `npm` repo with no upstream that has `services: true` starts, with one warning line and one event: audit and search will answer 404.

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

Keys per repo and upstream: `<name>/-/abbrev` and `<name>/-/full` (pages), `<name>/-/<file>.tgz` (files). `PackageName` maps every key to `<name>`, so the index, the dashboard's package browser, the admin UI's search and `kissmirror admin purge --package` work per package; a scoped name keeps its `@scope/` in the package name. Cleanup, reconcile and the not-found cache apply as in step 1; a purge of a package removes both documents and its tarballs.

## 8. Dashboard, `/_status`, metrics, admin

Nothing format-specific: the `npm` repo appears with hits, misses, stale answers, bytes and upstream health like the others; `kissmirror_requests_total` carries `repo="npm"`; the admin UI's objects, search, purge and invalidate act on the keys of §7. The plain-HTTP guide variant and the events are unchanged.

## 9. Guides and client matrix

### 9.1 Guides

One template per environment, rendered for the instance (host, plain HTTP or TLS, pinned upstreams) and served at `/_guides/npm/<env>` and by `kissmirror client-config --repo npm --env <env>`:

| Env | Snippet |
|---|---|
| `npm` | `.npmrc`: `registry=<mirror>/npm/`; the CI variable `NPM_CONFIG_REGISTRY=<mirror>/npm/`; the check `npm ping --registry <mirror>/npm/` |
| `yarn` (classic 1.x) | `yarn config set registry <mirror>/npm/`, or `.yarnrc`: `registry "<mirror>/npm/"` |
| `yarn-berry` | `.yarnrc.yml`: `npmRegistryServer: "<mirror>/npm/"`, plus `unsafeHttpWhitelist: ["<host>"]` when the mirror is plain HTTP |
| `pnpm` | `.npmrc`: `registry=<mirror>/npm/` |
| `bun` | `bunfig.toml`: `[install]` `registry = "<mirror>/npm/"` |
| `dockerfile` | `ARG NPM_CONFIG_REGISTRY=<mirror>/npm/` before the install step, so that the image build installs through the mirror and the argument leaves no trace in the final image |

Every guide's pitfalls say: lockfiles record tarball URLs; npm rewrites public-registry URLs to the configured registry by default (`replace-registry-host=npmjs`) and mirror URLs back the other way, yarn and pnpm rewrite nothing, so a lockfile generated behind the mirror carries the mirror's host and installs elsewhere only with npm or after a search-and-replace; a `@myco:registry=` line is unnecessary, the mirror pins the scope; `npm audit` works only when an upstream has `services`.

### 9.2 Client matrix

Rows added to `test/e2e/matrix.yaml`, each a pinned image running its guide's snippets verbatim against the test instance and the fixture registry, then `install` from a lockfile whose `resolved` URLs name `registry.npmjs.org` (the fixture answers as that host through the mirror's rewrite rule), then a second `ci`; the harness asserts that every tarball the fixture served went through the mirror and that the second run produced hits only:

- npm as shipped by the three current Node LTS images (`node:20`, `node:22`, `node:24`), and the `npm` package of Debian stable, the two most recent Ubuntu LTS releases and RHEL 9's `nodejs:20` module;
- yarn 1.22 and the current yarn berry line, both through `corepack` on the newest Node LTS image;
- the current pnpm, through `corepack`;
- bun, the edge column: nightly, never blocking.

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
- The trusted network of step 1 holds: the mirror is anonymous read, so the audit request's package list, which is the lockfile's content, goes to the public registry only when the operator keeps the npmjs preset's `services: true`.
- Lockfile hosts are the users' concern beyond the guides' pitfalls: the mirror cannot make a yarn lockfile portable.
