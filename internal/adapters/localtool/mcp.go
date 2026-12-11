package localtool

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/xcfyl/cobo/internal/adapters/mcpclient"
	"github.com/xcfyl/cobo/internal/adapters/workspace"
	"github.com/xcfyl/cobo/internal/agent"
	"github.com/xcfyl/cobo/internal/app"
)

func (f Factory) mcpTokenStore() *mcpclient.TokenStore {
	if strings.TrimSpace(f.HomeDir) == "" {
		return nil
	}
	return mcpclient.NewTokenStore(filepath.Join(f.HomeDir, "mcp-tokens.json"))
}

func mergedMCPServers(dir string, global []app.MCPServer, trustProject bool) ([]mcpclient.Server, error) {
	var proj []mcpclient.Server
	if trustProject {
		var err error
		proj, err = mcpclient.LoadProjectConfig(dir)
		if err != nil {
			return nil, err
		}
	}
	return mcpclient.Merge(toClientServers(global), proj), nil
}

func (f Factory) readOnlyMCPServers(dir string, global []app.MCPServer, opts app.MCPReadOptions) ([]mcpclient.Server, error) {
	servers, err := mergedMCPServers(dir, global, opts.TrustProject)
	if err != nil {
		return nil, err
	}
	return withMCPSandbox(servers, workspace.CommandOptions{
		Sandbox: workspace.ModeReadOnly, HomeDir: f.HomeDir, ExtraReadDirs: opts.ExtraReadDirs,
	}), nil
}

func withMCPSandbox(servers []mcpclient.Server, opts workspace.CommandOptions) []mcpclient.Server {
	sandbox := workspace.CommandOptions{
		Sandbox:       opts.Sandbox,
		HomeDir:       opts.HomeDir,
		AllowNetwork:  opts.AllowNetwork,
		WritablePaths: opts.WritablePaths,
		ExtraReadDirs: opts.ExtraReadDirs,
	}
	for i := range servers {
		if servers[i].EffectiveTransport() == "stdio" {
			servers[i].Sandbox = sandbox
		}
	}
	return servers
}

func (f Factory) ensureMCPPool() (*mcpclient.Pool, func()) {
	store := f.mcpTokenStore()
	if f.MCPPool != nil {
		if store != nil {
			f.MCPPool.SetTokenStore(store)
		}
		return f.MCPPool, func() {}
	}
	temp := mcpclient.NewPool(0)
	if store != nil {
		temp.SetTokenStore(store)
	}
	return temp, temp.Close
}

func newMCPResourceTools(bundle *mcpclient.Bundle) []agent.Tool {
	listTool := define("list_mcp_resources", agent.ReadOnly,
		"List available resources and URI templates exposed by connected MCP servers.",
		`{"server":{"type":"string","description":"Optional MCP server name filter"}}`,
		`[]`,
		func(ctx context.Context, a struct {
			Server string `json:"server"`
		}) (string, error) {
			return mcpclient.FormatResourceList(bundle.ListResources(ctx, a.Server)), nil
		})
	readTool := tool{
		spec: agent.Spec{
			Name:        "read_mcp_resource",
			Description: "Read the contents of a resource URI exposed by a connected MCP server (returns text or an image attachment).",
			Schema:      json.RawMessage(`{"type":"object","properties":{"server":{"type":"string","description":"MCP server name"},"uri":{"type":"string","description":"Resource URI from list_mcp_resources"}},"required":["server","uri"],"additionalProperties":false}`),
			Effect:      agent.ReadOnly,
		},
		fn: func(ctx context.Context, inv agent.Invocation) (agent.Result, error) {
			var a struct {
				Server string `json:"server"`
				URI    string `json:"uri"`
			}
			if err := json.Unmarshal(inv.Args, &a); err != nil {
				return agent.Result{Status: agent.Invalid}, fmt.Errorf("arguments: %w", err)
			}
			if strings.TrimSpace(a.Server) == "" || strings.TrimSpace(a.URI) == "" {
				return agent.Result{Status: agent.Invalid}, errors.New("server and uri are required")
			}
			text, mime, attachments, err := bundle.ReadResource(ctx, a.Server, a.URI)
			if err != nil {
				return agent.Result{}, err
			}
			header := fmt.Sprintf("[mcp resource: %s | %s", strings.TrimSpace(a.Server), strings.TrimSpace(a.URI))
			if mime != "" {
				header += " | " + mime
			}
			header += "]\n"
			return agent.Result{
				Status:      agent.Completed,
				Text:        header + text,
				Attachments: attachments,
			}, nil
		},
	}
	return []agent.Tool{listTool, readTool}
}

