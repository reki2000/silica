package parser

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"silica/internal/ast"
	"silica/internal/span"
)

func parseOK(t *testing.T, src string) *ast.File {
	t.Helper()
	var diags span.DiagBag
	file := Parse(0, src, &diags)
	if diags.HasErrors() {
		for _, d := range diags.Items {
			t.Errorf("unexpected diagnostic [%s] (%d..%d): %s", d.Code, d.Labels[0].Span.Start, d.Labels[0].Span.End, d.Message)
		}
		t.FailNow()
	}
	return file
}

func TestParseAllRepoSLCFiles(t *testing.T) {
	roots := []string{
		filepath.Join("..", "..", "examples"),
		filepath.Join("..", "..", "tests", "ui"),
	}
	var files []string
	for _, root := range roots {
		err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if !d.IsDir() && filepath.Ext(path) == ".slc" {
				files = append(files, path)
			}
			return nil
		})
		if err != nil {
			t.Fatalf("WalkDir(%q): %v", root, err)
		}
	}
	sort.Strings(files)
	if len(files) != 42 {
		t.Fatalf("expected 42 .slc files across examples/ and tests/ui/, found %d: %v", len(files), files)
	}

	for _, path := range files {
		t.Run(path, func(t *testing.T) {
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("ReadFile(%q): %v", path, err)
			}
			f := parseOK(t, string(data))
			if f.Package == "" {
				t.Fatalf("%s: empty package name", path)
			}
			if len(f.Decls) == 0 {
				t.Fatalf("%s: expected non-empty declarations", path)
			}
		})
	}
}

