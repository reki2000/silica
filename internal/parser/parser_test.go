package parser

import (
	"strings"
	"testing"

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

func TestTopLevelDeclsAndTypes(t *testing.T) {
	src := `package sm83
import std.io
import cpu.alu;

@repr(c)
@export("flutter")
@savestate
@noncopy
pub struct Regs {
    a: u8,
    f: Flags,
    pc: u16,
    mem: Own<Own<u8>>,
    buf: [u8; 256],
    ro: []u8,
    rw: mut []u8,
    pc_ptr: *const u16,
    mut_ptr: *mut u8,
    pair: (u8, u16),
}

pub enum AluOp {
    Add = 0,
    Sub = 1,
    Neg = -1,
}

pub bitstruct Flags : u8 {
    z: u1[7],
    n: u1[6],
    h: u1[5],
    c: u1[4],
    _: u4[3:0] = 0,
}

view AluView of GameBoy {
    inout a,
    inout f,
    in b,
    inout regs as RegsView,
}

interface Stepper {
    fn step(self: inout Self) -> u32;
    fn reset<T: Copy>(self, val: T);
}

impl Stepper for GameBoy {
    fn step(self: inout Self) -> u32 {
        return 4;
    }
    fn reset<T: Copy>(self, val: T) {
    }
}

extern "C" {
    fn malloc(sz: usize) -> *mut void;
    fn free(p: *mut void);
}

pub unsafe fn raw_peek(p: *const u8) -> u8 {
    return *p;
}
`
	f := parseOK(t, src)
	if f.Package != "sm83" {
		t.Fatalf("package = %q, want sm83", f.Package)
	}
	if len(f.Imports) != 2 {
		t.Fatalf("imports = %d, want 2", len(f.Imports))
	}
	if strings.Join(f.Imports[0].Path, ".") != "std.io" {
		t.Fatalf("import[0] = %v", f.Imports[0].Path)
	}
	if strings.Join(f.Imports[1].Path, ".") != "cpu.alu" {
		t.Fatalf("import[1] = %v", f.Imports[1].Path)
	}
	if len(f.Decls) != 8 {
		t.Fatalf("decls = %d, want 8", len(f.Decls))
	}

	sd := f.Decls[0].(*ast.StructDecl)
	if !sd.Pub || sd.Name != "Regs" || len(sd.Attrs) != 4 || len(sd.Fields) != 10 {
		t.Fatalf("unexpected StructDecl: %+v", sd)
	}
	if sd.Attrs[1].Name != "export" {
		t.Fatalf("attr[1].Name = %q", sd.Attrs[1].Name)
	}
	if sLit, ok := sd.Attrs[1].Args[0].(*ast.StringLitExpr); !ok || sLit.Value != "flutter" {
		t.Fatalf("attr[1].Args[0] = %#v", sd.Attrs[1].Args[0])
	}
	// Check nested Own<Own<u8>> parsed properly despite `>>` token.
	ownOuter := sd.Fields[3].Type.(*ast.NamedType)
	if ownOuter.Name != "Own" || len(ownOuter.TypeArgs) != 1 {
		t.Fatalf("ownOuter = %+v", ownOuter)
	}
	ownInner := ownOuter.TypeArgs[0].Type.(*ast.NamedType)
	if ownInner.Name != "Own" || ownInner.TypeArgs[0].Type.(*ast.NamedType).Name != "u8" {
		t.Fatalf("ownInner = %+v", ownInner)
	}
	// Check array, slices, pointers, tuple.
	if arr, ok := sd.Fields[4].Type.(*ast.ArrayType); !ok || arr.Len != "256" {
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

	ed := f.Decls[1].(*ast.EnumDecl)
	if ed.Name != "AluOp" || len(ed.Variants) != 3 || !ed.Variants[2].HasValue {
		t.Fatalf("unexpected EnumDecl: %+v", ed)
	}

	bs := f.Decls[2].(*ast.BitStructDecl)
	if bs.Name != "Flags" || len(bs.Fields) != 5 {
		t.Fatalf("unexpected BitStructDecl: %+v", bs)
	}
	pad := bs.Fields[4]
	if pad.Name != "_" || !pad.HasRange || pad.MSB != "3" || pad.LSB != "0" || !pad.HasFixedVal || pad.FixedVal != "0" {
		t.Fatalf("unexpected BitField pad: %+v", pad)
	}

	vd := f.Decls[3].(*ast.ViewDecl)
	if vd.Name != "AluView" || vd.Target != "GameBoy" || len(vd.Fields) != 4 {
		t.Fatalf("unexpected ViewDecl: %+v", vd)
	}
	if vd.Fields[3].Mode != ast.ModeInout || vd.Fields[3].SubView != "RegsView" {
		t.Fatalf("unexpected ViewField[3]: %+v", vd.Fields[3])
	}

	id := f.Decls[4].(*ast.InterfaceDecl)
	if id.Name != "Stepper" || len(id.Methods) != 2 || len(id.Methods[1].TypeParams) != 1 || id.Methods[1].TypeParams[0].Bound != "Copy" {
		t.Fatalf("unexpected InterfaceDecl: %+v", id)
	}

	implD := f.Decls[5].(*ast.ImplDecl)
	if implD.InterfaceName != "Stepper" || implD.TargetName != "GameBoy" || len(implD.Methods) != 2 {
		t.Fatalf("unexpected ImplDecl: %+v", implD)
	}

	ext := f.Decls[6].(*ast.ExternBlock)
	if ext.ABI != "C" || len(ext.Sigs) != 2 {
		t.Fatalf("unexpected ExternBlock: %+v", ext)
	}

	fn := f.Decls[7].(*ast.FnDecl)
	if !fn.Pub || !fn.Unsafe || fn.Name != "raw_peek" {
		t.Fatalf("unexpected FnDecl: %+v", fn)
	}
}

func TestDisambiguationAndOperators(t *testing.T) {
	src := `package test
fn disambig(a: Box, b: u16, c: u16, d: u16, x: u8, v: u16, arr: []u8, buf: mut []u8) -> u16 {
    let cmp1 = a.x < b && c > d;
    let cmp2 = a.x < b >> 1;
    let nested_gen = helper_gen<Own<Own<u8>>, u16>(x);
    let z = x.zx<u16>();
    let t = v.trunc<u8>();
    let bc = @bitcast<u16>(v);
    let ca = @carry_at<3>(x, 1, 0);
    let cc = @concat(x, t);
    let alu = @alu_add(x, 1, 0);
    let alus = @alu_sub(x, 1, 0);
    var v1 = vec<u8, 16>.splat(0);
    let v2 = vec<u8, 16>.load(arr);
    let sw = v2.swizzle_dyn(v1);
    let be = u16be.from(v);
    let nat = be.native();
    v1.store(inout buf);

    let arith = (x +% 1 -% 2 *% 3 +| 4 -| 5) <<% 1 >>% 1;
    let ptr = &mut v1;
    let ref = &v2;
    let neg = -1;
    let bitnot = ~x;
    let lnot = !true;

    var w: u16 = 0;
    w[15:8] = t;
    w[7] = 1;
    w +%= 1;
    w -%= 1;
    w += 1;
    w -= 1;
    w |= 2;
    w &= 3;
    w ^= 4;

    if a.x < b {
        return 1;
    } else if a == Box {
        return 2;
    } else {
        return 3;
    }

    let p = Box { x: 42 };
    let arr_lit = [1, 2, 3, ];
    while w < 10 {
        if w == 5 {
            break;
        }
        w += 1;
        continue;
    }
    return bc +% z;
}
`
	f := parseOK(t, src)
	fn := f.Decls[0].(*ast.FnDecl)

	// Verify cmp1 is (a.x < b) && (c > d)
	cmp1 := fn.Body.Stmts[0].(*ast.LetStmt).Init.(*ast.BinaryExpr)
	if cmp1.Op != ast.BinLogAnd {
		t.Fatalf("cmp1 op = %v, want &&", cmp1.Op)
	}
	lhsCmp := cmp1.Left.(*ast.BinaryExpr)
	rhsCmp := cmp1.Right.(*ast.BinaryExpr)
	if lhsCmp.Op != ast.BinLt || rhsCmp.Op != ast.BinGt {
		t.Fatalf("cmp1 sides = %v, %v", lhsCmp.Op, rhsCmp.Op)
	}

	// Verify cmp2 is a.x < (b >> 1)
	cmp2 := fn.Body.Stmts[1].(*ast.LetStmt).Init.(*ast.BinaryExpr)
	if cmp2.Op != ast.BinLt || cmp2.Right.(*ast.BinaryExpr).Op != ast.BinShr {
		t.Fatalf("cmp2 = %#v", cmp2)
	}

	// Verify helper_gen<Own<Own<u8>>, u16>(x)
	ng := fn.Body.Stmts[2].(*ast.LetStmt).Init.(*ast.CallExpr)
	if len(ng.TypeArgs) != 2 || ng.TypeArgs[1].Type.(*ast.NamedType).Name != "u16" {
		t.Fatalf("nested_gen = %+v", ng)
	}

	// Verify x.zx<u16>()
	zx := fn.Body.Stmts[3].(*ast.LetStmt).Init.(*ast.MethodCallExpr)
	if zx.Method != "zx" || len(zx.TypeArgs) != 1 || zx.TypeArgs[0].Type.(*ast.NamedType).Name != "u16" {
		t.Fatalf("zx = %+v", zx)
	}

	// Verify @bitcast<u16>(v) and @carry_at<3>(x, 1, 0)
	bc := fn.Body.Stmts[5].(*ast.LetStmt).Init.(*ast.BuiltinExpr)
	if bc.Name != "bitcast" || len(bc.TypeArgs) != 1 || bc.TypeArgs[0].Type.(*ast.NamedType).Name != "u16" {
		t.Fatalf("bc = %+v", bc)
	}
	ca := fn.Body.Stmts[6].(*ast.LetStmt).Init.(*ast.BuiltinExpr)
	if ca.Name != "carry_at" || len(ca.TypeArgs) != 1 || !ca.TypeArgs[0].IsInt || ca.TypeArgs[0].IntLit != "3" || len(ca.Args) != 3 {
		t.Fatalf("ca = %+v", ca)
	}

	// Verify vec<u8, 16>.splat(0) and u16be.from(v)
	splat := fn.Body.Stmts[10].(*ast.VarStmt).Init.(*ast.TypeAssocCallExpr)
	if splat.Method != "splat" || splat.Type.(*ast.NamedType).Name != "vec" || len(splat.Type.(*ast.NamedType).TypeArgs) != 2 {
		t.Fatalf("splat = %+v", splat)
	}
	be := fn.Body.Stmts[13].(*ast.LetStmt).Init.(*ast.TypeAssocCallExpr)
	if be.Method != "from" || be.Type.(*ast.NamedType).Name != "u16be" {
		t.Fatalf("be = %+v", be)
	}

	// Verify inout call arg
	storeCall := fn.Body.Stmts[15].(*ast.ExprStmt).Expr.(*ast.MethodCallExpr)
	if storeCall.Args[0].Mode != ast.ModeInout {
		t.Fatalf("store arg mode = %v, want inout", storeCall.Args[0].Mode)
	}

	// Verify LHS bit-slice and bit-index assignment
	sliceAssign := fn.Body.Stmts[23].(*ast.AssignStmt)
	if sl, ok := sliceAssign.LHS.(*ast.SliceExpr); !ok || sl.Hi.(*ast.IntLitExpr).Raw != "15" || sl.Lo.(*ast.IntLitExpr).Raw != "8" {
		t.Fatalf("sliceAssign LHS = %#v", sliceAssign.LHS)
	}
	idxAssign := fn.Body.Stmts[24].(*ast.AssignStmt)
	if ix, ok := idxAssign.LHS.(*ast.IndexExpr); !ok || ix.Index.(*ast.IntLitExpr).Raw != "7" {
		t.Fatalf("idxAssign LHS = %#v", idxAssign.LHS)
	}
}

func TestAsmAndCallArgModes(t *testing.T) {
	src := `package low
fn rdtsc_and_add(x: u32, y: inout u32, owned: move Own<u8>) -> u32 {
    var out_val: u32 = 0;
    unsafe {
        asm!("add %1, %0", in("eax") x, out("eax") out_val, options(nostack, preserves_flags),);
    }
    helper(x, inout y, move owned);
    return out_val;
}
`
	f := parseOK(t, src)
	fn := f.Decls[0].(*ast.FnDecl)
	uns := fn.Body.Stmts[1].(*ast.ExprStmt).Expr.(*ast.UnsafeExpr)
	asm := uns.Body.Stmts[0].(*ast.ExprStmt).Expr.(*ast.AsmExpr)
	if asm.Template != "add %1, %0" {
		t.Fatalf("asm.Template = %q", asm.Template)
	}
	if len(asm.Operands) != 2 || asm.Operands[0].Dir != ast.AsmIn || asm.Operands[0].Constraint != "eax" ||
		asm.Operands[1].Dir != ast.AsmOut || asm.Operands[1].Constraint != "eax" {
		t.Fatalf("asm.Operands = %+v", asm.Operands)
	}
	if len(asm.Options) != 2 || asm.Options[0] != "nostack" || asm.Options[1] != "preserves_flags" {
		t.Fatalf("asm.Options = %v", asm.Options)
	}

	call := fn.Body.Stmts[2].(*ast.ExprStmt).Expr.(*ast.CallExpr)
	if call.Args[0].Mode != ast.ModeIn || call.Args[1].Mode != ast.ModeInout || call.Args[2].Mode != ast.ModeMove {
		t.Fatalf("call arg modes = %+v", call.Args)
	}
}

func TestInterpAndBecomeSnippet(t *testing.T) {
	src := `package interp
@cc(interp)
fn op_nop(gb: *mut GameBoy, cycles: u32) -> u32 {
    if cycles >= 1000 {
        return cycles;
    }
    let next_op = unsafe { *gb.mem };
    become dispatch(gb, cycles + 4, next_op);
}
`
	f := parseOK(t, src)
	fn := f.Decls[0].(*ast.FnDecl)
	if len(fn.Attrs) != 1 || fn.Attrs[0].Name != "cc" {
		t.Fatalf("attrs = %+v", fn.Attrs)
	}
	if fn.Attrs[0].Args[0].(*ast.IdentExpr).Name != "interp" {
		t.Fatalf("cc arg = %#v", fn.Attrs[0].Args[0])
	}
	bec := fn.Body.Stmts[2].(*ast.BecomeStmt)
	call := bec.Call.(*ast.CallExpr)
	if call.Callee.(*ast.IdentExpr).Name != "dispatch" || len(call.Args) != 3 {
		t.Fatalf("become call = %+v", call)
	}
}

func TestSM83AndMatchPatterns(t *testing.T) {
	src := `package sm83
import std.mem

bitstruct Flags : u8 {
    z: u1[7],
    n: u1[6],
    h: u1[5],
    c: u1[4],
    _: u4[3:0] = 0,
}

enum Reg {
    B,
    C,
    A,
}

fn decode(op: u8, addr: u16, r: Reg, signed_val: i8) -> u8 {
    let bank_byte = match addr {
        0x0000..=0x3FFF => 0,
        0x4000..=0x7FFF => 1,
        else => 2,
    };

    let reg_idx = match r {
        Reg.B => 0,
        Reg.C => 1,
        _ => 7,
    };

    let sign_cls = match signed_val {
        -128..=-1 => 1,
        0 => 0,
        _ => 2,
    };

    match op {
        0b[01, dst: u3, src: u3] => {
            return dst +% src +% bank_byte;
        }
        0b[10??, _: u4] => {
            return reg_idx +% sign_cls;
        },
        _ => 0xFF,
    }
}
`
	f := parseOK(t, src)
	fn := f.Decls[2].(*ast.FnDecl)

	// Range match
	m1 := fn.Body.Stmts[0].(*ast.LetStmt).Init.(*ast.MatchExpr)
	ip := m1.Arms[0].Pattern.(*ast.IntPattern)
	if !ip.HasRange || ip.Val != "0x0000" || ip.EndVal != "0x3FFF" {
		t.Fatalf("IntPattern = %+v", ip)
	}
	if !m1.Arms[2].Pattern.(*ast.WildcardPattern).IsElse {
		t.Fatalf("expected else wildcard")
	}

	// Enum match
	m2 := fn.Body.Stmts[1].(*ast.LetStmt).Init.(*ast.MatchExpr)
	ep := m2.Arms[0].Pattern.(*ast.EnumPattern)
	if ep.EnumName != "Reg" || ep.VariantName != "B" {
		t.Fatalf("EnumPattern = %+v", ep)
	}

	// Negative range match
	m3 := fn.Body.Stmts[2].(*ast.LetStmt).Init.(*ast.MatchExpr)
	np := m3.Arms[0].Pattern.(*ast.IntPattern)
	if !np.HasRange || np.Val != "-128" || np.EndVal != "-1" {
		t.Fatalf("negative IntPattern = %+v", np)
	}

	// BitPattern match (also tests block arm without comma + block arm with comma + tail expr)
	m4 := fn.Body.TailExpr.(*ast.MatchExpr)
	bp1 := m4.Arms[0].Pattern.(*ast.BitPattern)
	if len(bp1.Segments) != 3 ||
		bp1.Segments[0].Kind != ast.BitSegLit || bp1.Segments[0].Bits != "01" ||
		bp1.Segments[1].Kind != ast.BitSegBind || bp1.Segments[1].Name != "dst" || bp1.Segments[1].Type.(*ast.NamedType).Name != "u3" ||
		bp1.Segments[2].Kind != ast.BitSegBind || bp1.Segments[2].Name != "src" {
		t.Fatalf("bp1 = %+v", bp1)
	}
	bp2 := m4.Arms[1].Pattern.(*ast.BitPattern)
	if len(bp2.Segments) != 2 ||
		bp2.Segments[0].Kind != ast.BitSegLit || bp2.Segments[0].Bits != "10??" ||
		bp2.Segments[1].Kind != ast.BitSegWild || bp2.Segments[1].Name != "_" || bp2.Segments[1].Type.(*ast.NamedType).Name != "u4" {
		t.Fatalf("bp2 = %+v", bp2)
	}
}

func TestErrorRecoveryE0101(t *testing.T) {
	src := `package broken

struct Bad {
    x: u8
    y: u16,
}

fn first() -> u8 {
    let a = ;
    let b = 1 + 2
    let c = 3;
    return c;
}

fn second() -> u8 {
    return 42;
}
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
	fn2, ok := file.Decls[2].(*ast.FnDecl)
	if !ok || fn2.Name != "second" {
		t.Fatalf("expected third decl to be fn second, got %#v", file.Decls[2])
	}
}

func TestSelfModesGenericStructAndBlockStmtSemicolons(t *testing.T) {
	src := `package extra

struct AluFlags<T> {
    val: T,
    c: u1,
}

impl GameBoy {
    fn a(self) -> u8 { return self.a; }
    fn b(self: in Self) -> u8 { return self.a; }
    fn c(self: inout Self, delta: u8) { self.a +%= delta; }
    fn d(self: move Self) {}
}

fn block_stmts(x: u8) -> u8 {
    if x > 0 {
        let _y = 1;
    }
    match x {
        0 => { let _z = 2; }
        _ => {}
    }
    unsafe {
        let _w = 3;
    }
    let ch = 'A';
    let esc = '\x7f';
    let blk = {
        let t = 10;
        t + 5
    };
    return blk;
}
`
	f := parseOK(t, src)
	if len(f.Decls) != 3 {
		t.Fatalf("decls = %d, want 3", len(f.Decls))
	}
	sd := f.Decls[0].(*ast.StructDecl)
	if len(sd.TypeParams) != 1 || sd.TypeParams[0].Name != "T" {
		t.Fatalf("AluFlags TypeParams = %+v", sd.TypeParams)
	}
	implD := f.Decls[1].(*ast.ImplDecl)
	if len(implD.Methods) != 4 {
		t.Fatalf("methods = %d, want 4", len(implD.Methods))
	}
	if !implD.Methods[0].Params[0].IsSelf || implD.Methods[0].Params[0].Mode != ast.ModeIn || implD.Methods[0].Params[0].HasExplicitMode {
		t.Fatalf("method[0] self = %+v", implD.Methods[0].Params[0])
	}
	if !implD.Methods[1].Params[0].IsSelf || implD.Methods[1].Params[0].Mode != ast.ModeIn || !implD.Methods[1].Params[0].HasExplicitMode {
		t.Fatalf("method[1] self = %+v", implD.Methods[1].Params[0])
	}
	if !implD.Methods[2].Params[0].IsSelf || implD.Methods[2].Params[0].Mode != ast.ModeInout {
		t.Fatalf("method[2] self = %+v", implD.Methods[2].Params[0])
	}
	if !implD.Methods[3].Params[0].IsSelf || implD.Methods[3].Params[0].Mode != ast.ModeMove {
		t.Fatalf("method[3] self = %+v", implD.Methods[3].Params[0])
	}

	fn := f.Decls[2].(*ast.FnDecl)
	if len(fn.Body.Stmts) != 7 {
		t.Fatalf("block_stmts count = %d, want 7", len(fn.Body.Stmts))
	}
	ch := fn.Body.Stmts[3].(*ast.LetStmt).Init.(*ast.CharLitExpr)
	esc := fn.Body.Stmts[4].(*ast.LetStmt).Init.(*ast.CharLitExpr)
	if ch.Value != 'A' || esc.Value != 0x7f {
		t.Fatalf("char lits = %q, %q", ch.Value, esc.Value)
	}
	blk := fn.Body.Stmts[5].(*ast.LetStmt).Init.(*ast.BlockExpr)
	if len(blk.Stmts) != 1 || blk.TailExpr == nil {
		t.Fatalf("blk = %+v", blk)
	}
}
