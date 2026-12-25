package pat

import (
	"math/rand"
	"strings"
	"testing"

	"silica/internal/span"
)

func litSeg(s string) Segment {
	var width uint8
	var mask, val uint64
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if ch == '_' {
			continue
		}
		width++
		mask <<= 1
		val <<= 1
		switch ch {
		case '0':
			mask |= 1
		case '1':
			mask |= 1
			val |= 1
		case '?':
			// wildcard bit
		default:
			panic("invalid char in litSeg: " + string(ch))
		}
	}
	return Segment{Width: width, Mask: mask, Value: val}
}

func wildSeg(w uint8) Segment {
	return Segment{Width: w, IsWild: true}
}

func bindSeg(name string, w uint8) Segment {
	return Segment{Width: w, Binding: name}
}

func segPat(arm int, segs ...Segment) Pattern {
	return Pattern{
		ArmIndex: arm,
		Segments: segs,
		Span:     span.Span{File: 1, Start: uint32(arm * 10), End: uint32(arm*10 + 5)},
	}
}

func linearEval(width uint8, patterns []Pattern, val uint64) int {
	fm := FullMask(width)
	val &= fm
	for _, p := range patterns {
		m, v := p.Mask, p.Value
		if len(p.Segments) > 0 {
			var errMsg string
			_, m, v, errMsg = CompileSegments(p.Segments)
			if errMsg != "" {
				continue
			}
		}
		m &= fm
		v &= m
		if (val & m) == v {
			return p.ArmIndex
		}
	}
	return -1
}

func treeDepth(n *TreeNode) int {
	if n == nil || n.IsLeaf {
		return 0
	}
	maxD := 0
	for _, c := range n.Cases {
		if d := treeDepth(c.Node); d > maxD {
			maxD = d
		}
	}
	if d := treeDepth(n.Default); d > maxD {
		maxD = d
	}
	return 1 + maxD
}

func TestFullMask(t *testing.T) {
	cases := []struct {
		width uint8
		want  uint64
	}{
		{0, 0},
		{1, 1},
		{7, 0x7F},
		{8, 0xFF},
		{16, 0xFFFF},
		{31, 0x7FFFFFFF},
		{32, 0xFFFFFFFF},
		{63, 0x7FFFFFFFFFFFFFFF},
		{64, ^uint64(0)},
		{100, ^uint64(0)},
	}
	for _, tc := range cases {
		if got := FullMask(tc.width); got != tc.want {
			t.Errorf("FullMask(%d) = %#x, want %#x", tc.width, got, tc.want)
		}
	}
}

func TestCompileSegments(t *testing.T) {
	// MSB-first: 01 | dst:u3 | 1?0
	w, m, v, errMsg := CompileSegments([]Segment{
		litSeg("01"),
		bindSeg("dst", 3),
		litSeg("1?0"),
	})
	if errMsg != "" {
		t.Fatalf("unexpected error: %s", errMsg)
	}
	if w != 8 || m != 0b11_000_101 || v != 0b01_000_100 {
		t.Fatalf("got (w=%d, m=%08b, v=%08b), want (8, 11000101, 01000100)", w, m, v)
	}

	// Partial '?' segment with IsWild=true should still preserve its fixed bits.
	w, m, v, errMsg = CompileSegments([]Segment{
		{Width: 4, Mask: 0b1100, Value: 0b0111, IsWild: true},
		wildSeg(4),
	})
	if errMsg != "" {
		t.Fatalf("unexpected error: %s", errMsg)
	}
	if w != 8 || m != 0b1100_0000 || v != 0b0100_0000 {
		t.Fatalf("got (w=%d, m=%08b, v=%08b), want (8, 11000000, 01000000)", w, m, v)
	}

	// Binding ignores any stale Mask/Value bits.
	w, m, v, errMsg = CompileSegments([]Segment{
		{Width: 4, Mask: 0b1111, Value: 0b1010, Binding: "x"},
	})
	if errMsg != "" || w != 4 || m != 0 || v != 0 {
		t.Fatalf("binding segment: got (%d, %b, %b, %q)", w, m, v, errMsg)
	}

	// Single 64-bit segment.
	w, m, v, errMsg = CompileSegments([]Segment{
		{Width: 64, Mask: ^uint64(0), Value: 0xDEADBEEFCAFEBABE},
	})
	if errMsg != "" || w != 64 || m != ^uint64(0) || v != 0xDEADBEEFCAFEBABE {
		t.Fatalf("64-bit segment failed: (%d, %#x, %#x, %q)", w, m, v, errMsg)
	}

	// Errors: zero width and >64 width.
	if _, _, _, errMsg = CompileSegments([]Segment{{Width: 0}}); errMsg == "" {
		t.Error("expected error for zero-width segment")
	}
	if _, _, _, errMsg = CompileSegments([]Segment{wildSeg(40), wildSeg(25)}); errMsg == "" {
		t.Error("expected error for >64-bit total width")
	}
}

