package hir

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"silica/internal/parser"
	"silica/internal/pat"
	"silica/internal/span"
)

func checkSource(t *testing.T, name, src string) (*Program, *span.DiagBag) {
	t.Helper()
	sm := span.NewSourceMap()
	fid := sm.AddFile(name, src)
	diags := &span.DiagBag{}
	file := parser.Parse(fid, src, diags)
	if diags.HasErrors() {
		t.Fatalf("unexpected parse error(s) in %s:\n%s", name, span.RenderAll(sm, diags))
	}
	prog := Check(file, diags)
	return prog, diags
}

func checkFile(t *testing.T, relPath string) (*Program, *span.DiagBag, *span.SourceMap) {
	t.Helper()
	full := filepath.Join("..", "..", relPath)
	data, err := os.ReadFile(full)
	if err != nil {
		t.Fatalf("read %s: %v", full, err)
	}
	sm := span.NewSourceMap()
	src := string(data)
	fid := sm.AddFile(relPath, src)
	diags := &span.DiagBag{}
	file := parser.Parse(fid, src, diags)
	if diags.HasErrors() {
		t.Fatalf("unexpected parse error(s) in %s:\n%s", relPath, span.RenderAll(sm, diags))
	}
	prog := Check(file, diags)
	return prog, diags, sm
}

func hasDiagCode(diags *span.DiagBag, code string) bool {
	for _, d := range diags.Items {
		if d.Code == code {
			return true
		}
	}
	return false
}

func findDiag(diags *span.DiagBag, code string) (span.Diagnostic, bool) {
	for _, d := range diags.Items {
		if d.Code == code {
			return d, true
		}
	}
	return span.Diagnostic{}, false
}

func TestCheckSM83Example(t *testing.T) {
	prog, diags, sm := checkFile(t, "examples/sm83/sm83.slc")
	if diags.HasErrors() {
		t.Fatalf("expected 0 errors for sm83.slc, got:\n%s", span.RenderAll(sm, diags))
	}

	// Verify monomorphized generics exist.
	for _, name := range []string{"Sm83__step_one__CpuBus", "Sm83__get_reg8__CpuBus", "Sm83__set_reg8__CpuBus"} {
		fn := prog.LookupFunc(name)
		if fn == nil {
			t.Fatalf("expected monomorphized function %q in program", name)
		}
		if !fn.OrigGeneric {
			t.Errorf("expected %q to have OrigGeneric=true", name)
		}
	}

	// Verify PatPlan attached to match expressions in step_one__CpuBus and get_reg8__CpuBus.
	findMatch := func(blk *Block) *MatchExpr {
		if me, ok := blk.TailExpr.(*MatchExpr); ok {
			return me
		}
		for _, st := range blk.Stmts {
			if es, ok := st.(*ExprStmt); ok {
				if me, ok := es.Expr.(*MatchExpr); ok {
					return me
				}
			}
		}
		return nil
	}

	stepFn := prog.LookupFunc("Sm83__step_one__CpuBus")
	me := findMatch(stepFn.Body)
	if me == nil {
		t.Fatal("did not find match expression in Sm83__step_one__CpuBus")
	}
	if me.PatPlan == nil {
		t.Fatalf("expected non-nil PatPlan on step_one match")
	}
	if me.PatPlan.Kind != pat.PlanDenseTable || len(me.PatPlan.Table) != 256 {
		t.Errorf("expected 256-entry dense table for op match, got kind=%v len=%d", me.PatPlan.Kind, len(me.PatPlan.Table))
	}
	// 0x76 (HALT) is arm 1, 0x41 (LD B, C) is arm 3.
	if me.PatPlan.Table[0x76] != 1 {
		t.Errorf("Table[0x76] = %d, want 1", me.PatPlan.Table[0x76])
	}
	if me.PatPlan.Table[0x41] != 3 {
		t.Errorf("Table[0x41] = %d, want 3", me.PatPlan.Table[0x41])
	}

	getRegFn := prog.LookupFunc("Sm83__get_reg8__CpuBus")
	gme := findMatch(getRegFn.Body)
	if gme == nil || gme.PatPlan == nil || len(gme.PatPlan.Table) != 8 {
		t.Fatalf("expected 8-entry dense table for get_reg8 match, got %+v", gme)
	}
	if !gme.Diverges {
		t.Error("expected get_reg8 match (all arms return) to have Diverges=true")
	}

	// Verify view auto-projection recorded on run_instruction -> step_one call.
	runFn := prog.LookupFunc("run_instruction")
	if runFn == nil {
		t.Fatal("missing run_instruction")
	}
	ret := runFn.Body.Stmts[0].(*ReturnStmt)
	call := ret.Value.(*CallExpr)
	if call.CalleeMangled != "Sm83__step_one__CpuBus" {
		t.Errorf("run_instruction callee = %q, want Sm83__step_one__CpuBus", call.CalleeMangled)
	}
	if len(call.IsViewProjection) != 1 || !call.IsViewProjection[0] || call.ViewNames[0] != "CpuBus" {
		t.Errorf("expected CpuBus view projection, got proj=%v names=%v", call.IsViewProjection, call.ViewNames)
	}

	// Verify synthetic AluFlags_u8 struct was materialized.
	if prog.Structs["AluFlags_u8"] == nil {
		t.Fatal("expected synthetic struct AluFlags_u8")
	}

	// Verify flutter export flags and GameBoy Copy/SizeOf properties.
	for _, name := range []string{"gb_create", "gb_destroy", "gb_load_rom", "gb_step", "gb_get_a", "gb_get_pc", "gb_get_flags", "gb_colorize_row"} {
		fn := prog.LookupFunc(name)
		if fn == nil || !fn.IsExportFlutter {
			t.Errorf("expected %q to exist with IsExportFlutter=true", name)
		}
	}
	if prog.IsCopy(StructType("GameBoy")) {
		t.Error("expected GameBoy (> 64 bytes) to be non-Copy")
	}
	if !prog.IsCopy(StructType("Sm83")) {
		t.Error("expected Sm83 (<= 64 bytes) to be Copy")
	}
	if !ViewType("CpuBus").IsSecondClass() {
		t.Error("expected view CpuBus to be second-class")
	}
	if !SliceType(IntType(8, false), false).IsSecondClass() {
		t.Error("expected slice []u8 to be second-class")
	}
	if prog.SizeOf(StructType("GameBoy")) < 65536 {
		t.Errorf("GameBoy SizeOf = %d, expected >= 65536", prog.SizeOf(StructType("GameBoy")))
	}
}

