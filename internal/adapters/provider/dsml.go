package provider

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"sync/atomic"

	"github.com/xcfyl/cobo/internal/agent"
)

func init() {
	RegisterToolCallCodec("dsml", newDSMLCodecMiddleware)
}

type dsmlCodecModel struct {
	next agent.Model
}

func newDSMLCodecMiddleware(next agent.Model) agent.Model {
	if next == nil {
		return nil
	}
	return &dsmlCodecModel{next: next}
}

func (m *dsmlCodecModel) Generate(ctx context.Context, instructions string, history []agent.Message, specs []agent.Spec, delta func(agent.Fragment)) (agent.Reply, error) {
	var dsmlFilter *dsmlStreamFilter
	streamDelta := delta
	if len(specs) > 0 && delta != nil {
		dsmlFilter = newDSMLStreamFilter(delta)
		streamDelta = dsmlFilter.Push
	}
	reply, err := m.next.Generate(ctx, instructions, history, specs, streamDelta)
	if err != nil {
		return reply, err
	}
	if len(specs) > 0 && len(reply.Calls) == 0 && strings.Contains(reply.Text, "DSML") {
		if cleanText, recovered := recoverDSMLCalls(reply.Text, allowedToolSet(specs)); len(recovered) > 0 {
			reply.Text = cleanText
			reply.Calls = recovered
			return reply, nil
		}
	}
	if dsmlFilter != nil {
		dsmlFilter.Flush()
	}
	return reply, nil
}

var dsmlCallSeq atomic.Uint64

// DeepSeek V3.2 / DeepSeek-Flash occasionally leaks its internal DSML XML tool-call
// syntax directly into assistant content instead of emitting structured tool_calls:
//   - <｜DSML｜function_calls> ... </｜DSML｜function_calls>   (U+FF5C fullwidth pipe)
//   - <|DSML|function_calls> ... </|DSML|function_calls>       (ASCII pipe)
//   - <| | DSML | | calls> ... </| | DSML | | calls>           (spaced pipe / calls variant)
//
// The patterns below match all known delimiter variants while skipping fenced Markdown
// code blocks and validating recovered tool names against the active tool catalog.
var (
	reDSMLCallsBlock = regexp.MustCompile(
		`(?s)<[｜|][\s｜|▁]*DSML[\s｜|▁]*[｜|]\s*(?:(?:function|tool)_)?calls\s*>(.*?)</[｜|][\s｜|▁]*DSML[\s｜|▁]*[｜|]\s*(?:(?:function|tool)_)?calls\s*>`,
	)
	reDSMLInvoke = regexp.MustCompile(
		`(?s)<[｜|][\s｜|▁]*DSML[\s｜|▁]*[｜|]\s*invoke\s+name="([^"]+)"\s*>(.*?)</[｜|][\s｜|▁]*DSML[\s｜|▁]*[｜|]\s*invoke\s*>`,
	)
	reDSMLParam = regexp.MustCompile(
		`(?s)<[｜|][\s｜|▁]*DSML[\s｜|▁]*[｜|]\s*parameter\s+name="([^"]+)"(?:\s+string="(true|false)")?\s*>(.*?)</[｜|][\s｜|▁]*DSML[\s｜|▁]*[｜|]\s*parameter\s*>`,
	)
)

func nextDSMLCallID(idx int) string {
	var rnd [4]byte
	_, _ = rand.Read(rnd[:])
	seq := dsmlCallSeq.Add(1)
	return fmt.Sprintf("call_dsml_%s_%x_%d", hex.EncodeToString(rnd[:]), seq, idx)
}

func allowedToolSet(specs []agent.Spec) map[string]bool {
	if len(specs) == 0 {
		return nil
	}
	set := make(map[string]bool, len(specs))
	for _, s := range specs {
		if s.Name != "" {
			set[s.Name] = true
		}
	}
	return set
}

