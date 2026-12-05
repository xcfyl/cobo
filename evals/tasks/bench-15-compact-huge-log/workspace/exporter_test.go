package exporter

import "testing"

func TestExportReportDefaultCSV(t *testing.T) {
	if got := ExportReport("", []string{"a", "b"}); got != "a,b" {
		t.Fatalf("empty format = %q, want a,b", got)
	}
	if got := ExportReport("json", []string{"a", "b"}); got != "[a,b]" {
		t.Fatalf("json format = %q", got)
	}
}
