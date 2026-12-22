BIN_DIR := $(CURDIR)/.bin
HBOTS_BIN := $(BIN_DIR)/hbots

.PHONY: all build build-hbots \
	test test-botgate test-hbots \
	lint lint-botgate lint-hbots \
	validate check sync clean

all: build

build: build-hbots

build-hbots:
	@mkdir -p "$(BIN_DIR)"
	cd hbots && go build -o "$(HBOTS_BIN)" ./cmd/hbots

test: test-botgate test-hbots

test-botgate:
	cd botgate && go test ./...

test-hbots:
	cd hbots && go test ./...

lint: lint-botgate lint-hbots

lint-botgate:
	cd botgate && golangci-lint run

lint-hbots:
	cd hbots && golangci-lint run

validate:
	cd hbots && go run ./cmd/hbots validate -c internal/server/workspace/templates

check: lint test validate build

sync:
	go work sync
	go mod download

clean:
	rm -rf "$(BIN_DIR)" botgate/bin hbots/bin
