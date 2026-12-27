.PHONY: build run dev test
VERSION := $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)

build:
	CGO_ENABLED=0 go build -trimpath -ldflags="-s -w -X main.version=$(VERSION)" -o roost ./cmd/roost
run: build
	./roost serve
dev:
	go run ./cmd/roost serve --dev
test:
	go vet ./... && go test -race ./...
