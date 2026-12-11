package protocolgen

import (
	"bytes"
	"encoding/json"
	"fmt"
	"reflect"
	"sort"
	"strings"

	"github.com/xcfyl/cobo/internal/agent"
	"github.com/xcfyl/cobo/internal/app"
)

type schemaEntry struct {
	Name string
	Type reflect.Type
}

// Canonical protocol types reflected directly from internal/app and internal/agent
// so Go remains the single source of truth for protocol/openapi.json and TS types.
var canonicalSchemas = []schemaEntry{
	{"Profile", reflect.TypeOf(app.Profile{})},
	{"Probe", reflect.TypeOf(app.Probe{})},
	{"Session", reflect.TypeOf(app.Session{})},
	{"Attachment", reflect.TypeOf(agent.Attachment{})},
	{"Usage", reflect.TypeOf(agent.Usage{})},
	{"RunUsage", reflect.TypeOf(app.RunUsage{})},
	{"Run", reflect.TypeOf(app.Run{})},
	{"Call", reflect.TypeOf(agent.Call{})},
	{"Message", reflect.TypeOf(agent.Entry{})},
	{"OutputChunk", reflect.TypeOf(agent.OutputChunk{})},
	{"Execution", reflect.TypeOf(agent.Execution{})},
	{"ToolOutput", reflect.TypeOf(app.ToolOutput{})},
	{"ToolLog", reflect.TypeOf(app.ToolLog{})},
	{"ToolRecord", reflect.TypeOf(app.ToolRecord{})},
	{"Approval", reflect.TypeOf(app.Approval{})},
	{"ApprovalAnswer", reflect.TypeOf(app.ApprovalAnswer{})},
	{"TodoItem", reflect.TypeOf(app.TodoItem{})},
	{"MessageHit", reflect.TypeOf(app.MessageHit{})},
	{"WorkspaceTrust", reflect.TypeOf(app.WorkspaceTrust{})},
	{"ClearResult", reflect.TypeOf(app.ClearResult{})},
	{"RewindCheckpoint", reflect.TypeOf(app.RewindCheckpoint{})},
	{"RewindStatus", reflect.TypeOf(app.RewindStatus{})},
	{"RewindRequest", reflect.TypeOf(app.RewindRequest{})},
	{"RewindResult", reflect.TypeOf(app.RewindResult{})},
	{"ContextSegment", reflect.TypeOf(app.ContextSegment{})},
	{"ContextBreakdown", reflect.TypeOf(app.ContextBreakdown{})},
	{"SessionCostSummary", reflect.TypeOf(app.SessionCostSummary{})},
	{"CostReport", reflect.TypeOf(app.CostReport{})},
	{"SideAnswer", reflect.TypeOf(app.SideAnswer{})},
	{"AgentRoleInfo", reflect.TypeOf(app.AgentRoleInfo{})},
	{"MemoryEntry", reflect.TypeOf(app.MemoryEntry{})},
	{"MemoryOverview", reflect.TypeOf(app.MemoryOverview{})},
	{"MemorySaveInput", reflect.TypeOf(app.MemorySaveInput{})},
	{"DoctorCheck", reflect.TypeOf(app.DoctorCheck{})},
	{"DoctorReport", reflect.TypeOf(app.DoctorReport{})},
	{"RunInput", reflect.TypeOf(app.RunInput{})},
	{"SubagentEvent", reflect.TypeOf(app.SubagentEvent{})},
	{"SubagentSnapshot", reflect.TypeOf(app.SubagentSnapshot{})},
	{"Partial", reflect.TypeOf(app.Partial{})},
	{"CompactStats", reflect.TypeOf(agent.CompactStats{})},
	{"Compaction", reflect.TypeOf(app.Compaction{})},
	{"Snapshot", reflect.TypeOf(app.Snapshot{})},
	{"Event", reflect.TypeOf(app.Event{})},
	{"MCPOAuth", reflect.TypeOf(app.MCPOAuth{})},
	{"MCPServer", reflect.TypeOf(app.MCPServer{})},
	{"MCPServerStatus", reflect.TypeOf(app.MCPServerStatus{})},
	{"MCPResource", reflect.TypeOf(app.MCPResource{})},
	{"MCPResourceTemplate", reflect.TypeOf(app.MCPResourceTemplate{})},
	{"MCPResourceList", reflect.TypeOf(app.MCPResourceList{})},
	{"MCPResourceContent", reflect.TypeOf(app.MCPResourceContent{})},
	{"MCPPromptArgument", reflect.TypeOf(app.MCPPromptArgument{})},
	{"MCPPrompt", reflect.TypeOf(app.MCPPrompt{})},
	{"MCPPromptList", reflect.TypeOf(app.MCPPromptList{})},
	{"ExpandedMCPPrompt", reflect.TypeOf(app.ExpandedMCPPrompt{})},
	{"MCPOAuthStart", reflect.TypeOf(app.MCPOAuthStart{})},
	{"MCPOAuthStatus", reflect.TypeOf(app.MCPOAuthStatus{})},
	{"ExtensionCommand", reflect.TypeOf(app.ExtensionCommand{})},
	{"ExtensionInfo", reflect.TypeOf(app.ExtensionInfo{})},
	{"SkillInfo", reflect.TypeOf(app.SkillInfo{})},
	{"ExpandedSkill", reflect.TypeOf(app.ExpandedSkill{})},
	{"ReloadResult", reflect.TypeOf(app.ReloadResult{})},
	{"Trigger", reflect.TypeOf(app.Trigger{})},
	{"TriggerInput", reflect.TypeOf(app.TriggerInput{})},
	{"TriggerPatch", reflect.TypeOf(app.TriggerPatch{})},
	{"TriggerRunResult", reflect.TypeOf(app.TriggerRunResult{})},
}

