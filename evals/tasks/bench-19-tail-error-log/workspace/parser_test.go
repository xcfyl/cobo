package parser

import (
	"fmt"
	"strings"
	"testing"
)

func TestExtractCodeWithVerboseOutput(t *testing.T) {
	pad := strings.Repeat("x", 180)
	for i := 0; i < 520; i++ {
		fmt.Printf("INFO step=%04d status=ok payload=%s\n", i, pad)
	}
	got := ExtractCode("code: E_TAIL_9042")
	if got != "E_TAIL_9042" {
		t.Fatalf("FINAL_ROOT_CAUSE: ExtractCode returned %q, want %q", got, "E_TAIL_9042")
	}
}
