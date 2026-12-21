BUILD := build
CONTAINER_ENGINE := $(shell command -v podman 2>/dev/null || command -v docker 2>/dev/null)
GOCMD?= go
GOOS=$(shell $(GOCMD) env GOOS)
GOARCH=$(shell $(GOCMD) env GOARCH)
GOFILES := $(shell find . -name "*.go" -type f ! -path "./vendor/*")
GOLANGCI_LINT_VERSION:=v2.9.0
GOVULNCHECK_VERSION:=v1.10.0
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

.PHONY: integration-test
integration-test:
	$(GOCMD) test -v -tags=integration -timeout=120s -mod=mod ./test/integration/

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

.PHONY: tidy-check
tidy-check:
	$(GOCMD) mod tidy -diff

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
