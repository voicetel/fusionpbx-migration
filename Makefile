# fusionpbx-migration — build, test and verification targets.
#
# `make check` is the gate: vet, lint (when golangci-lint is on PATH) and the
# race-enabled test suite. `make verify` replays the shipped reference
# scenario suite against the runtime; `make verify-update` deliberately
# rewrites the goldens (review the diff before committing).

GO      ?= go
BIN_DIR := bin

.PHONY: build
build:
	$(GO) build -o $(BIN_DIR)/fusion-migrate ./cmd/fusion-migrate
	$(GO) build -o $(BIN_DIR)/fusion-runtime ./cmd/fusion-runtime

.PHONY: vet
vet:
	$(GO) vet ./...

.PHONY: lint
lint:
	@if command -v golangci-lint >/dev/null 2>&1; then \
		golangci-lint run ./...; \
	else \
		echo "golangci-lint not on PATH — skipping lint step"; \
	fi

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
check: vet lint test-race

.PHONY: clean
clean:
	rm -rf $(BIN_DIR)
