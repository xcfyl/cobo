package app

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"

	"github.com/xcfyl/cobo/internal/agent"
	"github.com/xcfyl/cobo/internal/app/model"
	"github.com/xcfyl/cobo/internal/app/run"
	"github.com/xcfyl/cobo/internal/app/session"
	"github.com/xcfyl/cobo/internal/config"
)

type ToolFactory interface {
	run.ToolFactory
	RunPreflight(ctx context.Context, workspace, command string, opts TriggerPreflightOptions) (string, bool, error)
	Diff(ctx context.Context, workspace string) (string, error)
	ListFiles(ctx context.Context, workspace, query string, limit int) ([]string, error)
	RestoreCheckpoints(ctx context.Context, workspace string, manifests []string, blobs BlobStore) (restored []string, removed []string, err error)
	CreateWorktree(ctx context.Context, repoDir, label string) (worktreePath, repoRoot, branch string, err error)
	MergeWorktree(ctx context.Context, repoRoot, worktreePath, branch string) (string, error)
	RemoveWorktree(ctx context.Context, repoRoot, worktreePath, branch string) error
	MCPHealth(ctx context.Context, workspace string, global []MCPServer, opts MCPReadOptions) ([]MCPServerStatus, error)
	ListMCPServers(workspace string, global []MCPServer) ([]MCPServer, error)
	ListMCPResources(ctx context.Context, workspace string, global []MCPServer, opts MCPReadOptions, serverFilter string) (MCPResourceList, error)
	ReadMCPResource(ctx context.Context, workspace string, global []MCPServer, opts MCPReadOptions, serverName, uri string) (MCPResourceContent, error)
	ListMCPPrompts(ctx context.Context, workspace string, global []MCPServer, opts MCPReadOptions, serverFilter string) (MCPPromptList, error)
	ExpandMCPPrompt(ctx context.Context, workspace string, global []MCPServer, opts MCPReadOptions, serverName, promptName string, args map[string]string, rawArgs string) (ExpandedMCPPrompt, error)
	StartMCPOAuth(ctx context.Context, workspace string, global []MCPServer, trustProject bool, name string) (MCPOAuthStart, error)
	WaitMCPOAuth(ctx context.Context, name, state string) (MCPOAuthStatus, error)
	LogoutMCPOAuth(workspace string, global []MCPServer, trustProject bool, name string) error
	ListExtensions(workspace string) ([]ExtensionInfo, error)
	ListSkills(workspace string, trustProject bool) ([]SkillInfo, error)
	ExpandSkill(workspace, name, args string, trustProject bool) (ExpandedSkill, error)
	InspectMemory(workspace string, maxIndexBytes int) (MemoryOverview, error)
	SaveMemory(workspace, scope, file, content string, appendMode bool) (MemoryEntry, error)
	ContextStatic(ctx context.Context, workspace string, globalMCP []MCPServer, mcpOpts MCPReadOptions, memoryEnabled bool, memoryMaxBytes int, deferBuiltins bool) ContextStaticInfo
	ProbeEnvironment() EnvProbe
}

// Service coordinates the session, model and run use-case services and serves
// session snapshots and workspace diffs.
type Service struct {
	sessions       *session.Service
	models         *model.Service
	runs           *run.Service
	sessionHistory sessionHistoryStore
	blobs          BlobStore
	settings       model.Settings
	tools          ToolFactory
	homeDir        string
	configMu       sync.Mutex
}

// ActiveRunCount returns the number of runs currently executing in cobod.
func (s *Service) ActiveRunCount() int {
	if s == nil || s.runs == nil {
		return 0
	}
	return s.runs.ActiveCount()
}

