package localtool

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"sort"
	"strconv"
	"strings"
)

// schemaNode is a compact parsed view of a JSON Schema object used for
// schema-guided argument normalization and coercion.
type schemaNode struct {
	Type       string                 `json:"type"`
	Properties map[string]*schemaNode `json:"properties"`
	Required   []string               `json:"required"`
	Items      *schemaNode            `json:"items"`
}

func parseSchemaNode(raw json.RawMessage) *schemaNode {
	if len(raw) == 0 {
		return nil
	}
	var node schemaNode
	if err := json.Unmarshal(raw, &node); err != nil {
		return nil
	}
	return &node
}

// argNormSpec declares unambiguous alias maps per nested scope ("" for root,
// "edits" for items of edits[], "files" for items of files[], "files.hunks" for
// items of files[].hunks[]), optional unadvertised backward-compatible top-level
// properties, and safety-sensitive keys that must never be silently stripped.
type argNormSpec struct {
	Aliases      map[string]map[string]string
	CompatSchema map[string]*schemaNode
	RejectKeys   map[string]string
}

func normalizeArgsRaw(raw json.RawMessage, root *schemaNode, spec argNormSpec, stripUnknown bool) ([]byte, []string, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var decoded any
	if err := dec.Decode(&decoded); err != nil {
		return nil, nil, err
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, nil, errors.New("unexpected trailing content after JSON object")
	}
	obj, ok := decoded.(map[string]any)
	if !ok || obj == nil {
		return nil, nil, errors.New("expected a JSON object")
	}
	var unknown []string
	if err := normalizeObject(obj, root, "", spec, stripUnknown, &unknown); err != nil {
		return nil, unknown, err
	}
	sort.Strings(unknown)
	out, err := json.Marshal(obj)
	if err != nil {
		return nil, unknown, err
	}
	return out, unknown, nil
}

func normalizeObject(obj map[string]any, node *schemaNode, scope string, spec argNormSpec, stripUnknown bool, unknown *[]string) error {
	if scope == "" && stripUnknown && len(spec.RejectKeys) > 0 {
		for _, k := range sortedMapKeys(obj) {
			msg, bad := spec.RejectKeys[k]
			if !bad {
				continue
			}
			if isTruthyOrNonEmpty(obj[k]) {
				return errors.New(msg)
			}
		}
	}

	if scopeAliases := spec.Aliases[scope]; len(scopeAliases) > 0 {
		for _, k := range sortedMapKeys(obj) {
			canon, ok := scopeAliases[k]
			if !ok || canon == k {
				continue
			}
			if existing, exists := obj[canon]; !exists || existing == nil {
				obj[canon] = obj[k]
			}
			delete(obj, k)
		}
	}

	if node == nil || len(node.Properties) == 0 {
		return nil
	}

	req := make(map[string]bool, len(node.Required))
	for _, r := range node.Required {
		req[r] = true
	}

	for _, k := range sortedMapKeys(obj) {
		prop := node.Properties[k]
		if prop == nil && scope == "" && len(spec.CompatSchema) > 0 {
			prop = spec.CompatSchema[k]
		}
		if prop == nil {
			if stripUnknown {
				if scope == "" {
					*unknown = append(*unknown, k)
				} else {
					*unknown = append(*unknown, scope+"."+k)
				}
				delete(obj, k)
			}
			continue
		}
		val := obj[k]
		if val == nil {
			if !req[k] {
				delete(obj, k)
			}
			continue
		}
		coerced, err := coerceValue(val, prop, childScope(scope, k), spec, stripUnknown, unknown)
		if err != nil {
			return err
		}
		obj[k] = coerced
	}
	return nil
}

