package borrowck

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"silica/internal/hir"
	"silica/internal/parser"
	"silica/internal/span"
)

func checkSource(t *testing.T, name, src string) (*hir.Program, *span.DiagBag, *span.SourceMap) {
	t.Helper()
	sm := span.NewSourceMap()
	fid := sm.AddFile(name, src)
	diags := &span.DiagBag{}
	file := parser.Parse(fid, src, diags)
	if diags.HasErrors() {
		t.Fatalf("unexpected parse error(s) in %s:\n%s", name, span.RenderAll(sm, diags))
	}
	prog := hir.Check(file, diags)
	if diags.HasErrors() {
		t.Fatalf("unexpected HIR error(s) in %s:\n%s", name, span.RenderAll(sm, diags))
	}
	Check(prog, diags)
	return prog, diags, sm
}

func checkFile(t *testing.T, relPath string) (*hir.Program, *span.DiagBag, *span.SourceMap) {
	t.Helper()
	full := filepath.Join("..", "..", relPath)
	data, err := os.ReadFile(full)
	if err != nil {
		t.Fatalf("read %s: %v", full, err)
	}
	return checkSource(t, relPath, string(data))
}

func hasDiagCode(diags *span.DiagBag, code string) bool {
	for _, d := range diags.Items {
		if d.Code == code {
			return true
		}
	}
	return false
}

func countDiagCode(diags *span.DiagBag, code string) int {
	n := 0
	for _, d := range diags.Items {
		if d.Code == code {
			n++
		}
	}
	return n
}

func assertOnlyCode(t *testing.T, diags *span.DiagBag, sm *span.SourceMap, code string) {
	t.Helper()
	if !hasDiagCode(diags, code) {
		t.Fatalf("expected diagnostic %s, got:\n%s", code, span.RenderAll(sm, diags))
	}
	for _, d := range diags.Items {
		if d.Code != code {
			t.Errorf("unexpected extra diagnostic %s (wanted only %s):\n%s", d.Code, code, span.RenderAll(sm, diags))
		}
	}
}

func TestExamplesPass(t *testing.T) {
	for _, path := range []string{
		"examples/sm83/sm83.slc",
		"examples/interp/threaded.slc",
	} {
		t.Run(path, func(t *testing.T) {
			_, diags, sm := checkFile(t, path)
			if diags.HasErrors() {
				t.Fatalf("expected 0 errors for %s, got:\n%s", path, span.RenderAll(sm, diags))
			}
		})
	}
}

func TestUIFixtures(t *testing.T) {
	cases := []struct {
		file string
		code string
	}{
		{"tests/ui/e0301_view_in_struct.slc", "E0301"},
		{"tests/ui/e0302_view_overlap.slc", "E0302"},
		{"tests/ui/e0305_use_after_move.slc", "E0305"},
		{"tests/ui/e0306_become_escape.slc", "E0306"},
		{"tests/ui/e0308_unsafe_required.slc", "E0308"},
	}
	for _, tc := range cases {
		t.Run(tc.file, func(t *testing.T) {
			_, diags, sm := checkFile(t, tc.file)
			assertOnlyCode(t, diags, sm, tc.code)
		})
	}
}

func TestOverlapsHelper(t *testing.T) {
	gb := AccessPath{Root: "gb"}
	gbCpu := AccessPath{Root: "gb", Fields: []string{"cpu"}}
	gbPpu := AccessPath{Root: "gb", Fields: []string{"ppu"}}
	gbPpuVram0 := AccessPath{Root: "gb", Fields: []string{"ppu", "vram", "0"}}
	gbPpuVram1 := AccessPath{Root: "gb", Fields: []string{"ppu", "vram", "1"}}
	gbPpuVramWild := AccessPath{Root: "gb", Fields: []string{"ppu", "vram", "*"}, HasWildcard: true}
	gbPpuVramFlag := AccessPath{Root: "gb", Fields: []string{"ppu", "vram"}, HasWildcard: true}
	other := AccessPath{Root: "other", Fields: []string{"ppu"}}
	empty := AccessPath{}

	cases := []struct {
		name string
		a, b AccessPath
		want bool
	}{
		{"root_and_field", gb, gbPpu, true},
		{"field_and_root", gbPpu, gb, true},
		{"field_and_wildcard_child", gbPpu, gbPpuVramWild, true},
		{"wildcard_flag_and_elem", gbPpuVramFlag, gbPpuVram0, true},
		{"wildcard_seg_and_elem", gbPpuVramWild, gbPpuVram0, true},
		{"distinct_const_indices", gbPpuVram0, gbPpuVram1, false},
		{"disjoint_fields", gbCpu, gbPpu, false},
		{"different_roots", gbPpu, other, false},
		{"empty_path", empty, gb, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := Overlaps(tc.a, tc.b); got != tc.want {
				t.Errorf("Overlaps(%q, %q) = %v, want %v", tc.a, tc.b, got, tc.want)
			}
		})
	}
}

