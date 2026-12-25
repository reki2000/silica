package hir

import (
	"fmt"
	"strings"

	"silica/internal/ast"
	"silica/internal/span"
)

type funcTemplate struct {
	ownerType     string
	interfaceName string
	isMethod      bool
	decl          *ast.FnDecl
	typeParams    []TypeParamDef
	rawParams     []ast.Param
	rawRet        ast.TypeExpr
	attrs         []Attr
	cc            string
}

func typeMangleName(t *Type) string {
	if t == nil {
		return "unknown"
	}
	switch t.Kind {
	case TypeVoid:
		return "void"
	case TypeBool:
		return "bool"
	case TypeInt:
		if t.IsUsize {
			return "usize"
		}
		if t.IsIsize {
			return "isize"
		}
		if t.Signed {
			return fmt.Sprintf("i%d", t.Width)
		}
		return fmt.Sprintf("u%d", t.Width)
	case TypeFloat:
		return fmt.Sprintf("f%d", t.Width)
	case TypeEndian:
		return t.String()
	case TypeArray:
		return fmt.Sprintf("arr_%s_%d", typeMangleName(t.Elem), t.Len)
	case TypeSlice:
		if t.Mutable {
			return "mslice_" + typeMangleName(t.Elem)
		}
		return "slice_" + typeMangleName(t.Elem)
	case TypePtr:
		if t.Mutable {
			return "ptrmut_" + typeMangleName(t.Elem)
		}
		return "ptrconst_" + typeMangleName(t.Elem)
	case TypeOwn:
		return "own_" + typeMangleName(t.Elem)
	case TypeVec:
		return fmt.Sprintf("vec_%s_%d", typeMangleName(t.Elem), t.Len)
	case TypeStruct, TypeEnum, TypeBitStruct, TypeView, TypeTypeParam:
		return t.Name
	default:
		return "err"
	}
}

func mangleFuncName(owner, name string, typeArgs []*Type) string {
	var parts []string
	if owner != "" {
		parts = append(parts, owner)
	}
	parts = append(parts, name)
	for _, ta := range typeArgs {
		parts = append(parts, typeMangleName(ta))
	}
	return strings.Join(parts, "__")
}

func substType(t *Type, subst map[string]*Type) *Type {
	if t == nil || len(subst) == 0 {
		return t
	}
	switch t.Kind {
	case TypeTypeParam:
		if rep, ok := subst[t.Name]; ok {
			return rep
		}
		return t
	case TypeArray:
		elem := substType(t.Elem, subst)
		if elem == t.Elem {
			return t
		}
		return ArrayType(elem, t.Len)
	case TypeSlice:
		elem := substType(t.Elem, subst)
		if elem == t.Elem {
			return t
		}
		return SliceType(elem, t.Mutable)
	case TypePtr:
		elem := substType(t.Elem, subst)
		if elem == t.Elem {
			return t
		}
		return PtrType(elem, t.Mutable)
	case TypeOwn:
		elem := substType(t.Elem, subst)
		if elem == t.Elem {
			return t
		}
		return OwnType(elem)
	case TypeVec:
		elem := substType(t.Elem, subst)
		if elem == t.Elem {
			return t
		}
		return VecType(elem, t.Len)
	default:
		return t
	}
}

// findViewForInterface finds the unique view of structName that implements ifaceName.
// Returns ("", false, "") if none match, or ("", false, errMsg) if ambiguous.
func (c *checker) findViewForInterface(structName, ifaceName string) (string, bool, string) {
	var matches []string
	for _, vname := range c.prog.ViewOrder {
		vd := c.prog.Views[vname]
		if vd == nil || vd.Target != structName {
			continue
		}
		if ifaceName == "" || c.prog.ViewImplements(vname, ifaceName) {
			matches = append(matches, vname)
		}
	}
	if len(matches) == 1 {
		return matches[0], true, ""
	}
	if len(matches) > 1 {
		return "", false, fmt.Sprintf("ambiguous view projection for `%s` implementing `%s`: candidates %s",
			structName, ifaceName, strings.Join(matches, ", "))
	}
	return "", false, ""
}

// typeSatisfiesBound reports whether concrete type t implements bound (or if bound is empty).
func (c *checker) typeSatisfiesBound(t *Type, bound string) bool {
	if bound == "" {
		return true
	}
	if t == nil {
		return false
	}
	switch t.Kind {
	case TypeStruct, TypeEnum, TypeBitStruct, TypeView:
		return c.prog.TypeImplements(t.Name, bound)
	case TypeTypeParam:
		return t.Bound == bound
	case TypeError:
		return true
	default:
		return false
	}
}

