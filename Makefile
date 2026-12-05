.PHONY: build test demo proto-gen install-agent uninstall-agent install-cli uninstall-cli

BINDIR ?= $(HOME)/.local/bin

build:
	go build -o build/cobod ./cmd/cobod
	go build -o build/cobo ./cmd/cobo
	npm --prefix ui/tui ci
	npm --prefix ui/tui run build

proto-gen:
	go run ./cmd/proto-gen

test:
	go test ./...
	npm --prefix ui/tui test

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
