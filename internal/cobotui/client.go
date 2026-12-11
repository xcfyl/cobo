package cobotui

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/xcfyl/cobo/internal/app"
	"github.com/xcfyl/cobo/internal/config"
	"github.com/xcfyl/cobo/internal/protocol"
	"github.com/xcfyl/cobo/pkg/tui/text"
)

const (
	defaultRequestTimeout = 180 * time.Second
	maxJSONResponseBytes  = 16 << 20
	maxSSEBlockBytes      = 2_000_000
)

var hexToken64Re = regexp.MustCompile(`^[0-9a-f]{64}$`)

// APIError captures structured HTTP failures returned by cobod.
type APIError struct {
	Status       int
	Message      string
	RouteMissing bool
}

func (e *APIError) Error() string { return e.Message }

// Client talks to cobod over authenticated loopback HTTP and SSE,
// reusing internal/app protocol structs directly with zero codegen.
type Client struct {
	homeDir       string
	explicitURL   string
	explicitTok   string
	clientVersion string
	http          *http.Client
	streamHTTP    *http.Client
}

// SetClientVersion records the compiled CLI/TUI release version used for
// directional protocol mismatch diagnostics.
func (c *Client) SetClientVersion(v string) {
	if c != nil {
		c.clientVersion = strings.TrimSpace(v)
	}
}

type endpointEntry struct {
	URL   string `json:"url"`
	Token string `json:"token"`
}

// HomeDir resolves Cobo's global directory (override > $COBO_HOME > ~/.cobo).
func HomeDir(override string) (string, error) {
	return config.HomeDir(override)
}

// NewClient constructs a cobod Client. When rawURL is empty, endpoint.json under homeDir
// is re-read lazily on each request so daemon restarts are picked up automatically.
func NewClient(homeDir, rawURL, rawToken string) *Client {
	return &Client{
		homeDir:     strings.TrimSpace(homeDir),
		explicitURL: strings.TrimRight(strings.TrimSpace(rawURL), "/"),
		explicitTok: strings.TrimSpace(rawToken),
		http: &http.Client{
			Timeout: defaultRequestTimeout,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return errors.New("redirects are disallowed")
			},
		},
		streamHTTP: &http.Client{
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return errors.New("redirects are disallowed")
			},
		},
	}
}

func lastDaemonLogLine(path string) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || info.Size() == 0 {
		return ""
	}
	const tailBytes = 2048
	off := info.Size() - tailBytes
	if off < 0 {
		off = 0
	}
	buf := make([]byte, info.Size()-off)
	n, _ := f.ReadAt(buf, off)
	lines := strings.Split(strings.TrimSpace(string(buf[:n])), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if s := strings.TrimSpace(lines[i]); s != "" {
			if len(s) > 160 {
				return strings.ToValidUTF8(s[:160], "") + "…"
			}
			return s
		}
	}
	return ""
}

func (c *Client) endpoint() (endpointEntry, error) {
	if c.explicitURL != "" {
		return endpointEntry{URL: c.explicitURL, Token: c.explicitTok}, nil
	}
	dir, err := HomeDir(c.homeDir)
	if err != nil {
		return endpointEntry{}, fmt.Errorf("cannot resolve Cobo home directory: %w", err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "endpoint.json"))
	if err != nil {
		msg := "Cannot reach Cobo daemon — start cobod first (or run with --demo)."
		if detail := lastDaemonLogLine(filepath.Join(dir, "cobod.log")); detail != "" {
			msg += " Last log: " + detail
		}
		return endpointEntry{}, errors.New(msg)
	}
	var ep endpointEntry
	if err := json.Unmarshal(raw, &ep); err != nil {
		return endpointEntry{}, errors.New("invalid local cobod endpoint metadata")
	}
	u, err := url.Parse(ep.URL)
	if err != nil || u.Scheme != "http" || u.Hostname() != "127.0.0.1" ||
		u.User != nil || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" ||
		!hexToken64Re.MatchString(ep.Token) {
		return endpointEntry{}, errors.New("invalid local cobod endpoint metadata")
	}
	ep.URL = strings.TrimRight(ep.URL, "/")
	return ep, nil
}