func TestNestedViewExpandAndCheck(t *testing.T) {
	src := `package test

struct Leaf {
    a: u8,
    b: u8,
    c: u8,
}

struct Root {
    leaf: Leaf,
    extra: u8,
}

view Inner of Leaf {
    inout a,
    in b,
}

view InnerRO of Leaf {
    in a,
    in b,
}

view OuterMut of Root {
    inout leaf as Inner,
}

view OuterRO of Root {
    in leaf as InnerRO,
}

fn take_mut(v: inout OuterMut, x: inout u8) {}
fn take_mut_in_leaf(v: inout OuterMut, x: in u8) {}
fn take_two_in_views(v1: in OuterMut, v2: in OuterMut) {}
fn take_two_ro_views(v1: inout OuterRO, v2: inout OuterRO) {}

pub fn ok_disjoint() {
    var r = Root { leaf: Leaf { a: 1, b: 2, c: 3 }, extra: 4 };
    take_mut(inout r, inout r.extra);
    take_mut(inout r, inout r.leaf.c);
    take_mut_in_leaf(inout r, r.leaf.b);
    take_two_in_views(r, r);
    take_two_ro_views(inout r, inout r);
}
`
	prog, diags, sm := checkSource(t, "nested_ok.slc", src)
	if diags.HasErrors() {
		t.Fatalf("expected 0 errors, got:\n%s", span.RenderAll(sm, diags))
	}

	base := AccessPath{Root: "r"}
	reads, writes := ExpandViewPaths(prog, base, "OuterMut")
	if len(reads) != 1 || reads[0].String() != "r.leaf.b" {
		t.Errorf("OuterMut reads = %v, want [r.leaf.b]", reads)
	}
	if len(writes) != 1 || writes[0].String() != "r.leaf.a" {
		t.Errorf("OuterMut writes = %v, want [r.leaf.a]", writes)
	}

	roReads, roWrites := ExpandViewPaths(prog, base, "OuterRO")
	if len(roWrites) != 0 || len(roReads) != 2 {
		t.Errorf("OuterRO reads=%v writes=%v, want 2 reads and 0 writes", roReads, roWrites)
	}

	// Directly verify ExpandViewPaths downgrades inner `inout` fields when outer view field is `in`.
	synthProg := &hir.Program{
		Views: map[string]*hir.ViewDef{
			"Inner": {
				Name:  "Inner",
				Order: []string{"a", "b"},
				Fields: map[string]*hir.ViewFieldDef{
					"a": {Mode: hir.ModeInout, Name: "a"},
					"b": {Mode: hir.ModeIn, Name: "b"},
				},
			},
			"OuterDowngraded": {
				Name:  "OuterDowngraded",
				Order: []string{"leaf"},
				Fields: map[string]*hir.ViewFieldDef{
					"leaf": {Mode: hir.ModeIn, Name: "leaf", SubView: "Inner"},
				},
			},
		},
	}
	dgReads, dgWrites := ExpandViewPaths(synthProg, base, "OuterDowngraded")
	if len(dgWrites) != 0 || len(dgReads) != 2 || dgReads[0].String() != "r.leaf.a" || dgReads[1].String() != "r.leaf.b" {
		t.Errorf("OuterDowngraded reads=%v writes=%v, want [r.leaf.a r.leaf.b] and no writes", dgReads, dgWrites)
	}

	badSrc := strings.Replace(src, `    take_mut(inout r, inout r.extra);`, `    take_mut(inout r, inout r.leaf.a);`, 1)
	_, badDiags, badSM := checkSource(t, "nested_bad_write.slc", badSrc)
	assertOnlyCode(t, badDiags, badSM, "E0302")

	badSrc2 := strings.Replace(src, `    take_mut_in_leaf(inout r, r.leaf.b);`, `    take_mut(inout r, inout r.leaf.b);`, 1)
	_, badDiags2, badSM2 := checkSource(t, "nested_bad_read_write.slc", badSrc2)
	assertOnlyCode(t, badDiags2, badSM2, "E0302")
}