var (
	rawMessageType = reflect.TypeOf(json.RawMessage{})
	outputStreamT  = reflect.TypeOf(agent.OutputStream(""))
)

func typeNameLookup() map[reflect.Type]string {
	m := make(map[reflect.Type]string, len(canonicalSchemas))
	for _, entry := range canonicalSchemas {
		m[entry.Type] = entry.Name
	}
	return m
}

type jsonSchema struct {
	Ref                  string                 `json:"$ref,omitempty"`
	Type                 string                 `json:"type,omitempty"`
	Enum                 []string               `json:"enum,omitempty"`
	Items                *jsonSchema            `json:"items,omitempty"`
	AdditionalProperties any                    `json:"additionalProperties,omitempty"`
	Properties           map[string]*jsonSchema `json:"properties,omitempty"`
	Required             []string               `json:"required,omitempty"`
}

func schemaForType(t reflect.Type, known map[reflect.Type]string) *jsonSchema {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t == rawMessageType {
		return &jsonSchema{}
	}
	if t == outputStreamT {
		return &jsonSchema{Type: "string", Enum: []string{"stdout", "stderr"}}
	}
	if name, ok := known[t]; ok {
		return &jsonSchema{Ref: "#/components/schemas/" + name}
	}
	switch t.Kind() {
	case reflect.String:
		return &jsonSchema{Type: "string"}
	case reflect.Bool:
		return &jsonSchema{Type: "boolean"}
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return &jsonSchema{Type: "integer"}
	case reflect.Float32, reflect.Float64:
		return &jsonSchema{Type: "number"}
	case reflect.Slice, reflect.Array:
		return &jsonSchema{Type: "array", Items: schemaForType(t.Elem(), known)}
	case reflect.Map:
		return &jsonSchema{Type: "object", AdditionalProperties: schemaForType(t.Elem(), known)}
	case reflect.Struct:
		return structSchema(t, known)
	default:
		return &jsonSchema{}
	}
}