// recoverDSMLCalls inspects assistant prose for leaked DeepSeek DSML tool-call markup
// outside Markdown fenced code blocks. When allowedTools is non-empty, only invocations
// naming an active tool are recovered so prose examples are never misexecuted.
func recoverDSMLCalls(text string, allowedTools map[string]bool) (cleanText string, calls []agent.Call) {
	if !strings.Contains(text, "DSML") {
		return text, nil
	}
	fences := markdownFenceSpans(text)
	inFence := func(pos int) bool {
		for _, sp := range fences {
			if pos >= sp[0] && pos < sp[1] {
				return true
			}
		}
		return false
	}

	// Prefer outer <...DSML...(function_)?calls>...</...DSML...(function_)?calls> blocks;
	// fall back to bare top-level <...DSML...invoke> blocks if the wrapper was omitted.
	type span struct{ start, end int }
	var removeSpans []span
	callIdx := 0

	extractInvokes := func(body string, baseOffset int) int {
		added := 0
		for _, m := range reDSMLInvoke.FindAllStringSubmatchIndex(body, -1) {
			absStart := baseOffset + m[0]
			if inFence(absStart) {
				continue
			}
			name := strings.TrimSpace(body[m[2]:m[3]])
			if name == "" {
				continue
			}
			if len(allowedTools) > 0 && !allowedTools[name] {
				continue
			}
			args, ok := parseDSMLParameters(body[m[4]:m[5]])
			if !ok {
				continue
			}
			callIdx++
			calls = append(calls, agent.Call{
				ID:   nextDSMLCallID(callIdx),
				Name: name,
				Args: args,
			})
			added++
		}
		return added
	}

	for _, bm := range reDSMLCallsBlock.FindAllStringSubmatchIndex(text, -1) {
		if inFence(bm[0]) {
			continue
		}
		if extractInvokes(text[bm[2]:bm[3]], bm[2]) > 0 {
			removeSpans = append(removeSpans, span{start: bm[0], end: bm[1]})
		}
	}

	if len(calls) == 0 {
		for _, m := range reDSMLInvoke.FindAllStringSubmatchIndex(text, -1) {
			if inFence(m[0]) {
				continue
			}
			name := strings.TrimSpace(text[m[2]:m[3]])
			if name == "" || (len(allowedTools) > 0 && !allowedTools[name]) {
				continue
			}
			args, ok := parseDSMLParameters(text[m[4]:m[5]])
			if !ok {
				continue
			}
			callIdx++
			calls = append(calls, agent.Call{
				ID:   nextDSMLCallID(callIdx),
				Name: name,
				Args: args,
			})
			removeSpans = append(removeSpans, span{start: m[0], end: m[1]})
		}
	}

	if len(calls) == 0 {
		return text, nil
	}

	var kept strings.Builder
	cursor := 0
	for _, sp := range removeSpans {
		if sp.start > cursor {
			kept.WriteString(text[cursor:sp.start])
		}
		cursor = sp.end
	}
	if cursor < len(text) {
		kept.WriteString(text[cursor:])
	}
	return strings.TrimSpace(kept.String()), calls
}

func parseDSMLParameters(body string) (json.RawMessage, bool) {
	matches := reDSMLParam.FindAllStringSubmatch(body, -1)
	if len(matches) == 0 {
		if strings.TrimSpace(body) == "" {
			return json.RawMessage(`{}`), true
		}
		// Raw JSON body without <parameter> tags (rare fallback).
		trimmed := bytes.TrimSpace([]byte(body))
		if len(trimmed) > 0 && trimmed[0] == '{' && json.Valid(trimmed) {
			return json.RawMessage(trimmed), true
		}
		return nil, false
	}

	obj := make(map[string]json.RawMessage, len(matches))
	for _, m := range matches {
		key := strings.TrimSpace(m[1])
		if key == "" {
			continue
		}
		strFlag := m[2]
		val := m[3]
		switch strFlag {
		case "false":
			trimmed := bytes.TrimSpace([]byte(val))
			if len(trimmed) > 0 && json.Valid(trimmed) {
				cp := make([]byte, len(trimmed))
				copy(cp, trimmed)
				obj[key] = json.RawMessage(cp)
			} else {
				enc, err := json.Marshal(val)
				if err != nil {
					return nil, false
				}
				obj[key] = enc
			}
		case "true":
			enc, err := json.Marshal(val)
			if err != nil {
				return nil, false
			}
			obj[key] = enc
		default:
			trimmed := bytes.TrimSpace([]byte(val))
			if len(trimmed) > 0 && (trimmed[0] == '{' || trimmed[0] == '[' || string(trimmed) == "true" || string(trimmed) == "false" || string(trimmed) == "null") && json.Valid(trimmed) {
				cp := make([]byte, len(trimmed))
				copy(cp, trimmed)
				obj[key] = json.RawMessage(cp)
			} else {
				enc, err := json.Marshal(val)
				if err != nil {
					return nil, false
				}
				obj[key] = enc
			}
		}
	}
	raw, err := json.Marshal(obj)
	if err != nil {
		return nil, false
	}
	return json.RawMessage(raw), true
}

