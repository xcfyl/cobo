package mcpclient

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"cobo.local/agent/internal/agent"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestStreamableHTTPWithOAuthRefreshAndProjectMerge(t *testing.T) {
	// Mock OAuth token server that issues v1 (rejected by MCP server with 401)
	// then refreshes to v2 (accepted by MCP server).
	var tokenCalls atomic.Int32
	oauthSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		if r.FormValue("client_id") != "cobo-cli" {
			http.Error(w, "bad client_id", http.StatusBadRequest)
			return
		}
		n := tokenCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		if n == 1 {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token":  "expired-tok-1",
				"refresh_token": "rt-2",
				"expires_in":    3600,
			})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token": "fresh-tok-2",
			"expires_in":   3600,
		})
	}))
	defer oauthSrv.Close()

	// Real Streamable HTTP MCP server requiring Authorization: Bearer fresh-tok-2 and X-Custom header.
	mcpServer := mcp.NewServer(&mcp.Implementation{Name: "remote-demo", Version: "1.0.0"}, nil)
	type echoArgs struct {
		Message string `json:"message"`
	}
	mcp.AddTool(mcpServer, &mcp.Tool{
		Name:        "ping_remote",
		Description: "Echo message over Streamable HTTP MCP",
	}, func(_ context.Context, _ *mcp.CallToolRequest, args echoArgs) (*mcp.CallToolResult, any, error) {
		return &mcp.CallToolResult{
			Content: []mcp.Content{&mcp.TextContent{Text: "pong:" + args.Message}},
		}, nil, nil
	})
	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return mcpServer }, nil)
	remoteSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Workspace-Key") != "secret-hdr" {
			http.Error(w, "missing custom header", http.StatusForbidden)
			return
		}
		if r.Header.Get("Authorization") != "Bearer fresh-tok-2" {
			http.Error(w, "token expired", http.StatusUnauthorized)
			return
		}
		handler.ServeHTTP(w, r)
	}))
	defer remoteSrv.Close()

	// Test project .cobo/mcp.json loading and merge overriding global config.
	ws := t.TempDir()
	if err := os.MkdirAll(filepath.Join(ws, ".cobo"), 0755); err != nil {
		t.Fatal(err)
	}
	projectCfg := map[string]any{
		"mcpServers": map[string]any{
			"disabled-global": map[string]any{"enabled": false, "command": "echo"},
			"remote-api": map[string]any{
				"transport": "http",
				"url":       remoteSrv.URL,
				"headers":   map[string]string{"X-Workspace-Key": "secret-hdr"},
				"oauth": map[string]any{
					"tokenUrl":     oauthSrv.URL,
					"clientId":     "cobo-cli",
					"refreshToken": "rt-1",
				},
			},
		},
	}
	raw, _ := json.Marshal(projectCfg)
	if err := os.WriteFile(filepath.Join(ws, ".cobo", "mcp.json"), raw, 0644); err != nil {
		t.Fatal(err)
	}

	global := []Server{{Name: "disabled-global", Command: "nonexistent-binary"}}
	proj, err := LoadProjectConfig(ws)
	if err != nil {
		t.Fatalf("LoadProjectConfig: %v", err)
	}
	merged := Merge(global, proj)
	if len(merged) != 2 || merged[0].IsEnabled() || !merged[1].IsEnabled() {
		t.Fatalf("unexpected merged servers: %+v", merged)
	}

	// HealthCheck verifies disabled server is skipped and remote HTTP server passes with OAuth refresh.
	statuses := HealthCheck(context.Background(), ws, os.Environ(), merged)
	if len(statuses) != 2 || statuses[0].Enabled || !statuses[1].Healthy || len(statuses[1].Tools) != 1 || statuses[1].Tools[0] != "ping_remote" {
		t.Fatalf("unexpected health statuses: %+v", statuses)
	}
	if tokenCalls.Load() < 2 {
		t.Fatalf("expected OAuth refresh retry after 401, tokenCalls=%d", tokenCalls.Load())
	}

	// ConnectAll invokes tool end-to-end.
	tools, cleanup, err := ConnectAll(context.Background(), ws, os.Environ(), merged)
	if err != nil {
		t.Fatalf("ConnectAll: %v", err)
	}
	defer cleanup()
	if len(tools) != 1 || !strings.HasPrefix(tools[0].Spec().Name, "mcp_remote-api_ping_remote_") {
		t.Fatalf("unexpected tools: %+v", tools)
	}
	res, err := tools[0].Run(context.Background(), agent.Invocation{
		CallID: "c1",
		Args:   json.RawMessage(`{"message":"hello-m5"}`),
	})
	if err != nil || strings.TrimSpace(res.Text) != "pong:hello-m5" {
		t.Fatalf("tool run = %+v (%v)", res, err)
	}
}
