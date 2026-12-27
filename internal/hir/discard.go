package hir

import (
	"fmt"

	"silica/internal/ast"
)

// checkStmtExpr checks an expression whose value is discarded.
func (c *checker) checkStmtExpr(e ast.Expr) Expr {
	saved := c.stmtExpr
	c.stmtExpr = e
	res := c.checkExprVal(e, nil, false)
	c.stmtExpr = saved
	c.checkDiscard(res, e)
	return res
}

// checkDiscard rejects discarded values that indicate a mistake: a result that may hold an
// error, and an expression that does nothing.
func (c *checker) checkDiscard(e Expr, src ast.Expr) {
	switch e.(type) {
	case *BlockExpr, *IfExpr, *SwitchExpr, *UnsafeExpr, *ScopeExpr, *CascadeExpr, *AsmExpr, *DivergeExpr, *ErrorExpr, *MoveExpr:
		return // nested tails are checked where their block is
	}
	t := e.ExprType()
	if t == nil || t.Kind == TypeError {
		return
	}
	if call, ok := e.(*CallExpr); ok && call.SpawnResult != nil {
		c.errorf("E0314", e.ExprSpan(), "the handle of `spawn` is dropped at once, which waits for the thread; bind it, as in `let h = spawn f()`")
		return
	}
	if c.prog.IsLinear(t) {
		c.errorf("E0315", e.ExprSpan(), fmt.Sprintf("linear value of type `%s` must be consumed and cannot be discarded", t.String()))
		return
	}
	if isPureExpr(e) {
		if op := leadingOperator(src); op != "" {
			c.errorf("E0412", e.ExprSpan(), fmt.Sprintf("this expression has no effect; a line starting with `%s` begins a new statement, so to continue the previous line put `%s` at its end", op, op))
			return
		}
		c.errorf("E0412", e.ExprSpan(), "this expression has no effect; assign it with `let _ = ...` to discard it on purpose")
		return
	}
	if c.isErrorType(t) || (t.Kind == TypeUnion && len(c.unionErrorMembers(t)) > 0) {
		c.errorf("E0412", e.ExprSpan(), fmt.Sprintf("result of type `%s` may hold an error; handle it, propagate it with `?`, or discard it with `let _ = ...`", t.String()))
	}
}

// isPureExpr reports whether evaluating e only computes a value, so discarding it is useless
// even if some operand is a call.
func isPureExpr(e Expr) bool {
	switch x := e.(type) {
	case *IntLitExpr, *FloatLitExpr, *StringLitExpr, *FStringExpr, *CharLitExpr, *BoolLitExpr, *NoneExpr,
		*IdentExpr, *FnRefExpr, *NarrowMemberExpr, *UnionSubsetExpr, *UnionWrapExpr, *TypeTestExpr,
		*EnumLitExpr, *EnumCtorExpr, *UnaryExpr, *BinaryExpr, *ConvertExpr, *FieldExpr, *PtrFieldExpr,
		*IndexExpr, *SliceRangeExpr, *TupleLitExpr, *TupleIndexExpr, *StructLitExpr, *ArrayLitExpr,
		*MathOpExpr, *SizeOfExpr, *OffsetOfExpr, *SliceFromRawExpr, *ViewProjExpr, *ClosureExpr:
		return true
	case *CoalesceExpr:
		return isPureExpr(x.Left) && isPureExpr(x.Right)
	case *VecOpExpr:
		return x.Op != VecStore
	case *CollOpExpr, *StringOpExpr, *EndianMemOpExpr:
		return !callChangesReceiver(e)
	case *BuiltinExpr:
		return x.Name == "slice_len" || x.Name == "bitcast"
	}
	return false
}

// callChangesReceiver reports whether a resolved UFCS call takes its receiver by `mut` or
// `move`.
func callChangesReceiver(e Expr) bool {
	if call, ok := e.(*CallExpr); ok {
		if call.IsMethod {
			return call.ReceiverMode != ModeRead
		}
		return len(call.ArgModes) > 0 && call.ArgModes[0] != ModeRead
	}
	if co, ok := e.(*CollOpExpr); ok {
		switch co.Op {
		case ListPush, ListPop, ListClear, MapSet, MapRemove, MapClear, SliceCopyFrom, SliceCopyWithin, SliceSplitAtMut, SliceSwapAt:
			return true
		case SliceAsEndian:
			return co.Type != nil && co.Type.Mutable
		}
	}
	return cascadeCallMutates(e)
}

// leadingOperator returns the operator e starts with if that operator can also be binary.
func leadingOperator(e ast.Expr) string {
	for {
		switch x := e.(type) {
		case *ast.BinaryExpr:
			e = x.Left
		case *ast.CoalesceExpr:
			e = x.Left
		case *ast.UnaryExpr:
			switch x.Op {
			case ast.UnaryNeg:
				return "-"
			case ast.UnaryDeref:
				return "*"
			case ast.UnaryAddrOf, ast.UnaryAddrOfMut:
				return "&"
			}
			return ""
		default:
			return ""
		}
	}
}