func (f Factory) ListMCPResources(ctx context.Context, dir string, global []app.MCPServer, opts app.MCPReadOptions, serverFilter string) (app.MCPResourceList, error) {
	merged, err := f.readOnlyMCPServers(dir, global, opts)
	if err != nil {
		return app.MCPResourceList{}, err
	}
	pool, done := f.ensureMCPPool()
	defer done()
	raw := pool.ListResources(ctx, dir, merged, serverFilter)
	out := app.MCPResourceList{
		Resources: make([]app.MCPResource, len(raw.Resources)),
		Templates: make([]app.MCPResourceTemplate, len(raw.Templates)),
		Warnings:  raw.Warnings,
	}
	for i, r := range raw.Resources {
		out.Resources[i] = app.MCPResource{
			Server:      r.Server,
			URI:         r.URI,
			Name:        r.Name,
			Title:       r.Title,
			Description: r.Description,
			MIMEType:    r.MIMEType,
			Size:        r.Size,
		}
	}
	for i, rt := range raw.Templates {
		out.Templates[i] = app.MCPResourceTemplate{
			Server:      rt.Server,
			URITemplate: rt.URITemplate,
			Name:        rt.Name,
			Title:       rt.Title,
			Description: rt.Description,
			MIMEType:    rt.MIMEType,
		}
	}
	return out, nil
}

func (f Factory) ReadMCPResource(ctx context.Context, dir string, global []app.MCPServer, opts app.MCPReadOptions, serverName, uri string) (app.MCPResourceContent, error) {
	merged, err := f.readOnlyMCPServers(dir, global, opts)
	if err != nil {
		return app.MCPResourceContent{}, err
	}
	pool, done := f.ensureMCPPool()
	defer done()
	text, mime, _, err := pool.ReadResource(ctx, dir, merged, serverName, uri)
	if err != nil {
		return app.MCPResourceContent{}, err
	}
	return app.MCPResourceContent{
		Server:   strings.TrimSpace(serverName),
		URI:      strings.TrimSpace(uri),
		MIMEType: mime,
		Text:     text,
	}, nil
}

func (f Factory) ListMCPPrompts(ctx context.Context, dir string, global []app.MCPServer, opts app.MCPReadOptions, serverFilter string) (app.MCPPromptList, error) {
	merged, err := f.readOnlyMCPServers(dir, global, opts)
	if err != nil {
		return app.MCPPromptList{}, err
	}
	pool, done := f.ensureMCPPool()
	defer done()
	raw := pool.ListPrompts(ctx, dir, merged, serverFilter)
	out := app.MCPPromptList{
		Prompts:  make([]app.MCPPrompt, len(raw.Prompts)),
		Warnings: raw.Warnings,
	}
	for i, p := range raw.Prompts {
		args := make([]app.MCPPromptArgument, len(p.Arguments))
		for j, a := range p.Arguments {
			args[j] = app.MCPPromptArgument{
				Name:        a.Name,
				Description: a.Description,
				Required:    a.Required,
			}
		}
		out.Prompts[i] = app.MCPPrompt{
			Server:      p.Server,
			Name:        p.Name,
			Title:       p.Title,
			Description: p.Description,
			Arguments:   args,
		}
	}
	return out, nil
}

