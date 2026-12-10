package cobotui

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"cobo.local/agent/internal/agent"
	"cobo.local/agent/internal/app"
	"github.com/xcfyl/cobo/pkg/tui/agentkit"
	"github.com/xcfyl/cobo/pkg/tui/diffview"
	"github.com/xcfyl/cobo/pkg/tui/i18n"
	"github.com/xcfyl/cobo/pkg/tui/toolrender"
	"github.com/xcfyl/cobo/pkg/tui/widget"
)

type streamingTranscript struct {
	start   int
	count   int
	blocks  [1]agentkit.Block
	partial app.Partial
	undo    []agentkit.Block
}

func (r *Root) syncTranscript(rebuild bool) {
	var partial app.Partial
	if r.state != nil && r.state.Loaded {
		partial = r.state.Snap.Partial
	}
	stream := &r.streaming
	if !rebuild && stream.partial.RunID == partial.RunID && stream.partial.Text == partial.Text {
		stream.partial = partial
		return
	}
	var blocks [1]agentkit.Block
	live := appendStreamingBlocks(blocks[:0], r.state)
	switch {
	case rebuild:
		history, liveBeat, activeBeatID := projectBlocksWithBeat(r.state, r.connState, r.connErr, r.blockBySeq, r.tools)
		r.liveBeat = liveBeat
		r.activeBeatID = activeBeatID
		stream.start = len(history)
		stream.undo = projectUndoNotices(r.state)
		history = append(history, live...)
		r.shell.SetTranscript(append(history, stream.undo...))
	case len(live) != stream.count:
		if len(stream.undo) > 0 {
			r.shell.ReplaceTranscriptTail(stream.start, slices.Concat(live, stream.undo)...)
		} else {
			r.shell.ReplaceTranscriptTail(stream.start, live...)
		}
	default:
		for i, block := range live {
			if old := stream.blocks[i]; old.ID != block.ID || old.Text != block.Text {
				r.shell.Transcript().UpdateBlock(stream.start+i, block)
			}
		}
	}
	stream.count, stream.blocks, stream.partial = len(live), blocks, partial
}

// projectBlocks maps Cobo's hydrated SessionState into distilled Chronicle Tape
// agentkit.Block entries rendered lazily by TranscriptView's Fenwick-tree VirtualList.
// When blockBySeq is non-nil, it records each message Seq's first block ID for /find jumps.
func projectBlocks(s *SessionState, connState, connErr string, blockBySeq map[int64]string) []agentkit.Block {
	blocks, _, _ := projectBlocksWithBeat(s, connState, connErr, blockBySeq, toolrender.NewLocalizedRegistry(i18n.ZhCN))
	return blocks
}

