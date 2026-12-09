package widget

import (
	"unicode"

	"github.com/xcfyl/cobo/pkg/tui/buffer"
	"github.com/xcfyl/cobo/pkg/tui/color"
	"github.com/xcfyl/cobo/pkg/tui/text"
)

const (
	fuzzyBaseScore       = 10
	fuzzyConsecutive     = 15
	fuzzyPrefixBonus     = 20
	fuzzySeparatorBonus  = 16
	fuzzyCamelCaseBonus  = 14
	fuzzyExactCaseBonus  = 1
	fuzzyGapPenalty      = 1
	fuzzyLeadGapPenalty  = 1
	fuzzyMaxDPCells      = 16384
	fuzzyNegInf          = -1 << 29
)

func isFuzzySep(r rune) bool {
	switch r {
	case '_', '-', '/', '.', ' ', '\\', ':':
		return true
	default:
		return false
	}
}

func fuzzyBoundaryBonus(tgtOrig []rune, j int) int {
	if j == 0 {
		return fuzzyPrefixBonus
	}
	prev := tgtOrig[j-1]
	if isFuzzySep(prev) {
		return fuzzySeparatorBonus
	}
	if unicode.IsLower(prev) && unicode.IsUpper(tgtOrig[j]) {
		return fuzzyCamelCaseBonus
	}
	return 0
}

// FuzzyMatch performs case-insensitive subsequence matching of pattern against
// target, returning a deterministic relevance score, the matched 0-based rune
// positions in target, and whether target matched.
//
// Matching rewards consecutive runs, prefix start, camelCase transitions, and
// word/path separator boundaries ('_', '-', '/', '.', ' ', '\\', ':').
func FuzzyMatch(pattern, target string) (score int, positions []int, ok bool) {
	if pattern == "" {
		return 0, nil, true
	}
	if target == "" {
		return 0, nil, false
	}

	patOrig := []rune(pattern)
	tgtOrig := []rune(target)
	pLen, tLen := len(patOrig), len(tgtOrig)
	if pLen > tLen {
		return 0, nil, false
	}

	patLow := make([]rune, pLen)
	for i, r := range patOrig {
		patLow[i] = unicode.ToLower(r)
	}
	tgtLow := make([]rune, tLen)
	for j, r := range tgtOrig {
		tgtLow[j] = unicode.ToLower(r)
	}

	// Fast O(N) subsequence existence pre-check before allocating DP buffers.
	pi := 0
	for j := 0; j < tLen && pi < pLen; j++ {
		if tgtLow[j] == patLow[pi] {
			pi++
		}
	}
	if pi < pLen {
		return 0, nil, false
	}

	// Precompute per-target boundary bonuses once.
	bonus := make([]int, tLen)
	for j := range tLen {
		bonus[j] = fuzzyBoundaryBonus(tgtOrig, j)
	}

	// Guard against pathological pattern*target DP sizes by falling back to greedy alignment.
	if pLen*tLen > fuzzyMaxDPCells {
		pos := make([]int, 0, pLen)
		total := 0
		prev := -1
		pi = 0
		for j := 0; j < tLen && pi < pLen; j++ {
			if tgtLow[j] != patLow[pi] {
				continue
			}
			s := fuzzyBaseScore + bonus[j]
			if patOrig[pi] == tgtOrig[j] {
				s += fuzzyExactCaseBonus
			}
			if prev == -1 {
				s -= j * fuzzyLeadGapPenalty
			} else if prev == j-1 {
				s += fuzzyConsecutive
			} else {
				s -= (j - prev - 1) * fuzzyGapPenalty
			}
			total += s
			pos = append(pos, j)
			prev = j
			pi++
		}
		return total - (tLen - pLen), pos, true
	}

	// Exact DP over (i, j):
	//   match[i*tLen+j] = best score matching pat[0..i] with pat[i] placed at tgt[j]
	//   best[i*tLen+j]  = best score matching pat[0..i] ending at or before tgt[j]
	//   back[i*tLen+j]  = previous matched index k < j used by match[i, j]
	cells := pLen * tLen
	match := make([]int, cells)
	best := make([]int, cells)
	bestIdx := make([]int, cells)
	back := make([]int, cells)
	for idx := range cells {
		match[idx] = fuzzyNegInf
		best[idx] = fuzzyNegInf
		bestIdx[idx] = -1
		back[idx] = -1
	}

	// Row 0.
	for j := range tLen {
		if tgtLow[j] == patLow[0] {
			s := fuzzyBaseScore + bonus[j] - j*fuzzyLeadGapPenalty
			if patOrig[0] == tgtOrig[j] {
				s += fuzzyExactCaseBonus
			}
			match[j] = s
		}
		if j == 0 {
			best[0] = match[0]
			if match[0] > fuzzyNegInf {
				bestIdx[0] = 0
			}
		} else if match[j] > best[j-1] {
			best[j] = match[j]
			bestIdx[j] = j
		} else {
			best[j] = best[j-1]
			bestIdx[j] = bestIdx[j-1]
		}
	}

	// Rows 1..pLen-1.
	// Note that transitioning from k < j-1 adds gap penalty -(j - k - 1) * fuzzyGapPenalty.
	// Tracking bestGap = max_{k <= j-2} (match[i-1, k] + k*fuzzyGapPenalty) keeps each row O(tLen)!
	for i := 1; i < pLen; i++ {
		prevRow := (i - 1) * tLen
		curRow := i * tLen
		bestGapVal := fuzzyNegInf
		bestGapK := -1
		for j := i; j < tLen; j++ {
			if j >= 2 {
				k := j - 2
				if mv := match[prevRow+k]; mv > fuzzyNegInf {
					cand := mv + k*fuzzyGapPenalty
					if cand > bestGapVal {
						bestGapVal = cand
						bestGapK = k
					}
				}
			}
			if tgtLow[j] == patLow[i] {
				charScore := fuzzyBaseScore + bonus[j]
				if patOrig[i] == tgtOrig[j] {
					charScore += fuzzyExactCaseBonus
				}
				bestPrev := fuzzyNegInf
				prevK := -1
				// Consecutive transition from j-1.
				if mv := match[prevRow+j-1]; mv > fuzzyNegInf {
					bestPrev = mv + fuzzyConsecutive
					prevK = j - 1
				}
				// Non-consecutive transition from best k <= j-2.
				if bestGapK >= 0 {
					cand := bestGapVal - (j-1)*fuzzyGapPenalty
					if cand > bestPrev {
						bestPrev = cand
						prevK = bestGapK
					}
				}
				if prevK >= 0 {
					match[curRow+j] = bestPrev + charScore
					back[curRow+j] = prevK
				}
			}
			if match[curRow+j] > best[curRow+j-1] {
				best[curRow+j] = match[curRow+j]
				bestIdx[curRow+j] = j
			} else {
				best[curRow+j] = best[curRow+j-1]
				bestIdx[curRow+j] = bestIdx[curRow+j-1]
			}
		}
	}

	lastRow := (pLen - 1) * tLen
	endJ := bestIdx[lastRow+tLen-1]
	if endJ < 0 {
		return 0, nil, false
	}
	endScore := best[lastRow+tLen-1]

	positions = make([]int, pLen)
	curJ := endJ
	for i := pLen - 1; i >= 0; i-- {
		positions[i] = curJ
		if i > 0 {
			curJ = back[i*tLen+curJ]
		}
	}

	// Mild length tie-breaker favors tighter / exact targets.
	finalScore := endScore - (tLen - pLen)
	return finalScore, positions, true
}

