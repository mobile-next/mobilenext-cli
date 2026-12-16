BINARY  := mobilenext
GOBIN_DIR := $(shell go env GOPATH)/bin
# A tag can hold characters the shell would act on, so only the harmless ones are kept.
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null | tr -cd 'A-Za-z0-9.+_-')
# A tag is v1.2.3, and the version is 1.2.3.
# Recipes read it from the environment, where the shell does not evaluate it again.
export RELEASE := $(or $(VERSION:v%=%),dev)
LDFLAGS := -s -w -X main.version=$$RELEASE
EXE     := $(shell go env GOEXE)

PLATFORMS := linux/amd64 linux/arm64 darwin/amd64 darwin/arm64 windows/amd64 windows/arm64

# Tools are pinned, so every machine runs the same ones. The version is in the filename, so
# they sit in GOPATH/bin beside whatever version another repository installed.
GOLANGCI_LINT_VERSION := v2.16.0
GOVULNCHECK_VERSION   := v1.11.0
GOLANGCI_LINT := $(GOBIN_DIR)/golangci-lint-$(GOLANGCI_LINT_VERSION)$(EXE)
GOVULNCHECK   := $(GOBIN_DIR)/govulncheck-$(GOVULNCHECK_VERSION)$(EXE)

.DEFAULT_GOAL := build

.PHONY: help
help: ## List the targets
	@grep -hE '^[a-z-]+:.*## ' $(MAKEFILE_LIST) | awk -F':.*## ' '{printf "  %-12s %s\n", $$1, $$2}'

.PHONY: build
build: ## Build ./mobilenext
	CGO_ENABLED=0 go build -trimpath -ldflags="$(LDFLAGS)" -o $(BINARY)$(EXE) .

.PHONY: install
install: ## Install mobilenext into GOPATH/bin
	CGO_ENABLED=0 go build -trimpath -ldflags="$(LDFLAGS)" -o "$(GOBIN_DIR)/$(BINARY)$(EXE)" .

.PHONY: test
test: ## Run the tests with the race detector
	go test -race ./...

.PHONY: cover
cover: ## Run the tests and report coverage
	go test -coverprofile=coverage.out ./...
	go tool cover -func=coverage.out

.PHONY: lint
lint: $(GOLANGCI_LINT) ## Run every linter
	$(GOLANGCI_LINT) run ./...

.PHONY: fmt
fmt: $(GOLANGCI_LINT) ## Format the code
	$(GOLANGCI_LINT) fmt ./...

.PHONY: tidy-check
tidy-check: ## Fail when go.mod or go.sum is not tidy
	go mod tidy -diff

# Binary mode, like mobilefleet-server.
.PHONY: vulncheck
vulncheck: build $(GOVULNCHECK) ## Scan the binary for known vulnerabilities
	$(GOVULNCHECK) -mode=binary ./$(BINARY)$(EXE)

.PHONY: check
check: tidy-check lint test build ## Everything to run before a commit

# One zip per platform, named like mobilecli's: mobilenext-1.2.3-macos-arm64.zip
.PHONY: dist
dist: $(PLATFORMS:%=dist/%) ## Build the release zips and their checksums into dist/
	cd dist && shasum -a 256 "mobilenext-$$RELEASE-"*.zip > checksums.txt

.PHONY: $(PLATFORMS:%=dist/%)
$(PLATFORMS:%=dist/%): dist/%:
	@rm -rf "dist/build/$*" && mkdir -p "dist/build/$*"
	CGO_ENABLED=0 GOOS=$(*D) GOARCH=$(*F) go build -trimpath -ldflags="$(LDFLAGS)" \
		-o "dist/build/$*/$(BINARY)$(if $(filter windows,$(*D)),.exe)" .
	@rm -f "dist/$(BINARY)-$$RELEASE-$(subst darwin,macos,$(*D))-$(*F).zip"
	zip -q -X -j "dist/$(BINARY)-$$RELEASE-$(subst darwin,macos,$(*D))-$(*F).zip" "dist/build/$*"/* LICENSE

.PHONY: clean
clean: ## Remove build output
	rm -rf $(BINARY)$(EXE) coverage.out dist

# $(call install-tool,package,name): go install cannot name its output, so build in a
# temporary directory and move the result to the versioned name.
define install-tool
	@mkdir -p "$(GOBIN_DIR)"
	tmp=$$(mktemp -d) && GOBIN="$$tmp" go install $(1) && mv "$$tmp/$(2)$(EXE)" "$@" && rmdir "$$tmp"
endef

$(GOLANGCI_LINT):
	$(call install-tool,github.com/golangci/golangci-lint/v2/cmd/golangci-lint@$(GOLANGCI_LINT_VERSION),golangci-lint)

$(GOVULNCHECK):
	$(call install-tool,golang.org/x/vuln/cmd/govulncheck@$(GOVULNCHECK_VERSION),govulncheck)
