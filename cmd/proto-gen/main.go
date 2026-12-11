package main

import (
	"bytes"
	"flag"
	"fmt"
	"os"
	"path/filepath"

	"github.com/xcfyl/cobo/internal/protocolgen"
)

func main() {
	check := flag.Bool("check", false, "Verify generated OpenAPI schema matches current Go structs without modifying it")
	root := flag.String("root", ".", "Repository root directory")
	flag.Parse()

	schemaBytes, err := protocolgen.BuildOpenAPI()
	if err != nil {
		fmt.Fprintf(os.Stderr, "build openapi schema: %v\n", err)
		os.Exit(1)
	}

	schemaPath := filepath.Join(*root, "protocol", "openapi.json")

	if *check {
		if existing, err := os.ReadFile(schemaPath); err != nil || !bytes.Equal(existing, schemaBytes) {
			fmt.Fprintf(os.Stderr, "drift detected: %s is out of sync (run `make proto-gen`)\n", schemaPath)
			os.Exit(1)
		}
		fmt.Println("protocol OpenAPI schema is in sync")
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
	fmt.Printf("generated %s (%d bytes)\n", schemaPath, len(schemaBytes))
}