func TestFormatExample(t *testing.T) {
	cases := []struct {
		val   uint64
		width uint8
		want  string
	}{
		{0, 1, "0b0 (0x0)"},
		{1, 1, "0b1 (0x1)"},
		{0xD, 4, "0b1101 (0xD)"},
		{0b101010, 6, "0b10_1010 (0x2A)"},
		{0xD3, 8, "0b1101_0011 (0xD3)"},
		{0x05, 8, "0b0000_0101 (0x05)"},
		{^uint64(0), 64, "0b1111_1111_1111_1111_1111_1111_1111_1111_1111_1111_1111_1111_1111_1111_1111_1111 (0xFFFFFFFFFFFFFFFF)"},
	}
	for _, tc := range cases {
		if got := formatExample(tc.val, tc.width); got != tc.want {
			t.Errorf("formatExample(%#x, %d) = %q, want %q", tc.val, tc.width, got, tc.want)
		}
	}
}

func TestWidthValidation(t *testing.T) {
	if res := Analyze(0, nil, true, span.Span{}); res.OK || len(res.Diagnostics) != 1 || res.Diagnostics[0].Code != "E0401" {
		t.Fatalf("width 0: got %+v", res)
	}
	if res := Analyze(65, nil, true, span.Span{}); res.OK || len(res.Diagnostics) != 1 || res.Diagnostics[0].Code != "E0401" {
		t.Fatalf("width 65: got %+v", res)
	}

	res := Analyze(8, []Pattern{
		segPat(0, litSeg("01"), wildSeg(5)), // 7 bits != 8
		{ArmIndex: 1, Width: 6, Mask: 0, Value: 0},
		segPat(2, litSeg("10"), wildSeg(6)), // valid 8 bits
	}, true, span.Span{})
	if res.OK {
		t.Fatal("expected failure for E0401")
	}
	if res.Plan != nil {
		t.Fatal("expected nil Plan when E0401 errors occurred")
	}
	if len(res.Diagnostics) != 2 {
		t.Fatalf("got %d diagnostics, want 2: %+v", len(res.Diagnostics), res.Diagnostics)
	}
	for i, wantArm := range []int{0, 1} {
		d := res.Diagnostics[i]
		if d.Code != "E0401" || d.ArmIdx != wantArm {
			t.Errorf("diag[%d] = %+v, want E0401 on arm %d", i, d, wantArm)
		}
	}

	// Segment width matches scrutinee, but explicit p.Width disagrees.
	p := segPat(0, litSeg("0101"), wildSeg(4))
	p.Width = 7
	res = Analyze(8, []Pattern{p}, true, span.Span{})
	if res.OK || len(res.Diagnostics) != 1 || res.Diagnostics[0].Code != "E0401" {
		t.Fatalf("explicit Width mismatch: got %+v", res)
	}
}

