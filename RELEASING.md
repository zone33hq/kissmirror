# Releasing KissMirror

How a version is published. The pipeline is `.github/workflows/release.yml`;
the design is `docs/superpowers/specs/2026-09-28-kissmirror-ci-release-design.md`.

## A release

1. On `main` (or `release/X.Y` for a patch of an older minor, below), the
   changes are under `## [Unreleased]` in `CHANGELOG.md`, written for users.
2. Rename that heading to the version and its date, and open a new empty
   `## [Unreleased]` above it:

   ```markdown
   ## [Unreleased]

   ## [0.2.0] - 2026-10-14
   ```

3. Commit with `-s`, push, and wait for `ci` to pass on that commit.
4. Tag it and push the tag:

   ```sh
   git tag -s v0.2.0 -m v0.2.0   # or -a without a signing key
   git push origin v0.2.0
   ```

5. The `release` workflow's gate checks the tag, the branch, the green `ci`
   run and the changelog section; the full client matrix runs; then the
   `publish` job waits for your approval of the `release` environment.
6. Approve. The `verify` job then checks the published release on amd64, and
   on arm64 once the repository is public, as a user would. If it fails, it opens an issue "release vX.Y.Z is
   broken": do not announce the release; fix, and release the next patch.

A tag refused by the gate publishes nothing. Delete it (`git push origin
:refs/tags/vX.Y.Z`), fix what it said, and tag again.

## A release candidate

Tag `vX.Y.Z-rc.N` on a green commit while the changes are still under
`## [Unreleased]`: that section becomes the notes. An -rc is a GitHub
prerelease and its image gets the `X.Y.Z-rc.N` tag alone; `latest`, `X.Y` and
`X` do not move. The final release is then cut as above. While the repository
is private, a free organisation's environments have no required reviewers, so
`publish` runs without waiting for an approval.

## A patch of an older minor (LTS)

Patches of a minor that is not the newest are made on `release/X.Y`, branched
from its last tag the first time:

```sh
git switch -c release/0.1 v0.1.3
```

Cherry-pick the fixes (`git cherry-pick -x -s`), add their `CHANGELOG.md`
section, push the branch, wait for `ci`, tag `v0.1.4` on it. Its image moves
`0.1.4` and `0.1`; it moves `0` only if no newer 0.x exists, and `latest`
only if it is the highest version released. Add the same changelog section to
`main`'s `CHANGELOG.md` so the history stays in one place.

## Before a minor release

Run the benchmark on the reference hardware (`make bench-cloud`), commit its
record under `bench/results/`, and link it from the release's changelog
section (CI spec §4.6 and §10).