func TestTopLevelDeclsAndTypesV2V3(t *testing.T) {
	src := `package sm83
import std.io
import cpu.alu

pub const MAX_RAM u32 = 0x10000
const LUT [4]u8 = [1, 2, 3, 4]

@repr(c)
@export(flutter)
@export("C")
@state
@noncopy
pub struct Regs[T, U] {
    a u8
    f Flags
    pc u16
    mem Own[Own[u8]]
    buf [256]u8
    ro []u8
    rw mut []u8
    pc_ptr *const u16
    mut_ptr *mut u8
    pair (u8, u16)
    opt T | None
    extra U
}

pub enum Expr {
    IntLit(u64)
    Binary(u8, u32, u32)
    Empty
}

pub enum AluOp {
    Add = 0,
    Sub = 1,
    Neg = -1,
}

pub bitstruct Flags : u8 {
    z u1
    n u1
    h u1
    c u1
    _ u4 = 0
}

pub bitstruct ExplicitFlags : u8 {
    z u1 [7]
    n u1 [6],
    _ u6 [5:0] = 0
}

view AluView of GameBoy {
    mut a
    mut f
    b
    mut regs as RegsView
}

interface Stepper {
    mut fn step() u32
    fn reset(val u8)
}

impl Stepper for GameBoy {
    mut fn step() u32 = 4
    fn reset(val u8) {
    }
}

impl[T] Arena[T] {
    mut fn swap[U](mut a U, move b T) {}
}

impl Arena[u8] {
    fn byte_len() usize = 0
}

extern "C" {
    fn malloc(sz usize) *mut void
    fn free(p *mut void)
}

pub unsafe fn raw_peek(p *const u8) u8 {
    *p
}
`
	f := parseOK(t, src)
	if f.Package != "sm83" {
		t.Fatalf("package = %q, want sm83", f.Package)
	}
	if len(f.Imports) != 2 || strings.Join(f.Imports[0].Path, ".") != "std.io" || strings.Join(f.Imports[1].Path, ".") != "cpu.alu" {
		t.Fatalf("unexpected imports: %+v", f.Imports)
	}
	if len(f.Decls) != 14 {
		t.Fatalf("decls = %d, want 14", len(f.Decls))
	}

	c0 := f.Decls[0].(*ast.ConstDecl)
	if !c0.Pub || c0.Name != "MAX_RAM" || c0.Type.(*ast.NamedType).Name != "u32" {
		t.Fatalf("unexpected ConstDecl[0]: %+v", c0)
	}
	c1 := f.Decls[1].(*ast.ConstDecl)
	if c1.Pub || c1.Name != "LUT" || c1.Type.(*ast.ArrayType).Len != "4" {
		t.Fatalf("unexpected ConstDecl[1]: %+v", c1)
	}

	sd := f.Decls[2].(*ast.StructDecl)
	if !sd.Pub || sd.Name != "Regs" || len(sd.Attrs) != 5 || len(sd.TypeParams) != 2 || len(sd.Fields) != 12 {
		t.Fatalf("unexpected StructDecl: %+v", sd)
	}
	if sd.TypeParams[0] != "T" || sd.TypeParams[1] != "U" {
		t.Fatalf("TypeParams = %v", sd.TypeParams)
	}
	if idExpr, ok := sd.Attrs[1].Args[0].(*ast.IdentExpr); !ok || idExpr.Name != "flutter" {
		t.Fatalf("@export(flutter) arg = %#v", sd.Attrs[1].Args[0])
	}
	if strExpr, ok := sd.Attrs[2].Args[0].(*ast.StringLitExpr); !ok || strExpr.Value != "C" {
		t.Fatalf("@export(\"C\") arg = %#v", sd.Attrs[2].Args[0])
	}
	ownOuter := sd.Fields[3].Type.(*ast.NamedType)
	if ownOuter.Name != "Own" || ownOuter.TypeArgs[0].Type.(*ast.NamedType).Name != "Own" {
		t.Fatalf("Own[Own[u8]] = %+v", ownOuter)
	}
	if arr, ok := sd.Fields[4].Type.(*ast.ArrayType); !ok || arr.Len != "256" || arr.Elem.(*ast.NamedType).Name != "u8" {
		t.Fatalf("field[4] = %#v", sd.Fields[4].Type)
	}
	if sl, ok := sd.Fields[5].Type.(*ast.SliceType); !ok || sl.Mutable {
		t.Fatalf("field[5] = %#v", sd.Fields[5].Type)
	}
	if sl, ok := sd.Fields[6].Type.(*ast.SliceType); !ok || !sl.Mutable {
		t.Fatalf("field[6] = %#v", sd.Fields[6].Type)
	}
	if ptr, ok := sd.Fields[7].Type.(*ast.PtrType); !ok || ptr.Mutable {
		t.Fatalf("field[7] = %#v", sd.Fields[7].Type)
	}
	if ptr, ok := sd.Fields[8].Type.(*ast.PtrType); !ok || !ptr.Mutable {
		t.Fatalf("field[8] = %#v", sd.Fields[8].Type)
	}
	if tup, ok := sd.Fields[9].Type.(*ast.TupleType); !ok || len(tup.Elems) != 2 {
		t.Fatalf("field[9] = %#v", sd.Fields[9].Type)
	}
	if opt, ok := sd.Fields[10].Type.(*ast.UnionType); !ok || opt.Members[0].(*ast.NamedType).Name != "T" {
		t.Fatalf("field[10] = %#v", sd.Fields[10].Type)
	}

	edTagged := f.Decls[3].(*ast.EnumDecl)
	if len(edTagged.Variants) != 3 || len(edTagged.Variants[0].Payloads) != 1 || len(edTagged.Variants[1].Payloads) != 3 || len(edTagged.Variants[2].Payloads) != 0 {
		t.Fatalf("unexpected tagged EnumDecl: %+v", edTagged)
	}
	edC := f.Decls[4].(*ast.EnumDecl)
	if !edC.Variants[2].HasValue {
		t.Fatalf("unexpected C enum: %+v", edC)
	}

	bsAuto := f.Decls[5].(*ast.BitStructDecl)
	if bsAuto.Fields[0].MSB != "" || bsAuto.Fields[0].HasRange || !bsAuto.Fields[4].HasFixedVal || bsAuto.Fields[4].FixedVal != "0" {
		t.Fatalf("unexpected auto bitstruct: %+v", bsAuto)
	}
	bsExp := f.Decls[6].(*ast.BitStructDecl)
	if bsExp.Fields[0].MSB != "7" || bsExp.Fields[0].HasRange || !bsExp.Fields[2].HasRange || bsExp.Fields[2].MSB != "5" || bsExp.Fields[2].LSB != "0" {
		t.Fatalf("unexpected explicit bitstruct: %+v", bsExp)
	}

	vd := f.Decls[7].(*ast.ViewDecl)
	if vd.Fields[0].Mode != ast.ModeMut || vd.Fields[2].Mode != ast.ModeRead || vd.Fields[3].SubView != "RegsView" {
		t.Fatalf("unexpected ViewDecl: %+v", vd)
	}

	iface := f.Decls[8].(*ast.InterfaceDecl)
	if len(iface.Methods) != 2 || iface.Methods[0].ReturnType.(*ast.NamedType).Name != "u32" || iface.Methods[1].ReturnType != nil {
		t.Fatalf("unexpected InterfaceDecl: %+v", iface)
	}

	impl1 := f.Decls[9].(*ast.ImplDecl)
	if impl1.InterfaceName != "Stepper" || impl1.TargetName != "GameBoy" || !impl1.Methods[0].IsExprBody || impl1.Methods[0].Body.TailExpr == nil {
		t.Fatalf("unexpected ImplDecl[0]: %+v", impl1)
	}
	impl2 := f.Decls[10].(*ast.ImplDecl)
	if len(impl2.TypeParams) != 1 || impl2.TypeParams[0] != "T" || len(impl2.TargetTypeArgs) != 1 {
		t.Fatalf("unexpected ImplDecl[1]: %+v", impl2)
	}
	swapFn := impl2.Methods[0]
	if len(swapFn.TypeParams) != 1 || swapFn.TypeParams[0] != "U" ||
		swapFn.Params[0].Mode != ast.ModeMut || !swapFn.Params[0].IsSelf ||
		swapFn.Params[1].Mode != ast.ModeMut || swapFn.Params[2].Mode != ast.ModeMove {
		t.Fatalf("unexpected swapFn: %+v", swapFn)
	}

	impl3 := f.Decls[11].(*ast.ImplDecl)
	if impl3.TargetName != "Arena" || len(impl3.TargetTypeArgs) != 1 || impl3.TargetTypeArgs[0].Type.(*ast.NamedType).Name != "u8" {
		t.Fatalf("unexpected ImplDecl[2]: %+v", impl3)
	}

	ext := f.Decls[12].(*ast.ExternBlock)
	if ext.ABI != "C" || len(ext.Sigs) != 2 {
		t.Fatalf("unexpected ExternBlock: %+v", ext)
	}

	fn := f.Decls[13].(*ast.FnDecl)
	if !fn.Pub || !fn.Unsafe || fn.Body.TailExpr == nil {
		t.Fatalf("unexpected FnDecl: %+v", fn)
	}
}

