package markdown

import (
	"strconv"
	"strings"
)

// BlockKind classifies a top-level Markdown AST block produced by ParseBlocks.
type BlockKind uint8

const (
	BlockHeading BlockKind = iota
	BlockParagraph
	BlockCodeFence
	BlockTable
	BlockList
	BlockBlockquote
	BlockCallout
	BlockRule
)

// String returns a human-readable name for k.
func (k BlockKind) String() string {
	switch k {
	case BlockHeading:
		return "heading"
	case BlockParagraph:
		return "paragraph"
	case BlockCodeFence:
		return "code_fence"
	case BlockTable:
		return "table"
	case BlockList:
		return "list"
	case BlockBlockquote:
		return "blockquote"
	case BlockCallout:
		return "callout"
	case BlockRule:
		return "rule"
	default:
		return "unknown"
	}
}

// Block is a single parsed Markdown block with stable content hashing for
// incremental streaming and per-block layout memoization.
type Block struct {
	Kind      BlockKind
	Raw       string
	Hash      uint64
	Lang      string
	Level     int
	AlertType string
	Closed    bool
}

// parsedBlock carries internal layout and incremental stream-cursor metadata
// alongside the public Block value.
type parsedBlock struct {
	block         Block
	start         int  // byte offset in normalized source
	end           int  // exclusive byte offset in normalized source
	gapBefore     bool // insert a blank visual line when preceded by another block
	gapAfter      bool // insert a blank visual line when followed by another block
	streamSafe    bool // appending arbitrary bytes at safeEnd cannot alter this block
	safeEnd       int  // byte offset in normalized source up to which prefix is immutable
	safeEndsBlank bool // whether a blank line occurred right before safeEnd
}

// ParseBlocks incrementally splits Markdown source into typed blocks.
// Each block carries a deterministic FNV-1a Hash and Closed status indicating
// whether the block is syntactically terminated.
func ParseBlocks(src string) []Block {
	if src == "" {
		return nil
	}
	norm := normalizeNewlines(src)
	parsed := parseInternalBlocks(norm, false)
	if len(parsed) == 0 {
		return nil
	}
	out := make([]Block, len(parsed))
	for i := range parsed {
		out[i] = parsed[i].block
	}
	return out
}

