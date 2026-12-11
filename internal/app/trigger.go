package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/xcfyl/cobo/internal/agent"
	"github.com/xcfyl/cobo/internal/app/run"
)

const (
	minTriggerInterval  = 10 * time.Second
	maxTriggerNameBytes = 120
)

type TriggerPreflightOptions struct {
	Mode          string
	AllowNetwork  bool
	WritablePaths []string
	ExtraReadDirs []string
}

type cacheResetter interface {
	ResetCaches()
}

// Reload hot-reloads layered config.json (including worker concurrency), drops
// idle cached tool/MCP adapters if supported, and returns a refreshed inventory
// of skills, extensions, custom subagent roles, MCP servers, and triggers.
func (s *Service) Reload(ctx context.Context, workspace, sessionID string) (ReloadResult, error) {
	ws, err := s.resolveWorkspace(workspace, sessionID)
	if err != nil {
		return ReloadResult{}, err
	}
	if resetter, ok := s.tools.(cacheResetter); ok {
		resetter.ResetCaches()
	}
	resolved, err := s.Config(ws, "")
	if err != nil {
		return ReloadResult{}, err
	}
	workers := 4
	if resolved.Effective.Workers != nil && *resolved.Effective.Workers > 0 {
		workers = *resolved.Effective.Workers
		s.SetMaxWorkers(workers)
	}
	trust, _ := s.WorkspaceTrustStatus(ws)
	res := ReloadResult{
		Workspace:        ws,
		Trusted:          trust.Trusted,
		Workers:          workers,
		IgnoredUntrusted: resolved.IgnoredUntrusted,
	}
	if skills, sErr := s.Skills(ws, ""); sErr == nil {
		res.Skills = len(skills)
	} else {
		res.Warnings = append(res.Warnings, "skills: "+sErr.Error())
	}
	if exts, eErr := s.Extensions(ws, ""); eErr == nil {
		res.Extensions = len(exts)
	} else {
		res.Warnings = append(res.Warnings, "extensions: "+eErr.Error())
	}
	res.CustomAgents = len(run.DiscoverCustomAgents(ws, s.homeDir, trust.Trusted))
	if mcps, mErr := s.EffectiveMCP(ws, ""); mErr == nil {
		res.MCPServers = len(mcps)
	} else {
		res.Warnings = append(res.Warnings, "mcp: "+mErr.Error())
	}
	if trs, tErr := s.sessionHistory.ListTriggers(); tErr == nil {
		res.Triggers = len(trs)
	}
	return res, nil
}

// DailyCostUSD returns the cumulative estimated USD cost across all runs
// created on the current UTC calendar day.
func (s *Service) DailyCostUSD() (float64, error) {
	dayStart := time.Now().UTC().Format("2006-01-02") + " 00:00:00"
	return s.runs.DailyCostUSD(dayStart)
}

// ValidateSchedule checks whether spec is a supported schedule expression:
//   - "@every <duration>" (>= 10s, e.g. "@every 5m", "@every 1h")
//   - "@hourly", "@daily", "@weekly"
//   - Standard 5-field cron ("min hour dom month dow")
func ValidateSchedule(spec string) error {
	_, err := NextScheduleTime(spec, time.Now().UTC())
	return err
}

