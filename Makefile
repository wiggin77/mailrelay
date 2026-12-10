# Makefile for mailrelay

# Binary name
BINARY_NAME=mailrelay

# Build directories
BUILD_DIR=build
LINUX_DIR=$(BUILD_DIR)/linux_amd64
WINDOWS_DIR=$(BUILD_DIR)/windows_amd64
OSX_DIR=$(BUILD_DIR)/osx_amd64
OPENBSD_DIR=$(BUILD_DIR)/openbsd_amd64
ARM_DIR=$(BUILD_DIR)/linux_arm64

# Release artifacts
DIST_DIR=dist
SHA256SUM := $(shell command -v sha256sum >/dev/null 2>&1 && echo sha256sum || echo shasum -a 256)
RELEASE_PLATFORMS=linux/amd64 linux/arm64 darwin/amd64 darwin/arm64 windows/amd64 openbsd/amd64

GOVULNCHECK_VERSION=v1.11.0

# Default target
.PHONY: all
all: build

# Build for current architecture
.PHONY: build
build:
	go build -o $(BINARY_NAME)

# Run tests
.PHONY: test
test:
	go test ./...

# Run tests with race condition detection
.PHONY: test-race
test-race:
	go test -race ./...

# Run tests against a real SMTP server (Mailpit in Docker)
.PHONY: test-interop
test-interop:
	./scripts/interop.sh

# Build for all supported architectures
.PHONY: buildall
buildall: clean
	@echo "Building for all architectures..."
	@mkdir -p $(LINUX_DIR) $(WINDOWS_DIR) $(OSX_DIR) $(OPENBSD_DIR) $(ARM_DIR)
	@echo "Building Linux AMD64..."
	env GOOS=linux GOARCH=amd64 go build -o $(LINUX_DIR)/$(BINARY_NAME)-linux-amd64
	@echo "Building Windows AMD64..."
	env GOOS=windows GOARCH=amd64 go build -o $(WINDOWS_DIR)/$(BINARY_NAME)-windows-amd64.exe
	@echo "Building macOS AMD64..."
	env GOOS=darwin GOARCH=amd64 go build -o $(OSX_DIR)/$(BINARY_NAME)-osx-amd64
	@echo "Building OpenBSD AMD64..."
	env GOOS=openbsd GOARCH=amd64 go build -o $(OPENBSD_DIR)/$(BINARY_NAME)-openbsd-amd64
	@echo "Building Linux ARM64..."
	env GOOS=linux GOARCH=arm64 go build -o $(ARM_DIR)/$(BINARY_NAME)-linux-arm64
	@echo "Build complete!"

# Build release binaries for every release platform into $(DIST_DIR), plus SHA256SUMS
.PHONY: dist
dist:
	rm -rf $(DIST_DIR)
	mkdir -p $(DIST_DIR)
	@for platform in $(RELEASE_PLATFORMS); do \
		os=$${platform%/*}; arch=$${platform#*/}; \
		name=$$os; if [ "$$os" = darwin ]; then name=osx; fi; \
		ext=; if [ "$$os" = windows ]; then ext=.exe; fi; \
		out=$(DIST_DIR)/$(BINARY_NAME)-$$name-$$arch$$ext; \
		echo "Building $$out"; \
		CGO_ENABLED=0 GOOS=$$os GOARCH=$$arch go build -trimpath -ldflags="-s -w" -o $$out . || exit 1; \
	done
	cd $(DIST_DIR) && $(SHA256SUM) $(BINARY_NAME)-* > SHA256SUMS

# Clean build artifacts
.PHONY: clean
clean:
	rm -rf $(BUILD_DIR) $(DIST_DIR)
	rm -f $(BINARY_NAME)

# Run the application
.PHONY: run
run: build
	./$(BINARY_NAME)

# Run with test configuration
.PHONY: test-config
test-config: build
	./$(BINARY_NAME) -config=./mailrelay.json -test -sender=test@example.com -rcpt=recipient@example.com

# Check IP address
.PHONY: check-ip
check-ip: build
	./$(BINARY_NAME) -config=./mailrelay.json -checkIP -ip=$(IP)

# Install golangci-lint and run code style checks
.PHONY: check-style
check-style:
	@echo "Installing golangci-lint v2.15.0..."
	@# golangci-lint refuses modules targeting a newer Go than it was built with.
	@GOTOOLCHAIN=go$$(go list -m -f '{{.GoVersion}}') go install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@v2.15.0
	@echo "Running golangci-lint..."
	golangci-lint run

# Check dependencies and the standard library for known vulnerabilities
.PHONY: vulncheck
vulncheck:
	go run golang.org/x/vuln/cmd/govulncheck@$(GOVULNCHECK_VERSION) ./...

# Show help
.PHONY: help
help:
	@echo "Available targets:"
	@echo "  build      - Build for current architecture"
	@echo "  buildall   - Build for all supported architectures"
	@echo "  dist       - Build release binaries and SHA256SUMS into dist/"
	@echo "  test       - Run tests"
	@echo "  test-race  - Run tests with race condition detection"
	@echo "  test-interop - Run tests against a real SMTP server (Mailpit, needs Docker)"
	@echo "  check-style - Install golangci-lint and run code style checks"
	@echo "  vulncheck  - Check for known vulnerabilities with govulncheck"
	@echo "  clean      - Remove build artifacts"
	@echo "  run        - Build and run the application"
	@echo "  test-config - Test configuration with sample email"
	@echo "  check-ip   - Check if IP is allowed (use IP=x.x.x.x)"
	@echo "  help       - Show this help message"