func parseInternalBlocks(s string, initBlank bool) []parsedBlock {
	var out []parsedBlock
	hadBlank := initBlank
	n := len(s)

	// lockPrev marks the preceding block as closed; when immutable is true and the
	// terminator itself cannot be invalidated by appended bytes, it also locks streamSafe.
	lockPrev := func(immutable bool, boundary int, endsBlank bool) {
		if len(out) == 0 {
			return
		}
		prev := &out[len(out)-1]
		prev.block.Closed = true
		if immutable {
			prev.streamSafe = true
			prev.safeEnd = boundary
			prev.safeEndsBlank = endsBlank
		}
	}

	for pos := 0; pos < n; {
		line, lineEnd, nextPos, hasNL := nextLine(s, pos)
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			if hasNL {
				hadBlank = true
				lockPrev(true, nextPos, true)
			}
			pos = nextPos
			continue
		}

		// Fenced code block (``` or ~~~)
		if fch, fln, info := parseFenceMarker(line); fln >= 3 {
			lockPrev(hasNL, pos, hadBlank)
			start := pos
			end := lineEnd
			endNL := hasNL
			closed := false
			pos = nextPos
			for pos < n {
				l2, le2, np2, nl2 := nextLine(s, pos)
				c2, n2, r2 := parseFenceMarker(l2)
				end = le2
				endNL = nl2
				pos = np2
				if c2 == fch && n2 >= fln && strings.TrimSpace(r2) == "" {
					closed = true
					break
				}
			}
			raw := s[start:end]
			pb := parsedBlock{
				block: Block{
					Kind:   BlockCodeFence,
					Raw:    raw,
					Hash:   hashBlock(BlockCodeFence, raw),
					Lang:   fenceLang(info),
					Closed: closed,
				},
				start:     start,
				end:       end,
				gapBefore: true,
				gapAfter:  true,
			}
			if closed && endNL {
				pb.streamSafe = true
				pb.safeEnd = pos
				pb.safeEndsBlank = true
			}
			out = append(out, pb)
			hadBlank = false
			continue
		}

		// Horizontal rule
		if isHR(trimmed) {
			lockPrev(hasNL, pos, hadBlank)
			raw := s[pos:lineEnd]
			pb := parsedBlock{
				block: Block{
					Kind:   BlockRule,
					Raw:    raw,
					Hash:   hashBlock(BlockRule, raw),
					Closed: hasNL,
				},
				start:     pos,
				end:       lineEnd,
				gapBefore: true,
			}
			if hasNL {
				pb.streamSafe = true
				pb.safeEnd = nextPos
			}
			out = append(out, pb)
			pos = nextPos
			hadBlank = false
			continue
		}

		// ATX heading (# through ######)
		if depth, _, ok := parseHeading(line); ok {
			lockPrev(hasNL, pos, hadBlank)
			raw := s[pos:lineEnd]
			pb := parsedBlock{
				block: Block{
					Kind:   BlockHeading,
					Raw:    raw,
					Hash:   hashBlock(BlockHeading, raw),
					Level:  depth,
					Closed: hasNL,
				},
				start:     pos,
				end:       lineEnd,
				gapBefore: true,
			}
			if hasNL {
				pb.streamSafe = true
				pb.safeEnd = nextPos
			}
			out = append(out, pb)
			pos = nextPos
			hadBlank = false
			continue
		}

		// GFM table (header | row + | --- | separator)
		if nextPos < n && strings.Contains(line, "|") {
			sepLine, sepEnd, afterSep, _ := nextLine(s, nextPos)
			if isTableSep(sepLine) {
				lockPrev(false, pos, hadBlank)
				start := pos
				end := sepEnd
				pos = afterSep
				for pos < n {
					cur, curEnd, curNext, _ := nextLine(s, pos)
					if strings.TrimSpace(cur) == "" || !strings.Contains(cur, "|") {
						break
					}
					end = curEnd
					pos = curNext
				}
				raw := s[start:end]
				out = append(out, parsedBlock{
					block: Block{
						Kind: BlockTable,
						Raw:  raw,
						Hash: hashBlock(BlockTable, raw),
					},
					start:     start,
					end:       end,
					gapBefore: true,
					gapAfter:  true,
				})
				hadBlank = false
				continue
			}
		}

		// Blockquote (> ...) or GitHub Callout Alert (> [!NOTE], ...)
		if strings.HasPrefix(trimmed, ">") {
			lockPrev(false, pos, hadBlank)
			start := pos
			end := lineEnd
			firstInner := stripQuotePrefix(line)
			pos = nextPos
			for pos < n {
				cur, curEnd, curNext, _ := nextLine(s, pos)
				if !strings.HasPrefix(strings.TrimSpace(cur), ">") {
					break
				}
				end = curEnd
				pos = curNext
			}
			raw := s[start:end]
			kind := BlockBlockquote
			alertType := ""
			if at, _, ok := parseCalloutMarker(firstInner); ok {
				kind = BlockCallout
				alertType = at
			}
			out = append(out, parsedBlock{
				block: Block{
					Kind:      kind,
					Raw:       raw,
					Hash:      hashBlock(kind, raw),
					AlertType: alertType,
				},
				start:     start,
				end:       end,
				gapBefore: true,
				gapAfter:  true,
			})
			hadBlank = false
			continue
		}

		// Bullet / Task / Ordered list block
		if _, _, _, ok := parseListItemRaw(line); ok {
			lockPrev(false, pos, hadBlank)
			start := pos
			end := lineEnd
			pos = nextPos
			for pos < n {
				cur, curEnd, curNext, _ := nextLine(s, pos)
				if _, _, _, ok := parseListItemRaw(cur); !ok {
					break
				}
				end = curEnd
				pos = curNext
			}
			raw := s[start:end]
			out = append(out, parsedBlock{
				block: Block{
					Kind: BlockList,
					Raw:  raw,
					Hash: hashBlock(BlockList, raw),
				},
				start:     start,
				end:       end,
				gapBefore: hadBlank,
			})
			hadBlank = false
			continue
		}

		// Regular paragraph (consecutive plain lines until blank or next block start)
		lockPrev(false, pos, hadBlank)
		start := pos
		end := lineEnd
		pos = nextPos
		for pos < n {
			cur, curEnd, curNext, _ := nextLine(s, pos)
			ct := strings.TrimSpace(cur)
			if ct == "" || isHR(ct) || strings.HasPrefix(ct, ">") {
				break
			}
			if _, fln, _ := parseFenceMarker(cur); fln >= 3 {
				break
			}
			if _, _, ok := parseHeading(cur); ok {
				break
			}
			if _, _, _, ok := parseListItemRaw(cur); ok {
				break
			}
			if curNext < n && strings.Contains(cur, "|") {
				peek, _, _, _ := nextLine(s, curNext)
				if isTableSep(peek) {
					break
				}
			}
			end = curEnd
			pos = curNext
		}
		raw := s[start:end]
		out = append(out, parsedBlock{
			block: Block{
				Kind: BlockParagraph,
				Raw:  raw,
				Hash: hashBlock(BlockParagraph, raw),
			},
			start:     start,
			end:       end,
			gapBefore: hadBlank,
		})
		hadBlank = false
	}

	return out
}

