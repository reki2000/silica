package codegen

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"silica/internal/bindgen"
	"silica/internal/hir"
	"silica/internal/parser"
	"silica/internal/pat"
	"silica/internal/span"
)

func parseAndCheckFile(t *testing.T, relPath string) *hir.Program {
	t.Helper()
	full := filepath.Join("..", "..", relPath)
	data, err := os.ReadFile(full)
	if err != nil {
		t.Fatalf("read %s: %v", full, err)
	}
	return parseAndCheckSource(t, relPath, string(data))
}

func parseAndCheckSource(t *testing.T, name, src string) *hir.Program {
	t.Helper()
	sm := span.NewSourceMap()
	fid := sm.AddFile(name, src)
	diags := &span.DiagBag{}
	file := parser.Parse(fid, src, diags)
	if diags.HasErrors() {
		t.Fatalf("parse errors in %s:\n%s", name, span.RenderAll(sm, diags))
	}
	prog := hir.Check(file, diags)
	if diags.HasErrors() {
		t.Fatalf("typecheck errors in %s:\n%s", name, span.RenderAll(sm, diags))
	}
	return prog
}

func runBinary(t *testing.T, binPath string) string {
	t.Helper()
	cmd := exec.Command(binPath)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("running %s failed: %v\nstdout:\n%s\nstderr:\n%s", binPath, err, stdout.String(), stderr.String())
	}
	return strings.TrimSpace(stdout.String())
}

func TestSM83Execute(t *testing.T) {
	prog := parseAndCheckFile(t, "examples/sm83/sm83.slc")
	cSrc, err := EmitC23(prog)
	if err != nil {
		t.Fatalf("EmitC23 failed: %v", err)
	}

	binPath := filepath.Join(t.TempDir(), "sm83")
	if err := CompileC23(cSrc, BuildOptions{
		OutputPath: binPath,
		OptLevel:   "-O2",
		ExtraFlags: []string{"-Werror"},
	}); err != nil {
		t.Fatalf("CompileC23 failed: %v", err)
	}

	out := runBinary(t, binPath)
	if out != "0x10" {
		t.Fatalf("sm83 output = %q, want %q", out, "0x10")
	}
}

func TestSM83SharedAndExportModule(t *testing.T) {
	prog := parseAndCheckFile(t, "examples/sm83/sm83.slc")
	cSrc, err := EmitC23(prog)
	if err != nil {
		t.Fatalf("EmitC23 failed: %v", err)
	}

	soPath := filepath.Join(t.TempDir(), "libsm83.so")
	if err := CompileC23(cSrc, BuildOptions{
		OutputPath: soPath,
		Shared:     true,
		OptLevel:   "-O2",
		ExtraFlags: []string{"-Werror"},
	}); err != nil {
		t.Fatalf("CompileC23 shared failed: %v", err)
	}
	info, err := os.Stat(soPath)
	if err != nil || info.Size() == 0 {
		t.Fatalf("expected non-empty shared library at %s (err=%v)", soPath, err)
	}

	mod := ExtractExportModule(prog, "sm83")
	if mod.Name != "sm83" || mod.LibName != "sm83" {
		t.Fatalf("unexpected module identity: %+v", mod)
	}
	wantFuncs := map[string]bool{
		"gb_create":       false,
		"gb_destroy":      false,
		"gb_load_rom":     false,
		"gb_step":         false,
		"gb_get_a":        false,
		"gb_get_pc":       false,
		"gb_get_flags":    false,
		"gb_colorize_row": false,
	}
	if len(mod.Funcs) != len(wantFuncs) {
		t.Fatalf("got %d exports, want %d: %+v", len(mod.Funcs), len(wantFuncs), mod.Funcs)
	}
	for _, fn := range mod.Funcs {
		if _, ok := wantFuncs[fn.Name]; !ok {
			t.Errorf("unexpected exported func %q", fn.Name)
		}
		wantFuncs[fn.Name] = true
		if fn.Name == "gb_create" && (!fn.IsCreator || fn.ReturnType != "GameBoy*") {
			t.Errorf("gb_create metadata mismatch: %+v", fn)
		}
		if fn.Name == "gb_destroy" && (!fn.IsDestructor || len(fn.Params) != 1 || !fn.Params[0].IsOpaque) {
			t.Errorf("gb_destroy metadata mismatch: %+v", fn)
		}
	}
	for name, seen := range wantFuncs {
		if !seen {
			t.Errorf("missing exported func %q", name)
		}
	}

	if len(mod.Opaques) != 1 || mod.Opaques[0] != "GameBoy" {
		t.Errorf("Opaques = %v, want [GameBoy]", mod.Opaques)
	}

	header := bindgen.GenerateCHeader(mod)
	if !strings.Contains(header, "typedef struct GameBoy GameBoy;") || !strings.Contains(header, "gb_colorize_row(") {
		t.Errorf("generated C header missing expected declarations:\n%s", header)
	}
	dart := bindgen.GenerateDartFFI(mod)
	if !strings.Contains(dart, "gb_create") || !strings.Contains(dart, "GameBoy") {
		t.Errorf("generated Dart FFI missing expected bindings:\n%s", dart)
	}
}

