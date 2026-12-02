VERSION    ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
COMMIT     ?= $(shell git rev-parse --short HEAD 2>/dev/null || echo unknown)
BUILD_DATE ?= $(shell date -u +%Y-%m-%dT%H:%M:%SZ)
PKG        := github.com/novapixel1010/kyberforge/internal/version
LDFLAGS    := -s -w -X $(PKG).Version=$(VERSION) -X $(PKG).Commit=$(COMMIT) -X $(PKG).BuildDate=$(BUILD_DATE)
IMAGE      ?= ghcr.io/novapixel1010/kyberforge

.PHONY: all web build test run docker clean

all: web build

web:
	cd web && npm ci --no-audit --no-fund && npm run build

build:
	CGO_ENABLED=0 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/kyberforge ./cmd/kyberforge

test:
	go vet ./... && go test ./...

run: build
	KF_DATA_DIR=./config KF_CACHE_DIR=/tmp/kyberforge ./bin/kyberforge serve

docker:
	docker build --build-arg VERSION=$(VERSION) --build-arg COMMIT=$(COMMIT) --build-arg BUILD_DATE=$(BUILD_DATE) -t $(IMAGE):$(VERSION) -t $(IMAGE):latest .

clean:
	rm -rf bin web/dist/assets web/dist/index.html web/dist/favicon.svg