func TestShadowing(t *testing.T) {
	t.Run("exact duplicate and pairwise", func(t *testing.T) {
		res := Analyze(4, []Pattern{
			segPat(0, litSeg("01??")),
			segPat(1, litSeg("01??")), // exact duplicate
			segPat(2, litSeg("0110")), // pairwise contained in arm 0
			segPat(3, litSeg("1???")),
			segPat(4, litSeg("00??")),
		}, false, span.Span{})
		if res.OK {
			t.Fatal("expected E0409 diagnostics")
		}
		if len(res.Diagnostics) != 2 {
			t.Fatalf("got %d diagnostics, want 2: %+v", len(res.Diagnostics), res.Diagnostics)
		}
		if res.Diagnostics[0].Code != "E0409" || res.Diagnostics[0].ArmIdx != 1 {
			t.Errorf("unexpected diag[0]: %+v", res.Diagnostics[0])
		}
		if res.Diagnostics[1].Code != "E0409" || res.Diagnostics[1].ArmIdx != 2 {
			t.Errorf("unexpected diag[1]: %+v", res.Diagnostics[1])
		}
	})

	t.Run("composite 2-pattern full cover", func(t *testing.T) {
		res := Analyze(2, []Pattern{
			segPat(0, litSeg("0"), wildSeg(1)),
			segPat(1, litSeg("1"), wildSeg(1)),
			segPat(2, wildSeg(2)), // shadowed by arms 0 ∪ 1
		}, false, span.Span{})
		if res.OK || len(res.Diagnostics) != 1 || res.Diagnostics[0].Code != "E0409" || res.Diagnostics[0].ArmIdx != 2 {
			t.Fatalf("got %+v, want single E0409 on arm 2", res)
		}
	})

	t.Run("composite partial cover", func(t *testing.T) {
		res := Analyze(4, []Pattern{
			segPat(0, litSeg("00"), wildSeg(2)),
			segPat(1, litSeg("01"), wildSeg(2)),
			segPat(2, litSeg("0?"), wildSeg(2)), // shadowed by arms 0 ∪ 1
			segPat(3, litSeg("1"), wildSeg(3)),
		}, false, span.Span{})
		if res.OK || len(res.Diagnostics) != 1 || res.Diagnostics[0].Code != "E0409" || res.Diagnostics[0].ArmIdx != 2 {
			t.Fatalf("got %+v, want single E0409 on arm 2", res)
		}
	})

	t.Run("composite 3-pattern cross-axis", func(t *testing.T) {
		res := Analyze(2, []Pattern{
			segPat(0, litSeg("0?")),
			segPat(1, litSeg("?0")),
			segPat(2, litSeg("11")),
			segPat(3, litSeg("??")), // shadowed by 0 ∪ 1 ∪ 2
		}, false, span.Span{})
		if res.OK || len(res.Diagnostics) != 1 || res.Diagnostics[0].Code != "E0409" || res.Diagnostics[0].ArmIdx != 3 {
			t.Fatalf("got %+v, want single E0409 on arm 3", res)
		}
	})

	t.Run("partial overlap NOT shadowed", func(t *testing.T) {
		res := Analyze(2, []Pattern{
			segPat(0, litSeg("0?")),
			segPat(1, litSeg("?0")),
			segPat(2, litSeg("1?")), // 11 is still uncovered!
		}, false, span.Span{})
		if !res.OK {
			t.Fatalf("expected OK, got %+v", res.Diagnostics)
		}
	})

	t.Run("after wildcard arm", func(t *testing.T) {
		res := Analyze(8, []Pattern{
			segPat(0, wildSeg(8)),
			segPat(1, litSeg("0000_0001")),
		}, false, span.Span{})
		if res.OK || len(res.Diagnostics) != 1 || res.Diagnostics[0].Code != "E0409" || res.Diagnostics[0].ArmIdx != 1 {
			t.Fatalf("got %+v, want single E0409 on arm 1", res)
		}
	})

	t.Run("composite shadowing width 64", func(t *testing.T) {
		res := Analyze(64, []Pattern{
			segPat(0, litSeg("0"), wildSeg(63)),
			segPat(1, litSeg("1"), wildSeg(63)),
			segPat(2, wildSeg(64)),
		}, false, span.Span{})
		if res.OK || len(res.Diagnostics) != 1 || res.Diagnostics[0].Code != "E0409" || res.Diagnostics[0].ArmIdx != 2 {
			t.Fatalf("got %+v, want single E0409 on arm 2", res)
		}
	})
}

