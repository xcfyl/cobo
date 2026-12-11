package protocolgen

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/xcfyl/cobo/internal/httpapi"
)

func TestOpenAPIAndTypeScriptDriftDetection(t *testing.T) {
	schema, err := BuildOpenAPI()
	if err != nil {
		t.Fatalf("BuildOpenAPI: %v", err)
	}
	ts, err := GenerateTypeScript(schema)
	if err != nil {
		t.Fatalf("GenerateTypeScript: %v", err)
	}
	tsText := string(ts)
	for _, want := range []string{
		"export type Session =",
		"export type MCPServer =",
		"export type ExtensionInfo =",
		"export type SubagentEvent =",
		"worktreeBranch?: string;",
	} {
		if !strings.Contains(tsText, want) {
			t.Fatalf("generated TypeScript missing %q", want)
		}
	}

	// Mutating a field in the schema must immediately produce different TypeScript output.
	var mutated map[string]any
	if err := json.Unmarshal(schema, &mutated); err != nil {
		t.Fatal(err)
	}
	schemas := mutated["components"].(map[string]any)["schemas"].(map[string]any)
	sessionProps := schemas["Session"].(map[string]any)["properties"].(map[string]any)
	sessionProps["driftProbeField"] = map[string]any{"type": "string"}
	mutatedJSON, _ := json.Marshal(mutated)
	mutatedTS, err := GenerateTypeScript(mutatedJSON)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(ts, mutatedTS) || !strings.Contains(string(mutatedTS), "driftProbeField?: string;") {
		t.Fatal("mutated schema did not propagate into generated TypeScript types")
	}
}

func TestServerOpenAPIRouteParity(t *testing.T) {
	raw, err := BuildOpenAPI()
	if err != nil {
		t.Fatalf("BuildOpenAPI: %v", err)
	}
	var doc struct {
		Paths map[string]map[string]any `json:"paths"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("unmarshal OpenAPI: %v", err)
	}
	openapiSet := make(map[string]bool)
	for path, methods := range doc.Paths {
		for method := range methods {
			openapiSet[strings.ToUpper(method)+" "+path] = true
		}
	}
	serverSet := make(map[string]bool)
	for _, r := range httpapi.RegisteredRoutes() {
		key := strings.ToUpper(r.Method) + " " + r.Path
		serverSet[key] = true
		if !openapiSet[key] {
			t.Errorf("route registered in httpapi missing from OpenAPI: %s", key)
		}
	}
	for key := range openapiSet {
		if !serverSet[key] {
			t.Errorf("route declared in OpenAPI missing from httpapi: %s", key)
		}
	}
}