// NextScheduleTime computes the next firing instant strictly after `after` (UTC).
func NextScheduleTime(spec string, after time.Time) (time.Time, error) {
	spec = strings.TrimSpace(spec)
	if spec == "" {
		return time.Time{}, InputError("schedule is required (e.g. '*/5 * * * *' or '@every 10m')")
	}
	after = after.UTC()
	low := strings.ToLower(spec)
	switch low {
	case "@hourly":
		spec = "0 * * * *"
	case "@daily", "@midnight":
		spec = "0 0 * * *"
	case "@weekly":
		spec = "0 0 * * 0"
	default:
		if strings.HasPrefix(low, "@every ") {
			raw := strings.TrimSpace(spec[len("@every "):])
			d, err := time.ParseDuration(raw)
			if err != nil {
				return time.Time{}, InputError("invalid @every duration: " + err.Error())
			}
			if d < minTriggerInterval {
				return time.Time{}, InputError("minimum @every interval is 10s")
			}
			return after.Add(d).Truncate(time.Second), nil
		}
	}
	fields := strings.Fields(spec)
	if len(fields) != 5 {
		return time.Time{}, InputError("cron schedule must have 5 fields (min hour dom month dow) or @every <duration>")
	}
	mins, err := parseCronField(fields[0], 0, 59, false)
	if err != nil {
		return time.Time{}, InputError("cron minute: " + err.Error())
	}
	hrs, err := parseCronField(fields[1], 0, 23, false)
	if err != nil {
		return time.Time{}, InputError("cron hour: " + err.Error())
	}
	doms, err := parseCronField(fields[2], 1, 31, false)
	if err != nil {
		return time.Time{}, InputError("cron day-of-month: " + err.Error())
	}
	months, err := parseCronField(fields[3], 1, 12, false)
	if err != nil {
		return time.Time{}, InputError("cron month: " + err.Error())
	}
	dows, err := parseCronField(fields[4], 0, 6, true)
	if err != nil {
		return time.Time{}, InputError("cron day-of-week: " + err.Error())
	}
	domWild := fields[2] == "*"
	dowWild := fields[4] == "*"

	// Search minute-by-minute up to 366 days ahead (skipping non-matching months/days/hours).
	cand := after.Truncate(time.Minute).Add(time.Minute)
	limit := after.Add(366 * 24 * time.Hour)
	for !cand.After(limit) {
		if !months[int(cand.Month())] {
			cand = time.Date(cand.Year(), cand.Month()+1, 1, 0, 0, 0, 0, time.UTC)
			continue
		}
		domOK := doms[cand.Day()]
		dowOK := dows[int(cand.Weekday())]
		dayMatch := domOK && dowOK
		if !domWild && !dowWild {
			dayMatch = domOK || dowOK // standard Vixie cron OR semantics when both constrained
		}
		if !dayMatch {
			cand = time.Date(cand.Year(), cand.Month(), cand.Day()+1, 0, 0, 0, 0, time.UTC)
			continue
		}
		if !hrs[cand.Hour()] {
			cand = time.Date(cand.Year(), cand.Month(), cand.Day(), cand.Hour()+1, 0, 0, 0, time.UTC)
			continue
		}
		if !mins[cand.Minute()] {
			cand = cand.Add(time.Minute)
			continue
		}
		return cand, nil
	}
	return time.Time{}, InputError("cron schedule has no matching time within one year")
}

func parseCronField(expr string, minVal, maxVal int, allowSeven bool) ([]bool, error) {
	bits := make([]bool, maxVal+1)
	for _, part := range strings.Split(expr, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			return nil, errors.New("empty list item")
		}
		step := 1
		if slash := strings.IndexByte(part, '/'); slash >= 0 {
			s, err := strconv.Atoi(strings.TrimSpace(part[slash+1:]))
			if err != nil || s <= 0 {
				return nil, fmt.Errorf("invalid step in %q", part)
			}
			step = s
			part = strings.TrimSpace(part[:slash])
		}
		start, end := minVal, maxVal
		if part == "*" {
			// full range
		} else if dash := strings.IndexByte(part, '-'); dash >= 0 {
			a, err := parseCronNum(part[:dash], minVal, maxVal, allowSeven)
			if err != nil {
				return nil, err
			}
			b, err := parseCronNum(part[dash+1:], minVal, maxVal, allowSeven)
			if err != nil {
				return nil, err
			}
			if a > b {
				return nil, fmt.Errorf("descending range %q", part)
			}
			start, end = a, b
		} else {
			v, err := parseCronNum(part, minVal, maxVal, allowSeven)
			if err != nil {
				return nil, err
			}
			start = v
			if step == 1 {
				end = v
			}
		}
		for v := start; v <= end; v += step {
			if allowSeven && v == 7 {
				bits[0] = true
			} else if v >= minVal && v <= maxVal {
				bits[v] = true
			}
		}
	}
	return bits, nil
}

func parseCronNum(raw string, minVal, maxVal int, allowSeven bool) (int, error) {
	v, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil {
		return 0, fmt.Errorf("invalid number %q", raw)
	}
	if allowSeven && v == 7 {
		return 7, nil
	}
	if v < minVal || v > maxVal {
		return 0, fmt.Errorf("value %d out of range %d..%d", v, minVal, maxVal)
	}
	return v, nil
}

func (s *Service) ListTriggers() ([]Trigger, error) {
	return s.sessionHistory.ListTriggers()
}

func (s *Service) GetTrigger(id string) (Trigger, error) {
	return s.sessionHistory.GetTrigger(strings.TrimSpace(id))
}

