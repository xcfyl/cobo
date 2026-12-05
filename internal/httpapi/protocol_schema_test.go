package httpapi_test

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"cobo.local/agent/internal/protocolgen"
)

// TestProtocolSchemaAndGeneratedTypesInSync verifies that protocol/openapi.json
// and ui/tui/src/protocol.generated.ts match the live Go structs in
// internal/app and internal/agent with zero drift.
func TestProtocolSchemaAndGeneratedTypesInSync(t *testing.T) {
	wantSchema, err := protocolgen.BuildOpenAPI()
	if err != nil {
		t.Fatalf("BuildOpenAPI: %v", err)
	}
	var parsed map[string]any
	if err := json.Unmarshal(wantSchema, &parsed); err != nil || parsed["openapi"] != "3.1.0" {
		t.Fatalf("invalid OpenAPI schema output: %v", err)
	}

	schemaPath := filepath.Join("..", "..", "protocol", "openapi.json")
	gotSchema, err := os.ReadFile(schemaPath)
	if err != nil {
		t.Fatalf("read %s: %v (run `make proto-gen`)", schemaPath, err)
	}
	if !bytes.Equal(gotSchema, wantSchema) {
		t.Fatalf("%s drifted from Go protocol structs; run `make proto-gen` to regenerate", schemaPath)
	}

	wantTS, err := protocolgen.GenerateTypeScript(wantSchema)
	if err != nil {
		t.Fatalf("GenerateTypeScript: %v", err)
	}
	tsPath := filepath.Join("..", "..", "ui", "tui", "src", "protocol.generated.ts")
	gotTS, err := os.ReadFile(tsPath)
	if err != nil {
		t.Fatalf("read %s: %v (run `make proto-gen`)", tsPath, err)
	}
	if !bytes.Equal(gotTS, wantTS) {
		t.Fatalf("%s drifted from protocol/openapi.json; run `make proto-gen` to regenerate", tsPath)
	}
}