func TestThreadedInterpreterExecuteAndMusttailAsm(t *testing.T) {
	prog := parseAndCheckFile(t, "examples/interp/threaded.slc")
	cSrc, err := EmitC23(prog)
	if err != nil {
		t.Fatalf("EmitC23 failed: %v", err)
	}

	tmp := t.TempDir()
	binPath := filepath.Join(tmp, "threaded")
	if err := CompileC23(cSrc, BuildOptions{
		OutputPath: binPath,
		OptLevel:   "-O2",
		ExtraFlags: []string{"-Werror"},
	}); err != nil {
		t.Fatalf("CompileC23 exec failed: %v", err)
	}
	out := runBinary(t, binPath)
	if out != "25" {
		t.Fatalf("threaded output = %q, want %q", out, "25")
	}

	asmPath := filepath.Join(tmp, "threaded.s")
	if err := CompileC23(cSrc, BuildOptions{
		OutputPath: asmPath,
		EmitAsm:    true,
		OptLevel:   "-O2",
		ExtraFlags: []string{"-Werror"},
	}); err != nil {
		t.Fatalf("CompileC23 asm failed: %v", err)
	}
	asmBytes, err := os.ReadFile(asmPath)
	if err != nil {
		t.Fatalf("read asm: %v", err)
	}
	asm := string(asmBytes)
	if !strings.Contains(asm, "# TAILCALL") && !strings.Contains(asm, "\tjmp\t") {
		t.Fatalf("expected TAILCALL or jmp in generated assembly:\n%s", asm)
	}
}

