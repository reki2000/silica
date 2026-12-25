package pat

import (
	"math/bits"
	"sort"
)

const (
	maxColumnWidth  = 8
	maxWideDistinct = 8
)

// Eval evaluates the compiled Plan against val, returning the matched arm index
// or -1 if no pattern matched.
func (p *Plan) Eval(val uint64) int {
	if p == nil {
		return -1
	}
	val &= FullMask(p.Width)
	switch p.Kind {
	case PlanDenseTable:
		if int(val) < 0 || int(val) >= len(p.Table) {
			return -1
		}
		return p.Table[val]
	case PlanDecisionTree:
		return evalNode(p.Root, val)
	default:
		return -1
	}
}

func evalNode(n *TreeNode, val uint64) int {
	for n != nil {
		if n.IsLeaf {
			return n.ArmIndex
		}
		key := (val >> n.Shift) & n.Mask
		idx := sort.Search(len(n.Cases), func(i int) bool {
			return n.Cases[i].Key >= key
		})
		if idx < len(n.Cases) && n.Cases[idx].Key == key {
			n = n.Cases[idx].Node
		} else {
			n = n.Default
		}
	}
	return -1
}

// buildPlan synthesizes a PlanDenseTable for small/dense widths or a
// PlanDecisionTree for wider/sparse widths.
func buildPlan(width uint8, reachable []Pattern) *Plan {
	if width <= 8 {
		table := fillDenseTable(width, reachable)
		return &Plan{
			Kind:  PlanDenseTable,
			Width: width,
			Table: table,
		}
	}

	if width <= 10 {
		table, covered := fillDenseTableWithCount(width, reachable)
		total := 1 << width
		if covered*5 >= total*2 || len(reachable) >= 16 {
			return &Plan{
				Kind:  PlanDenseTable,
				Width: width,
				Table: table,
			}
		}
	}

	root := buildTree(width, reachable, cube{mask: 0, val: 0})
	return &Plan{
		Kind:  PlanDecisionTree,
		Width: width,
		Root:  root,
	}
}

func fillDenseTable(width uint8, patterns []Pattern) []int {
	table, _ := fillDenseTableWithCount(width, patterns)
	return table
}

func fillDenseTableWithCount(width uint8, patterns []Pattern) ([]int, int) {
	size := 1 << width
	table := make([]int, size)
	for i := range table {
		table[i] = -1
	}
	covered := 0
	for i := 0; i < size; i++ {
		v := uint64(i)
		for _, p := range patterns {
			if (v & p.Mask) == p.Value {
				table[i] = p.ArmIndex
				covered++
				break
			}
		}
	}
	return table, covered
}

type columnChoice struct {
	shift uint8
	width uint8
	mask  uint64
}

func buildTree(width uint8, active []Pattern, fixed cube) *TreeNode {
	// Filter active patterns to those intersecting fixed, stopping at the first
	// pattern that covers the entire remaining cube (shadowing later arms here).
	rem := make([]Pattern, 0, len(active))
	for _, p := range active {
		pc := cube{mask: p.Mask, val: p.Value}
		if disjoint(pc, fixed) {
			continue
		}
		rem = append(rem, p)
		if covers(pc, fixed) {
			break
		}
	}

	if len(rem) == 0 {
		return &TreeNode{IsLeaf: true, ArmIndex: -1}
	}
	if covers(cube{mask: rem[0].Mask, val: rem[0].Value}, fixed) {
		return &TreeNode{IsLeaf: true, ArmIndex: rem[0].ArmIndex}
	}

	freeMask := FullMask(width) &^ fixed.mask
	col := selectColumn(width, rem, freeMask)
	shiftedMask := col.mask << col.shift

	// Partition patterns by exact key value on the chosen column.
	keySet := make(map[uint64]struct{})
	hasWild := false
	for _, p := range rem {
		if (p.Mask & shiftedMask) == shiftedMask {
			key := (p.Value >> col.shift) & col.mask
			keySet[key] = struct{}{}
		} else {
			hasWild = true
		}
	}

	keys := make([]uint64, 0, len(keySet))
	for k := range keySet {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool { return keys[i] < keys[j] })

	cases := make([]TreeCase, 0, len(keys))
	for _, k := range keys {
		subFixed := cube{
			mask: fixed.mask | shiftedMask,
			val:  fixed.val | (k << col.shift),
		}
		child := buildTree(width, rem, subFixed)
		cases = append(cases, TreeCase{Key: k, Node: child})
	}

	var def *TreeNode
	allKeysPresent := col.width <= maxColumnWidth && len(keys) == (1<<col.width)
	if !allKeysPresent {
		if !hasWild {
			def = &TreeNode{IsLeaf: true, ArmIndex: -1}
		} else {
			defActive := make([]Pattern, 0, len(rem))
			for _, p := range rem {
				if (p.Mask & shiftedMask) != shiftedMask {
					defActive = append(defActive, p)
				}
			}
			def = buildTree(width, defActive, fixed)
		}
	}

	return simplifyNode(&TreeNode{
		IsLeaf:   false,
		ArmIndex: -1,
		Shift:    col.shift,
		Mask:     col.mask,
		Cases:    cases,
		Default:  def,
	})
}

