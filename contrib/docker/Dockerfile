# KissMirror as a container (spec §11.6): a static binary on `scratch`, with
# the CA certificates it needs to reach an HTTPS upstream and nothing else.
#
# Build from the repository root:
#   docker build -f contrib/docker/Dockerfile -t kissmirror:dev .
#   docker run --rm -p 8080:8080 -v kissmirror-data:/data kissmirror:dev
#
# The admin listener stays inside the container on purpose: it has no
# authentication (spec §11.1), so it is reached with `docker exec` or by
# publishing it to loopback alone (-p 127.0.0.1:8081:8081).

FROM golang:1.26 AS build
WORKDIR /src

# The module files first, so that a change to the source does not re-download
# the dependencies.
COPY go.mod go.sum ./
RUN go mod download

COPY . .

# VERSION is what `kissmirror version`, the dashboard and
# kissmirror_build_info report. The Makefile passes the same value:
#   docker build --build-arg VERSION=$(git describe --tags --always) ...
ARG VERSION=dev
# CGO off makes the binary static, which is what `scratch` requires; the
# SQLite driver is modernc's, pure Go, so nothing is lost.
ENV CGO_ENABLED=0
RUN go build -trimpath \
      -ldflags "-s -w -X github.com/jonhicks/kissmirror/internal/buildinfo.Version=${VERSION}" \
      -o /kissmirror ./cmd/kissmirror

# The mount point, owned by the runtime user. Docker seeds a fresh named volume
# from what the image holds at that path, ownership included; a VOLUME over a
# path the image does not hold is created root-owned, and the container then
# cannot write its own store. So the directory is made here and copied below.
RUN mkdir -p /data && chown 65532:65532 /data

FROM scratch

# Upstreams are HTTPS: without these the first fetch fails to verify.
COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY --from=build /kissmirror /kissmirror

# The store, the sidecars and the index live here; it is a volume so that a
# new image does not throw the cache away. The COPY must come before VOLUME:
# that is what a new volume is seeded from.
COPY --from=build --chown=65532:65532 /data /data
VOLUME ["/data"]
EXPOSE 8080

# A non-root numeric user: `scratch` has no /etc/passwd, so the id is written
# out. A named volume inherits /data's ownership from the image (above), so it
# is writable; a bind mount does not, and needs `chown 65532 <dir>` on the host.
#
# On a shared filesystem — a NAS export, a volume the mirror is a minor tenant
# of — set `cleanup.max_size`: without it only the free-space rule applies, and
# a disk that something else filled makes it delete the whole cache to no
# effect (spec §10, rule 3).
USER 65532:65532

# No configuration file: the built-in defaults serve the demo set, /pypi/ from
# pypi.org and /v2/ from Docker Hub. Mount one over /etc/kissmirror.yaml and
# add --config to override (`kissmirror init` prints a starter).
ENTRYPOINT ["/kissmirror"]
CMD ["serve", "--data", "/data"]