func (f Factory) ExpandMCPPrompt(ctx context.Context, dir string, global []app.MCPServer, opts app.MCPReadOptions, serverName, promptName string, args map[string]string, rawArgs string) (app.ExpandedMCPPrompt, error) {
	merged, err := f.readOnlyMCPServers(dir, global, opts)
	if err != nil {
		return app.ExpandedMCPPrompt{}, err
	}
	pool, done := f.ensureMCPPool()
	defer done()
	exp, err := pool.GetPrompt(ctx, dir, merged, serverName, promptName, args, rawArgs)
	if err != nil {
		return app.ExpandedMCPPrompt{}, err
	}
	return app.ExpandedMCPPrompt{
		Server:      exp.Server,
		Name:        exp.Name,
		Description: exp.Description,
		Text:        exp.Text,
	}, nil
}

func (f Factory) findMCPServer(dir string, global []app.MCPServer, trustProject bool, name string) (mcpclient.Server, error) {
	target := strings.TrimSpace(name)
	merged, err := mergedMCPServers(dir, global, trustProject)
	if err != nil {
		return mcpclient.Server{}, err
	}
	for _, s := range merged {
		if s.Name == target {
			return s, nil
		}
	}
	if !trustProject {
		if proj, pErr := mcpclient.LoadProjectConfig(dir); pErr == nil {
			for _, s := range proj {
				if s.Name == target {
					return mcpclient.Server{}, app.InputError("workspace is untrusted; trust this workspace first (TUI banner / Ctrl+P or cobo --trust) to authenticate project MCP server " + target)
				}
			}
		}
	}
	return mcpclient.Server{}, app.ErrNotFound
}

func (f Factory) StartMCPOAuth(ctx context.Context, dir string, global []app.MCPServer, trustProject bool, name string) (app.MCPOAuthStart, error) {
	if f.MCPPool == nil {
		return app.MCPOAuthStart{}, errors.New("MCP OAuth requires a pooled daemon runtime")
	}
	srv, err := f.findMCPServer(dir, global, trustProject, name)
	if err != nil {
		return app.MCPOAuthStart{}, err
	}
	res, err := f.MCPPool.OAuth(f.mcpTokenStore()).Start(ctx, srv)
	if err != nil {
		return app.MCPOAuthStart{}, app.InputError(err.Error())
	}
	return app.MCPOAuthStart{
		Server:      res.Server,
		AuthURL:     res.AuthURL,
		RedirectURI: res.RedirectURI,
		State:       res.State,
		ExpiresAt:   res.ExpiresAt,
	}, nil
}

func (f Factory) WaitMCPOAuth(ctx context.Context, name, state string) (app.MCPOAuthStatus, error) {
	if f.MCPPool == nil {
		return app.MCPOAuthStatus{}, errors.New("MCP OAuth requires a pooled daemon runtime")
	}
	st, err := f.MCPPool.OAuth(f.mcpTokenStore()).Wait(ctx, strings.TrimSpace(name), state)
	if err != nil {
		return app.MCPOAuthStatus{Server: st.Server, State: st.State, Status: st.Status, Error: st.Error}, err
	}
	return app.MCPOAuthStatus{
		Server: st.Server,
		State:  st.State,
		Status: st.Status,
		Error:  st.Error,
	}, nil
}

func (f Factory) LogoutMCPOAuth(dir string, global []app.MCPServer, trustProject bool, name string) error {
	srv, err := f.findMCPServer(dir, global, trustProject, name)
	if err != nil {
		return err
	}
	if store := f.mcpTokenStore(); store != nil {
		if err := store.Delete(srv.Name, srv.URL); err != nil {
			return err
		}
	}
	if f.MCPPool != nil {
		f.MCPPool.EvictServer(srv.Name)
	}
	return nil
}
