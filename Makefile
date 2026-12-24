# `make` lists the targets. `make check` is what CI runs.

VERSION     ?= $(shell git describe --tags --always --dirty | sed 's/^v//')
LDFLAGS     := -s -w -X main.version=$(VERSION)
PLATFORMS   := darwin_amd64 darwin_arm64 linux_amd64 linux_arm64
ARCHIVES    := $(PLATFORMS:%=dist/hench_$(VERSION)_%.tar.gz)
STATICCHECK := go run honnef.co/go/tools/cmd/staticcheck@v0.8.2

.DEFAULT_GOAL := help

.PHONY: help
help: ## List the targets
	@awk -F ':.*## ' '/^[a-z-]+:.*## / { printf "  %-10s %s\n", $$1, $$2 }' $(MAKEFILE_LIST)

.PHONY: build
build: ## Build ./hench
	go build -trimpath -ldflags '$(LDFLAGS)' -o hench .

.PHONY: install
install: ## Install hench where go install puts programs
	go install -trimpath -ldflags '$(LDFLAGS)' .

.PHONY: fmt
fmt: ## Format the code and tidy go.mod
	gofmt -w .
	go mod tidy

.PHONY: lint
lint: ## Check the formatting, go.mod and the code, for macOS and Linux
	@test -z "$$(gofmt -l .)" || { echo "These need make fmt:"; gofmt -l .; exit 1; }
	go mod tidy -diff
	GOOS=darwin go vet ./...
	GOOS=linux go vet ./...
	$(STATICCHECK) ./...

.PHONY: test
test: ## Run the tests, with fake agents and no tokens
	go test ./...

.PHONY: check
check: lint test ## Run lint and test

.PHONY: dist
dist: $(ARCHIVES) ## Build the archives of a release, with checksums, in dist
	cd dist && shasum -a 256 hench_$(VERSION)_*.tar.gz > checksums.txt

# Always built again: Go knows best what changed.
.PHONY: $(ARCHIVES)
$(ARCHIVES): dist/hench_$(VERSION)_%.tar.gz:
	mkdir -p dist/$*
	CGO_ENABLED=0 GOOS=$(word 1,$(subst _, ,$*)) GOARCH=$(word 2,$(subst _, ,$*)) \
		go build -trimpath -ldflags '$(LDFLAGS)' -o dist/$*/hench .
	cp LICENSE README.md dist/$*
	tar -C dist/$* -czf $@ hench LICENSE README.md

.PHONY: clean
clean: ## Delete what build and dist made
	rm -rf ./dist ./hench
