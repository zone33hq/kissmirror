# KissMirror step 8: Maven pull-through

Status: design approved in conversation on 2026-09-26; this document is the spec for the plan that follows (Plan O). §12 records what the code-first drafting, the integration against real clients and the review changed; it is authoritative where the sections above it differ.

Related: the step-1 spec `2026-09-18-kissmirror-core-raw-pypi-design.md` (the store, the engine, the upstream client, `names` and pins, the guides and the matrix, which this step extends and does not repeat), the OCI spec `2026-09-24-kissmirror-oci-design.md` (aliases, which give the Nexus drop-in), the defaults spec `2026-09-25-kissmirror-defaults-first-run-design.md` (the catalogue, `init`, `presets`), the npm spec `2026-09-25-kissmirror-npm-design.md` (the shape this format follows: revalidated documents, immutable verified files) and the apk spec `2026-09-25-kissmirror-apk-design.md` (the listing rule of its §12).

---

## 1. Goal

`kissmirror serve` becomes a pull-through cache for Maven repositories: Maven (3.9 and 4), Gradle (8 and 9) and sbt, in CI jobs and in Dockerfiles, fetch dependencies and Gradle plugins through the mirror from Maven Central, Google's Maven repository and the Gradle Plugin Portal. An artifact is fetched once, verified against the checksum its upstream publishes beside it, and served from disk after. A team leaving Nexus changes the mirror URL in `settings.xml` and nothing else.

## 2. Principles, in addition to step 1's

- **The checksum file is the anchor.** A Maven repository has no signed index; each artifact has a `.sha256` or `.sha1` beside it on the same upstream. The mirror fetches that file first, stores it, and verifies the artifact against it, so nothing unverified is stored (for an upstream that publishes a checksum).
- **The mirror computes what must agree.** `maven-metadata.xml` changes when a version is published; its checksum files would change with it. The mirror serves the metadata's checksum files computed from the metadata bytes it holds, so a client never sees a pair that disagrees.
- **No merging.** Each upstream is its own repo; clients already route each repository id to its mirror. A repo with several upstreams serves the first upstream that has the path, without merging metadata.
- **No engine change.** Every check is a whole-file sha256 or sha1, which the engine's fill already verifies (`Resolve` returning `"<algo>:<hex>"`).
- **Read-only.** Hosted Maven repositories (`mvn deploy`) are the hosted step. `PUT` answers 405 with the read-only line of the npm spec §4.

## 3. Scope

In: the Maven 2 repository layout (`<group path>/<artifactId>/<version>/<artifactId>-<version>[-<classifier>].<ext>`); `maven-metadata.xml` at the artifact and version levels; checksum files (`.sha1`, `.md5`, `.sha256`, `.sha512`) and signatures (`.asc`) of artifacts; timestamped and plain snapshots from a user's own upstreams; Gradle module metadata (`.module`) and plugin markers; the Plugin Portal's redirects; three presets and catalogue entries (§5.1); guides for Maven, Gradle, sbt, Dockerfiles, a private repository and the Nexus drop-in; matrix rows; dashboard, `/_status`, admin UI and metrics counting the format like the others.

Out: hosted repositories and `mvn deploy`; group repositories that merge metadata across upstreams (Nexus's `maven-public`); Central's search API and its `.index/` Lucene index (proxied as a raw object only); Maven's legacy (Maven 1) layout; Ivy layouts; JitPack, the Atlassian, Spring and JBoss repositories as presets (they work as a user's own upstreams); signature verification by the mirror.

## 4. Routing

A `maven` repo is served under `/<repo>/` on the main listener, plus its aliases. A path below the prefix maps one to one onto the same path under the upstream's URL, as for raw (step-1 spec §8.5): the key is the decoded path, and the upstream URL is built from the key. A path that fails `store.ValidateKey` answers 400 before any upstream call. `GET` and `HEAD` are served; any other method answers 405 with `Allow: GET, HEAD`.

