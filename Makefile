BIN := bin/ytm-cli
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)

.PHONY: build test vet lint clean spike release snapshot release-check

build:
	go build -ldflags "-X main.version=$(VERSION)" -o $(BIN) ./cmd/ytm-cli

# release: publish a tagged release (CI runs this on v* tag pushes)
release:
	goreleaser release --clean

# snapshot: build all platform artifacts locally into dist/ without publishing
snapshot:
	goreleaser release --snapshot --clean

# release-check: validate .goreleaser.yaml without building
release-check:
	goreleaser check

test:
	go test ./...

vet:
	go vet ./...

lint: vet
	@if command -v golangci-lint >/dev/null 2>&1; then golangci-lint run ./...; else echo "golangci-lint not installed, skipping"; fi

spike:
	cd spike/mpv && go run .

clean:
	rm -rf bin