func TestInViewDowngradesWrites(t *testing.T) {
	src := `package test

struct S {
    a: u8,
    b: u8,
}

view V of S {
    inout a,
    inout b,
}

fn read_both(v1: in V, v2: in V) {}
fn read_and_write(v1: in V, v2: inout V) {}

pub fn ok() {
    var s = S { a: 1, b: 2 };
    read_both(s, s);
}

pub fn bad() {
    var s = S { a: 1, b: 2 };
    read_and_write(s, inout s);
}
`
	_, diags, sm := checkSource(t, "in_view_downgrade.slc", src)
	if countDiagCode(diags, "E0302") != 1 {
		t.Fatalf("expected exactly 1 E0302, got:\n%s", span.RenderAll(sm, diags))
	}
}

func TestBranchMoveMerge(t *testing.T) {
	srcBad := `package test

fn consume(x: move Own<u64>) {}

pub fn test(cond: bool, x: move Own<u64>) {
    if cond {
        consume(move x);
    }
    consume(move x);
}
`
	_, diags, sm := checkSource(t, "branch_move_bad.slc", srcBad)
	assertOnlyCode(t, diags, sm, "E0305")

	// Diverging branch must not pollute post-merge moved state.
	srcOk := `package test

fn consume(x: move Own<u64>) {}

pub fn test(cond: bool, x: move Own<u64>) {
    if cond {
        consume(move x);
        return;
    }
    consume(move x);
}
`
	_, okDiags, okSM := checkSource(t, "branch_move_diverge_ok.slc", srcOk)
	if okDiags.HasErrors() {
		t.Fatalf("expected 0 errors when moving branch returns, got:\n%s", span.RenderAll(okSM, okDiags))
	}

	// Re-assigning a moved var restores it.
	srcReassign := `package test

fn consume(x: move Own<u64>) {}

pub fn test(x: move Own<u64>, y: move Own<u64>) {
    var cur = x;
    consume(move cur);
    cur = y;
    consume(move cur);
}
`
	_, rDiags, rSM := checkSource(t, "reassign_move_ok.slc", srcReassign)
	if rDiags.HasErrors() {
		t.Fatalf("expected 0 errors after reassigning moved var, got:\n%s", span.RenderAll(rSM, rDiags))
	}

	// Moving in a loop without break/reassign triggers E0305 on re-entry.
	srcLoopBad := `package test

fn consume(x: move Own<u64>) {}

pub fn test(cond: bool, x: move Own<u64>) {
    while cond {
        consume(move x);
    }
}
`
	_, lDiags, lSM := checkSource(t, "loop_move_bad.slc", srcLoopBad)
	assertOnlyCode(t, lDiags, lSM, "E0305")
}