func New(store Store, models ModelFactory, credentials Credentials, tools ToolFactory) *Service {
	modelSvc := model.New(store, store, models, credentials)
	sessionSvc := session.New(store, modelSvc)
	s := &Service{
		sessions:       sessionSvc,
		models:         modelSvc,
		sessionHistory: store,
		blobs:          store,
		settings:       store,
		tools:          tools,
	}
	s.runs = run.New(store, store, modelSvc, tools, func() ([]MCPServer, ToolPolicy, error) {
		servers, err := s.MCPServers()
		if err != nil {
			return nil, ToolPolicy{}, err
		}
		policy, err := s.ToolPolicy()
		return servers, policy, err
	}, func(rule string) error {
		policy, err := s.ToolPolicy()
		if err != nil {
			return err
		}
		policy.Allow = append(policy.Allow, rule)
		return s.SaveToolPolicy(policy)
	})
	s.runs.SetWorkspaceConfigProvider(func(workspace string) run.WorkspaceConfig {
		st, _ := s.WorkspaceTrustStatus(workspace)
		res := config.Resolved{Effective: config.Defaults()}
		if s.homeDir != "" {
			if loaded, err := config.Load(config.LoadOptions{
				HomeDir:      s.homeDir,
				Workspace:    workspace,
				TrustProject: st.Trusted,
			}); err == nil {
				res = loaded
			}
		}
		return run.WorkspaceConfig{
			HomeDir:          s.homeDir,
			Resolved:         res,
			Trusted:          st.Trusted,
			HasProjectConfig: st.HasProject,
		}
	})
	s.runs.SetSessionPermissionProvider(func(sessionID string) string {
		if entry, err := s.sessions.Get(sessionID); err == nil {
			return entry.Mode
		}
		return ""
	})
	s.runs.SetSessionEffortProvider(func(sessionID string) string {
		if entry, err := s.sessions.Get(sessionID); err == nil {
			return entry.Effort
		}
		return ""
	})
	s.runs.SetSessionGoalProvider(func(sessionID string) (string, string) {
		if entry, err := s.sessions.Get(sessionID); err == nil {
			return entry.Goal, entry.GoalVerify
		}
		return "", ""
	})
	return s
}

func (s *Service) Sessions(filter SessionListFilter) ([]Session, error) {
	return s.sessions.List(filter)
}
func (s *Service) NewSession(ctx context.Context, dir, title, profile, mode string, worktree bool) (Session, error) {
	if strings.TrimSpace(profile) != "" {
		if resolved, err := s.models.ResolveProfile(profile); err == nil {
			profile = resolved.ID
		}
	}
	if !worktree {
		return s.sessions.Create(dir, title, profile, mode)
	}
	root, cleanTitle, cleanProfile, cleanMode, err := s.sessions.ValidateCreate(dir, title, profile, mode)
	if err != nil {
		return Session{}, err
	}
	wtPath, repoRoot, branch, err := s.tools.CreateWorktree(ctx, root, cleanTitle)
	if err != nil {
		return Session{}, InputError(err.Error())
	}
	entry, err := s.sessions.CreateWithMeta(wtPath, cleanTitle, cleanProfile, cleanMode, session.CreateMeta{
		WorktreeRepo:   repoRoot,
		WorktreeBranch: branch,
	})
	if err != nil {
		_ = s.tools.RemoveWorktree(ctx, repoRoot, wtPath, branch)
		return Session{}, err
	}
	return entry, nil
}
func (s *Service) ForkSession(sessionID string, throughSeq int64, title string) (Session, error) {
	return s.ForkSessionWithOptions(context.Background(), sessionID, throughSeq, title, false, "")
}

