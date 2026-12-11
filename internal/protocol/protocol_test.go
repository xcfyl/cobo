package protocol

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestSchemaHashMatchesOpenAPI(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "protocol", "openapi.json"))
	if err != nil {
		t.Fatalf("read openapi.json: %v", err)
	}
	sum := sha256.Sum256(raw)
	want := hex.EncodeToString(sum[:])[:12]
	if SchemaHash != want {
		t.Fatalf("SchemaHash=%q out of sync with protocol/openapi.json (%q); run `make proto-gen`", SchemaHash, want)
	}
}

func TestCheckResponseDirectionsAndHeaders(t *testing.T) {
	// 1. Exact match -> compatible (even on 404 business error).
	h := make(http.Header)
	SetHeaders(h, "0.1.17")
	if mm := CheckResponse(http.StatusOK, h, "0.1.17"); mm != nil {
		t.Fatalf("expected compatible 200, got %+v", mm)
	}
	if mm := CheckResponse(http.StatusNotFound, h, "0.1.17"); mm != nil {
		t.Fatalf("expected compatible 404 with matching headers, got %+v", mm)
	}

	// 2. Older server protocol generation -> MismatchServerOutdated (even on 404).
	hOld := make(http.Header)
	hOld.Set(HeaderProtocol, strconv.Itoa(Version-1))
	hOld.Set(HeaderSchema, "oldschema123")
	hOld.Set(HeaderVersion, "0.1.15")
	mm := CheckResponse(http.StatusNotFound, hOld, "0.1.17")
	if mm == nil || mm.Kind != MismatchServerOutdated {
		t.Fatalf("expected MismatchServerOutdated, got %+v", mm)
	}
	if !strings.Contains(mm.SummaryLoc(false), "cobod") || !strings.Contains(mm.SummaryLoc(true), "重启 cobod") {
		t.Fatalf("unexpected outdated-server summaries: en=%q zh=%q", mm.SummaryLoc(false), mm.SummaryLoc(true))
	}

	// 3. Newer server protocol generation -> MismatchClientOutdated.
	hNew := make(http.Header)
	hNew.Set(HeaderProtocol, strconv.Itoa(Version+1))
	hNew.Set(HeaderSchema, "newschema456")
	hNew.Set(HeaderVersion, "0.2.0")
	mm = CheckResponse(http.StatusOK, hNew, "0.1.17")
	if mm == nil || mm.Kind != MismatchClientOutdated {
		t.Fatalf("expected MismatchClientOutdated, got %+v", mm)
	}
	if !strings.Contains(mm.SummaryLoc(false), "upgrade cobo") || !strings.Contains(mm.SummaryLoc(true), "客户端版本过旧") {
		t.Fatalf("unexpected outdated-client summaries: en=%q zh=%q", mm.SummaryLoc(false), mm.SummaryLoc(true))
	}

	// 4. Same protocol generation but different OpenAPI schema fingerprint -> semver breaks tie.
	hDiffOlder := make(http.Header)
	hDiffOlder.Set(HeaderProtocol, strconv.Itoa(Version))
	hDiffOlder.Set(HeaderSchema, "aaaaaaaaaaaa")
	hDiffOlder.Set(HeaderVersion, "0.1.16")
	if mm := CheckResponse(http.StatusOK, hDiffOlder, "0.1.17"); mm == nil || mm.Kind != MismatchServerOutdated {
		t.Fatalf("expected MismatchServerOutdated via semver tiebreak, got %+v", mm)
	}

	hDiffNewer := make(http.Header)
	hDiffNewer.Set(HeaderProtocol, strconv.Itoa(Version))
	hDiffNewer.Set(HeaderSchema, "bbbbbbbbbbbb")
	hDiffNewer.Set(HeaderVersion, "0.1.18")
	if mm := CheckResponse(http.StatusOK, hDiffNewer, "0.1.17"); mm == nil || mm.Kind != MismatchClientOutdated {
		t.Fatalf("expected MismatchClientOutdated via semver tiebreak, got %+v", mm)
	}

	// 5. Dev builds with different schema hashes -> MismatchDevSchema.
	hDiffDev := make(http.Header)
	hDiffDev.Set(HeaderProtocol, strconv.Itoa(Version))
	hDiffDev.Set(HeaderSchema, "cccccccccccc")
	hDiffDev.Set(HeaderVersion, "dev")
	if mm := CheckResponse(http.StatusOK, hDiffDev, "dev"); mm == nil || mm.Kind != MismatchDevSchema {
		t.Fatalf("expected MismatchDevSchema, got %+v", mm)
	}

	// 6. Legacy server with no headers returning plain-text 404 -> MismatchLegacyServer.
	hLegacy404 := make(http.Header)
	hLegacy404.Set("Content-Type", "text/plain; charset=utf-8")
	if mm := CheckResponse(http.StatusNotFound, hLegacy404, "0.1.17"); mm == nil || mm.Kind != MismatchLegacyServer {
		t.Fatalf("expected MismatchLegacyServer, got %+v", mm)
	}

	// 7. JSON 404 or 200 test stub with no headers -> compatible (no false positive).
	hJSON404 := make(http.Header)
	hJSON404.Set("Content-Type", "application/json")
	if mm := CheckResponse(http.StatusNotFound, hJSON404, "0.1.17"); mm != nil {
		t.Fatalf("expected nil for headerless JSON 404 stub, got %+v", mm)
	}
	if mm := CheckResponse(http.StatusOK, make(http.Header), "0.1.17"); mm != nil {
		t.Fatalf("expected nil for headerless 200 stub, got %+v", mm)
	}
}