func projectBlocksWithBeat(s *SessionState, connState, connErr string, blockBySeq map[int64]string, reg *toolrender.Registry) ([]agentkit.Block, agentkit.WorkBeatSummary, string) {
	if blockBySeq != nil {
		clear(blockBySeq)
	}
	if reg == nil {
		reg = toolrender.NewLocalizedRegistry(i18n.ZhCN)
	}
	if s == nil || !s.Loaded {
		if connState == "error" && connErr != "" {
			return []agentkit.Block{{
				ID:   "conn:error",
				Kind: agentkit.BlockNotice,
				Text: "无法连接 cobod：" + CleanText(connErr),
				Tone: widget.ToneDanger,
			}}, agentkit.WorkBeatSummary{}, ""
		}
		return nil, agentkit.WorkBeatSummary{}, ""
	}

	var blocks []agentkit.Block
	if connState == "error" && connErr != "" {
		blocks = append(blocks, agentkit.Block{
			ID:   "conn:error",
			Kind: agentkit.BlockNotice,
			Text: "连接断开：" + CleanText(connErr),
			Tone: widget.ToneDanger,
		})
	} else if connState == "reconnecting" {
		blocks = append(blocks, agentkit.Block{
			ID:   "conn:reconnecting",
			Kind: agentkit.BlockNotice,
			Text: "正在重连 cobod…",
			Tone: widget.ToneWarning,
		})
	}

	toolResults := s.ToolResultMap()
	tools := make(map[string]*app.ToolRecord, len(s.Snap.Tools))
	for i := range s.Snap.Tools {
		record := &s.Snap.Tools[i]
		tools[record.ID] = record
	}
	compactAfter := make(map[int64]app.Compaction, len(s.Snap.Compactions))
	for _, cp := range s.Snap.Compactions {
		compactAfter[cp.Through] = cp
	}
	undoBySeq := make(map[int64]app.UndoCheckpoint, len(s.Snap.Undo))
	for _, u := range s.Snap.Undo {
		if u.Seq > 0 {
			undoBySeq[u.Seq] = u
		}
	}
	subByCall := make(map[string]app.SubagentEvent, len(s.Snap.Subagents))
	for _, sa := range s.Snap.Subagents {
		if sa.CallID != "" {
			subByCall[sa.CallID] = sa
		}
	}

	activeTodoTitle := ""
	for _, td := range s.Snap.Todos {
		if td.Status == "in_progress" && strings.TrimSpace(td.Content) != "" {
			activeTodoTitle = CleanText(td.Content)
			break
		}
	}
	ar := s.ActiveRun()
	runActive := ar != nil && ar.State != "waiting"

	// Find index of the final user turn so active Todo title & running-tool suppression
	// apply only to the live tail turn without mutating historical turns.
	lastUserIdx := -1
	for i, m := range s.Snap.Messages {
		if m.Role == "user" {
			lastUserIdx = i
		}
	}

	recordSeq := func(seq int64, id string) {
		if blockBySeq != nil && seq > 0 {
			if _, exists := blockBySeq[seq]; !exists {
				blockBySeq[seq] = id
			}
		}
	}
	appendCompaction := func(seq int64) {
		if cp, ok := compactAfter[seq]; ok {
			blocks = append(blocks, agentkit.Block{
				ID:   fmt.Sprintf("compact:%d", cp.Through),
				Kind: agentkit.BlockNotice,
				Text: fmt.Sprintf("上下文已压缩 · 至 #%d", cp.Through),
				Tone: widget.ToneNeutral,
			})
		}
	}

	var (
		pendingSteps []agentkit.RawStep
		pendingIsTail bool
		liveBeat     agentkit.WorkBeatSummary
		activeBeatID string
	)

	flushTurnSteps := func() {
		if len(pendingSteps) == 0 {
			return
		}
		todoTitle := ""
		if pendingIsTail {
			todoTitle = activeTodoTitle
		}
		res := agentkit.DistillTurnSteps(pendingSteps, todoTitle, reg, pendingIsTail && runActive)
		blocks = append(blocks, res.Blocks...)
		for seq, id := range res.FirstByID {
			recordSeq(seq, id)
		}
		if pendingIsTail {
			liveBeat = res.LiveBeat
			for i := len(res.Blocks) - 1; i >= 0; i-- {
				if res.Blocks[i].Kind == agentkit.BlockWorkBeat {
					activeBeatID = res.Blocks[i].ID
					break
				}
			}
			if activeBeatID == "" && len(pendingSteps) > 0 {
				activeBeatID = fmt.Sprintf("beat:%s", pendingSteps[0].ID)
			}
		}
		pendingSteps = pendingSteps[:0]
	}

	turnNum := 0
	for idx, m := range s.Snap.Messages {
		switch m.Role {
		case "tool":
			if _, ok := compactAfter[m.Seq]; ok {
				flushTurnSteps()
				appendCompaction(m.Seq)
			}
			continue

		case "user":
			flushTurnSteps()
			turnNum++
			id := fmt.Sprintf("seq:%d:user", m.Seq)
			badge := ""
			if cp, ok := undoBySeq[m.Seq]; ok {
				badge = fmt.Sprintf("⟲ cp%d", cp.ID)
			}
			blocks = append(blocks, agentkit.Block{
				ID:    id,
				Kind:  agentkit.BlockUserTurn,
				Turn:  turnNum,
				Badge: badge,
				Text:  strings.TrimSpace(m.Text),
			})
			recordSeq(m.Seq, id)
			appendCompaction(m.Seq)

		case "assistant":
			pendingIsTail = idx > lastUserIdx
			step := agentkit.RawStep{
				ID:        fmt.Sprintf("seq:%d", m.Seq),
				Seq:       m.Seq,
				Reasoning: strings.TrimSpace(m.Reasoning),
				Text:      strings.TrimSpace(m.Text),
			}
			for _, c := range m.Calls {
				rec := tools[c.ID]
				rawArgs := c.Args
				if rec != nil && len(rec.EffectiveArgs) != 0 {
					rawArgs = rec.EffectiveArgs
				}
				args := decodeArgs(rawArgs)
				res := toolResults[c.ID]
				if c.Name == "run_subagent" {
					if sa, ok := subByCall[c.ID]; ok {
						step.Subagents = append(step.Subagents, projectSubagent(sa))
						continue
					}
				}
				st := "completed"
				var durMs int64
				var preview []string
				if rec != nil {
					if rec.State != "" {
						st = rec.State
					}
					if rec.Execution != nil {
						durMs = rec.Execution.DurationMs
					}
					if len(rec.Preview) > 0 {
						preview = previewTailLines(rec.Preview, 3)
					}
				}
				if st == "completed" && res.Failed {
					st = "failed"
				}
				step.Calls = append(step.Calls, agentkit.ToolCall{
					ID:         c.ID,
					Name:       c.Name,
					Args:       args,
					Result:     res.Text,
					Preview:    preview,
					State:      st,
					DurationMs: durMs,
					SpillRef:   extractSpillName(res.Text),
				})
				if st == "completed" {
					if d := buildEditDiff(c.Name, args); d != nil {
						step.InlineDiffs = append(step.InlineDiffs, *d)
						step.DiffIDs = append(step.DiffIDs, c.ID)
					}
				}
			}
			pendingSteps = append(pendingSteps, step)
			if _, ok := compactAfter[m.Seq]; ok {
				flushTurnSteps()
				appendCompaction(m.Seq)
			}
		}
	}
	flushTurnSteps()
	return blocks, liveBeat, activeBeatID
}