// ForkSessionWithOptions forks a session at throughSeq (0 = latest).
// When worktree is true, an isolated Git worktree is provisioned from the source
// workspace (or its worktreeRepo root) so both conversation and files diverge safely.
func (s *Service) ForkSessionWithOptions(ctx context.Context, sessionID string, throughSeq int64, title string, worktree bool, branchLabel string) (Session, error) {
	title = strings.TrimSpace(title)
	if len(title) > 200 {
		return Session{}, InputError("session title must be at most 200 characters")
	}
	if !worktree {
		return s.sessionHistory.ForkSessionWithMeta(sessionID, throughSeq, title, "", "", "")
	}
	source, err := s.sessions.Get(sessionID)
	if err != nil {
		return Session{}, err
	}
	repoBase := source.Workspace
	if source.WorktreeRepo != "" {
		repoBase = source.WorktreeRepo
	}
	label := strings.TrimSpace(branchLabel)
	if label == "" {
		label = title
	}
	if label == "" {
		label = source.Title + "-fork"
	}
	wtPath, repoRoot, branch, err := s.tools.CreateWorktree(ctx, repoBase, label)
	if err != nil {
		return Session{}, InputError(err.Error())
	}
	forked, err := s.sessionHistory.ForkSessionWithMeta(sessionID, throughSeq, title, wtPath, repoRoot, branch)
	if err != nil {
		_ = s.tools.RemoveWorktree(ctx, repoRoot, wtPath, branch)
		return Session{}, err
	}
	return forked, nil
}
func (s *Service) MergeWorktree(ctx context.Context, sessionID string) (string, error) {
	entry, err := s.sessions.Get(sessionID)
	if err != nil {
		return "", err
	}
	if entry.WorktreeRepo == "" || entry.WorktreeBranch == "" {
		return "", InputError("session does not use a Git worktree")
	}
	release, err := s.runs.ReserveWorkspace(entry.Workspace)
	if err != nil {
		return "", err
	}
	defer release()
	releaseRepo, err := s.runs.ReserveWorkspace(entry.WorktreeRepo)
	if err != nil {
		return "", err
	}
	defer releaseRepo()
	active, err := s.sessionHistory.HasActiveRun(sessionID)
	if err != nil {
		return "", err
	}
	if active {
		return "", ErrConflict
	}
	summary, err := s.tools.MergeWorktree(ctx, entry.WorktreeRepo, entry.Workspace, entry.WorktreeBranch)
	if err != nil {
		return "", InputError(err.Error())
	}
	return summary, nil
}
func (s *Service) CleanupWorktree(ctx context.Context, sessionID string) (Session, error) {
	entry, err := s.sessions.Get(sessionID)
	if err != nil {
		return Session{}, err
	}
	if entry.WorktreeRepo == "" || entry.WorktreeBranch == "" {
		return Session{}, InputError("session does not use a Git worktree")
	}
	release, err := s.runs.ReserveWorkspace(entry.Workspace)
	if err != nil {
		return Session{}, err
	}
	defer release()
	active, err := s.sessionHistory.HasActiveRun(sessionID)
	if err != nil {
		return Session{}, err
	}
	if active {
		return Session{}, ErrConflict
	}
	if err := s.tools.RemoveWorktree(ctx, entry.WorktreeRepo, entry.Workspace, entry.WorktreeBranch); err != nil {
		return Session{}, err
	}
	archived := true
	return s.sessions.Update(sessionID, nil, &archived)
}
func (s *Service) UpdateSession(id string, title *string, archived *bool) (Session, error) {
	return s.sessions.Update(id, title, archived)
}
func (s *Service) SelectProfile(sessionID, profileID string) error {
	return s.sessions.SelectProfile(sessionID, profileID)
}
func (s *Service) SelectPermission(sessionID, permission string) error {
	if err := s.sessions.SelectPermission(sessionID, permission); err != nil {
		return err
	}
	s.runs.NotifySessionPermission(sessionID, permission)
	return nil
}
func (s *Service) SelectEffort(sessionID, effort string) error {
	if err := s.sessions.SelectEffort(sessionID, effort); err != nil {
		return err
	}
	s.runs.NotifySessionEffort(sessionID, effort)
	return nil
}
func (s *Service) SetGoal(sessionID, text, verifyCmd string) (Session, error) {
	sess, err := s.sessions.SetGoal(sessionID, text, verifyCmd)
	if err != nil {
		return Session{}, err
	}
	s.runs.NotifySessionGoal(sessionID, sess.Goal, sess.GoalVerify)
	return sess, nil
}
func (s *Service) ClearGoal(sessionID string) (Session, error) {
	sess, err := s.sessions.ClearGoal(sessionID)
	if err != nil {
		return Session{}, err
	}
	s.runs.NotifySessionGoal(sessionID, "", "")
	return sess, nil
}
func (s *Service) CheckSession(id string) error { return s.sessions.Check(id) }
func (s *Service) SessionFiles(ctx context.Context, sessionID, query string, limit int) ([]string, error) {
	entry, err := s.sessions.Get(sessionID)
	if err != nil {
		return nil, err
	}
	return s.tools.ListFiles(ctx, entry.Workspace, query, limit)
}

func (s *Service) Snapshot(id string) (Snapshot, error) {
	var snap Snapshot
	var err error
	s.runs.WithSessionProgressRLock(id, func(partial Partial) {
		snap, err = s.sessionHistory.Snapshot(id)
		if err == nil {
			snap.Partial = partial
		}
	})
	return snap, err
}

func (s *Service) Events(id string, after int64) ([]Event, error) {
	return s.sessionHistory.Events(id, after)
}

