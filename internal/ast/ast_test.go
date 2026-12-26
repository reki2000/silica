package ast

import (
	"testing"

	"silica/internal/span"
)

func TestEnumStringMethods(t *testing.T) {
	modes := map[ParamMode]string{
		ModeRead:      "read",
		ModeMut:       "mut",
		ModeMove:      "move",
		ParamMode(99): "read",
	}
	for m, want := range modes {
		if got := m.String(); got != want {
			t.Errorf("ParamMode(%d).String() = %q, want %q", m, got, want)
		}
	}

	assignOps := map[AssignOp]string{
		AssignEq:      "=",
		AssignPlusEq:  "+=",
		AssignMinusEq: "-=",
		AssignPipeEq:  "|=",
		AssignAmpEq:   "&=",
		AssignCaretEq: "^=",
		AssignOp(99):  "=",
	}
	for op, want := range assignOps {
		if got := op.String(); got != want {
			t.Errorf("AssignOp(%d).String() = %q, want %q", op, got, want)
		}
	}

	unaryOps := map[UnaryOp]string{
		UnaryNeg:       "-",
		UnaryNot:       "!",
		UnaryBitNot:    "~",
		UnaryAddrOf:    "&",
		UnaryAddrOfMut: "&mut",
		UnaryDeref:     "*",
		UnaryMove:      "move",
		UnaryOp(99):    "",
	}
	for op, want := range unaryOps {
		if got := op.String(); got != want {
			t.Errorf("UnaryOp(%d).String() = %q, want %q", op, got, want)
		}
	}

	binOps := map[BinaryOp]string{
		BinMul:       "*",
		BinDiv:       "/",
		BinMod:       "%",
		BinAdd:       "+",
		BinSub:       "-",
		BinShl:       "<<",
		BinShr:       ">>",
		BinBitAnd:    "&",
		BinBitXor:    "^",
		BinBitOr:     "|",
		BinEq:        "==",
		BinNe:        "!=",
		BinLt:        "<",
		BinLe:        "<=",
		BinGt:        ">",
		BinGe:        ">=",
		BinLogAnd:    "&&",
		BinLogOr:     "||",
		BinaryOp(99): "",
	}
	for op, want := range binOps {
		if got := op.String(); got != want {
			t.Errorf("BinaryOp(%d).String() = %q, want %q", op, got, want)
		}
	}

	asmDirs := map[AsmDir]string{
		AsmIn:      "in",
		AsmOut:     "out",
		AsmInOut:   "inout",
		AsmLateOut: "lateout",
		AsmDir(99): "in",
	}
	for d, want := range asmDirs {
		if got := d.String(); got != want {
			t.Errorf("AsmDir(%d).String() = %q, want %q", d, got, want)
		}
	}
}

