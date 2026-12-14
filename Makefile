GO ?= go
export CGO_ENABLED = 0
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS = -X github.com/zone33hq/kissmirror/internal/buildinfo.Version=$(VERSION)

.PHONY: build help test vet lint fuzz fuzz-list tidy release-snapshot package-test edge-image scripts-test shellcheck actionlint e2e e2e-quick e2e-edge e2e-upgrade e2e-live demo e2e-demo crash bench loadgen \
	bench-cloud bench-cloud-up bench-cloud-down

build:
	$(GO) build -ldflags "$(LDFLAGS)" -o bin/kissmirror ./cmd/kissmirror

# The common targets; `make` alone builds. The comments above each target
# below say more.
help:
	@echo 'make build             bin/kissmirror (the default)'
	@echo 'make test              the unit suite, with the race detector'
	@echo 'make vet               go vet on every build tag, and gofmt'
	@echo 'make lint              golangci-lint (.golangci.yml) on every build tag'
	@echo 'make fuzz              each fuzz target for FUZZTIME (20s)'
	@echo 'make e2e-quick         the client matrix rows every pull request runs (Docker)'
	@echo 'make e2e               every row of the client matrix (Docker)'
	@echo 'make crash             kill -9 during fills, a deleted index, and what comes back'
	@echo 'make tidy              go mod tidy'
	@echo 'make release-snapshot  a whole release in dist/, published nowhere'
	@echo 'make actionlint        the workflows, at the version CI pins'
	@echo 'make bench             a 30-second local load run (SCENARIO=raw|oci|npm|pypi|apt|tunnel)'

# The race detector needs cgo on Linux; the binary itself never does.
test:
	CGO_ENABLED=1 $(GO) test -race -count=1 ./...

vet:
	$(GO) vet ./...
	$(GO) vet -tags e2e ./test/...
	$(GO) vet -tags live ./test/...
	$(GO) vet -tags crash ./test/...
	$(GO) vet -tags bench ./test/...
	gofmt -l . | tee /dev/stderr | test -z "$$(cat)"

# golangci-lint at the version CI pins, with .golangci.yml: what go vet does
# not check (unchecked errors, staticcheck, dead code), on every build tag.
GOLANGCI_LINT_VERSION = v2.16.0
GOLANGCI_LINT ?= $(GO) run github.com/golangci/golangci-lint/v2/cmd/golangci-lint@$(GOLANGCI_LINT_VERSION)
lint:
	$(GOLANGCI_LINT) run ./...
	$(GOLANGCI_LINT) run --build-tags e2e ./test/...
	$(GOLANGCI_LINT) run --build-tags live ./test/...
	$(GOLANGCI_LINT) run --build-tags crash ./test/...
	$(GOLANGCI_LINT) run --build-tags bench ./test/...

# Every fuzz target under cmd/ and internal/, as ./<package>:<Fuzz function>.
# The list is derived, not kept by hand: a target nobody added to a list never
# ran (CI spec §3.1), and test/repo checks the derivation against go/parser.
FUZZ_TARGETS = $(shell grep -rE --include='*_test.go' '^func Fuzz[A-Za-z0-9_]*' cmd internal \
	| sed -E 's|^(.*)/[^/]*:func (Fuzz[A-Za-z0-9_]*).*|./\1:\2|' | sort -u)
# FUZZTIME is how long each target runs. FUZZ_SHARD=n/m runs the targets whose
# position in the list, counted from 1, is n modulo m: CI splits the run into
# parallel jobs with it. A run that ends on "context deadline exceeded"
# with no failing input written is the fuzzer stopping mid-input on a loaded
# machine, not a finding: it is a warning. A failing input or a hung worker
# still fails.
FUZZTIME ?= 20s
FUZZ_SHARD ?= 1/1

fuzz-list:
	@printf '%s\n' $(FUZZ_TARGETS)

