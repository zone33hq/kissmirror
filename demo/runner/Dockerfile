# The demo's runner (demo spec §5): the Go program of demo/runner, the docker
# CLI it drives the stack with through the mounted socket, and buildctl, its
# client of buildkitd. demo/compose.yaml builds it from the repository root:
#   docker build -f demo/runner/Dockerfile .
#
# Every image is pinned by manifest-list digest (tags as of 2026-09-25 in the
# comments), so that the demo a person runs is the demo that was tested.

# golang:1.26.8-alpine
FROM golang:1.26.8-alpine@sha256:8ac98ca534ac3f51e1f420a1dd2c15e74c75cfa0f23f3ad27eb5d7236c349a0c AS build
WORKDIR /src
# The runner is a package of the main module and imports go.yaml.in/yaml/v3 from
# it, so the module files come first (their download is cached apart from a
# change to the source), then the runner's source alone.
COPY go.mod go.sum ./
RUN go mod download
COPY demo/runner ./demo/runner
ENV CGO_ENABLED=0
RUN go build -trimpath -ldflags "-s -w" -o /demo-runner ./demo/runner

# moby/buildkit:v0.33.0 — the same digest as the buildkit service of
# demo/compose.yaml: a buildctl of another version would work, but one version
# is one less thing to wonder about when a build fails.
FROM moby/buildkit:v0.33.0@sha256:6c2fa84a6b61ccd72899dde4239f8d5717f05f9a8ca6f3cad185fb1a95a94de3 AS buildkit

# docker:29.8.1-cli — the official CLI image, which is Alpine with a shell: the
# base of the runner, rather than one more image to copy the CLI out of.
FROM docker:29.8.1-cli@sha256:018edbc908e08fcc9dbf029c812c34251e9b4719e6f71ca0e5eae2a987d014ca
COPY --from=buildkit /usr/bin/buildctl /usr/local/bin/buildctl
COPY --from=build /demo-runner /usr/local/bin/demo-runner
# Root, because the Docker socket is root's; the files it writes into demo/out
# are in directories run.sh created as the person running it (main.go,
# prepareOut).
ENTRYPOINT ["/usr/local/bin/demo-runner"]
