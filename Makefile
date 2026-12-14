.PHONY: build test check clean

REVISION := $(shell git rev-parse --verify HEAD 2>/dev/null)
MODIFIED := $(if $(shell git status --porcelain 2>/dev/null),true,false)
LDFLAGS := -X github.com/TakashiSasaki/webmux/internal/version.sourceRevision=$(REVISION) -X github.com/TakashiSasaki/webmux/internal/version.sourceModified=$(MODIFIED)

build:
	mkdir -p bin
	CGO_ENABLED=0 go build -trimpath -buildvcs=true -ldflags '$(LDFLAGS)' -o bin/webmux ./cmd/webmux

test:
	go test -race ./...

check:
	test -z "$$(gofmt -l cmd internal web)"
	go vet ./...
	go test -race ./...

clean:
	rm -rf bin