const (
	fnvOffset64 uint64 = 14695981039346656037
	fnvPrime64  uint64 = 1099511628211
)

// fnv64 computes FNV-1a 64-bit over s without heap allocations.
func fnv64(s string) uint64 {
	h := fnvOffset64
	for i := 0; i < len(s); i++ {
		h ^= uint64(s[i])
		h *= fnvPrime64
	}
	return h
}

func hashBlock(kind BlockKind, raw string) uint64 {
	h := fnvOffset64
	h ^= uint64(kind)
	h *= fnvPrime64
	h ^= 0xff
	h *= fnvPrime64
	for i := 0; i < len(raw); i++ {
		h ^= uint64(raw[i])
		h *= fnvPrime64
	}
	return h
}

func normalizeNewlines(src string) string {
	if !strings.Contains(src, "\r") {
		return src
	}
	return strings.ReplaceAll(src, "\r\n", "\n")
}

func nextLine(s string, pos int) (line string, lineEnd, nextPos int, hasNL bool) {
	nl := strings.IndexByte(s[pos:], '\n')
	if nl < 0 {
		return s[pos:], len(s), len(s), false
	}
	return s[pos : pos+nl], pos + nl, pos + nl + 1, true
}

func stripQuotePrefix(line string) string {
	s := strings.TrimPrefix(strings.TrimSpace(line), ">")
	return strings.TrimPrefix(s, " ")
}

func parseFenceMarker(line string) (byte, int, string) {
	trimmed := strings.TrimLeft(line, " ")
	if len(line)-len(trimmed) > 3 || len(trimmed) < 3 {
		return 0, 0, ""
	}
	ch := trimmed[0]
	if ch != '`' && ch != '~' {
		return 0, 0, ""
	}
	n := 0
	for n < len(trimmed) && trimmed[n] == ch {
		n++
	}
	rest := strings.TrimSpace(trimmed[n:])
	if ch == '`' && strings.IndexByte(rest, '`') >= 0 {
		return 0, 0, ""
	}
	return ch, n, rest
}

func fenceLang(info string) string {
	label := strings.TrimSpace(info)
	if sp := strings.IndexAny(label, " \t"); sp >= 0 {
		label = label[:sp]
	}
	return label
}

// codeFenceBody extracts the raw code payload inside a BlockCodeFence block.
// hasBody is false when an unclosed fence has no newline after its opening line yet.
func codeFenceBody(b Block) (body string, hasBody bool) {
	nl := strings.IndexByte(b.Raw, '\n')
	if nl < 0 {
		return "", false
	}
	rest := b.Raw[nl+1:]
	if b.Closed {
		lastNL := strings.LastIndexByte(rest, '\n')
		if lastNL < 0 {
			// Empty closed fence (e.g. "```go\n```").
			return "", true
		}
		return rest[:lastNL], true
	}
	return rest, true
}

func parseHeading(line string) (int, string, bool) {
	trimmed := strings.TrimLeft(line, " ")
	if len(line)-len(trimmed) > 3 {
		return 0, "", false
	}
	n := 0
	for n < len(trimmed) && n < 6 && trimmed[n] == '#' {
		n++
	}
	if n == 0 || n >= len(trimmed) || trimmed[n] != ' ' {
		return 0, "", false
	}
	return n, strings.TrimSpace(trimmed[n+1:]), true
}

// parseCalloutMarker detects GitHub-flavored callout alert headers such as
// "[!NOTE]", "[!TIP]", "[!IMPORTANT]", "[!WARNING]", "[!CAUTION]" (case-insensitive).
func parseCalloutMarker(line string) (alertType string, rest string, ok bool) {
	trimmed := strings.TrimLeft(line, " \t")
	if !strings.HasPrefix(trimmed, "[!") {
		return "", "", false
	}
	closeIdx := strings.IndexByte(trimmed, ']')
	if closeIdx <= 2 {
		return "", "", false
	}
	after := trimmed[closeIdx+1:]
	if after != "" && after[0] != ' ' && after[0] != '\t' {
		return "", "", false
	}
	tag := strings.ToUpper(trimmed[2:closeIdx])
	switch tag {
	case "NOTE", "TIP", "IMPORTANT", "WARNING", "CAUTION":
		return tag, strings.TrimSpace(after), true
	default:
		return "", "", false
	}
}

