.PHONY: build test bench-tui gallery demo proto-gen proto-check eval-offline eval-bench install-agent uninstall-agent install-cli uninstall-cli

BINDIR ?= $(HOME)/.local/bin

# Go workspace mode (go.work) forbids -mod=mod; downgrade only that flag to -mod=readonly.
RAW_GOFLAGS := $(shell go env GOFLAGS)
ifneq (,$(filter -mod=mod,$(RAW_GOFLAGS)))
export GOFLAGS := $(patsubst -mod=mod,-mod=readonly,$(RAW_GOFLAGS))
endif

build:
	CGO_ENABLED=0 go build -o build/cobod ./cmd/cobod
	CGO_ENABLED=0 go build -o build/cobo ./cmd/cobo
	CGO_ENABLED=0 go build -o build/cobo-eval ./cmd/cobo-eval
	CGO_ENABLED=0 go build -o build/cobo-tui ./cmd/cobo-tui

proto-gen:
	go run ./cmd/proto-gen

proto-check:
	go run ./cmd/proto-gen -check

eval-offline:
	go run ./cmd/cobo-eval run --suite offline --fail-on-fail

eval-bench:
	go run ./cmd/cobo-eval run --suite benchmark --oracle --concurrency 4 --fail-on-fail

test:
	go test -race ./... ./pkg/tui/...

bench-tui:
	go test -run='^$$' -bench=. -benchmem ./internal/cobotui ./pkg/tui/render ./pkg/tui/markdown ./pkg/tui/diffview ./pkg/tui/widget ./pkg/tui/agentkit

gallery: build
	./build/cobo-tui --gallery

demo: build
	node scripts/demo.mjs

install-agent: build
	sh scripts/launch-agent.sh install "$(CURDIR)/build/cobod"

uninstall-agent:
	sh scripts/launch-agent.sh uninstall

install-cli:
	sh scripts/install-cli.sh install "$(BINDIR)"

uninstall-cli:
	sh scripts/install-cli.sh uninstall "$(BINDIR)"