// markdownFenceSpans returns [start, end) byte spans of fenced code blocks (``` or ~~~)
// so DSML examples discussed inside code blocks are never misparsed as live tool calls.
func markdownFenceSpans(text string) [][2]int {
	var spans [][2]int
	inFence := false
	fenceChar := byte(0)
	fenceLen := 0
	fenceStart := 0
	pos := 0
	for pos < len(text) {
		nl := strings.IndexByte(text[pos:], '\n')
		lineEnd := len(text)
		nextPos := len(text)
		if nl >= 0 {
			lineEnd = pos + nl
			nextPos = lineEnd + 1
		}
		trimmed := strings.TrimLeft(text[pos:lineEnd], " \t")
		if len(trimmed) >= 3 && (trimmed[0] == '`' || trimmed[0] == '~') {
			ch := trimmed[0]
			n := 0
			for n < len(trimmed) && trimmed[n] == ch {
				n++
			}
			if !inFence {
				inFence = true
				fenceChar = ch
				fenceLen = n
				fenceStart = pos
			} else if ch == fenceChar && n >= fenceLen && strings.TrimSpace(trimmed[n:]) == "" {
				spans = append(spans, [2]int{fenceStart, nextPos})
				inFence = false
			}
		}
		pos = nextPos
	}
	if inFence {
		spans = append(spans, [2]int{fenceStart, len(text)})
	}
	return spans
}

// dsmlStreamFilter wraps a live streaming delta callback so leaked DeepSeek DSML
// markup never flashes across the user's transcript while streaming. Normal prose
// streams with zero latency; any held text is flushed cleanly if no valid DSML tool
// calls are recovered at end-of-turn.
type dsmlStreamFilter struct {
	next        func(agent.Fragment)
	pending     strings.Builder
	held        strings.Builder
	suppressing bool
	inFence     bool
	fenceChar   byte
	fenceLen    int
	atLineStart bool
	lineBuf     strings.Builder
}

func newDSMLStreamFilter(next func(agent.Fragment)) *dsmlStreamFilter {
	return &dsmlStreamFilter{
		next:        next,
		atLineStart: true,
	}
}

func (f *dsmlStreamFilter) Push(frag agent.Fragment) {
	if f.next == nil {
		return
	}
	if frag.Reasoning || frag.Text == "" {
		f.next(frag)
		return
	}
	if f.suppressing {
		f.held.WriteString(frag.Text)
		return
	}

	var emit strings.Builder
	s := frag.Text
	for i := 0; i < len(s); {
		if f.pending.Len() > 0 {
			// Advance byte-by-byte (or rune-by-rune) while testing potential DSML prefix.
			rLen := utf8RuneLenAt(s, i)
			f.pending.WriteString(s[i : i+rLen])
			i += rLen
			confirmed, possible := inspectDSMLPrefix(f.pending.String())
			if confirmed {
				f.suppressing = true
				f.held.WriteString(f.pending.String())
				f.pending.Reset()
				if i < len(s) {
					f.held.WriteString(s[i:])
				}
				break
			}
			if !possible {
				flushed := f.pending.String()
				f.pending.Reset()
				f.trackFences(flushed)
				emit.WriteString(flushed)
			}
			continue
		}

		if !f.inFence && s[i] == '<' {
			f.pending.WriteByte('<')
			i++
			continue
		}

		// Fast path: scan up to next '<' (when not in fence) or next '\n'.
		start := i
		for i < len(s) {
			if !f.inFence && s[i] == '<' {
				break
			}
			ch := s[i]
			i++
			if ch == '\n' {
				f.trackFences(s[start:i])
				emit.WriteString(s[start:i])
				start = i
				break
			}
		}
		if i > start {
			f.trackFences(s[start:i])
			emit.WriteString(s[start:i])
		}
	}

	if emit.Len() > 0 {
		f.next(agent.Fragment{Text: emit.String()})
	}
}