type listMarkerKind uint8

const (
	listBullet listMarkerKind = iota
	listTaskChecked
	listTaskUnchecked
	listOrdered
)

func parseListItemRaw(line string) (kind listMarkerKind, marker string, body string, ok bool) {
	trimmed := strings.TrimLeft(line, " ")
	indent := len(line) - len(trimmed)
	pad := strings.Repeat(" ", min(indent, 6))
	if len(trimmed) >= 2 && (trimmed[0] == '-' || trimmed[0] == '*' || trimmed[0] == '+') && trimmed[1] == ' ' {
		after := trimmed[2:]
		if strings.HasPrefix(after, "[x] ") || strings.HasPrefix(after, "[X] ") {
			return listTaskChecked, pad + "☑ ", after[4:], true
		}
		if strings.HasPrefix(after, "[ ] ") {
			return listTaskUnchecked, pad + "☐ ", after[4:], true
		}
		if after == "[x]" || after == "[X]" {
			return listTaskChecked, pad + "☑ ", "", true
		}
		if after == "[ ]" {
			return listTaskUnchecked, pad + "☐ ", "", true
		}
		return listBullet, pad + "– ", after, true
	}
	dot := strings.Index(trimmed, ". ")
	if dot > 0 && dot <= 3 {
		if _, err := strconv.Atoi(trimmed[:dot]); err == nil {
			return listOrdered, pad + trimmed[:dot] + ". ", trimmed[dot+2:], true
		}
	}
	return 0, "", "", false
}

func isHR(trimmed string) bool {
	if len(trimmed) < 3 {
		return false
	}
	ch := trimmed[0]
	if ch != '-' && ch != '*' && ch != '_' {
		return false
	}
	count := 0
	for i := 0; i < len(trimmed); i++ {
		if trimmed[i] == ch {
			count++
		} else if trimmed[i] != ' ' {
			return false
		}
	}
	return count >= 3
}

func isTableSep(line string) bool {
	t := strings.TrimSpace(line)
	if !strings.Contains(t, "-") || !strings.Contains(t, "|") {
		return false
	}
	cells := splitTableRow(t)
	if len(cells) == 0 {
		return false
	}
	sawDash := false
	for _, cell := range cells {
		if cell == "" {
			return false
		}
		s := cell
		if strings.HasPrefix(s, ":") {
			s = s[1:]
		}
		if strings.HasSuffix(s, ":") {
			s = s[:len(s)-1]
		}
		if len(s) == 0 {
			return false
		}
		for i := 0; i < len(s); i++ {
			if s[i] != '-' {
				return false
			}
		}
		sawDash = true
	}
	return sawDash
}

type tableAlign uint8

const (
	alignLeft tableAlign = iota
	alignCenter
	alignRight
)

func parseTableAligns(sepLine string, cols int) []tableAlign {
	aligns := make([]tableAlign, cols)
	cells := splitTableRow(sepLine)
	for i := 0; i < cols && i < len(cells); i++ {
		c := strings.TrimSpace(cells[i])
		left := strings.HasPrefix(c, ":")
		right := strings.HasSuffix(c, ":")
		switch {
		case left && right && len(c) >= 2:
			aligns[i] = alignCenter
		case right:
			aligns[i] = alignRight
		default:
			aligns[i] = alignLeft
		}
	}
	return aligns
}

// splitTableRow splits a GFM pipe table row into trimmed cells, respecting escaped `\|`.
func splitTableRow(raw string) []string {
	t := strings.TrimSpace(raw)
	t = strings.TrimPrefix(t, "|")
	if strings.HasSuffix(t, "|") && !strings.HasSuffix(t, `\|`) {
		t = t[:len(t)-1]
	}
	if !strings.Contains(t, `\|`) {
		parts := strings.Split(t, "|")
		for i := range parts {
			parts[i] = strings.TrimSpace(parts[i])
		}
		return parts
	}
	var parts []string
	var cur strings.Builder
	for i := 0; i < len(t); i++ {
		if t[i] == '\\' && i+1 < len(t) && t[i+1] == '|' {
			cur.WriteByte('|')
			i++
			continue
		}
		if t[i] == '|' {
			parts = append(parts, strings.TrimSpace(cur.String()))
			cur.Reset()
			continue
		}
		cur.WriteByte(t[i])
	}
	parts = append(parts, strings.TrimSpace(cur.String()))
	return parts
}