func TestExpressionsPrecedenceASIAndGenerics(t *testing.T) {
	src := `package exprs

fn test_all(gb *mut GameBoy, Tokens []Token, i usize, opt1 u32 | None, opt2 u32 | None, a u32, b u32) u32 {
    let list1 = List[Expr].new
    let map1 = Map[String, u64].new
    let list2 = List[u8].with_cap(16)
    let tok_kind = Tokens[i].kind
    let s1 = String.new
    let s2 = String.from("hi")
    let bc = bitcast(*mut GameBoy, gb)
    let ptr_f = gb->cpu.a
    let sl1 = Tokens[1..<3]
    let sl2 = Tokens[..<2]
    let sl3 = Tokens[1..<]
    let tup = (1, 2, 3)
    let t0 = tup.0
    let nested_tup = ((10, 20), 30)
    let t01 = nested_tup.0.1
    let paren = (a + b)

    let coal = opt1 ?? opt2 ?? a || b
    let cmp = a < b && b > 0

    gb->ram
        ..[10] = 0x55
        ..[11] += 1
    obj
        ..x = opt1 ?? 0
        ..reset()
        ..clear

    let multiline = (
        a
        + b
    )

    let f = foo
    (1, 2)
    let g = arr
    [0]

    var cpu Allegrex
    let (x, y) = (a, b)
    var (p, q) = (a, b)

    if a == 1 {
        return
    } else if opt1 != none {
        opt1
    } else {
        0
    }

    a + b
}

fn expr_body(x u32) u32 =
    x + 1
`
	f := parseOK(t, src)
	fn := f.Decls[0].(*ast.FnDecl)
	stmts := fn.Body.Stmts

	// List[Expr].new
	ta0 := stmts[0].(*ast.LetStmt).Init.(*ast.FieldExpr)
	if ix := ta0.Target.(*ast.IndexExpr); ix.Target.(*ast.IdentExpr).Name != "List" || ix.Index.(*ast.IdentExpr).Name != "Expr" || ta0.Field != "new" {
		t.Fatalf("ta0 = %+v", ta0)
	}
	// Map[String, u64].new
	ta1 := stmts[1].(*ast.LetStmt).Init.(*ast.FieldExpr)
	if gi := ta1.Target.(*ast.GenericInstExpr); gi.Target.(*ast.IdentExpr).Name != "Map" || len(gi.Args) != 2 || ta1.Field != "new" {
		t.Fatalf("ta1 = %+v", ta1)
	}
	// List[u8].with_cap(16)
	ta2 := stmts[2].(*ast.LetStmt).Init.(*ast.MethodCallExpr)
	if ta2.Receiver.(*ast.IndexExpr).Target.(*ast.IdentExpr).Name != "List" || ta2.Method != "with_cap" || len(ta2.Args) != 1 {
		t.Fatalf("ta2 = %+v", ta2)
	}
	// Tokens[i].kind MUST stay IndexExpr + FieldExpr
	tk := stmts[3].(*ast.LetStmt).Init.(*ast.FieldExpr)
	if tk.Field != "kind" {
		t.Fatalf("tk.Field = %q", tk.Field)
	}
	if ix, ok := tk.Target.(*ast.IndexExpr); !ok || ix.Target.(*ast.IdentExpr).Name != "Tokens" {
		t.Fatalf("tk.Target = %#v", tk.Target)
	}
	// String.new & String.from("hi")
	s1 := stmts[4].(*ast.LetStmt).Init.(*ast.TypeAssocExpr)
	if s1.Type.(*ast.NamedType).Name != "String" || s1.Member != "new" || s1.HasParens {
		t.Fatalf("s1 = %+v", s1)
	}
	s2 := stmts[5].(*ast.LetStmt).Init.(*ast.TypeAssocExpr)
	if s2.Type.(*ast.NamedType).Name != "String" || s2.Member != "from" || !s2.HasParens {
		t.Fatalf("s2 = %+v", s2)
	}
	// bitcast(*mut GameBoy, gb)
	bc := stmts[6].(*ast.LetStmt).Init.(*ast.CallExpr)
	if _, ok := bc.Args[0].Value.(*ast.TypeArgExpr); !ok {
		t.Fatalf("bitcast arg[0] = %#v", bc.Args[0].Value)
	}
	// gb->cpu.a
	pf := stmts[7].(*ast.LetStmt).Init.(*ast.FieldExpr)
	if pf.Target.(*ast.PtrFieldExpr).Field != "cpu" || pf.Field != "a" {
		t.Fatalf("ptr_f = %#v", pf)
	}
	// Slices
	sl1 := stmts[8].(*ast.LetStmt).Init.(*ast.SliceExpr)
	if sl1.Lo.(*ast.IntLitExpr).Raw != "1" || sl1.Hi.(*ast.IntLitExpr).Raw != "3" {
		t.Fatalf("sl1 = %+v", sl1)
	}
	sl2 := stmts[9].(*ast.LetStmt).Init.(*ast.SliceExpr)
	if sl2.Lo != nil || sl2.Hi.(*ast.IntLitExpr).Raw != "2" {
		t.Fatalf("sl2 = %+v", sl2)
	}
	sl3 := stmts[10].(*ast.LetStmt).Init.(*ast.SliceExpr)
	if sl3.Lo.(*ast.IntLitExpr).Raw != "1" || sl3.Hi != nil {
		t.Fatalf("sl3 = %+v", sl3)
	}
	// Tuples & TupleIndexExpr
	tup := stmts[11].(*ast.LetStmt).Init.(*ast.TupleLitExpr)
	if len(tup.Elems) != 3 {
		t.Fatalf("tup len = %d", len(tup.Elems))
	}
	t0 := stmts[12].(*ast.LetStmt).Init.(*ast.TupleIndexExpr)
	if t0.Index != 0 || t0.IndexText != "0" {
		t.Fatalf("t0 = %+v", t0)
	}
	t01 := stmts[14].(*ast.LetStmt).Init.(*ast.TupleIndexExpr)
	if t01.Index != 1 || t01.Target.(*ast.TupleIndexExpr).Index != 0 {
		t.Fatalf("t01 = %+v", t01)
	}
	// Parenthesized expr is not TupleLitExpr
	if _, ok := stmts[15].(*ast.LetStmt).Init.(*ast.BinaryExpr); !ok {
		t.Fatalf("paren = %#v", stmts[15].(*ast.LetStmt).Init)
	}
	// Coalesce right-assoc & lower than ||
	coal := stmts[16].(*ast.LetStmt).Init.(*ast.CoalesceExpr)
	if _, ok := coal.Right.(*ast.CoalesceExpr); !ok {
		t.Fatalf("coal not right-assoc: %#v", coal)
	}
	rhsCoal := coal.Right.(*ast.CoalesceExpr)
	if bin, ok := rhsCoal.Right.(*ast.BinaryExpr); !ok || bin.Op != ast.BinLogOr {
		t.Fatalf("expected || inside coalesce RHS, got %#v", rhsCoal.Right)
	}
	// Cascade multi-line
	cas1 := stmts[18].(*ast.ExprStmt).Expr.(*ast.CascadeExpr)
	if len(cas1.Steps) != 2 || cas1.Steps[0].Kind != ast.CascadeIndexAssign || cas1.Steps[1].Op != ast.AssignPlusEq {
		t.Fatalf("cas1 = %+v", cas1)
	}
	cas2 := stmts[19].(*ast.ExprStmt).Expr.(*ast.CascadeExpr)
	if len(cas2.Steps) != 3 || cas2.Steps[0].Kind != ast.CascadeFieldAssign ||
		cas2.Steps[1].Kind != ast.CascadeCall || !cas2.Steps[1].HasParens ||
		cas2.Steps[2].Kind != ast.CascadeCall || cas2.Steps[2].HasParens {
		t.Fatalf("cas2 = %+v", cas2)
	}
	if _, ok := cas2.Steps[0].Value.(*ast.CoalesceExpr); !ok {
		t.Fatalf("cas2 step0 value = %#v", cas2.Steps[0].Value)
	}
	// ASI: `let f = foo` then `(1, 2)` is NOT a call
	fStmt := stmts[21].(*ast.LetStmt)
	if _, ok := fStmt.Init.(*ast.IdentExpr); !ok {
		t.Fatalf("expected IdentExpr for foo, got %#v", fStmt.Init)
	}
	if _, ok := stmts[22].(*ast.ExprStmt).Expr.(*ast.TupleLitExpr); !ok {
		t.Fatalf("expected TupleLitExpr on new line, got %#v", stmts[22])
	}
	// ASI: `let g = arr` then `[0]` is NOT an index
	gStmt := stmts[23].(*ast.LetStmt)
	if _, ok := gStmt.Init.(*ast.IdentExpr); !ok {
		t.Fatalf("expected IdentExpr for arr, got %#v", gStmt.Init)
	}
	if _, ok := stmts[24].(*ast.ExprStmt).Expr.(*ast.ArrayLitExpr); !ok {
		t.Fatalf("expected ArrayLitExpr on new line, got %#v", stmts[24])
	}
	// var without init & LetTupleStmt
	cpuVar := stmts[25].(*ast.VarStmt)
	if cpuVar.Init != nil || cpuVar.Type.(*ast.NamedType).Name != "Allegrex" {
		t.Fatalf("cpuVar = %+v", cpuVar)
	}
	lt1 := stmts[26].(*ast.LetTupleStmt)
	if lt1.Mutable || len(lt1.Names) != 2 || lt1.Names[0] != "x" {
		t.Fatalf("lt1 = %+v", lt1)
	}
	lt2 := stmts[27].(*ast.LetTupleStmt)
	if !lt2.Mutable || len(lt2.Names) != 2 {
		t.Fatalf("lt2 = %+v", lt2)
	}
	// if / else if / void return
	ifStmt := stmts[28].(*ast.ExprStmt).Expr.(*ast.IfExpr)
	retVoid := ifStmt.Then.Stmts[0].(*ast.ReturnStmt)
	if retVoid.Value != nil {
		t.Fatalf("expected void return, got %#v", retVoid.Value)
	}
	elseIf := ifStmt.Else.(*ast.IfExpr)
	if elseIf.Cond == nil || elseIf.Then.TailExpr == nil {
		t.Fatalf("elseIf = %+v", elseIf)
	}
	// TailExpr of fn
	if bin, ok := fn.Body.TailExpr.(*ast.BinaryExpr); !ok || bin.Op != ast.BinAdd {
		t.Fatalf("fn TailExpr = %#v", fn.Body.TailExpr)
	}

	// expr_body with newline after =
	fn2 := f.Decls[1].(*ast.FnDecl)
	if !fn2.IsExprBody || fn2.Body.TailExpr == nil {
		t.Fatalf("fn2 = %+v", fn2)
	}
}

