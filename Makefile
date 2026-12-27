IMAGE   ?= ghcr.io/ritik-raj-gupta/self-healing-canary-app
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)

.PHONY: run test lint build docker-build docker-run

run: ## Run the server locally
	go run -ldflags "-X main.version=$(VERSION)" ./cmd/server

test: ## Run tests with the race detector
	go test -race -cover ./...

lint: ## Run go vet and golangci-lint
	go vet ./...
	golangci-lint run ./...

build: ## Build the binary into bin/
	CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=$(VERSION)" -o bin/server ./cmd/server

docker-build: ## Build the container image
	docker build --build-arg VERSION=$(VERSION) -t $(IMAGE):$(VERSION) .

docker-run: docker-build ## Build and run the container image
	docker run --rm -p 8080:8080 -e ADMIN_TOKEN=dev $(IMAGE):$(VERSION)