func TestLanguageFeaturesCodegenAndRun(t *testing.T) {
	src := `package features

bitstruct Status : u8 {
    en: u1 [7],
    mode: u3 [6:4],
    _: u4 [3:0] = 0,
}

bitstruct SignedBits : u8 {
    off: i4 [3:0],
    _: u4 [7:4] = 0,
}

pub fn main() {
    // 1. bitstruct fixed = 0 normalization and signed bitfield extraction
    var st = Status { en: 1, mode: 5 };
    assert_eq(st.raw.zx<u64>(), 0xD0);
    st.mode = 3;
    assert_eq(st.raw.zx<u64>(), 0xB0);
    assert_eq(st.en.zx<u64>(), 1);
    assert_eq(st.mode.zx<u64>(), 3);

    var sb = SignedBits { off: 0 - 3 };
    assert_eq(sb.raw.zx<u64>(), 0x0D);
    assert_eq(sb.off.sx<i64>().trunc<u64>(), 0xFFFFFFFFFFFFFFFD);

    // 2. endian u16be / u32le .from() and .native()
    let be16 = u16be.from(0x1234);
    assert_eq(be16.native().zx<u64>(), 0x1234);
    let le32 = u32le.from(0xDEADBEEF);
    assert_eq(le32.native().zx<u64>(), 0xDEADBEEF);
    let be32 = u32be.from(0x11223344);
    assert_eq(be32.native().zx<u64>(), 0x11223344);

    // 3. @alu_add half-carry & carry-out overflow (0x00 + 0xFF + 1 on u8)
    let z0: u8 = 0x00;
    let z1: u8 = 0xFF;
    let a1 = @alu_add(z0, z1, 1);
    assert_eq(a1.val.zx<u64>(), 0x00);
    assert_eq(a1.c.zx<u64>(), 1);
    assert_eq(a1.z.zx<u64>(), 1);
    assert_eq(a1.h.zx<u64>(), 1);
    assert_eq(a1.v.zx<u64>(), 0);

    // Ensure u8 typing explicitly for overflow flags
    let x0: u8 = 0x7F;
    let x1: u8 = 0x01;
    let a2 = @alu_add(x0, x1, 0);
    assert_eq(a2.val.zx<u64>(), 0x80);
    assert_eq(a2.c.zx<u64>(), 0);
    assert_eq(a2.h.zx<u64>(), 1);
    assert_eq(a2.v.zx<u64>(), 1);
    assert_eq(a2.n.zx<u64>(), 1);

    // @alu_sub borrow and half-borrow
    let s1 = @alu_sub(z0, z1, 1);
    assert_eq(s1.val.zx<u64>(), 0x00);
    assert_eq(s1.c.zx<u64>(), 1);
    assert_eq(s1.h.zx<u64>(), 1);
    assert_eq(s1.z.zx<u64>(), 1);

    let y0: u8 = 0x10;
    let y1: u8 = 0x01;
    let s2 = @alu_sub(y0, y1, 0);
    assert_eq(s2.val.zx<u64>(), 0x0F);
    assert_eq(s2.c.zx<u64>(), 0);
    assert_eq(s2.h.zx<u64>(), 1);
    assert_eq(s2.z.zx<u64>(), 0);

    // 4. @concat
    let hi: u8 = 0xAB;
    let lo: u8 = 0xCD;
    let w16 = @concat(hi, lo);
    assert_eq(w16.zx<u64>(), 0xABCD);
    let n1: u4 = 0xA;
    let n2: u4 = 0x5;
    let b8 = @concat(n1, n2);
    assert_eq(b8.zx<u64>(), 0xA5);

    // 5. vec<u8, 16> splat, load, store, bitwise ops, swizzle_dyn
    let lut_arr: [u8; 16] = [10, 20, 30, 40, 50, 60, 70, 80, 90, 100, 110, 120, 130, 140, 150, 160];
    let idx_arr: [u8; 16] = [3, 0, 15, 0x80, 1, 2, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13];
    let lut = vec<u8, 16>.load(lut_arr);
    let idx = vec<u8, 16>.load(idx_arr);
    let swz = lut.swizzle_dyn(idx);
    var out_arr: [u8; 16] = [0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0];
    swz.store(inout out_arr);
    assert_eq(out_arr[0].zx<u64>(), 40);
    assert_eq(out_arr[1].zx<u64>(), 10);
    assert_eq(out_arr[2].zx<u64>(), 160);
    assert_eq(out_arr[3].zx<u64>(), 0);

    let sp = vec<u8, 16>.splat(0x0F);
    let masked = swz & sp;
    masked.store(inout out_arr);
    assert_eq(out_arr[0].zx<u64>(), 40 & 0x0F);

    print_u64(42);
}
`
	prog := parseAndCheckSource(t, "features.slc", src)
	cSrc, err := EmitC23(prog)
	if err != nil {
		t.Fatalf("EmitC23 failed: %v", err)
	}

	// Test both portable fallback and SSSE3 code paths.
	for _, tc := range []struct {
		name  string
		flags []string
	}{
		{"default", []string{"-Werror"}},
		{"ssse3", []string{"-mssse3", "-Werror"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bin := filepath.Join(t.TempDir(), "features")
			if err := CompileC23(cSrc, BuildOptions{
				OutputPath: bin,
				OptLevel:   "-O2",
				ExtraFlags: tc.flags,
			}); err != nil {
				t.Fatalf("CompileC23 (%s) failed: %v", tc.name, err)
			}
			out := runBinary(t, bin)
			if out != "42" {
				t.Fatalf("output = %q, want %q", out, "42")
			}
		})
	}
}

