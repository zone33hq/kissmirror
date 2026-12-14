# KissMirror as a container (spec §11.6): a static binary on `scratch`, with
# the CA certificates it needs to reach an HTTPS upstream and nothing else.
#
#   docker build -f contrib/docker/Dockerfile -t kissmirror:dev .
#   docker run --rm -p 127.0.0.1:8080:8080 -v kissmirror-data:/data \
#     --stop-timeout 50 kissmirror:dev
#
# --stop-timeout 50: on SIGTERM the health check fails for shutdown_drain (10 s),
# then downloads in flight get 30 s; Docker's default 10 s would kill it first.
#
# The admin listener has no authentication (spec §11.1) and stays on the
# container's loopback: reach it with `docker exec <container> /kissmirror ...`.

FROM golang:1.26 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .

# What `kissmirror version` and the dashboard report.
ARG VERSION=dev
ENV CGO_ENABLED=0
RUN go build -trimpath \
      -ldflags "-s -w -X github.com/zone33hq/kissmirror/internal/buildinfo.Version=${VERSION}" \
      -o /kissmirror ./cmd/kissmirror

# A fresh named volume copies the ownership of the image's /data, so the
# directory exists in the image, owned by the runtime user.
RUN mkdir -p /data && chown 65532:65532 /data

FROM scratch
COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY --from=build /kissmirror /kissmirror

# The cache, plus /data/auth and /data/audit, which cannot be fetched again:
# back those two up (`kissmirror auth export` writes the identities as one
# document). A bind mount needs `chown 65532 <dir>` on the host.
COPY --from=build --chown=65532:65532 /data /data
VOLUME ["/data"]
EXPOSE 8080
# Run the offline commands (index rebuild, audit verify, auth check) as this
# user, as `docker exec` does unless given `-u root`: run as root, they leave
# root-owned files in /data that serve cannot write.
USER 65532:65532

# Without a configuration file the built-in defaults serve /pypi/ from pypi.org
# and /v2/ from Docker Hub; `kissmirror init` prints a starter to mount.
ENTRYPOINT ["/kissmirror"]
CMD ["serve", "--data", "/data"]
