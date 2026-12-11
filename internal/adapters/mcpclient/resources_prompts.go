package mcpclient

import (
	"context"
	"encoding/base64"
	"fmt"
	"sort"
	"strings"
	"time"
	"unicode"

	"github.com/xcfyl/cobo/internal/agent"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	maxMCPResources          = 200
	maxMCPResourceTemplates  = 100
	maxMCPPrompts            = 200
	maxMCPResourceTextBytes  = 256 << 10
	maxMCPResourceImageBytes = 5 << 20
)

type Resource struct {
	Server      string `json:"server"`
	URI         string `json:"uri"`
	Name        string `json:"name"`
	Title       string `json:"title,omitempty"`
	Description string `json:"description,omitempty"`
	MIMEType    string `json:"mimeType,omitempty"`
	Size        int64  `json:"size,omitempty"`
}

type ResourceTemplate struct {
	Server      string `json:"server"`
	URITemplate string `json:"uriTemplate"`
	Name        string `json:"name"`
	Title       string `json:"title,omitempty"`
	Description string `json:"description,omitempty"`
	MIMEType    string `json:"mimeType,omitempty"`
}

type ResourceList struct {
	Resources []Resource         `json:"resources"`
	Templates []ResourceTemplate `json:"templates,omitempty"`
	Warnings  []string           `json:"warnings,omitempty"`
}

type PromptArgument struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Required    bool   `json:"required,omitempty"`
}

type Prompt struct {
	Server      string           `json:"server"`
	Name        string           `json:"name"`
	Title       string           `json:"title,omitempty"`
	Description string           `json:"description,omitempty"`
	Arguments   []PromptArgument `json:"arguments,omitempty"`
}

type PromptList struct {
	Prompts  []Prompt `json:"prompts"`
	Warnings []string `json:"warnings,omitempty"`
}