// drawTextTruncHighlighted paints s truncated to maxW display columns while
// highlighting any grapheme whose rune range intersects sorted positions with (hiFG, hiAttr).
func drawTextTruncHighlighted(
	b *buffer.Buffer,
	x, y, maxW int,
	s string,
	positions []int,
	baseFG color.RGBA,
	baseAttr buffer.Attr,
	hiFG color.RGBA,
	hiAttr buffer.Attr,
) int {
	if maxW <= 0 || s == "" {
		return 0
	}
	if len(positions) == 0 {
		return b.DrawTextTrunc(x, y, maxW, s, baseFG, color.None, baseAttr)
	}
	mode := b.WidthMode()
	fullW := text.StringWidth(s, mode)
	limit := maxW
	needEllipsis := false
	if fullW > maxW {
		if maxW <= 1 {
			return b.DrawText(x, y, maxW, "…", baseFG, color.None, baseAttr)
		}
		limit = maxW - 1
		needEllipsis = true
	}

	gs := text.Graphemes(s)
	used := 0
	runeOff := 0
	pi := 0
	for _, g := range gs {
		gw := text.MeasureGrapheme(g, mode).Width
		if used+gw > limit {
			break
		}
		gRunes := 0
		for range g {
			gRunes++
		}
		matched := false
		for pi < len(positions) && positions[pi] < runeOff {
			pi++
		}
		if pi < len(positions) && positions[pi] < runeOff+gRunes {
			matched = true
		}
		fg, attr := baseFG, baseAttr
		if matched {
			fg, attr = hiFG, hiAttr
		}
		used += b.DrawText(x+used, y, maxW-used, g, fg, color.None, attr)
		runeOff += gRunes
	}
	if needEllipsis && used < maxW {
		used += b.DrawText(x+used, y, maxW-used, "…", baseFG, color.None, baseAttr)
	}
	return used
}
