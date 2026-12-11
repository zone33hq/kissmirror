# Contributing to KissMirror

## The short version

```
git commit -s -m "your change"
```

The `-s` matters. Everything else is ordinary.

Everyone taking part, in issues, pull requests and anywhere else the project
meets people, follows the [Code of Conduct](./CODE_OF_CONDUCT.md).

## Sign your commits off (DCO)

KissMirror is licensed under the [Apache License 2.0](./LICENSE), and so is
every contribution to it. `git commit -s` appends:

```
Signed-off-by: Your Name <you@example.com>
```

By adding it you certify the Developer Certificate of Origin 1.1, reproduced
in full below. For this repository, the licence "indicated in the file" in the
DCO's wording is the Apache License 2.0 in [`LICENSE`](./LICENSE). You keep
your copyright. There is no contributor licence agreement, no form and no bot
— see [LICENSING.md](./LICENSING.md#contributing).

## What makes a change easy to accept

- **A failing test first**, where one is possible. It is the difference between
  "this looks right" and "this was broken and now is not".
- **Say why in the commit message, not what.** The diff already says what.
- **Match the surrounding code.** Standard library first, server-rendered
  HTML, no JavaScript build step, one static binary. A pull request that adds
  a framework or a dependency is a discussion, not a patch.
- **Smaller is faster.** One reviewable change beats five bundled ones.
- **Say what users will notice.** A change they will see adds a line under
  `## [Unreleased]` in `CHANGELOG.md`, written for them: the release is refused
  without its section.

## Build and test

Go 1.26, nothing else for the unit tests.

- `make build` produces `bin/kissmirror`.
- `make test` runs the whole unit suite with the race detector.
- `make vet` runs `go vet` on every build tag and checks `gofmt`.
- `make lint` runs golangci-lint, at the version CI pins, on every build tag.
- `make fuzz` runs each fuzz target for 20 seconds.
- `make e2e-quick` runs the subset of the client matrix every pull request
  runs: real clients (pip, npm, docker, apt, …) in containers, against local
  fixtures, no network. `make e2e` runs every row. Both need Docker.
- `make crash` kills the server with `kill -9` during fills and deletes its
  index, and checks what comes back.
- `make help` lists these targets.

A change to a format's handler should come with a row in the end-to-end suite
(`test/e2e/`) that runs the real client.

## AI-assisted contributions

Welcome. This project is itself built with AI agents (see
[docs/superpowers/](./docs/superpowers/README.md)), so the question is never
whether you used one, only whether the change is good.

- **You are the author.** Your `Signed-off-by` certifies the DCO for
  everything in the change, whoever or whatever typed it. You answer review
  questions yourself, and you can explain every line.
- **Watch what the model copies.** An agent can reproduce code from elsewhere
  verbatim. Do not submit anything you would not have the right to submit by
  hand; if a block looks lifted, rewrite it or drop it.
- **Tests are the bar, as for everyone.** A failing test first. A change to a
  format comes with a row in `test/e2e/` that runs the real client. "The agent
  says it works" is not a test result.
- **Keep it small.** One reviewable change per pull request. A pile of agent
  output — a sweeping refactor, a batch of style fixes, a generated test suite
  nobody read — will be closed, however correct it is.
- **Say so in the pull request.** One line, e.g. "written with Claude Code,
  reviewed and tested by me". It is not a penalty; it tells the reviewer where
  to look harder. `Co-Authored-By` trailers are fine.
- **Design first for anything big.** Open an issue, or propose a spec under
  `docs/superpowers/specs/` the way this project's own steps are made, before
  the code.
- **Verify before you report.** AI-found bugs and vulnerabilities are welcome
  once you have reproduced them. An unreproduced scanner or model finding is
  noise; see [SECURITY.md](./SECURITY.md).

[`AGENTS.md`](./AGENTS.md) holds the conventions in the form agents read.

## Things that will be turned down

Not because they are bad, but because this project has a thesis:

- Built-in vulnerability scanning. Scanners plug in from the outside; the
  mirror enforces their verdicts.
- Configuration through the UI. Repositories, rules and policy live in the
  YAML file, kept in git; the UI is for looking and for a few actions.
- Per-user tuning of the built-in repositories. They ship tested; you enable
  them, disable them, or override an upstream.
- A new external service in the default path: no database server, no queue,
  no daemon beside the binary.
- A new format without real demand behind it. Open an issue with the use case
  first.

If you think one of these is wrong, open an issue and argue it. Those are good
issues.

## Reporting bugs

A bug report needs no paperwork and is frequently worth more than a patch.
Include what you did, what happened, what you expected, the client and its
version, and `kissmirror version`. If it is a security issue, do not open a
public issue — see [SECURITY.md](./SECURITY.md).

---

## Developer Certificate of Origin 1.1

```
Developer Certificate of Origin
Version 1.1

Copyright (C) 2004, 2006 The Linux Foundation and its contributors.

Everyone is permitted to copy and distribute verbatim copies of this
license document, but changing it is not allowed.


Developer's Certificate of Origin 1.1

By making a contribution to this project, I certify that:

(a) The contribution was created in whole or in part by me and I
    have the right to submit it under the open source license
    indicated in the file; or

(b) The contribution is based upon previous work that, to the best
    of my knowledge, is covered under an appropriate open source
    license and I have the right under that license to submit that
    work with modifications, whether created in whole or in part
    by me, under the same open source license (unless I am
    permitted to submit under a different license), as indicated
    in the file; or

(c) The contribution was provided directly to me by some other
    person who certified (a), (b) or (c) and I have not modified
    it.

(d) I understand and agree that this project and the contribution
    are public and that a record of the contribution (including all
    personal information I submit with it, including my sign-off) is
    maintained indefinitely and may be redistributed consistent with
    this project or the open source license(s) involved.
```
