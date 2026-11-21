MODULE := github.com/Saadkarim402/adaptive-l7-proxy
BIN_DIR := bin
BINARY := $(BIN_DIR)/proxy

.PHONY: all build test race lint bench fmt cover up down certs clean

all: lint test race

build:
	go build -v -o $(BINARY) ./cmd/proxy

test:
	go test -count=1 ./...

race:
	go test -race -count=1 ./...

lint:
	golangci-lint run ./...

bench:
	go test -bench=. -benchmem ./...

fmt:
	gofmt -s -w .

cover:
	go test -coverprofile=coverage.out ./...
	go tool cover -func=coverage.out

certs:
	go run ./scripts/gencerts

up:
	docker compose -f deploy/docker-compose.yml up -d

down:
	docker compose -f deploy/docker-compose.yml down
