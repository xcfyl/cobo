package main

import (
	"bytes"
	"flag"
	"fmt"
	"os"
	"path/filepath"

	"cobo.local/agent/internal/protocolgen"
)

func main() {
	check := flag.Bool("check", false, "Verify generated files match current Go structs without modifying them")
	root := flag.String("root", ".", "Repository root directory")
	flag.Parse()

	schemaBytes, err := protocolgen.BuildOpenAPI()
	if err != nil {
		fmt.Fprintf(os.Stderr, "build openapi schema: %v\n", err)
		os.Exit(1)
	}
	tsBytes, err := protocolgen.GenerateTypeScript(schemaBytes)
	if err != nil {
		fmt.Fprintf(os.Stderr, "generate typescript types: %v\n", err)
		os.Exit(1)
	}

	schemaPath := filepath.Join(*root, "protocol", "openapi.json")
	tsPath := filepath.Join(*root, "ui", "tui", "src", "protocol.generated.ts")

	if *check {
		drift := false
		if existing, err := os.ReadFile(schemaPath); err != nil || !bytes.Equal(existing, schemaBytes) {
			fmt.Fprintf(os.Stderr, "drift detected: %s is out of sync (run `make proto-gen`)\n", schemaPath)
			drift = true
		}
		if existing, err := os.ReadFile(tsPath); err != nil || !bytes.Equal(existing, tsBytes) {
			fmt.Fprintf(os.Stderr, "drift detected: %s is out of sync (run `make proto-gen`)\n", tsPath)
			drift = true
		}
		if drift {
			os.Exit(1)
		}
		fmt.Println("protocol schema and generated TypeScript types are in sync")
		return
	}

	if err := os.MkdirAll(filepath.Dir(schemaPath), 0755); err != nil {
		fmt.Fprintf(os.Stderr, "mkdir %s: %v\n", filepath.Dir(schemaPath), err)
		os.Exit(1)
	}
	if err := os.WriteFile(schemaPath, schemaBytes, 0644); err != nil {
		fmt.Fprintf(os.Stderr, "write %s: %v\n", schemaPath, err)
		os.Exit(1)
	}
	if err := os.WriteFile(tsPath, tsBytes, 0644); err != nil {
		fmt.Fprintf(os.Stderr, "write %s: %v\n", tsPath, err)
		os.Exit(1)
	}
	fmt.Printf("generated %s (%d bytes) and %s (%d bytes)\n", schemaPath, len(schemaBytes), tsPath, len(tsBytes))
}