func TestLocalBorrowNLL(t *testing.T) {
	srcConflict := `package test

struct Ppu {
    mode: u8,
}

fn use_ptr(p: *const Ppu) {}

pub fn conflict() {
    var ppu = Ppu { mode: 0 };
    let r = &ppu;
    ppu.mode = 1;
    use_ptr(r);
}
`
	_, diags, sm := checkSource(t, "nll_conflict.slc", srcConflict)
	assertOnlyCode(t, diags, sm, "E0302")

	srcAfterLastUse := `package test

struct Ppu {
    mode: u8,
}

fn use_ptr(p: *const Ppu) {}

pub fn ok_after_last_use() {
    var ppu = Ppu { mode: 0 };
    let r = &ppu;
    use_ptr(r);
    ppu.mode = 1;
}
`
	_, okDiags, okSM := checkSource(t, "nll_ok.slc", srcAfterLastUse)
	if okDiags.HasErrors() {
		t.Fatalf("expected 0 errors after last use of borrow, got:\n%s", span.RenderAll(okSM, okDiags))
	}

	srcSliceConflict := `package test

fn use_slice(s: []u8) {}

pub fn slice_conflict() {
    var buf: [u8; 8] = [0, 1, 2, 3, 4, 5, 6, 7];
    let s = buf[4:0];
    buf[2] = 9;
    use_slice(s);
}
`
	_, slDiags, slSM := checkSource(t, "nll_slice_conflict.slc", srcSliceConflict)
	assertOnlyCode(t, slDiags, slSM, "E0302")

	srcViewConflict := `package test

struct Ppu {
    mode: u8,
}

struct GameBoy {
    ppu: Ppu,
    ram: [u8; 4],
}

view CpuBus of GameBoy {
    inout ppu,
    inout ram,
}

fn touch_bus(bus: inout CpuBus) {}
fn use_ptr(p: *const Ppu) {}

pub fn view_conflict() {
    var gb = GameBoy { ppu: Ppu { mode: 0 }, ram: [0, 0, 0, 0] };
    let r = &gb.ppu;
    touch_bus(inout gb);
    use_ptr(r);
}
`
	_, vDiags, vSM := checkSource(t, "nll_view_conflict.slc", srcViewConflict)
	assertOnlyCode(t, vDiags, vSM, "E0302")
}

func TestBecomeTaintedLocalAndLiveOwn(t *testing.T) {
	srcTainted := `package test

@cc(interp)
fn target(p: *const u64) -> u64 {
    return unsafe { *p };
}

@cc(interp)
pub fn foo(p: *const u64) -> u64 {
    var local: u64 = 42;
    let r = &local;
    become target(r);
}
`
	_, diags, sm := checkSource(t, "become_tainted.slc", srcTainted)
	assertOnlyCode(t, diags, sm, "E0306")

	srcLiveOwn := `package test

@cc(interp)
fn next() -> u64 {
    return 0;
}

@cc(interp)
pub fn foo(x: move Own<u64>) -> u64 {
    become next();
}
`
	_, ownDiags, ownSM := checkSource(t, "become_live_own.slc", srcLiveOwn)
	assertOnlyCode(t, ownDiags, ownSM, "E0306")

	srcMovedOwnOk := `package test

fn consume(x: move Own<u64>) {}

@cc(interp)
fn next() -> u64 {
    return 0;
}

@cc(interp)
pub fn foo(x: move Own<u64>) -> u64 {
    consume(move x);
    become next();
}
`
	_, okDiags, okSM := checkSource(t, "become_moved_own_ok.slc", srcMovedOwnOk)
	if okDiags.HasErrors() {
		t.Fatalf("expected 0 errors when Own<T> moved before become, got:\n%s", span.RenderAll(okSM, okDiags))
	}

	srcBranchOwn := `package test

fn consume(x: move Own<u64>) {}

@cc(interp)
fn next() -> u64 {
    return 0;
}

@cc(interp)
pub fn foo(cond: bool, x: move Own<u64>) -> u64 {
    if cond {
        consume(move x);
    }
    become next();
}
`
	_, brDiags, brSM := checkSource(t, "become_branch_own.slc", srcBranchOwn)
	assertOnlyCode(t, brDiags, brSM, "E0306")
}

func TestUnsafeRequiredExternAsmAndPtrIndex(t *testing.T) {
	srcExtern := `package test

extern "C" {
    fn danger(x: u64) -> u64;
}

pub fn foo() -> u64 {
    return danger(1);
}
`
	_, diags, sm := checkSource(t, "extern_unsafe.slc", srcExtern)
	assertOnlyCode(t, diags, sm, "E0308")

	srcAsm := `package test

pub fn foo() {
    asm!("nop");
}
`
	_, asmDiags, asmSM := checkSource(t, "asm_unsafe.slc", srcAsm)
	assertOnlyCode(t, asmDiags, asmSM, "E0308")

	srcPtrIdx := `package test

pub fn foo(p: *const u8) -> u8 {
    return p[0];
}
`
	_, idxDiags, idxSM := checkSource(t, "ptr_idx_unsafe.slc", srcPtrIdx)
	assertOnlyCode(t, idxDiags, idxSM, "E0308")
}

