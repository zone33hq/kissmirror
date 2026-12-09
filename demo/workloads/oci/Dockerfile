# The oci workload of the demo (demo spec §6). BuildKit pulls every image
# below through KissMirror (demo/buildkitd.toml sends each registry to it);
# the build succeeding is the assertion, and the last RUN fails it if what
# arrived is unusable.
#
# Every reference is pinned by manifest-list digest (tags as of 2026-09-25 in
# the comments), so that the three acts, and two runs a month apart, pull the
# same bytes. No `# syntax=` line: that would pull the Dockerfile frontend
# from Docker Hub on every act, and the built-in frontend is enough.

# Which extras stage the final image starts from: extras-full adds quay.io,
# gcr.io and ECR Public, extras-quick adds nothing. BuildKit builds only the
# stages the final one reaches, so the quick run never contacts the three
# registries it does not need.
ARG EXTRAS=extras-full

# python:3.13-slim — the same base as the pypi and raw workloads (one pull per
# act for the three of them).
FROM python:3.13-slim@sha256:168d3a5d10f2152f8e8d77b6843ac82c22a846cfefeef7afdf9aa630404e82a7 AS hub
# ghcr.io/astral-sh/uv:0.12.19
FROM ghcr.io/astral-sh/uv:0.12.19@sha256:04d046b13e60d6bcec73cbc5e1cad25d680dea90c8573340950a0ac2d1aef424 AS uv
# quay.io/prometheus/busybox:latest
FROM quay.io/prometheus/busybox:latest@sha256:77cb5ce2b059b97b574c6b2e861be24b45b0d50c5787f2ccf5e609dd964ed1dc AS busybox
# gcr.io/go-containerregistry/crane:v0.22.1
FROM gcr.io/go-containerregistry/crane:v0.22.1@sha256:1f968817b95790bed063f71175aa6b8ff879fa17064020415f3e18bb6e6a36e1 AS crane

FROM hub AS extras-full
ARG MIRROR_HOST
ARG TARGETPLATFORM
COPY --from=busybox /bin/busybox /opt/extras/busybox
COPY --from=crane /ko-app/crane /opt/extras/crane
# ECR Public's copy of python:3.13-slim, pulled by a second client, crane.
# It is the same image as the hub stage's, byte for byte (the same index
# digest), which is what makes KissMirror store its layers once
# (kissmirror_blob_dedup_saved_bytes). It cannot be a `FROM public.ecr.aws/…`
# stage: BuildKit fetches a digest once whatever registry names it, so only
# one of the two registries would ever be asked, and nothing would be shared.
# crane is a separate client with its own download, as a second CI job
# pulling the ECR copy would be.
RUN /opt/extras/crane pull --insecure --platform "$TARGETPLATFORM" \
      "$MIRROR_HOST/ecr-public/docker/library/python@sha256:168d3a5d10f2152f8e8d77b6843ac82c22a846cfefeef7afdf9aa630404e82a7" \
      /tmp/ecr-python.tar \
 && ls -l /tmp/ecr-python.tar && rm /tmp/ecr-python.tar

FROM hub AS extras-quick

FROM ${EXTRAS}
COPY --from=uv /uv /usr/local/bin/uv
# Fails the build if an image arrived unusable. The extras only exist in the
# full run, hence the test.
RUN python3 --version && uv --version \
 && if [ -e /opt/extras/busybox ]; then /opt/extras/busybox true && /opt/extras/crane version; fi
