BIN_DIR := bin
SERVER  := $(BIN_DIR)/video-understand
CHECKER := $(BIN_DIR)/check-feed

.PHONY: all build server checker run clean tidy

all: build

build: server checker

server:
	@mkdir -p $(BIN_DIR)
	go build -o $(SERVER) ./cmd/server

checker:
	@mkdir -p $(BIN_DIR)
	go build -o $(CHECKER) ./cmd/check-feed

run: server
	VU_API_KEY=$${VU_API_KEY:-devkey} \
	GOOGLE_API_KEY=$${GOOGLE_API_KEY} \
	$(SERVER) -config configs/server.yaml -feeds configs/feeds.yaml

# Quick PoC: analyze all .ts files in a directory.
# Usage: make poc-check DIR=/path/to/clips FEED=camera_front_door
poc-check: checker
	VU_API_KEY=$${VU_API_KEY:-devkey} \
	$(CHECKER) \
		-server http://localhost:8080 \
		-key $${VU_API_KEY:-devkey} \
		-feed $${FEED:-test} \
		-v \
		$${DIR:-.}

tidy:
	go mod tidy

clean:
	rm -rf $(BIN_DIR)