func TestSecondClassNestedStruct(t *testing.T) {
	src := `package test

struct Holder {
    rows: [mut []u8; 4],
}
`
	_, diags, sm := checkSource(t, "second_class_nested.slc", src)
	assertOnlyCode(t, diags, sm, "E0301")
}

func TestDynamicArrayIndexConflict(t *testing.T) {
	src := `package test

fn swap_elem(a: in u8, b: inout u8) {}

pub fn bad(i: usize) {
    var arr: [u8; 4] = [1, 2, 3, 4];
    swap_elem(arr[0], inout arr[i]);
}

pub fn ok() {
    var arr: [u8; 4] = [1, 2, 3, 4];
    swap_elem(arr[0], inout arr[1]);
}
`
	_, diags, sm := checkSource(t, "dyn_idx.slc", src)
	if countDiagCode(diags, "E0302") != 1 {
		t.Fatalf("expected exactly 1 E0302 for dynamic index overlap, got:\n%s", span.RenderAll(sm, diags))
	}
}

func TestExtraBorrowAndBecomeEdgeCases(t *testing.T) {
	// Alias copy of a local borrow keeps the borrow active.
	srcAlias := `package test

fn use_ptr(p: *const u64) {}

pub fn test() {
    var x: u64 = 1;
    let r = &x;
    let s = r;
    x = 2;
    use_ptr(s);
}
`
	_, diags, sm := checkSource(t, "borrow_alias.slc", srcAlias)
	assertOnlyCode(t, diags, sm, "E0302")

	// Loop move followed by unconditional break does not loop back, so no E0305.
	srcLoopBreakOk := `package test

fn consume(x: move Own<u64>) {}

pub fn test(cond: bool, x: move Own<u64>) {
    while cond {
        consume(move x);
        break;
    }
}
`
	_, lbDiags, lbSM := checkSource(t, "loop_break_ok.slc", srcLoopBreakOk)
	if lbDiags.HasErrors() {
		t.Fatalf("expected 0 errors when loop breaks after move, got:\n%s", span.RenderAll(lbSM, lbDiags))
	}

	// Loop-carried local borrow taint triggers E0306 on next iteration.
	srcLoopTaint := `package test

@cc(interp)
fn target(p: *const u64) -> u64 {
    return unsafe { *p };
}

@cc(interp)
pub fn foo(cond: bool, done: bool, init_p: *const u64) -> u64 {
    var p: *const u64 = init_p;
    while cond {
        var local: u64 = 7;
        if done {
            become target(p);
        }
        p = &local;
    }
    return 0;
}
`
	_, ltDiags, ltSM := checkSource(t, "loop_taint.slc", srcLoopTaint)
	assertOnlyCode(t, ltDiags, ltSM, "E0306")

	// Call-site conflicts with raw pointer borrows and direct `in`/`inout`.
	srcCallConflicts := `package test

fn take_ptrs(a: *const u64, b: *mut u64) {}
fn take_refs(a: in u64, b: inout u64) {}
fn take_two_in_ptrs(a: *const u64, b: *const u64) {}

pub fn bad_ptrs() {
    var x: u64 = 1;
    take_ptrs(&x, &mut x);
}

pub fn bad_refs() {
    var x: u64 = 1;
    take_refs(x, inout x);
}

pub fn ok_ptrs() {
    var x: u64 = 1;
    take_two_in_ptrs(&x, &x);
}
`
	_, ccDiags, ccSM := checkSource(t, "call_conflicts.slc", srcCallConflicts)
	if countDiagCode(ccDiags, "E0302") != 2 {
		t.Fatalf("expected exactly 2 E0302 diagnostics, got:\n%s", span.RenderAll(ccSM, ccDiags))
	}
}
