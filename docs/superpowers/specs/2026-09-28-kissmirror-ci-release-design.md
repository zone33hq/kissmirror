# KissMirror — CI and release pipeline

Status: design approved in discussion on 2026-09-28; approved, and executed on the `launch` branch on 2026-09-30. §12 records what the execution changed; it is authoritative where the sections above it differ.
Related: the step-1 spec `2026-09-18-kissmirror-core-raw-pypi-design.md` (§13.1 tests and tiers, §13.3 releases and compatibility), the auth spec `2026-09-25-kissmirror-auth-design.md` (§6 the dashboard's access rules), `LICENSING.md`, `SECURITY.md`.

---

## 1. Goal

Every pull request gets a verdict in about fifteen minutes. Every push to `main` that passes publishes an image the internal deploy can follow. Pushing a version tag produces a signed release — binaries, packages, a multi-arch image — with no manual step but one approval, and the release checks itself the way a user would.

The pipeline runs on GitHub Actions for `github.com/zone33hq/kissmirror`. The repository is private until launch; the pipeline works in both states and switches over on its own where it can (§7).

## 2. Decisions

| Question | Decision |
|---|---|
| Runners | GitHub-hosted now. Later, one self-hosted runner on Scaleway for the nightly jobs only (§7.3). |
| Platforms | `linux/amd64` and `linux/arm64`. No macOS or Windows builds until users ask. |
| Image registry | `ghcr.io/zone33hq/kissmirror` only. |
| Packaging | `.tar.gz` archives plus `.deb` and `.rpm` attached to each release. No apt or dnf repository of our own yet. |
| Between releases | An `edge` image from every green push to `main`; no archives, packages or GitHub release. |
| Release notes | A hand-written `CHANGELOG.md`; a release is cut by pushing a tag. |
| Tool | GoReleaser, one `.goreleaser.yaml`, pinned. The image keeps a Dockerfile. |
| Signing | Keyless cosign and GitHub artifact attestations, on from the day the repository is public. |
| CI image source | The public demo instance, with a token (§3.4). |

## 3. Continuous integration

Three workflows in `.github/workflows/`. Every job calls `make` targets, so what CI runs, a laptop runs. Go comes from `actions/setup-go` with `go-version-file: go.mod`.

### 3.1 `ci.yml` — every pull request, and every push to `main` or a `release/X.Y` branch

Jobs run in parallel on `ubuntu-24.04`. All but `release-dry-run`, `dco` and `edge` are required checks.

| Job | Runs | Notes |
|---|---|---|
| `lint` | `make vet` (every build tag, `gofmt`); `go mod tidy` leaves no diff; `goreleaser check` | |
| `unit` | `make test` (`-race`) | 2 min 30 s on an M-series laptop (2026-09-28); expect 5–7 min on a runner. No sharding. |
| `unit-arm64` | `make test` on `ubuntu-24.04-arm` | We ship arm64, so we test it. Public repository only (§7.1). |
| `fuzz` | every fuzz target for 10 s, four shards in parallel | `make fuzz FUZZTIME=10s FUZZ_SHARD=n/4` |
| `e2e-quick` | `make e2e-quick` with `KISSMIRROR_E2E_REQUIRE=1` | the 17 `tier: quick` rows; images through §3.4 |
| `crash` | `make crash` | no network, no Docker |
| `release-dry-run` | `goreleaser release --snapshot`, then the package tests (§5.4) | on pull requests that touch the release files, and on every push to `main` |
| `dco` | every commit of the pull request carries `Signed-off-by` | pull requests only; the history before launch is exempt |
| `edge` | §4.5 | push to `main` only, after every required job passed |

Workflow permissions default to `contents: read`; a job asks for more only where §4 says so.

**Every fuzz target runs.** The repository has 36 `Fuzz` functions and the Makefile's `FUZZ_TARGETS` listed 33. The list is now derived from the source (`make fuzz-list`), so a new `Fuzz` function runs without editing the Makefile, and a test in `test/repo` checks the derivation against `go/parser` (§12). The three missing targets run.

### 3.2 `nightly.yml` — 03:00 UTC, and on demand

| Job | Blocks a release | On failure |
|---|---|---|
| `make e2e` (the full matrix, 182 rows) | yes (§4.1 runs it again) | issue |
| `make e2e-upgrade` | yes | issue |
| `make e2e-edge` | no | issue |
| `make e2e-live` | no | issue |
| `make e2e-demo` | no | issue |
| fuzz, 2 minutes per target | no | issue |

A failed job opens an issue labelled `nightly`, or comments on the open one for the same job; a green run closes it. While the repository is private, the schedule is off and the workflow runs only when started by hand (§7.1).

### 3.3 Dependency updates

Renovate, not Dependabot, because it can keep `test/e2e/matrix.yaml` current through a regex manager (a row's `tag` and `digest` together, as §13.1 of the step-1 spec asks). It also updates Go modules and the GitHub Actions, which are pinned by commit SHA. Matrix digest bumps are grouped weekly; Go module and action updates are grouped by kind.

### 3.4 Where the matrix's images come from

155 of the 182 rows run a Docker Hub image, and anonymous pulls from shared runner addresses hit Docker Hub's rate limit. The rows pull through the public demo instance instead (§8), in this order:

1. **The demo instance**, when the repository variable `KISSMIRROR_CI_MIRROR` (its host) and the secret `KISSMIRROR_CI_TOKEN` (the `github-ci` service account's read-only token) are set and `docker login` against it succeeds.
2. **Docker Hub with a read-only token** (`DOCKERHUB_USERNAME`, `DOCKERHUB_TOKEN`), when the mirror is not configured or its login fails.
3. **Direct, anonymous** pulls, for pull requests from forks, which receive no secrets, and whenever neither login succeeds; a warning says why. Their 17 quick rows fit inside the anonymous limit.

The harness gains `KISSMIRROR_E2E_IMAGE_MIRROR=<host>`. When set, it pulls each row's `image@digest` as `<host>/<repo>/<path>@<digest>` and runs it under that name, since a digest reference cannot be tagged under another; a row's image by tag, and each base image a snippet names (a Dockerfile's `FROM`), are tagged locally under their original reference. A base image is pulled by the digest the matrix records. The registry-to-repo map is built in: Docker Hub takes the bare form (`<host>/library/python`), `ghcr.io` → `ghcr`, `quay.io` → `quay`, `registry.access.redhat.com` → `redhat`, `cgr.dev` → `cgr`; a registry outside the map is pulled directly, and so is an image the mirror does not serve: the mirror being down or lacking a repo never fails a pull request. The digest pin makes the mirror unable to substitute an image: a different manifest fails the pull.

Only the rows' own images come through the demo. What a row pulls *during* its test goes to the KissMirror under test and its fixtures, as today.

## 4. Releases

### 4.1 `release.yml` — on a pushed tag `v*`

Five jobs, in order; each failure stops the release.

1. **Gate.** The tag is `vX.Y.Z` or `vX.Y.Z-rc.N`. The tagged commit is on `main`, or on a `release/X.Y` branch for an LTS patch. `ci.yml` concluded `success` on that commit. `CHANGELOG.md` has a `## [X.Y.Z]` section, or, for an `-rc`, a non-empty `## [Unreleased]`.
2. **Full matrix.** `make e2e` and `make e2e-upgrade` on the tagged commit, images through §3.4. This is §13.1's "the full offline matrix blocks a release", enforced by the release itself rather than by trusting the last nightly run.
3. **Build and publish** (environment `release`, which requires the maintainer's approval). GoReleaser builds §4.2, §4.3 and §5, and creates the GitHub release with the changelog section as its notes; an `-rc` tag makes a prerelease, with `## [Unreleased]` as its notes.
4. **Sign and attest** (§6), as steps of the publish job.
5. **Verify what was published** as a user would: pull the image by tag and run the commands of `SECURITY.md` "Verifying a release" against it and against the archives; `kissmirror version` from the image and from both archives prints the tag; the package tests of §5.4 run against the published `.deb` and `.rpm`. A failure opens an issue that marks the release broken.

Only jobs 3 and 4 hold write permissions: `contents: write`, `packages: write`, `id-token: write`, `attestations: write`.

### 4.2 Binaries and archives

- `CGO_ENABLED=0`, `-trimpath`, `-ldflags "-s -w -X github.com/zone33hq/kissmirror/internal/buildinfo.Version=<version>"`, file modification times set to the commit time. With the same Go version, anyone rebuilds the same bytes.
- `kissmirror_X.Y.Z_linux_amd64.tar.gz` and `_arm64.tar.gz`, each holding the binary, `LICENSE`, `NOTICE`, `README.md`, `CHANGELOG.md` and `kissmirror.service`.
- `checksums.txt` (SHA-256) over every archive, package and SBOM.
- One SPDX JSON SBOM per archive and per package, from syft.

### 4.3 The image

- Built from `contrib/docker/Dockerfile.release`, which copies the binary GoReleaser built for that platform. It keeps what `contrib/docker/Dockerfile` does for a good reason: `scratch`, the CA certificates, `/data` created and owned by 65532 before `VOLUME`, `USER 65532:65532`, the same entrypoint. `contrib/docker/Dockerfile` stays for building from source.
- Labels: `org.opencontainers.image.source`, `.version`, `.revision`, `.licenses=Apache-2.0`, `.title`, `.description`.
- One image per platform, joined in one multi-arch index.
- Tags on a stable release: `X.Y.Z`, `X.Y`, `X`, and `latest` only when the version is the highest released so far, so a patch to an LTS branch moves neither `latest` nor a newer major's tags. An `-rc` gets only `X.Y.Z-rc.N`.

### 4.4 Versions and the changelog

- The first release is `v0.1.0`. Before 1.0, a minor release may break what §13.3 of the step-1 spec protects; the changelog's "Upgrade notes" say how.
- `CHANGELOG.md` follows the Keep a Changelog layout: `## [Unreleased]`, then one section per version with Added, Changed, Fixed, Security and Upgrade notes. Entries are written for users, not copied from commit subjects. Whoever finishes a change that users will notice adds its line under Unreleased; an agent finishing a plan does it as part of the plan.
- Cutting a release: rename Unreleased to the version with its date, commit, tag, push the tag, approve the `release` environment. An `-rc` renames nothing: its notes are what Unreleased holds, its version not being final. `RELEASING.md` holds the steps, the `-rc` flow and LTS patches from `release/X.Y` branches.

### 4.5 The edge image

The `edge` job of `ci.yml`, on a push to `main` after every required job passed: `make edge-image`, which builds the binaries with the same GoReleaser configuration (`build --snapshot`) and has `docker buildx` push one multi-arch image from `Dockerfile.release`, as `edge` and `sha-<short sha>`; GoReleaser's snapshot mode never pushes images. The version is `packaging/version.sh`: `git describe --tags` without its `v` (`0.1.0-12-g84a4642`), or `0.0.0-<short sha>` before the first tag, since a package version must start with a digit. Signed and attested like a release (§6), under the `ci.yml` identity. No `sha-*` tag is deleted: deleting a ghcr package version also deletes the untagged per-platform manifests that tagged multi-arch images point to, and a public package's storage is free.

### 4.6 The benchmark

§13.1 of the step-1 spec says `make bench` runs in CI on every release. A GitHub runner's throughput says nothing about the reference node (16 cores, 10 GbE), so the benchmark stays manual: `make bench-cloud` before each minor release, its record committed to `bench/results/`, and the release notes link it. §13.1 is amended accordingly (§10).

## 5. Packages

### 5.1 Contents

Built by nfpm inside GoReleaser, for `amd64`/`arm64` (`x86_64`/`aarch64` in RPM's names). They depend on `passwd` (deb) and `shadow-utils` (rpm), which provide the `groupadd` and `useradd` of the preinstall script.

| Path | What | On upgrade |
|---|---|---|
| `/usr/bin/kissmirror` | the binary | replaced |
| `/usr/lib/systemd/system/kissmirror.service` | the unit | replaced |
| `/etc/kissmirror/kissmirror.yaml` | the output of `kissmirror init`, generated at build time | kept when edited (conffile, `%config(noreplace)`) |
| `/var/lib/kissmirror` | the data directory, created by the unit's `StateDirectory=` | never touched |

### 5.2 One unit file

`contrib/systemd/kissmirror.service` becomes the packaged unit: `ExecStart=/usr/bin/kissmirror serve --config /etc/kissmirror/kissmirror.yaml --data /var/lib/kissmirror` (the unit's sandbox lets the service write that directory only, so the flag pins it whatever `data:` the file says; `cmd/kissmirror`'s contrib test checks this packaged layout), and `Documentation=https://github.com/zone33hq/kissmirror`. A manual install from an archive puts the binary in `/usr/bin` too, so one file serves both.

### 5.3 Scripts

- **Before install**: create the `kissmirror` system user and group, no login shell, home `/var/lib/kissmirror`, when missing.
- **After install**: `systemctl daemon-reload`. The service is not enabled or started: a new network service should start once an administrator has read its configuration. The script prints the two commands that do it.
- **After upgrade**: `systemctl try-restart kissmirror`.
- **Remove**: stop and disable the service.
- **Purge** keeps `/var/lib/kissmirror`, which holds the audit log and the identities, and prints where they are. Deleting them is a deliberate `rm`.

Packages are not GPG-signed while there is no repository of ours: a key would only protect a file downloaded from the same release page as its signed checksums (§6). `dnf install ./file.rpm` does not check local files by default. Packages get signed when our own apt and dnf repositories exist.

### 5.4 Package tests

A script (`packaging/test.sh`), run in `debian:12`, `ubuntu:24.04`, `rockylinux:9` and `amazonlinux:2023`, by `release-dry-run` against snapshot packages and by the release's verify job against the published ones:

1. Install the package.
2. The user and group exist; files have the expected owners and modes.
3. `kissmirror version`; `kissmirror config check /etc/kissmirror/kissmirror.yaml`.
4. `systemd-analyze verify` on the unit.
5. Edit the configuration, install the package again as an upgrade, and the edit survives.
6. Remove the package; `/var/lib/kissmirror` is still there.

Starting the service under a real systemd needs a privileged container and is left to the self-hosted runner (§7.3).

## 6. Signing and verification

### 6.1 What is signed

| Artifact | Cosign signature | Provenance (GitHub attestation) | SBOM |
|---|---|---|---|
| The image (the index and each platform, by digest) | `cosign sign --recursive`, keyless | yes, pushed to ghcr beside the image | SPDX, BuildKit's attestation, attached at build |
| `checksums.txt` | `cosign sign-blob`, bundle `checksums.txt.sigstore.json` | — | — |
| Archives and packages | through the signed checksums | yes, each file | SPDX file beside each |

- **Workflow steps**: signing and attestations are explicit steps (`cosign`, `actions/attest-build-provenance`), not GoReleaser's `signs`, which cannot be switched on by the repository's visibility (§7.1).
- **Keyless**: the identity is the workflow — `https://github.com/zone33hq/kissmirror/.github/workflows/release.yml@refs/tags/vX.Y.Z` for releases, `.../ci.yml@refs/heads/main` for edge images — vouched for by GitHub's OIDC issuer and recorded in Sigstore's public transparency log. There is no key to store, leak or rotate.
- **Both kinds**: Kubernetes admission controllers (Kyverno, the Sigstore policy controller) check cosign signatures; `gh attestation verify` is the simplest check for a file.
- **Level**: GitHub-hosted runners with attestations give SLSA Build Level 2. Level 3 needs the build isolated in a reusable workflow; it is not claimed.

### 6.2 The pipeline's own supply chain

- Every third-party action pinned by commit SHA; GoReleaser, syft and cosign at pinned versions.
- The only stored secrets are two read-only pull tokens (the demo's, Docker Hub's); neither can publish. Publishing uses the job's short-lived `GITHUB_TOKEN`.
- A ruleset reserves `v*` tags for administrators; the `release` environment requires the maintainer's approval.

### 6.3 How users verify

`SECURITY.md` gains "Verifying a release" with copy-paste commands:

```sh
ID='^https://github.com/zone33hq/kissmirror/.github/workflows/release.yml@refs/tags/v'
ISSUER=https://token.actions.githubusercontent.com

# the image
cosign verify ghcr.io/zone33hq/kissmirror:0.1.0 \
  --certificate-identity-regexp "$ID" --certificate-oidc-issuer "$ISSUER"
gh attestation verify oci://ghcr.io/zone33hq/kissmirror:0.1.0 --repo zone33hq/kissmirror

# an archive or a package
cosign verify-blob checksums.txt --bundle checksums.txt.sigstore.json \
  --certificate-identity-regexp "$ID" --certificate-oidc-issuer "$ISSUER"
sha256sum --ignore-missing -c checksums.txt
gh attestation verify kissmirror_0.1.0_linux_amd64.tar.gz --repo zone33hq/kissmirror
```

The release's verify job (§4.1, job 5) runs these exact commands, natively on each architecture's runner (amd64 always, arm64 once public, §7.1) rather than under emulation, so the documentation cannot drift from what works. A policy that names the `release.yml` identity accepts no edge image.

## 7. From private to public

### 7.1 While private

| Runs | Off or different |
|---|---|
| `ci.yml`, all jobs but `unit-arm64` | `unit-arm64`: arm64 runners are free for public repositories only |
| the edge image, **unsigned**, as a private ghcr package | signing and attestations: attestations on a private repository need GitHub Enterprise, and cosign would write the repository's name and commit SHAs into Sigstore's public log before launch |
| `release.yml`, testable with an `-rc` tag, unsigned | `nightly.yml` on schedule: the organisation's free minutes; it runs by hand |
| | branch protection and rulesets: not enforced on private repositories of a free organisation |

Workflows read the repository's visibility (`github.event.repository.private`) and turn signing, `unit-arm64` and the schedule on by themselves when it is public; the nightly asks the API instead, since a scheduled run's event carries no repository. The release gate's checkout keeps its token for the gate's own `git fetch` of `main` and `release/*`, and the verify job may read packages, so that an `-rc` tagged while private passes both. The internal deploy pulls the private edge image with a `read:packages` token kept in `KissMirror-infra`.

### 7.2 Launch day, in order

1. While still private, once Plan R has merged: the module becomes `github.com/zone33hq/kissmirror`; every commit's author becomes `Jonathan <jonathan@zone33.fr>`; force-push; CI is green on the rewritten `main`.
2. Make the repository public; make the ghcr package public and link it to the repository.
3. Signing, attestations, `unit-arm64` and the nightly schedule switch on by themselves (§7.1).
4. Settings: branch protection on `main` with the required checks of §3.1; the `v*` tag ruleset; the `release` environment with the maintainer as required reviewer; private vulnerability reporting; the Renovate app. The DCO check is `ci.yml`'s `dco` job; no DCO app.
5. `CHANGELOG.md` gets `## [0.1.0]`; tag `v0.1.0`; approve; watch the verify job.
6. The internal deploy moves to `:0.1`, or stays on `edge` to dogfood.

`RELEASING.md` holds steps 4 to 6 for later releases.

### 7.3 Later: the self-hosted nightly runner

One runner on Scaleway, labelled `nightly`, in a runner group restricted to `nightly.yml` on `main`, so code from a fork's pull request never runs on it. `nightly.yml` moves to it; pull request and release jobs stay on GitHub-hosted runners. It pulls through the demo instance, and it can run the package tests under a real systemd (§5.4). Its machine is described in `KissMirror-infra`.

## 8. The demo instance

One public instance, `demo.<domain>`, is both the showcase and CI's image cache.

| Who | Sees or does |
|---|---|
| Anyone | the dashboard — figures and events per repo — and the guides |
| A token holder | pulls, per the token's grants; `github-ci` reads the image repos |
| A signed-in administrator | the admin UI; sign-in is already limited per address |
| Nobody from outside | the admin listener, which stays loopback-only |

The `anonymous` group holds no grants, so the instance is not an open proxy. Every nightly run shows on the public dashboard as misses, then hits: our own CI, live.

This needs one product change that does not exist yet: today the dashboard shows each caller only the repos they can read, so with `anonymous` closed a visitor gets the sign-in page (auth spec §6). A **public dashboard** setting (`dashboard: public` beside today's `true`/`false`) shows every repo's figures and events and the guides index to anyone, while object listings and pulls keep following read rights — a company that shows it on a screen publishes no package names. It is its own bounded step, before launch, not part of this spec.

The instance itself — its public HTTPS endpoint, the closed `anonymous` group, the `github-ci` service account, `docker` as its default oci repo (so Docker Hub images take the bare form, §3.4), the `redhat` and `cgr` oci repos (candidates for the catalogue too) — is described in `KissMirror-infra`. The domain is not registered yet (on 2026-09-28 neither `kissmirror.io` nor `kissmirror.com` was taken); CI reads the host from `KISSMIRROR_CI_MIRROR`, so nothing here names it.

## 9. What changes in the repository

| Path | Change |
|---|---|
| `.github/workflows/ci.yml`, `nightly.yml`, `release.yml` | new |
| `.goreleaser.yaml` | new |
| `contrib/docker/Dockerfile.release` | new |
| `contrib/systemd/kissmirror.service` | `ExecStart` and `Documentation` (§5.2) |
| `packaging/scripts/` (preinstall, postinstall, preremove, postremove), `packaging/test.sh` | new |
| `Makefile` | `FUZZTIME` and `FUZZ_SHARD` on `fuzz`; `FUZZ_TARGETS` derived from the source (`fuzz-list`); `release-snapshot`, `package-test` and `edge-image` targets |
| a test that the derived list matches the `Fuzz` functions `go/parser` finds | new |
| `test/e2e` harness | `KISSMIRROR_E2E_IMAGE_MIRROR` (§3.4) |
| `renovate.json` | new, with the matrix regex manager |
| `CHANGELOG.md`, `RELEASING.md` | new |
| `SECURITY.md` | "Verifying a release" (§6.3) |

## 10. Amendment to the step-1 spec

§13.1, **Benchmark**: "run in CI on every release" becomes "run by hand on the reference hardware (`make bench-cloud`) before each minor release; the record is committed to `bench/results/` and linked from the release notes" (§4.6).

## 11. Acceptance criteria

1. A pull request gets every required check of §3.1 in under 20 minutes.
2. A pull request that adds a `Fuzz` function runs it in `make fuzz` without listing it.
3. With `KISSMIRROR_CI_MIRROR` and its token set, the quick rows pull no image from Docker Hub directly; without them, the rows pass through the fallbacks of §3.4.
4. A push to `main` with every required check green publishes `edge` and `sha-<short>`; `kissmirror version` in it prints the version of `packaging/version.sh`.
5. A tag on a commit without a green `ci.yml`, or without its changelog section, publishes nothing.
6. A release tag produces both archives, both packages in both formats, `checksums.txt`, the SBOMs and the multi-arch image, under the tags of §4.3; `kissmirror version` prints the tag everywhere.
7. Rebuilding a release's binary from its tag with the same Go version gives the same SHA-256.
8. On the public repository, every command of §6.3 succeeds against the release, and `cosign verify` with the `release.yml` identity fails against an edge image.
9. The package tests of §5.4 pass in the four images, the edited configuration survives the upgrade, and the data directory survives removal.
10. While private, no job writes to Sigstore's log and no job waits on an arm64 runner.

## 12. Amendments (2026-09-30)

The CI and release plan was executed on the `launch` branch and reviewed whole. The sections above are edited in place; this section lists each change and where it comes from. The rulings are the plan's (`2026-09-28-kissmirror-ci-release.md`, "Rulings").

| Section | Was | Now | From, and why |
|---|---|---|---|
| §3.1, §9, §11 item 2 | a test fails when a `Fuzz` function is missing from a hand-kept list | the list is derived from the source (`make fuzz-list`); `test/repo` checks the derivation against `go/parser` | Ruling 1: a new fuzz function runs without editing the Makefile |
| §3.4 | Docker Hub images under `<host>/docker/…`; the mirror is used when configured | Docker Hub images take the bare form (`<host>/library/python`), other registries their repo prefix; a digest runs by its mirror name | Ruling 8: with `docker` the default oci repo, `<host>/docker/…` names Docker Hub's `docker/` namespace (the oci guides' pitfall); a digest reference cannot be tagged under another name |
| §3.4 | base images a snippet names were pulled by tag | pulled through the mirror by the digest the matrix records and tagged under their name; a mirror that does not serve one leaves the pull by tag | final review: only the rows' own images were pinned, so the mirror could substitute a base image |
| §3.4 | a failed `docker login` to the mirror failed the job | it falls through to Docker Hub, then to anonymous pulls, with a warning; an image the mirror does not serve is pulled directly | final review: the mirror down or lacking a repo must never fail a pull request |
| §4.1, §4.4 | the notes are `## [X.Y.Z]` | an `-rc` takes its notes from `## [Unreleased]` | Ruling 5: an `-rc`'s version is not final |
| §4.5 | the same GoReleaser configuration in snapshot mode publishes the edge image | `make edge-image`: GoReleaser `build --snapshot`, then `docker buildx` pushes one multi-arch image from `Dockerfile.release` | Ruling 2: GoReleaser's snapshot mode never pushes images |
| §4.5 | a scheduled step keeps the 30 newest `sha-*` tags | no cleanup | Ruling 3: deleting ghcr versions also deletes the untagged per-platform manifests that tagged multi-arch images point to; public ghcr storage is free |
| §4.5, §11 item 4 | the version is `git describe --tags` (`v…`) | `packaging/version.sh`: `git describe --tags` without its `v`, or `0.0.0-<short sha>` before the first tag | Ruling 11: a package version must start with a digit |
| §5.1 | the packages' dependencies unstated | `passwd` (deb), `shadow-utils` (rpm) | Ruling 7: they provide the preinstall script's `groupadd` and `useradd` |
| §5.2 | `ExecStart=… serve --config /etc/kissmirror/kissmirror.yaml` | also `--data /var/lib/kissmirror`; the contrib test checks the packaged layout | Ruling 12: the unit's sandbox lets the service write that directory only, so the flag pins it whatever `data:` the file says |
| §4.1, §6.1 | signing through GoReleaser; the image SBOM an attestation | signing and attestations are workflow steps; the image SBOM is BuildKit's attestation; the edge image is signed recursively, as a release is | Ruling 4: GoReleaser's `signs` cannot be switched on by the repository's visibility; final review: the edge signature covered the index only |
| §6.3 | verification's platform unstated | natively on each architecture's runner, amd64 always, arm64 once public | Ruling 9: each architecture is checked as its users run it, not under emulation |
| §7.1 | visibility read from the event | the nightly asks the API; the gate's checkout keeps its token for its `git fetch` of `main` and `release/*`; verify may read packages | Ruling 10: a scheduled run's event carries no repository; Task 7 review: an `-rc` tagged while private failed both |
| §7.2 item 4 | the Renovate and DCO apps | the Renovate app; the DCO check is the `dco` job alone | Ruling 6: one check, which the repository keeps |
| §8 | the demo instance's oci repos | `docker` as its default oci repo | Ruling 8, as §3.4 |