func appendStreamingBlocks(blocks []agentkit.Block, s *SessionState) []agentkit.Block {
	if s == nil || !s.Loaded || s.ActiveRun() == nil {
		return blocks
	}
	partial := s.Snap.Partial
	// Live reasoning routes to the unified Living Workbench (zero transcript jump);
	// live assistant prose streams smoothly at the transcript tail.
	if text := strings.TrimSpace(partial.Text); text != "" {
		blocks = append(blocks, agentkit.Block{
			ID: "partial:text:" + partial.RunID, Kind: agentkit.BlockAssistant,
			Text: text, Streaming: true,
		})
	}
	return blocks
}

func projectUndoNotices(s *SessionState) []agentkit.Block {
	if s == nil || !s.Loaded || len(s.Undone) == 0 {
		return nil
	}
	notices := make([]agentkit.Block, 0, len(s.Undone))
	for i, u := range s.Undone {
		notices = append(notices, agentkit.Block{
			ID:   fmt.Sprintf("undo:%d:%d", u.Event, i),
			Kind: agentkit.BlockNotice,
			Text: "⟲ " + FormatUndoSummary(u.Result),
			Tone: widget.ToneAccent,
		})
	}

	return notices
}

func projectSubagent(sa app.SubagentEvent) agentkit.SubagentInfo {
	st := "completed"
	switch sa.Phase {
	case "queued", "started", "running", "streaming", "tool":
		st = "running"
	case "failed", "error":
		st = "failed"
	case "cancelled", "interrupted":
		st = "cancelled"
	}
	summary := CleanText(sa.Summary)
	if summary == "" {
		summary = CleanText(sa.Task)
	}
	return agentkit.SubagentInfo{
		ID:      sa.ID,
		Role:    CleanText(sa.Role),
		Model:   CleanText(sa.Model),
		State:   st,
		Turn:    sa.Turn,
		Summary: summary,
	}
}

func buildEditDiff(toolName string, args map[string]any) *diffview.Diff {
	if toolName != "edit_file" && toolName != "write_file" {
		return nil
	}
	path, _ := args["path"].(string)
	oldText, _ := args["old"].(string)
	newText, _ := args["new"].(string)
	if toolName == "edit_file" && path != "" && (oldText != "" || newText != "") {
		d := diffview.Compute(path, oldText, newText, false)
		return &d
	}
	return nil
}

func localizeApprovalReason(reason string) string {
	clean := strings.TrimSpace(CleanText(reason))
	switch strings.ToLower(clean) {
	case "approval required by tool policy.", "approval required by tool policy":
		return "安全策略要求确认此操作"
	case "write outside workspace requires approval.", "write outside workspace requires approval":
		return "工作区外写入需要确认"
	case "destructive action requires approval.", "destructive action requires approval":
		return "高风险操作需要确认"
	default:
		return clean
	}
}

var zhApprovalTools = toolrender.NewLocalizedRegistry(i18n.ZhCN)

