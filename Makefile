BIN_DIR := $(CURDIR)/.bin
HBOTS_BIN := $(BIN_DIR)/hbots
SUBSYSTEMS := auth secret httpclient notify ticket cron

.PHONY: all build build-hbots build-contract build-subsystems \
	test test-botgate test-hbots test-contract test-subsystems test-depguard \
	lint lint-botgate lint-hbots lint-contract lint-subsystems lint-depguard \
	validate check sync clean

all: build

build: build-hbots build-contract build-subsystems

build-hbots:
	@mkdir -p "$(BIN_DIR)"
	cd hbots && go build -o "$(HBOTS_BIN)" ./cmd/hbots

build-contract:
	cd contract && go build ./...

build-subsystems:
	@for module in $(SUBSYSTEMS); do \
		(cd $$module && go build ./...) || exit 1; \
	done

test: test-botgate test-hbots test-contract test-subsystems test-depguard

test-botgate:
	cd botgate && go test ./...

test-hbots:
	cd hbots && go test ./...

test-contract:
	cd contract && go test ./...

test-subsystems:
	@for module in $(SUBSYSTEMS); do \
		(cd $$module && go test ./...) || exit 1; \
	done

test-depguard:
	cd tools/depguard && go test ./...

lint: lint-botgate lint-hbots lint-contract lint-subsystems lint-depguard

lint-botgate:
	cd botgate && golangci-lint run

lint-hbots:
	cd hbots && golangci-lint run

lint-contract:
	cd contract && golangci-lint run

lint-subsystems:
	@for module in $(SUBSYSTEMS); do \
		(cd $$module && golangci-lint run) || exit 1; \
	done

lint-depguard:
	cd tools/depguard && golangci-lint run

validate:
	cd hbots && go run ./cmd/hbots validate -c internal/server/workspace/templates

check: lint test validate build

sync:
	go work sync
	go mod download

clean:
	rm -rf "$(BIN_DIR)" botgate/bin hbots/bin