### 4.1 Path classes

The format sorts each path into one class, in this order:

| Class | Paths | Served as | Store kind, key |
|---|---|---|---|
| **listing** | ends in `/`, or its last segment names a directory: no dot, or only digits after its last dot (`commons-lang3`, `3.17.0`), the apk rule (apk spec §12, §4.1) | pass-through, never stored | – |
| **metadata** | `…/maven-metadata.xml` | revalidated object (§4.2) | `page`, the path |
| **metadata checksum** | `…/maven-metadata.xml.sha1`, `.md5`, `.sha256`, `.sha512` | computed by the mirror (§4.2), never fetched | – |
| **artifact checksum** | an artifact's `.sha1`, `.md5`, `.sha256`, `.sha512`, `.asc`, and the checksums of an `.asc` | immutable file, stored as the upstream wrote it (§4.3) | `file`, the path |
| **snapshot** | a path under a directory whose name ends in `-SNAPSHOT` | metadata as above; a timestamped file (`x-1.0-20260926.101500-3.jar`) as an artifact; a plain `x-1.0-SNAPSHOT.<ext>` revalidated as raw | as the class it takes |
| **artifact** | any other file below a version directory (`.jar`, `.pom`, `.module`, `.aar`, `.war`, `.zip`, `.klib`, …) | immutable file verified through its checksum file (§4.3) | `file`, the path |
| **other** | anything else: `archetype-catalog.xml`, `robots.txt`, `.index/…`, `.meta/…` | revalidated object, as raw | `raw`, the path |

An artifact path is `<group segments>/<artifactId>/<version>/<file>` with at least one group segment, where `<file>` starts with `<artifactId>-<version>` (for a snapshot, `<version>` without `-SNAPSHOT` followed by a timestamp or by `-SNAPSHOT`); a file that does not fit the layout is of the other class.

### 4.2 Metadata

`maven-metadata.xml` is a revalidated object in the step-1 sense: fresh for the upstream's `ttl` (default `10m`, §5.2), revalidated with `If-None-Match` or `If-Modified-Since` when stale, served stale when the upstream fails and a copy is held, remembered as not found for `not_found_ttl`. `Cache-Control: max-age` is capped at the `ttl`.

A request for `maven-metadata.xml.<algo>` obtains the metadata exactly as a request for `maven-metadata.xml` would (revalidating it when stale), computes `<algo>` over the bytes it holds and answers the lowercase hex digest as `text/plain` with a `Cache-Control` equal to the metadata's. The pair a client fetches in sequence therefore always agrees, whatever the upstream published in between; a metadata answer of 404 makes its checksum 404. Nothing is stored for these paths. The four algorithms are the ones Maven and Gradle ask for; any other suffix is of the other class.

### 4.3 Artifacts

A hit is served from the store with no upstream request, keeping `sendfile`, ranges and HEAD. On a miss, the fill's `Resolve`:

