package hir

import (
	"fmt"
	"strconv"

	"silica/internal/ast"
	"silica/internal/span"
)

// --- Generic arguments and constant parameters ---

// genericBase splits `Name[args]` or `pkg.Name[args]` when Name is not a variable or
// constant, in which case the brackets index a value instead.
func (c *checker) genericBase(e ast.Expr) (name string, args []ast.TypeArg, ok bool) {
	var target ast.Expr
	switch x := e.(type) {
	case *ast.IndexExpr:
		target = x.Target
		args = []ast.TypeArg{ast.ExprToTypeArg(x.Index)}
	case *ast.GenericInstExpr:
		target = x.Target
		args = x.Args
	default:
		return "", nil, false
	}
	switch t := target.(type) {
	case *ast.IdentExpr:
		if c.isValueName(t.Name) {
			return "", nil, false
		}
		return t.Name, args, true
	case *ast.FieldExpr:
		id, isID := t.Target.(*ast.IdentExpr)
		if !isID || c.isValueName(id.Name) || c.importedPkgs[id.Name] == "" {
			return "", nil, false
		}
		return id.Name + "." + t.Field, args, true
	}
	return "", nil, false
}

func (c *checker) isValueName(name string) bool {
	return (c.scope != nil && c.scope.lookup(name) != nil) || c.astConstMap[name] != nil
}

func (c *checker) isGenericType(name string) bool {
	switch name {
	case "List", "Map", "Own":
		return true
	}
	return c.genericStructs[c.resolvePkgSymbol(name)] != nil
}

func (c *checker) isGenericName(name string) bool {
	return c.isGenericType(name) || c.genericFuncs[c.resolvePkgSymbol(name)] != nil
}

func (c *checker) isFreeFunc(name string) bool {
	if _, ok := builtinRuntimeFuncs[name]; ok {
		return true
	}
	if c.prog.ExternFuncs[name] != nil || c.genericFuncs[name] != nil {
		return true
	}
	fn := c.prog.FuncByMangled[name]
	return fn != nil && !fn.IsMethod
}

func (c *checker) errorGenericValue(name string, sp span.Span) {
	if c.isGenericType(name) {
		c.errorf("E0201", sp, fmt.Sprintf("generic type `%s` is not a value; call an associated function such as `.new()`", name))
		return
	}
	c.errorf("E0201", sp, fmt.Sprintf("generic function `%s` must be called", name))
}

// resolveTypeArgs resolves generic arguments against declared parameters. It returns nil
// after reporting an error; a wrong argument count is left to the caller.
func (c *checker) resolveTypeArgs(args []ast.TypeArg, params []string, paramTypes []ast.TypeExpr) []*Type {
	out := make([]*Type, len(args))
	ok := true
	for i, a := range args {
		if i < len(paramTypes) && paramTypes[i] != nil {
			out[i] = c.resolveConstArg(a, params[i], c.resolveConstParamType(paramTypes[i]))
		} else {
			out[i] = c.resolveType(a.Type)
		}
		ok = ok && out[i].Kind != TypeError
	}
	if !ok {
		return nil
	}
	return out
}

func (c *checker) resolveConstParamType(te ast.TypeExpr) *Type {
	t := c.resolveType(te)
	if t.Kind == TypeError {
		return t
	}
	if t.Kind != TypeInt {
		c.errorf("E0201", te.NodeSpan(), fmt.Sprintf("a constant parameter must have an integer type, got `%s`", t.String()))
		return ErrorType()
	}
	return t
}

func (c *checker) resolveConstArg(a ast.TypeArg, param string, ct *Type) *Type {
	if ct.Kind == TypeError {
		return ct
	}
	var e ast.Expr
	switch t := a.Type.(type) {
	case *ast.ConstArgType:
		e = t.Value
	case *ast.NamedType:
		if len(t.TypeArgs) == 0 {
			e = &ast.IdentExpr{Name: t.Name, Span: t.Span}
		}
	}
	if v, ok := c.evalConstInt(e); ok {
		if v < 0 && !ct.Signed && !c.isLargeUnsignedConst(e) {
			c.errorf("E0201", a.Span, fmt.Sprintf("constant argument `%d` does not fit in `%s`", v, ct.String()))
			return ErrorType()
		}
		t := &Type{Kind: TypeConst, Len: uint64(v), Elem: ct}
		if !c.checkConstArgFits(t, a.Span) {
			return ErrorType()
		}
		return t
	}
	if p := c.pendingConstParam(e); p != nil {
		return p
	}
	c.errorf("E0201", a.Span, fmt.Sprintf("argument for constant parameter `%s` must be a compile-time integer constant", param))
	return ErrorType()
}

// isLargeUnsignedConst reports whether e is a literal of 2^63 or more, directly or through a
// constant; evalConstInt yields such a value as a negative int64.
func (c *checker) isLargeUnsignedConst(e ast.Expr) bool {
	switch x := e.(type) {
	case *ast.IntLitExpr:
		return true
	case *ast.IdentExpr:
		if t := c.typeSubst[x.Name]; t != nil && t.Kind == TypeConst {
			return !t.Elem.Signed
		}
		if cd := c.astConstMap[x.Name]; cd != nil {
			return c.isLargeUnsignedConst(cd.Value)
		}
	}
	return false
}