func collectStructFields(t reflect.Type, known map[reflect.Type]string, props map[string]*jsonSchema, req *[]string) {
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		if !f.IsExported() {
			continue
		}
		tag := f.Tag.Get("json")
		if tag == "-" {
			continue
		}
		if f.Anonymous && tag == "" {
			ft := f.Type
			for ft.Kind() == reflect.Pointer {
				ft = ft.Elem()
			}
			if ft.Kind() == reflect.Struct {
				collectStructFields(ft, known, props, req)
				continue
			}
		}
		name := f.Name
		omitempty := false
		if tag != "" {
			parts := strings.Split(tag, ",")
			if parts[0] != "" {
				name = parts[0]
			}
			for _, opt := range parts[1:] {
				if opt == "omitempty" {
					omitempty = true
				}
			}
		}
		fieldSchema := schemaForType(f.Type, known)
		// Refine well-known string enums.
		switch {
		case t == reflect.TypeOf(app.Session{}) && name == "mode":
			fieldSchema = &jsonSchema{Type: "string", Enum: []string{"read-only", "workspace-write", "full-access"}}
		case (t == reflect.TypeOf(app.Approval{}) || t == reflect.TypeOf(app.ApprovalAnswer{})) && name == "scope":
			fieldSchema = &jsonSchema{Type: "string", Enum: []string{"allow_once", "allow_session", "allow_always", "deny"}}
		case t == reflect.TypeOf(app.Partial{}) && name == "phase":
			fieldSchema = &jsonSchema{Type: "string", Enum: []string{"requesting", "streaming", "retrying", "compacting"}}
		case t == reflect.TypeOf(app.RunInput{}) && name == "kind":
			fieldSchema = &jsonSchema{Type: "string", Enum: []string{"followup", "steering"}}
		}
		props[name] = fieldSchema
		if !omitempty && f.Type.Kind() != reflect.Pointer {
			*req = append(*req, name)
		}
	}
}

func structSchema(t reflect.Type, known map[reflect.Type]string) *jsonSchema {
	props := make(map[string]*jsonSchema)
	var req []string
	collectStructFields(t, known, props, &req)
	sort.Strings(req)
	return &jsonSchema{
		Type:                 "object",
		Properties:           props,
		Required:             req,
		AdditionalProperties: false,
	}
}

func jsonResp(schemaRef string) map[string]any {
	return map[string]any{
		"200": map[string]any{
			"description": "OK",
			"content": map[string]any{
				"application/json": map[string]any{
					"schema": map[string]any{"$ref": "#/components/schemas/" + schemaRef},
				},
			},
		},
	}
}

func jsonArrayResp(schemaRef string) map[string]any {
	return map[string]any{
		"200": map[string]any{
			"description": "OK",
			"content": map[string]any{
				"application/json": map[string]any{
					"schema": map[string]any{
						"type":  "array",
						"items": map[string]any{"$ref": "#/components/schemas/" + schemaRef},
					},
				},
			},
		},
	}
}

func eventStreamOperation(summary string) map[string]any {
	return map[string]any{
		"summary": summary,
		"responses": map[string]any{
			"200": map[string]any{
				"description": "Server-Sent Events stream (Event and Partial payloads)",
				"content": map[string]any{
					"text/event-stream": map[string]any{
						"schema": map[string]any{"$ref": "#/components/schemas/Event"},
					},
				},
			},
		},
	}
}

func okResp() map[string]any {
	return map[string]any{
		"200": map[string]any{
			"description": "OK",
			"content": map[string]any{
				"application/json": map[string]any{
					"schema": map[string]any{
						"type":       "object",
						"properties": map[string]any{"ok": map[string]any{"type": "boolean"}},
					},
				},
			},
		},
	}
}

