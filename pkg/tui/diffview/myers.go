package diffview

import "sort"

const (
	// maxMyersD bounds the half-edit-distance inside a single unanchored Myers gap
	// so pathological completely unrelated huge inputs still finish quickly.
	maxMyersD = 4096

	// patienceMinGap is the minimum gap length on both sides to attempt recursive
	// local Patience anchor extraction.
	patienceMinGap = 64

	// patienceMaxDepth caps recursive Patience passes.
	patienceMaxDepth = 4
)

type anchor struct {
	oldIdx int
	newIdx int
}

type myersScratch struct {
	vf []int
	vb []int
}

func (sc *myersScratch) ensure(limit int) int {
	need := 2*limit + 3
	if cap(sc.vf) < need {
		sc.vf = make([]int, need)
		sc.vb = make([]int, need)
	} else {
		sc.vf = sc.vf[:need]
		sc.vb = sc.vb[:need]
	}
	return limit + 1
}

// diffOps computes a clean line-level edit script using common prefix/suffix
// trimming, Patience unique-line anchor preprocessing, and linear-space
// bidirectional Myers O((N+M)D) divide-and-conquer for gaps.
func diffOps(oldLines, newLines []string) []Line {
	m, n := len(oldLines), len(newLines)
	if m == 0 && n == 0 {
		return nil
	}

	// Trim common prefix.
	prefix := 0
	for prefix < m && prefix < n && oldLines[prefix] == newLines[prefix] {
		prefix++
	}
	// Trim common suffix.
	suffix := 0
	for suffix < m-prefix && suffix < n-prefix && oldLines[m-1-suffix] == newLines[n-1-suffix] {
		suffix++
	}

	ops := make([]Line, 0, max(m, n)+min(m, n)/8)
	for i := range prefix {
		ops = append(ops, Line{Kind: LineContext, Text: oldLines[i], OldLine: i + 1, NewLine: i + 1})
	}

	oldMid := oldLines[prefix : m-suffix]
	newMid := newLines[prefix : n-suffix]
	switch {
	case len(oldMid) == 0:
		for j, s := range newMid {
			ops = append(ops, Line{Kind: LineAdd, Text: s, NewLine: prefix + j + 1})
		}
	case len(newMid) == 0:
		for i, s := range oldMid {
			ops = append(ops, Line{Kind: LineDel, Text: s, OldLine: prefix + i + 1})
		}
	default:
		oldIDs, newIDs, numIDs := internStrings(oldMid, newMid)
		var sc myersScratch
		emit := func(kind LineKind, oi, ni int) {
			switch kind {
			case LineContext:
				ops = append(ops, Line{
					Kind:    LineContext,
					Text:    oldLines[prefix+oi],
					OldLine: prefix + oi + 1,
					NewLine: prefix + ni + 1,
				})
			case LineDel:
				ops = append(ops, Line{
					Kind:    LineDel,
					Text:    oldLines[prefix+oi],
					OldLine: prefix + oi + 1,
				})
			case LineAdd:
				ops = append(ops, Line{
					Kind:    LineAdd,
					Text:    newLines[prefix+ni],
					NewLine: prefix + ni + 1,
				})
			}
		}
		patienceMyers(oldIDs, newIDs, 0, 0, numIDs, 0, &sc, emit)
	}

	oldSufStart := m - suffix
	newSufStart := n - suffix
	for k := range suffix {
		ops = append(ops, Line{
			Kind:    LineContext,
			Text:    oldLines[oldSufStart+k],
			OldLine: oldSufStart + k + 1,
			NewLine: newSufStart + k + 1,
		})
	}
	normalizeChangeRuns(ops)
	return ops
}

// internStrings maps distinct strings across a and b to dense uint32 IDs [0, numIDs).
func internStrings(a, b []string) (aIDs, bIDs []uint32, numIDs int) {
	idMap := make(map[string]uint32, max(len(a), len(b)))
	aIDs = make([]uint32, len(a))
	bIDs = make([]uint32, len(b))
	var next uint32
	for i, s := range a {
		id, ok := idMap[s]
		if !ok {
			id = next
			idMap[s] = id
			next++
		}
		aIDs[i] = id
	}
	for j, s := range b {
		id, ok := idMap[s]
		if !ok {
			id = next
			idMap[s] = id
			next++
		}
		bIDs[j] = id
	}
	return aIDs, bIDs, int(next)
}