func TestExhaustiveness64Bit(t *testing.T) {
	t.Run("exhaustive 2 patterns", func(t *testing.T) {
		pats := []Pattern{
			segPat(0, litSeg("0"), wildSeg(63)),
			segPat(1, litSeg("1"), wildSeg(63)),
		}
		res := Analyze(64, pats, false, span.Span{})
		if !res.OK {
			t.Fatalf("expected OK, got %+v", res.Diagnostics)
		}
		if res.Plan.Kind != PlanDecisionTree {
			t.Fatalf("expected PlanDecisionTree, got %v", res.Plan.Kind)
		}
		for _, v := range []uint64{0, 1, (uint64(1) << 63) - 1, uint64(1) << 63, ^uint64(0)} {
			if got, want := res.Plan.Eval(v), linearEval(64, pats, v); got != want {
				t.Errorf("Eval(%#x) = %d, want %d", v, got, want)
			}
		}
	})

	t.Run("missing max uint64", func(t *testing.T) {
		// Cover every 64-bit value except 0xFFFFFFFFFFFFFFFF:
		// pattern i has bits 63..(i+1) == 1 and bit i == 0.
		pats := make([]Pattern, 0, 64)
		for i := 63; i >= 0; i-- {
			mask := ^uint64(0) << uint(i)
			val := ^uint64(0) << uint(i+1)
			pats = append(pats, Pattern{ArmIndex: 63 - i, Width: 64, Mask: mask, Value: val})
		}
		res := Analyze(64, pats, false, span.Span{})
		if res.OK || len(res.Diagnostics) != 1 {
			t.Fatalf("got %+v, want 1 E0410", res)
		}
		d := res.Diagnostics[0]
		if d.Code != "E0410" || d.ArmIdx != -1 || d.Example != ^uint64(0) {
			t.Fatalf("got %+v, want E0410 with Example=0xFFFFFFFFFFFFFFFF", d)
		}
		if !strings.Contains(d.Message, "0xFFFFFFFFFFFFFFFF") {
			t.Errorf("message missing formatted hex: %q", d.Message)
		}
		// Add the missing exact 64-bit literal -> exhaustive!
		pats = append(pats, Pattern{ArmIndex: 64, Width: 64, Mask: ^uint64(0), Value: ^uint64(0)})
		res2 := Analyze(64, pats, false, span.Span{})
		if !res2.OK {
			t.Fatalf("expected OK after adding max uint64, got %+v", res2.Diagnostics)
		}
		if got := res2.Plan.Eval(^uint64(0)); got != 64 {
			t.Errorf("Eval(max) = %d, want 64", got)
		}
		if got := res2.Plan.Eval(0); got != 0 {
			t.Errorf("Eval(0) = %d, want 0", got)
		}
		if got := res2.Plan.Eval(^uint64(0) - 1); got != 63 {
			t.Errorf("Eval(max-1) = %d, want 63", got)
		}
	})

	t.Run("missing zero", func(t *testing.T) {
		pats := make([]Pattern, 0, 64)
		for i := 63; i >= 0; i-- {
			mask := (^uint64(0) << uint(i))
			val := uint64(1) << uint(i)
			pats = append(pats, Pattern{ArmIndex: 63 - i, Width: 64, Mask: mask, Value: val})
		}
		res := Analyze(64, pats, false, span.Span{})
		if res.OK || len(res.Diagnostics) != 1 || res.Diagnostics[0].Code != "E0410" || res.Diagnostics[0].Example != 0 {
			t.Fatalf("got %+v, want E0410 with Example=0", res)
		}
		if !strings.Contains(res.Diagnostics[0].Message, "0x0000000000000000") {
			t.Errorf("message missing formatted zero hex: %q", res.Diagnostics[0].Message)
		}
	})

	t.Run("missing MSB bit", func(t *testing.T) {
		pats := []Pattern{
			segPat(0, litSeg("0"), wildSeg(63)),
			segPat(1, litSeg("11"), wildSeg(62)),
			segPat(2, litSeg("101"), wildSeg(61)),
			segPat(3, litSeg("100"), litSeg("1"), wildSeg(60)),
		}
		want := uint64(1) << 63
		res := Analyze(64, pats, false, span.Span{})
		if res.OK || len(res.Diagnostics) != 1 || res.Diagnostics[0].Code != "E0410" || res.Diagnostics[0].Example != want {
			t.Fatalf("got %+v, want E0410 Example=%#x", res, want)
		}
	})

	t.Run("60 independent single-bit patterns fast via pure literal elimination", func(t *testing.T) {
		pats := make([]Pattern, 0, 60)
		for i := 0; i < 60; i++ {
			bm := uint64(1) << uint(i)
			pats = append(pats, Pattern{ArmIndex: i, Width: 64, Mask: bm, Value: bm})
		}
		res := Analyze(64, pats, false, span.Span{})
		if res.OK || len(res.Diagnostics) != 1 || res.Diagnostics[0].Code != "E0410" || res.Diagnostics[0].Example != 0 {
			t.Fatalf("got %+v, want E0410 Example=0", res)
		}
	})

	t.Run("exact 64-bit constants shallow tree", func(t *testing.T) {
		pats := []Pattern{
			{ArmIndex: 0, Width: 64, Mask: ^uint64(0), Value: 0x0000000000000000},
			{ArmIndex: 1, Width: 64, Mask: ^uint64(0), Value: 0xFFFFFFFFFFFFFFFF},
			{ArmIndex: 2, Width: 64, Mask: ^uint64(0), Value: 0xDEADBEEFCAFEBABE},
		}
		res := Analyze(64, pats, true, span.Span{})
		if !res.OK {
			t.Fatalf("unexpected diagnostics: %+v", res.Diagnostics)
		}
		if res.Plan.Kind != PlanDecisionTree {
			t.Fatalf("expected decision tree")
		}
		if d := treeDepth(res.Plan.Root); d != 1 {
			t.Fatalf("64-bit exact tree depth = %d, want 1", d)
		}
		for _, v := range []uint64{0, ^uint64(0), 0xDEADBEEFCAFEBABE, 0xDEADBEEFCAFEBABF, 1, 0x123456789ABCDEF0} {
			if got, want := res.Plan.Eval(v), linearEval(64, pats, v); got != want {
				t.Errorf("Eval(%#x) = %d, want %d", v, got, want)
			}
		}
	})

	t.Run("100 exact 64-bit constants windowed tree", func(t *testing.T) {
		rng := rand.New(rand.NewSource(99))
		pats := make([]Pattern, 100)
		for i := range pats {
			pats[i] = Pattern{ArmIndex: i, Width: 64, Mask: ^uint64(0), Value: rng.Uint64()}
		}
		res := Analyze(64, pats, true, span.Span{})
		if !res.OK || res.Plan.Kind != PlanDecisionTree {
			t.Fatalf("got OK=%v diags=%+v", res.OK, res.Diagnostics)
		}
		if d := treeDepth(res.Plan.Root); d > 8 {
			t.Fatalf("100 exact 64-bit constants depth = %d, want <= 8", d)
		}
		for _, p := range pats {
			if got := res.Plan.Eval(p.Value); got != p.ArmIndex {
				t.Fatalf("Eval(%#x) = %d, want %d", p.Value, got, p.ArmIndex)
			}
			if got, want := res.Plan.Eval(p.Value^1), linearEval(64, pats, p.Value^1); got != want {
				t.Fatalf("Eval(%#x) = %d, want %d", p.Value^1, got, want)
			}
		}
	})
}

