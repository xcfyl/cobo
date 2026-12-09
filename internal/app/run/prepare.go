package run

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"cobo.local/agent/internal/agent"
	"cobo.local/agent/internal/app/model"
	"cobo.local/agent/internal/config"
)

type runPreparation struct {
	state               agent.State
	build               BuildOptions
	workspace           WorkspaceConfig
	profile             model.Profile
	policy              ToolPolicy
	model, compactModel agent.Model
	resumed             bool
}

func (s *Service) prepareRun(j Job) (runPreparation, error) {
	resumed := j.Tools != nil && len(j.Tools.Digests) > 0
	wsCfg := s.workspaceConfig(j.Workspace)
	eff := wsCfg.Resolved.Effective

	profile := j.Profile
	if profile.ReasoningEffort == "" && eff.ReasoningEffort != "" {
		profile.ReasoningEffort = eff.ReasoningEffort
	}
	if profile.ThinkingBudget == 0 && eff.ThinkingBudget != nil {
		profile.ThinkingBudget = *eff.ThinkingBudget
	}
	m, err := s.models.Open(profile)
	if err != nil {
		if resumed {
			return runPreparation{}, interruptError{err}
		}
		return runPreparation{}, err
	}
	var compactModel agent.Model
	if cmRef := strings.TrimSpace(eff.CompactModel); cmRef != "" {
		if cp, cpErr := s.models.ResolveProfile(cmRef); cpErr == nil {
			if cm, cmErr := s.models.Open(cp); cmErr == nil {
				compactModel = cm
			}
		}
	}

	var mcpServers []MCPServer
	var policy ToolPolicy
	mode := j.Mode
	if mode == "" {
		mode = eff.Mode
	}
	if mode == "" {
		mode = "workspace-write"
	}
	if resumed {
		mcpServers = EffectiveMCPServers(j.Tools.MCP, j.Tools.MCPServers)
		policy = j.Tools.Policy
		if j.Tools.Mode != "" {
			mode = j.Tools.Mode
		}
	} else if s.options != nil {
		mcpServers, policy, err = s.options()
		if err != nil {
			return runPreparation{}, err
		}
		// Merge layered config.json policy restrictions (project/local/default).
		if eff.Policy != nil {
			policy.Disabled = unionStr(policy.Disabled, eff.Policy.Disabled)
			policy.Deny = unionStr(policy.Deny, eff.Policy.Deny)
			policy.RequireApproval = unionStr(policy.RequireApproval, eff.Policy.RequireApproval)
			policy.Allow = unionStr(policy.Allow, eff.Policy.Allow)
			if eff.AllowNetwork() {
				policy.AllowNetwork = true
			}
		}
	}
	if !slices.Contains(policy.RequireApproval, "skill_manage") && !slices.Contains(policy.Allow, "skill_manage") {
		policy.RequireApproval = append(policy.RequireApproval, "skill_manage")
	}

	var profileLabels []string
	if profs, _, pErr := s.models.Profiles(); pErr == nil {
		for _, p := range profs {
			profileLabels = append(profileLabels, fmt.Sprintf("%s (%s: %s)", p.ID, p.Name, p.Model))
		}
	}
	spillDir := ""
	if wsCfg.HomeDir != "" {
		spillDir = filepath.Join(wsCfg.HomeDir, "tmp", "outputs", j.ID)
	}
	var writablePaths, extraReadDirs []string
	restrictProjectExtensions := resumed && j.Tools.RestrictProjectExtensions
	if eff.Sandbox != nil {
		writablePaths = eff.Sandbox.WritablePaths
		extraReadDirs = eff.Sandbox.ExtraReadDirs
		restrictProjectExtensions = restrictProjectExtensions || eff.Sandbox.RestrictProjectExtensions
	}
	// Keep inherited restrictions for subagents and forked skills after a resume.
	if restrictProjectExtensions && (eff.Sandbox == nil || !eff.Sandbox.RestrictProjectExtensions) {
		var sandbox config.SandboxConfig
		if eff.Sandbox != nil {
			sandbox = *eff.Sandbox
		}
		sandbox.RestrictProjectExtensions = true
		wsCfg.Resolved.Effective.Sandbox = &sandbox
	}
	memEnabled := eff.Memory == nil || eff.Memory.Enabled == nil || *eff.Memory.Enabled
	memMaxBytes := 8192
	if eff.Memory != nil && eff.Memory.MaxIndexBytes != nil && *eff.Memory.MaxIndexBytes > 0 {
		memMaxBytes = *eff.Memory.MaxIndexBytes
	}

	state, err := s.runs.LoadState(j.ID, j.SessionID)
	if err != nil {
		return runPreparation{}, err
	}
	state.History = completeHistory(state.History, state.Open)

	deferBuiltins := eff.DeferBuiltinTools == nil || *eff.DeferBuiltinTools
	buildOpts := BuildOptions{
		RunID:                     j.ID,
		MCPServers:                mcpServers,
		Disabled:                  policy.Disabled,
		Mode:                      mode,
		AllowNetwork:              policy.AllowNetwork,
		Protocol:                  profile.Protocol,
		ModelName:                 profile.Model,
		Profiles:                  profileLabels,
		TrustProject:              wsCfg.Trusted,
		HasProjectConfig:          wsCfg.HasProjectConfig,
		IgnoredUntrusted:          wsCfg.Resolved.IgnoredUntrusted,
		WritablePaths:             writablePaths,
		ExtraReadDirs:             extraReadDirs,
		RestrictProjectExtensions: restrictProjectExtensions,
		SpillDir:                  spillDir,
		MemoryEnabled:             memEnabled,
		MemoryMaxIndexBytes:       memMaxBytes,
		IncludeUserSkills:         wsCfg.HomeDir != "",
		RequireReadBefore:         true,
		PreReadPaths:              collectReadPaths(state),
		DeferBuiltinTools:         deferBuiltins,
		LSP:                       eff.LSP,
	}
	if eff.Web != nil {
		buildOpts.WebSearch = eff.Web.Search
		buildOpts.WebFetch = eff.Web.Fetch
	}
	return runPreparation{
		state: state, build: buildOpts, workspace: wsCfg, profile: profile,
		policy: policy, model: m, compactModel: compactModel, resumed: resumed,
	}, nil
}

