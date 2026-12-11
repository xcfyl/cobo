package run

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"unicode"

	"github.com/xcfyl/cobo/internal/agent"
	"github.com/xcfyl/cobo/internal/app/model"
)

var slashSkillNameRe = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,63}$`)

// ParseSlashSkill parses an explicit "/skill:<name> [args]" user prompt directive.
func ParseSlashSkill(input string) (name, args string, ok bool) {
	trimmed := strings.TrimSpace(input)
	rest, found := strings.CutPrefix(trimmed, "/skill:")
	if !found || rest == "" {
		return "", "", false
	}
	splitAt := strings.IndexFunc(rest, unicode.IsSpace)
	if splitAt < 0 {
		name = rest
	} else {
		name = rest[:splitAt]
		args = strings.TrimSpace(rest[splitAt:])
	}
	if !slashSkillNameRe.MatchString(name) {
		return "", "", false
	}
	return name, args, true
}

// formatSkillHeader mirrors skill.FormatHeader for inline /skill:<name> prompts
// without coupling internal/app/run to internal/adapters/skill.
func formatSkillHeader(spec SkillSpec, resolvedModel string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "[skill: %s", spec.Name)
	if len(spec.AllowedTools) > 0 {
		fmt.Fprintf(&b, " | allowed-tools: %s (enforced)", strings.Join(spec.AllowedTools, ", "))
	}
	if strings.TrimSpace(spec.Context) != "" {
		fmt.Fprintf(&b, " | context: %s", strings.TrimSpace(spec.Context))
	}
	modelLabel := strings.TrimSpace(resolvedModel)
	if modelLabel == "" {
		modelLabel = strings.TrimSpace(spec.Model)
	}
	if modelLabel != "" {
		suffix := ""
		if strings.TrimSpace(spec.Model) != "" {
			suffix = " (active)"
		}
		fmt.Fprintf(&b, " | model: %s%s", modelLabel, suffix)
	}
	b.WriteString("]\n")
	return b.String()
}

type switchableModel struct {
	mu      sync.RWMutex
	current agent.Model
}

func newSwitchableModel(initial agent.Model) *switchableModel {
	return &switchableModel{current: initial}
}

func (m *switchableModel) Switch(next agent.Model) {
	if m == nil || next == nil {
		return
	}
	m.mu.Lock()
	m.current = next
	m.mu.Unlock()
}

func (m *switchableModel) Generate(ctx context.Context, instructions string, messages []agent.Message, specs []agent.Spec, emit func(agent.Fragment)) (agent.Reply, error) {
	m.mu.RLock()
	cur := m.current
	m.mu.RUnlock()
	return cur.Generate(ctx, instructions, messages, specs, emit)
}

func applyAllowedToolVisibility(tools *agent.Toolset, rules []string, allowSkillSupport bool) {
	if tools == nil || len(rules) == 0 {
		return
	}
	copied := append([]string(nil), rules...)
	tools.FilterModelTools(func(spec agent.Spec) bool {
		if allowSkillSupport && spec.Name == "read_skill" {
			return true
		}
		return toolMayMatchAllowRules(copied, spec)
	})
	var toActivate []string
	for _, sp := range tools.ModelSpecs() {
		if sp.Deferred && toolMayMatchAllowRules(copied, sp) {
			toActivate = append(toActivate, sp.Name)
		}
	}
	if len(toActivate) > 0 {
		tools.Activate(toActivate...)
	}
}

func isAllowedSkillSupportCall(active map[string]bool, ch agent.Check) bool {
	if ch.Call.Name != "read_skill" || len(active) == 0 {
		return false
	}
	var args struct {
		Name      string `json:"name"`
		File      string `json:"file"`
		ListFiles bool   `json:"listFiles"`
	}
	if json.Unmarshal(ch.Call.Args, &args) != nil {
		return false
	}
	if !active[args.Name] {
		return false
	}
	return args.ListFiles || (args.File != "" && args.File != "SKILL.md")
}

type skillRuntime struct {
	s          *Service
	parent     Run
	workspace  string
	job        Job
	mode       string
	mcpServers []MCPServer
	policy     ToolPolicy
	wsCfg      WorkspaceConfig
	tools      *agent.Toolset
	model      *switchableModel
	allowFork  bool
	persist    func([]SkillGrant) error

	forkMu sync.Mutex
	mu     sync.RWMutex
	grants []SkillGrant
	active map[string]bool
}

func newSkillRuntime(s *Service, job Job, mode string, mcpServers []MCPServer, policy ToolPolicy, wsCfg WorkspaceConfig, tools *agent.Toolset, model *switchableModel, allowFork bool, persist func([]SkillGrant) error) *skillRuntime {
	return &skillRuntime{
		s:          s,
		parent:     job.Run,
		workspace:  job.Workspace,
		job:        job,
		mode:       mode,
		mcpServers: mcpServers,
		policy:     policy,
		wsCfg:      wsCfg,
		tools:      tools,
		model:      model,
		allowFork:  allowFork,
		persist:    persist,
		active:     map[string]bool{},
	}
}

func (r *skillRuntime) MarkActive(name string) {
	name = strings.TrimSpace(name)
	if name == "" {
		return
	}
	r.mu.Lock()
	r.active[name] = true
	r.mu.Unlock()
}

func (r *skillRuntime) inheritedAllowedSets() [][]string {
	if r == nil {
		return nil
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	var inherited [][]string
	for _, g := range r.grants {
		if len(g.AllowedTools) > 0 {
			inherited = append(inherited, append([]string(nil), g.AllowedTools...))
		}
	}
	return inherited
}

func (r *skillRuntime) IsActive(name string) bool {
	r.mu.RLock()
	ok := r.active[name]
	r.mu.RUnlock()
	return ok
}

// Restore replays persisted SkillGrants when a run resumes after approval pause,
// compaction, or daemon restart.
func (r *skillRuntime) Restore(grants []SkillGrant) error {
	if len(grants) == 0 {
		return nil
	}
	var latestModel agent.Model
	for _, g := range grants {
		if ref := strings.TrimSpace(g.Model); ref != "" {
			prof, err := r.s.models.ResolveProfile(ref)
			if err != nil {
				return fmt.Errorf("restore skill %q model %q: %w", g.Name, ref, err)
			}
			m, err := r.s.models.Open(prof)
			if err != nil {
				return fmt.Errorf("restore skill %q model %q: %w", g.Name, ref, err)
			}
			latestModel = m
		}
	}
	r.mu.Lock()
	for _, g := range grants {
		copied := SkillGrant{
			Name:               g.Name,
			AllowedTools:       append([]string(nil), g.AllowedTools...),
			Model:              strings.TrimSpace(g.Model),
			HasSupportingFiles: g.HasSupportingFiles,
		}
		r.grants = append(r.grants, copied)
		if copied.Name != "" {
			r.active[copied.Name] = true
		}
		applyAllowedToolVisibility(r.tools, copied.AllowedTools, copied.HasSupportingFiles)
	}
	r.mu.Unlock()
	if latestModel != nil {
		r.model.Switch(latestModel)
	}
	return nil
}

// ActivateInline atomically resolves any skill model override, persists the grant,
// monotonically intersects visible and enforceable allowed-tools, and switches the
// active run model for subsequent turns.
func (r *skillRuntime) ActivateInline(act SkillActivation) (string, error) {
	modelRef := strings.TrimSpace(act.Spec.Model)
	var (
		nextModel     agent.Model
		resolvedModel string
	)
	if modelRef != "" {
		prof, err := r.s.models.ResolveProfile(modelRef)
		if err != nil {
			return "", fmt.Errorf("skill %q model %q: %w", act.Spec.Name, modelRef, err)
		}
		m, err := r.s.models.Open(prof)
		if err != nil {
			return "", fmt.Errorf("skill %q model %q: %w", act.Spec.Name, modelRef, err)
		}
		nextModel = m
		resolvedModel = prof.Model
	}

	grant := SkillGrant{
		Name:               act.Spec.Name,
		AllowedTools:       append([]string(nil), act.Spec.AllowedTools...),
		Model:              modelRef,
		HasSupportingFiles: act.Spec.HasSupportingFiles,
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	nextGrants := append([]SkillGrant(nil), r.grants...)
	nextGrants = append(nextGrants, grant)
	if r.persist != nil {
		if err := r.persist(nextGrants); err != nil {
			return "", fmt.Errorf("persist skill %q grant: %w", act.Spec.Name, err)
		}
	}
	r.grants = nextGrants
	if grant.Name != "" {
		r.active[grant.Name] = true
	}
	applyAllowedToolVisibility(r.tools, grant.AllowedTools, grant.HasSupportingFiles)
	if nextModel != nil {
		r.model.Switch(nextModel)
	}
	return resolvedModel, nil
}

// Check enforces the intersection of every active inline skill's allowed-tools.
// Returning (decision, true) denies the call prior to approval/execution.
func (r *skillRuntime) Check(ch agent.Check) (agent.Decision, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if len(r.grants) == 0 {
		return agent.Decision{}, false
	}
	for _, g := range r.grants {
		if len(g.AllowedTools) == 0 {
			continue
		}
		if isAllowedSkillSupportCall(r.active, ch) {
			continue
		}
		if !matchesAllow(g.AllowedTools, ch) {
			return agent.Decision{
				Verdict: agent.Deny,
				Reason:  fmt.Sprintf("Call denied by active skill %q allowed-tools policy (%s).", g.Name, strings.Join(g.AllowedTools, ", ")),
			}, true
		}
	}
	return agent.Decision{}, false
}

// RunFork executes a context:fork skill inside a real isolated subagent inheriting
// parent policy/mode ceilings while applying the skill's model and allowed-tools.
func (r *skillRuntime) currentMode() string {
	if r.s != nil {
		if m := r.s.SessionMode(r.parent.SessionID, r.mode); m != "" {
			return m
		}
	}
	return r.mode
}

func (r *skillRuntime) RunFork(ctx context.Context, act SkillActivation) (agent.Result, error) {
	subCheck := agent.Check{
		Call: agent.Call{Name: "run_subagent"},
		Spec: agent.Spec{Name: "run_subagent", Effect: agent.External},
	}
	if !r.allowFork || slices.Contains(r.policy.Disabled, "run_subagent") || matchesAny(r.policy.Deny, subCheck) {
		return agent.Result{Status: agent.Denied}, fmt.Errorf("skill %q requires isolated execution (context: fork), which is unavailable because subagents are disabled, denied, or already nested", act.Spec.Name)
	}
	profile := r.job.Profile
	if ref := strings.TrimSpace(act.Spec.Model); ref != "" {
		resolved, err := r.s.models.ResolveProfile(ref)
		if err != nil {
			return agent.Result{Status: agent.Failed}, fmt.Errorf("skill %q model %q: %w", act.Spec.Name, ref, err)
		}
		profile = resolved
	}
	eff := r.wsCfg.Resolved.Effective
	if profile.ReasoningEffort == "" && eff.ReasoningEffort != "" {
		profile.ReasoningEffort = eff.ReasoningEffort
	}

	// Inherit active parent inline skill grants so a forked skill launched from a
	// restricted run can never exceed its caller's allowed-tools.
	allowed := append([]string(nil), act.Spec.AllowedTools...)
	inherited := r.inheritedAllowedSets()

	role := "skill:" + act.Spec.Name
	curMode := r.currentMode()
	cfg := SubagentConfig{
		Profile:                       profile,
		Mode:                          curMode,
		MaxTurns:                      14,
		AllowNetwork:                  r.policy.AllowNetwork,
		Workspace:                     r.workspace,
		RolePrompt:                    fmt.Sprintf("You are executing the isolated skill %q. Follow its instructions strictly using only your available tools, and return a concise, factual report.", act.Spec.Name),
		AllowedTools:                  allowed,
		InheritedAllowedSets:          inherited,
		ActiveSkillName:               act.Spec.Name,
		ActiveSkillHasSupportingFiles: act.Spec.HasSupportingFiles,
	}
	status := SubagentEvent{
		ID:     "sub_" + agent.ID(),
		CallID: act.CallID,
		RunID:  r.parent.ID,
		Role:   role,
		Model:  profile.Model,
		Phase:  "started",
		Task:   truncateLabel(act.Body, 120),
	}
	task := agent.Entry{Seq: 1, Message: agent.Message{Role: "user", Text: act.Body}}
	if err := r.s.subagents.StartSubagent(r.parent, status, task, cfg); err != nil {
		return agent.Result{Status: agent.Failed}, err
	}
	buildOpts := BuildOptions{
		RunID:             r.parent.ID,
		MCPServers:        r.mcpServers,
		Disabled:          r.policy.Disabled,
		Mode:              curMode,
		AllowNetwork:      cfg.AllowNetwork,
		Protocol:          profile.Protocol,
		ModelName:         profile.Model,
		ToolStyle:         model.ResolveToolStyle(profile.Protocol, profile.Model, profile.Compat),
		TrustProject:      r.wsCfg.Trusted,
		HasProjectConfig:  r.wsCfg.HasProjectConfig,
		IncludeUserSkills: r.wsCfg.HomeDir != "",
		MemoryEnabled:     false,
		RequireReadBefore: true,
		DeferBuiltinTools: eff.DeferBuiltinTools == nil || *eff.DeferBuiltinTools,
		LSP:               eff.LSP,
	}
	if r.wsCfg.HomeDir != "" {
		buildOpts.SpillDir = filepath.Join(r.wsCfg.HomeDir, "tmp", "outputs", r.parent.ID+"_"+status.ID)
	}
	if eff.Sandbox != nil {
		buildOpts.WritablePaths = eff.Sandbox.WritablePaths
		buildOpts.ExtraReadDirs = eff.Sandbox.ExtraReadDirs
	}
	if eff.Web != nil {
		buildOpts.WebSearch = eff.Web.Search
		buildOpts.WebFetch = eff.Web.Fetch
	}
	child := SubagentJob{Parent: r.parent, Status: status, Config: cfg}
	initState := agent.State{History: []agent.Entry{task}}
	if curMode != "read-only" {
		r.forkMu.Lock()
		defer r.forkMu.Unlock()
	}
	return r.s.executeSubagent(ctx, r.workspace, child, initState, buildOpts, r.policy)
}