func TestSM83Opcodes(t *testing.T) {
	// SM83 unmapped opcodes: 11 illegal entries out of 256.
	illegal := []uint64{0xD3, 0xDB, 0xDD, 0xE3, 0xE4, 0xEB, 0xEC, 0xED, 0xF4, 0xFC, 0xFD}
	illegalSet := make(map[uint64]bool, len(illegal))
	for _, op := range illegal {
		illegalSet[op] = true
	}

	// Build realistic SM83 opcode patterns covering all 245 legal opcodes.
	var pats []Pattern
	arm := 0
	add := func(segs ...Segment) {
		pats = append(pats, segPat(arm, segs...))
		arm++
	}

	// Block 0: 0x00..0x3F (completely mapped)
	add(litSeg("00"), wildSeg(6))
	// Block 1: 0x40..0x7F (HALT is 0x76, rest are LD r,r')
	add(litSeg("0111_0110"))              // HALT (0x76)
	add(litSeg("01"), bindSeg("d", 3), bindSeg("s", 3)) // LD d, s
	// Block 2: 0x80..0xBF (ALU A, r)
	add(litSeg("10"), bindSeg("op", 3), bindSeg("s", 3))
	// Block 3: 0xC0..0xFF (explicitly omit the 11 illegal opcodes)
	for op := uint64(0xC0); op <= 0xFF; op++ {
		if illegalSet[op] {
			continue
		}
		add(Segment{Width: 8, Mask: 0xFF, Value: op})
	}

	// Verify initial check detects 0xD3 (0b1101_0011).
	res := Analyze(8, pats, false, span.Span{})
	if res.OK {
		t.Fatal("expected E0410 for missing SM83 illegal opcodes")
	}
	if len(res.Diagnostics) != 1 || res.Diagnostics[0].Code != "E0410" {
		t.Fatalf("got %+v, want single E0410", res.Diagnostics)
	}
	if res.Diagnostics[0].Example != 0xD3 {
		t.Fatalf("Example = %#x, want 0xD3", res.Diagnostics[0].Example)
	}
	if !strings.Contains(res.Diagnostics[0].Message, "0b1101_0011 (0xD3)") {
		t.Fatalf("message = %q, want substring %q", res.Diagnostics[0].Message, "0b1101_0011 (0xD3)")
	}
	if res.Plan == nil || res.Plan.Kind != PlanDenseTable || len(res.Plan.Table) != 256 {
		t.Fatalf("expected PlanDenseTable of len 256, got %+v", res.Plan)
	}
	for v := uint64(0); v < 256; v++ {
		want := linearEval(8, pats, v)
		if illegalSet[v] && want != -1 {
			t.Fatalf("illegal opcode %#x unexpectedly matched arm %d", v, want)
		}
		if got := res.Plan.Eval(v); got != want {
			t.Fatalf("Eval(%#x) = %d, want %d", v, got, want)
		}
	}

	// Progressively add each illegal opcode and verify the exact next smallest missing opcode.
	curPats := append([]Pattern(nil), pats...)
	for i, op := range illegal {
		curPats = append(curPats, Pattern{ArmIndex: arm + i, Width: 8, Mask: 0xFF, Value: op})
		r := Analyze(8, curPats, false, span.Span{})
		if i+1 < len(illegal) {
			if r.OK || len(r.Diagnostics) != 1 || r.Diagnostics[0].Code != "E0410" {
				t.Fatalf("step %d: got %+v, want E0410", i, r)
			}
			wantNext := illegal[i+1]
			if r.Diagnostics[0].Example != wantNext {
				t.Fatalf("step %d: next missing = %#x, want %#x", i, r.Diagnostics[0].Example, wantNext)
			}
		} else {
			if !r.OK {
				t.Fatalf("after adding all 11 opcodes, expected OK, got %+v", r.Diagnostics)
			}
			if r.Plan.Kind != PlanDenseTable || len(r.Plan.Table) != 256 {
				t.Fatalf("unexpected plan: %+v", r.Plan)
			}
			for v := uint64(0); v < 256; v++ {
				if got, want := r.Plan.Eval(v), linearEval(8, curPats, v); got != want {
					t.Fatalf("full table Eval(%#x) = %d, want %d", v, got, want)
				}
			}
		}
	}

	// With wildcard, the 245-opcode table passes cleanly and maps the 11 illegal opcodes to -1.
	wres := Analyze(8, pats, true, span.Span{})
	if !wres.OK {
		t.Fatalf("expected OK with wildcard, got %+v", wres.Diagnostics)
	}
	for _, op := range illegal {
		if got := wres.Plan.Table[op]; got != -1 {
			t.Errorf("Table[%#x] = %d, want -1", op, got)
		}
	}
}