// patienceMyers anchors on the LIS of mutually unique IDs inside (a, b),
// then fills each gap with recursive Patience (for large gaps) or Myers.
func patienceMyers(a, b []uint32, oa, ob, numIDs, depth int, sc *myersScratch, emit func(LineKind, int, int)) {
	// Trim local prefix/suffix first to absorb matching lines adjacent to anchors.
	pre := 0
	for pre < len(a) && pre < len(b) && a[pre] == b[pre] {
		emit(LineContext, oa+pre, ob+pre)
		pre++
	}
	a = a[pre:]
	b = b[pre:]
	oa += pre
	ob += pre

	suf := 0
	for suf < len(a) && suf < len(b) && a[len(a)-1-suf] == b[len(b)-1-suf] {
		suf++
	}
	aCore := a[:len(a)-suf]
	bCore := b[:len(b)-suf]

	switch {
	case len(aCore) == 0:
		for j := range bCore {
			emit(LineAdd, 0, ob+j)
		}
	case len(bCore) == 0:
		for i := range aCore {
			emit(LineDel, oa+i, 0)
		}
	case depth < patienceMaxDepth && (depth == 0 || (len(aCore) >= patienceMinGap && len(bCore) >= patienceMinGap)):
		anchors := findUniqueAnchors(aCore, bCore, numIDs, depth == 0)
		if len(anchors) == 0 {
			myersCompare(aCore, bCore, oa, ob, sc, emit)
		} else {
			prevA, prevB := 0, 0
			for _, anc := range anchors {
				if anc.oldIdx > prevA || anc.newIdx > prevB {
					gapA := aCore[prevA:anc.oldIdx]
					gapB := bCore[prevB:anc.newIdx]
					if len(gapA) >= patienceMinGap && len(gapB) >= patienceMinGap && depth+1 < patienceMaxDepth {
						patienceMyers(gapA, gapB, oa+prevA, ob+prevB, numIDs, depth+1, sc, emit)
					} else {
						myersCompare(gapA, gapB, oa+prevA, ob+prevB, sc, emit)
					}
				}
				emit(LineContext, oa+anc.oldIdx, ob+anc.newIdx)
				prevA = anc.oldIdx + 1
				prevB = anc.newIdx + 1
			}
			if prevA < len(aCore) || prevB < len(bCore) {
				gapA := aCore[prevA:]
				gapB := bCore[prevB:]
				if len(gapA) >= patienceMinGap && len(gapB) >= patienceMinGap && depth+1 < patienceMaxDepth {
					patienceMyers(gapA, gapB, oa+prevA, ob+prevB, numIDs, depth+1, sc, emit)
				} else {
					myersCompare(gapA, gapB, oa+prevA, ob+prevB, sc, emit)
				}
			}
		}
	default:
		myersCompare(aCore, bCore, oa, ob, sc, emit)
	}

	aSuf := len(a) - suf
	bSuf := len(b) - suf
	for k := range suf {
		emit(LineContext, oa+aSuf+k, ob+bSuf+k)
	}
}

// findUniqueAnchors computes the Longest Increasing Subsequence (by old index)
// over elements that occur exactly once in a and exactly once in b.
func findUniqueAnchors(a, b []uint32, numIDs int, dense bool) []anchor {
	var pairs []anchor
	if dense && numIDs <= (len(a)+len(b))*2 {
		// Flat slice counting avoids map overhead on the top-level pass.
		// Encoding: 0 = unseen, pos+1 = seen once at pos, -1 = seen multiple times.
		oldState := make([]int32, numIDs)
		for i, id := range a {
			if oldState[id] == 0 {
				oldState[id] = int32(i + 1)
			} else {
				oldState[id] = -1
			}
		}
		newCount := make([]uint8, numIDs)
		for _, id := range b {
			if oldState[id] > 0 && newCount[id] < 2 {
				newCount[id]++
			}
		}
		pairs = make([]anchor, 0, min(len(a), len(b))/2)
		for j, id := range b {
			if oldState[id] > 0 && newCount[id] == 1 {
				pairs = append(pairs, anchor{oldIdx: int(oldState[id] - 1), newIdx: j})
			}
		}
	} else {
		oldState := make(map[uint32]int32, len(a))
		for i, id := range a {
			if _, exists := oldState[id]; !exists {
				oldState[id] = int32(i + 1)
			} else {
				oldState[id] = -1
			}
		}
		newCount := make(map[uint32]uint8, len(b))
		for _, id := range b {
			if oldState[id] > 0 && newCount[id] < 2 {
				newCount[id]++
			}
		}
		for j, id := range b {
			if oldState[id] > 0 && newCount[id] == 1 {
				pairs = append(pairs, anchor{oldIdx: int(oldState[id] - 1), newIdx: j})
			}
		}
	}
	if len(pairs) <= 1 {
		return pairs
	}
	return anchorLIS(pairs)
}