func (c *Client) doRequest(ctx context.Context, cli *http.Client, method, path string, body any) (*http.Response, error) {
	ep, err := c.endpoint()
	if err != nil {
		return nil, err
	}
	var rdr io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		rdr = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, ep.URL+"/v1"+path, rdr)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+ep.Token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := cli.Do(req)
	if err != nil {
		return nil, err
	}
	if mm := protocol.CheckResponse(resp.StatusCode, resp.Header, c.clientVersion); mm != nil {
		_ = resp.Body.Close()
		return nil, mm
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		defer resp.Body.Close()
		data, _ := io.ReadAll(io.LimitReader(resp.Body, 512<<10))
		textBody := strings.TrimSpace(string(data))
		routeMissing := resp.StatusCode == http.StatusNotFound &&
			textBody == "404 page not found" &&
			strings.HasPrefix(resp.Header.Get("Content-Type"), "text/plain")
		msg := fmt.Sprintf("daemon request failed (HTTP %d)", resp.StatusCode)
		var problem struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(data, &problem) == nil && strings.TrimSpace(problem.Error) != "" {
			msg = strings.TrimSpace(problem.Error)
		}
		return nil, &APIError{Status: resp.StatusCode, Message: msg, RouteMissing: routeMissing}
	}
	return resp, nil
}

func (c *Client) doJSON(ctx context.Context, method, path string, body, out any) error {
	resp, err := c.doRequest(ctx, c.http, method, path, body)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if out == nil {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
		return nil
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxJSONResponseBytes))
	if err != nil {
		return err
	}
	if len(bytes.TrimSpace(data)) == 0 {
		return nil
	}
	return json.Unmarshal(data, out)
}

// ProfilesResponse mirrors GET /v1/providers.
type ProfilesResponse struct {
	Profiles  []app.Profile `json:"profiles"`
	DefaultID string        `json:"defaultId"`
}

// Health pings GET /v1/daemon/health.
func (c *Client) Health(ctx context.Context) error {
	var res struct {
		Ready bool `json:"ready"`
	}
	return c.doJSON(ctx, http.MethodGet, "/daemon/health", nil, &res)
}

func (c *Client) Sessions(ctx context.Context, query, archived string) ([]app.Session, error) {
	q := url.Values{}
	if strings.TrimSpace(query) != "" {
		q.Set("q", strings.TrimSpace(query))
	}
	if archived != "" {
		q.Set("archived", archived)
	}
	path := "/sessions"
	if enc := q.Encode(); enc != "" {
		path += "?" + enc
	}
	var out []app.Session
	return out, c.doJSON(ctx, http.MethodGet, path, nil, &out)
}

func (c *Client) CreateSession(ctx context.Context, workspace, title, profileID, mode string, worktree bool) (app.Session, error) {
	req := struct {
		Workspace string `json:"workspace"`
		Title     string `json:"title,omitempty"`
		ProfileID string `json:"profileId,omitempty"`
		Mode      string `json:"mode,omitempty"`
		Worktree  bool   `json:"worktree,omitempty"`
	}{Workspace: workspace, Title: title, ProfileID: profileID, Mode: mode, Worktree: worktree}
	var out app.Session
	return out, c.doJSON(ctx, http.MethodPost, "/sessions", req, &out)
}

func (c *Client) Snapshot(ctx context.Context, sessionID string) (app.Snapshot, error) {
	var out app.Snapshot
	return out, c.doJSON(ctx, http.MethodGet, "/sessions/"+url.PathEscape(sessionID), nil, &out)
}

func (c *Client) UpdateSession(ctx context.Context, sessionID string, title *string, archived *bool) (app.Session, error) {
	req := struct {
		Title    *string `json:"title,omitempty"`
		Archived *bool   `json:"archived,omitempty"`
	}{Title: title, Archived: archived}
	var out app.Session
	return out, c.doJSON(ctx, http.MethodPatch, "/sessions/"+url.PathEscape(sessionID), req, &out)
}