func TestWidth9And10PlanSelection(t *testing.T) {
	// Width 9 sparse (3 exact patterns -> density < 40%, < 16 patterns -> decision tree).
	sparse9 := []Pattern{
		{ArmIndex: 0, Width: 9, Mask: 0x1FF, Value: 0x001},
		{ArmIndex: 1, Width: 9, Mask: 0x1FF, Value: 0x0FF},
		{ArmIndex: 2, Width: 9, Mask: 0x1FF, Value: 0x1FE},
	}
	r9s := Analyze(9, sparse9, true, span.Span{})
	if !r9s.OK || r9s.Plan.Kind != PlanDecisionTree {
		t.Fatalf("width 9 sparse: got OK=%v Kind=%v", r9s.OK, r9s.Plan.Kind)
	}
	for v := uint64(0); v < 512; v++ {
		if got, want := r9s.Plan.Eval(v), linearEval(9, sparse9, v); got != want {
			t.Fatalf("width 9 sparse Eval(%d) = %d, want %d", v, got, want)
		}
	}

	// Width 9 dense (1 pattern covering 50% of space -> dense table).
	dense9 := []Pattern{
		segPat(0, litSeg("0"), wildSeg(8)),
	}
	r9d := Analyze(9, dense9, true, span.Span{})
	if !r9d.OK || r9d.Plan.Kind != PlanDenseTable || len(r9d.Plan.Table) != 512 {
		t.Fatalf("width 9 dense: got OK=%v Kind=%v len=%d", r9d.OK, r9d.Plan.Kind, len(r9d.Plan.Table))
	}

	// Width 10 with 16 sparse patterns -> dense table per rule.
	pats10 := make([]Pattern, 16)
	for i := 0; i < 16; i++ {
		pats10[i] = Pattern{ArmIndex: i, Width: 10, Mask: 0x3FF, Value: uint64(i * 61)}
	}
	r10d := Analyze(10, pats10, true, span.Span{})
	if !r10d.OK || r10d.Plan.Kind != PlanDenseTable || len(r10d.Plan.Table) != 1024 {
		t.Fatalf("width 10 (16 pats): got OK=%v Kind=%v", r10d.OK, r10d.Plan.Kind)
	}
	for v := uint64(0); v < 1024; v++ {
		if got, want := r10d.Plan.Eval(v), linearEval(10, pats10, v); got != want {
			t.Fatalf("width 10 Eval(%d) = %d, want %d", v, got, want)
		}
	}

	// Width 10 with 4 sparse patterns -> decision tree.
	r10s := Analyze(10, pats10[:4], true, span.Span{})
	if !r10s.OK || r10s.Plan.Kind != PlanDecisionTree {
		t.Fatalf("width 10 (4 pats): got OK=%v Kind=%v", r10s.OK, r10s.Plan.Kind)
	}
	for v := uint64(0); v < 1024; v++ {
		if got, want := r10s.Plan.Eval(v), linearEval(10, pats10[:4], v); got != want {
			t.Fatalf("width 10 sparse Eval(%d) = %d, want %d", v, got, want)
		}
	}
}

