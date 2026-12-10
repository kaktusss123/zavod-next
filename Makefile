GO ?= $(shell command -v go 2>/dev/null || echo /home/linuxbrew/.linuxbrew/bin/go)
GO_BIN_DIR := $(dir $(GO))
NPM ?= npm
OAPI_CODEGEN_VER := v2.9.0
GOLANGCI_LINT_VER := v2.15.0
GOLANGCI_LINT ?= $(shell command -v golangci-lint 2>/dev/null || echo ./bin/golangci-lint)

VERSION ?= dev
COMMIT ?= $(shell git rev-parse --verify HEAD 2>/dev/null || echo unknown)
BUILT_AT ?= $(shell date -u +%Y-%m-%dT%H:%M:%SZ)
BUILDINFO := github.com/kaktusss123/zavod-next/internal/buildinfo
BUILD_LDFLAGS := -X $(BUILDINFO).Version=$(VERSION) -X $(BUILDINFO).Commit=$(COMMIT) -X $(BUILDINFO).BuiltAt=$(BUILT_AT)

.PHONY: gen gen-go gen-web check-gen build build-web build-cross test vet lint

build: build-web
	mkdir -p bin
	$(GO) build -ldflags "$(BUILD_LDFLAGS)" -o bin/zavod ./cmd/zavod

build-web:
	$(NPM) --prefix web run build

build-cross: build-web
	mkdir -p bin
	@set -e; \
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 $(GO) build -trimpath -ldflags "$(BUILD_LDFLAGS)" -o bin/zavod-linux-amd64 ./cmd/zavod & \
	pid_linux=$$!; \
	CGO_ENABLED=0 GOOS=darwin GOARCH=arm64 $(GO) build -trimpath -ldflags "$(BUILD_LDFLAGS)" -o bin/zavod-darwin-arm64 ./cmd/zavod & \
	pid_darwin=$$!; \
	status=0; \
	wait $$pid_linux || status=1; \
	wait $$pid_darwin || status=1; \
	exit $$status

gen: gen-go gen-web

gen-go:
	mkdir -p internal/gen/api
	$(GO) run github.com/oapi-codegen/oapi-codegen/v2/cmd/oapi-codegen@$(OAPI_CODEGEN_VER) \
		-config api/oapi-codegen.yaml api/openapi.yaml

gen-web:
	$(NPM) --prefix web run gen:api

check-gen: gen
	git diff --exit-code -- internal/gen/api web/src/gen

test:
	$(GO) test -race ./...

vet:
	$(GO) vet ./...

lint:
	@if [ ! -x "$(GOLANGCI_LINT)" ]; then \
		mkdir -p bin; \
		OS=$$(uname -s | tr '[:upper:]' '[:lower:]'); \
		ARCH=$$(uname -m | sed 's/x86_64/amd64/;s/aarch64/arm64/'); \
		VER=$${GOLANGCI_LINT_VER#v}; \
		curl -fsSL "https://github.com/golangci/golangci-lint/releases/download/$(GOLANGCI_LINT_VER)/golangci-lint-$(patsubst v%,%,$(GOLANGCI_LINT_VER))-$${OS}-$${ARCH}.tar.gz" \
			| tar -xz -C bin --strip-components=1 "golangci-lint-$(patsubst v%,%,$(GOLANGCI_LINT_VER))-$${OS}-$${ARCH}/golangci-lint"; \
	fi
	PATH="$(GO_BIN_DIR):$$PATH" $(GOLANGCI_LINT) run ./...
