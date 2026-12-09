# The raw workload of the demo (demo spec §6): the Go toolchain tarball for
# the build platform, fetched from KissMirror's golang repo (demo/kissmirror.yaml,
# upstream https://dl.google.com/go/), checked against the sha256 go.dev
# publishes, unpacked and run. The quick run does the same: it is one file,
# and a smaller one would prove less about large downloads.

# python:3.13-slim, the base of every workload: its python3 downloads the file
# (the image has no curl), and it is pulled once per act for all three rows.
FROM python:3.13-slim@sha256:8d9d0b8bcf6506481eae4907c18f5e3e7902e629f5f6d684f9e7c32e85e3ddf0

ARG MIRROR
ARG TARGETARCH
# From https://go.dev/dl/?mode=json on 2026-09-25.
ARG GO_VERSION=1.26.8
ARG GO_SHA256_amd64=d0f743b33e8d8945e6b1f432edd15785c70507121d6e2a723b21285eddf8b57b
ARG GO_SHA256_arm64=211ffced9dcb9633a55eac6364816ec0ddd951389a740e88fa8b3337971bdda0

RUN set -eu; \
    case "$TARGETARCH" in \
      amd64) sum="$GO_SHA256_amd64" ;; \
      arm64) sum="$GO_SHA256_arm64" ;; \
      *) echo "no pinned Go toolchain for $TARGETARCH" >&2; exit 1 ;; \
    esac; \
    file="go${GO_VERSION}.linux-${TARGETARCH}.tar.gz"; \
    python3 -c 'import sys, urllib.request; urllib.request.urlretrieve(sys.argv[1], sys.argv[2])' \
      "$MIRROR/golang/$file" "/tmp/$file"; \
    echo "$sum  /tmp/$file" | sha256sum -c -; \
    tar -C /usr/local -xzf "/tmp/$file"; \
    rm "/tmp/$file"; \
    /usr/local/go/bin/go version