// matchTypePattern binds generic type parameters in paramType against argType.
func (c *checker) matchTypePattern(paramType, argType *Type, subst map[string]*Type, tpBounds map[string]string, sp span.Span) (viewProj bool, viewName string, ok bool) {
	if paramType == nil || argType == nil {
		return false, "", true
	}
	if argType.Kind == TypeError || paramType.Kind == TypeError {
		return false, "", true
	}

	if paramType.Kind == TypeTypeParam {
		bound := tpBounds[paramType.Name]
		if existing, exists := subst[paramType.Name]; exists {
			if existing.Equal(argType) {
				return false, "", true
			}
			// Check if argType projects to existing view.
			if existing.Kind == TypeView && argType.Kind == TypeStruct {
				if vd := c.prog.Views[existing.Name]; vd != nil && vd.Target == argType.Name {
					return true, existing.Name, true
				}
			}
			c.errorf("E0201", sp, fmt.Sprintf("conflicting type inference for `%s`: `%s` vs `%s`",
				paramType.Name, existing.String(), argType.String()))
			return false, "", false
		}
		if c.typeSatisfiesBound(argType, bound) {
			subst[paramType.Name] = argType
			return false, "", true
		}
		// Try auto-projecting a struct to a view implementing bound.
		if bound != "" && argType.Kind == TypeStruct {
			if vname, found, errMsg := c.findViewForInterface(argType.Name, bound); found {
				subst[paramType.Name] = ViewType(vname)
				return true, vname, true
			} else if errMsg != "" {
				c.errorf("E0201", sp, errMsg)
				return false, "", false
			}
		}
		if bound != "" {
			c.errorf("E0201", sp, fmt.Sprintf("type `%s` does not implement interface `%s` required by `%s`",
				argType.String(), bound, paramType.Name))
			return false, "", false
		}
		subst[paramType.Name] = argType
		return false, "", true
	}

	switch paramType.Kind {
	case TypeArray:
		if argType.Kind == TypeArray && argType.Len == paramType.Len {
			_, _, ok := c.matchTypePattern(paramType.Elem, argType.Elem, subst, tpBounds, sp)
			return false, "", ok
		}
	case TypeSlice:
		if argType.Kind == TypeSlice && argType.Mutable == paramType.Mutable {
			_, _, ok := c.matchTypePattern(paramType.Elem, argType.Elem, subst, tpBounds, sp)
			return false, "", ok
		}
	case TypePtr:
		if argType.Kind == TypePtr && argType.Mutable == paramType.Mutable {
			_, _, ok := c.matchTypePattern(paramType.Elem, argType.Elem, subst, tpBounds, sp)
			return false, "", ok
		}
	case TypeOwn:
		if argType.Kind == TypeOwn {
			_, _, ok := c.matchTypePattern(paramType.Elem, argType.Elem, subst, tpBounds, sp)
			return false, "", ok
		}
	case TypeVec:
		if argType.Kind == TypeVec && argType.Len == paramType.Len {
			_, _, ok := c.matchTypePattern(paramType.Elem, argType.Elem, subst, tpBounds, sp)
			return false, "", ok
		}
	}
	return false, "", true
}