func simplifyNode(n *TreeNode) *TreeNode {
	if n.IsLeaf {
		return n
	}
	// If Default is a leaf, omit cases that immediately return the same leaf.
	if n.Default != nil && n.Default.IsLeaf {
		target := n.Default.ArmIndex
		pruned := n.Cases[:0]
		for _, c := range n.Cases {
			if c.Node.IsLeaf && c.Node.ArmIndex == target {
				continue
			}
			pruned = append(pruned, c)
		}
		n.Cases = pruned
		if len(n.Cases) == 0 {
			return n.Default
		}
		return n
	}
	// If Default is nil (all column keys enumerated) and every case is the same leaf, collapse.
	if n.Default == nil && len(n.Cases) > 0 && n.Cases[0].Node.IsLeaf {
		target := n.Cases[0].Node.ArmIndex
		allSame := true
		for _, c := range n.Cases[1:] {
			if !c.Node.IsLeaf || c.Node.ArmIndex != target {
				allSame = false
				break
			}
		}
		if allSame {
			return &TreeNode{IsLeaf: true, ArmIndex: target}
		}
	}
	return n
}

// selectColumn chooses the best contiguous bit column (shift, width<=8) to dispatch on.
// Priority:
//  1. Bits fixed across all non-catchall patterns (keeps RISC-V-style opcode/funct trees depth 2-3).
//  2. A multi-bit column fixed in rem[0] with zero partial wildcards across rem
//     (and at least half of rem fully fixed on it).
//  3. Single-bit fallback maximizing coverage across rem (preferring bits fixed in rem[0]).
func selectColumn(width uint8, rem []Pattern, freeMask uint64) columnChoice {
	// Exclude a trailing catch-all pattern (mask & freeMask == 0) when finding allFixed.
	nonCatch := rem
	if len(rem) > 1 && (rem[len(rem)-1].Mask&freeMask) == 0 {
		nonCatch = rem[:len(rem)-1]
	}

	allFixed := freeMask
	for _, p := range nonCatch {
		allFixed &= p.Mask
	}

	if allFixed != 0 {
		return bestRunColumn(width, nonCatch, allFixed, true)
	}

	// Try a clean multi-bit run from rem[0]'s fixed mask with no partial wildcards.
	firstFixed := rem[0].Mask & freeMask
	if best, ok := bestCleanFirstColumn(width, rem, firstFixed); ok {
		return best
	}

	// Single-bit fallback: prefer bits fixed in rem[0] that split the most patterns evenly.
	return bestSingleBit(rem, freeMask, firstFixed)
}

func bestRunColumn(width uint8, patterns []Pattern, maskBits uint64, allowConst bool) columnChoice {
	type score struct {
		multiKey  int // 1 if distinctKeys > 1
		maxBucket int // smaller is better
		distinct  int // larger is better
		colWidth  int // smaller is better (tighter dispatch)
		shift     int // smaller is better (tie-break toward LSB opcode bits)
	}

	better := func(a, b score) bool {
		if a.multiKey != b.multiKey {
			return a.multiKey > b.multiKey
		}
		if a.maxBucket != b.maxBucket {
			return a.maxBucket < b.maxBucket
		}
		if a.distinct != b.distinct {
			return a.distinct > b.distinct
		}
		if a.colWidth != b.colWidth {
			return a.colWidth < b.colWidth
		}
		return a.shift < b.shift
	}

	var best columnChoice
	var bestScore score
	hasBest := false

	// Walk contiguous runs of 1-bits in maskBits.
	for lo := uint8(0); lo < width; {
		if (maskBits>>lo)&1 == 0 {
			lo++
			continue
		}
		hi := lo
		for hi+1 < width && (maskBits>>(hi+1))&1 != 0 {
			hi++
		}
		runLen := hi - lo + 1

		if runLen <= maxColumnWidth {
			colMask := FullMask(runLen)
			distinct, maxB := columnStats(patterns, lo, colMask)
			if allowConst || distinct > 1 {
				sc := score{
					multiKey:  boolToInt(distinct > 1),
					maxBucket: maxB,
					distinct:  distinct,
					colWidth:  int(runLen),
					shift:     int(lo),
				}
				if !hasBest || better(sc, bestScore) {
					hasBest = true
					bestScore = sc
					best = columnChoice{shift: lo, width: runLen, mask: colMask}
				}
			}
		} else {
			colMask := FullMask(runLen)
			distinct, maxB := columnStats(patterns, lo, colMask)
			if distinct <= maxWideDistinct && (allowConst || distinct > 1) {
				sc := score{
					multiKey:  boolToInt(distinct > 1),
					maxBucket: maxB,
					distinct:  distinct,
					colWidth:  int(runLen),
					shift:     int(lo),
				}
				if !hasBest || better(sc, bestScore) {
					hasBest = true
					bestScore = sc
					best = columnChoice{shift: lo, width: runLen, mask: colMask}
				}
			} else {
				winMask := FullMask(maxColumnWidth)
				for s := lo; s+maxColumnWidth-1 <= hi; s++ {
					distinct, maxB := columnStats(patterns, s, winMask)
					if allowConst || distinct > 1 {
						sc := score{
							multiKey:  boolToInt(distinct > 1),
							maxBucket: maxB,
							distinct:  distinct,
							colWidth:  maxColumnWidth,
							shift:     int(s),
						}
						if !hasBest || better(sc, bestScore) {
							hasBest = true
							bestScore = sc
							best = columnChoice{shift: s, width: maxColumnWidth, mask: winMask}
						}
					}
				}
			}
		}
		lo = hi + 1
	}

	return best
}