func TestForLoopsSwitchAndPatterns(t *testing.T) {
	src := `package ctrl

fn loops_and_switches(op u8, opt u32 | None, e Expr, cond1 bool, cond2 bool, arr [4]u8) u32 {
    for i in 0..<4 {
        continue
    }
    for i in 0..=4 {
        break
    }
    for x in arr {
    }
    for idx, val in arr {
    }
    for var i = 0; i < 4; i += 1 {
    }
    for let k = 0; k < 2; k += 1 {
    }
    var j u32 = 0
    for j = 0; j < 3; j += 1 {
    }

    if {
    cond1,
            cond2 =>
        1
    _ =>
        0
    }

    if opt {
    v u8 => v
    none => 0
    }

    if e {
    Expr.IntLit(v) => v
    Expr.Binary(op_b, l, r) => l + r
    Expr.Empty => 0
    }

    if op {
    0x00 | // zero
            0x01 => // one
        1
    -128..=-1 =>
        2
    bits(01??, dst u3, _ u1) =>
        dst.u32
    bits(_01, _ u5) =>
        3
    _ =>
        4
    }
}
`
	f := parseOK(t, src)
	fn := f.Decls[0].(*ast.FnDecl)
	stmts := fn.Body.Stmts

	f0 := stmts[0].(*ast.ForInStmt)
	if f0.KeyVar != "" || f0.ValVar != "i" || f0.Iter.(*ast.RangeExpr).Inclusive {
		t.Fatalf("f0 = %+v", f0)
	}
	f1 := stmts[1].(*ast.ForInStmt)
	if !f1.Iter.(*ast.RangeExpr).Inclusive {
		t.Fatalf("f1 = %+v", f1)
	}
	f2 := stmts[2].(*ast.ForInStmt)
	if f2.KeyVar != "" || f2.ValVar != "x" {
		t.Fatalf("f2 = %+v", f2)
	}
	f3 := stmts[3].(*ast.ForInStmt)
	if f3.KeyVar != "idx" || f3.ValVar != "val" {
		t.Fatalf("f3 = %+v", f3)
	}
	f4 := stmts[4].(*ast.ForClauseStmt)
	if _, ok := f4.Init.(*ast.VarStmt); !ok || f4.Cond == nil || f4.Post == nil {
		t.Fatalf("f4 = %+v", f4)
	}
	f5 := stmts[5].(*ast.ForClauseStmt)
	if _, ok := f5.Init.(*ast.LetStmt); !ok {
		t.Fatalf("f5 = %+v", f5)
	}
	f7 := stmts[7].(*ast.ForClauseStmt)
	if _, ok := f7.Init.(*ast.AssignStmt); !ok {
		t.Fatalf("f7 = %+v", f7)
	}

	swTagless := stmts[8].(*ast.ExprStmt).Expr.(*ast.SwitchExpr)
	if swTagless.Scrutinee != nil || len(swTagless.Arms) != 2 || len(swTagless.Arms[0].Conds) != 2 || !swTagless.Arms[1].IsDefault {
		t.Fatalf("swTagless = %+v", swTagless)
	}

	swOpt := stmts[9].(*ast.ExprStmt).Expr.(*ast.SwitchExpr)
	if sp, ok := swOpt.Arms[0].Patterns[0].(*ast.TypePattern); !ok || sp.Binding != "v" {
		t.Fatalf("swOpt value = %#v", swOpt.Arms[0].Patterns[0])
	}
	if _, ok := swOpt.Arms[1].Patterns[0].(*ast.NonePattern); !ok {
		t.Fatalf("swOpt none = %#v", swOpt.Arms[1].Patterns[0])
	}

	swEnum := stmts[10].(*ast.ExprStmt).Expr.(*ast.SwitchExpr)
	ep := swEnum.Arms[1].Patterns[0].(*ast.EnumPattern)
	if ep.EnumName != "Expr" || ep.VariantName != "Binary" || len(ep.Bindings) != 3 {
		t.Fatalf("swEnum Binary = %+v", ep)
	}

	swOp := fn.Body.TailExpr.(*ast.SwitchExpr)
	if len(swOp.Arms) != 5 || len(swOp.Arms[0].Patterns) != 2 {
		t.Fatalf("swOp = %+v", swOp)
	}
	np := swOp.Arms[1].Patterns[0].(*ast.IntPattern)
	if !np.HasRange || np.Val != "-128" || np.EndVal != "-1" {
		t.Fatalf("negative range = %+v", np)
	}
	bp0 := swOp.Arms[2].Patterns[0].(*ast.BitPattern)
	if len(bp0.Segments) != 3 ||
		bp0.Segments[0].Kind != ast.BitSegLit || bp0.Segments[0].Bits != "01??" ||
		bp0.Segments[1].Kind != ast.BitSegBind || bp0.Segments[1].Name != "dst" || bp0.Segments[1].Type.(*ast.NamedType).Name != "u3" ||
		bp0.Segments[2].Kind != ast.BitSegWild || bp0.Segments[2].Name != "_" || bp0.Segments[2].Type.(*ast.NamedType).Name != "u1" {
		t.Fatalf("bp0 = %+v", bp0)
	}
	bp1 := swOp.Arms[3].Patterns[0].(*ast.BitPattern)
	if len(bp1.Segments) != 2 || bp1.Segments[0].Kind != ast.BitSegLit || bp1.Segments[0].Bits != "_01" {
		t.Fatalf("bp1 = %+v", bp1)
	}
}

