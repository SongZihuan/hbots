BIN_DIR := $(CURDIR)/.bin
HBOTS_BIN := $(BIN_DIR)/hbots
SUBSYSTEMS := auth secret httpclient notify ticket cron hook

.PHONY: all build build-hbots build-contract build-templates build-subsystems \
	test test-botgate test-hbots test-contract test-templates test-subsystems \
	lint lint-botgate lint-hbots lint-contract lint-templates lint-subsystems \
	check sync clean

all: build

build: build-hbots build-contract build-templates build-subsystems

build-hbots:
	@mkdir -p "$(BIN_DIR)"
	cd hbots && go build -o "$(HBOTS_BIN)" ./cmd/hbots

build-contract:
	cd contract && go build ./...

build-templates:
	cd templates && go build ./...

build-subsystems:
	@for module in $(SUBSYSTEMS); do \
		(cd $$module && go build ./...) || exit 1; \
	done

test: test-botgate test-hbots test-contract test-templates test-subsystems

test-botgate:
	cd botgate && go test ./...

test-hbots:
	cd hbots && go test ./...

test-contract:
	cd contract && go test ./...

test-templates:
	cd templates && go test ./...

test-subsystems:
	@for module in $(SUBSYSTEMS); do \
		(cd $$module && go test ./...) || exit 1; \
	done

lint: lint-botgate lint-hbots lint-contract lint-templates lint-subsystems

lint-botgate:
	cd botgate && golangci-lint run
	cd botgate && if command -v go-arch-lint >/dev/null 2>&1; then go-arch-lint check; else go run github.com/fe3dback/go-arch-lint@latest check; fi

lint-hbots:
	cd hbots && golangci-lint run

lint-contract:
	cd contract && golangci-lint run

lint-templates:
	cd templates && golangci-lint run

lint-subsystems:
	@for module in $(SUBSYSTEMS); do \
		(cd $$module && golangci-lint run) || exit 1; \
	done

check: lint test build

sync:
	go work sync
	go mod download

clean:
	rm -rf "$(BIN_DIR)" hbots/bin