func TestRISCV32DecisionTree(t *testing.T) {
	var pats []Pattern
	arm := 0
	add := func(segs ...Segment) {
		pats = append(pats, segPat(arm, segs...))
		arm++
	}

	// U-type / J-type
	add(wildSeg(20), bindSeg("rd", 5), litSeg("0110111")) // LUI
	add(wildSeg(20), bindSeg("rd", 5), litSeg("0010111")) // AUIPC
	add(wildSeg(20), bindSeg("rd", 5), litSeg("1101111")) // JAL
	// JALR
	add(wildSeg(12), bindSeg("rs1", 5), litSeg("000"), bindSeg("rd", 5), litSeg("1100111"))
	// Branches
	for _, f3 := range []string{"000", "001", "100", "101", "110", "111"} {
		add(wildSeg(17), litSeg(f3), wildSeg(5), litSeg("1100011"))
	}
	// Loads
	for _, f3 := range []string{"000", "001", "010", "100", "101"} {
		add(wildSeg(17), litSeg(f3), bindSeg("rd", 5), litSeg("0000011"))
	}
	// Stores
	for _, f3 := range []string{"000", "001", "010"} {
		add(wildSeg(17), litSeg(f3), wildSeg(5), litSeg("0100011"))
	}
	// OP-IMM
	for _, f3 := range []string{"000", "010", "011", "100", "110", "111"} {
		add(wildSeg(17), litSeg(f3), bindSeg("rd", 5), litSeg("0010011"))
	}
	add(litSeg("0000000"), wildSeg(10), litSeg("001"), bindSeg("rd", 5), litSeg("0010011")) // SLLI
	add(litSeg("0000000"), wildSeg(10), litSeg("101"), bindSeg("rd", 5), litSeg("0010011")) // SRLI
	add(litSeg("0100000"), wildSeg(10), litSeg("101"), bindSeg("rd", 5), litSeg("0010011")) // SRAI
	// OP (R-type)
	rOps := []struct{ f7, f3 string }{
		{"0000000", "000"}, {"0100000", "000"},
		{"0000000", "001"}, {"0000000", "010"}, {"0000000", "011"},
		{"0000000", "100"}, {"0000000", "101"}, {"0100000", "101"},
		{"0000000", "110"}, {"0000000", "111"},
	}
	for _, ro := range rOps {
		add(litSeg(ro.f7), wildSeg(10), litSeg(ro.f3), bindSeg("rd", 5), litSeg("0110011"))
	}
	// MISC-MEM & SYSTEM
	add(litSeg("0000"), wildSeg(13), litSeg("000"), litSeg("00000"), litSeg("0001111")) // FENCE
	add(litSeg("000000000000"), litSeg("00000"), litSeg("000"), litSeg("00000"), litSeg("1110011")) // ECALL
	add(litSeg("000000000001"), litSeg("00000"), litSeg("000"), litSeg("00000"), litSeg("1110011")) // EBREAK

	res := Analyze(32, pats, true, span.Span{})
	if !res.OK {
		t.Fatalf("unexpected diagnostics: %+v", res.Diagnostics)
	}
	if res.Plan.Kind != PlanDecisionTree {
		t.Fatalf("expected PlanDecisionTree, got %v", res.Plan.Kind)
	}
	depth := treeDepth(res.Plan.Root)
	if depth > 4 {
		t.Fatalf("RV32I decision tree depth = %d, want <= 4", depth)
	}
	t.Logf("RV32I decision tree depth = %d (arms = %d)", depth, len(pats))

	// Check exhaustive equivalence on crafted + pseudo-random 32-bit encodings.
	rng := rand.New(rand.NewSource(42))
	check := func(insn uint32) {
		got := res.Plan.Eval(uint64(insn))
		want := linearEval(32, pats, uint64(insn))
		if got != want {
			t.Fatalf("insn %08X: Eval = %d, want %d", insn, got, want)
		}
	}

	// 100 random variations per instruction template.
	for _, p := range pats {
		_, m, v, _ := CompileSegments(p.Segments)
		for i := 0; i < 100; i++ {
			r := uint64(rng.Uint32())
			insn := uint32((r &^ m) | v)
			check(insn)
		}
	}
	// Sweep all major opcodes used with all funct3 and key funct7 values.
	opcodes := []uint32{0x37, 0x17, 0x6F, 0x67, 0x63, 0x03, 0x23, 0x13, 0x33, 0x0F, 0x73, 0x00, 0x7F}
	funct7s := []uint32{0x00, 0x20, 0x01, 0x7F}
	for _, op := range opcodes {
		for f3 := uint32(0); f3 < 8; f3++ {
			for _, f7 := range funct7s {
				check((f7 << 25) | (f3 << 12) | op)
				check((f7 << 25) | (1 << 20) | (f3 << 12) | op)
			}
		}
	}
	// 5000 random 32-bit words.
	for i := 0; i < 5000; i++ {
		check(rng.Uint32())
	}

	// Also verify with a trailing catch-all pattern (non-wildcard match flag).
	patsWithCatch := append(append([]Pattern(nil), pats...), segPat(999, wildSeg(32)))
	resCatch := Analyze(32, patsWithCatch, false, span.Span{})
	if !resCatch.OK {
		t.Fatalf("with catch-all: unexpected diagnostics: %+v", resCatch.Diagnostics)
	}
	if d := treeDepth(resCatch.Plan.Root); d > 4 {
		t.Fatalf("RV32I with catch-all depth = %d, want <= 4", d)
	}
	for i := 0; i < 2000; i++ {
		v := uint64(rng.Uint32())
		if got, want := resCatch.Plan.Eval(v), linearEval(32, patsWithCatch, v); got != want {
			t.Fatalf("catch-all insn %08X: Eval = %d, want %d", v, got, want)
		}
	}
	if got := resCatch.Plan.Eval(0xFFFFFFFF); got != 999 {
		t.Fatalf("catch-all Eval(0xFFFFFFFF) = %d, want 999", got)
	}
}