// WatchEvents returns a coalesced wakeup channel when the store supports notifications.
func (s *Service) WatchEvents(id string) (<-chan struct{}, func()) {
	if watcher, ok := s.sessionHistory.(interface {
		WatchEvents(string) (<-chan struct{}, func())
	}); ok {
		return watcher.WatchEvents(id)
	}
	return nil, func() {}
}

func (s *Service) SessionEvents(id string, after int64) ([]Event, Partial, error) {
	var events []Event
	var partial Partial
	var err error
	s.runs.WithSessionProgressRLock(id, func(current Partial) {
		events, err = s.sessionHistory.Events(id, after)
		partial = current
	})
	return events, partial, err
}

func (s *Service) CheckAgent(session, id string) error {
	_, err := s.sessionHistory.SubagentStatus(session, id)
	return err
}

func (s *Service) SendAgentInput(session, id, submission, input, kind string) error {
	return s.runs.SendSubagentInput(session, id, submission, input, kind)
}

func (s *Service) AgentSnapshot(session, id string) (SubagentSnapshot, error) {
	var snapshot SubagentSnapshot
	var err error
	s.runs.WithSessionProgressRLock(id, func(partial Partial) {
		snapshot, err = s.sessionHistory.SubagentSnapshot(session, id)
		snapshot.Partial = partial
	})
	return snapshot, err
}

func (s *Service) AgentEvents(session, id string, after int64) ([]Event, Partial, error) {
	var events []Event
	var partial Partial
	var err error
	s.runs.WithSessionProgressRLock(id, func(current Partial) {
		events, err = s.sessionHistory.SubagentEvents(session, id, after)
		partial = current
	})
	return events, partial, err
}

func (s *Service) ToolLog(sessionID, callID string) (ToolLog, error) {
	return s.sessionHistory.ToolLog(sessionID, callID)
}

func (s *Service) Partial(sessionID string) Partial {
	return s.runs.Partial(sessionID)
}

func (s *Service) Diff(ctx context.Context, id string) (string, error) {
	entry, err := s.sessions.Get(id)
	if err != nil {
		return "", err
	}
	return s.tools.Diff(ctx, entry.Workspace)
}

func (s *Service) Compact(ctx context.Context, sessionID string) (Compaction, error) {
	return s.CompactWithInstructions(ctx, sessionID, "")
}

func (s *Service) CompactWithInstructions(ctx context.Context, sessionID, instructions string) (Compaction, error) {
	entry, err := s.sessions.Get(sessionID)
	if err != nil {
		return Compaction{}, err
	}
	latestRun, cp, history, err := s.sessionHistory.CompactionState(sessionID)
	if err != nil {
		return Compaction{}, err
	}
	if len(history) == 0 {
		return Compaction{}, InputError("nothing new to compact since last compaction")
	}
	profileID := entry.ProfileID
	if profileID == "" {
		profileID, err = s.models.DefaultID()
		if err != nil {
			return Compaction{}, err
		}
	}
	if profileID == "" {
		return Compaction{}, InputError("configure a model provider first")
	}
	p, err := s.models.Profile(profileID)
	if err != nil {
		return Compaction{}, err
	}
	compactProf := p
	if s.homeDir != "" {
		if cfg, cfgErr := s.Config(entry.Workspace, ""); cfgErr == nil && strings.TrimSpace(cfg.Effective.CompactModel) != "" {
			if resolved, rErr := s.models.ResolveProfile(cfg.Effective.CompactModel); rErr == nil {
				compactProf = resolved
			}
		}
	}
	m, err := s.models.Open(compactProf)
	if err != nil {
		return Compaction{}, err
	}
	budget := max(2048, p.Context-p.Output)
	next, stats, err := agent.CompactNowWithOptions(ctx, m, "", nil, history, cp, budget, instructions, run.UpdateWorkLedger)
	if err != nil {
		if errors.Is(err, agent.ErrNothingToCompact) {
			return Compaction{}, InputError("nothing new to compact since last compaction")
		}
		return Compaction{}, err
	}
	return s.sessionHistory.CompactSession(sessionID, latestRun, next, stats)
}