1. obtains `<file>.sha256` as an artifact-checksum file through `Engine.OpenFile` (from the store when held, otherwise fetched once from the same upstream and stored, the pin rules of §5.3 applied to the artifact's path); if the upstream answers 404, obtains `<file>.sha1` the same way;
2. reads the first whitespace-separated token of the file, at most 4 KiB read: a token of exactly 64 (for `.sha256`) or 40 (for `.sha1`) hexadecimal digits, in either case, is the checksum; the rest of the file (some publishers append the file name) is ignored; any other content is "no checksum", never a check that passes;
3. returns the artifact's URL and `"sha256:<hex>"` or `"sha1:<hex>"`.

The engine then fills the artifact and verifies it. A mismatch answers 502, stores nothing, is counted in `kissmirror_hash_mismatch_total` and records a `warn` event. An artifact whose upstream publishes neither file, or only unreadable ones, is stored after the engine's `Content-Length` check only, with `verified` empty, and one `info` event per repo per start names the first such path; the presets always publish checksums (checked on 2026-09-26), so this covers a user's own upstreams.

A checksum file fetched for an artifact is the same stored object a client's later request for it gets, so the client's own check (Maven's `checksumPolicy`, Gradle's dependency verification) sees exactly the checksum the mirror verified against. Checksum and signature files are stored unverified: they are the anchor, and `.asc` is verified by the client.

The Gradle Plugin Portal answers some paths with a `303` to `plugins-artifacts.gradle.org/<group>/<artifact>/<version>/<sha256>/<file>` or to `repo.maven.apache.org`; the engine follows redirects as it does for every format, and the preset lists both hosts in `file_hosts` (§5.1).

### 4.4 Limitations stated in the guides

- `maven-metadata.xml` may lag the upstream by up to the `ttl`: a version published in that window is fetched when asked for by exact version; only `LATEST`, `RELEASE` and version ranges see it late.
- Central's `.index/` is proxied as raw objects; the mirror does not read it.

## 5. Configuration

### 5.1 Presets and catalogue entries

```yaml
presets:
  repo1.maven.org:     { format: maven, url: https://repo1.maven.org/maven2/, ttl: 10m }
  dl.google.com-maven: { format: maven, url: https://dl.google.com/dl/android/maven2/, ttl: 10m }
  plugins.gradle.org:  { format: maven, url: https://plugins.gradle.org/m2/, ttl: 10m, file_hosts: [plugins-artifacts.gradle.org, repo.maven.apache.org] }
catalogue:
  maven-central:  { format: maven, note: "Maven Central; the name Nexus uses", upstreams: [{ preset: repo1.maven.org }] }
  google:         { format: maven, note: "Google's Maven repository (Android, androidx)", upstreams: [{ preset: dl.google.com-maven }] }
  gradle-plugins: { format: maven, note: "the Gradle Plugin Portal; for pluginManagement", upstreams: [{ preset: plugins.gradle.org }] }
```

Checked on 2026-09-26: Central publishes `.sha1`, `.md5` and `.asc` beside every artifact (no `.sha256`) and does not redirect; Google publishes `.sha1`, `.sha256`, `.md5` and `.asc`, and `maven.google.com` redirects to `dl.google.com/dl/android/maven2/`, which is the preset's URL; the Plugin Portal answers `.sha1` itself and redirects `.sha256` and some artifacts as §4.3 says. The live suite asserts that every redirect goes to a host in the preset's `file_hosts` (§9).

Following the defaults spec, a catalogue entry exists only once listed under `repos:`; `kissmirror presets` and `kissmirror init --formats maven` pick them up with no code of their own. Names are frozen once released; `maven-central` is the name Nexus gives the same repository.

### 5.2 Format-specific keys

| Key | Where | Meaning |
|---|---|---|
| `format: maven` | repo | this format |
| `ttl` | preset or upstream | freshness of metadata-class, plain-snapshot and other-class objects; artifacts and their checksum files are immutable. Default `10m`, as npm's documents |
| `not_found_ttl`, `file_hosts`, `auth`, `names`, `aliases` | as step 1 and the OCI spec | unchanged; `file_hosts` is valid on maven repos |

There is no format-wide block: the format parses no index. The `file_hosts` message becomes "file_hosts only applies to pypi, npm, apt, apk, rpm and maven repos" (or its equivalent at the time the step lands).

### 5.3 Private repositories, pins and the Nexus drop-in

A company Maven repository (a hosted Nexus or Artifactory repository) is either its own repo, or the first upstream of `maven-central` with `names` matched on the group path:

```yaml
repos:
  maven-central:
    upstreams:
      - name: company
        url: https://nexus.corp/repository/releases/
        auth: { username: ci, password_file: /etc/kissmirror/maven-password }
        names: ["com/acme/*"]
      - preset: repo1.maven.org
```

For this format `names` match the path below the repo (`com/acme/widget/1.0/widget-1.0.jar` against `com/acme/*`), as raw's do, and the deny list matches both that path and the `groupId:artifactId` of an artifact path (`org.example:bad-lib`): a path matched by a pinned upstream is asked from that upstream only, even while it is down, so a `com/acme` artifact never reaches Central and a public artifact cannot shadow a private one (dependency confusion). `PackageName` returns `groupId:artifactId` taken from the path (`org.apache.commons:commons-lang3`) for the index, the dashboard and the admin UI's search.

A team leaving Nexus keeps its URLs with the OCI spec's `aliases`: `aliases: [repository/maven-central]` on `maven-central` serves `/repository/maven-central/…` too. The `nexus` guide prints the lines.

## 6. Internal components

**`internal/format/maven`**: `New(format.Deps)`; `handler.go` (the classes of §4.1 and the dispatch), `layout.go` (the path parser: group, artifact, version, file, snapshot), `checksum.go` (the checksum-file reader of §4.3 and the computed metadata checksums of §4.2), `package.go` (`PackageName`), `events.go`, `guides.go` with `guides/`, a fake-upstream harness and fuzz tests (`FuzzMavenPath`, `FuzzMavenChecksum`).

**Shared files, lines added only**: `internal/config/config.go` (`FormatMaven`), `internal/config/resolve.go` (the format check, the default `ttl` of 10m, the `file_hosts` rule), `internal/config/defaults.yaml` (three presets and catalogue entries), `cmd/kissmirror/formats.go` (the registration), the e2e harness, `test/e2e/matrix.yaml`, `Makefile` (the fuzz targets).

**Dashboard, `/_status`, metrics, admin**: nothing format-specific. Invalidating a `maven-metadata.xml` makes the next request revalidate it; artifacts stay.

**For the firewall step**: a package's identity (`groupId`, `artifactId`, `version`, the purl `pkg:maven/<groupId>/<artifactId>@<version>`) is in its path; the firewall step reads it from `layout.go`.

## 7. Guides

One template per environment, rendered for the instance and for the listed repos, served at `/_guides/maven/<env>` and by `kissmirror client-config --repo <repo> --env <env>`:

| Env | Snippets | Content |
|---|---|---|
| `maven` | `settings.xml`, `maven.check` | `~/.m2/settings.xml` with one `<mirror>` per listed repo (`<mirrorOf>central</mirrorOf>` → `/maven-central/`, `<mirrorOf>google</mirrorOf>` → `/google/`); the check runs `mvn -q dependency:get -Dartifact=org.apache.commons:commons-lang3:3.17.0` and prints the URL Maven used |
| `gradle` | `init.gradle.kts`, `settings.gradle.kts`, `gradle.check` | an init script for `~/.gradle/init.d/` that points `repositories` and `pluginManagement.repositories` of every build at the mirror, so build files stay as they are; the `settings.gradle.kts` form for teams that keep it in the repository; the check resolves one dependency and one plugin |
| `sbt` | `repositories` | `~/.sbt/repositories` naming the mirror, with `-Dsbt.override.build.repos=true` |
| `dockerfile` | `dockerfile.maven`, `dockerfile.gradle` | `ARG MAVEN_MIRROR=<mirror>`, the settings file or init script written in a `RUN` heredoc, then `mvn -B package` or `gradle build`; no file is added to the build context and no credential is baked in |
| `private` | `settings.private.xml`, `repos.private.yaml` | a company repository as a pinned first upstream or its own repo (§5.3), and the `<server>` block for its credentials when it is its own repo |
| `nexus` | `aliases.yaml` | the `aliases` lines that keep `/repository/<name>/…` working |

A snippet for a repo that is not listed carries a comment naming the line to add under `repos:` and routes nothing to it. Every guide's pitfalls say: the metadata may lag by the `ttl` (§4.4); `mirrorOf *` also sends private repositories to the mirror, so name the ids instead; the init script needs Gradle 8 or later for `pluginManagement`; Gradle's own cache and `--offline` are separate from the mirror; credentials stay out of Dockerfiles.

## 8. Offline fixture and client matrix

### 8.1 Fixture

A static repository tree is committed under `test/e2e/fixture/maven/`, a few KB: two tiny artifacts (a `.jar` with its `.pom`, one with a `.module`), a Gradle plugin marker and its plugin, in two generations of `maven-metadata.xml` (`g2` adds a version); `.sha1` beside every file and `.sha256` beside some, so both resolve paths run; one artifact with no checksum file; a timestamped snapshot with its version-level metadata; a tampered jar (a byte flipped, size kept). `gen.sh` beside it regenerates the tree with `mvn deploy:deploy-file` into a local directory in a pinned `maven` container; it is run by hand and its output committed.

`test/e2e/fixture/maven.go` serves the tree in three layouts (Central's, Google's, the Plugin Portal's, whose plugin artifacts answer `303` to a path named by their sha256, as `plugins-artifacts.gradle.org` does) under one prefix per row family, with per-family counters, and switches generations and the tampered jar in-process, as the other fixtures do.

### 8.2 Client matrix

Rows appended at the end of `test/e2e/matrix.yaml`. Each row runs its guide's snippets verbatim, resolves and builds a small project, then does it again in a second container, which must fetch no artifact from the fixture:

- Maven 3.9 on JDK 17 and JDK 21, Maven 4; Gradle 8 on JDK 17 and Gradle 9 on JDK 21, both with a `plugins {}` block through `gradle-plugins`; Maven 3.9 on JDK 21 and Gradle 9 are the quick tier;
- `maven-google`: a plain Gradle build resolving an `androidx`-style artifact from `google`, with no Android SDK;
- `maven-dockerfile`, `gradle-dockerfile`: `docker build` with the Dockerfile guide, twice with `--no-cache`;
- `maven-push`: the fixture switches to `g2` with the preset's `ttl` at 0; the new version resolves as `LATEST`;
- `maven-private`: a `com/acme` artifact comes from the company upstream, and the Central family is never asked for any `com/acme` path;
- `maven-snapshot`: a timestamped snapshot resolves through a user's upstream;
- the tamper check, with no container;
- edge, nightly, never blocking: sbt.

The client support policy of step 1 §11.7 applies.

## 9. Testing and acceptance

Unit tests, in the format's own harness against a fake upstream:

- The path parser and classes: every class of §4.1, classifiers, `.module`, plugin markers, snapshots timestamped and plain, directory names as listings, files that do not fit the layout, invalid keys answered 400; a fuzz test.
- The checksum reader: a token alone, with a trailing file name, upper case, CRLF, empty, garbage, a token of the wrong length, a file past 4 KiB; unreadable content is "no checksum"; a fuzz test.
- The resolve order: `.sha256`, then `.sha1` on 404, then none with its event; the checksum file stored and served to the client afterwards.
- Computed metadata checksums: the four algorithms, consistent with the served metadata across a revalidation, 404 with the metadata's 404, `Cache-Control` as the metadata's.
- The Plugin Portal's `303` to a `file_hosts` host.
- Pins by group path, the deny list, `PackageName`.
- A mismatch answered 502 with nothing stored.
- Configuration: the presets and catalogue entries, `file_hosts` accepted, `init --formats maven` and `presets`, `config show`; `/_status` lists a maven repo.

End to end: the fixture and rows of §8.

Live, nightly, opt-in: `mvn dependency:get` and a Gradle resolution of a small artifact and a plugin through the three catalogue entries, asserting that every redirect goes to a host in the preset's `file_hosts`.

Acceptance:

1. Every blocking matrix row is green, and each row's second build fetched no artifact from the fixture.
2. An artifact altered on the fixture between two fills is refused, and the good copy keeps serving.
3. `maven-push` is green.
4. `maven-private` never sends a `com/acme` request to the Central family.
5. A `docker build` with the Maven Dockerfile guide, run twice with `--no-cache`, fetches no artifact from upstream the second time.
6. Hits keep `sendfile`.
7. The dashboard, `/_status`, `/_metrics` and the admin UI count and list the `maven` repos like the others.

## 10. Departures from earlier documents

| Earlier | Now |
|---|---|
| Step-1 spec §14 lists Maven last, with Maven Central | Three presets and catalogue entries: Maven Central, Google's Maven repository and the Gradle Plugin Portal |
| Nexus's `maven-public` group merges metadata | No merging; clients route each repository id, and a multi-upstream repo serves the first that has the path (§2) |
| Formats verify against a hash from an index | Maven verifies against the checksum file its upstream publishes beside each artifact, fetched first through the mirror |

## 11. Assumptions

- Maven, Gradle and sbt, in every version of §8.2, fetch an artifact by its exact path and, when they check a checksum, fetch the checksum file beside it; they fetch `maven-metadata.xml` only to resolve versions.
- The presets keep publishing `.sha1` (Central) or `.sha256` (Google) beside every artifact, and the Plugin Portal keeps redirecting only to the hosts of its `file_hosts`; the live suite is the check.
- An upstream never changes an artifact published under a release version; snapshots are the exception the snapshot class handles.
- The trusted network of step 1 holds until the auth step.

## 12. Amendments after the code-first drafting and the review

Made while Plan O was drafted (2026-09-26): two drafting lanes, an integration pass against real Maven, Gradle and sbt clients and the live upstreams, an Opus review of the whole draft, one fix wave, a scoped re-review and a second fix round. Where this section and an earlier one differ, this section holds.

**§4.1 Classes.**
- Besides the apk listing rule, a path below the root that fits neither the artifact layout nor a metadata name is passed through and never stored: directory names such as `31.1-jre`, `javax.inject` or `6.0.0.Final` pass the apk rule, and Central answers such a directory with a 302 to its listing, which would otherwise be stored at the parent key of every artifact below it.
- The other class holds only files at the repo root and under directories whose name starts with `.` (`.meta/`, `.index/`).
- `.meta/prefixes.txt` stays a revalidated raw object; its `.sha1`, `.md5`, `.sha256` and `.sha512` are computed like the metadata's (never fetched, never stored), because Central publishes none and Maven 4 warns "Checksum validation failed" without them (Maven's resolver otherwise reads Central's `X-Checksum-*` headers, which the mirror does not forward).
- A listing's pins and deny list match the directory it names, with a trailing `/` and any checksum or signature suffix cut, so `com/acme`, `com/acme/` and `com/acme.sha1` follow `com/acme/*`.

**§4.2 Computed checksums.** They are digests of the whole held copy, streamed from the store through a new engine call, `cache.(*Page).Open`, with no copy of the file in memory per request; they stop reading when the client's request ends (recorded as 499); a held file larger than `upstream.MaxPage` (64 MiB) answers 502 for its computed checksums without being read, and is itself served whole.

**§4.3 Artifacts.**
- A `.sha256` that exists but does not read falls back to `.sha1`, as a 404 does.
- A bounded memory of upstream 404s (an LRU of 16384 entries per repo, upstream and path, honoured for `not_found_ttl`) covers artifact and checksum files, so a second build asks the upstreams nothing (Gradle probes `.module` and marker `.jar` files that do not exist). The memory saves requests but never decides that an artifact is stored unverified: when no checksum was found, the checksum files skipped because of the memory are asked again, and a checksum file the store holds is never skipped. A checksum or signature file that the upstream does not publish beside an artifact the mirror holds answers 404 from the memory until `not_found_ttl` expires.
- With several upstreams, "the first upstream that has the path" is the first with a checksum file; for an upstream that publishes none, the first that has the artifact. A checksum or signature file is served from the upstream that serves its artifact (the one holding it, or the one that would fill it).
- `ErrUnavailable` while obtaining the checksum answers 502, except on a nearly full disk: a checksum file that cannot be kept then counts as "checksum unavailable", never as "no checksum", and the artifact is proxied from the upstream that would fill it, never stored and with no "no checksum" event (the final review reproduced a race in which the low-disk flag cleared between the checksum lookup and the fill and a tampered artifact was stored without a hash). With one upstream the checksum is looked up before the engine is asked; a held artifact that disappears between the look and the fill answers 502 rather than an unhashed fill. On a nearly full disk a checksum file on a repo with several upstreams is proxied from the artifact's upstream.

**§5.3 Pins, prefixes and aliases.**
- `.meta/prefixes.txt` and its computed checksums answer 404, without asking an upstream, on a repo with more than one upstream or with any `names` pin: the file describes one upstream, and Maven 4's prefix filter would otherwise refuse to ask the mirror for a pinned company group. A repo with one unpinned upstream serves it as the upstream wrote it. The private guide names the pitfall.
- A `names` entry with ':' or without '/' (other than `*`) on a maven upstream is warned about, not refused, by `kissmirror config check` (stderr, exit 0) and by serve's start (a WARN log line and a `warn` event), with the path form suggested (`com.acme.*` → `com/acme/*`); such entries pin nothing.
- Aliases are written with a leading slash: `aliases: [/repository/maven-central]`.

**§7 Guides.**
- `settings.xml` lifts `maven-default-http-blocker` for a plain-http instance (Maven 3.8.1 and later refuse an http mirror otherwise).
- There are no token snippets: a pitfall shows a `<server>` block with `${env.KISSMIRROR_TOKEN}`, and `settings.private.xml` carries its own profile.
- The Gradle init script routes plugin repositories in `beforeSettings`: declared repositories are rewritten as they are added, and the mirror's portal (`kissmirrorGradlePlugins`) stands in for Gradle's implicit portal and is removed as soon as the build names a plugin repository of its own, so a settings `plugins {}` block (which `gradle init` writes) resolves through the mirror and the build's order is kept; `settingsEvaluated` still rewrites plugin and `dependencyResolutionManagement` repositories.
- The checks print the client's log when the client fails; the maven check greps `Downloaded from kissmirror-maven-central:`.
- The sbt snippet also exports `-Dsbt.repository.config=$HOME/.sbt/repositories`, for images whose `HOME` differs from `user.home`.
- The Dockerfiles have no `# syntax=` line (it would pull a frontend from Docker Hub).

**§8 Fixture and rows.**
- Rows share the catalogue repos; a row's family is a segment of its artifacts' group (a `KMFAMILY` placeholder replaced in paths and in POM, metadata and `.module` text, checksums recomputed over the served bytes).
- The fixture serves four layouts: Central's (with a `.meta/prefixes.txt` without `com/`), Google's, the Plugin Portal's (303 to a sha256-named path, `.sha256` to `maven2/`) and a company repository behind Basic auth.
- Stand-in artifacts replace real Central and Portal ones: a `km-maven-plugin` bound to `package`, a stand-in `maven-dependency-plugin` 3.7.0, `commons-lang3` 3.17.0, the Gradle plugins `org.kissmirror.hello` and `com.github.ben-manes.versions` 0.51.0, and a settings plugin `org.gradle.toolchains.foojay-resolver-convention` 1.0.0. `gen.sh` pins Maven 3.9.16 on JDK 17 and Gradle 8.14.5 by digest.
- Sixteen rows: beyond §8.2, `gradle-settings`, `gradle-settings-plugin`, `maven-nexus-alias` and `maven-4-private` (Maven 4 with a pinned company group); Maven 4 is 4.0.0-rc-5; the sbt edge row takes Scala from Central directly (`network:`) and runs as root.

**§9 Live.** The reachability probe sends a User-Agent: Central answers 429 to Go's default.