func (c *Client) SessionFiles(ctx context.Context, sessionID, query string, limit int) ([]string, error) {
	q := url.Values{}
	if query != "" {
		q.Set("q", query)
	}
	if limit > 0 {
		q.Set("limit", strconv.Itoa(limit))
	}
	path := "/sessions/" + url.PathEscape(sessionID) + "/files"
	if enc := q.Encode(); enc != "" {
		path += "?" + enc
	}
	var out []string
	return out, c.doJSON(ctx, http.MethodGet, path, nil, &out)
}

func (c *Client) SelectModel(ctx context.Context, sessionID, profileID string) error {
	return c.doJSON(ctx, http.MethodPut, "/sessions/"+url.PathEscape(sessionID)+"/model",
		map[string]string{"profileId": profileID}, nil)
}

func (c *Client) SelectPermission(ctx context.Context, sessionID, permission string) error {
	return c.doJSON(ctx, http.MethodPut, "/sessions/"+url.PathEscape(sessionID)+"/permission",
		map[string]string{"permission": permission}, nil)
}

func (c *Client) SelectEffort(ctx context.Context, sessionID, effort string) error {
	return c.doJSON(ctx, http.MethodPut, "/sessions/"+url.PathEscape(sessionID)+"/effort",
		map[string]string{"effort": effort}, nil)
}

func (c *Client) SetGoal(ctx context.Context, sessionID, text, verifyCmd string) (app.Session, error) {
	var out app.Session
	return out, c.doJSON(ctx, http.MethodPut, "/sessions/"+url.PathEscape(sessionID)+"/goal",
		map[string]string{"text": text, "verifyCmd": verifyCmd}, &out)
}

func (c *Client) ClearGoal(ctx context.Context, sessionID string) (app.Session, error) {
	var out app.Session
	return out, c.doJSON(ctx, http.MethodDelete, "/sessions/"+url.PathEscape(sessionID)+"/goal", nil, &out)
}

func (c *Client) ClearSession(ctx context.Context, sessionID string) (app.ClearResult, error) {
	var out app.ClearResult
	return out, c.doJSON(ctx, http.MethodPost, "/sessions/"+url.PathEscape(sessionID)+"/clear", nil, &out)
}

func (c *Client) ContextBreakdown(ctx context.Context, sessionID string) (app.ContextBreakdown, error) {
	var out app.ContextBreakdown
	return out, c.doJSON(ctx, http.MethodGet, "/sessions/"+url.PathEscape(sessionID)+"/context", nil, &out)
}

func (c *Client) AskSideQuestion(ctx context.Context, sessionID, question string) (app.SideAnswer, error) {
	var out app.SideAnswer
	return out, c.doJSON(ctx, http.MethodPost, "/sessions/"+url.PathEscape(sessionID)+"/btw",
		map[string]string{"question": question}, &out)
}

func (c *Client) ForkSession(ctx context.Context, sessionID string, throughSeq int64, title string) (app.Session, error) {
	return c.ForkSessionWithOptions(ctx, sessionID, throughSeq, title, false, "")
}

func (c *Client) ForkSessionWithOptions(ctx context.Context, sessionID string, throughSeq int64, title string, worktree bool, branch string) (app.Session, error) {
	req := struct {
		ThroughSeq int64  `json:"throughSeq,omitempty"`
		Title      string `json:"title,omitempty"`
		Worktree   bool   `json:"worktree,omitempty"`
		Branch     string `json:"branch,omitempty"`
	}{ThroughSeq: throughSeq, Title: title, Worktree: worktree, Branch: branch}
	var out app.Session
	return out, c.doJSON(ctx, http.MethodPost, "/sessions/"+url.PathEscape(sessionID)+"/fork", req, &out)
}

func (c *Client) Reload(ctx context.Context, workspace, sessionID string) (app.ReloadResult, error) {
	req := struct {
		Workspace string `json:"workspace,omitempty"`
		SessionID string `json:"sessionId,omitempty"`
	}{Workspace: workspace, SessionID: sessionID}
	var out app.ReloadResult
	return out, c.doJSON(ctx, http.MethodPost, "/reload", req, &out)
}