func (s *Service) CreateTrigger(in TriggerInput) (Trigger, error) {
	name := strings.TrimSpace(in.Name)
	if name == "" || len(name) > maxTriggerNameBytes {
		return Trigger{}, InputError("trigger name must be 1..120 characters")
	}
	ws := strings.TrimSpace(in.Workspace)
	if ws == "" {
		return Trigger{}, InputError("trigger workspace directory is required")
	}
	absWS, err := filepath.Abs(ws)
	if err != nil {
		return Trigger{}, InputError("invalid workspace path: " + err.Error())
	}
	if info, statErr := os.Stat(absWS); statErr != nil || !info.IsDir() {
		return Trigger{}, InputError("trigger workspace must be an existing directory")
	}
	prompt := strings.TrimSpace(in.Prompt)
	if prompt == "" {
		return Trigger{}, InputError("trigger prompt is required")
	}
	mode := strings.TrimSpace(in.Mode)
	if mode == "" {
		mode = "workspace-write"
	}
	if mode != "read-only" && mode != "workspace-write" && mode != "full-access" {
		return Trigger{}, InputError("invalid trigger mode (want read-only, workspace-write, or full-access)")
	}
	now := time.Now().UTC()
	next, err := NextScheduleTime(in.Schedule, now)
	if err != nil {
		return Trigger{}, err
	}
	enabled := in.Enabled == nil || *in.Enabled
	tr := Trigger{
		ID:           "trg_" + agent.ID(),
		Name:         name,
		Workspace:    absWS,
		SessionID:    strings.TrimSpace(in.SessionID),
		ProfileID:    strings.TrimSpace(in.ProfileID),
		Mode:         mode,
		Schedule:     strings.TrimSpace(in.Schedule),
		PreflightCmd: strings.TrimSpace(in.PreflightCmd),
		Prompt:       prompt,
		Enabled:      enabled,
		NextRun:      next.UTC().Format(time.RFC3339),
	}
	return s.sessionHistory.CreateTrigger(tr)
}

func (s *Service) UpdateTrigger(id string, patch TriggerPatch) (Trigger, error) {
	tr, err := s.sessionHistory.GetTrigger(strings.TrimSpace(id))
	if err != nil {
		return Trigger{}, err
	}
	changed := false
	reschedule := false
	if patch.Name != nil {
		name := strings.TrimSpace(*patch.Name)
		if name == "" || len(name) > maxTriggerNameBytes {
			return Trigger{}, InputError("trigger name must be 1..120 characters")
		}
		tr.Name = name
		changed = true
	}
	if patch.Schedule != nil {
		sched := strings.TrimSpace(*patch.Schedule)
		if _, err := NextScheduleTime(sched, time.Now().UTC()); err != nil {
			return Trigger{}, err
		}
		tr.Schedule = sched
		reschedule = true
		changed = true
	}
	if patch.PreflightCmd != nil {
		tr.PreflightCmd = strings.TrimSpace(*patch.PreflightCmd)
		changed = true
	}
	if patch.Prompt != nil {
		prompt := strings.TrimSpace(*patch.Prompt)
		if prompt == "" {
			return Trigger{}, InputError("trigger prompt is required")
		}
		tr.Prompt = prompt
		changed = true
	}
	if patch.Mode != nil {
		mode := strings.TrimSpace(*patch.Mode)
		if mode != "read-only" && mode != "workspace-write" && mode != "full-access" {
			return Trigger{}, InputError("invalid trigger mode (want read-only, workspace-write, or full-access)")
		}
		tr.Mode = mode
		changed = true
	}
	if patch.Enabled != nil {
		tr.Enabled = *patch.Enabled
		if tr.Enabled {
			reschedule = true
		}
		changed = true
	}
	if !changed {
		return Trigger{}, InputError("provide at least one trigger field to update")
	}
	if reschedule && tr.Enabled {
		if next, nErr := NextScheduleTime(tr.Schedule, time.Now().UTC()); nErr == nil {
			tr.NextRun = next.UTC().Format(time.RFC3339)
		}
	}
	return s.sessionHistory.UpdateTrigger(tr)
}

func (s *Service) DeleteTrigger(id string) error {
	return s.sessionHistory.DeleteTrigger(strings.TrimSpace(id))
}

// RunTriggerNow executes a trigger's zero-token preflight check immediately.
// If PreflightCmd exits non-zero or produces empty trimmed stdout, the run is
// skipped without calling any model provider.
func (s *Service) RunTriggerNow(ctx context.Context, id string) (TriggerRunResult, error) {
	tr, err := s.sessionHistory.GetTrigger(strings.TrimSpace(id))
	if err != nil {
		return TriggerRunResult{}, err
	}
	return s.evaluateTrigger(ctx, tr, time.Now().UTC()), nil
}

// RunTriggerScheduler polls due triggers every 5 seconds until ctx is cancelled.
func (s *Service) RunTriggerScheduler(ctx context.Context) {
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			due, err := s.sessionHistory.DueTriggers(now.UTC().Format(time.RFC3339))
			if err != nil {
				slog.Warn("list due triggers", "error", err)
				continue
			}
			for _, tr := range due {
				if ctx.Err() != nil {
					return
				}
				res := s.evaluateTrigger(ctx, tr, now.UTC())
				if res.Status == "error" {
					slog.Warn("trigger check failed", "trigger", tr.ID, "name", tr.Name, "error", res.Error)
				}
			}
		}
	}
}

