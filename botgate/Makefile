APP_NAME := botgate
BIN_DIR := bin
BINARY := $(BIN_DIR)/$(APP_NAME)
CMD := ./cmd/$(APP_NAME)

.PHONY: build run lint test clean

build:
	go build -o $(BINARY) $(CMD)

run:
	go run $(CMD)

lint:
	golangci-lint run

test:
	go test ./...

clean:
	rm -rf $(BIN_DIR)
