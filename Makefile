.PHONY: build test bench-tui demo proto-gen proto-check eval-offline eval-bench install-agent uninstall-agent install-cli uninstall-cli

BINDIR ?= $(HOME)/.local/bin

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
	go test -race ./...

bench-tui:
	go test -run='^$$' -bench=. -benchmem ./pkg/tui/render ./pkg/tui/markdown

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