func TestAsmAndStopBinaryOnNL(t *testing.T) {
	src := `package asmtest

fn run(x u32) u32 {
    var out_val u32 = 0
    unsafe {
        asm("add %1, %0", in("eax") x, out("eax") out_val, options(nostack, preserves_flags),)
    }
    x
    -1
    out_val
}
`
	f := parseOK(t, src)
	fn := f.Decls[0].(*ast.FnDecl)
	uns := fn.Body.Stmts[1].(*ast.ExprStmt).Expr.(*ast.UnsafeExpr)
	asm := uns.Body.TailExpr.(*ast.AsmExpr)
	if asm.Template != "add %1, %0" || len(asm.Operands) != 2 ||
		asm.Operands[0].Dir != ast.AsmIn || asm.Operands[1].Dir != ast.AsmOut ||
		len(asm.Options) != 2 {
		t.Fatalf("asm = %+v", asm)
	}
	// Verify `x\n -1` parsed as ExprStmt(x) followed by ExprStmt(UnaryNeg(1)), NOT BinaryExpr(x - 1).
	if _, ok := fn.Body.Stmts[2].(*ast.ExprStmt).Expr.(*ast.IdentExpr); !ok {
		t.Fatalf("stmt[2] = %#v", fn.Body.Stmts[2])
	}
	if un, ok := fn.Body.Stmts[3].(*ast.ExprStmt).Expr.(*ast.UnaryExpr); !ok || un.Op != ast.UnaryNeg {
		t.Fatalf("stmt[3] = %#v", fn.Body.Stmts[3])
	}
}