func projectApproval(appr *app.Approval, pendingCount int) *agentkit.ApprovalRequest {
	if appr == nil || isQuestionApproval(appr) {
		return nil
	}
	args := decodeArgs(appr.Args)
	actionTitle := zhApprovalTools.ApprovalHeadline(toolrender.CallInfo{Name: appr.Tool, Args: args})
	target := ""
	if p, _ := args["path"].(string); strings.TrimSpace(p) != "" {
		target = p
	} else if cmd, _ := args["command"].(string); strings.TrimSpace(cmd) != "" {
		target = "$ " + singleLineSnippet(CleanText(cmd), 72)
	} else if u, _ := args["url"].(string); strings.TrimSpace(u) != "" {
		target = singleLineSnippet(CleanText(u), 72)
	}
	headline := actionTitle
	if target != "" {
		if headline != "" {
			headline += " · " + target
		} else {
			headline = target
		}
	}
	if headline == "" {
		headline = appr.Tool
	}
	risk := widget.ToneWarning
	if appr.Tool == "shell" {
		risk = widget.ToneDanger
	}
	return &agentkit.ApprovalRequest{
		ID:            appr.ID,
		ToolName:      appr.Tool,
		Headline:      headline,
		Detail:        localizeApprovalReason(appr.Reason),
		SuggestedRule: strings.TrimSpace(appr.SuggestedRule),
		AllowSession:  true,
		PendingCount:  pendingCount,
		Risk:          risk,
		Diff:          buildEditDiff(appr.Tool, args),
	}
}

func parseQuestionSet(appr *app.Approval) *agentkit.QuestionSet {
	if !isQuestionApproval(appr) {
		return nil
	}
	type rawQ struct {
		Question    string   `json:"question"`
		Options     []string `json:"options"`
		MultiSelect bool     `json:"multiSelect"`
		AllowCustom *bool    `json:"allowCustom"`
	}
	var doc struct {
		Questions []rawQ `json:"questions"`
	}
	if json.Unmarshal(appr.Args, &doc) != nil || len(doc.Questions) == 0 {
		doc.Questions = []rawQ{{
			Question: appr.Reason,
			Options:  []string{"采用推荐方案继续"},
		}}
	}
	if len(doc.Questions) > 4 {
		doc.Questions = doc.Questions[:4]
	}
	items := make([]agentkit.QuestionItem, len(doc.Questions))
	for i, q := range doc.Questions {
		allowCustom := q.AllowCustom == nil || *q.AllowCustom
		items[i] = agentkit.QuestionItem{
			Question:    q.Question,
			Options:     q.Options,
			MultiSelect: q.MultiSelect,
			AllowCustom: allowCustom,
		}
	}
	return &agentkit.QuestionSet{
		ID:    appr.ID,
		Items: items,
	}
}

func formatQuestionAnswers(qs *agentkit.QuestionSet, answers []string) string {
	if qs == nil || len(qs.Items) == 0 {
		return ""
	}
	if len(qs.Items) == 1 {
		if len(answers) > 0 {
			return strings.TrimSpace(answers[0])
		}
		return ""
	}
	var b strings.Builder
	for i, q := range qs.Items {
		ans := ""
		if i < len(answers) {
			ans = strings.TrimSpace(answers[i])
		}
		if ans == "" {
			ans = "(skipped)"
		}
		if i > 0 {
			b.WriteString("\n\n")
		}
		fmt.Fprintf(&b, "Q%d: %s\nA%d: %s", i+1, strings.TrimSpace(q.Question), i+1, ans)
	}
	return b.String()
}

func shortHomePath(p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return ""
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		if p == home {
			return "~"
		}
		if strings.HasPrefix(p, home+string(filepath.Separator)) {
			return "~" + p[len(home):]
		}
	}
	return p
}

