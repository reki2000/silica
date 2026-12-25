package pat

import (
	"fmt"
	"math/bits"

	"silica/internal/span"
)

// cube represents a ternary hypercube { x : (x & mask) == val }.
// Invariant: (val &^ mask) == 0.
type cube struct {
	mask uint64
	val  uint64
}

func disjoint(a, b cube) bool {
	return ((a.val ^ b.val) & a.mask & b.mask) != 0
}

// covers reports whether cube a completely contains cube b (b ⊆ a).
func covers(a, b cube) bool {
	return (a.mask&^b.mask) == 0 && (b.val&a.mask) == a.val
}

// Analyze validates bit-pattern widths (E0401), unreachability/shadowing (E0409),
// exhaustiveness (E0410), and synthesizes a lowering Plan.
func Analyze(width uint8, patterns []Pattern, hasWildcard bool, matchSpan span.Span) CheckResult {
	if width == 0 || width > 64 {
		return CheckResult{
			OK: false,
			Diagnostics: []Diagnostic{{
				Code:    "E0401",
				ArmIdx:  -1,
				Message: fmt.Sprintf("invalid bit-pattern scrutinee width %d (must be 1..64)", width),
				Span:    matchSpan,
			}},
		}
	}

	fm := FullMask(width)
	var diags []Diagnostic
	hasWidthErr := false

	valid := make([]Pattern, 0, len(patterns))
	for _, p := range patterns {
		np := p
		if len(p.Segments) > 0 {
			w, m, v, errMsg := CompileSegments(p.Segments)
			if errMsg != "" {
				hasWidthErr = true
				diags = append(diags, Diagnostic{
					Code:    "E0401",
					ArmIdx:  p.ArmIndex,
					Message: errMsg,
					Span:    p.Span,
				})
				continue
			}
			if w != width {
				hasWidthErr = true
				diags = append(diags, Diagnostic{
					Code:    "E0401",
					ArmIdx:  p.ArmIndex,
					Message: fmt.Sprintf("bit-pattern width mismatch: pattern has %d bits, scrutinee has %d bits", w, width),
					Span:    p.Span,
				})
				continue
			}
			if p.Width != 0 && p.Width != width {
				hasWidthErr = true
				diags = append(diags, Diagnostic{
					Code:    "E0401",
					ArmIdx:  p.ArmIndex,
					Message: fmt.Sprintf("bit-pattern width mismatch: pattern specifies %d bits, scrutinee has %d bits", p.Width, width),
					Span:    p.Span,
				})
				continue
			}
			np.Width = w
			np.Mask = m
			np.Value = v
		} else {
			if p.Width != 0 && p.Width != width {
				hasWidthErr = true
				diags = append(diags, Diagnostic{
					Code:    "E0401",
					ArmIdx:  p.ArmIndex,
					Message: fmt.Sprintf("bit-pattern width mismatch: pattern has %d bits, scrutinee has %d bits", p.Width, width),
					Span:    p.Span,
				})
				continue
			}
			np.Width = width
		}

		np.Mask &= fm
		np.Value &= np.Mask
		valid = append(valid, np)
	}

	seen := make([]cube, 0, len(valid))
	reachable := make([]Pattern, 0, len(valid))
	for _, p := range valid {
		c := cube{mask: p.Mask, val: p.Value}
		if len(seen) > 0 && !hasUncovered(c, seen) {
			diags = append(diags, Diagnostic{
				Code:    "E0409",
				ArmIdx:  p.ArmIndex,
				Message: "unreachable bit-pattern arm: shadowed by preceding arms",
				Span:    p.Span,
			})
			continue
		}
		seen = append(seen, c)
		reachable = append(reachable, p)
	}

	if !hasWildcard && !hasWidthErr {
		if ex, ok := findMinUncovered(cube{mask: 0, val: 0}, seen, width); ok {
			diags = append(diags, Diagnostic{
				Code:    "E0410",
				ArmIdx:  -1,
				Message: fmt.Sprintf("non-exhaustive match: value %s is not covered", formatExample(ex, width)),
				Example: ex,
				Span:    matchSpan,
			})
		}
	}

	var plan *Plan
	if !hasWidthErr {
		plan = buildPlan(width, reachable)
	}

	return CheckResult{
		OK:          len(diags) == 0,
		Diagnostics: diags,
		Plan:        plan,
	}
}

// restrictAndPrune restricts coverers to target, dropping disjoint cubes and
// returning covered=true immediately if any coverer contains all of target.
// It then applies iterative pure-literal elimination: any bit constrained to
// only one polarity across all remaining cubes cannot participate in covering
// the opposite half of target, so cubes constraining that bit are dropped.
func restrictAndPrune(target cube, coverers []cube) (active []cube, covered bool) {
	if len(coverers) == 0 {
		return nil, false
	}

	active = make([]cube, 0, len(coverers))
	for _, c := range coverers {
		if disjoint(c, target) {
			continue
		}
		nm := c.mask &^ target.mask
		if nm == 0 {
			return nil, true
		}
		active = append(active, cube{mask: nm, val: c.val & nm})
	}
	if len(active) == 0 {
		return nil, false
	}

	for {
		var pos, neg uint64
		for _, c := range active {
			pos |= c.val
			neg |= c.mask &^ c.val
		}
		pure := pos ^ neg
		if pure == 0 {
			return active, false
		}
		w := 0
		for _, c := range active {
			if c.mask&pure == 0 {
				active[w] = c
				w++
			}
		}
		if w == len(active) {
			return active, false
		}
		active = active[:w]
		if len(active) == 0 {
			return nil, false
		}
	}
}