// anchorLIS returns the longest strictly increasing subsequence of pairs ordered by oldIdx.
// Fast path checks already-sorted order in O(N) before falling back to O(N log N) patience sorting.
func anchorLIS(pairs []anchor) []anchor {
	sorted := true
	for i := 1; i < len(pairs); i++ {
		if pairs[i].oldIdx <= pairs[i-1].oldIdx {
			sorted = false
			break
		}
	}
	if sorted {
		return pairs
	}

	n := len(pairs)
	tailIdx := make([]int, 0, n)
	prev := make([]int, n)
	for i, p := range pairs {
		pos := sort.Search(len(tailIdx), func(k int) bool {
			return pairs[tailIdx[k]].oldIdx >= p.oldIdx
		})
		if pos > 0 {
			prev[i] = tailIdx[pos-1]
		} else {
			prev[i] = -1
		}
		if pos == len(tailIdx) {
			tailIdx = append(tailIdx, i)
		} else {
			tailIdx[pos] = i
		}
	}

	out := make([]anchor, len(tailIdx))
	cur := tailIdx[len(tailIdx)-1]
	for k := len(out) - 1; k >= 0; k-- {
		out[k] = pairs[cur]
		cur = prev[cur]
	}
	return out
}

type midSplit struct {
	px, py int  // end of left subproblem
	sx, sy int  // start of middle snake
	ex, ey int  // end of middle snake
	tx, ty int  // start of right subproblem
	found  bool // false only when maxMyersD exceeded
}

// myersCompare computes a shortest edit script between a and b in O(N+M) space
// using Myers' bidirectional divide-and-conquer algorithm.
func myersCompare(a, b []uint32, oa, ob int, sc *myersScratch, emit func(LineKind, int, int)) {
	pre := 0
	for pre < len(a) && pre < len(b) && a[pre] == b[pre] {
		emit(LineContext, oa+pre, ob+pre)
		pre++
	}
	a = a[pre:]
	b = b[pre:]
	oa += pre
	ob += pre

	suf := 0
	for suf < len(a) && suf < len(b) && a[len(a)-1-suf] == b[len(b)-1-suf] {
		suf++
	}
	n := len(a) - suf
	m := len(b) - suf
	aCore := a[:n]
	bCore := b[:m]

	switch {
	case n == 0:
		for j := range m {
			emit(LineAdd, 0, ob+j)
		}
	case m == 0:
		for i := range n {
			emit(LineDel, oa+i, 0)
		}
	case n == 1 && m == 1:
		emit(LineDel, oa, 0)
		emit(LineAdd, 0, ob)
	default:
		ms := findMiddleSnake(aCore, bCore, sc)
		if !ms.found {
			// Graceful bounded-time fallback for extreme unanchored pathological gaps.
			for i := range n {
				emit(LineDel, oa+i, 0)
			}
			for j := range m {
				emit(LineAdd, 0, ob+j)
			}
		} else {
			if ms.px > 0 || ms.py > 0 {
				myersCompare(aCore[:ms.px], bCore[:ms.py], oa, ob, sc, emit)
			}
			for i := ms.px; i < ms.sx; i++ {
				emit(LineDel, oa+i, 0)
			}
			for j := ms.py; j < ms.sy; j++ {
				emit(LineAdd, 0, ob+j)
			}
			snakeLen := ms.ex - ms.sx
			for k := range snakeLen {
				emit(LineContext, oa+ms.sx+k, ob+ms.sy+k)
			}
			for i := ms.ex; i < ms.tx; i++ {
				emit(LineDel, oa+i, 0)
			}
			for j := ms.ey; j < ms.ty; j++ {
				emit(LineAdd, 0, ob+j)
			}
			if ms.tx < n || ms.ty < m {
				myersCompare(aCore[ms.tx:], bCore[ms.ty:], oa+ms.tx, ob+ms.ty, sc, emit)
			}
		}
	}

	for k := range suf {
		emit(LineContext, oa+n+k, ob+m+k)
	}
}