type ExpandedPrompt struct {
	Server      string `json:"server"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Text        string `json:"text"`
}

func sessionSupportsResources(session *mcp.ClientSession) bool {
	if session == nil {
		return false
	}
	init := session.InitializeResult()
	return init != nil && init.Capabilities != nil && init.Capabilities.Resources != nil
}

func sessionSupportsPrompts(session *mcp.ClientSession) bool {
	if session == nil {
		return false
	}
	init := session.InitializeResult()
	return init != nil && init.Capabilities != nil && init.Capabilities.Prompts != nil
}

func listSessionResources(ctx context.Context, serverName string, session *mcp.ClientSession) ([]Resource, []ResourceTemplate, error) {
	if !sessionSupportsResources(session) {
		return nil, nil, nil
	}
	callCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()

	var resources []Resource
	for r, err := range session.Resources(callCtx, nil) {
		if err != nil {
			return nil, nil, fmt.Errorf("MCP %s list resources: %w", serverName, err)
		}
		if len(resources) >= maxMCPResources {
			break
		}
		resources = append(resources, Resource{
			Server:      serverName,
			URI:         r.URI,
			Name:        r.Name,
			Title:       r.Title,
			Description: r.Description,
			MIMEType:    r.MIMEType,
			Size:        r.Size,
		})
	}
	var templates []ResourceTemplate
	for rt, err := range session.ResourceTemplates(callCtx, nil) {
		if err != nil {
			// Many servers support resources/list without implementing resources/templates/list.
			if strings.Contains(strings.ToLower(err.Error()), "method not found") {
				break
			}
			return resources, nil, nil
		}
		if len(templates) >= maxMCPResourceTemplates {
			break
		}
		templates = append(templates, ResourceTemplate{
			Server:      serverName,
			URITemplate: rt.URITemplate,
			Name:        rt.Name,
			Title:       rt.Title,
			Description: rt.Description,
			MIMEType:    rt.MIMEType,
		})
	}
	return resources, templates, nil
}

func readSessionResource(ctx context.Context, serverName string, session *mcp.ClientSession, uri string) (string, string, []agent.Attachment, error) {
	uri = strings.TrimSpace(uri)
	if uri == "" {
		return "", "", nil, fmt.Errorf("MCP %s read resource: uri is required", serverName)
	}
	if !sessionSupportsResources(session) {
		return "", "", nil, fmt.Errorf("MCP server %q does not advertise resources capability", serverName)
	}
	callCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	res, err := session.ReadResource(callCtx, &mcp.ReadResourceParams{URI: uri})
	if err != nil {
		return "", "", nil, fmt.Errorf("MCP %s read resource %q: %w", serverName, uri, err)
	}
	text, attachments := renderResourceContents(res.Contents)
	mime := ""
	for _, c := range res.Contents {
		if c != nil && c.MIMEType != "" {
			mime = c.MIMEType
			break
		}
	}
	if text == "" && len(attachments) == 0 {
		text = fmt.Sprintf("[empty resource: %s]", uri)
	}
	return text, mime, attachments, nil
}

func renderResourceContents(contents []*mcp.ResourceContents) (string, []agent.Attachment) {
	var b strings.Builder
	var attachments []agent.Attachment
	remaining := maxMCPResourceTextBytes
	for i, c := range contents {
		if c == nil {
			continue
		}
		if i > 0 && b.Len() > 0 && !strings.HasSuffix(b.String(), "\n") {
			b.WriteByte('\n')
		}
		if c.Text != "" {
			chunk := c.Text
			if len(chunk) > remaining {
				chunk = strings.ToValidUTF8(chunk[:max(0, remaining)], "") + "\n... [resource truncated]"
				remaining = 0
			} else {
				remaining -= len(chunk)
			}
			b.WriteString(chunk)
			continue
		}
		if len(c.Blob) > 0 {
			if strings.HasPrefix(strings.ToLower(c.MIMEType), "image/") && len(c.Blob) <= maxMCPResourceImageBytes {
				attachments = append(attachments, agent.Attachment{
					Kind:     "image",
					MimeType: c.MIMEType,
					Data:     base64.StdEncoding.EncodeToString(c.Blob),
				})
				fmt.Fprintf(&b, "[image resource: %s (%s, %d bytes)]", c.URI, c.MIMEType, len(c.Blob))
			} else {
				fmt.Fprintf(&b, "[binary resource: %s (%s, %d bytes)]", c.URI, c.MIMEType, len(c.Blob))
			}
		}
	}
	return b.String(), attachments
}

func listSessionPrompts(ctx context.Context, serverName string, session *mcp.ClientSession) ([]Prompt, error) {
	if !sessionSupportsPrompts(session) {
		return nil, nil
	}
	callCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	var out []Prompt
	for pr, err := range session.Prompts(callCtx, nil) {
		if err != nil {
			return nil, fmt.Errorf("MCP %s list prompts: %w", serverName, err)
		}
		if len(out) >= maxMCPPrompts {
			break
		}
		args := make([]PromptArgument, 0, len(pr.Arguments))
		for _, a := range pr.Arguments {
			args = append(args, PromptArgument{
				Name:        a.Name,
				Description: a.Description,
				Required:    a.Required,
			})
		}
		out = append(out, Prompt{
			Server:      serverName,
			Name:        pr.Name,
			Title:       pr.Title,
			Description: pr.Description,
			Arguments:   args,
		})
	}
	return out, nil
}

func getSessionPrompt(ctx context.Context, serverName string, session *mcp.ClientSession, promptName string, args map[string]string) (ExpandedPrompt, error) {
	promptName = strings.TrimSpace(promptName)
	if promptName == "" {
		return ExpandedPrompt{}, fmt.Errorf("MCP %s get prompt: name is required", serverName)
	}
	if !sessionSupportsPrompts(session) {
		return ExpandedPrompt{}, fmt.Errorf("MCP server %q does not advertise prompts capability", serverName)
	}
	callCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	res, err := session.GetPrompt(callCtx, &mcp.GetPromptParams{
		Name:      promptName,
		Arguments: args,
	})
	if err != nil {
		return ExpandedPrompt{}, fmt.Errorf("MCP %s get prompt %q: %w", serverName, promptName, err)
	}
	var b strings.Builder
	multi := len(res.Messages) > 1
	for i, msg := range res.Messages {
		if msg == nil {
			continue
		}
		text, _ := renderMCPContent([]mcp.Content{msg.Content})
		text = strings.TrimSpace(text)
		if text == "" {
			continue
		}
		if i > 0 && b.Len() > 0 {
			b.WriteString("\n\n")
		}
		if multi && msg.Role != "" {
			fmt.Fprintf(&b, "[%s]\n%s", msg.Role, text)
		} else {
			b.WriteString(text)
		}
	}
	return ExpandedPrompt{
		Server:      serverName,
		Name:        promptName,
		Description: res.Description,
		Text:        b.String(),
	}, nil
}

func sortResourceList(list *ResourceList) {
	sort.Slice(list.Resources, func(i, j int) bool {
		if list.Resources[i].Server != list.Resources[j].Server {
			return list.Resources[i].Server < list.Resources[j].Server
		}
		return list.Resources[i].URI < list.Resources[j].URI
	})
	sort.Slice(list.Templates, func(i, j int) bool {
		if list.Templates[i].Server != list.Templates[j].Server {
			return list.Templates[i].Server < list.Templates[j].Server
		}
		return list.Templates[i].URITemplate < list.Templates[j].URITemplate
	})
}

// ParsePromptArgs parses slash-command text for an MCP prompt supporting explicit
// key=value (with optional single/double quotes) and ergonomic positional fallback.
func ParsePromptArgs(raw string, declared []PromptArgument) (map[string]string, error) {
	trimmed := strings.TrimSpace(raw)
	out := map[string]string{}
	if trimmed != "" {
		tokens, err := splitShellLikeTokens(trimmed)
		if err != nil {
			return nil, err
		}
		known := make(map[string]bool, len(declared))
		for _, d := range declared {
			known[d.Name] = true
		}
		var positional []string
		for _, tok := range tokens {
			if k, v, ok := strings.Cut(tok, "="); ok && k != "" && !strings.ContainsAny(k, " \t") && (len(known) == 0 || known[k]) {
				out[k] = v
				continue
			}
			positional = append(positional, tok)
		}
		if len(positional) > 0 {
			var remaining []string
			for _, d := range declared {
				if _, set := out[d.Name]; !set {
					remaining = append(remaining, d.Name)
				}
			}
			if len(remaining) == 1 && len(out) == 0 {
				// Preserve full unquoted input when a single argument prompt is invoked positionally.
				if len(positional) == 1 {
					out[remaining[0]] = positional[0]
				} else {
					out[remaining[0]] = trimmed
				}
			} else {
				for i, val := range positional {
					if i >= len(remaining) {
						break
					}
					out[remaining[i]] = val
				}
			}
		}
	}
	var missing []string
	for _, d := range declared {
		if d.Required && strings.TrimSpace(out[d.Name]) == "" {
			missing = append(missing, d.Name)
		}
	}
	if len(missing) > 0 {
		return nil, fmt.Errorf("missing required prompt argument(s): %s", strings.Join(missing, ", "))
	}
	if len(out) == 0 {
		return nil, nil
	}
	return out, nil
}

func splitShellLikeTokens(s string) ([]string, error) {
	var out []string
	var cur strings.Builder
	hasTok := false
	var quote rune
	escaped := false
	for _, r := range s {
		if escaped {
			cur.WriteRune(r)
			hasTok = true
			escaped = false
			continue
		}
		if quote != 0 {
			if r == '\\' && quote == '"' {
				escaped = true
				continue
			}
			if r == quote {
				quote = 0
				continue
			}
			cur.WriteRune(r)
			hasTok = true
			continue
		}
		switch {
		case r == '\\':
			escaped = true
		case r == '\'' || r == '"':
			quote = r
			hasTok = true
		case unicode.IsSpace(r):
			if hasTok {
				out = append(out, cur.String())
				cur.Reset()
				hasTok = false
			}
		default:
			cur.WriteRune(r)
			hasTok = true
		}
	}
	if quote != 0 || escaped {
		return nil, fmt.Errorf("unterminated quote or escape in prompt arguments")
	}
	if hasTok {
		out = append(out, cur.String())
	}
	return out, nil
}

// FormatResourceList renders discovered MCP resources and URI templates compactly for LLM tool output.
func FormatResourceList(list ResourceList) string {
	var b strings.Builder
	for _, r := range list.Resources {
		fmt.Fprintf(&b, "- [%s] %s", r.Server, r.URI)
		label := strings.TrimSpace(r.Title)
		if label == "" {
			label = strings.TrimSpace(r.Name)
		}
		if label != "" && label != r.URI {
			fmt.Fprintf(&b, " — %s", label)
		}
		if r.MIMEType != "" {
			fmt.Fprintf(&b, " (%s)", r.MIMEType)
		}
		if desc := strings.Join(strings.Fields(r.Description), " "); desc != "" {
			fmt.Fprintf(&b, ": %s", desc)
		}
		b.WriteByte('\n')
	}
	for _, rt := range list.Templates {
		fmt.Fprintf(&b, "- [%s] template %s", rt.Server, rt.URITemplate)
		if rt.Name != "" {
			fmt.Fprintf(&b, " — %s", rt.Name)
		}
		if rt.MIMEType != "" {
			fmt.Fprintf(&b, " (%s)", rt.MIMEType)
		}
		if desc := strings.Join(strings.Fields(rt.Description), " "); desc != "" {
			fmt.Fprintf(&b, ": %s", desc)
		}
		b.WriteByte('\n')
	}
	for _, w := range list.Warnings {
		fmt.Fprintf(&b, "warning: %s\n", w)
	}
	if b.Len() == 0 {
		return "No MCP resources available."
	}
	return strings.TrimRight(b.String(), "\n")
}