func (c *Client) Triggers(ctx context.Context) ([]app.Trigger, error) {
	var out []app.Trigger
	return out, c.doJSON(ctx, http.MethodGet, "/triggers", nil, &out)
}

func (c *Client) CreateTrigger(ctx context.Context, in app.TriggerInput) (app.Trigger, error) {
	var out app.Trigger
	return out, c.doJSON(ctx, http.MethodPost, "/triggers", in, &out)
}

func (c *Client) UpdateTrigger(ctx context.Context, id string, patch app.TriggerPatch) (app.Trigger, error) {
	var out app.Trigger
	return out, c.doJSON(ctx, http.MethodPatch, "/triggers/"+url.PathEscape(id), patch, &out)
}

func (c *Client) RunTriggerNow(ctx context.Context, id string) (app.TriggerRunResult, error) {
	var out app.TriggerRunResult
	return out, c.doJSON(ctx, http.MethodPost, "/triggers/"+url.PathEscape(id)+"/run", nil, &out)
}

func (c *Client) DeleteTrigger(ctx context.Context, id string) error {
	return c.doJSON(ctx, http.MethodDelete, "/triggers/"+url.PathEscape(id), nil, nil)
}

func (c *Client) MergeWorktree(ctx context.Context, sessionID string) (string, error) {
	var out struct {
		Summary string `json:"summary"`
	}
	err := c.doJSON(ctx, http.MethodPost, "/sessions/"+url.PathEscape(sessionID)+"/worktree/merge", nil, &out)
	return out.Summary, err
}

func (c *Client) CleanupWorktree(ctx context.Context, sessionID string) (app.Session, error) {
	var out app.Session
	return out, c.doJSON(ctx, http.MethodDelete, "/sessions/"+url.PathEscape(sessionID)+"/worktree", nil, &out)
}

func (c *Client) Compact(ctx context.Context, sessionID string) (map[string]any, error) {
	return c.CompactWithInstructions(ctx, sessionID, "")
}

func (c *Client) CompactWithInstructions(ctx context.Context, sessionID, instructions string) (map[string]any, error) {
	var body any
	if strings.TrimSpace(instructions) != "" {
		body = map[string]string{"instructions": strings.TrimSpace(instructions)}
	}
	var out map[string]any
	return out, c.doJSON(ctx, http.MethodPost, "/sessions/"+url.PathEscape(sessionID)+"/compact", body, &out)
}

func (c *Client) RewindStatus(ctx context.Context, sessionID string) (app.RewindStatus, error) {
	var out app.RewindStatus
	return out, c.doJSON(ctx, http.MethodGet, "/sessions/"+url.PathEscape(sessionID)+"/rewind", nil, &out)
}

func (c *Client) Rewind(ctx context.Context, sessionID string, req app.RewindRequest) (app.RewindResult, error) {
	var out app.RewindResult
	return out, c.doJSON(ctx, http.MethodPost, "/sessions/"+url.PathEscape(sessionID)+"/rewind", req, &out)
}

func (c *Client) Submit(ctx context.Context, sessionID, submissionID, input string, attachments []app.AttachmentInput) (app.Run, error) {
	req := struct {
		SubmissionID string                `json:"submissionId"`
		Input        string                `json:"input"`
		Attachments  []app.AttachmentInput `json:"attachments,omitempty"`
	}{SubmissionID: submissionID, Input: input, Attachments: attachments}
	var out app.Run
	return out, c.doJSON(ctx, http.MethodPost, "/sessions/"+url.PathEscape(sessionID)+"/runs", req, &out)
}

func (c *Client) AddInput(ctx context.Context, runID, submissionID, input, kind string, attachments []app.AttachmentInput) (app.RunInput, error) {
	req := struct {
		SubmissionID string                `json:"submissionId"`
		Input        string                `json:"input"`
		Kind         string                `json:"kind,omitempty"`
		Attachments  []app.AttachmentInput `json:"attachments,omitempty"`
	}{SubmissionID: submissionID, Input: input, Kind: kind, Attachments: attachments}
	var out app.RunInput
	return out, c.doJSON(ctx, http.MethodPost, "/runs/"+url.PathEscape(runID)+"/inputs", req, &out)
}

