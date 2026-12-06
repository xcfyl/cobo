module cobo.local/agent

go 1.25.0

require (
	github.com/mattn/go-sqlite3 v1.14.47
	github.com/modelcontextprotocol/go-sdk v1.6.0
	github.com/rivo/uniseg v0.4.7
	golang.org/x/sys v0.43.0
	golang.org/x/term v0.42.0
	gopkg.in/yaml.v3 v3.0.1
)

require (
	github.com/google/jsonschema-go v0.4.3 // indirect
	github.com/segmentio/asm v1.1.3 // indirect
	github.com/segmentio/encoding v0.5.4 // indirect
	github.com/yosida95/uritemplate/v3 v3.0.2 // indirect
	golang.org/x/oauth2 v0.35.0 // indirect
)

ignore (
	./evals
	./ui
)
