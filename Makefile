# fusionpbx-migration — build, test and verification targets.
#
# `make check` is the gate: gofmt, vet, lint and the race-enabled test suite. `make
# verify` replays the shipped reference scenario suite against the runtime;
# `make verify-update` deliberately rewrites the goldens (review the diff
# before committing). `make security` runs the same scanners CI runs.

GO      ?= go
BIN_DIR := bin

.PHONY: build
build:
	$(GO) build -o $(BIN_DIR)/fusion-migrate ./cmd/fusion-migrate
	$(GO) build -o $(BIN_DIR)/fusion-runtime ./cmd/fusion-runtime

.PHONY: fmt-check
fmt-check:
	@files=$$(gofmt -l .) && [ -z "$$files" ] || { echo "not formatted, run gofmt -w: $$files" >&2; exit 1; }

.PHONY: vet
vet:
	$(GO) vet ./...

.PHONY: lint
lint:
	@command -v golangci-lint >/dev/null 2>&1 || { \
		echo "golangci-lint not on PATH — install it (e.g. go install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@v2.15.0)" >&2; \
		exit 1; \
	}
	golangci-lint run ./...

.PHONY: test
test:
	$(GO) test ./...

.PHONY: test-race
test-race:
	$(GO) test -race -count=1 ./...

.PHONY: verify
verify:
	$(GO) run ./cmd/fusion-migrate verify --suite scenarios/reference

.PHONY: verify-update
verify-update:
	$(GO) run ./cmd/fusion-migrate verify --suite scenarios/reference --update

.PHONY: check
check: fmt-check vet lint test-race

.PHONY: security
security: gosec govulncheck deadcode

.PHONY: gosec
gosec:
	@command -v gosec >/dev/null 2>&1 || { \
		echo "gosec not on PATH — install it (e.g. go install github.com/securego/gosec/v2/cmd/gosec@v2.31.0)" >&2; \
		exit 1; \
	}
	gosec -quiet ./...

.PHONY: govulncheck
govulncheck:
	@command -v govulncheck >/dev/null 2>&1 || { \
		echo "govulncheck not on PATH — install it (e.g. go install golang.org/x/vuln/cmd/govulncheck@v1.11.0)" >&2; \
		exit 1; \
	}
	govulncheck ./...

.PHONY: deadcode
deadcode:
	@command -v deadcode >/dev/null 2>&1 || { \
		echo "deadcode not on PATH — install it (e.g. go install golang.org/x/tools/cmd/deadcode@v0.54.0)" >&2; \
		exit 1; \
	}
	deadcode -test ./...

.PHONY: clean
clean:
	rm -rf $(BIN_DIR)