func previewTailLines(chunks []agent.OutputChunk, limit int) []string {
	if limit <= 0 || len(chunks) == 0 {
		return nil
	}
	// Step 1: Trim trailing \r and \n across chunk boundaries without copying all chunks.
	endCi := len(chunks) - 1
	endBi := 0
	for endCi >= 0 {
		t := chunks[endCi].Text
		j := len(t)
		for j > 0 && (t[j-1] == '\n' || t[j-1] == '\r') {
			j--
		}
		if j > 0 {
			endBi = j
			break
		}
		endCi--
	}
	if endCi < 0 {
		return nil
	}

	// Step 2: Walk backwards to locate the start of the last `limit` lines.
	startCi, startBi := 0, 0
	newlines := 0
	found := false
	for ci := endCi; ci >= 0 && !found; ci-- {
		t := chunks[ci].Text
		hi := len(t)
		if ci == endCi {
			hi = endBi
		}
		for bi := hi - 1; bi >= 0; bi-- {
			if t[bi] == '\n' {
				newlines++
				if newlines == limit {
					startCi = ci
					startBi = bi + 1
					found = true
					break
				}
			}
		}
	}

	// Step 3: Slice or assemble only the tiny tail span.
	var raw string
	if startCi == endCi {
		raw = chunks[startCi].Text[startBi:endBi]
	} else {
		total := 0
		for ci := startCi; ci <= endCi; ci++ {
			lo, hi := 0, len(chunks[ci].Text)
			if ci == startCi {
				lo = startBi
			}
			if ci == endCi {
				hi = endBi
			}
			total += hi - lo
		}
		var sb strings.Builder
		sb.Grow(total)
		for ci := startCi; ci <= endCi; ci++ {
			lo, hi := 0, len(chunks[ci].Text)
			if ci == startCi {
				lo = startBi
			}
			if ci == endCi {
				hi = endBi
			}
			if lo < hi {
				sb.WriteString(chunks[ci].Text[lo:hi])
			}
		}
		raw = sb.String()
	}
	if strings.IndexByte(raw, '\r') >= 0 {
		raw = strings.ReplaceAll(raw, "\r\n", "\n")
	}

	out := make([]string, 0, limit)
	for {
		nl := strings.IndexByte(raw, '\n')
		if nl < 0 {
			out = append(out, CleanText(raw))
			break
		}
		out = append(out, CleanText(raw[:nl]))
		raw = raw[nl+1:]
	}
	return out
}

func singleLineSnippet(s string, maxChars int) string {
	if strings.IndexByte(s, '\r') >= 0 {
		s = strings.ReplaceAll(s, "\r\n", " ")
	}
	if strings.IndexByte(s, '\n') >= 0 {
		s = strings.ReplaceAll(s, "\n", " ")
	}
	s = strings.TrimSpace(s)
	rs := []rune(s)
	if maxChars > 1 && len(rs) > maxChars {
		return string(rs[:maxChars-1]) + "…"
	}
	return s
}

func subagentPhaseZH(phase string) string {
	switch phase {
	case "queued":
		return "排队"
	case "started", "running", "streaming", "tool":
		return "运行中"
	case "completed":
		return "完成"
	case "failed", "error":
		return "失败"
	case "cancelled", "interrupted":
		return "已取消"
	default:
		return CleanText(phase)
	}
}

func parseRunTimestamp(raw string) time.Time {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return time.Time{}
	}
	for _, lay := range []string{time.RFC3339Nano, time.RFC3339, "2006-01-02 15:04:05"} {
		if ts, err := time.Parse(lay, raw); err == nil {
			return ts
		}
	}
	return time.Time{}
}

func formatLocalTimestamp(raw string) string {
	ts := parseRunTimestamp(raw)
	if ts.IsZero() {
		return strings.TrimSpace(raw)
	}
	loc := ts.In(time.Local)
	now := time.Now().In(time.Local)
	age := now.Sub(loc)
	switch {
	case age >= 0 && age < time.Minute:
		return "刚刚"
	case age >= 0 && age < time.Hour:
		return fmt.Sprintf("%d 分钟前", int(age.Minutes()))
	case loc.Year() == now.Year() && loc.YearDay() == now.YearDay():
		return "今天 " + loc.Format("15:04")
	case loc.Year() == now.Year():
		return loc.Format("01-02 15:04")
	default:
		return loc.Format("2006-01-02 15:04")
	}
}

func formatApprovalScope(scope string) string {
	switch scope {
	case "allow_once":
		return "仅本次"
	case "allow_session":
		return "本会话"
	case "allow_rule":
		return "永久规则"
	case "allow_always":
		return "始终允许"
	default:
		return CleanText(scope)
	}
}

func localizeToolState(state string) string {
	switch state {
	case "completed":
		return "已完成"
	case "failed":
		return "失败"
	case "running":
		return "运行中"
	case "pending":
		return "等待中"
	case "denied":
		return "已拒绝"
	case "cancelled":
		return "已取消"
	default:
		return CleanText(state)
	}
}
