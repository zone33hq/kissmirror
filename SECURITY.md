# Security policy

## Reporting a vulnerability

Email **security@zone33.fr**, or use GitHub's private vulnerability
reporting: **Report a vulnerability** on the
[Security tab](https://github.com/zone33hq/kissmirror/security) of the
repository. Do not open a public issue.

Include what you found, how to reproduce it, and what an attacker gets. A rough
report sent early beats a polished one sent late.

You will get a human reply within 72 hours. If you do not, assume the mail went
astray and chase it — silence is a failure on our side, not a decision.

## What to expect

- **72 hours** — acknowledgement from a person.
- **7 days** — an assessment: whether it is a vulnerability, how severe, and a
  rough fix timeline.
- **90 days** — a fix released, or an explanation of why it is taking longer.
  You are free to disclose publicly after that, whatever state we are in.

There is no bug bounty. This is a small project and pretending otherwise would
waste your time.

## Scope

In scope: this repository — the server, the CLI, the admin UI, the container
image and the files under `contrib/`. A mirror sits between your builds and
the internet, so these matter most:

- Serving content that does not match what the upstream published, or that a
  verification step should have refused.
- Reading or writing a repository, or managing identities, without the right
  to.
- Reaching a host the configuration does not allow.

Out of scope, though still worth telling us about:

- A malicious package that the upstream itself serves, correctly signed and
  checksummed. The mirror serves what the upstream publishes; blocking known
  bad packages is the firewall's job, not the verifier's.
- Reports from automated scanners with no demonstrated impact.

## Verifying a release

Every release is signed without a stored key: the signature's identity is the
release workflow of this repository, vouched for by GitHub, and recorded in
Sigstore's public transparency log. Provenance attestations say which workflow
run built each file. With [cosign](https://docs.sigstore.dev/cosign/) and the
[GitHub CLI](https://cli.github.com/):

```sh
ID='^https://github.com/zone33hq/kissmirror/.github/workflows/release.yml@refs/tags/v'
ISSUER=https://token.actions.githubusercontent.com

# the image
cosign verify ghcr.io/zone33hq/kissmirror:0.1.0 \
  --certificate-identity-regexp "$ID" --certificate-oidc-issuer "$ISSUER"
gh attestation verify oci://ghcr.io/zone33hq/kissmirror:0.1.0 --repo zone33hq/kissmirror

# an archive or a package, next to checksums.txt and checksums.txt.sigstore.json
cosign verify-blob checksums.txt --bundle checksums.txt.sigstore.json \
  --certificate-identity-regexp "$ID" --certificate-oidc-issuer "$ISSUER"
sha256sum --ignore-missing -c checksums.txt
gh attestation verify kissmirror_0.1.0_linux_amd64.tar.gz --repo zone33hq/kissmirror
```

The release workflow runs these same commands against every release it
publishes. The `edge` images are signed by the `ci.yml` workflow instead, so a
policy that names `release.yml` accepts releases only. Each image also carries
its SBOM as an attestation, and each archive and package has an SPDX SBOM next
to it on the release page.

## For operators

- **The admin listener has no authentication.** It acts as root over users,
  groups and tokens, so the server refuses to start with an `admin_listen`
  that is not a loopback address. Anything that can reach that address — a
  process on the host, a container sharing the network namespace — is root
  over the identities.
- **Back up `auth/` and `audit/` in the data directory.** The cache can be
  fetched again; the identities and the audit log cannot.
- **Ship the audit log off the machine.** Every audit record is also written
  to the server's log; send that copy to your SIEM, because
  `kissmirror audit verify` cannot see records cut off the end of the files.

KissMirror never phones home. There is no telemetry, no usage reporting and no
licence check: the only outbound connections go to the upstreams of the
repositories you enable.