func coerceValue(val any, schema *schemaNode, scope string, spec argNormSpec, stripUnknown bool, unknown *[]string) (any, error) {
	if schema == nil || val == nil {
		return val, nil
	}
	switch schema.Type {
	case "integer":
		switch v := val.(type) {
		case json.Number:
			s := strings.TrimSpace(v.String())
			if strings.ContainsAny(s, ".eE") {
				if f, err := strconv.ParseFloat(s, 64); err == nil && !math.IsNaN(f) && !math.IsInf(f, 0) && math.Trunc(f) == f {
					return json.Number(strconv.FormatInt(int64(f), 10)), nil
				}
			}
		case string:
			s := strings.TrimSpace(v)
			if n, err := strconv.ParseInt(s, 10, 64); err == nil {
				return json.Number(strconv.FormatInt(n, 10)), nil
			}
			if f, err := strconv.ParseFloat(s, 64); err == nil && !math.IsNaN(f) && !math.IsInf(f, 0) && math.Trunc(f) == f {
				return json.Number(strconv.FormatInt(int64(f), 10)), nil
			}
		}
	case "number":
		if s, ok := val.(string); ok {
			trimmed := strings.TrimSpace(s)
			if f, err := strconv.ParseFloat(trimmed, 64); err == nil && !math.IsNaN(f) && !math.IsInf(f, 0) {
				return json.Number(trimmed), nil
			}
		}
	case "boolean":
		if s, ok := val.(string); ok {
			switch strings.ToLower(strings.TrimSpace(s)) {
			case "true", "1", "yes":
				return true, nil
			case "false", "0", "no":
				return false, nil
			}
		}
	case "array":
		if s, ok := val.(string); ok {
			trimmed := strings.TrimSpace(s)
			if len(trimmed) > 0 && (trimmed[0] == '[' || trimmed[0] == '{') && json.Valid([]byte(trimmed)) {
				dec := json.NewDecoder(strings.NewReader(trimmed))
				dec.UseNumber()
				var parsed any
				if dec.Decode(&parsed) == nil {
					val = parsed
				}
			}
		}
		if m, ok := val.(map[string]any); ok && schema.Items != nil && schema.Items.Type == "object" {
			val = []any{m}
		}
		if arr, ok := val.([]any); ok && schema.Items != nil {
			for i, elem := range arr {
				coerced, err := coerceValue(elem, schema.Items, scope, spec, stripUnknown, unknown)
				if err != nil {
					return nil, err
				}
				arr[i] = coerced
			}
			return arr, nil
		}
	case "object":
		if s, ok := val.(string); ok {
			trimmed := strings.TrimSpace(s)
			if len(trimmed) > 0 && trimmed[0] == '{' && json.Valid([]byte(trimmed)) {
				dec := json.NewDecoder(strings.NewReader(trimmed))
				dec.UseNumber()
				var parsed map[string]any
				if dec.Decode(&parsed) == nil && parsed != nil {
					val = parsed
				}
			}
		}
		if m, ok := val.(map[string]any); ok {
			if err := normalizeObject(m, schema, scope, spec, stripUnknown, unknown); err != nil {
				return nil, err
			}
			return m, nil
		}
	}
	return val, nil
}

func isTruthyOrNonEmpty(v any) bool {
	if v == nil {
		return false
	}
	switch x := v.(type) {
	case bool:
		return x
	case string:
		s := strings.ToLower(strings.TrimSpace(x))
		return s != "" && s != "false" && s != "0" && s != "no"
	case json.Number:
		f, err := x.Float64()
		return err != nil || f != 0
	default:
		return true
	}
}

func sortedMapKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func childScope(parent, key string) string {
	if parent == "" {
		return key
	}
	return parent + "." + key
}

func appendUnknownArgsNote(text string, unknown []string) string {
	if len(unknown) == 0 {
		return text
	}
	note := "[note] Ignored unknown parameter(s): " + strings.Join(unknown, ", ")
	if strings.TrimSpace(text) == "" {
		return note
	}
	return text + "\n\n" + note
}

func schemaValidParamsList(root *schemaNode) string {
	if root == nil || len(root.Properties) == 0 {
		return ""
	}
	req := make(map[string]bool, len(root.Required))
	for _, r := range root.Required {
		req[r] = true
	}
	names := make([]string, 0, len(root.Properties))
	for k := range root.Properties {
		names = append(names, k)
	}
	sort.Strings(names)
	for i, k := range names {
		if req[k] {
			names[i] = k + " (required)"
		}
	}
	return strings.Join(names, ", ")
}

