package hir

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"silica/internal/ast"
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

func checkFiles(t *testing.T, relPaths ...string) (*Program, *span.DiagBag, *span.SourceMap) {
	t.Helper()
	sm := span.NewSourceMap()
	diags := &span.DiagBag{}
	files := make([]*ast.File, 0, len(relPaths))
	for _, relPath := range relPaths {
		full := filepath.Join("..", "..", relPath)
		data, err := os.ReadFile(full)
		if err != nil {
			t.Fatalf("read %s: %v", full, err)
		}
		src := string(data)
		fid := sm.AddFile(relPath, src)
		f := parser.Parse(fid, src, diags)
		files = append(files, f)
	}
	if diags.HasErrors() {
		t.Fatalf("unexpected parse error(s):\n%s", span.RenderAll(sm, diags))
	}
	prog := CheckFiles(files, diags)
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

	// Verify auto-packed Flags bitstruct (MSB -> LSB).
	flags := prog.BitStructs["Flags"]
	if flags == nil || flags.Width != 8 {
		t.Fatalf("expected valid 8-bit Flags bitstruct")
	}
	if flags.Fields["z"].MSB != 7 || flags.Fields["z"].LSB != 7 {
		t.Errorf("Flags.z = [%d:%d], want [7:7]", flags.Fields["z"].MSB, flags.Fields["z"].LSB)
	}
	if flags.Fields["c"].MSB != 4 || flags.Fields["c"].LSB != 4 {
		t.Errorf("Flags.c = [%d:%d], want [4:4]", flags.Fields["c"].MSB, flags.Fields["c"].LSB)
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

	// Verify PatPlan attached to switch expressions in step_one__CpuBus and get_reg8__CpuBus.
	findSwitch := func(blk *Block) *SwitchExpr {
		if se, ok := blk.TailExpr.(*SwitchExpr); ok {
			return se
		}
		for _, st := range blk.Stmts {
			if es, ok := st.(*ExprStmt); ok {
				if se, ok := es.Expr.(*SwitchExpr); ok {
					return se
				}
			}
		}
		return nil
	}

	stepFn := prog.LookupFunc("Sm83__step_one__CpuBus")
	se := findSwitch(stepFn.Body)
	if se == nil {
		t.Fatal("did not find switch expression in Sm83__step_one__CpuBus")
	}
	if se.PatPlan == nil || se.PatPlan.Kind != pat.PlanDenseTable || len(se.PatPlan.Table) != 256 {
		t.Fatalf("expected 256-entry dense table for op switch, got %+v", se.PatPlan)
	}
	if se.PatPlan.Table[0x76] != 1 {
		t.Errorf("Table[0x76] = %d, want 1", se.PatPlan.Table[0x76])
	}
	if se.PatPlan.Table[0x41] != 4 {
		t.Errorf("Table[0x41] = %d, want 4", se.PatPlan.Table[0x41])
	}

	getRegFn := prog.LookupFunc("Sm83__get_reg8__CpuBus")
	gse := findSwitch(getRegFn.Body)
	if gse == nil || gse.PatPlan == nil || len(gse.PatPlan.Table) != 8 {
		t.Fatalf("expected 8-entry dense table for get_reg8 switch, got %+v", gse)
	}

	// Verify view auto-projection recorded on run_instruction -> step_one call.
	runFn := prog.LookupFunc("run_instruction")
	if runFn == nil {
		t.Fatal("missing run_instruction")
	}
	call := runFn.Body.TailExpr.(*CallExpr)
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

	// Verify flutter export flags and Copy/SizeOf properties.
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
	if !TupleType([]*Type{IntType(8, false), ViewType("CpuBus")}).IsSecondClass() {
		t.Error("expected tuple containing view to be second-class")
	}
	if !OptionType(SliceType(IntType(8, false), false)).IsSecondClass() {
		t.Error("expected option containing slice to be second-class")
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
	if mainFn == nil || mainFn.CC != "c" {
		t.Errorf("expected main with CC=c")
	}
}

func TestCheckMiniPSPExample(t *testing.T) {
	prog, diags, sm := checkFiles(t, "examples/mini_psp/cpu.slc", "examples/mini_psp/vfpu.slc")
	if diags.HasErrors() {
		t.Fatalf("expected 0 errors for mini_psp, got:\n%s", span.RenderAll(sm, diags))
	}
	if prog.Consts["RAM_AT"] == nil || prog.Consts["VCST_BITS"] == nil {
		t.Fatalf("expected RAM_AT and VCST_BITS constants")
	}
	for _, mname := range []string{"mul_u32", "read_reg", "exec", "vcst_sum", "vfpu_sqrt_bits", "read_or_default"} {
		if prog.LookupMethod("Allegrex", mname) == nil {
			t.Errorf("expected split impl method Allegrex.%s", mname)
		}
	}
	mi := prog.BitStructs["MipsInsn"]
	if mi == nil || mi.Width != 32 {
		t.Fatalf("expected 32-bit MipsInsn")
	}
	if mi.Fields["op"].MSB != 31 || mi.Fields["op"].LSB != 26 {
		t.Errorf("MipsInsn.op = [%d:%d], want [31:26]", mi.Fields["op"].MSB, mi.Fields["op"].LSB)
	}
	if mi.Fields["fn"].MSB != 5 || mi.Fields["fn"].LSB != 0 {
		t.Errorf("MipsInsn.fn = [%d:%d], want [5:0]", mi.Fields["fn"].MSB, mi.Fields["fn"].LSB)
	}
}

func TestCheckMiniLangExample(t *testing.T) {
	prog, diags, sm := checkFiles(t,
		"examples/mini_lang/ast.slc",
		"examples/mini_lang/lexer.slc",
		"examples/mini_lang/main.slc",
	)
	if diags.HasErrors() {
		t.Fatalf("expected 0 errors for mini_lang, got:\n%s", span.RenderAll(sm, diags))
	}
	exprEnum := prog.Enums["Expr"]
	if exprEnum == nil || !exprEnum.HasPayloads {
		t.Fatalf("expected tagged enum Expr with payloads")
	}
	if !prog.NeedsDrop(EnumType("Expr")) {
		t.Errorf("expected Expr (contains String) to need drop")
	}
	if prog.IsCopy(EnumType("Expr")) {
		t.Errorf("expected Expr to be non-Copy")
	}
	if !prog.NeedsDrop(StructType("Arena")) {
		t.Errorf("expected Arena (contains List[Expr]) to need drop")
	}
	if prog.NeedsDrop(StrType()) {
		t.Errorf("expected Str to not need drop")
	}
	if !prog.IsCopy(StrType()) {
		t.Errorf("expected Str to be Copy")
	}
	if !prog.NeedsDrop(StringType()) {
		t.Errorf("expected String to need drop")
	}
	if prog.IsCopy(StringType()) {
		t.Errorf("expected String to be non-Copy")
	}
	for _, mname := range []string{"add", "eval", "emit_c"} {
		if prog.LookupMethod("Arena", mname) == nil {
			t.Errorf("expected Arena.%s", mname)
		}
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
			var call *CallExpr
			if c, ok := mainFn.Body.TailExpr.(*CallExpr); ok {
				call = c
			} else if len(mainFn.Body.Stmts) >= 2 {
				call = mainFn.Body.Stmts[1].(*ExprStmt).Expr.(*CallExpr)
			}
			if call == nil || len(call.IsViewProjection) != 1 || !call.IsViewProjection[0] || call.ViewNames[0] != "CpuBus" {
				t.Errorf("e0302: expected CpuBus view projection metadata, got %+v", call)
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

func TestPackageMismatch(t *testing.T) {
	sm := span.NewSourceMap()
	diags := &span.DiagBag{}
	f1 := parser.Parse(sm.AddFile("a.slc", "package foo\npub fn a() {}"), "package foo\npub fn a() {}", diags)
	f2 := parser.Parse(sm.AddFile("b.slc", "package bar\npub fn b() {}"), "package bar\npub fn b() {}", diags)
	CheckFiles([]*ast.File{f1, f2}, diags)
	if !hasDiagCode(diags, "E0201") {
		t.Errorf("expected E0201 for package mismatch, got %+v", diags.Items)
	}
}

func TestBitStructValidation(t *testing.T) {
	// Gap -> E0205
	_, diags := checkSource(t, "gap.slc", `
package test
bitstruct BadGap : u8 {
    hi u4 [7:4]
    lo u3 [2:0]
}
`)
	if !hasDiagCode(diags, "E0205") {
		t.Errorf("expected E0205 for bitstruct gap, got %+v", diags.Items)
	}

	// Overlap -> E0205
	_, diags = checkSource(t, "overlap.slc", `
package test
bitstruct BadOverlap : u8 {
    a u5 [7:3]
    b u4 [3:0]
}
`)
	if !hasDiagCode(diags, "E0205") {
		t.Errorf("expected E0205 for bitstruct overlap, got %+v", diags.Items)
	}

	// Auto-pack overflow -> E0205
	_, diags = checkSource(t, "auto_over.slc", `
package test
bitstruct BadAuto : u8 {
    a u5
    b u4
}
`)
	if !hasDiagCode(diags, "E0205") {
		t.Errorf("expected E0205 for auto-pack overflow, got %+v", diags.Items)
	}

	// Empty literal + omitting fixed field + .raw access
	prog, diags := checkSource(t, "valid_bs.slc", `
package test
bitstruct Flags : u8 {
    z u1
    n u1
    h u1
    c u1
    _ u4 = 0
}
pub fn make_flags() u8 {
    let f = Flags{z: 1, n: 0, h: 1, c: 0}
    let e = Flags{}
    return f.raw | e.raw
}
`)
	if diags.HasErrors() {
		t.Errorf("expected 0 errors for valid bitstruct literals, got %+v", diags.Items)
	}
	if prog.BitStructs["Flags"] == nil || prog.BitStructs["Flags"].Width != 8 {
		t.Errorf("expected valid 8-bit Flags bitstruct")
	}
}

func TestViewAndFieldMethodCollision(t *testing.T) {
	// Missing field -> E0206
	_, diags := checkSource(t, "missing.slc", `
package test
struct S { a u8 }
view V of S { nope }
`)
	if !hasDiagCode(diags, "E0206") {
		t.Errorf("expected E0206 for missing view field, got %+v", diags.Items)
	}

	// Duplicate field -> E0206
	_, diags = checkSource(t, "dup.slc", `
package test
struct S { a u8 }
view V of S { a, mut a }
`)
	if !hasDiagCode(diags, "E0206") {
		t.Errorf("expected E0206 for duplicate view field, got %+v", diags.Items)
	}

	// Non-struct target -> E0206
	_, diags = checkSource(t, "badtarget.slc", `
package test
view V of u32 { a }
`)
	if !hasDiagCode(diags, "E0206") {
		t.Errorf("expected E0206 for non-struct view target, got %+v", diags.Items)
	}

	// Read-only field exposing sub-view with mut field -> E0206
	_, diags = checkSource(t, "subview_mut.slc", `
package test
struct Inner { x u8 }
struct Outer { inner Inner }
view InnerMut of Inner { mut x }
view OuterRo of Outer { inner as InnerMut }
`)
	if !hasDiagCode(diags, "E0206") {
		t.Errorf("expected E0206 when read-only view exposes mut sub-view, got %+v", diags.Items)
	}

	// Field vs 0-arg method collision -> E0201
	_, diags = checkSource(t, "collision.slc", `
package test
struct S { val u8 }
impl S {
    fn val() u8 = self.val
}
`)
	if !hasDiagCode(diags, "E0201") {
		t.Errorf("expected E0201 for field vs 0-arg method collision, got %+v", diags.Items)
	}

	// Bitstruct `.raw` vs 0-arg method collision -> E0201
	_, diags = checkSource(t, "bs_collision.slc", `
package test
bitstruct B : u8 { hi u4, lo u4 }
impl B {
    fn raw() u8 = 0
}
`)
	if !hasDiagCode(diags, "E0201") {
		t.Errorf("expected E0201 for bitstruct .raw vs 0-arg method collision, got %+v", diags.Items)
	}

	// View field vs 0-arg method collision -> E0201
	_, diags = checkSource(t, "view_collision.slc", `
package test
struct S { a u8 }
view V of S { a }
impl V {
    fn a() u8 = 0
}
`)
	if !hasDiagCode(diags, "E0201") {
		t.Errorf("expected E0201 for view field vs 0-arg method collision, got %+v", diags.Items)
	}
}

func TestStrictIntegersEndianPtrAndRemovedBitSlice(t *testing.T) {
	// Implicit u8 -> u16 forbidden -> E0201
	_, diags := checkSource(t, "implicit.slc", `
package test
pub fn f(x u8) u16 = x
`)
	if !hasDiagCode(diags, "E0201") {
		t.Errorf("expected E0201 for implicit u8->u16 conversion, got %+v", diags.Items)
	}

	// Direct arithmetic on u16be forbidden -> E0201
	_, diags = checkSource(t, "endian_arith.slc", `
package test
pub fn f(a u16be, b u16be) u16be = a + b
`)
	if !hasDiagCode(diags, "E0201") {
		t.Errorf("expected E0201 for direct arithmetic on u16be, got %+v", diags.Items)
	}

	// Removed integer bit-slice and bit-index -> E0201
	_, diags = checkSource(t, "bitslice.slc", `
package test
pub fn f(x u16) u8 = x[15..<8]
`)
	if !hasDiagCode(diags, "E0201") {
		t.Errorf("expected E0201 for removed integer bit-slice, got %+v", diags.Items)
	}
	_, diags = checkSource(t, "bitidx.slc", `
package test
pub fn f(x u16) bool = x[3]
`)
	if !hasDiagCode(diags, "E0201") {
		t.Errorf("expected E0201 for removed integer bit-index, got %+v", diags.Items)
	}

	// ptr.field suggests ->
	_, diags = checkSource(t, "ptrdot.slc", `
package test
struct Box { x u8 }
pub fn f(p *const Box) u8 = p.x
`)
	d, ok := findDiag(diags, "E0201")
	if !ok || !strings.Contains(d.Message, "->") {
		t.Errorf("expected E0201 suggesting -> for ptr.field, got %+v", diags.Items)
	}

	// Valid conversions (prefix, postfix, bitcast, float, endian) + &f fn pointer
	prog, diags := checkSource(t, "conv_ok.slc", `
package test
fn helper(v u16) u16 = v
pub fn f(v u16) u16 {
    let be = u16be.from(v)
    let be2 = u16be(v)
    let nat = be.native
    let wide = nat.u32
    let s = nat.i8.i16
    let fp = s.f32
    let _back = i16(fp)
    let _cb = &helper
    assert_eq(wide.u64, be2.native.u64)
    assert_eq(bitcast(u16, s).u64, 0)
    return nat
}
`)
	if diags.HasErrors() {
		t.Errorf("expected 0 errors for valid conversions & fn ref, got %+v", diags.Items)
	}
	fn := prog.LookupFunc("f")
	foundFnRef := false
	for _, st := range fn.Body.Stmts {
		if ls, ok := st.(*LetStmt); ok && ls.Name == "_cb" {
			if fr, ok := ls.Init.(*FnRefExpr); ok && fr.Type.Kind == TypeFn {
				foundFnRef = true
			}
		}
	}
	if !foundFnRef {
		t.Errorf("expected _cb to be FnRefExpr with TypeFn")
	}
}

func TestV02BuiltinsCascadeAndTaglessSwitch(t *testing.T) {
	prog, diags := checkSource(t, "v02.slc", `
package test
struct Regs { a u8, b u8 }

pub fn builtins(a u8, b u8) u16 {
    let add = alu.add(a, b, 0)
    let sub = alu.sub(add.val, 1, add.c)
    let hc = bits.carry_at(3, a, b, sub.c)
    let ext = bits.extract(bits.concat(add.val, sub.val), 15, 8)
    let r = bits.rol(ext, 1)
    let _ = bits.ror(r, 1)
    let _ = r.rcl(hc)
    let _ = r.rcr(0)
    let _ = r.clz
    let _ = r.popcnt
    let _ = r.rev
    let sa = sat_add(a, b)
    let _ = sa.sat_sub(1)
    return bits.concat(add.val, r)
}

pub fn cascade_rval() Regs {
    return Regs{a: 1, b: 2} ..a = 3 ..b += 4
}

pub fn cascade_bad(r Regs) {
    r ..a = 9
}

pub fn tagless_ok(x i32) u32 =
    if {
    case x < 0: 0
    case x == 0: 1
    else: 2
    }

pub fn tagless_missing_default(x i32) u32 =
    if {
    case x < 0: 0
    case x >= 0: 1
    }
`)
	if !hasDiagCode(diags, "E0201") {
		t.Errorf("expected E0201 for cascade mutating immutable let param, got %+v", diags.Items)
	}
	if !hasDiagCode(diags, "E0410") {
		t.Errorf("expected E0410 for tagless switch in value pos without default, got %+v", diags.Items)
	}
	if prog.Structs["AluFlags_u8"] == nil {
		t.Errorf("expected AluFlags_u8 materialized")
	}
}

func TestV03GenericsCollectionsOptionalsAndLoops(t *testing.T) {
	prog, diags := checkSource(t, "v03.slc", `
package test

struct Box[T] {
    val T
}

impl Box[T] {
    fn make(move v T) Box[T] = Box{val: move v}
    fn get() T = self.val
}

fn swap[T](mut a T, mut b T) {
    let tmp = a
    a = b
    b = tmp
}

pub fn demo() {
    var b = Box[u32].make(move 42)
    b.get.u64.assert_eq(42)

    var x u32 = 1
    var y u32 = 2
    swap(mut x, mut y)

    var list = List[u32].with_cap(4)
    list.push(10)
    list.push(20)
    assert_eq(list.len.u64, 2)
    assert_true(!list.is_empty)
    let _s = list.as_slice
    let _p = list.pop()
    list[0] = 30
    list.clear()

    var m = Map[Str, u64].new
    m.set("k", 99)
    assert_true(m.has("k"))
    let _v = m.get("k")
    let _r = m.remove("k")
    assert_eq(m.len.u64, 0)
    m.clear()

    var s = "hello".to_string
    assert_true(s == "hello")
    assert_true("hello" != s.clone)
    assert_true(s.eq("hello"))
    assert_true(s.eq_str("hello"))
    let _c = s.cstr
    let _bs = s.as_bytes
    s.push_i64(-5)
    s.push_hex(0xAB)

    for i in 0..=3 {
        let _ = i
    }
    for idx, elem in list {
        let _ = (idx, elem)
    }
    for var k u32 = 0; k < 3; k += 1 {
        let _ = k
    }

    let o u32 | None = none
    assert_true(o == none)
    assert_true(!(o != none))
    let t = (1, 2)
    let _ = t.0
    let _ = t.1
    let (a, c) = t
    let _ = a + c

    let f f64 = 4.0
    let _ = math.sqrt(f).floor.ceil.trunc.round
    assert_true(!f.is_nan && !f.is_inf)
}
`)
	if diags.HasErrors() {
		t.Fatalf("expected 0 errors for v03 demo, got %+v", diags.Items)
	}
	if prog.Structs["Box__u32"] == nil {
		t.Errorf("expected monomorphized struct Box__u32")
	}
	if prog.LookupFunc("Box__u32__make") == nil || prog.LookupFunc("Box__u32__get") == nil {
		t.Errorf("expected monomorphized Box__u32 methods")
	}
	if prog.LookupFunc("swap__u32") == nil {
		t.Errorf("expected monomorphized generic function swap__u32")
	}
}

func TestV03InvalidMapKeyAndExhaustiveChecks(t *testing.T) {
	// Invalid Map key type -> E0201
	_, diags := checkSource(t, "badmap.slc", `
package test
pub fn f() {
    var m = Map[bool, u32].new
}
`)
	if !hasDiagCode(diags, "E0201") {
		t.Errorf("expected E0201 for invalid Map key type bool, got %+v", diags.Items)
	}

	// Non-exhaustive optional switch -> E0410
	_, diags = checkSource(t, "opt_miss.slc", `
package test
pub fn f(o u32 | None) u32 =
    if o {
    case v u32: v
    }
`)
	if !hasDiagCode(diags, "E0410") {
		t.Errorf("expected E0410 for non-exhaustive optional switch, got %+v", diags.Items)
	}

	// A pattern list cannot bind: the name has no value when another pattern matches.
	for _, arm := range []string{"case v u32, none: 1", "case none, v u32: 1"} {
		_, diags = checkSource(t, "multi_bind.slc", "package test\npub fn f(o u32 | None) u32 { if o { "+arm+" } }\n")
		if !hasDiagCode(diags, "E0201") {
			t.Errorf("%s: expected E0201 for a binding in a pattern list, got %+v", arm, diags.Items)
		}
	}

	// A union compares only with `none`.
	_, diags = checkSource(t, "union_eq.slc", "package test\npub fn f(a u32 | None, b u32 | None) bool = a == b\n")
	if !hasDiagCode(diags, "E0201") {
		t.Errorf("expected E0201 for comparing two unions, got %+v", diags.Items)
	}

	// Non-exhaustive tagged enum switch -> E0410
	_, diags = checkSource(t, "enum_miss.slc", `
package test
enum E { A(u8), B }
pub fn f(e E) u8 =
    if e {
    case E.A(v): v
    }
`)
	if !hasDiagCode(diags, "E0410") {
		t.Errorf("expected E0410 for non-exhaustive enum switch, got %+v", diags.Items)
	}

	// Tagged enum payload arity mismatch -> E0201
	_, diags = checkSource(t, "enum_arity.slc", `
package test
enum E { A(u8, u8), B }
pub fn f() E = E.A(1)
`)
	if !hasDiagCode(diags, "E0201") {
		t.Errorf("expected E0201 for enum payload arity mismatch, got %+v", diags.Items)
	}

	// Move constant -> E0201
	_, diags = checkSource(t, "move_const.slc", `
package test
const X u32 = 1
pub fn f() u32 = move X
`)
	if !hasDiagCode(diags, "E0201") {
		t.Errorf("expected E0201 for moving constant, got %+v", diags.Items)
	}

	// Cascade mutating *const pointer or read-only view field -> E0201
	_, diags = checkSource(t, "cascade_ro.slc", `
package test
struct S { x u8, arr [4]u8 }
view V of S { x }
pub fn bad_ptr(p *const S) {
    unsafe { p->arr ..[0] = 1 }
}
pub fn bad_view(v V) {
    v ..x = 1
}
`)
	if diags.ErrorCount() < 2 || !hasDiagCode(diags, "E0201") {
		t.Errorf("expected >=2 E0201 for mutating *const and read-only view in cascade, got %+v", diags.Items)
	}

	// Attrs & NeedsDrop/IsCopy cycle guard
	prog, diags := checkSource(t, "attrs_drop.slc", `
package test
@repr(c)
@state
@noncopy
struct State { x u8 }

struct Node {
    next Own[Node]
}

@export("C")
@cc(interp)
pub fn entry(s State) u8 = s.x
`)
	if diags.HasErrors() {
		t.Fatalf("expected 0 errors for attrs_drop, got %+v", diags.Items)
	}
	st := prog.Structs["State"]
	if !st.IsReprC || !st.IsState || !st.IsNonCopy {
		t.Errorf("unexpected State attrs: %+v", st)
	}
	if prog.IsCopy(StructType("State")) {
		t.Errorf("expected @noncopy State to be non-Copy")
	}
	if !prog.NeedsDrop(StructType("Node")) {
		t.Errorf("expected recursive Node with Own[Node] to need drop")
	}
	en := prog.LookupFunc("entry")
	if !en.IsExportC || en.CC != "interp" {
		t.Errorf("unexpected entry attrs: exportC=%v cc=%q", en.IsExportC, en.CC)
	}
}

func TestEnumAndRangeMatch(t *testing.T) {
	_, diags := checkSource(t, "enum_ok.slc", `
package test
enum Mode { A = 0, B = 1 }
pub fn f(m Mode) u32 =
    if m {
    case Mode.A: 1
    case Mode.B: 2
    }
`)
	if diags.HasErrors() {
		t.Errorf("expected 0 errors for exhaustive enum switch, got %+v", diags.Items)
	}

	_, diags = checkSource(t, "range_ok.slc", `
package test
pub fn f(x u8) u32 =
    if x {
    case 0x00..=0x7F: 1
    case 0x80..=0xFF: 2
    }
`)
	if diags.HasErrors() {
		t.Errorf("expected 0 errors for exhaustive u8 range switch, got %+v", diags.Items)
	}
}

func TestMilestoneAFeatures(t *testing.T) {
	t.Run("shift_assign_inline_const_array_offset_of_ok", func(t *testing.T) {
		prog, diags := checkSource(t, "ma_ok.slc", `package test
const BASE usize = 4
const SIZE usize = BASE * 2

@repr(c)
struct Buf {
    head u32
    data [SIZE]u32
}

@inline
fn helper1(mut x u32) u32 {
    x <<= 2
    x >>= 1
    x
}

@inline(always)
fn helper2(x u32) u32 = x + 1

@inline(never)
fn helper3(x u32) u32 = x + 2

pub fn run(mut x u32) usize {
    let shift u8 = 3
    x <<= shift
    x >>= shift
    let _ = helper1(mut x) + helper2(x) + helper3(x)
    var b = Buf{head: 0, data: [0, 0, 0, 0, 0, 0, 0, 0]}
    let _ = b.data[0]
    offset_of(Buf, data)
}
`)
		if diags.HasErrors() {
			t.Fatalf("expected 0 errors, got %+v", diags.Items)
		}
		if prog.LookupFunc("helper1").InlineMode != "always" ||
			prog.LookupFunc("helper2").InlineMode != "always" ||
			prog.LookupFunc("helper3").InlineMode != "never" {
			t.Fatalf("unexpected InlineMode values")
		}
		if got := prog.Structs["Buf"].Fields["data"].Type.Len; got != 8 {
			t.Fatalf("Buf.data len = %d, want 8", got)
		}
	})

	t.Run("forward_const_array_len_ok", func(t *testing.T) {
		prog, diags := checkSource(t, "fwd_const.slc", `package test
struct Box { items [M]u32 }
const M usize = N + 1
const N usize = 3
`)
		if diags.HasErrors() {
			t.Fatalf("expected 0 errors, got %+v", diags.Items)
		}
		if got := prog.Structs["Box"].Fields["items"].Type.Len; got != 4 {
			t.Fatalf("Box.items len = %d, want 4", got)
		}
	})

	t.Run("const_oob_array_and_slice", func(t *testing.T) {
		badCases := []struct {
			name string
			src  string
		}{
			{"index_oob", "package t\npub fn f() u32 { let a [4]u32 = [1, 2, 3, 4]; a[4] }\n"},
			{"index_const_oob", "package t\nconst IDX usize = 9\npub fn f() u32 { let a [4]u32 = [1, 2, 3, 4]; a[IDX] }\n"},
			{"slice_hi_oob", "package t\npub fn f() []u32 { let a [4]u32 = [1, 2, 3, 4]; a[2..<9] }\n"},
			{"slice_lo_gt_hi", "package t\npub fn f() []u32 { let a [4]u32 = [1, 2, 3, 4]; a[3..<1] }\n"},
			{"dynamic_ok_check", "package t\npub fn f() u32 { let a [4]u32 = [1, 2, 3, 4]; let i usize = 4; a[i] }\n"},
		}
		for _, tc := range badCases {
			_, d := checkSource(t, tc.name+".slc", tc.src)
			if tc.name == "dynamic_ok_check" {
				if d.HasErrors() {
					t.Errorf("%s: dynamic index should compile cleanly, got %+v", tc.name, d.Items)
				}
			} else if !hasDiagCode(d, "E0201") {
				t.Errorf("%s: expected E0201, got %+v", tc.name, d.Items)
			}
		}
	})

	t.Run("unknown_attr_and_bad_inline", func(t *testing.T) {
		badAttrs := []struct {
			name string
			src  string
		}{
			{"struct_nonsense", "package t\n@nonsense\nstruct S { x u32 }\n"},
			{"fn_nonsense", "package t\n@nonsense\npub fn f() {}\n"},
			{"enum_nonsense", "package t\n@nonsense\nenum E { A = 0 }\n"},
			{"inline_bogus", "package t\n@inline(bogus)\npub fn f() {}\n"},
			{"offset_of_bad_field", "package t\nstruct S { x u32 }\npub fn f() usize = offset_of(S, nope)\n"},
			{"offset_of_non_struct", "package t\npub fn f() usize = offset_of(u32, x)\n"},
		}
		for _, tc := range badAttrs {
			_, d := checkSource(t, tc.name+".slc", tc.src)
			if !hasDiagCode(d, "E0201") {
				t.Errorf("%s: expected E0201, got %+v", tc.name, d.Items)
			}
		}
		// `@attr` on `const` is already rejected during parsing with E0101.
		pDiags := &span.DiagBag{}
		_ = parser.Parse(span.FileID(1), "package t\n@nonsense\nconst C u32 = 1\n", pDiags)
		if !hasDiagCode(pDiags, "E0101") {
			t.Errorf("const_nonsense: expected E0101, got %+v", pDiags.Items)
		}
	})
}

func TestSimdB1Typechecking(t *testing.T) {
	okSrc := `package simdok
pub fn f(a f32, b f32, c f32, d f32) f32 {
    var v = f32x4(a, b, c, d)
    v[1] = 2.0
    v[2] += 1.0
    let m = v.ge(f32x4.splat(1.0))
    let chosen = m.select(v, f32x4.splat(0.0)).clamp(f32x4.splat(-1.0), f32x4.splat(10.0)).abs
    let _ = m.any
    let _ = m.all
    let _ = m.bitmask
    let iv = chosen.to_i32x4
    let _p = iv.pack_u16_sat(iv)
    let _w = iv.widen_lo
    let _fd = f64x2(1.0, 2.0)
    chosen[0]
}
`
	if _, d := checkSource(t, "simd_b1_ok.slc", okSrc); d.HasErrors() {
		t.Fatalf("expected 0 errors, got %+v", d.Items)
	}

	badCases := []struct {
		name string
		src  string
	}{
		{"wrong_ctor_arity", "package t\npub fn f() f32x4 = f32x4(1.0)\n"},
		{"non_const_lane", "package t\npub fn f(v f32x4, i usize) f32 = v[i]\n"},
		{"oob_lane", "package t\npub fn f(v f32x4) f32 = v[4]\n"},
		{"select_width_mismatch", "package t\npub fn f(m i32x4, a f64x2, b f64x2) f64x2 = m.select(a, b)\n"},
		{"convert_lane_mismatch", "package t\npub fn f(v i32x4) f64x2 = v.to_f64x2\n"},
		{"abs_unsigned", "package t\npub fn f(v u32x4) u32x4 = v.abs\n"},
	}
	for _, tc := range badCases {
		t.Run(tc.name, func(t *testing.T) {
			_, d := checkSource(t, tc.name+".slc", tc.src)
			if !hasDiagCode(d, "E0201") {
				t.Fatalf("%s: expected E0201, got %+v", tc.name, d.Items)
			}
		})
	}
}

func TestUnionAndFlowNarrowing(t *testing.T) {
	// Verify canonicalization, flattening, commutativity, and ?T == T | None identity.
	tOpt := OptionType(IntType(32, false))
	tUnion := UnionType(NoneType(), IntType(32, false))
	if !tOpt.Equal(tUnion) {
		t.Fatalf("expected ?u32 == None | u32, got %s vs %s", tOpt.String(), tUnion.String())
	}
	if got := tOpt.String(); got != "u32 | None" {
		t.Fatalf("expected canonical string `u32 | None`, got %q", got)
	}
	tFlat := UnionType(OptionType(IntType(32, false)), StructType("IoErr"))
	if len(tFlat.Members) != 3 || tFlat.Members[2].Kind != TypeNone {
		t.Fatalf("expected flattened 3-member union with None last, got %s", tFlat.String())
	}

	okSrc := `package t
struct IoErr { code u32 }
struct ParseErr { line u32 }
struct Counter { n u32 }

impl Counter {
    mut fn bump() {
        self.n += 1
    }
}

fn take_u32(v u32) u32 = v
fn take_union(v u32 | IoErr) u32 = 0
fn take_opt(v u32 | None) u32 = v ?? 0

fn accept_commuted(x IoErr | u32) u32 = take_union(x)
fn accept_flat(x u32 | None | IoErr) u32 | IoErr | None = x

fn flow_tests(x u32 | IoErr | ParseErr | None, y u32 | None, c_opt Counter | None) u32 {
    // ?? on 3+ member union containing None
    let _no_none = x ?? IoErr{code: 0}
    // Chained narrowing via guard clauses, is, !, &&, ||
    if x == none {
        return 0
    }
    if x is IoErr || x is ParseErr {
        let _e IoErr | ParseErr = x
        return 1
    }
    // x is now u32
    let v = take_u32(x)

    // && narrowing
    if y != none && y > 0 {
        let _z u32 = y
    }

    // mut method on narrowed struct
    var mc = c_opt
    if mc != none {
        mc.bump()
    }

    // Reassignment invalidation (x = x + 1, then x = none)
    var r u32 | None = 10
    if r != none {
        r = r + 1
    }
    var r2 u32 | None = 5
    if r2 != none {
        r2 = none
    }
    let _ = take_opt(r2)

    // Loop pre-invalidation
    var lp u32 | None = 1
    if lp != none {
        var i u32 = 0
        for i < 2 {
            lp = none
            i += 1
        }
    }

    // x is still narrowed to u32
    v
}

fn switch_remainder(x u32 | IoErr | ParseErr) u32 {
    if x {
    case IoErr: x.code
    else:
        if x is ParseErr {
            x.line
        } else {
            x
        }
    }
}

fn switch_shadow(x u32 | IoErr) u32 {
    if x {
    case v u32: v
    case e IoErr: e.code
    }
}
`
	if _, d := checkSource(t, "union_ok.slc", okSrc); d.HasErrors() {
		t.Fatalf("expected 0 errors, got: %+v", d.Items)
	}

	badCases := []struct {
		name string
		code string
		src  string
	}{
		{"dup_member", "E0201", "package t\nfn f(x u32 | u32) {}\n"},
		{"void_member", "E0201", "package t\nfn f(x u32 | void) {}\n"},
		{"void_opt", "E0201", "package t\nfn f(x void | None) {}\n"},
		{"lit_ambiguous", "E0201", "package t\nfn f() u32 | u64 = 1\n"},
		{"no_implicit_widen", "E0201", "package t\nstruct A { x u32 }\nstruct B { x u32 }\nstruct C { x u32 }\nfn f(x A | B) A | B | C = x\n"},
		{"is_non_union", "E0201", "package t\nfn f(x u32) bool = x is u32\n"},
		{"is_non_member", "E0201", "package t\nfn f(x u32 | None) bool = x is i32\n"},
		{"switch_non_exhaustive", "E0410", "package t\nstruct A { x u32 }\nfn f(x u32 | A) u32 {\n    if x {\n    case u32: x\n    }\n}\n"},
		{"switch_unreachable", "E0409", "package t\nstruct A { x u32 }\nfn f(x u32 | A) u32 {\n    if x {\n    case u32: x\n    case u32: 1\n    case A: x.x\n    }\n}\n"},
	}
	for _, tc := range badCases {
		t.Run(tc.name, func(t *testing.T) {
			_, d := checkSource(t, tc.name+".slc", tc.src)
			if !hasDiagCode(d, tc.code) {
				t.Fatalf("%s: expected %s, got %+v", tc.name, tc.code, d.Items)
			}
		})
	}
}

func TestGenericStructLitExpectedAndGenericFnAddr(t *testing.T) {
	okSrc := `package t
struct Ring[T, N usize] {
    items [N]T
}
fn main() {
    let r Ring[u32, 2] = Ring{items: [1, 2]}
    r.items[0].u64.assert_eq(1)
}
`
	if _, d := checkSource(t, "gen_lit_ok.slc", okSrc); d.HasErrors() {
		t.Fatalf("expected 0 errors, got: %+v", d.Items)
	}

	badSrc := `package t
fn id[T](x T) T = x
fn main() {
    let f fn(u32) u32 = &id
    let _ = f(1)
}
`
	_, d := checkSource(t, "gen_fn_addr.slc", badSrc)
	if len(d.Items) != 1 || d.Items[0].Code != "E0201" || !strings.Contains(d.Items[0].Message, "generic function") {
		t.Fatalf("expected single generic function address E0201, got: %+v", d.Items)
	}
}

func TestImplicitSelfShadowingWarning(t *testing.T) {
	src := `package test
struct Cpu {
    pc u32
}
impl Cpu {
    mut fn set_pc(pc u32) {
        self.pc = pc
    }
    fn read_local() u32 {
        let pc u32 = 5
        pc + self.pc
    }
}
`
	_, diags := checkSource(t, "shadow.slc", src)
	if diags.HasErrors() {
		t.Fatalf("unexpected errors: %+v", diags.Items)
	}
	warns := 0
	for _, d := range diags.Items {
		if d.Severity == span.SeverityWarning && d.Code == "W0201" {
			warns++
		}
	}
	if warns != 2 {
		t.Fatalf("expected 2 W0201 shadowing warnings, got %d: %+v", warns, diags.Items)
	}
}
