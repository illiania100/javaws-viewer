VERSION ?= $(shell git describe --tags --always 2>/dev/null || echo dev)
COMMIT  ?= $(shell git rev-parse --short HEAD 2>/dev/null || echo none)
DATE    ?= $(shell date -u +%Y-%m-%dT%H:%M:%SZ)
LDFLAGS := -s -w -X main.version=$(VERSION) -X main.commit=$(COMMIT) -X main.date=$(DATE)

GO   := go
DIST := dist
BIN  := javawsviewer

.PHONY: all build release router packages test vet fmt clean
all: build

# Native binary in the repo root.
build:
	CGO_ENABLED=0 $(GO) build -trimpath -ldflags "$(LDFLAGS)" -o $(BIN) ./cmd/javawsviewer

# Static binaries for common architectures -> dist/
release: $(DIST)/$(BIN)-arm64 $(DIST)/$(BIN)-arm $(DIST)/$(BIN)-mipsle $(DIST)/$(BIN)-mips $(DIST)/$(BIN)-386 $(DIST)/$(BIN)-amd64 $(DIST)/$(BIN)-riscv64

# Alias kept for existing scripts.
router: release

$(DIST):
	mkdir -p $(DIST)

$(DIST)/$(BIN)-arm64: | $(DIST)
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 $(GO) build -trimpath -ldflags "$(LDFLAGS)" -o $@ ./cmd/javawsviewer

$(DIST)/$(BIN)-arm: | $(DIST)
	CGO_ENABLED=0 GOOS=linux GOARCH=arm GOARM=7 $(GO) build -trimpath -ldflags "$(LDFLAGS)" -o $@ ./cmd/javawsviewer

$(DIST)/$(BIN)-mipsle: | $(DIST)
	CGO_ENABLED=0 GOOS=linux GOARCH=mipsle $(GO) build -trimpath -ldflags "$(LDFLAGS)" -o $@ ./cmd/javawsviewer

$(DIST)/$(BIN)-mips: | $(DIST)
	CGO_ENABLED=0 GOOS=linux GOARCH=mips $(GO) build -trimpath -ldflags "$(LDFLAGS)" -o $@ ./cmd/javawsviewer

$(DIST)/$(BIN)-386: | $(DIST)
	CGO_ENABLED=0 GOOS=linux GOARCH=386 $(GO) build -trimpath -ldflags "$(LDFLAGS)" -o $@ ./cmd/javawsviewer

$(DIST)/$(BIN)-amd64: | $(DIST)
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 $(GO) build -trimpath -ldflags "$(LDFLAGS)" -o $@ ./cmd/javawsviewer

$(DIST)/$(BIN)-riscv64: | $(DIST)
	CGO_ENABLED=0 GOOS=linux GOARCH=riscv64 $(GO) build -trimpath -ldflags "$(LDFLAGS)" -o $@ ./cmd/javawsviewer

# deb/rpm/apk/ipk packages into dist/packages/ (requires nfpm:
# go install github.com/goreleaser/nfpm/v2/cmd/nfpm@v2.49.1).
packages: release
	VERSION="$(VERSION)" COMMIT="$(COMMIT)" DATE="$(DATE)" ./scripts/package.sh

test:
	$(GO) test ./...

vet:
	$(GO) vet ./...

fmt:
	gofmt -w cmd internal

clean:
	rm -rf $(DIST) $(BIN)