// BuildOpenAPI generates the canonical OpenAPI 3.1.0 specification describing
// cobod's HTTP + SSE protocol and all Go domain payload schemas.
func BuildOpenAPI() ([]byte, error) {
	known := typeNameLookup()
	schemas := make(map[string]*jsonSchema, len(canonicalSchemas))
	for _, entry := range canonicalSchemas {
		schemas[entry.Name] = structSchema(entry.Type, known)
	}

	doc := map[string]any{
		"openapi": "3.1.0",
		"info": map[string]any{
			"title":       "Cobo Daemon API (cobod)",
			"version":     "0.5.0",
			"description": "Generated from internal/app and internal/agent Go protocol structs via cmd/proto-gen.",
		},
		"paths": map[string]any{
			"/v1/daemon/health": map[string]any{
				"get": map[string]any{"summary": "Daemon health check and runtime metadata", "responses": map[string]any{"200": map[string]any{"description": "Ready"}}},
			},
			"/v1/daemon/shutdown": map[string]any{
				"post": map[string]any{"summary": "Request graceful cobod shutdown (rejects active runs unless force=true)", "responses": map[string]any{"200": map[string]any{"description": "Stopping"}, "409": map[string]any{"description": "Active runs in progress"}}},
			},
			"/v1/doctor": map[string]any{
				"get": map[string]any{"summary": "Run aggregated environment, sandbox, model, MCP, and tool diagnostics", "responses": jsonResp("DoctorReport")},
			},
			"/v1/reload": map[string]any{
				"post": map[string]any{"summary": "Hot-reload config, skills, extensions, custom agent roles, and idle MCP sessions", "responses": jsonResp("ReloadResult")},
			},
			"/v1/sessions": map[string]any{
				"get":  map[string]any{"summary": "List sessions", "responses": jsonArrayResp("Session")},
				"post": map[string]any{"summary": "Create session (optionally in a Git worktree)", "responses": jsonResp("Session")},
			},
			"/v1/sessions/{session}": map[string]any{
				"get":   map[string]any{"summary": "Get session snapshot", "responses": jsonResp("Snapshot")},
				"patch": map[string]any{"summary": "Update session title or archived status", "responses": jsonResp("Session")},
			},
			"/v1/sessions/{session}/events": map[string]any{
				"get": eventStreamOperation("Stream durable Event records and live Partial updates over SSE"),
			},
			"/v1/sessions/{session}/files": map[string]any{
				"get": map[string]any{"summary": "List workspace files for @file completion", "responses": map[string]any{"200": map[string]any{"description": "OK"}}},
			},
			"/v1/sessions/{session}/diff": map[string]any{
				"get": map[string]any{"summary": "Get workspace Git diff", "responses": map[string]any{"200": map[string]any{"description": "OK"}}},
			},
			"/v1/sessions/{session}/context": map[string]any{
				"get": map[string]any{"summary": "Inspect token breakdown across system, instructions, memory, tools, and history", "responses": jsonResp("ContextBreakdown")},
			},
			"/v1/sessions/{session}/clear": map[string]any{
				"post": map[string]any{"summary": "Clear active conversation context in-place while preserving session metadata and goal", "responses": jsonResp("ClearResult")},
			},
			"/v1/sessions/{session}/compact": map[string]any{
				"post": map[string]any{"summary": "Compact session context manually", "responses": jsonResp("Compaction")},
			},
			"/v1/sessions/{session}/fork": map[string]any{
				"post": map[string]any{"summary": "Fork a new independent session from a historical message sequence", "responses": jsonResp("Session")},
			},
			"/v1/sessions/{session}/rewind": map[string]any{
				"get":  map[string]any{"summary": "Rewind checkpoint availability and list", "responses": jsonResp("RewindStatus")},
				"post": map[string]any{"summary": "Rewind workspace files, conversation history, or both", "responses": jsonResp("RewindResult")},
			},
			"/v1/sessions/{session}/btw": map[string]any{
				"post": map[string]any{"summary": "Ask an ephemeral zero-tool side question using current session context", "responses": jsonResp("SideAnswer")},
			},
			"/v1/sessions/{session}/worktree/merge": map[string]any{
				"post": map[string]any{"summary": "Merge Git worktree branch back into main repository", "responses": map[string]any{"200": map[string]any{"description": "OK"}}},
			},
			"/v1/sessions/{session}/worktree": map[string]any{
				"delete": map[string]any{"summary": "Remove Git worktree and archive session", "responses": jsonResp("Session")},
			},
			"/v1/sessions/{session}/model": map[string]any{
				"put": map[string]any{"summary": "Select session model profile", "responses": okResp()},
			},
			"/v1/sessions/{session}/permission": map[string]any{
				"put": map[string]any{"summary": "Select session OS sandbox permission mode", "responses": okResp()},
			},
			"/v1/sessions/{session}/effort": map[string]any{
				"put": map[string]any{"summary": "Set or clear session-level reasoning effort override", "responses": okResp()},
			},
			"/v1/sessions/{session}/goal": map[string]any{
				"put":    map[string]any{"summary": "Set or update persistent session goal and verification check", "responses": jsonResp("Session")},
				"delete": map[string]any{"summary": "Clear active session goal", "responses": jsonResp("Session")},
			},
			"/v1/sessions/{session}/runs": map[string]any{
				"post": map[string]any{"summary": "Submit a run", "responses": jsonResp("Run")},
			},
			"/v1/runs/{run}/cancel": map[string]any{
				"post": map[string]any{"summary": "Cancel active, queued, or waiting run", "responses": okResp()},
			},
			"/v1/runs/{run}/inputs": map[string]any{
				"post": map[string]any{"summary": "Submit follow-up or steering input to an active run", "responses": jsonResp("RunInput")},
			},
			"/v1/runs/{run}/inputs/{input}": map[string]any{
				"delete": map[string]any{"summary": "Withdraw an unconsumed queued input from an active run", "responses": jsonResp("RunInput")},
			},
			"/v1/approvals/{id}": map[string]any{
				"post": map[string]any{"summary": "Answer a pending tool approval request", "responses": jsonResp("Approval")},
			},
			"/v1/sessions/{session}/tools/{call}/output": map[string]any{
				"get": map[string]any{"summary": "Read full captured output log for a tool call", "responses": jsonResp("ToolLog")},
			},
			"/v1/sessions/{session}/agents/{agent}": map[string]any{
				"get": map[string]any{"summary": "Get a delegated agent's transcript snapshot", "responses": jsonResp("SubagentSnapshot")},
			},
			"/v1/sessions/{session}/agents/{agent}/events": map[string]any{
				"get": eventStreamOperation("Stream delegated agent events and live replies"),
			},
			"/v1/sessions/{session}/agents/{agent}/inputs": map[string]any{
				"post": map[string]any{"summary": "Send a follow-up or steering instruction to a delegated agent", "responses": okResp()},
			},
			"/v1/agents/roles": map[string]any{
				"get": map[string]any{"summary": "List built-in and discovered custom agent roles", "responses": jsonArrayResp("AgentRoleInfo")},
			},
			"/v1/providers": map[string]any{
				"get": map[string]any{"summary": "List model profiles and default ID", "responses": map[string]any{"200": map[string]any{"description": "OK"}}},
				"put": map[string]any{"summary": "Create or update a model profile", "responses": jsonResp("Profile")},
			},
			"/v1/providers/default": map[string]any{
				"put": map[string]any{"summary": "Set default model profile", "responses": okResp()},
			},
			"/v1/providers/models": map[string]any{
				"post": map[string]any{"summary": "Discover available models on a provider endpoint", "responses": map[string]any{"200": map[string]any{"description": "OK"}}},
			},
			"/v1/providers/probe": map[string]any{
				"post": map[string]any{"summary": "Probe provider text, streaming, and tool calling", "responses": jsonResp("Probe")},
			},
			"/v1/memory": map[string]any{
				"get":  map[string]any{"summary": "List transparent Markdown memory files and discovered instruction files", "responses": jsonResp("MemoryOverview")},
				"post": map[string]any{"summary": "Create, update, or append a Markdown memory file", "responses": jsonResp("MemoryEntry")},
			},
			"/v1/skills": map[string]any{
				"get": map[string]any{"summary": "List discovered global and project skills", "responses": jsonArrayResp("SkillInfo")},
			},
			"/v1/skills/expand": map[string]any{
				"post": map[string]any{"summary": "Expand a user-invocable skill prompt with arguments", "responses": jsonResp("ExpandedSkill")},
			},
			"/v1/mcp/servers": map[string]any{
				"get": map[string]any{"summary": "List global + project merged MCP servers", "responses": jsonArrayResp("MCPServer")},
				"put": map[string]any{"summary": "Save global multi-MCP server list", "responses": okResp()},
			},
			"/v1/mcp/servers/{name}": map[string]any{
				"patch": map[string]any{"summary": "Update a global MCP server (e.g. enabled state)", "responses": jsonResp("MCPServer")},
			},
			"/v1/mcp/health": map[string]any{
				"get": map[string]any{"summary": "Probe health and discovered tools for configured MCP servers", "responses": jsonArrayResp("MCPServerStatus")},
			},
			"/v1/mcp/resources": map[string]any{
				"get": map[string]any{"summary": "List MCP resources and templates", "responses": jsonResp("MCPResourceList")},
			},
			"/v1/mcp/resources/read": map[string]any{
				"post": map[string]any{"summary": "Read an MCP resource URI", "responses": jsonResp("MCPResourceContent")},
			},
			"/v1/mcp/prompts": map[string]any{
				"get": map[string]any{"summary": "List available MCP server prompts", "responses": jsonResp("MCPPromptList")},
			},
			"/v1/mcp/prompts/expand": map[string]any{
				"post": map[string]any{"summary": "Expand an MCP server prompt with arguments", "responses": jsonResp("ExpandedMCPPrompt")},
			},
			"/v1/mcp/servers/{name}/oauth/start": map[string]any{
				"post": map[string]any{"summary": "Start browser PKCE OAuth sign-in for a remote MCP server", "responses": jsonResp("MCPOAuthStart")},
			},
			"/v1/mcp/servers/{name}/oauth/wait": map[string]any{
				"post": map[string]any{"summary": "Wait for MCP OAuth callback completion", "responses": jsonResp("MCPOAuthStatus")},
			},
			"/v1/mcp/servers/{name}/oauth/logout": map[string]any{
				"post": map[string]any{"summary": "Clear stored MCP OAuth tokens for a server", "responses": okResp()},
			},
			"/v1/extensions": map[string]any{
				"get": map[string]any{"summary": "List discovered global + project extensions, commands, and hooks", "responses": jsonArrayResp("ExtensionInfo")},
			},
			"/v1/triggers": map[string]any{
				"get":  map[string]any{"summary": "List configured scheduled triggers", "responses": jsonArrayResp("Trigger")},
				"post": map[string]any{"summary": "Create a scheduled trigger with optional zero-token preflight command", "responses": jsonResp("Trigger")},
			},
			"/v1/triggers/{id}": map[string]any{
				"patch":  map[string]any{"summary": "Update trigger settings or enabled state", "responses": jsonResp("Trigger")},
				"delete": map[string]any{"summary": "Delete a scheduled trigger", "responses": okResp()},
			},
			"/v1/triggers/{id}/run": map[string]any{
				"post": map[string]any{"summary": "Run a trigger preflight check immediately (0 LLM tokens when skipped)", "responses": jsonResp("TriggerRunResult")},
			},
			"/v1/config": map[string]any{
				"get":   map[string]any{"summary": "Inspect layered effective configuration and sources", "responses": map[string]any{"200": map[string]any{"description": "OK"}}},
				"patch": map[string]any{"summary": "Patch global, project, or local configuration", "responses": map[string]any{"200": map[string]any{"description": "OK"}}},
			},
			"/v1/cost": map[string]any{
				"get": map[string]any{"summary": "Get session token/cost breakdown, UTC daily estimated USD cost, and active budget limits", "responses": jsonResp("CostReport")},
			},
			"/v1/workspaces/trust": map[string]any{
				"get": map[string]any{"summary": "Inspect workspace trust status", "responses": jsonResp("WorkspaceTrust")},
				"put": map[string]any{"summary": "Trust or revoke trust for a workspace", "responses": jsonResp("WorkspaceTrust")},
			},
		},
		"components": map[string]any{
			"schemas": schemas,
		},
	}

	raw, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(raw, '\n'), nil
}