func columnStats(patterns []Pattern, shift uint8, colMask uint64) (distinct int, maxBucket int) {
	counts := make(map[uint64]int, len(patterns))
	for _, p := range patterns {
		key := (p.Value >> shift) & colMask
		counts[key]++
		if counts[key] > maxBucket {
			maxBucket = counts[key]
		}
	}
	return len(counts), maxBucket
}

// bestCleanFirstColumn looks for a contiguous run of width 2..8 in firstFixed
// where every pattern in rem is either fully fixed or completely wildcard on that run
// (no partial wildcards) and at least half of rem is fully fixed on it.
func bestCleanFirstColumn(width uint8, rem []Pattern, firstFixed uint64) (columnChoice, bool) {
	var best columnChoice
	bestFixed := 0
	bestDistinct := 0
	bestMaxBucket := len(rem) + 1
	found := false

	for lo := uint8(0); lo < width; {
		if (firstFixed>>lo)&1 == 0 {
			lo++
			continue
		}
		hi := lo
		for hi+1 < width && (firstFixed>>(hi+1))&1 != 0 {
			hi++
		}
		runLen := hi - lo + 1
		if runLen < 2 {
			lo = hi + 1
			continue
		}

		// Try candidate sub-windows up to maxColumnWidth (prefer full run when <= 8).
		candWidth := runLen
		if candWidth > maxColumnWidth {
			candWidth = maxColumnWidth
		}
		for s := lo; s+candWidth-1 <= hi; s++ {
			colMask := FullMask(candWidth)
			shiftedMask := colMask << s
			clean := true
			fixedCount := 0
			wildCount := 0
			counts := make(map[uint64]int)
			for _, p := range rem {
				pm := p.Mask & shiftedMask
				if pm == shiftedMask {
					fixedCount++
					k := (p.Value >> s) & colMask
					counts[k]++
				} else if pm == 0 {
					wildCount++
				} else {
					clean = false
					break
				}
			}
			if !clean || fixedCount*2 < len(rem) || len(counts) < 2 {
				continue
			}
			maxB := wildCount
			for _, c := range counts {
				if c+wildCount > maxB {
					maxB = c + wildCount
				}
			}
			if !found ||
				fixedCount > bestFixed ||
				(fixedCount == bestFixed && maxB < bestMaxBucket) ||
				(fixedCount == bestFixed && maxB == bestMaxBucket && len(counts) > bestDistinct) {
				found = true
				bestFixed = fixedCount
				bestMaxBucket = maxB
				bestDistinct = len(counts)
				best = columnChoice{shift: s, width: candWidth, mask: colMask}
			}
		}
		lo = hi + 1
	}

	return best, found
}

func bestSingleBit(rem []Pattern, freeMask uint64, firstFixed uint64) columnChoice {
	var total, ones [64]int
	for _, p := range rem {
		m := p.Mask & freeMask
		v := p.Value
		for m != 0 {
			b := bits.TrailingZeros64(m)
			total[b]++
			if (v>>uint(b))&1 != 0 {
				ones[b]++
			}
			m &= m - 1
		}
	}

	pickFrom := func(mask uint64) int {
		bestBit := -1
		bestTotal := -1
		bestBal := -1
		for mask != 0 {
			b := bits.TrailingZeros64(mask)
			mask &= mask - 1
			t := total[b]
			o := ones[b]
			z := t - o
			bal := o
			if z < bal {
				bal = z
			}
			if t > bestTotal || (t == bestTotal && bal > bestBal) {
				bestTotal = t
				bestBal = bal
				bestBit = b
			}
		}
		return bestBit
	}

	bit := -1
	if firstFixed != 0 {
		bit = pickFrom(firstFixed)
	}
	if bit < 0 {
		bit = pickFrom(freeMask)
	}
	return columnChoice{shift: uint8(bit), width: 1, mask: 1}
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}
