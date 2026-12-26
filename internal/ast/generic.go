package ast

import "silica/internal/span"

// GenericInstExpr represents `target[T1, T2]` whose brackets can only hold generic
// arguments. A single argument that also reads as an expression (`List[Foo]`, `TAB[IDX]`)
// is parsed as an IndexExpr instead; name resolution decides which one it is.
type GenericInstExpr struct {
	Target Expr
	Args   []TypeArg
	Span   span.Span
}

func (e *GenericInstExpr) NodeSpan() span.Span { return e.Span }
func (e *GenericInstExpr) exprNode()           {}

// EnumShorthandExpr represents `.Variant` or `.Variant(args...)`; the enum comes from the
// expected type.
type EnumShorthandExpr struct {
	Variant   string
	HasParens bool
	Args      []CallArg
	Span      span.Span
}

func (e *EnumShorthandExpr) NodeSpan() span.Span { return e.Span }
func (e *EnumShorthandExpr) exprNode()           {}

// ConstArgType wraps a constant expression used as a generic argument, e.g. `Buf[16]`.
type ConstArgType struct {
	Value Expr
	Span  span.Span
}

func (t *ConstArgType) NodeSpan() span.Span { return t.Span }
func (t *ConstArgType) typeNode()           {}

// ExprToTypeArg reinterprets an expression parsed inside `[...]` as a generic argument.
// Anything that does not read as a type becomes a ConstArgType.
func ExprToTypeArg(e Expr) TypeArg {
	if t, ok := exprToType(e); ok {
		return TypeArg{Type: t, Span: e.NodeSpan()}
	}
	return TypeArg{Type: &ConstArgType{Value: e, Span: e.NodeSpan()}, Span: e.NodeSpan()}
}

func exprToType(e Expr) (TypeExpr, bool) {
	switch x := e.(type) {
	case *TypeArgExpr:
		return x.Type, true
	case *IdentExpr:
		return &NamedType{Name: x.Name, Span: x.Span}, true
	case *FieldExpr:
		if id, ok := x.Target.(*IdentExpr); ok {
			return &NamedType{Name: id.Name + "." + x.Field, Span: x.Span}, true
		}
	case *IndexExpr:
		if base, ok := exprToType(x.Target); ok {
			if nt, ok := base.(*NamedType); ok && len(nt.TypeArgs) == 0 {
				return &NamedType{Name: nt.Name, TypeArgs: []TypeArg{ExprToTypeArg(x.Index)}, Span: x.Span}, true
			}
		}
	case *GenericInstExpr:
		if base, ok := exprToType(x.Target); ok {
			if nt, ok := base.(*NamedType); ok && len(nt.TypeArgs) == 0 {
				return &NamedType{Name: nt.Name, TypeArgs: x.Args, Span: x.Span}, true
			}
		}
	case *TupleLitExpr:
		elems := make([]TypeExpr, len(x.Elems))
		for i, el := range x.Elems {
			t, ok := exprToType(el)
			if !ok {
				return nil, false
			}
			elems[i] = t
		}
		return &TupleType{Elems: elems, Span: x.Span}, true
	case *BinaryExpr:
		if x.Op != BinBitOr {
			return nil, false
		}
		l, lok := exprToType(x.Left)
		r, rok := exprToType(x.Right)
		if !lok || !rok {
			return nil, false
		}
		var members []TypeExpr
		if lu, ok := l.(*UnionType); ok {
			members = append(members, lu.Members...)
		} else {
			members = append(members, l)
		}
		return &UnionType{Members: append(members, r), Span: x.Span}, true
	}
	return nil, false
}

// OnlyTypeSyntax reports whether e contains syntax that is valid in a type but never in a
// value expression, so the enclosing brackets must hold generic arguments.
func OnlyTypeSyntax(e Expr) bool {
	switch x := e.(type) {
	case *TypeArgExpr, *GenericInstExpr:
		return true
	case *IndexExpr:
		return OnlyTypeSyntax(x.Index)
	case *TupleLitExpr:
		return true
	case *BinaryExpr:
		return OnlyTypeSyntax(x.Left) || OnlyTypeSyntax(x.Right)
	}
	return false
}