// hasUncovered reports whether target \ union(coverers) is non-empty.
func hasUncovered(target cube, coverers []cube) bool {
	active, covered := restrictAndPrune(target, coverers)
	if covered {
		return false
	}
	if len(active) == 0 {
		return true
	}
	return hasUncoveredRec(active)
}

// hasUncoveredRec assumes every cube in active has mask != 0 and active is non-empty.
// All bits already fixed in the enclosing target have been masked out of active.
func hasUncoveredRec(active []cube) bool {
	// Iterative pure-literal elimination.
	for {
		var pos, neg uint64
		for _, c := range active {
			pos |= c.val
			neg |= c.mask &^ c.val
		}
		pure := pos ^ neg
		if pure == 0 {
			break
		}
		w := 0
		for _, c := range active {
			if c.mask&pure == 0 {
				active[w] = c
				w++
			}
		}
		if w == 0 {
			return true
		}
		if w == len(active) {
			break
		}
		active = active[:w]
	}

	// Select pivot bit: prefer any unit cube (reduces branching factor to 1),
	// otherwise choose the bit occurring in the most cubes (tie-break: balance).
	var total, ones [64]int
	pivot := -1
	for _, c := range active {
		m := c.mask
		if m&(m-1) == 0 {
			pivot = bits.TrailingZeros64(m)
			break
		}
		v := c.val
		for m != 0 {
			b := bits.TrailingZeros64(m)
			total[b]++
			if (v>>uint(b))&1 != 0 {
				ones[b]++
			}
			m &= m - 1
		}
	}

	if pivot < 0 {
		bestTotal := -1
		bestBalance := -1
		for b := 0; b < 64; b++ {
			t := total[b]
			if t == 0 {
				continue
			}
			o := ones[b]
			z := t - o
			bal := o
			if z < bal {
				bal = z
			}
			if t > bestTotal || (t == bestTotal && bal > bestBalance) {
				bestTotal = t
				bestBalance = bal
				pivot = b
			}
		}
	}

	bm := uint64(1) << uint(pivot)
	var b0, b1 []cube
	b0Covered, b1Covered := false, false
	for _, c := range active {
		if c.mask&bm == 0 {
			if !b0Covered {
				b0 = append(b0, c)
			}
			if !b1Covered {
				b1 = append(b1, c)
			}
			continue
		}
		nc := cube{mask: c.mask &^ bm, val: c.val &^ bm}
		if c.val&bm == 0 {
			if !b0Covered {
				if nc.mask == 0 {
					b0Covered = true
					b0 = nil
				} else {
					b0 = append(b0, nc)
				}
			}
		} else {
			if !b1Covered {
				if nc.mask == 0 {
					b1Covered = true
					b1 = nil
				} else {
					b1 = append(b1, nc)
				}
			}
		}
	}

	if b0Covered && b1Covered {
		return false
	}
	if b0Covered {
		return len(b1) == 0 || hasUncoveredRec(b1)
	}
	if b1Covered {
		return len(b0) == 0 || hasUncoveredRec(b0)
	}
	if len(b0) == 0 || len(b1) == 0 {
		return true
	}

	// Probe the smaller subproblem first to find witnesses quickly.
	if len(b0) <= len(b1) {
		return hasUncoveredRec(b0) || hasUncoveredRec(b1)
	}
	return hasUncoveredRec(b1) || hasUncoveredRec(b0)
}

// findMinUncovered returns the numerically smallest value in target \ union(coverers)
// over width bits, or (0, false) if target is completely covered.
func findMinUncovered(target cube, coverers []cube, width uint8) (uint64, bool) {
	if !hasUncovered(target, coverers) {
		return 0, false
	}

	// Filter coverers to those intersecting target (keeping their masks restricted to ^target.mask).
	active := make([]cube, 0, len(coverers))
	for _, c := range coverers {
		if disjoint(c, target) {
			continue
		}
		nm := c.mask &^ target.mask
		active = append(active, cube{mask: nm, val: c.val & nm})
	}

	val := target.val
	for bit := int(width) - 1; bit >= 0 && len(active) > 0; bit-- {
		bm := uint64(1) << uint(bit)
		if target.mask&bm != 0 {
			continue
		}

		// Compute whether any remaining coverer constrains this bit.
		var usedMask uint64
		for _, c := range active {
			usedMask |= c.mask
		}
		if usedMask&bm == 0 {
			// Setting bit to 0 keeps the uncovered witness set strictly minimal and valid.
			continue
		}

		// Try bit = 0 first.
		var b0 []cube
		b0Covered := false
		for _, c := range active {
			if c.mask&bm == 0 {
				b0 = append(b0, c)
			} else if c.val&bm == 0 {
				nm := c.mask &^ bm
				if nm == 0 {
					b0Covered = true
					break
				}
				b0 = append(b0, cube{mask: nm, val: c.val & nm})
			}
		}

		if !b0Covered && (len(b0) == 0 || hasUncoveredRec(copyCubes(b0))) {
			active = b0
			continue
		}

		// All uncovered points in this subspace must have bit = 1.
		val |= bm
		b1 := make([]cube, 0, len(active))
		for _, c := range active {
			if c.mask&bm == 0 {
				b1 = append(b1, c)
			} else if c.val&bm != 0 {
				nm := c.mask &^ bm
				b1 = append(b1, cube{mask: nm, val: c.val & nm})
			}
		}
		active = b1
	}

	return val, true
}

func copyCubes(src []cube) []cube {
	dst := make([]cube, len(src))
	copy(dst, src)
	return dst
}
