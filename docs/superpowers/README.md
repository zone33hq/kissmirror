# How KissMirror is built

I'm an ex-CTO. I designed the architecture, set the constraints and decided
every trade-off in this repository. The Go code itself was written by AI
agents: Claude, driven through Claude Code with the
[superpowers](https://github.com/obra/superpowers) skills. I act as architect
and technical program manager; the agents act as the developers.

This directory is the record of that work.

- **`specs/`** — one design per step, written with the AI, argued over and
  approved by me before any code. Their amendment sections record what
  changed once the code met reality.
- **`plans/`** — the implementation plans. Since the second one, a plan's
  code is written and tested first in a scratch copy of the repository,
  reviewed whole by a stronger model, fixed, then checked task by task on a
  clean checkout (each task's tests fail before its code and pass after)
  before it is assembled into the plan. Agents then execute it, and every
  task is reviewed by another agent before it lands. The rulings in the plans
  are my decisions, including the ones where I overruled the agents.

The plans are a historical log: the code in them is the code as it was that
day, not documentation of today's code. Read `internal/` for that.

What keeps it honest is the testing, not the authorship: about 87,000 lines of
tests; a client matrix of 182 rows that runs real pip, uv, poetry, npm, pnpm,
yarn, bun, docker, podman, buildx, kaniko, apt, dnf, apk, Maven, Gradle and
sbt against the mirror; crash tests that `kill -9` the server in the middle of
a fill; and fuzz targets on the parsers of every format.

The bugs are mine. I approved every spec and merged every change. If you find
one, the fix usually starts with the spec that missed the case, and a failing
test.