func (c *Client) WithdrawInput(ctx context.Context, runID string, inputID int64) (app.RunInput, error) {
	var out app.RunInput
	return out, c.doJSON(ctx, http.MethodDelete, fmt.Sprintf("/runs/%s/inputs/%d", url.PathEscape(runID), inputID), nil, &out)
}

func (c *Client) CancelRun(ctx context.Context, runID string) error {
	return c.doJSON(ctx, http.MethodPost, "/runs/"+url.PathEscape(runID)+"/cancel", nil, nil)
}

func (c *Client) AnswerApproval(ctx context.Context, approvalID string, ans app.ApprovalAnswer) (app.Approval, error) {
	var out app.Approval
	return out, c.doJSON(ctx, http.MethodPost, "/approvals/"+url.PathEscape(approvalID), ans, &out)
}

func (c *Client) ToolLog(ctx context.Context, sessionID, callID string) (app.ToolLog, error) {
	var out app.ToolLog
	path := "/sessions/" + url.PathEscape(sessionID) + "/tools/" + url.PathEscape(callID) + "/output"
	return out, c.doJSON(ctx, http.MethodGet, path, nil, &out)
}

func (c *Client) Diff(ctx context.Context, sessionID string) (string, error) {
	var out struct {
		Diff string `json:"diff"`
	}
	err := c.doJSON(ctx, http.MethodGet, "/sessions/"+url.PathEscape(sessionID)+"/diff", nil, &out)
	return out.Diff, err
}

func (c *Client) AgentSnapshot(ctx context.Context, sessionID, agentID string) (app.SubagentSnapshot, error) {
	var out app.SubagentSnapshot
	path := "/sessions/" + url.PathEscape(sessionID) + "/agents/" + url.PathEscape(agentID)
	return out, c.doJSON(ctx, http.MethodGet, path, nil, &out)
}

func (c *Client) SendAgentInput(ctx context.Context, sessionID, agentID, submissionID, input, kind string) error {
	req := struct {
		SubmissionID string `json:"submissionId"`
		Input        string `json:"input"`
		Kind         string `json:"kind,omitempty"`
	}{SubmissionID: submissionID, Input: input, Kind: kind}
	path := "/sessions/" + url.PathEscape(sessionID) + "/agents/" + url.PathEscape(agentID) + "/inputs"
	return c.doJSON(ctx, http.MethodPost, path, req, nil)
}

func (c *Client) AgentRoles(ctx context.Context, workspace, sessionID string) ([]app.AgentRoleInfo, error) {
	q := url.Values{}
	if workspace != "" {
		q.Set("workspace", workspace)
	}
	if sessionID != "" {
		q.Set("session", sessionID)
	}
	path := "/agents/roles"
	if enc := q.Encode(); enc != "" {
		path += "?" + enc
	}
	var out []app.AgentRoleInfo
	return out, c.doJSON(ctx, http.MethodGet, path, nil, &out)
}

func (c *Client) Profiles(ctx context.Context) (ProfilesResponse, error) {
	var out ProfilesResponse
	return out, c.doJSON(ctx, http.MethodGet, "/providers", nil, &out)
}

type profilePayload struct {
	Profile  app.Profile `json:"profile"`
	Key      string      `json:"key,omitempty"`
	ClearKey bool        `json:"clearKey,omitempty"`
}

func (c *Client) SaveProfile(ctx context.Context, p app.Profile, key string, clearKey bool) (app.Profile, error) {
	var out app.Profile
	return out, c.doJSON(ctx, http.MethodPut, "/providers", profilePayload{Profile: p, Key: key, ClearKey: clearKey}, &out)
}

func (c *Client) SetDefaultProfile(ctx context.Context, profileID string) error {
	return c.doJSON(ctx, http.MethodPut, "/providers/default", map[string]string{"profileId": profileID}, nil)
}

func (c *Client) ProbeProfile(ctx context.Context, p app.Profile, key string, clearKey bool) (app.Probe, error) {
	var out app.Probe
	return out, c.doJSON(ctx, http.MethodPost, "/providers/probe", profilePayload{Profile: p, Key: key, ClearKey: clearKey}, &out)
}

