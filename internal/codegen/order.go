package codegen

import (
	"fmt"
	"strings"

	"silica/internal/hir"
)

// C does not define the order in which it evaluates the arguments of a call, and GCC and
// Clang differ. Silica evaluates them from left to right, so an argument goes to a temporary
// value when another one can change what it reads, or can see what it changes.

// hasEffect reports whether evaluating ex may change something. It is true for each kind of
// expression that it does not know.
func hasEffect(ex hir.Expr) bool {
	switch x := ex.(type) {
	case nil, *hir.IntLitExpr, *hir.FloatLitExpr, *hir.StringLitExpr, *hir.CharLitExpr, *hir.BoolLitExpr, *hir.NoneExpr,
		*hir.IdentExpr, *hir.FnRefExpr, *hir.EnumLitExpr, *hir.SizeOfExpr, *hir.OffsetOfExpr:
		return false
	case *hir.UnaryExpr:
		return hasEffect(x.Operand)
	case *hir.BinaryExpr:
		return hasEffect(x.Left) || hasEffect(x.Right)
	case *hir.ConvertExpr:
		return hasEffect(x.Src)
	case *hir.FieldExpr:
		return hasEffect(x.Target)
	case *hir.PtrFieldExpr:
		return hasEffect(x.Ptr)
	case *hir.TupleIndexExpr:
		return hasEffect(x.Target)
	case *hir.IndexExpr:
		return hasEffect(x.Target) || hasEffect(x.Index)
	case *hir.SliceRangeExpr:
		return hasEffect(x.Target) || hasEffect(x.Lo) || hasEffect(x.Hi)
	case *hir.UnionWrapExpr:
		return hasEffect(x.Value)
	case *hir.NarrowMemberExpr:
		return hasEffect(x.Base)
	case *hir.BuiltinExpr:
		return anyEffect(x.Args)
	case *hir.MathOpExpr:
		return anyEffect(x.Args)
	case *hir.TupleLitExpr:
		return anyEffect(x.Elems)
	case *hir.ArrayLitExpr:
		return anyEffect(x.Elems)
	}
	return true
}

func anyEffect(exprs []hir.Expr) bool {
	for _, ex := range exprs {
		if hasEffect(ex) {
			return true
		}
	}
	return false
}

// isFixed reports whether no other expression can change the value of ex.
func isFixed(ex hir.Expr) bool {
	switch x := ex.(type) {
	case nil, *hir.IntLitExpr, *hir.FloatLitExpr, *hir.StringLitExpr, *hir.CharLitExpr, *hir.BoolLitExpr, *hir.NoneExpr,
		*hir.FnRefExpr, *hir.EnumLitExpr, *hir.SizeOfExpr, *hir.OffsetOfExpr:
		return true
	case *hir.ConvertExpr:
		return isFixed(x.Src)
	case *hir.IdentExpr:
		// the temporary values of splitOperands
		return strings.HasPrefix(x.Name, "__op_")
	}
	return false
}

// isFixedPlace reports whether ex is a variable or a field of one, whose address is fixed.
func isFixedPlace(ex hir.Expr) bool {
	switch x := ex.(type) {
	case *hir.IdentExpr:
		return true
	case *hir.FieldExpr:
		return isFixedPlace(x.Target)
	case *hir.TupleIndexExpr:
		return isFixedPlace(x.Target)
	}
	return false
}

// evalOrder holds the operands of a call that must go to temporary values.
type evalOrder struct {
	operands []hir.Expr
	keep     []bool
}

func newEvalOrder(operands []hir.Expr) evalOrder {
	o := evalOrder{operands: operands, keep: make([]bool, len(operands))}
	if !anyEffect(operands) {
		return o
	}
	// the last operand that is not fixed may stay in the call
	last := -1
	for i, ex := range operands {
		if !isFixed(ex) {
			last = i
		}
	}
	for i, ex := range operands {
		o.keep[i] = i < last && !isFixed(ex)
	}
	return o
}

// keepOrder returns the C expression s of operand i, or a temporary value of it.
func (e *emitter) keepOrder(o evalOrder, i int, s string, temps *[]tempDrop) string {
	if !o.keep[i] {
		return s
	}
	addr := strings.TrimLeft(s, "(")
	if strings.HasPrefix(addr, "&__arg_") || strings.HasPrefix(addr, "&") && isFixedPlace(o.operands[i]) {
		return s
	}
	tmp := e.nextTemp("op")
	*temps = append(*temps, tempDrop{decl: fmt.Sprintf("__auto_type %s = %s", tmp, s), name: tmp})
	return tmp
}

// splitOperands gives the scalar operands of a built-in operation, which can become a C call,
// temporary values where the order needs them. The operation it returns reads those.
func (e *emitter) splitOperands(ex hir.Expr) ([]tempDrop, hir.Expr) {
	var temps []tempDrop
	split := func(args []hir.Expr) []hir.Expr {
		order := newEvalOrder(args)
		res := args
		for i, a := range args {
			t := a.ExprType()
			if !order.keep[i] || t == nil || !isScalar(t) {
				continue
			}
			if len(temps) == 0 {
				res = append([]hir.Expr(nil), args...)
			}
			tmp := e.nextTemp("op")
			temps = append(temps, tempDrop{decl: fmt.Sprintf("%s = %s", e.cDecl(t, tmp), e.emitExpr(a)), name: tmp})
			res[i] = &hir.IdentExpr{Name: tmp, IsLocal: true, Type: t, Span: a.ExprSpan()}
		}
		return res
	}
	if t := ex.ExprType(); t != nil && t.Kind == hir.TypeArray {
		return nil, ex
	}
	switch x := ex.(type) {
	case *hir.BuiltinExpr:
		cp := *x
		cp.Args = split(x.Args)
		ex = &cp
	case *hir.MathOpExpr:
		cp := *x
		cp.Args = split(x.Args)
		ex = &cp
	case *hir.VecOpExpr:
		cp := *x
		cp.Args = split(x.Args)
		ex = &cp
	case *hir.CollOpExpr:
		cp := *x
		cp.Args = split(x.Args)
		ex = &cp
	case *hir.StringOpExpr:
		cp := *x
		cp.Args = split(x.Args)
		ex = &cp
	case *hir.EndianMemOpExpr:
		cp := *x
		cp.Args = split(x.Args)
		ex = &cp
	}
	return temps, ex
}

func isScalar(t *hir.Type) bool {
	switch t.Kind {
	case hir.TypeBool, hir.TypeInt, hir.TypeFloat, hir.TypeEndian, hir.TypePtr:
		return !t.Untyped
	}
	return false
}