func (c *checker) monomorphizeFunc(tpl *funcTemplate, typeArgs []*Type, subst map[string]*Type, callSpan span.Span) *FuncDef {
	mangled := mangleFuncName(tpl.ownerType, tpl.decl.Name, typeArgs)
	if existing := c.monoCache[mangled]; existing != nil {
		return existing
	}

	// Copy substitution map so subsequent instantiations cannot mutate it.
	substCopy := make(map[string]*Type, len(subst))
	for k, v := range subst {
		substCopy[k] = v
	}

	// Save checker state and enter instantiation context.
	savedSubst := c.typeSubst
	savedFunc := c.curFunc
	savedScope := c.scope
	savedLoop := c.loopDepth
	savedUnsafe := c.inUnsafe

	c.typeSubst = substCopy

	params := make([]*ParamDef, 0, len(tpl.rawParams))
	for _, rp := range tpl.rawParams {
		var pt *Type
		if rp.IsSelf && rp.Type == nil {
			pt = c.resolveNominalType(tpl.ownerType, rp.Span)
		} else {
			pt = c.resolveType(rp.Type)
		}
		pname := rp.Name
		if rp.IsSelf {
			pname = "self"
		}
		params = append(params, &ParamDef{
			Name:   pname,
			Mode:   convertParamMode(rp.Mode),
			Type:   pt,
			IsSelf: rp.IsSelf,
			Span:   rp.Span,
		})
	}

	retType := VoidType()
	if tpl.rawRet != nil {
		retType = c.resolveType(tpl.rawRet)
	}

	cc := tpl.cc
	if cc == "" {
		cc = "c"
	}

	fn := &FuncDef{
		Name:          tpl.decl.Name,
		MangledName:   mangled,
		OwnerType:     tpl.ownerType,
		InterfaceName: tpl.interfaceName,
		IsMethod:      tpl.isMethod,
		IsUnsafe:      tpl.decl.Unsafe,
		CC:            cc,
		Pub:           tpl.decl.Pub,
		Attrs:         tpl.attrs,
		TypeParams:    tpl.typeParams,
		TypeSubst:     substCopy,
		Params:        params,
		ReturnType:    retType,
		OrigGeneric:   true,
		Span:          tpl.decl.Span,
	}

	// Register BEFORE checking body so recursive generic calls terminate cleanly.
	c.monoCache[mangled] = fn
	c.prog.FuncByMangled[mangled] = fn
	c.prog.Funcs = append(c.prog.Funcs, fn)

	c.curFunc = fn
	c.scope = newScope(nil)
	c.loopDepth = 0
	c.inUnsafe = fn.IsUnsafe

	for _, p := range fn.Params {
		c.scope.define(p.Name, p.Type, p.Mode == ModeInout, p.IsSelf)
	}

	if tpl.decl.Body != nil {
		fn.Body = c.checkFuncBody(tpl.decl.Body, fn.ReturnType)
	}

	// Restore checker state.
	c.typeSubst = savedSubst
	c.curFunc = savedFunc
	c.scope = savedScope
	c.loopDepth = savedLoop
	c.inUnsafe = savedUnsafe

	return fn
}