func tsTypeFor(s *jsonSchema) string {
	if s == nil {
		return "unknown"
	}
	if s.Ref != "" {
		return strings.TrimPrefix(s.Ref, "#/components/schemas/")
	}
	if len(s.Enum) > 0 {
		parts := make([]string, len(s.Enum))
		for i, v := range s.Enum {
			parts[i] = fmt.Sprintf("'%s'", v)
		}
		return strings.Join(parts, " | ")
	}
	switch s.Type {
	case "string":
		return "string"
	case "integer", "number":
		return "number"
	case "boolean":
		return "boolean"
	case "array":
		inner := tsTypeFor(s.Items)
		if strings.Contains(inner, " | ") {
			return "(" + inner + ")[]"
		}
		return inner + "[]"
	case "object":
		if add, ok := s.AdditionalProperties.(map[string]any); ok {
			raw, _ := json.Marshal(add)
			var valSchema jsonSchema
			if json.Unmarshal(raw, &valSchema) == nil {
				return "Record<string, " + tsTypeFor(&valSchema) + ">"
			}
		}
		return "Record<string, unknown>"
	default:
		return "unknown"
	}
}

// GenerateTypeScript emits deterministic TypeScript types directly from an
// OpenAPI 3.1 schema produced by BuildOpenAPI.
func GenerateTypeScript(openAPIJSON []byte) ([]byte, error) {
	var parsed struct {
		Components struct {
			Schemas map[string]*jsonSchema `json:"schemas"`
		} `json:"components"`
	}
	if err := json.Unmarshal(openAPIJSON, &parsed); err != nil {
		return nil, err
	}
	names := make([]string, 0, len(parsed.Components.Schemas))
	for name := range parsed.Components.Schemas {
		names = append(names, name)
	}
	sort.Strings(names)

	var buf bytes.Buffer
	buf.WriteString("// Code generated by cmd/proto-gen from protocol/openapi.json. DO NOT EDIT.\n\n")
	buf.WriteString("export type SessionMode = 'read-only' | 'workspace-write' | 'full-access';\n")
	buf.WriteString("export type ApprovalScope = 'allow_once' | 'allow_session' | 'allow_always' | 'deny';\n\n")

	for _, name := range names {
		sc := parsed.Components.Schemas[name]
		required := make(map[string]bool, len(sc.Required))
		for _, r := range sc.Required {
			required[r] = true
		}
		propNames := make([]string, 0, len(sc.Properties))
		for p := range sc.Properties {
			propNames = append(propNames, p)
		}
		sort.Strings(propNames)

		fmt.Fprintf(&buf, "export type %s = {\n", name)
		for _, prop := range propNames {
			propSchema := sc.Properties[prop]
			ts := tsTypeFor(propSchema)
			if name == "Session" && prop == "mode" {
				ts = "SessionMode"
			}
			if (name == "Approval" || name == "ApprovalAnswer") && prop == "scope" {
				ts = "ApprovalScope"
			}
			opt := "?"
			if required[prop] {
				opt = ""
			}
			fmt.Fprintf(&buf, "  %s%s: %s;\n", prop, opt, ts)
		}
		buf.WriteString("};\n\n")
	}
	return buf.Bytes(), nil
}