func TestErrorRecoveryE0101(t *testing.T) {
	src := `package broken

struct Bad {
    x u8 y u16
}

fn first() u8 {
    let a =
    let b = 1 + 2
    b.u8
}

fn second() u8 = 42
`
	var diags span.DiagBag
	file := Parse(0, src, &diags)
	if !diags.HasErrors() {
		t.Fatalf("expected E0101 errors, got none")
	}
	for _, d := range diags.Items {
		if d.Code != "E0101" {
			t.Errorf("unexpected error code %q: %s", d.Code, d.Message)
		}
	}
	if len(file.Decls) != 3 {
		t.Fatalf("expected parser to recover and parse all 3 decls, got %d", len(file.Decls))
	}
	if fn2, ok := file.Decls[2].(*ast.FnDecl); !ok || fn2.Name != "second" || !fn2.IsExprBody {
		t.Fatalf("expected third decl to be fn second, got %#v", file.Decls[2])
	}
}

func TestMoveExprKeywordFieldsAndBecome(t *testing.T) {
	src := `package extra

bitstruct Insn : u32 {
    op u26
    fn u6
}

struct Holder {
    s String
}

@interp
fn step(ins Insn, mut h Holder, move s String) u64 {
    h.s = move s
    let h2 = Holder{s: move h.s}
    let f = ins.fn
    let v = u8x16.splat(0)
    let be = u16be.from(f.u16)
    become target(f.u64, v, be)
}
`
	f := parseOK(t, src)
	bs := f.Decls[0].(*ast.BitStructDecl)
	if bs.Fields[1].Name != "fn" {
		t.Fatalf("bitfield[1].Name = %q, want fn", bs.Fields[1].Name)
	}
	fn := f.Decls[2].(*ast.FnDecl)
	if len(fn.Attrs) != 1 || fn.Attrs[0].Name != "interp" {
		t.Fatalf("attrs = %+v", fn.Attrs)
	}
	assign := fn.Body.Stmts[0].(*ast.AssignStmt)
	if mv, ok := assign.RHS.(*ast.UnaryExpr); !ok || mv.Op != ast.UnaryMove {
		t.Fatalf("assign RHS = %#v, want UnaryMove", assign.RHS)
	}
	lit := fn.Body.Stmts[1].(*ast.LetStmt).Init.(*ast.StructLitExpr)
	if mv, ok := lit.Fields[0].Value.(*ast.UnaryExpr); !ok || mv.Op != ast.UnaryMove {
		t.Fatalf("struct field value = %#v, want UnaryMove", lit.Fields[0].Value)
	}
	fld := fn.Body.Stmts[2].(*ast.LetStmt).Init.(*ast.FieldExpr)
	if fld.Field != "fn" {
		t.Fatalf("fld.Field = %q, want fn", fld.Field)
	}
	splat := fn.Body.Stmts[3].(*ast.LetStmt).Init.(*ast.TypeAssocExpr)
	if splat.Type.(*ast.NamedType).Name != "u8x16" || splat.Member != "splat" || !splat.HasParens {
		t.Fatalf("splat = %+v", splat)
	}
	be := fn.Body.Stmts[4].(*ast.LetStmt).Init.(*ast.TypeAssocExpr)
	if be.Type.(*ast.NamedType).Name != "u16be" || be.Member != "from" || !be.HasParens {
		t.Fatalf("be = %+v", be)
	}
	bec := fn.Body.Stmts[5].(*ast.BecomeStmt)
	if _, ok := bec.Call.(*ast.CallExpr); !ok {
		t.Fatalf("become call = %#v", bec.Call)
	}
}