func TestASTNodeInterfacesAndSpans(t *testing.T) {
	sp := span.Span{File: 1, Start: 10, End: 25}

	decls := []Decl{
		&ConstDecl{Pub: true, Name: "C", Span: sp},
		&StructDecl{Name: "S", TypeParams: []string{"T"}, Span: sp},
		&EnumDecl{Name: "E", Span: sp},
		&BitStructDecl{Name: "B", Span: sp},
		&ViewDecl{Name: "V", Span: sp},
		&InterfaceDecl{Name: "I", Span: sp},
		&ImplDecl{TargetName: "S", Span: sp},
		&FnDecl{Name: "F", IsExprBody: true, Span: sp},
		&ExternBlock{ABI: "C", Span: sp},
	}
	for _, d := range decls {
		if d.NodeSpan() != sp {
			t.Errorf("decl %T NodeSpan() = %v, want %v", d, d.NodeSpan(), sp)
		}
	}

	types := []TypeExpr{
		&NamedType{Name: "u32", Span: sp},
		&ArrayType{Len: "4", Span: sp},
		&SliceType{Mutable: true, Span: sp},
		&PtrType{Mutable: false, Span: sp},
		&TupleType{Span: sp},
		&UnionType{Span: sp},
		&OptionType{Span: sp},
	}
	for _, ty := range types {
		if ty.NodeSpan() != sp {
			t.Errorf("type %T NodeSpan() = %v, want %v", ty, ty.NodeSpan(), sp)
		}
	}

	stmts := []Stmt{
		&LetStmt{Name: "x", Span: sp},
		&VarStmt{Name: "y", Span: sp},
		&LetTupleStmt{Names: []string{"a", "b"}, Span: sp},
		&ReturnStmt{Span: sp},
		&BecomeStmt{Span: sp},
		&BreakStmt{Span: sp},
		&ContinueStmt{Span: sp},
		&WhileStmt{Span: sp},
		&ForInStmt{ValVar: "i", Span: sp},
		&ForClauseStmt{Span: sp},
		&AssignStmt{Op: AssignEq, Span: sp},
		&ExprStmt{Span: sp},
	}
	for _, s := range stmts {
		if s.NodeSpan() != sp {
			t.Errorf("stmt %T NodeSpan() = %v, want %v", s, s.NodeSpan(), sp)
		}
	}

	exprs := []Expr{
		&IdentExpr{Name: "x", Span: sp},
		&SelfExpr{Span: sp},
		&IntLitExpr{Raw: "1", Span: sp},
		&FloatLitExpr{Raw: "1.0", Span: sp},
		&StringLitExpr{Value: "a", Raw: `"a"`, Span: sp},
		&CharLitExpr{Value: 'a', Raw: `'a'`, Span: sp},
		&BoolLitExpr{Value: true, Span: sp},
		&NoneExpr{Span: sp},
		&TypeArgExpr{Span: sp},
		&UnaryExpr{Op: UnaryNeg, Span: sp},
		&BinaryExpr{Op: BinAdd, Span: sp},
		&CoalesceExpr{Span: sp},
		&TypeTestExpr{Span: sp},
		&RangeExpr{Inclusive: true, Span: sp},
		&CallExpr{Span: sp},
		&FieldExpr{Field: "f", Span: sp},
		&PtrFieldExpr{Field: "f", FieldSpan: sp, Span: sp},
		&MethodCallExpr{Method: "m", Span: sp},
		&TypeAssocExpr{Member: "new", Span: sp},
		&IndexExpr{Span: sp},
		&SliceExpr{Span: sp},
		&TupleIndexExpr{Index: 0, IndexText: "0", Span: sp},
		&CascadeExpr{Span: sp},
		&StructLitExpr{Name: "S", Span: sp},
		&ArrayLitExpr{Span: sp},
		&TupleLitExpr{Span: sp},
		&BlockExpr{Span: sp},
		&IfExpr{Span: sp},
		&SwitchExpr{Span: sp},
		&UnsafeExpr{Span: sp},
		&AsmExpr{Template: "nop", Span: sp},
	}
	for _, e := range exprs {
		if e.NodeSpan() != sp {
			t.Errorf("expr %T NodeSpan() = %v, want %v", e, e.NodeSpan(), sp)
		}
	}

	pats := []Pattern{
		&BitPattern{Span: sp},
		&IntPattern{Val: "0", Span: sp},
		&EnumPattern{EnumName: "E", VariantName: "V", Bindings: []string{"x"}, Span: sp},
		&SomePattern{Binding: "v", Span: sp},
		&NonePattern{Span: sp},
		&TypePattern{Span: sp},
		&WildcardPattern{Span: sp},
	}
	for _, p := range pats {
		if p.NodeSpan() != sp {
			t.Errorf("pattern %T NodeSpan() = %v, want %v", p, p.NodeSpan(), sp)
		}
	}

	aux := []Node{
		&File{Span: sp},
		&ImportDecl{Span: sp},
		&Attr{Span: sp},
		&FieldDecl{Span: sp},
		&EnumVariant{Span: sp},
		&BitField{Span: sp},
		&ViewField{Span: sp},
		&FnSig{Span: sp},
		&Param{Span: sp},
		&TypeArg{Span: sp},
		&CallArg{Span: sp},
		&CascadeStep{Span: sp},
		&StructLitField{Span: sp},
		&SwitchArm{Span: sp},
		&AsmOperand{Span: sp},
		&BitSeg{Span: sp},
	}
	for _, n := range aux {
		if n.NodeSpan() != sp {
			t.Errorf("node %T NodeSpan() = %v, want %v", n, n.NodeSpan(), sp)
		}
	}
}