func (c *Client) ListModels(ctx context.Context, p app.Profile, key string, clearKey bool) ([]string, error) {
	var out []string
	return out, c.doJSON(ctx, http.MethodPost, "/providers/models", profilePayload{Profile: p, Key: key, ClearKey: clearKey}, &out)
}

func (c *Client) MCPServers(ctx context.Context, workspace, sessionID string) ([]app.MCPServer, error) {
	q := url.Values{}
	if workspace != "" {
		q.Set("workspace", workspace)
	}
	if sessionID != "" {
		q.Set("session", sessionID)
	}
	path := "/mcp/servers"
	if enc := q.Encode(); enc != "" {
		path += "?" + enc
	}
	var out []app.MCPServer
	return out, c.doJSON(ctx, http.MethodGet, path, nil, &out)
}

func (c *Client) SaveMCPServers(ctx context.Context, servers []app.MCPServer) error {
	return c.doJSON(ctx, http.MethodPut, "/mcp/servers", map[string]any{"servers": servers}, nil)
}

func (c *Client) UpdateMCPServer(ctx context.Context, name string, enabled bool) (app.MCPServer, error) {
	var out app.MCPServer
	return out, c.doJSON(ctx, http.MethodPatch, "/mcp/servers/"+url.PathEscape(name),
		map[string]bool{"enabled": enabled}, &out)
}

func (c *Client) MCPHealth(ctx context.Context, workspace, sessionID string) ([]app.MCPServerStatus, error) {
	q := url.Values{}
	if workspace != "" {
		q.Set("workspace", workspace)
	}
	if sessionID != "" {
		q.Set("session", sessionID)
	}
	path := "/mcp/health"
	if enc := q.Encode(); enc != "" {
		path += "?" + enc
	}
	var out []app.MCPServerStatus
	return out, c.doJSON(ctx, http.MethodGet, path, nil, &out)
}

func (c *Client) MCPPrompts(ctx context.Context, workspace, sessionID string) (app.MCPPromptList, error) {
	q := url.Values{}
	if workspace != "" {
		q.Set("workspace", workspace)
	}
	if sessionID != "" {
		q.Set("session", sessionID)
	}
	path := "/mcp/prompts"
	if enc := q.Encode(); enc != "" {
		path += "?" + enc
	}
	var out app.MCPPromptList
	return out, c.doJSON(ctx, http.MethodGet, path, nil, &out)
}

func (c *Client) ExpandMCPPrompt(ctx context.Context, workspace, sessionID, serverName, name, rawArgs string) (app.ExpandedMCPPrompt, error) {
	var out app.ExpandedMCPPrompt
	return out, c.doJSON(ctx, http.MethodPost, "/mcp/prompts/expand", map[string]any{
		"workspace": workspace,
		"sessionId": sessionID,
		"server":    serverName,
		"name":      name,
		"rawArgs":   rawArgs,
	}, &out)
}

func (c *Client) StartMCPOAuth(ctx context.Context, workspace, sessionID, name string) (app.MCPOAuthStart, error) {
	var out app.MCPOAuthStart
	return out, c.doJSON(ctx, http.MethodPost, "/mcp/servers/"+url.PathEscape(name)+"/oauth/start", map[string]string{
		"workspace": workspace,
		"sessionId": sessionID,
	}, &out)
}

func (c *Client) WaitMCPOAuth(ctx context.Context, name, state string) (app.MCPOAuthStatus, error) {
	var out app.MCPOAuthStatus
	return out, c.doJSON(ctx, http.MethodPost, "/mcp/servers/"+url.PathEscape(name)+"/oauth/wait", map[string]string{
		"state": state,
	}, &out)
}

func (c *Client) Extensions(ctx context.Context, workspace, sessionID string) ([]app.ExtensionInfo, error) {
	q := url.Values{}
	if workspace != "" {
		q.Set("workspace", workspace)
	}
	if sessionID != "" {
		q.Set("session", sessionID)
	}
	path := "/extensions"
	if enc := q.Encode(); enc != "" {
		path += "?" + enc
	}
	var out []app.ExtensionInfo
	return out, c.doJSON(ctx, http.MethodGet, path, nil, &out)
}

