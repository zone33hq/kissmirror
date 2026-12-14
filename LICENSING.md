# Licensing

KissMirror is **Apache-2.0**. The full text is in [`LICENSE`](./LICENSE),
and [`NOTICE`](./NOTICE) names the copyright holder, Zone33 Technologies
SASU.

One licence, one repository, one binary, everything in it. There is no
open-core split and no paid edition holding features back.

One exception, in the other direction: `internal/xz` is a patched copy of
[xi2/xz](https://github.com/xi2/xz), an xz decoder that its authors placed
in the public domain, and it keeps that status
([`internal/xz/README.md`](./internal/xz/README.md) says why it is copied
and what changed). Test fixtures under `testdata/` directories include data
captured from public sources, such as repository metadata of Linux
distributions and the manifests of the OCI conformance suite; tests read
them, and the binary does not contain them. Release archives and packages
carry `THIRD_PARTY_LICENSES`, the licences of Go and of every module built
into the binary.

## What that means for you

Run it, read it, modify it, embed it, ship it, host it — for anything,
including commercially, at no cost. Keep the licence and the notice with what
you redistribute, and say what you changed. That is the whole obligation.

Every feature is here: every format, the admin UI, authentication and the
audit log, and whatever comes next. The binary carries no licence key, makes
no licence check and never phones home.

## How this is paid for

Nothing for sale is a feature. Zone33 Technologies sells three things, all
around the same build:

- **Support.** A person and a deadline: a response-time SLA, a named contact,
  help with upgrades, sizing and security questionnaires.
- **Assurance.** Long-term-support releases with backported security fixes,
  a hardening guide and the compliance paperwork a regulated buyer's auditor
  asks for. Every release here is already signed and ships an SBOM.
- **Hosting.** Someone else runs it, keeps it upgraded and picks up the phone.

If you would rather run it yourself, run it — that path is not a trial.

## The promise

- The Apache-2.0 edition is complete and stays complete. Nothing that ships
  here moves behind a paid tier later.
- If the licence ever changes, the new one is approved by the
  [Open Source Initiative](https://opensource.org/licenses). What was
  released under Apache-2.0 stays Apache-2.0 regardless: that is how the
  licence works, and nobody can take it back.

This page is where the deal is written down.

## Contributing

Contributions are made under the Apache License 2.0, the licence of the
repository, and certified with the
[Developer Certificate of Origin](https://developercertificate.org/) — one
`-s` on your commit. In plain words:

- You keep your copyright.
- Your contribution is licensed to everyone under Apache-2.0, patent grant
  included (section 5 of the licence).
- Like the rest of the code, it can be used commercially by anyone, Zone33
  Technologies included.

There is no contributor licence agreement, no form and no bot. See
[`CONTRIBUTING.md`](./CONTRIBUTING.md).

The name is a separate matter from the code: see
[`TRADEMARK.md`](./TRADEMARK.md).