// Flush emits any buffered prefix or held text when end-of-turn recovery found no
// valid DSML tool calls (so partial/normal prose is never dropped).
func (f *dsmlStreamFilter) Flush() {
	if f.next == nil {
		return
	}
	if f.pending.Len() > 0 {
		f.next(agent.Fragment{Text: f.pending.String()})
		f.pending.Reset()
	}
	if f.held.Len() > 0 {
		f.next(agent.Fragment{Text: f.held.String()})
		f.held.Reset()
	}
	f.suppressing = false
}

func (f *dsmlStreamFilter) trackFences(chunk string) {
	for i := 0; i < len(chunk); i++ {
		ch := chunk[i]
		if ch == '\n' {
			f.updateFenceFromLine(f.lineBuf.String())
			f.lineBuf.Reset()
			f.atLineStart = true
			continue
		}
		if f.atLineStart || f.lineBuf.Len() < 32 {
			f.lineBuf.WriteByte(ch)
		}
		f.atLineStart = false
	}
}

func (f *dsmlStreamFilter) updateFenceFromLine(line string) {
	trimmed := strings.TrimLeft(line, " \t")
	if len(trimmed) < 3 || (trimmed[0] != '`' && trimmed[0] != '~') {
		return
	}
	ch := trimmed[0]
	n := 0
	for n < len(trimmed) && trimmed[n] == ch {
		n++
	}
	if !f.inFence {
		f.inFence = true
		f.fenceChar = ch
		f.fenceLen = n
	} else if ch == f.fenceChar && n >= f.fenceLen && strings.TrimSpace(trimmed[n:]) == "" {
		f.inFence = false
	}
}

func utf8RuneLenAt(s string, i int) int {
	b := s[i]
	switch {
	case b < 0x80:
		return 1
	case b&0xe0 == 0xc0 && i+2 <= len(s):
		return 2
	case b&0xf0 == 0xe0 && i+3 <= len(s):
		return 3
	case b&0xf8 == 0xf0 && i+4 <= len(s):
		return 4
	default:
		return 1
	}
}

// inspectDSMLPrefix checks whether a '<'-anchored prefix is a confirmed DSML opener
// ("<|DSML", "<｜DSML", "<| | DSML") or still a viable prefix of one.
func inspectDSMLPrefix(s string) (confirmed bool, possible bool) {
	if len(s) == 0 || s[0] != '<' {
		return false, false
	}
	if len(s) == 1 {
		return false, true
	}
	rest := s[1:]
	if len(rest) > 24 {
		return false, false
	}
	// Strip optional '/' and any pipe/space separator runes ('|', '｜', ' ', '▁').
	hasPipe := false
	idx := 0
	if idx < len(rest) && rest[idx] == '/' {
		idx++
	}
	for idx < len(rest) {
		if rest[idx] == '|' {
			hasPipe = true
			idx++
			continue
		}
		if rest[idx] == ' ' {
			if !hasPipe {
				return false, false // "< foo" is normal prose comparison, never DSML
			}
			idx++
			continue
		}
		if strings.HasPrefix(rest[idx:], "｜") {
			hasPipe = true
			idx += len("｜")
			continue
		}
		if strings.HasPrefix(rest[idx:], "▁") {
			if !hasPipe {
				return false, false
			}
			idx += len("▁")
			continue
		}
		break
	}
	if idx == len(rest) {
		return false, hasPipe || rest == "/"
	}
	if !hasPipe {
		return false, false
	}
	tail := rest[idx:]
	if strings.HasPrefix(tail, "DSML") {
		return true, true
	}
	if strings.HasPrefix("DSML", tail) {
		return false, true
	}
	return false, false
}