fuzz:
	@n=$(firstword $(subst /, ,$(FUZZ_SHARD))); m=$(lastword $(subst /, ,$(FUZZ_SHARD))); i=0; \
	for t in $(FUZZ_TARGETS); do \
		i=$$((i + 1)); [ $$(( (i - 1) % m + 1 )) -eq $$n ] || continue; \
		pkg=$${t%%:*}; name=$${t##*:}; \
		out=$$(mktemp); \
		if $(GO) test $$pkg -run '^$$' -fuzz "^$$name$$" -fuzztime $(FUZZTIME) >$$out 2>&1; then cat $$out; \
		else \
			cat $$out; \
			if grep -q 'context deadline exceeded' $$out && ! grep -q 'Failing input written' $$out && \
			   ! grep -q 'hung or terminated' $$out; then \
				echo "$${GITHUB_ACTIONS:+::warning::}$$name: the fuzzer stopped at its deadline in the middle of an input; it found nothing"; \
			else rm -f $$out; exit 1; fi; \
		fi; \
		rm -f $$out; \
	done

tidy:
	$(GO) mod tidy

# A whole release built locally and published nowhere (CI spec §4): archives,
# packages, SBOMs and one image per platform, in dist/. The workflows pin the
# same GoReleaser version; syft must be on PATH for the SBOMs.
GORELEASER_VERSION = v2.18.2
GORELEASER ?= $(GO) run github.com/goreleaser/goreleaser/v2@$(GORELEASER_VERSION)
release-snapshot:
	KISSMIRROR_VERSION=$$(packaging/version.sh) $(GORELEASER) release --snapshot --clean

# The package tests (CI spec §5.4): packaging/test.sh in each supported
# distribution's image, against the packages in dist/ for this machine's
# architecture. Run release-snapshot first.
PACKAGE_IMAGES = debian:12 ubuntu:24.04 rockylinux:9 amazonlinux:2023
package-test:
	@arch=$$($(GO) env GOARCH); rpmarch=$$([ $$arch = amd64 ] && echo x86_64 || echo aarch64); \
	for img in $(PACKAGE_IMAGES); do \
		case $$img in \
		debian:* | ubuntu:*) pkg=$$(ls dist/kissmirror_*_$$arch.deb) ;; \
		*) pkg=$$(ls dist/kissmirror-*.$$rpmarch.rpm) ;; \
		esac; \
		echo "== $$img $$pkg"; \
		docker run --rm --platform linux/$$arch -v $(CURDIR)/dist:/dist:ro \
			-v $(CURDIR)/packaging/test.sh:/test.sh:ro $$img sh /test.sh /$$pkg || exit 1; \
	done

# The edge image (CI spec §4.5): this commit's binaries, built by GoReleaser,
# in one multi-arch image tagged edge and sha-<short commit>. EDGE_PUSH=1
# pushes it, with BuildKit's SBOM and provenance; without it the image is only
# built, which checks that it builds. Needs a buildx builder that can build
# both platforms (setup-buildx-action's does).
EDGE_IMAGE ?= ghcr.io/zone33hq/kissmirror
edge-image:
	KISSMIRROR_VERSION=$$(packaging/version.sh) $(GORELEASER) build --snapshot --clean
	rm -rf dist/edge && mkdir -p dist/edge/linux/amd64 dist/edge/linux/arm64
	cp dist/kissmirror_linux_amd64*/kissmirror dist/edge/linux/amd64/
	cp dist/kissmirror_linux_arm64*/kissmirror dist/edge/linux/arm64/
	mkdir -p dist/edge/packaging && cp LICENSE NOTICE dist/edge/ && cp packaging/THIRD_PARTY_LICENSES dist/edge/packaging/
	docker buildx build --platform linux/amd64,linux/arm64 -f contrib/docker/Dockerfile.release \
		--build-arg VERSION=$$(packaging/version.sh) --build-arg REVISION=$$(git rev-parse HEAD) \
		--build-arg CREATED=$$(git show -s --format=%cI HEAD) \
		$(if $(EDGE_PUSH),--push --sbom=true --provenance=mode=max,--output type=cacheonly) \
		--metadata-file dist/edge-metadata.json \
		-t $(EDGE_IMAGE):edge -t $(EDGE_IMAGE):sha-$$(git rev-parse --short HEAD) dist/edge

# The tests of the release workflow's shell functions.
scripts-test:
	sh .github/scripts/release-lib_test.sh
	sh packaging/third-party-licenses_test.sh

