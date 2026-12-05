package exporter

import "strings"

type Formatter interface{ Format(rows []string) string }

type CSVFormatter struct{}
func (CSVFormatter) Format(rows []string) string { return strings.Join(rows, ",") }

type JSONFormatter struct{}
func (JSONFormatter) Format(rows []string) string { return "[" + strings.Join(rows, ",") + "]" }

func ExportReport(format string, rows []string) string {
	var f Formatter
	switch format {
	case "json":
		f = JSONFormatter{}
	case "csv":
		f = CSVFormatter{}
	}
	return f.Format(rows)
}
