BIN_DIR := $(CURDIR)/.bin
BOTGATE_BIN := $(BIN_DIR)/botgate
HBOTS_BIN := $(BIN_DIR)/hbots

.PHONY: all build build-botgate build-hbots \
	test test-botgate test-hbots \
	lint lint-botgate lint-hbots \
	validate check sync clean

all: build

build: build-botgate build-hbots

build-botgate:
	@mkdir -p "$(BIN_DIR)"
	cd botgate && go build -o "$(BOTGATE_BIN)" ./cmd/botgate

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
	cd botgate && go run ./cmd/botgate validate -c host/workspace

check: lint test validate build

sync:
	go work sync
	go mod download

clean:
	rm -rf "$(BIN_DIR)" botgate/bin hbots/bin
