GO ?= go
export CGO_ENABLED = 0
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS = -X github.com/jonhicks/kissmirror/internal/buildinfo.Version=$(VERSION)

.PHONY: build test vet fuzz tidy e2e e2e-quick e2e-live bench

build:
	$(GO) build -ldflags "$(LDFLAGS)" -o bin/kissmirror ./cmd/kissmirror

# The race detector needs cgo on Linux; the binary itself never does.
test:
	CGO_ENABLED=1 $(GO) test -race -count=1 ./...

vet:
	$(GO) vet ./...
	$(GO) vet -tags e2e ./test/...
	gofmt -l . | tee /dev/stderr | test -z "$$(cat)"

# Runs every fuzz target for 20 seconds each. Add new targets to FUZZ_TARGETS.
FUZZ_TARGETS = ./internal/glob:FuzzMatch ./internal/config:FuzzMerge ./internal/store:FuzzValidateKey \
	./internal/format/pypi:FuzzNormalize ./internal/format/pypi:FuzzParseJSON \
	./internal/format/pypi:FuzzParseHTML ./internal/format/pypi:FuzzNegotiate
fuzz:
	@for t in $(FUZZ_TARGETS); do \
		pkg=$${t%%:*}; name=$${t##*:}; \
		$(GO) test $$pkg -run '^$$' -fuzz "^$$name$$" -fuzztime 20s || exit 1; \
	done

tidy:
	$(GO) mod tidy

# The offline client matrix (spec §13.1). e2e runs every row of
# test/e2e/matrix.yaml, e2e-quick the subset every pull request runs: the
# oldest and the newest pip rows and one raw row. Both need docker; without it
# the suite skips, unless KISSMIRROR_E2E_REQUIRE=1. The timeout leaves room for
# the image pulls, which are part of a cold run.
E2E_TIMEOUT ?= 40m
E2E_QUICK_TIMEOUT ?= 20m

e2e: build
	$(GO) test -tags e2e -count=1 -v ./test/e2e/ -timeout $(E2E_TIMEOUT)

e2e-quick: build
	KISSMIRROR_E2E_TIER=quick $(GO) test -tags e2e -count=1 -v ./test/e2e/ -timeout $(E2E_QUICK_TIMEOUT)

e2e-live: build
	@echo "no live suite yet"

bench: build
	@echo "no benchmark yet"
