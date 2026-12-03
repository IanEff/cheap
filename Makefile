PROJECT := cheap
IMAGE   := ghcr.io/ianeff/cheap

VERSION := $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
COMMIT  := $(shell git rev-parse --short HEAD 2>/dev/null || echo none)
DATE    := $(shell date -u +%Y-%m-%dT%H:%M:%SZ)

LDFLAGS := -ldflags "-s -w \
  -X main.version=$(VERSION) \
  -X main.commit=$(COMMIT) \
  -X main.date=$(DATE)"

.PHONY: all ci fmt fmt-check vet lint vulncheck test race coverage build run image tidy clean

all: ci

ci: fmt-check vet lint test build

fmt:
	go fmt ./...

fmt-check:
	@out=$$(gofmt -l .); \
	if [ -n "$$out" ]; then echo "unformatted files:"; echo "$$out"; echo "run: make fmt"; exit 1; fi

vet:
	go vet ./...

lint:
	golangci-lint run

vulncheck:
	go run golang.org/x/vuln/cmd/govulncheck@latest ./...

test:
	go test -race ./...

race:
	go test -race ./...

coverage:
	go test -coverprofile=coverage.out ./...
	go tool cover -func=coverage.out | tail -1

build:
	@mkdir -p bin
	go build $(LDFLAGS) -o bin/$(PROJECT) ./cmd/$(PROJECT)

# Reads .env (gitignored) for the OIDC client and KUBECONFIG.
run:
	set -a; . ./.env; set +a; go run ./cmd/$(PROJECT)

# Both platforms, pushed to GHCR. Heap runs amd64; the build cross-compiles,
# so an arm64 laptop needs no emulation. TAG is required.
image:
	@test -n "$(TAG)" || { echo "usage: make image TAG=<tag>"; exit 1; }
	docker buildx build --platform linux/amd64,linux/arm64 \
	  --build-arg VERSION=$(VERSION) --build-arg COMMIT=$(COMMIT) --build-arg DATE=$(DATE) \
	  --annotation index:org.opencontainers.image.source=https://github.com/IanEff/cheap \
	  --annotation index:org.opencontainers.image.licenses=MIT \
	  -t $(IMAGE):$(TAG) --push .

tidy:
	go mod tidy

clean:
	rm -rf bin/ coverage.out