func (s *Service) evaluateTrigger(ctx context.Context, tr Trigger, now time.Time) TriggerRunResult {
	tr.LastChecked = now.UTC().Format(time.RFC3339)
	if next, err := NextScheduleTime(tr.Schedule, now); err == nil {
		tr.NextRun = next.UTC().Format(time.RFC3339)
	}
	outText := ""
	cfgRes, cfgErr := s.Config(tr.Workspace, "")
	if cmdStr := strings.TrimSpace(tr.PreflightCmd); cmdStr != "" {
		var ok bool
		var errMsg string
		if cfgErr != nil {
			errMsg = "load trigger sandbox policy: " + cfgErr.Error()
		} else {
			opts := TriggerPreflightOptions{
				Mode:         tr.Mode,
				AllowNetwork: cfgRes.Effective.AllowNetwork(),
			}
			if opts.Mode == "" {
				opts.Mode = "workspace-write"
			}
			if cfgRes.Effective.Sandbox != nil {
				opts.WritablePaths = cfgRes.Effective.Sandbox.WritablePaths
				opts.ExtraReadDirs = cfgRes.Effective.Sandbox.ExtraReadDirs
			}
			var err error
			outText, ok, err = s.tools.RunPreflight(ctx, tr.Workspace, cmdStr, opts)
			if err != nil {
				errMsg = err.Error()
			}
		}
		if !ok {
			if errMsg != "" {
				tr.LastStatus = "error"
				tr.LastError = errMsg
			} else {
				tr.LastStatus = "skipped"
				tr.LastError = ""
				tr.SkipCount++
			}
			updated, _ := s.sessionHistory.UpdateTrigger(tr)
			return TriggerRunResult{Trigger: updated, Status: tr.LastStatus, Output: outText, Error: tr.LastError}
		}
	}

	// Enforce maxDailyCostUSD before creating a session or submitting an LLM run (0 tokens!).
	if cfgErr == nil {
		if cfgRes.Effective.MaxDailyCostUSD != nil && *cfgRes.Effective.MaxDailyCostUSD > 0 {
			if spent, dErr := s.DailyCostUSD(); dErr == nil && spent >= *cfgRes.Effective.MaxDailyCostUSD {
				tr.LastStatus = "budget_blocked"
				tr.LastError = fmt.Sprintf("daily cost $%.4f reached maxDailyCostUSD limit $%.4f", spent, *cfgRes.Effective.MaxDailyCostUSD)
				updated, _ := s.sessionHistory.UpdateTrigger(tr)
				return TriggerRunResult{Trigger: updated, Status: tr.LastStatus, Output: outText, Error: tr.LastError}
			}
		}
	}

	prompt := tr.Prompt
	if strings.Contains(prompt, "{{output}}") {
		prompt = strings.ReplaceAll(prompt, "{{output}}", outText)
	} else if outText != "" {
		prompt += "\n\n[Preflight output]\n" + outText
	}

	sessID := tr.SessionID
	if sessID != "" {
		if err := s.sessions.Check(sessID); err != nil {
			sessID = ""
		}
	}
	if sessID == "" {
		sess, err := s.NewSession(ctx, tr.Workspace, "trigger: "+tr.Name, tr.ProfileID, tr.Mode, false)
		if err != nil {
			tr.LastStatus = "error"
			tr.LastError = err.Error()
			updated, _ := s.sessionHistory.UpdateTrigger(tr)
			return TriggerRunResult{Trigger: updated, Status: "error", Output: outText, Error: tr.LastError}
		}
		sessID = sess.ID
		tr.SessionID = sessID
	}
	subID := "trg_" + tr.ID + "_" + agent.ID()
	r, err := s.Submit(sessID, subID, prompt, nil)
	if err != nil {
		tr.LastStatus = "error"
		tr.LastError = err.Error()
		updated, _ := s.sessionHistory.UpdateTrigger(tr)
		return TriggerRunResult{Trigger: updated, Status: "error", Output: outText, SessionID: sessID, Error: tr.LastError}
	}
	tr.LastStatus = "fired"
	tr.LastError = ""
	tr.LastFired = now.UTC().Format(time.RFC3339)
	tr.LastRunID = r.ID
	tr.FireCount++
	updated, _ := s.sessionHistory.UpdateTrigger(tr)
	return TriggerRunResult{
		Trigger:   updated,
		Status:    "fired",
		Output:    outText,
		SessionID: sessID,
		RunID:     r.ID,
	}
}