func (c *Client) Skills(ctx context.Context, workspace, sessionID string) ([]app.SkillInfo, error) {
	q := url.Values{}
	if workspace != "" {
		q.Set("workspace", workspace)
	}
	if sessionID != "" {
		q.Set("session", sessionID)
	}
	path := "/skills"
	if enc := q.Encode(); enc != "" {
		path += "?" + enc
	}
	var out []app.SkillInfo
	return out, c.doJSON(ctx, http.MethodGet, path, nil, &out)
}

func (c *Client) ExpandSkill(ctx context.Context, workspace, sessionID, name, args string) (app.ExpandedSkill, error) {
	var out app.ExpandedSkill
	return out, c.doJSON(ctx, http.MethodPost, "/skills/expand", map[string]string{
		"workspace": workspace,
		"sessionId": sessionID,
		"name":      name,
		"args":      args,
	}, &out)
}

func (c *Client) CostReport(ctx context.Context, workspace, sessionID string) (app.CostReport, error) {
	q := url.Values{}
	if workspace != "" {
		q.Set("workspace", workspace)
	}
	if sessionID != "" {
		q.Set("session", sessionID)
	}
	path := "/cost"
	if enc := q.Encode(); enc != "" {
		path += "?" + enc
	}
	var out app.CostReport
	return out, c.doJSON(ctx, http.MethodGet, path, nil, &out)
}

func (c *Client) MemoryOverview(ctx context.Context, workspace, sessionID string) (app.MemoryOverview, error) {
	q := url.Values{}
	if workspace != "" {
		q.Set("workspace", workspace)
	}
	if sessionID != "" {
		q.Set("session", sessionID)
	}
	path := "/memory"
	if enc := q.Encode(); enc != "" {
		path += "?" + enc
	}
	var out app.MemoryOverview
	return out, c.doJSON(ctx, http.MethodGet, path, nil, &out)
}

func (c *Client) SaveMemoryEntry(ctx context.Context, in app.MemorySaveInput) (app.MemoryEntry, error) {
	var out app.MemoryEntry
	return out, c.doJSON(ctx, http.MethodPost, "/memory", in, &out)
}

func (c *Client) Doctor(ctx context.Context, workspace, sessionID string) (app.DoctorReport, error) {
	q := url.Values{}
	if workspace != "" {
		q.Set("workspace", workspace)
	}
	if sessionID != "" {
		q.Set("session", sessionID)
	}
	path := "/doctor"
	if enc := q.Encode(); enc != "" {
		path += "?" + enc
	}
	var out app.DoctorReport
	return out, c.doJSON(ctx, http.MethodGet, path, nil, &out)
}

// StreamSessionEvents subscribes to GET /v1/sessions/{id}/events?after={after}.
func (c *Client) StreamSessionEvents(ctx context.Context, sessionID string, after int64, onEvent func(app.Event), onPartial func(app.Partial)) error {
	return c.streamEvents(ctx, "/sessions/"+url.PathEscape(sessionID), after, onEvent, onPartial)
}

// StreamAgentEvents subscribes to GET /v1/sessions/{id}/agents/{agent}/events?after={after}.
func (c *Client) StreamAgentEvents(ctx context.Context, sessionID, agentID string, after int64, onEvent func(app.Event), onPartial func(app.Partial)) error {
	path := "/sessions/" + url.PathEscape(sessionID) + "/agents/" + url.PathEscape(agentID)
	return c.streamEvents(ctx, path, after, onEvent, onPartial)
}

