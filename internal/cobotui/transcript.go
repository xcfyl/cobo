package cobotui

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"cobo.local/agent/internal/agent"
	"cobo.local/agent/internal/app"
	"github.com/xcfyl/cobo/pkg/tui/agentkit"
	"github.com/xcfyl/cobo/pkg/tui/diffview"
	"github.com/xcfyl/cobo/pkg/tui/widget"
)

// projectBlocks maps Cobo's hydrated SessionState into immutable keyed agentkit.Block
// entries rendered lazily by agentkit.TranscriptView's Fenwick-tree VirtualList.
// When blockBySeq is non-nil, it records each message Seq's first block ID for /find jumps.
func projectBlocks(s *SessionState, connState, connErr string, blockBySeq map[int64]string) []agentkit.Block {
	if blockBySeq != nil {
		clear(blockBySeq)
	}
	if s == nil || !s.Loaded {
		if connState == "error" && connErr != "" {
			return []agentkit.Block{{
				ID:   "conn:error",
				Kind: agentkit.BlockNotice,
				Text: "无法连接 cobod：" + CleanText(connErr),
				Tone: widget.ToneDanger,
			}}
		}
		return nil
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

	turnNum := 0
	for _, m := range s.Snap.Messages {
		switch m.Role {
		case "tool":
			appendCompaction(m.Seq)
			continue

		case "user":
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
			if reason := strings.TrimSpace(m.Reasoning); reason != "" {
				id := fmt.Sprintf("seq:%d:reason", m.Seq)
				blocks = append(blocks, agentkit.Block{
					ID:   id,
					Kind: agentkit.BlockReasoning,
					Text: reason,
				})
				recordSeq(m.Seq, id)
			}

			if len(m.Calls) > 0 {
				var regular []agentkit.ToolCall
				var subs []agentkit.SubagentInfo
				var inlineDiffs []diffview.Diff
				var diffIDs []string

				for _, c := range m.Calls {
					args := decodeArgs(c.Args)
					rec := s.ToolByID(c.ID)
					res := toolResults[c.ID]
					if c.Name == "run_subagent" {
						if sa, ok := subByCall[c.ID]; ok {
							subs = append(subs, projectSubagent(sa))
							continue
						}
					}
					state := "completed"
					var durMs int64
					var preview []string
					if rec != nil {
						if rec.State != "" {
							state = rec.State
						}
						if rec.Execution != nil {
							durMs = rec.Execution.DurationMs
						}
						if len(rec.Preview) > 0 {
							preview = previewTailLines(rec.Preview, 3)
						}
					}
					regular = append(regular, agentkit.ToolCall{
						ID:         c.ID,
						Name:       c.Name,
						Args:       args,
						Result:     res.Text,
						Preview:    preview,
						State:      state,
						DurationMs: durMs,
						SpillRef:   extractSpillName(res.Text),
					})
					if d := buildEditDiff(c.Name, args); d != nil {
						inlineDiffs = append(inlineDiffs, *d)
						diffIDs = append(diffIDs, c.ID)
					}
				}

				if len(regular) > 0 {
					id := fmt.Sprintf("seq:%d:tools", m.Seq)
					blocks = append(blocks, agentkit.Block{
						ID:    id,
						Kind:  agentkit.BlockToolGroup,
						Calls: regular,
					})
					recordSeq(m.Seq, id)
				}
				if len(subs) > 0 {
					id := fmt.Sprintf("seq:%d:subagents", m.Seq)
					blocks = append(blocks, agentkit.Block{
						ID:        id,
						Kind:      agentkit.BlockSubagentTree,
						Subagents: subs,
					})
					recordSeq(m.Seq, id)
				}
				for i := range inlineDiffs {
					d := inlineDiffs[i]
					id := fmt.Sprintf("seq:%d:diff:%s", m.Seq, diffIDs[i])
					blocks = append(blocks, agentkit.Block{
						ID:   id,
						Kind: agentkit.BlockDiff,
						Diff: &d,
					})
					recordSeq(m.Seq, id)
				}
			}

			if txt := strings.TrimSpace(m.Text); txt != "" {
				id := fmt.Sprintf("seq:%d:text", m.Seq)
				blocks = append(blocks, agentkit.Block{
					ID:   id,
					Kind: agentkit.BlockAssistant,
					Text: txt,
				})
				recordSeq(m.Seq, id)
			}
			appendCompaction(m.Seq)
		}
	}

	// Include live partial streaming reasoning / prose when a run is actively emitting tokens.
	if s.ActiveRun() != nil {
		p := s.Snap.Partial
		if r := strings.TrimSpace(p.Reasoning); r != "" {
			blocks = append(blocks, agentkit.Block{
				ID:        "partial:reason:" + p.RunID,
				Kind:      agentkit.BlockReasoning,
				Text:      r,
				Streaming: true,
			})
		}
		if txt := strings.TrimSpace(p.Text); txt != "" {
			blocks = append(blocks, agentkit.Block{
				ID:        "partial:text:" + p.RunID,
				Kind:      agentkit.BlockAssistant,
				Text:      txt,
				Streaming: true,
			})
		}
	}

	// Append recorded workspace undo notices.
	for i, u := range s.Undone {
		blocks = append(blocks, agentkit.Block{
			ID:   fmt.Sprintf("undo:%d:%d", u.Event, i),
			Kind: agentkit.BlockNotice,
			Text: "⟲ " + FormatUndoSummary(u.Result),
			Tone: widget.ToneAccent,
		})
	}

	return blocks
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

func projectApproval(appr *app.Approval, pendingCount int) *agentkit.ApprovalRequest {
	if appr == nil || isQuestionApproval(appr) {
		return nil
	}
	args := decodeArgs(appr.Args)
	headline := appr.Tool
	if p, _ := args["path"].(string); strings.TrimSpace(p) != "" {
		headline = p
	} else if cmd, _ := args["command"].(string); strings.TrimSpace(cmd) != "" {
		headline = singleLineSnippet(CleanText(cmd), 72)
	} else if u, _ := args["url"].(string); strings.TrimSpace(u) != "" {
		headline = singleLineSnippet(CleanText(u), 72)
	}
	risk := widget.ToneWarning
	if appr.Tool == "shell" {
		risk = widget.ToneDanger
	}
	return &agentkit.ApprovalRequest{
		ID:            appr.ID,
		ToolName:      appr.Tool,
		Headline:      headline,
		Detail:        CleanText(appr.Reason),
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
	var sb strings.Builder
	for _, c := range chunks {
		sb.WriteString(c.Text)
	}
	raw := strings.ReplaceAll(strings.TrimRight(sb.String(), "\r\n"), "\r\n", "\n")
	if raw == "" {
		return nil
	}
	lines := strings.Split(raw, "\n")
	if len(lines) > limit {
		lines = lines[len(lines)-limit:]
	}
	for i := range lines {
		lines[i] = CleanText(lines[i])
	}
	return lines
}

func singleLineSnippet(s string, maxChars int) string {
	s = strings.TrimSpace(strings.ReplaceAll(strings.ReplaceAll(s, "\r\n", " "), "\n", " "))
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