func TestCheckThreadedInterpExample(t *testing.T) {
	prog, diags, sm := checkFile(t, "examples/interp/threaded.slc")
	if diags.HasErrors() {
		t.Fatalf("expected 0 errors for threaded.slc, got:\n%s", span.RenderAll(sm, diags))
	}
	for _, name := range []string{"op_nop", "op_add", "op_mul2", "op_dispatch"} {
		fn := prog.LookupFunc(name)
		if fn == nil {
			t.Fatalf("missing %s", name)
		}
		if fn.CC != "interp" {
			t.Errorf("%s CC = %q, want interp", name, fn.CC)
		}
		if !fn.HasBecome {
			t.Errorf("%s HasBecome = false, want true", name)
		}
	}
	mainFn := prog.LookupFunc("main")
	if mainFn == nil {
		t.Fatal("missing main")
	}
	if mainFn.CC != "c" {
		t.Errorf("main CC = %q, want c", mainFn.CC)
	}
}

func TestUIFixtures(t *testing.T) {
	passForBorrowck := []string{
		"tests/ui/e0301_view_in_struct.slc",
		"tests/ui/e0302_view_overlap.slc",
		"tests/ui/e0305_use_after_move.slc",
		"tests/ui/e0306_become_escape.slc",
		"tests/ui/e0308_unsafe_required.slc",
	}
	for _, path := range passForBorrowck {
		prog, diags, sm := checkFile(t, path)
		if diags.HasErrors() {
			t.Errorf("%s: expected 0 HIR errors, got:\n%s", path, span.RenderAll(sm, diags))
		}
		if path == "tests/ui/e0302_view_overlap.slc" {
			mainFn := prog.LookupFunc("main")
			call := mainFn.Body.Stmts[1].(*ExprStmt).Expr.(*CallExpr)
			if len(call.IsViewProjection) != 1 || !call.IsViewProjection[0] || call.ViewNames[0] != "CpuBus" {
				t.Errorf("e0302: expected CpuBus view projection metadata, got %v %v", call.IsViewProjection, call.ViewNames)
			}
		}
		if path == "tests/ui/e0306_become_escape.slc" {
			foo := prog.LookupFunc("foo")
			if !foo.HasBecome {
				t.Error("e0306: expected foo.HasBecome=true")
			}
			bs := foo.Body.Stmts[1].(*BecomeStmt)
			addr := bs.Call.Args[0].(*UnaryExpr)
			if !addr.IsLocalAddr {
				t.Error("e0306: expected &local to have IsLocalAddr=true")
			}
		}
	}

	// E0401
	_, d401, sm401 := checkFile(t, "tests/ui/e0401_bitpat_width.slc")
	if !hasDiagCode(d401, "E0401") {
		t.Errorf("e0401: expected E0401, got:\n%s", span.RenderAll(sm401, d401))
	}

	// E0409
	_, d409, sm409 := checkFile(t, "tests/ui/e0409_bitpat_shadow.slc")
	if !hasDiagCode(d409, "E0409") {
		t.Errorf("e0409: expected E0409, got:\n%s", span.RenderAll(sm409, d409))
	}

	// E0410
	_, d410, sm410 := checkFile(t, "tests/ui/e0410_bitpat_nonexhaustive.slc")
	diag, ok := findDiag(d410, "E0410")
	if !ok {
		t.Fatalf("e0410: expected E0410, got:\n%s", span.RenderAll(sm410, d410))
	}
	if !strings.Contains(diag.Message, "0b") || !strings.Contains(diag.Message, "0x") {
		t.Errorf("e0410: expected concrete binary and hex example in message, got %q", diag.Message)
	}
}