func (c *Client) streamEvents(ctx context.Context, basePath string, after int64, onEvent func(app.Event), onPartial func(app.Partial)) error {
	path := fmt.Sprintf("%s/events?after=%d", basePath, after)
	resp, err := c.doRequest(ctx, c.streamHTTP, http.MethodGet, path, nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	reader := bufio.NewReaderSize(resp.Body, 16<<10)
	var eventName string
	var dataLines []string
	blockBytes := 0

	flush := func() error {
		if len(dataLines) == 0 {
			eventName = ""
			blockBytes = 0
			return nil
		}
		payload := strings.Join(dataLines, "\n")
		kind := eventName
		dataLines = dataLines[:0]
		eventName = ""
		blockBytes = 0

		if kind == "partial" {
			var p app.Partial
			if err := json.Unmarshal([]byte(payload), &p); err != nil {
				return fmt.Errorf("invalid partial event: %w", err)
			}
			if onPartial != nil {
				onPartial(p)
			}
			return nil
		}
		var ev app.Event
		if err := json.Unmarshal([]byte(payload), &ev); err != nil {
			return fmt.Errorf("invalid session event: %w", err)
		}
		if onEvent != nil {
			onEvent(ev)
		}
		return nil
	}

	for {
		line, err := reader.ReadString('\n')
		if len(line) > 0 {
			blockBytes += len(line)
			if blockBytes > maxSSEBlockBytes {
				return errors.New("daemon event payload exceeded limit")
			}
			line = strings.TrimRight(line, "\r\n")
			switch {
			case line == "":
				if ferr := flush(); ferr != nil {
					return ferr
				}
			case strings.HasPrefix(line, ":"):
				// Keepalive comment.
			case strings.HasPrefix(line, "event:"):
				eventName = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
			case strings.HasPrefix(line, "data:"):
				val := strings.TrimPrefix(line, "data:")
				if strings.HasPrefix(val, " ") {
					val = val[1:]
				}
				dataLines = append(dataLines, val)
			}
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				return flush()
			}
			return err
		}
	}
}

func (c *Client) Config(ctx context.Context, workspace, sessionID string) (config.Resolved, error) {
	q := url.Values{}
	if strings.TrimSpace(sessionID) != "" {
		q.Set("session", sessionID)
	} else if strings.TrimSpace(workspace) != "" {
		q.Set("workspace", workspace)
	}
	var out config.Resolved
	return out, c.doJSON(ctx, http.MethodGet, "/config?"+q.Encode(), nil, &out)
}

func (c *Client) PatchConfig(ctx context.Context, scope, workspace string, patch map[string]any) (config.Resolved, error) {
	var out config.Resolved
	return out, c.doJSON(ctx, http.MethodPatch, "/config", map[string]any{
		"scope":     scope,
		"workspace": workspace,
		"patch":     patch,
	}, &out)
}

func (c *Client) WorkspaceTrust(ctx context.Context, workspace string) (app.WorkspaceTrust, error) {
	q := url.Values{}
	q.Set("workspace", workspace)
	var out app.WorkspaceTrust
	return out, c.doJSON(ctx, http.MethodGet, "/workspaces/trust?"+q.Encode(), nil, &out)
}

func (c *Client) SetWorkspaceTrust(ctx context.Context, workspace string, trusted bool) (app.WorkspaceTrust, error) {
	var out app.WorkspaceTrust
	return out, c.doJSON(ctx, http.MethodPut, "/workspaces/trust", map[string]any{
		"workspace": workspace,
		"trusted":   trusted,
	}, &out)
}

// CleanText strips ANSI escape sequences and C0/C1 control characters from external model/tool text.
func CleanText(s string) string {
	stripped := text.StripANSI(s)
	if strings.IndexByte(stripped, '\r') >= 0 {
		stripped = strings.ReplaceAll(stripped, "\r\n", "\n")
	}
	if !strings.ContainsFunc(stripped, isUnsafeControl) {
		return stripped
	}
	var sb strings.Builder
	sb.Grow(len(stripped))
	for _, r := range stripped {
		if r == '\n' || r == '\t' || !isUnsafeControl(r) {
			if utf8.ValidRune(r) {
				sb.WriteRune(r)
			}
		}
	}
	return sb.String()
}

func isUnsafeControl(r rune) bool {
	if r == '\n' || r == '\t' {
		return false
	}
	return (r >= 0 && r < 0x20) || (r >= 0x7f && r <= 0x9f)
}