func (s *Service) Submit(sessionID, submission, input string, attachments []AttachmentInput) (Run, error) {
	entry, err := s.sessions.Get(sessionID)
	if err != nil {
		return Run{}, err
	}
	resolved, err := resolveAttachments(entry.Workspace, attachments)
	if err != nil {
		return Run{}, err
	}
	profileID := entry.ProfileID
	if profileID == "" {
		profileID, err = s.models.DefaultID()
		if err != nil {
			return Run{}, err
		}
	}
	if profileID == "" {
		return Run{}, InputError("configure a model provider first")
	}
	p, err := s.models.Profile(profileID)
	if err != nil {
		return Run{}, err
	}
	if name, args, ok := run.ParseSlashSkill(input); ok {
		exp, err := s.ExpandSkill(entry.Workspace, sessionID, name, args)
		if err != nil {
			return Run{}, err
		}
		if ref := strings.TrimSpace(exp.Model); ref != "" {
			if _, err := s.models.ResolveProfile(ref); err != nil {
				return Run{}, InputError("skill " + name + " model " + ref + ": " + err.Error())
			}
		}
	}
	if expanded, isMCPPrompt, err := s.expandSlashMCPPrompt(entry.Workspace, sessionID, input); isMCPPrompt {
		if err != nil {
			return Run{}, err
		}
		input = expanded
	}
	return s.runs.Submit(entry.Workspace, sessionID, submission, input, resolved, p)
}

func (s *Service) AddInput(runID, submission, input, kind string, attachments []AttachmentInput) (RunInput, error) {
	var resolved []agent.Attachment
	if len(attachments) > 0 {
		r, err := s.runs.Run(runID)
		if err != nil {
			return RunInput{}, err
		}
		entry, err := s.sessions.Get(r.SessionID)
		if err != nil {
			return RunInput{}, err
		}
		resolved, err = resolveAttachments(entry.Workspace, attachments)
		if err != nil {
			return RunInput{}, err
		}
	}
	return s.runs.AddInput(runID, submission, input, kind, resolved)
}

func (s *Service) WithdrawInput(runID string, inputID int64) (RunInput, error) {
	return s.runs.WithdrawInput(runID, inputID)
}

func (s *Service) AnswerApproval(id string, ans ApprovalAnswer) (Approval, error) {
	return s.runs.AnswerApproval(id, ans)
}

func (s *Service) RewindCheckpoints(sessionID string) ([]RewindCheckpoint, error) {
	if err := s.sessions.Check(sessionID); err != nil {
		return nil, err
	}
	return s.sessionHistory.RewindCheckpoints(sessionID)
}

func (s *Service) RewindStatus(ctx context.Context, sessionID string) (RewindStatus, error) {
	entry, err := s.sessions.Get(sessionID)
	if err != nil {
		return RewindStatus{}, err
	}
	items, err := s.sessionHistory.RewindCheckpoints(sessionID)
	if err != nil {
		return RewindStatus{}, err
	}
	if len(items) != 0 {
		return RewindStatus{Checkpoints: items, State: "ready"}, nil
	}
	status := RewindStatus{Checkpoints: []RewindCheckpoint{}, State: "empty"}
	cfg, err := s.Config(entry.Workspace, "")
	if err != nil {
		return RewindStatus{}, err
	}
	if enabled := cfg.Effective.Snapshot; enabled != nil && !*enabled {
		status.State = "disabled"
		return status, nil
	}
	snapshots, err := s.tools.UndoSnapshots(ctx, entry.Workspace)
	if err != nil {
		return RewindStatus{}, err
	}
	if snapshots == nil {
		status.State = "unsupported"
	}
	return status, nil
}