func TestMalformedParamListNoHang(t *testing.T) {
	diags := &span.DiagBag{}
	_ = Parse(span.FileID(1), "package p\nfn bad(@builtin(x) a u32) {}\n", diags)
	if !diags.HasErrors() {
		t.Fatal("expected E0101 diagnostic for malformed parameter list")
	}
	found := false
	for _, d := range diags.Items {
		if d.Code == "E0101" {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("expected E0101, got %+v", diags.Items)
	}
}

func TestShiftAssignConstArrayAndOffsetOfParse(t *testing.T) {
	f := parseOK(t, `package p
const N usize = 4
struct S {
    a [N * 2]u32
    b u32
}
fn f(mut x u32) usize {
    x <<= 2
    x >>= 1
    offset_of(S, b)
}
`)
	sd := f.Decls[1].(*ast.StructDecl)
	arr := sd.Fields[0].Type.(*ast.ArrayType)
	if arr.LenExpr == nil {
		t.Fatalf("expected LenExpr on [N * 2]u32")
	}
	fn := f.Decls[2].(*ast.FnDecl)
	if fn.Body.Stmts[0].(*ast.AssignStmt).Op != ast.AssignShlEq {
		t.Fatalf("expected AssignShlEq")
	}
	if fn.Body.Stmts[1].(*ast.AssignStmt).Op != ast.AssignShrEq {
		t.Fatalf("expected AssignShrEq")
	}
	if _, ok := fn.Body.TailExpr.(*ast.OffsetOfExpr); !ok {
		t.Fatalf("expected OffsetOfExpr tail, got %T", fn.Body.TailExpr)
	}
}

func TestUnionAndTypeTestParsing(t *testing.T) {
	f := parseOK(t, `package p
struct IoErr { code u32 }
struct ParseErr { line u32 }
fn f(a u32 | None, b []u8 | IoErr, c List[u32 | None], d (u32 | None) | IoErr) u32 | IoErr {
    if a is IoErr && b is []u8 {
        return 1
    }
    if a is IoErr | ParseErr {
        return 2
    }
    if a {
    IoErr => 1
    v u32 => v
    IoErr | ParseErr => 3
    pkg.Err => 4
    [4]u8 => 5
    buf [4]u8 => 6
    l gpu.Lease[u32] => 7
    gpu.Err[u32] => 8
    _ => 0
    }
}
`)
	fn := f.Decls[2].(*ast.FnDecl)
	// Parameter type precedence: []u8 | IoErr => UnionType{SliceType{u8}, NamedType{IoErr}}
	bUnion, ok := fn.Params[1].Type.(*ast.UnionType)
	if !ok || len(bUnion.Members) != 2 {
		t.Fatalf("expected UnionType for []u8 | IoErr, got %#v", fn.Params[1].Type)
	}
	if _, ok := bUnion.Members[0].(*ast.SliceType); !ok {
		t.Fatalf("expected SliceType first member, got %#v", bUnion.Members[0])
	}
	// List[u32 | None]
	cNamed := fn.Params[2].Type.(*ast.NamedType)
	if _, ok := cNamed.TypeArgs[0].Type.(*ast.UnionType); !ok {
		t.Fatalf("expected UnionType inside List[...], got %#v", cNamed.TypeArgs[0].Type)
	}
	// (u32 | None) | IoErr => UnionType{UnionType{u32, None}, NamedType{IoErr}}
	dUnion, ok := fn.Params[3].Type.(*ast.UnionType)
	if !ok || len(dUnion.Members) != 2 {
		t.Fatalf("expected UnionType for (u32 | None) | IoErr, got %#v", fn.Params[3].Type)
	}
	if _, ok := dUnion.Members[0].(*ast.UnionType); !ok {
		t.Fatalf("expected UnionType first member, got %#v", dUnion.Members[0])
	}
	// `is` precedence: (a is IoErr) && (b is []u8)
	if1 := fn.Body.Stmts[0].(*ast.ExprStmt).Expr.(*ast.IfExpr)
	andE, ok := if1.Cond.(*ast.BinaryExpr)
	if !ok || andE.Op != ast.BinLogAnd {
		t.Fatalf("expected BinLogAnd, got %#v", if1.Cond)
	}
	if _, ok := andE.Left.(*ast.TypeTestExpr); !ok {
		t.Fatalf("expected TypeTestExpr on LHS of &&, got %#v", andE.Left)
	}
	// `a is IoErr | ParseErr`
	if2 := fn.Body.Stmts[1].(*ast.ExprStmt).Expr.(*ast.IfExpr)
	tt2, ok := if2.Cond.(*ast.TypeTestExpr)
	if !ok {
		t.Fatalf("expected TypeTestExpr, got %#v", if2.Cond)
	}
	if _, ok := tt2.Target.(*ast.UnionType); !ok {
		t.Fatalf("expected UnionType target of `is`, got %#v", tt2.Target)
	}
	// Switch type arms
	sw := fn.Body.TailExpr.(*ast.SwitchExpr)
	if len(sw.Arms) != 9 {
		t.Fatalf("expected 9 switch arms, got %d", len(sw.Arms))
	}
	if tp, ok := sw.Arms[0].Patterns[0].(*ast.TypePattern); !ok || tp.Binding != "" {
		t.Fatalf("arm 0: expected bare TypePattern, got %#v", sw.Arms[0].Patterns[0])
	}
	if tp, ok := sw.Arms[1].Patterns[0].(*ast.TypePattern); !ok || tp.Binding != "v" {
		t.Fatalf("arm 1: expected bound TypePattern v, got %#v", sw.Arms[1].Patterns[0])
	}
	if len(sw.Arms[2].Patterns) != 2 {
		t.Fatalf("arm 2: expected 2 patterns, got %d", len(sw.Arms[2].Patterns))
	}
	if tp, ok := sw.Arms[4].Patterns[0].(*ast.TypePattern); !ok || tp.Binding != "" {
		t.Fatalf("arm 4: expected bare [4]u8 TypePattern, got %#v", sw.Arms[4].Patterns[0])
	}
	if tp, ok := sw.Arms[5].Patterns[0].(*ast.TypePattern); !ok || tp.Binding != "buf" {
		t.Fatalf("arm 5: expected bound buf [4]u8 TypePattern, got %#v", sw.Arms[5].Patterns[0])
	}
	if tp, ok := sw.Arms[6].Patterns[0].(*ast.TypePattern); !ok || tp.Binding != "l" {
		t.Fatalf("arm 6: expected bound l gpu.Lease[u32] TypePattern, got %#v", sw.Arms[6].Patterns[0])
	}
	if tp, ok := sw.Arms[7].Patterns[0].(*ast.TypePattern); !ok || tp.Binding != "" {
		t.Fatalf("arm 7: expected bare gpu.Err[u32] TypePattern, got %#v", sw.Arms[7].Patterns[0])
	}
}

func TestUnifiedIfBranchingParsing(t *testing.T) {
	f := parseOK(t, `package p
struct IoErr { code u32 }

fn f(x u32 | IoErr, op u8, a i32) u32 {
    // 1. Simple if expression
    let s = if a > 0 { 1 } else { 2 }

    // 2. Pattern if with nested plain if right before outer _ =>
    var out u32 = 0
    if x {
    u32 =>
        if x > 10 {
            out = x
        }
    _ =>
        out = 99
    }

    // 3. Tagless if expression with _ =>
    let sign = if {
    a < 0 => 0
    a > 0 => 2
    _ => 1
    }

    // 4. Bit-pattern if expression + else if pattern
    let b = if op {
    bits(00, lo u6) => lo.u32
    _ => s + sign + out
    }

    // 5. else if branching into pattern if
    if a == 0 {
        b
    } else if x {
    u32 => x
    IoErr => x.code
    }
}
`)
	fn := f.Decls[1].(*ast.FnDecl)
	if _, ok := fn.Body.Stmts[0].(*ast.LetStmt).Init.(*ast.IfExpr); !ok {
		t.Fatalf("stmt 0: expected plain IfExpr")
	}
	sw1, ok := fn.Body.Stmts[2].(*ast.ExprStmt).Expr.(*ast.SwitchExpr)
	if !ok || sw1.Scrutinee == nil || len(sw1.Arms) != 2 || !sw1.Arms[1].IsDefault {
		t.Fatalf("stmt 2: expected pattern SwitchExpr with 2 arms and else:, got %#v", fn.Body.Stmts[2])
	}
	sw2, ok := fn.Body.Stmts[3].(*ast.LetStmt).Init.(*ast.SwitchExpr)
	if !ok || sw2.Scrutinee != nil || len(sw2.Arms) != 3 || !sw2.Arms[2].IsDefault {
		t.Fatalf("stmt 3: expected tagless SwitchExpr with 3 arms and else:, got %#v", fn.Body.Stmts[3])
	}
	sw3, ok := fn.Body.Stmts[4].(*ast.LetStmt).Init.(*ast.SwitchExpr)
	if !ok || sw3.Scrutinee == nil || len(sw3.Arms) != 2 || !sw3.Arms[1].IsDefault {
		t.Fatalf("stmt 4: expected bit-pattern SwitchExpr, got %#v", fn.Body.Stmts[4])
	}
	tailIf, ok := fn.Body.TailExpr.(*ast.IfExpr)
	if !ok {
		t.Fatalf("tail: expected IfExpr, got %#v", fn.Body.TailExpr)
	}
	if _, ok := tailIf.Else.(*ast.SwitchExpr); !ok {
		t.Fatalf("tail else: expected SwitchExpr, got %#v", tailIf.Else)
	}
}

func TestUnifiedForAndStructShorthand(t *testing.T) {
	f := parseOK(t, `package p
struct Point { x u32; y u32 }
fn f(x u32, y u32) Point {
    var i u32 = 0
    for i < 3 {
        i += 1
    }
    for {
        break
    }
    let _p1 = Point{x, y: 10}
    Point{x, y}
}
`)
	fn := f.Decls[1].(*ast.FnDecl)
	w1, ok := fn.Body.Stmts[1].(*ast.WhileStmt)
	if !ok || w1.Cond == nil {
		t.Fatalf("stmt 1: expected WhileStmt for `for i < 3`, got %#v", fn.Body.Stmts[1])
	}
	w2, ok := fn.Body.Stmts[2].(*ast.WhileStmt)
	if !ok {
		t.Fatalf("stmt 2: expected WhileStmt for `for { ... }`, got %#v", fn.Body.Stmts[2])
	}
	if bl, ok := w2.Cond.(*ast.BoolLitExpr); !ok || !bl.Value {
		t.Fatalf("stmt 2: expected BoolLitExpr(true), got %#v", w2.Cond)
	}
	sl, ok := fn.Body.TailExpr.(*ast.StructLitExpr)
	if !ok || len(sl.Fields) != 2 || sl.Fields[0].Name != "x" || sl.Fields[1].Name != "y" {
		t.Fatalf("tail: expected shorthand StructLitExpr, got %#v", fn.Body.TailExpr)
	}
	if id, ok := sl.Fields[0].Value.(*ast.IdentExpr); !ok || id.Name != "x" {
		t.Fatalf("field 0 value = %#v, want IdentExpr(x)", sl.Fields[0].Value)
	}
}

func TestRemovedSyntax(t *testing.T) {
	for _, body := range []string{
		"while a == b {}",
		"while true {}",
		"switch a { case 1: 2 }",
		"if a { case 1: 2; default: 3 }",
		"let x ?u32 = none",
		"let x = List[?u32].new",
		"let x = y[1:2]",
		"let x = y[:]",
		"if let x = y {}",
	} {
		src := "package a\nfn f(a u32, b u32) {\n    " + body + "\n}\nfn g() {}\n"
		sm := span.NewSourceMap()
		diags := &span.DiagBag{}
		file := Parse(sm.AddFile("t.slc", src), src, diags)
		if !diags.HasErrors() {
			t.Errorf("%q was accepted", body)
		}
		if n := len(file.Decls); n < 2 {
			t.Errorf("%q: parser did not recover, got %d declarations", body, n)
		}
	}
	parseOK(t, "package a\nfn f(while u32, default u32) u32 {\n    let switch = while + default\n    switch\n}\n")
}

// A separator where a member is expected, an arm that does not start with an
// expression, or a missing name in a list must not stall the parser.
func TestMemberRecoveryMakesProgress(t *testing.T) {
	for _, src := range []string{
		"extern \"C\" {\n    fn a(), fn b()\n}",
		"interface I {\n    fn a(), fn b()\n}",
		"fn f() {\n    let s = S{; a: 1}\n}",
		"extern fn a(v i32) i32\nextern fn b(x u32, y u32) u32",
		"extern \"C\" fn a(x u32, y u32) u32",
		"fn f(n u32) u32 {\n    if {\n    n > 1 => 7\n    else: 0\n    }\n}",
		"fn f(n u32) u32 {\n    if {\n    ) => 7\n    _ => 0\n    }\n}",
		"fn f(n u32) u32 {\n    if n {\n    1 => 7\n    else: 0\n    }\n}",
		"fn f(n E) u32 {\n    if n {\n    .A(fn) => 7\n    _ => 0\n    }\n}",
	} {
		full := "package a\n" + src + "\nfn g() {}\n"
		diags := &span.DiagBag{}
		done := make(chan *ast.File, 1)
		go func() { done <- Parse(span.NewSourceMap().AddFile("t.slc", full), full, diags) }()
		select {
		case file := <-done:
			if !diags.HasErrors() {
				t.Errorf("%q was accepted", src)
			}
			last, ok := file.Decls[len(file.Decls)-1].(*ast.FnDecl)
			if !ok || last.Name != "g" {
				t.Errorf("%q: parser did not recover", src)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("%q: parser stalled", src)
		}
	}
}