# The release and packaging scripts; the runners have shellcheck.
shellcheck:
	shellcheck -x -s sh .github/scripts/*.sh packaging/*.sh packaging/scripts/*.sh

# The workflows, checked by actionlint at the version CI pins.
ACTIONLINT_VERSION = v1.7.12
actionlint:
	$(GO) run github.com/rhysd/actionlint/cmd/actionlint@$(ACTIONLINT_VERSION)

# The offline client matrix (spec §13.1). e2e runs every row of
# test/e2e/matrix.yaml, e2e-quick the subset every pull request runs (the rows
# marked `tier: quick`): the oldest and the newest pip rows, one raw row, since
# step 2 the dockerd mirror row and the Nexus-shaped pypi alias row, since
# step 4 npm on the newest Node LTS (npm-node24) and the Nexus-shaped npm alias
# row (npm-nexus-alias), and since step 5 the Ubuntu 22.04 and 26.04 apt rows.
# e2e-edge runs the rows of the distributions' development releases alone
# (`tier: edge`): nightly, never blocking, skipped by the other two. The npm
# edge column (`edge: true`, a client's nightly build) is a full-tier row that
# runs only with KISSMIRROR_E2E_EDGE=1. All need docker; without it the suite
# skips, unless KISSMIRROR_E2E_REQUIRE=1. The timeout leaves room for the
# image pulls, which are part of a cold run.
E2E_TIMEOUT ?= 40m
E2E_QUICK_TIMEOUT ?= 20m
LIVE_TIMEOUT ?= 90m
CRASH_TIMEOUT ?= 15m

e2e: build
	$(GO) test -tags e2e -count=1 -v ./test/e2e/ -timeout $(E2E_TIMEOUT)

e2e-quick: build
	KISSMIRROR_E2E_TIER=quick $(GO) test -tags e2e -count=1 -v ./test/e2e/ -timeout $(E2E_QUICK_TIMEOUT)

e2e-edge: build
	KISSMIRROR_E2E_TIER=edge $(GO) test -tags e2e -count=1 -v ./test/e2e/ -timeout $(E2E_QUICK_TIMEOUT)

# e2e-upgrade runs the whole matrix against an upgraded instance (auth spec
# acceptance criterion 1): the open instance's data directory is made by the
# format-2 binary first, and every anonymous row must still pass.
e2e-upgrade: build
	KISSMIRROR_E2E_UPGRADE=1 $(GO) test -tags e2e -count=1 -v ./test/e2e/ -timeout $(E2E_TIMEOUT)

# The live suite (spec §13.1, acceptance §13.2 item 1): the real binary with no
# configuration file against pypi.org, with pip, uv and poetry in the matrix's
# own images, and against registry.npmjs.org with npm (npm spec §10). Nightly
# in CI, never blocking; skipped without the network or docker unless
# KISSMIRROR_E2E_REQUIRE=1. It listens on the default :8080, because "no
# configuration file" is the thing being tested; where that port is taken, a
# configuration file moves the two listeners and sets nothing else.
e2e-live: build
	$(GO) test -tags live -count=1 -v ./test/live/ -timeout $(LIVE_TIMEOUT)

# The demo (demo/README.md): real builds through KissMirror cold, warm and cut
# off from the internet, and a scoreboard. It builds its own images from this
# checkout, so it does not depend on `build`. e2e-demo is its live acceptance:
# the quick run, then the assertions of demo spec §10 on summary.json.
# Nightly with e2e-live, never blocking; KISSMIRROR_DEMO_FULL=1 makes it the
# full run.
DEMO_TIMEOUT ?= 70m

demo:
	demo/run.sh

e2e-demo:
	$(GO) test -tags live -count=1 -v -run '^TestDemo$$' ./test/live/ -timeout $(DEMO_TIMEOUT)

# The crash suite and the figures test (spec §13.1): kill -9 during fills, a
# deleted index, and the three places that count hits, misses and bytes agreeing
# with each other. No docker and no network: the upstream is the e2e fixture.
crash: build
	CGO_ENABLED=1 $(GO) test -tags crash -race -count=1 -v ./test/crash/ -timeout $(CRASH_TIMEOUT)

loadgen:
	$(GO) build -o bin/loadgen ./test/bench/loadgen

# `make bench` is the local smoke run: the load generator against a loopback
# instance for 30 seconds, printing its table. The figure that is published per
# release comes from bench-cloud — a laptop is not the reference node of HA
# design §8, and this target records nothing.
# SCENARIO=oci benches container images instead of files (bench OCI spec §6):
# seed, a cold pull storm, then warm pulls, on the small profile.
# SCENARIO=npm, pypi or apt benches a package format the same way (bench
# packages spec §7); WORKING_SET=overflow seeds enough copies of the small
# profile to overflow the format's render cache twice over. TOKEN=1 closes
# the anonymous group and sends a service account's Bearer token on every
# request (auth spec §12.1): run it beside a run without, whose figure it must
# stay within 5 % of.
# SCENARIO=tunnel benches a tunnel repo against a direct connection to an echo
# origin, at 1 and 1,000 concurrent connections (tunnel spec §14).
BENCH_DURATION ?= 30s
BENCH_CLIENTS ?= 50
SCENARIO ?= raw
WORKING_SET ?= fit
TOKEN ?= 0
bench: build loadgen
	SCENARIO=$(SCENARIO) WORKING_SET=$(WORKING_SET) TOKEN=$(TOKEN) DURATION=$(BENCH_DURATION) CLIENTS=$(BENCH_CLIENTS) test/bench/local.sh

# The Scaleway benchmark (bench/scaleway/README.md). bench-cloud is the
# ephemeral run: it creates the two machines, measures, reports and destroys
# them. bench-cloud-up leaves them up for manual work — and then they are
# billed until bench-cloud-down. Credentials come from .env's SCW_ lines.
bench-cloud:
	YES=1 bench/scaleway/run.sh all
	YES=1 bench/scaleway/run.sh down

bench-cloud-up:
	bench/scaleway/run.sh all
	@echo "the machines are still up; 'make bench-cloud-down' destroys them"

bench-cloud-down:
	YES=1 bench/scaleway/run.sh down

# The OCI distribution-spec conformance suite v1.1.1 against the built binary
# and a hosted oci repo (Plan S ruling S19): built in a pinned Go image, run
# in a container. It is part of `make e2e` too. Needs docker and, for its
# first build, the network (the suite's source and modules).
CONFORMANCE_TIMEOUT ?= 15m
.PHONY: conformance
conformance: build
	$(GO) test -tags e2e -count=1 -v -run '^TestOCIConformance$$' ./test/e2e/ -timeout $(CONFORMANCE_TIMEOUT)