func TestPartialWildcardCrossAxisDecisionTree(t *testing.T) {
	// No bit is fixed in all patterns; forces single-bit / clean-first fallback.
	pats := []Pattern{
		segPat(0, litSeg("0?0?_10??_????")),
		segPat(1, litSeg("?0?0_?1??_00??")),
		segPat(2, litSeg("11??_00??_1???")),
		segPat(3, litSeg("????_1111_??01")),
		segPat(4, litSeg("0101_????_????")),
		segPat(5, litSeg("????_????_1010")),
	}
	res := Analyze(12, pats, true, span.Span{})
	if !res.OK {
		t.Fatalf("unexpected diagnostics: %+v", res.Diagnostics)
	}
	if res.Plan.Kind != PlanDecisionTree {
		t.Fatalf("expected PlanDecisionTree, got %v", res.Plan.Kind)
	}
	for v := uint64(0); v < 4096; v++ {
		if got, want := res.Plan.Eval(v), linearEval(12, pats, v); got != want {
			t.Fatalf("Eval(%012b) = %d, want %d", v, got, want)
		}
	}
}

func TestEmptyPatterns(t *testing.T) {
	res := Analyze(8, nil, false, span.Span{})
	if res.OK || len(res.Diagnostics) != 1 || res.Diagnostics[0].Code != "E0410" || res.Diagnostics[0].Example != 0 {
		t.Fatalf("empty non-wildcard: got %+v", res)
	}
	resW8 := Analyze(8, nil, true, span.Span{})
	if !resW8.OK || resW8.Plan.Kind != PlanDenseTable || resW8.Plan.Eval(42) != -1 {
		t.Fatalf("empty wildcard width 8: got %+v", resW8)
	}
	resW32 := Analyze(32, nil, true, span.Span{})
	if !resW32.OK || resW32.Plan.Kind != PlanDecisionTree || resW32.Plan.Eval(42) != -1 {
		t.Fatalf("empty wildcard width 32: got %+v", resW32)
	}
}

func TestAnalyzeDoesNotMutateInput(t *testing.T) {
	pats := []Pattern{
		segPat(0, litSeg("1010"), wildSeg(4)),
	}
	orig := pats[0]
	_ = Analyze(8, pats, true, span.Span{})
	if pats[0].Width != orig.Width || pats[0].Mask != orig.Mask || pats[0].Value != orig.Value {
		t.Fatalf("Analyze mutated caller pattern: before=%+v after=%+v", orig, pats[0])
	}
}

func TestEvalMasksUpperBits(t *testing.T) {
	pats := []Pattern{
		segPat(0, litSeg("0101_1100")),
	}
	res := Analyze(8, pats, true, span.Span{})
	if got := res.Plan.Eval(0xFFFF_005C); got != 0 {
		t.Fatalf("Eval with dirty upper bits = %d, want 0", got)
	}
	var nilPlan *Plan
	if got := nilPlan.Eval(0); got != -1 {
		t.Fatalf("nil plan Eval = %d, want -1", got)
	}
}
