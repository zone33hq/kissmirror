# Security policy

## Reporting a vulnerability

Email **security@zone33.fr**. Do not open a public issue.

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
