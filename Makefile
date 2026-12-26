BUILD := build
CONTAINER_ENGINE := $(shell command -v podman 2>/dev/null || command -v docker 2>/dev/null)
GOCMD?= go
GOOS=$(shell $(GOCMD) env GOOS)
GOARCH=$(shell $(GOCMD) env GOARCH)
GOFILES := $(shell find . -name "*.go" -type f ! -path "./vendor/*")
GOLANGCI_LINT_VERSION:=v2.9.0
GOVULNCHECK_VERSION:=v1.10.0
BENCHSTAT_VERSION:=v0.0.0-20261209194708-331cfee220ce
GOLANGCI_LINT ?= golangci-lint
GOFUMPT ?= gofumpt
GOIMPORTS ?= goimports
VERSION := $(shell git describe --tags --abbrev=0 --match 'v*')
REVISION := $(shell git rev-parse --short HEAD)

ifeq ($(GOOS),windows)
	EXTENSION := .exe
endif

.PHONY: info
info:
	@echo "Using container engine: $(CONTAINER_ENGINE)"
	@echo "Using Go: $(GOCMD)"
	@echo "Using GolangCI-Lint: $(GOLANGCI_LINT)"

.PHONY: clean
clean:
	$(GOCMD) clean -i ./...
	rm -rf $(BUILD)

.PHONY: test
test:
	GO111MODULE=on $(GOCMD) test -race -mod=mod -coverpkg=./... -covermode=atomic -coverprofile=coverage.out -tags netgo,builtinassets ./...

.PHONY: benchmark
benchmark:
	$(GOCMD) test -bench=. -benchmem -run=^$$ -count=5 ./...

BENCH_BASE ?= origin/main
BENCH_ROUNDS ?= 5
BENCH_REPORT := $(BUILD)/benchmark-report.md
BENCH_CMD = $(GOCMD) test -bench=. -benchmem -run='^$$' -benchtime=100ms ./...

# Base and head run on one machine, so both get the same CPU. Each round runs
# base, head, head, base, so load drift cancels out instead of favoring one side.
.PHONY: benchmark-compare
benchmark-compare:
	@set -e; \
	dir=$$(mktemp -d); \
	mkdir -p $(BUILD) "$$dir/base"; \
	git archive -o "$$dir/base.tar" $(BENCH_BASE); \
	tar -xf "$$dir/base.tar" -C "$$dir/base"; \
	for i in $$(seq $(BENCH_ROUNDS)); do \
		echo "round $$i/$(BENCH_ROUNDS)"; \
		(cd "$$dir/base" && $(BENCH_CMD)) >> "$$dir/base.txt"; \
		$(BENCH_CMD) >> "$$dir/head.txt"; \
		$(BENCH_CMD) >> "$$dir/head.txt"; \
		(cd "$$dir/base" && $(BENCH_CMD)) >> "$$dir/base.txt"; \
	done; \
	(cd "$$dir" && GOTOOLCHAIN=auto $(GOCMD) run golang.org/x/perf/cmd/benchstat@$(BENCHSTAT_VERSION) base.txt head.txt > stat.txt); \
	{ echo '## Benchmarks: base vs head'; \
	  echo '`~` means no significant difference.'; \
	  echo '```'; cat "$$dir/stat.txt"; echo '```'; } > $(BENCH_REPORT); \
	cat $(BENCH_REPORT)

# Hosted runners mix CPU models, and CodSpeed results only compare within one model.
.PHONY: benchmark-check-cpu
benchmark-check-cpu:
	@grep -qs 'AMD EPYC 7763' /proc/cpuinfo || \
		{ echo "::warning::Not an AMD EPYC 7763 runner; skipping benchmarks."; exit 1; }

.PHONY: integration-test
integration-test:
	$(GOCMD) test -v -tags=integration -timeout=120s -mod=mod ./test/integration/

# test/e2e is a separate module. Both suites need Docker.
.PHONY: e2e-test
e2e-test:
	cd test/e2e && $(GOCMD) test -v -count=1 -tags=e2e -timeout=10m .

# Uses its own kubeconfig so it never touches the current kube context.
E2E_CLUSTER := lokxy-e2e
.PHONY: e2e-k8s-test
e2e-k8s-test: export KUBECONFIG := /tmp/kube-config-lokxy-e2e-testing
e2e-k8s-test:
	docker build -f Dockerfile.local --load -t lokxy:e2e .
	trap 'kind delete cluster --name $(E2E_CLUSTER)' EXIT; \
	kind create cluster --name $(E2E_CLUSTER) --wait 2m && \
	kind load docker-image lokxy:e2e --name $(E2E_CLUSTER) && \
	(cd test/e2e && $(GOCMD) test -v -count=1 -tags=e2e_k8s -timeout=15m ./k8s)

.PHONY: run
run:
	$(GOCMD) run \
		-ldflags="-X main.Version=$(VERSION) \
	  			  -X main.Revision=$(REVISION)" \
		cmd/main.go

.PHONY: lint-install
lint-install:
	$(GOCMD) install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@$(GOLANGCI_LINT_VERSION)

.PHONY: fmt-install
fmt-install:
	$(GOCMD) install mvdan.cc/gofumpt@latest
	$(GOCMD) install golang.org/x/tools/cmd/goimports@latest

.PHONY: lint
lint:
	$(GOLANGCI_LINT) run --timeout=10m
	cd test/e2e && $(GOLANGCI_LINT) run --timeout=10m --build-tags=e2e,e2e_k8s

.PHONY: tidy-check
tidy-check:
	$(GOCMD) mod tidy -diff
	cd test/e2e && $(GOCMD) mod tidy -diff

# GOTOOLCHAIN=auto lets govulncheck build with the Go release it requires.
.PHONY: govulncheck
govulncheck:
	GOTOOLCHAIN=auto $(GOCMD) run golang.org/x/vuln/cmd/govulncheck@$(GOVULNCHECK_VERSION) ./...

.PHONY: fmt
fmt:
	$(GOFUMPT) -l -w -extra .
	$(GOIMPORTS) -w -local github.com/paulojmdias/lokxy ./

.PHONY: build
build:
	CGO_ENABLED=0 $(GOCMD) build -mod=mod -tags netgo,builtinassets \
		-ldflags="-X main.Version=$(VERSION) \
		          -X main.Revision=$(REVISION)" \
		-x -o lokxy ./cmd/

testlocal-build:
	$(CONTAINER_ENGINE) build -f Dockerfile.local --load -t lokxy:latest .

.PHONY: helm-docs
helm-docs:
	$(CONTAINER_ENGINE) run --rm \
		-v "$(PWD):/helm-docs" \
		-u $(shell id -u):$(shell id -g) \
		jnorwood/helm-docs:v1.11.0