func TestBitStructValidation(t *testing.T) {
	// Gap -> E0205
	_, diags := checkSource(t, "gap.slc", `
package test
bitstruct BadGap : u8 {
    hi: u4 [7:4],
    lo: u3 [2:0],
}
`)
	if !hasDiagCode(diags, "E0205") {
		t.Errorf("expected E0205 for bitstruct gap, got %+v", diags.Items)
	}

	// Overlap -> E0205
	_, diags = checkSource(t, "overlap.slc", `
package test
bitstruct BadOverlap : u8 {
    a: u5 [7:3],
    b: u4 [3:0],
}
`)
	if !hasDiagCode(diags, "E0205") {
		t.Errorf("expected E0205 for bitstruct overlap, got %+v", diags.Items)
	}

	// Valid bitstruct literal omitting fixed field + .raw access
	prog, diags := checkSource(t, "valid_bs.slc", `
package test
bitstruct Flags : u8 {
    z: u1 [7],
    n: u1 [6],
    h: u1 [5],
    c: u1 [4],
    _: u4 [3:0] = 0,
}
pub fn make_flags() -> u8 {
    let f = Flags { z: 1, n: 0, h: 1, c: 0 };
    return f.raw;
}
`)
	if diags.HasErrors() {
		t.Errorf("expected 0 errors for valid bitstruct literal, got %+v", diags.Items)
	}
	if prog.BitStructs["Flags"] == nil || prog.BitStructs["Flags"].Width != 8 {
		t.Errorf("expected valid 8-bit Flags bitstruct")
	}
}

func TestViewValidation(t *testing.T) {
	// Missing field -> E0206
	_, diags := checkSource(t, "missing.slc", `
package test
struct S { a: u8 }
view V of S { in nope }
`)
	if !hasDiagCode(diags, "E0206") {
		t.Errorf("expected E0206 for missing view field, got %+v", diags.Items)
	}

	// Duplicate field -> E0206
	_, diags = checkSource(t, "dup.slc", `
package test
struct S { a: u8 }
view V of S { in a, inout a }
`)
	if !hasDiagCode(diags, "E0206") {
		t.Errorf("expected E0206 for duplicate view field, got %+v", diags.Items)
	}

	// Non-struct target -> E0206
	_, diags = checkSource(t, "badtarget.slc", `
package test
view V of u32 { in a }
`)
	if !hasDiagCode(diags, "E0206") {
		t.Errorf("expected E0206 for non-struct view target, got %+v", diags.Items)
	}

	// `in` field exposing sub-view with `inout` field -> E0206
	_, diags = checkSource(t, "subview_mut.slc", `
package test
struct Inner { x: u8 }
struct Outer { inner: Inner }
view InnerMut of Inner { inout x }
view OuterRo of Outer { in inner as InnerMut }
`)
	if !hasDiagCode(diags, "E0206") {
		t.Errorf("expected E0206 when in view exposes inout sub-view, got %+v", diags.Items)
	}
}

