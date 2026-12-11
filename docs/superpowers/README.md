# How KissMirror is built

I'm an ex-CTO. I designed the architecture, set the constraints and decided
every trade-off in this repository. The Go code itself was written by AI
agents: Claude, driven through Claude Code with the
[superpowers](https://github.com/obra/superpowers) skills. I act as architect
and technical program manager; the agents act as the developers.

— Jonathan Hicks

This directory is the record of that work.

- **`specs/`** — one design per step, written with the AI, argued over and
  approved by me before any code. Their amendment sections record what
  changed once the code met reality.
- **The implementation plans** are kept on the `archive/plans` branch, in
  [`docs/superpowers/plans/`](https://github.com/zone33hq/kissmirror/tree/archive/plans/docs/superpowers/plans),
  out of `main` because of their size. Since the second one, a plan's code
  is written and tested first in a scratch copy of the repository, reviewed
  whole by a stronger model, fixed, then checked task by task on a clean
  checkout (each task's tests fail before its code and pass after) before it
  is assembled into the plan. Agents then execute it, and every task is
  reviewed by another agent before it lands. The rulings in the plans are my
  decisions, including the ones where I overruled the agents. Specs and
  commit messages name them by letter ("Plan V").

The plans are a historical log: the code in them is the code as it was that
day, not documentation of today's code. Read `internal/` for that.

What keeps it honest is the testing, not the authorship: more than 100,000
lines of tests; a client matrix of more than 200 rows (`test/e2e/matrix.yaml`)
that runs real pip, uv, poetry, npm, pnpm, yarn, bun, docker, podman, buildx,
kaniko, apt, dnf, apk, Maven, Gradle, sbt and the Hugging Face clients
against the mirror; crash tests that `kill -9` the server in the middle of a
fill; and fuzz targets on the parsers of every format.

The bugs are mine. I approved every spec and merged every change. If you find
one, the fix usually starts with the spec that missed the case, and a failing
test.

## Which spec a comment means

Code comments, tests and commit messages cite specs by a short name and a
section, as in `hosted spec §9.2`. A bare `spec §N` (or `§N`) means the spec
named nearest to it, in the same comment or in the package's doc comment;
where none is named, as in `internal/store`, `internal/cache`,
`internal/index` and `internal/server`, it is the step-1 core spec.

| Name in the code | File under `specs/` | Built |
|---|---|---|
| step-1 spec, core spec, pypi spec | `2026-09-18-kissmirror-core-raw-pypi-design.md` | yes |
| OCI spec, step-2 spec | `2026-09-24-kissmirror-oci-design.md` | yes |
| admin UI spec, step-3 spec | `2026-09-25-kissmirror-admin-ui-design.md` | yes |
| auth spec | `2026-09-25-kissmirror-auth-design.md` | yes, MCP included |
| npm spec | `2026-09-25-kissmirror-npm-design.md` | yes |
| apt spec | `2026-09-25-kissmirror-apt-design.md` | yes |
| apk spec | `2026-09-25-kissmirror-apk-design.md` | yes |
| rpm spec | `2026-09-26-kissmirror-rpm-design.md` | yes |
| maven spec | `2026-09-26-kissmirror-maven-design.md` | yes |
| hosted spec | `2026-09-26-kissmirror-hosted-design.md` | yes |
| defaults spec, first-run spec | `2026-09-25-kissmirror-defaults-first-run-design.md` | yes |
| AI spec | `2026-09-28-kissmirror-ai-design.md` | yes (Hugging Face, experimental) |
| CI spec | `2026-09-28-kissmirror-ci-release-design.md` | yes |
| tunnel spec | `2026-12-07-kissmirror-tunnel-design.md` | yes |
| public dashboard spec, dashboard spec | `2026-12-09-kissmirror-public-dashboard-design.md` | yes |
| demo spec | `2026-09-25-kissmirror-demo-design.md` | yes |
| bench OCI spec | `2026-09-25-kissmirror-bench-oci-design.md` | yes |
| bench packages spec, packages spec | `2026-09-25-kissmirror-bench-packages-design.md` | yes |
| firewall spec | `2026-09-25-kissmirror-firewall-design.md` | no |
| S3 spec | `2026-09-26-kissmirror-s3-store-design.md` | no |
| bundles spec | `2026-09-28-kissmirror-airgap-bundles-design.md` | no |
| HA design | not published: multi-node operation is a design in progress | no |

`HA design §8`, which the benchmark code and records cite, is its reference
node: 16 cores, 64 GiB of RAM, local NVMe and 10 GbE, where cache hits must
saturate the link over plain HTTP from at least 200 concurrent clients.