func (s *Service) addSessionTools(j Job, prep runPreparation, env *Environment, skillRT *skillRuntime) error {
	var extraTools []agent.Tool
	var deferredTools []string
	register := func(tool agent.Tool, canDefer bool) {
		extraTools = append(extraTools, tool)
		if canDefer && prep.build.DeferBuiltinTools {
			deferredTools = append(deferredTools, tool.Spec().Name)
		}
	}
	customAgents := DiscoverCustomAgents(j.Workspace, prep.workspace.HomeDir, prep.workspace.Trusted)
	if !slices.Contains(prep.policy.Disabled, "run_subagent") {
		extraTools = append(extraTools, subagentTool{
			s:            s,
			job:          j,
			mode:         prep.build.Mode,
			mcpServers:   prep.build.MCPServers,
			policy:       prep.policy,
			wsCfg:        prep.workspace,
			customAgents: customAgents,
			skillRT:      skillRT,
		})
		if !slices.Contains(prep.policy.Disabled, "send_subagent_message") {
			register(subagentMessageTool{s: s, sessionID: j.SessionID}, true)
		}
		if !slices.Contains(prep.policy.Disabled, "wait_subagent") {
			register(waitSubagentTool{s: s, sessionID: j.SessionID}, true)
		}
	}
	if !slices.Contains(prep.policy.Disabled, "todo") {
		extraTools = append(extraTools, todoTool{s: s, r: j.Run})
	}
	if !slices.Contains(prep.policy.Disabled, "ask_user") {
		extraTools = append(extraTools, askUserTool{})
	}
	if !slices.Contains(prep.policy.Disabled, "session_search") {
		register(sessionSearchTool{s: s, workspace: j.Workspace}, true)
	}
	if err := env.Tools.Add(extraTools...); err != nil {
		return err
	}
	if len(deferredTools) > 0 {
		env.Tools.Defer(deferredTools...)
	}

	return nil
}