func formatArgError(err error, unknown []string, root *schemaNode, hint string) error {
	if err == nil {
		return nil
	}
	var b strings.Builder
	fmt.Fprintf(&b, "arguments: %s", err.Error())
	if len(unknown) > 0 {
		fmt.Fprintf(&b, " (unknown field(s): %s)", strings.Join(unknown, ", "))
	}
	if hint != "" {
		fmt.Fprintf(&b, ". %s", hint)
	} else if params := schemaValidParamsList(root); params != "" {
		fmt.Fprintf(&b, ". Valid parameters: %s.", params)
	}
	return errors.New(b.String())
}

var (
	readFileNormSpec = argNormSpec{
		Aliases: map[string]map[string]string{
			"": {
				"file_path":  "path",
				"filePath":   "path",
				"filename":   "path",
				"file":       "path",
				"start_line": "start",
				"startLine":  "start",
				"offset":     "start",
				"from_line":  "start",
				"fromLine":   "start",
				"end_line":   "end",
				"endLine":    "end",
				"to_line":    "end",
				"toLine":     "end",
				"max_lines":  "limit",
				"maxLines":   "limit",
				"num_lines":  "limit",
				"numLines":   "limit",
			},
		},
	}

	writeFileNormSpec = argNormSpec{
		Aliases: map[string]map[string]string{
			"": {
				"file_path":  "path",
				"filePath":   "path",
				"filename":   "path",
				"file":       "path",
				"contents":   "content",
				"text":       "content",
				"new":        "content",
				"new_string": "content",
				"newString":  "content",
				"body":       "content",
			},
		},
		RejectKeys: map[string]string{
			"append":     `unsupported parameter "append": write_file always writes the complete file; use edit_file to modify part of an existing file`,
			"dry_run":    `unsupported parameter "dry_run": write_file writes directly to disk`,
			"dryRun":     `unsupported parameter "dryRun": write_file writes directly to disk`,
			"check_only": `unsupported parameter "check_only": write_file writes directly to disk`,
			"checkOnly":  `unsupported parameter "checkOnly": write_file writes directly to disk`,
		},
	}

	editFileNormSpec = argNormSpec{
		Aliases: map[string]map[string]string{
			"": {
				"file_path":    "path",
				"filePath":     "path",
				"filename":     "path",
				"file":         "path",
				"old_string":   "old",
				"oldString":    "old",
				"old_text":     "old",
				"oldText":      "old",
				"search":       "old",
				"target":       "old",
				"new_string":   "new",
				"newString":    "new",
				"new_text":     "new",
				"newText":      "new",
				"replacement":  "new",
				"content":      "new",
				"contents":     "new",
				"replace_all":  "replaceAll",
				"changes":      "edits",
				"hunks":        "edits",
				"replacements": "edits",
			},
			"edits": {
				"old_string":  "old",
				"oldString":   "old",
				"old_text":    "old",
				"oldText":     "old",
				"search":      "old",
				"target":      "old",
				"new_string":  "new",
				"newString":   "new",
				"new_text":    "new",
				"newText":     "new",
				"replacement": "new",
			},
		},
		CompatSchema: map[string]*schemaNode{
			"create":    {Type: "boolean"},
			"overwrite": {Type: "boolean"},
		},
		RejectKeys: map[string]string{
			"dry_run":    `unsupported parameter "dry_run": edit_file applies edits directly; inspect with read_file or git_diff instead`,
			"dryRun":     `unsupported parameter "dryRun": edit_file applies edits directly; inspect with read_file or git_diff instead`,
			"check_only": `unsupported parameter "check_only": edit_file applies edits directly`,
			"checkOnly":  `unsupported parameter "checkOnly": edit_file applies edits directly`,
			"delete":     `unsupported parameter "delete": edit_file modifies file text; use shell rm or apply_patch to delete a file`,
			"remove":     `unsupported parameter "remove": edit_file modifies file text; use shell rm or apply_patch to delete a file`,
		},
	}

	applyPatchNormSpec = argNormSpec{
		Aliases: map[string]map[string]string{
			"": {
				"diff":    "patch",
				"unified": "patch",
				"input":   "patch",
			},
			"files": {
				"file_path": "path",
				"filePath":  "path",
				"filename":  "path",
				"rename_to": "renameTo",
				"new_path":  "renameTo",
				"move_to":   "renameTo",
				"contents":  "content",
				"edits":     "hunks",
				"changes":   "hunks",
			},
			"files.hunks": {
				"old_string": "old",
				"oldString":  "old",
				"old_text":   "old",
				"oldText":    "old",
				"new_string": "new",
				"newString":  "new",
				"new_text":   "new",
				"newText":    "new",
			},
		},
		RejectKeys: map[string]string{
			"dry_run":    `unsupported parameter "dry_run": apply_patch applies patches directly`,
			"dryRun":     `unsupported parameter "dryRun": apply_patch applies patches directly`,
			"check_only": `unsupported parameter "check_only": apply_patch applies patches directly`,
			"checkOnly":  `unsupported parameter "checkOnly": apply_patch applies patches directly`,
		},
	}

	globNormSpec = argNormSpec{
		Aliases: map[string]map[string]string{
			"": {
				"dir":         "path",
				"directory":   "path",
				"base_path":   "path",
				"basePath":    "path",
				"max_results": "maxResults",
				"sort":        "order",
				"sort_by":     "order",
				"sortBy":      "order",
			},
		},
	}

	searchNormSpec = argNormSpec{
		Aliases: map[string]map[string]string{
			"": {
				"query":            "pattern",
				"regex":            "pattern",
				"dir":              "path",
				"directory":        "path",
				"file_path":        "path",
				"filePath":         "path",
				"file_glob":        "glob",
				"fileGlob":         "glob",
				"include":          "glob",
				"file_type":        "type",
				"fileType":         "type",
				"context_lines":    "context",
				"contextLines":     "context",
				"case_insensitive": "caseInsensitive",
				"ignore_case":      "caseInsensitive",
				"ignoreCase":       "caseInsensitive",
				"fixed_strings":    "fixedStrings",
				"literal":          "fixedStrings",
				"output_mode":      "outputMode",
				"max_results":      "limit",
				"maxResults":       "limit",
			},
		},
	}

	listFilesNormSpec = argNormSpec{
		Aliases: map[string]map[string]string{
			"": {
				"dir":       "path",
				"directory": "path",
				"max_depth": "depth",
				"maxDepth":  "depth",
			},
		},
	}

	shellNormSpec = argNormSpec{
		Aliases: map[string]map[string]string{
			"": {
				"cmd":             "command",
				"workdir":         "cwd",
				"working_dir":     "cwd",
				"workingDir":      "cwd",
				"dir":             "cwd",
				"directory":       "cwd",
				"timeout":         "timeoutSeconds",
				"timeout_seconds": "timeoutSeconds",
				"timeout_sec":     "timeoutSeconds",
				"timeoutSec":      "timeoutSeconds",
				"desc":            "description",
				"summary":         "description",
			},
		},
		RejectKeys: map[string]string{
			"background":        `unsupported parameter "background": shell runs synchronously; use start_terminal for background or interactive processes`,
			"run_in_background": `unsupported parameter "run_in_background": shell runs synchronously; use start_terminal for background or interactive processes`,
			"runInBackground":   `unsupported parameter "runInBackground": shell runs synchronously; use start_terminal for background or interactive processes`,
		},
	}

	lspNormSpec = argNormSpec{
		Aliases: map[string]map[string]string{
			"": {
				"file_path":           "path",
				"filePath":            "path",
				"file":                "path",
				"column":              "col",
				"character":           "col",
				"char":                "col",
				"include_declaration": "includeDeclaration",
			},
		},
	}
)