func TestDecisionTreeCodegenAndRun(t *testing.T) {
	u16 := hir.IntType(16, false)
	u8 := hir.IntType(8, false)
	u64 := hir.IntType(64, false)

	// Build a 16-bit opcode match so pat.Analyze synthesizes a PlanDecisionTree.
	patterns := []pat.Pattern{
		{
			ArmIndex: 0,
			Segments: []pat.Segment{
				{Width: 4, Mask: 0xF, Value: 0x1},
				{Width: 4, Binding: "reg"},
				{Width: 8, Binding: "imm"},
			},
		},
		{
			ArmIndex: 1,
			Segments: []pat.Segment{
				{Width: 4, Mask: 0xF, Value: 0x2},
				{Width: 12, IsWild: true},
			},
		},
	}
	res := pat.Analyze(16, patterns, true, span.Span{})
	if !res.OK || res.Plan == nil || res.Plan.Kind != pat.PlanDecisionTree {
		t.Fatalf("expected PlanDecisionTree from pat.Analyze, got ok=%v plan=%+v diags=%+v", res.OK, res.Plan, res.Diagnostics)
	}

	me := &hir.MatchExpr{
		Scrutinee: &hir.IdentExpr{Name: "op", Type: u16},
		PatPlan:   res.Plan,
		Type:      u64,
		Arms: []*hir.MatchArm{
			{
				Kind:  hir.ArmBitPat,
				Index: 0,
				Bindings: []hir.MatchBinding{
					{Name: "reg", Type: hir.IntType(4, false), MSB: 11, LSB: 8},
					{Name: "imm", Type: u8, MSB: 7, LSB: 0},
				},
				Body: &hir.Block{
					Type: u64,
					TailExpr: &hir.BinaryExpr{
						Op:    hir.BinAdd,
						Left:  &hir.ConvertExpr{Kind: hir.ConvertZX, TargetType: u64, Src: &hir.IdentExpr{Name: "reg", Type: hir.IntType(4, false)}, Type: u64},
						Right: &hir.ConvertExpr{Kind: hir.ConvertZX, TargetType: u64, Src: &hir.IdentExpr{Name: "imm", Type: u8}, Type: u64},
						Type:  u64,
					},
				},
			},
			{
				Kind:  hir.ArmBitPat,
				Index: 1,
				Body: &hir.Block{
					Type:     u64,
					TailExpr: &hir.IntLitExpr{Value: 99, Type: u64},
				},
			},
			{
				Kind:  hir.ArmWildcard,
				Index: 2,
				Body: &hir.Block{
					Type:     u64,
					TailExpr: &hir.IntLitExpr{Value: 7, Type: u64},
				},
			},
		},
	}

	decodeFn := &hir.FuncDef{
		Name:        "decode16",
		MangledName: "decode16",
		Params:      []*hir.ParamDef{{Name: "op", Mode: hir.ModeIn, Type: u16}},
		ReturnType:  u64,
		Body: &hir.Block{
			Type:     u64,
			Stmts:    []hir.Stmt{&hir.ReturnStmt{Value: me}},
			Diverges: true,
		},
	}
	mainFn := &hir.FuncDef{
		Name:        "main",
		MangledName: "main",
		ReturnType:  hir.VoidType(),
		Body: &hir.Block{
			Type: hir.VoidType(),
			Stmts: []hir.Stmt{
				&hir.ExprStmt{Expr: &hir.CallExpr{
					CalleeName: "assert_eq", CalleeMangled: "assert_eq", IsBuiltinRuntime: true,
					Args: []hir.Expr{
						&hir.CallExpr{CalleeName: "decode16", CalleeMangled: "decode16", Args: []hir.Expr{&hir.IntLitExpr{Value: 0x130A, Type: u16}}, ArgModes: []hir.ParamMode{hir.ModeIn}, Type: u64},
						&hir.IntLitExpr{Value: 13, Type: u64},
					},
					Type: hir.VoidType(),
				}},
				&hir.ExprStmt{Expr: &hir.CallExpr{
					CalleeName: "assert_eq", CalleeMangled: "assert_eq", IsBuiltinRuntime: true,
					Args: []hir.Expr{
						&hir.CallExpr{CalleeName: "decode16", CalleeMangled: "decode16", Args: []hir.Expr{&hir.IntLitExpr{Value: 0x2FFF, Type: u16}}, ArgModes: []hir.ParamMode{hir.ModeIn}, Type: u64},
						&hir.IntLitExpr{Value: 99, Type: u64},
					},
					Type: hir.VoidType(),
				}},
				&hir.ExprStmt{Expr: &hir.CallExpr{
					CalleeName: "assert_eq", CalleeMangled: "assert_eq", IsBuiltinRuntime: true,
					Args: []hir.Expr{
						&hir.CallExpr{CalleeName: "decode16", CalleeMangled: "decode16", Args: []hir.Expr{&hir.IntLitExpr{Value: 0x5000, Type: u16}}, ArgModes: []hir.ParamMode{hir.ModeIn}, Type: u64},
						&hir.IntLitExpr{Value: 7, Type: u64},
					},
					Type: hir.VoidType(),
				}},
				&hir.ExprStmt{Expr: &hir.CallExpr{
					CalleeName: "print_u64", CalleeMangled: "print_u64", IsBuiltinRuntime: true,
					Args: []hir.Expr{&hir.IntLitExpr{Value: 123, Type: u64}},
					Type: hir.VoidType(),
				}},
			},
		},
	}

	prog := &hir.Program{
		Package:       "dtree",
		Funcs:         []*hir.FuncDef{decodeFn, mainFn},
		FuncByMangled: map[string]*hir.FuncDef{"decode16": decodeFn, "main": mainFn},
	}

	cSrc, err := EmitC23(prog)
	if err != nil {
		t.Fatalf("EmitC23 failed: %v", err)
	}
	bin := filepath.Join(t.TempDir(), "dtree")
	if err := CompileC23(cSrc, BuildOptions{
		OutputPath: bin,
		OptLevel:   "-O2",
		ExtraFlags: []string{"-Werror"},
	}); err != nil {
		t.Fatalf("CompileC23 failed: %v", err)
	}
	out := runBinary(t, bin)
	if out != "123" {
		t.Fatalf("output = %q, want %q", out, "123")
	}
}