func TestStrictIntegersAndEndian(t *testing.T) {
	// Implicit u8 -> u16 forbidden -> E0201
	_, diags := checkSource(t, "implicit.slc", `
package test
pub fn f(x: u8) -> u16 {
    return x;
}
`)
	if !hasDiagCode(diags, "E0201") {
		t.Errorf("expected E0201 for implicit u8->u16 conversion, got %+v", diags.Items)
	}

	// Direct arithmetic on u16be forbidden -> E0201
	_, diags = checkSource(t, "endian_arith.slc", `
package test
pub fn f(a: u16be, b: u16be) -> u16be {
    return a + b;
}
`)
	if !hasDiagCode(diags, "E0201") {
		t.Errorf("expected E0201 for direct arithmetic on u16be, got %+v", diags.Items)
	}

	// Valid endian from/native and explicit zx/sx/trunc conversions
	_, diags = checkSource(t, "endian_ok.slc", `
package test
pub fn f(v: u16) -> u16 {
    let be = u16be.from(v);
    let nat = be.native();
    let wide = nat.zx<u32>();
    let s = nat.trunc<i8>().sx<i16>();
    assert_eq(wide.zx<u64>(), 0);
    assert_eq(@bitcast<u16>(s).zx<u64>(), 0);
    return nat;
}
`)
	if diags.HasErrors() {
		t.Errorf("expected 0 errors for valid endian & conversion code, got %+v", diags.Items)
	}

	// *mut T -> *const T allowed, *const T -> *mut T rejected
	_, diags = checkSource(t, "ptr_coercion.slc", `
package test
fn take_const(p: *const u8) {}
fn take_mut(p: *mut u8) {}
pub fn ok(p: *mut u8) {
    take_const(p);
}
pub fn bad(p: *const u8) {
    take_mut(p);
}
`)
	if diags.ErrorCount() != 1 || !hasDiagCode(diags, "E0201") {
		t.Errorf("expected exactly 1 E0201 for *const->*mut, got %+v", diags.Items)
	}
}

func TestBuiltinsAndVecAndBitSlice(t *testing.T) {
	prog, diags := checkSource(t, "builtins.slc", `
package test
pub fn alu_demo(a: u8, b: u8) -> u16 {
    let add = @alu_add(a, b, 0);
    let sub = @alu_sub(add.val, 1, add.c);
    let hc = @carry_at<3>(a, b, sub.c);
    var combined = @concat(add.val, sub.val);
    combined[15:8] = a;
    let bit = combined[3];
    assert_eq(hc.zx<u64>(), bit.zx<u64>());
    return combined;
}

pub fn vec_demo(src: in [u8; 16], dst: inout [u8; 16]) {
    let v = vec<u8, 16>.load(src);
    let k = vec<u8, 16>.splat(3);
    let r = (v & k).swizzle_dyn(k);
    r.store(inout dst);
}
`)
	if diags.HasErrors() {
		t.Fatalf("expected 0 errors for builtins/vec/bitslice, got %+v", diags.Items)
	}
	if prog.Structs["AluFlags_u8"] == nil {
		t.Error("expected AluFlags_u8 to be materialized")
	}
}

func TestEnumAndRangeMatch(t *testing.T) {
	_, diags := checkSource(t, "enum_ok.slc", `
package test
enum Mode { A = 0, B = 1 }
pub fn f(m: Mode) -> u32 {
    match m {
        Mode.A => { return 1; },
        Mode.B => { return 2; },
    }
}
`)
	if diags.HasErrors() {
		t.Errorf("expected 0 errors for exhaustive enum match, got %+v", diags.Items)
	}

	_, diags = checkSource(t, "enum_miss.slc", `
package test
enum Mode { A, B }
pub fn f(m: Mode) -> u32 {
    match m {
        Mode.A => { return 1; },
    }
}
`)
	if !hasDiagCode(diags, "E0410") {
		t.Errorf("expected E0410 for non-exhaustive enum match, got %+v", diags.Items)
	}

	_, diags = checkSource(t, "range_ok.slc", `
package test
pub fn f(x: u8) -> u32 {
    match x {
        0x00..=0x7F => { return 1; },
        0x80..=0xFF => { return 2; },
    }
}
`)
	if diags.HasErrors() {
		t.Errorf("expected 0 errors for exhaustive u8 range match, got %+v", diags.Items)
	}
}