// pendingConstParam reports whether e depends on a generic parameter that is not bound yet.
// It returns that parameter for a bare name, or an unnamed placeholder for a computation.
func (c *checker) pendingConstParam(e ast.Expr) *Type {
	switch x := e.(type) {
	case *ast.IdentExpr:
		if t := c.typeSubst[x.Name]; t != nil && t.Kind == TypeTypeParam {
			return t
		}
	case *ast.UnaryExpr:
		if c.pendingConstParam(x.Operand) != nil {
			return &Type{Kind: TypeTypeParam}
		}
	case *ast.BinaryExpr:
		if c.pendingConstParam(x.Left) != nil || c.pendingConstParam(x.Right) != nil {
			return &Type{Kind: TypeTypeParam}
		}
	}
	return nil
}

func (c *checker) checkConstArgFits(t *Type, sp span.Span) bool {
	neg := t.Elem.Signed && int64(t.Len) < 0
	mag := t.Len
	if neg {
		mag = -mag
	}
	if !fitsIntLiteral(mag, neg, t.Elem) {
		c.errorf("E0201", sp, fmt.Sprintf("constant argument `%s` does not fit in `%s`", strconv.FormatInt(int64(t.Len), 10), t.Elem.String()))
		return false
	}
	return true
}

func constArgText(t *Type) string {
	if t.Elem != nil && t.Elem.Signed {
		return strconv.FormatInt(int64(t.Len), 10)
	}
	return strconv.FormatUint(t.Len, 10)
}

func constArgLit(t *Type, name string, sp span.Span) Expr {
	neg := t.Elem.Signed && int64(t.Len) < 0
	mag := t.Len
	if neg {
		mag = -mag
	}
	return &IntLitExpr{Value: mag, Negative: neg, Raw: strconv.FormatUint(mag, 10), Type: t.Elem, Span: sp}
}

func (c *checker) convertTypeParams(names []string, types []ast.TypeExpr, sp span.Span) []TypeParamDef {
	tps := convertTypeParamNames(names, sp)
	for i := range tps {
		if i < len(types) && types[i] != nil {
			tps[i].ConstType = c.resolveConstParamType(types[i])
		}
	}
	return tps
}

// --- `.Variant` ---

func (c *checker) checkEnumShorthand(e *ast.EnumShorthandExpr, expected *Type) Expr {
	var found *EnumDef
	consider := func(t *Type) bool {
		if t == nil || t.Kind != TypeEnum {
			return true
		}
		ed := c.prog.Enums[t.Name]
		if ed == nil || (ed.VariantMap[e.Variant] == nil && expected.Kind == TypeUnion) {
			return true
		}
		if found != nil {
			return false
		}
		found = ed
		return true
	}
	if expected != nil {
		members := []*Type{expected}
		if expected.Kind == TypeUnion {
			members = expected.Members
		}
		for _, m := range members {
			if !consider(m) {
				c.errorf("E0201", e.Span, fmt.Sprintf("`.%s` is ambiguous in `%s`; write the enum name", e.Variant, expected.String()))
				return &ErrorExpr{Type: ErrorType(), Span: e.Span}
			}
		}
	}
	if found == nil {
		if expected == nil || expected.Kind != TypeError {
			c.errorf("E0201", e.Span, fmt.Sprintf("cannot tell which enum `.%s` belongs to; write `EnumName.%s`", e.Variant, e.Variant))
		}
		return &ErrorExpr{Type: ErrorType(), Span: e.Span}
	}
	return c.checkEnumCtor(found, e.Variant, e.Args, e.Span)
}

// --- Value patterns ---

func (c *checker) evalPatternBound(e ast.Expr, text string, st *Type) (int64, bool) {
	v, ok := c.evalConstInt(e)
	if !ok {
		if id, isID := e.(*ast.IdentExpr); isID && !c.isValueName(id.Name) {
			c.errorf("E0201", e.NodeSpan(), fmt.Sprintf("unknown constant `%s` in pattern for `%s`", text, st.String()))
		} else {
			c.errorf("E0201", e.NodeSpan(), fmt.Sprintf("pattern `%s` is not a compile-time integer constant", text))
		}
		return 0, false
	}
	if st.Kind == TypeInt && !st.Untyped {
		neg := v < 0
		if _, isID := e.(*ast.IdentExpr); isID && neg && !st.Signed {
			neg = false // a u64 constant above the i64 range
		}
		if neg && !st.Signed {
			return v, true // `-1` on an unsigned scrutinee keeps its wrapped meaning
		}
		mag := uint64(v)
		if neg {
			mag = -mag
		}
		if st.Signed && !neg && !fitsIntLiteral(mag, false, st) && fitsIntLiteral(mag, false, IntType(st.Width, false)) {
			return v, true // `0xFF` on an i8 scrutinee selects the same bits
		}
		if !fitsIntLiteral(mag, neg, st) {
			c.errorf("E0201", e.NodeSpan(), fmt.Sprintf("pattern `%s` does not fit in `%s`", text, st.String()))
			return 0, false
		}
	}
	return v, true
}

func patternRangeText(p *ast.IntPattern) string {
	op := "..="
	if p.HalfOpen {
		op = "..<"
	}
	return p.Val + op + p.EndVal
}
