# Notes for coding agents

KissMirror is a pull-through cache and artifact repository for raw, PyPI, npm,
OCI, apt, RPM, apk, Maven and, experimental, the Hugging Face Hub: one static
Go binary, one data directory, one YAML file. Humans: [CONTRIBUTING.md](./CONTRIBUTING.md) is the full version.

## Before you write code

- Read the spec for the area under `docs/superpowers/specs/`. Its numbered
  sections (`§`) are what code comments and commit messages cite.
- The implementation plans are archived on the `archive/plans` branch
  (https://github.com/zone33hq/kissmirror/tree/archive/plans/docs/superpowers/plans).
  Do not read them as documentation: the code in a plan is the code as it
  was the day it was written. `internal/` is the truth.
- A change of behaviour a spec describes is a spec change first. Say so
  instead of coding around it.

## Constraints

- Go 1.26, standard library first. No new dependency without an issue that
  argues for it. `CGO_ENABLED=0` must keep building: SQLite is modernc's, pure
  Go.
- No telemetry, no outbound connection except to configured upstreams and
  the hosts of tunnel repos (tunnel spec §11).
- Configuration is YAML kept in git; the UI does not configure repositories.
- The admin listener stays loopback-only and unauthenticated.

## How a change is made

- A failing test first, then the code.
- A change to a format's behaviour gets a row in `test/e2e/matrix.yaml` that
  runs the real client. A guide snippet (`internal/format/<format>/guides/*.tmpl`)
  is only correct once a matrix row runs it verbatim.
- A change users will notice adds its line under `## [Unreleased]` in
  `CHANGELOG.md`, written for users (CI spec §4.4); a plan does it as it ends.
- Comments say why, and cite the spec section when there is one. Match the
  surrounding code's density and naming.
- Before handing back: `make vet` and `make test`; `make e2e-quick` when a
  format or a guide changed (needs Docker); `make crash` when the store, the
  index or a fill path changed.

## Commits

- `type(scope): why`, e.g. `fix(npm): ...`, `test(e2e): ...`,
  `docs(spec): ...` — the subject says why, the diff says what.
- Commit with `-s`, under the identity of the human who submits the change:
  the sign-off certifies the DCO for them.