func (c *checker) checkGenericCall(
	tpl *funcTemplate,
	receiver Expr,
	receiverMode ParamMode,
	explicitTypeArgs []ast.TypeArg,
	args []ast.CallArg,
	callSpan span.Span,
) *CallExpr {
	paramOffset := 0
	if tpl.isMethod && len(tpl.rawParams) > 0 && tpl.rawParams[0].IsSelf {
		paramOffset = 1
	}

	expectedCount := len(tpl.rawParams) - paramOffset
	if len(args) != expectedCount {
		c.errorf("E0201", callSpan, fmt.Sprintf("function `%s` expects %d argument(s), got %d",
			tpl.decl.Name, expectedCount, len(args)))
		return &CallExpr{
			CalleeName: tpl.decl.Name,
			Receiver:   receiver,
			IsMethod:   tpl.isMethod,
			Type:       ErrorType(),
			Span:       callSpan,
		}
	}

	tpBounds := make(map[string]string, len(tpl.typeParams))
	for _, tp := range tpl.typeParams {
		tpBounds[tp.Name] = tp.Bound
	}

	subst := make(map[string]*Type, len(tpl.typeParams))
	if len(explicitTypeArgs) > 0 {
		if len(explicitTypeArgs) != len(tpl.typeParams) {
			c.errorf("E0201", callSpan, fmt.Sprintf("function `%s` expects %d type argument(s), got %d",
				tpl.decl.Name, len(tpl.typeParams), len(explicitTypeArgs)))
		} else {
			for i, eta := range explicitTypeArgs {
				if eta.IsInt {
					c.errorf("E0201", eta.Span, "expected type argument, got integer constant")
					continue
				}
				rt := c.resolveType(eta.Type)
				tp := tpl.typeParams[i]
				if !c.typeSatisfiesBound(rt, tp.Bound) {
					c.errorf("E0201", eta.Span, fmt.Sprintf("type `%s` does not implement interface `%s`",
						rt.String(), tp.Bound))
				}
				subst[tp.Name] = rt
			}
		}
	}

	// Build raw parameter pattern types with type params in scope (preserving caller's outer subst if any,
	// except shadowing tpl.typeParams).
	savedSubst := c.typeSubst
	tempSubst := make(map[string]*Type, len(savedSubst)+len(tpBounds))
	for k, v := range savedSubst {
		tempSubst[k] = v
	}
	for _, tp := range tpl.typeParams {
		if rep, ok := subst[tp.Name]; ok {
			tempSubst[tp.Name] = rep
		} else {
			tempSubst[tp.Name] = TypeParamType(tp.Name, tp.Bound)
		}
	}
	c.typeSubst = tempSubst
	paramPatterns := make([]*Type, expectedCount)
	paramModes := make([]ParamMode, expectedCount)
	for i := 0; i < expectedCount; i++ {
		rp := tpl.rawParams[i+paramOffset]
		paramPatterns[i] = c.resolveType(rp.Type)
		paramModes[i] = convertParamMode(rp.Mode)
	}
	c.typeSubst = savedSubst

	// Check argument expressions and infer missing type params.
	hirArgs := make([]Expr, expectedCount)
	argModes := make([]ParamMode, expectedCount)
	isViewProj := make([]bool, expectedCount)
	viewNames := make([]string, expectedCount)

	for i, arg := range args {
		am := convertParamMode(arg.Mode)
		argModes[i] = am
		expected := paramPatterns[i]
		if expected != nil && typeContainsTypeParam(expected) {
			// If already substituted via explicit type arg or earlier arg, substitute it!
			if len(subst) > 0 {
				sub := substType(expected, subst)
				if !typeContainsTypeParam(sub) {
					expected = sub
				} else {
					expected = nil
				}
			} else {
				expected = nil
			}
		}

		var aexpr Expr
		if expected != nil && expected.Kind == TypeView {
			// Allow struct argument to auto-project into expected view.
			aexpr = c.checkExpr(arg.Value, nil)
		} else {
			aexpr = c.checkExpr(arg.Value, expected)
		}

		if am != paramModes[i] {
			c.errorf("E0201", arg.Span, fmt.Sprintf("argument %d mode mismatch: expected `%s`, got `%s`",
				i+1, paramModes[i].String(), am.String()))
		}

		if paramPatterns[i] != nil && typeContainsTypeParam(paramPatterns[i]) {
			vp, vn, _ := c.matchTypePattern(paramPatterns[i], aexpr.ExprType(), subst, tpBounds, arg.Span)
			if vp {
				isViewProj[i] = true
				viewNames[i] = vn
			}
		} else if expected != nil {
			// Concrete param (or already resolved view).
			aexpr, isViewProj[i], viewNames[i] = c.coerceCallArg(expected, aexpr, am, arg.Span)
		}

		hirArgs[i] = aexpr
	}

	// Verify all type params were inferred and build ordered typeArgs list.
	typeArgs := make([]*Type, len(tpl.typeParams))
	for i, tp := range tpl.typeParams {
		rt, ok := subst[tp.Name]
		if !ok || rt == nil {
			c.errorf("E0201", callSpan, fmt.Sprintf("cannot infer type argument `%s` in call to `%s`",
				tp.Name, tpl.decl.Name))
			return &CallExpr{
				CalleeName:       tpl.decl.Name,
				Receiver:         receiver,
				ReceiverMode:     receiverMode,
				IsMethod:         tpl.isMethod,
				Args:             hirArgs,
				ArgModes:         argModes,
				IsViewProjection: isViewProj,
				ViewNames:        viewNames,
				Type:             ErrorType(),
				Span:             callSpan,
			}
		}
		// Materialize untyped integer if inferred directly as a type param.
		if rt.Kind == TypeInt && rt.Untyped {
			rt = materializeUntyped(rt)
			subst[tp.Name] = rt
		}
		typeArgs[i] = rt
	}

	// Finalize any arguments whose expected type was still a type param during checking.
	for i := 0; i < expectedCount; i++ {
		if paramPatterns[i] == nil || !typeContainsTypeParam(paramPatterns[i]) {
			continue
		}
		concrete := substType(paramPatterns[i], subst)
		if !isViewProj[i] {
			hirArgs[i], isViewProj[i], viewNames[i] = c.coerceCallArg(concrete, hirArgs[i], argModes[i], args[i].Span)
		}
	}

	fn := c.monomorphizeFunc(tpl, typeArgs, subst, callSpan)
	return &CallExpr{
		CalleeName:       fn.Name,
		CalleeMangled:    fn.MangledName,
		Receiver:         receiver,
		ReceiverMode:     receiverMode,
		IsMethod:         tpl.isMethod,
		Args:             hirArgs,
		ArgModes:         argModes,
		IsViewProjection: isViewProj,
		ViewNames:        viewNames,
		Type:             fn.ReturnType,
		Span:             callSpan,
	}
}

func typeContainsTypeParam(t *Type) bool {
	if t == nil {
		return false
	}
	switch t.Kind {
	case TypeTypeParam:
		return true
	case TypeArray, TypeSlice, TypePtr, TypeOwn, TypeVec:
		return typeContainsTypeParam(t.Elem)
	default:
		return false
	}
}
