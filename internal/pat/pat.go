package pat

import (
	"fmt"
	"strings"

	"silica/internal/span"
)

// Segment represents a single contiguous piece of a bit pattern (MSB-first in Pattern.Segments).
type Segment struct {
	Width   uint8
	Mask    uint64 // 1 where bit is fixed (0 or 1), 0 where wildcard or binding
	Value   uint64 // value at fixed bits (masked by Mask)
	Binding string // empty for literal or `_`
	Signed  bool   // true for iN binding
	IsWild  bool   // true for `_` or `?` segments
	Span    span.Span
}

// Pattern represents a compiled or segment-based bit-pattern match arm.
type Pattern struct {
	ArmIndex int
	Width    uint8  // computed total width (0 to let Analyze compute)
	Mask     uint64 // computed full-width mask (MSB-first concatenation of segments)
	Value    uint64 // computed full-width value
	Segments []Segment
	Span     span.Span
}

// Diagnostic reports a bit-pattern analysis error (E0401, E0409, or E0410).
type Diagnostic struct {
	Code    string // E0401, E0409, E0410
	ArmIdx  int    // -1 for E0410
	Message string
	Example uint64 // concrete uncovered value for E0410
	Span    span.Span
}

// PlanKind identifies the lowering strategy chosen for a match expression.
type PlanKind uint8

const (
	PlanDenseTable PlanKind = iota
	PlanDecisionTree
)

// TreeNode is a node in a synthesized Maranget-style bitmask decision tree.
type TreeNode struct {
	IsLeaf   bool
	ArmIndex int    // -1 if default/wildcard (when IsLeaf)
	Shift    uint8  // bit shift right before masking
	Mask     uint64 // bit mask after shift
	Cases    []TreeCase
	Default  *TreeNode
}

// TreeCase associates an extracted column value with a child subtree.
type TreeCase struct {
	Key  uint64
	Node *TreeNode
}

// Plan is the executable lowering plan produced by Analyze.
type Plan struct {
	Kind  PlanKind
	Width uint8
	Table []int     // populated for PlanDenseTable: len == 1<<Width, entry is arm index or -1
	Root  *TreeNode // populated for PlanDecisionTree
}

// CheckResult holds the diagnostics and synthesized plan returned by Analyze.
type CheckResult struct {
	OK          bool
	Diagnostics []Diagnostic
	Plan        *Plan
}

// FullMask returns a bitmask with the lowest width bits set to 1.
// It safely handles width == 0 (returns 0) and width >= 64 (returns ^uint64(0)).
func FullMask(width uint8) uint64 {
	if width == 0 {
		return 0
	}
	if width >= 64 {
		return ^uint64(0)
	}
	return (uint64(1) << width) - 1
}

// CompileSegments concatenates segments MSB-first into a total bit width, mask, and value.
// Segments with a non-empty Binding always contribute wildcard (0) mask bits.
// For other segments, Mask is clipped to FullMask(seg.Width) and Value is masked by Mask,
// allowing literal segments with partial '?' wildcards regardless of IsWild.
func CompileSegments(segs []Segment) (width uint8, mask uint64, val uint64, errMsg string) {
	for _, seg := range segs {
		if seg.Width == 0 {
			return 0, 0, 0, "bit-pattern segment width must be at least 1"
		}
		if uint16(width)+uint16(seg.Width) > 64 {
			return 0, 0, 0, fmt.Sprintf("bit-pattern width exceeds 64 bits (%d + %d)", width, seg.Width)
		}

		sm := FullMask(seg.Width)
		var segMask, segVal uint64
		if seg.Binding == "" {
			segMask = seg.Mask & sm
			segVal = seg.Value & segMask
		}

		if seg.Width == 64 {
			mask = segMask
			val = segVal
			width = 64
		} else {
			mask = (mask << seg.Width) | segMask
			val = (val << seg.Width) | segVal
			width += seg.Width
		}
	}
	return width, mask, val, ""
}

// formatExample formats val for a width-bit scrutinee as "0bXXXX_XXXX (0xXX)".
func formatExample(val uint64, width uint8) string {
	val &= FullMask(width)
	var b strings.Builder
	b.Grow(int(width) + int(width)/4 + 2)
	b.WriteString("0b")
	for i := int(width) - 1; i >= 0; i-- {
		if i != int(width)-1 && (i+1)%4 == 0 {
			b.WriteByte('_')
		}
		if (val>>uint(i))&1 != 0 {
			b.WriteByte('1')
		} else {
			b.WriteByte('0')
		}
	}
	hexDigits := (int(width) + 3) / 4
	return fmt.Sprintf("%s (0x%0*X)", b.String(), hexDigits, val)
}