func (s *Service) Rewind(ctx context.Context, sessionID string, req RewindRequest) (RewindResult, error) {
	entry, err := s.sessions.Get(sessionID)
	if err != nil {
		return RewindResult{}, err
	}
	target := strings.ToLower(strings.TrimSpace(req.Target))
	scope := strings.ToLower(strings.TrimSpace(req.Scope))
	runID := strings.TrimSpace(req.RunID)
	if target == "" {
		if req.ThroughSeq > 0 && runID == "" && scope == "" {
			target = "conversation"
		} else {
			target = "files"
		}
	}
	if target != "files" && target != "conversation" && target != "both" {
		return RewindResult{}, InputError("select a supported rewind target (files, conversation, or both)")
	}
	if scope == "" {
		scope = "run"
	}
	if scope != "run" && scope != "turn" {
		return RewindResult{}, InputError("select a supported rewind scope (run or turn)")
	}
	release, err := s.runs.ReserveWorkspace(entry.Workspace)
	if err != nil {
		return RewindResult{}, err
	}
	defer release()

	var (
		checkpointID  int64
		targetRunID   string
		checkpointSeq int64
		restored      []string
		removed       []string
	)
	if target == "files" || target == "both" {
		var manifests []string
		checkpointID, targetRunID, checkpointSeq, manifests, err = s.sessionHistory.ResolveRewind(sessionID, scope, runID)
		if err != nil {
			return RewindResult{}, err
		}
		restored, removed, err = s.tools.RestoreCheckpoints(ctx, entry.Workspace, manifests, s.blobs)
		if err != nil {
			return RewindResult{}, err
		}
	}
	throughSeq := req.ThroughSeq
	if target == "both" && throughSeq == 0 && checkpointSeq > 0 {
		throughSeq = checkpointSeq - 1
	}
	truncateConv := target == "conversation" || target == "both"
	return s.sessionHistory.CompleteRewind(sessionID, targetRunID, checkpointID, target, scope, throughSeq, truncateConv, restored, removed)
}

func (s *Service) Cancel(id string) error { return s.runs.Cancel(id) }
func (s *Service) SetBeforeToolCall(hook agent.BeforeToolCall) {
	s.runs.SetBeforeToolCall(hook)
}
func (s *Service) SetMaxWorkers(n int) {
	s.runs.SetMaxWorkers(n)
}
func (s *Service) Worker(ctx context.Context) { s.runs.Worker(ctx) }

func (s *Service) Profiles() ([]Profile, string, error) { return s.models.Profiles() }
func (s *Service) Default(id string) error              { return s.models.SetDefault(id) }
func (s *Service) SaveProfile(p Profile, key string, clear bool) (Profile, error) {
	return s.models.SaveProfile(p, key, clear)
}
func (s *Service) Models(ctx context.Context, p Profile, key string, clear bool) ([]string, error) {
	return s.models.Models(ctx, p, key, clear)
}
func (s *Service) Probe(ctx context.Context, p Profile, key string, clear bool) (Probe, error) {
	return s.models.Probe(ctx, p, key, clear)
}

func (s *Service) ToolPolicy() (ToolPolicy, error) {
	if s.homeDir != "" {
		cfg, ok, err := config.ReadFile(config.GlobalPath(s.homeDir))
		if err != nil {
			return ToolPolicy{}, err
		}
		if ok && cfg.Policy != nil {
			p := ToolPolicy{
				Disabled:        append([]string(nil), cfg.Policy.Disabled...),
				Deny:            append([]string(nil), cfg.Policy.Deny...),
				RequireApproval: append([]string(nil), cfg.Policy.RequireApproval...),
				Allow:           append([]string(nil), cfg.Policy.Allow...),
			}
			if cfg.Policy.AllowNetwork != nil {
				p.AllowNetwork = *cfg.Policy.AllowNetwork
			}
			return p, nil
		}
		return ToolPolicy{}, nil
	}
	raw, err := s.settings.Setting("toolPolicy")
	if err != nil || raw == "" {
		return ToolPolicy{}, err
	}
	var policy ToolPolicy
	return policy, json.Unmarshal([]byte(raw), &policy)
}

func cleanList(items []string) []string {
	out := make([]string, 0, len(items))
	seen := map[string]bool{}
	for _, item := range items {
		item = strings.TrimSpace(item)
		if item != "" && !seen[item] {
			seen[item] = true
			out = append(out, item)
		}
	}
	return out
}

func (s *Service) SaveToolPolicy(policy ToolPolicy) error {
	policy.Disabled = cleanList(policy.Disabled)
	policy.Deny = cleanList(policy.Deny)
	policy.RequireApproval = cleanList(policy.RequireApproval)
	policy.Allow = cleanList(policy.Allow)
	if s.homeDir != "" {
		allowNet := policy.AllowNetwork
		_, err := s.PatchConfig("global", "", "", map[string]any{
			"policy": config.PolicyConfig{
				Disabled:        policy.Disabled,
				Deny:            policy.Deny,
				RequireApproval: policy.RequireApproval,
				Allow:           policy.Allow,
				AllowNetwork:    &allowNet,
			},
		})
		return err
	}
	data, err := json.Marshal(policy)
	if err != nil {
		return err
	}
	return s.settings.SetSetting("toolPolicy", string(data))
}