// findMiddleSnake locates a middle snake of a shortest edit path between a and b.
// Precondition: len(a) >= 1, len(b) >= 1, a[0] != b[0], a[len(a)-1] != b[len(b)-1].
func findMiddleSnake(a, b []uint32, sc *myersScratch) midSplit {
	n, m := len(a), len(b)
	delta := n - m
	odd := (delta & 1) != 0
	maxD := (n + m + 1) / 2
	limit := min(maxD, maxMyersD)
	off := sc.ensure(limit)
	vf := sc.vf
	vb := sc.vb
	vf[off] = 0
	vb[off] = 0

	for d := 1; d <= limit; d++ {
		// Forward search along diagonals k = x - y within grid [0..n] x [0..m].
		for k := -d; k <= d; k += 2 {
			canDown := k != d && vf[off+k+1] >= 0 && vf[off+k+1]-k <= m
			canRight := k != -d && vf[off+k-1] >= 0 && vf[off+k-1]+1 <= n
			if !canDown && !canRight {
				vf[off+k] = -1
				continue
			}
			var px, x int
			if canDown && (!canRight || vf[off+k-1] < vf[off+k+1]) {
				px = vf[off+k+1]
				x = px
			} else {
				px = vf[off+k-1]
				x = px + 1
			}
			y := x - k
			py := y
			if x == px {
				py = y - 1
			}
			sx, sy := x, y
			for x < n && y < m && a[x] == b[y] {
				x++
				y++
			}
			vf[off+k] = x
			if odd {
				rk := delta - k
				if rk >= -(d-1) && rk <= d-1 && vb[off+rk] >= 0 && x+vb[off+rk] >= n {
					return midSplit{
						px: px, py: py,
						sx: sx, sy: sy,
						ex: x, ey: y,
						tx: x, ty: y,
						found: true,
					}
				}
			}
		}

		// Backward search in symmetric reversed coordinates (rx = n-x, ry = m-y, rk = delta-k).
		for rk := -d; rk <= d; rk += 2 {
			canDown := rk != d && vb[off+rk+1] >= 0 && vb[off+rk+1]-rk <= m
			canRight := rk != -d && vb[off+rk-1] >= 0 && vb[off+rk-1]+1 <= n
			if !canDown && !canRight {
				vb[off+rk] = -1
				continue
			}
			var prx, rx int
			if canDown && (!canRight || vb[off+rk-1] < vb[off+rk+1]) {
				prx = vb[off+rk+1]
				rx = prx
			} else {
				prx = vb[off+rk-1]
				rx = prx + 1
			}
			ry := rx - rk
			pry := ry
			if rx == prx {
				pry = ry - 1
			}
			srx, sry := rx, ry
			for rx < n && ry < m && a[n-1-rx] == b[m-1-ry] {
				rx++
				ry++
			}
			vb[off+rk] = rx
			if !odd {
				k := delta - rk
				if k >= -d && k <= d && vf[off+k] >= 0 && vf[off+k]+rx >= n {
					x1, y1 := n-rx, m-ry
					x2, y2 := n-srx, m-sry
					x3, y3 := n-prx, m-pry
					return midSplit{
						px: x1, py: y1,
						sx: x1, sy: y1,
						ex: x2, ey: y2,
						tx: x3, ty: y3,
						found: true,
					}
				}
			}
		}
	}
	return midSplit{}
}

// normalizeChangeRuns orders contiguous LineDel/LineAdd edits (between LineContext rows)
// so all deletions precede all additions while preserving relative line order.
func normalizeChangeRuns(ops []Line) {
	for i := 0; i < len(ops); {
		if ops[i].Kind == LineContext {
			i++
			continue
		}
		start := i
		seenAdd := false
		needsSort := false
		for i < len(ops) && ops[i].Kind != LineContext {
			if ops[i].Kind == LineAdd {
				seenAdd = true
			} else if seenAdd {
				needsSort = true
			}
			i++
		}
		if !needsSort {
			continue
		}
		seg := ops[start:i]
		adds := make([]Line, 0, len(seg))
		w := 0
		for _, ln := range seg {
			if ln.Kind == LineDel {
				seg[w] = ln
				w++
			} else {
				adds = append(adds, ln)
			}
		}
		copy(seg[w:], adds)
	}
}
