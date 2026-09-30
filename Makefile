GO ?= go
export CGO_ENABLED = 0
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS = -X github.com/zone33hq/kissmirror/internal/buildinfo.Version=$(VERSION)

.PHONY: build test vet fuzz tidy e2e e2e-quick e2e-edge e2e-upgrade e2e-live demo e2e-demo crash bench loadgen \
	bench-cloud bench-cloud-up bench-cloud-down

build:
	$(GO) build -ldflags "$(LDFLAGS)" -o bin/kissmirror ./cmd/kissmirror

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

# Runs every fuzz target for 20 seconds each. Add new targets to FUZZ_TARGETS.
FUZZ_TARGETS = ./internal/glob:FuzzMatch ./internal/config:FuzzMerge ./internal/store:FuzzValidateKey \
	./internal/format/pypi:FuzzNormalize ./internal/format/pypi:FuzzParseJSON \
	./internal/format/pypi:FuzzParseHTML ./internal/format/pypi:FuzzNegotiate \
	./internal/format/npm:FuzzRewrite ./internal/format/npm:FuzzName ./internal/format/npm:FuzzStripLegacy \
	./internal/format/apt:FuzzParseInRelease ./internal/format/apt:FuzzParseIndex \
	./internal/auth:FuzzParseToken ./internal/auth:FuzzValidGrantRepo ./internal/authz:FuzzParseAuthorization
FUZZ_TARGETS += ./internal/format/apk:FuzzAPKIndex ./internal/format/apk:FuzzAPKVerify
FUZZ_TARGETS += ./internal/format/rpm:FuzzRPMRepomd ./internal/format/rpm:FuzzRPMPrimary
FUZZ_TARGETS += ./internal/format/maven:FuzzMavenPath ./internal/format/maven:FuzzMavenChecksum
FUZZ_TARGETS += ./internal/config:FuzzRetentionRules
FUZZ_TARGETS += ./internal/format/raw:FuzzHostedRequest
FUZZ_TARGETS += ./internal/format/pypi:FuzzUploadForm
FUZZ_TARGETS += ./internal/format/pypi:FuzzDistFilename
FUZZ_TARGETS += ./internal/format/pypi:FuzzPEP440
FUZZ_TARGETS += ./internal/format/pypi:FuzzWheelMetadata
FUZZ_TARGETS += ./internal/format/pypi:FuzzHostedPyPIUpload
FUZZ_TARGETS += ./internal/format/npm:FuzzPublishBody
FUZZ_TARGETS += ./internal/format/npm:FuzzPackageTar
FUZZ_TARGETS += ./internal/format/npm:FuzzSemver
FUZZ_TARGETS += ./internal/format/npm:FuzzMetaPut
FUZZ_TARGETS += ./internal/format/npm:FuzzHostedNPMRequest
FUZZ_TARGETS += ./internal/format/oci:FuzzOCIManifest
FUZZ_TARGETS += ./internal/format/oci:FuzzContentRange
FUZZ_TARGETS += ./internal/format/oci:FuzzHostedOCIRoute
FUZZ_TARGETS += ./internal/format/oci:FuzzHostedOCIRequest
FUZZ_TARGETS += ./internal/format/apt:FuzzFlatPaths
FUZZ_TARGETS += ./internal/format/hf:FuzzParseRoute ./internal/format/hf:FuzzKeysNoPrefix
FUZZ_TARGETS += ./internal/format/hf:FuzzStripXet ./internal/format/hf:FuzzParseInfo ./internal/format/hf:FuzzRequestInputs
fuzz:
	@for t in $(FUZZ_TARGETS); do \
		pkg=$${t%%:*}; name=$${t##*:}; \
		$(GO) test $$pkg -run '^$$' -fuzz "^$$name$$" -fuzztime 20s || exit 1; \
	done

tidy:
	$(GO) mod tidy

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
