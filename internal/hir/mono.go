package hir

import (
	"fmt"
	"strings"

	"silica/internal/ast"
	"silica/internal/span"
)

type funcTemplate struct {
	ownerType       string
	ownerTemplate   string // non-empty for methods of generic structs like `impl Arena[T]`
	interfaceName   string
	isMethod        bool
	decl            *ast.FnDecl
	typeParams      []TypeParamDef // all type params (struct + method + synthesized interface params)
	rawParams       []ast.Param
	rawRet          ast.TypeExpr
	attrs           []Attr
	cc              string
	paramTypeParams map[int]string // param index -> synthesized interface type param name (`__T0`, ...)
}

type structInstInfo struct {
	templateName string
	typeArgs     []*Type
	subst        map[string]*Type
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
	case TypeString:
		return "String"
	case TypeStr:
		return "Str"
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
	case TypeConst:
		return "c" + strings.ReplaceAll(constArgText(t), "-", "m")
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
	case TypeTuple:
		parts := make([]string, len(t.Elems))
		for i, el := range t.Elems {
			parts[i] = typeMangleName(el)
		}
		return "tup_" + strings.Join(parts, "_")
	case TypeNone:
		return "None"
	case TypeUnion:
		parts := make([]string, len(t.Members))
		for i, m := range t.Members {
			parts[i] = typeMangleName(m)
		}
		return "union_" + strings.Join(parts, "_")
	case TypeList:
		return "List_" + typeMangleName(t.Elem)
	case TypeMap:
		return "Map_" + typeMangleName(t.Key) + "_" + typeMangleName(t.Val)
	case TypeFn:
		parts := make([]string, len(t.FnParams))
		for i, p := range t.FnParams {
			parts[i] = fnModeMangle(t.FnModes[i]) + typeMangleName(p)
		}
		parts = append(parts, typeMangleName(t.FnReturn))
		return t.FnAbi + "fn_" + strings.Join(parts, "_")
	case TypeStruct:
		if len(t.TypeArgs) > 0 {
			parts := make([]string, len(t.TypeArgs)+1)
			parts[0] = t.Name
			for i, a := range t.TypeArgs {
				parts[i+1] = typeMangleName(a)
			}
			return strings.Join(parts, "__")
		}
		return t.Name
	case TypeEnum, TypeBitStruct, TypeView, TypeTypeParam:
		return t.Name
	default:
		return "err"
	}
}

func mangleStructName(name string, typeArgs []*Type) string {
	if len(typeArgs) == 0 {
		return name
	}
	parts := make([]string, len(typeArgs)+1)
	parts[0] = name
	for i, ta := range typeArgs {
		parts[i+1] = typeMangleName(ta)
	}
	return strings.Join(parts, "__")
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

func (c *checker) substType(t *Type, subst map[string]*Type) *Type {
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
		elem := c.substType(t.Elem, subst)
		if t.LenParam != nil {
			n := c.substType(t.LenParam, subst)
			if n.Kind != TypeConst {
				return &Type{Kind: TypeArray, Elem: elem, LenParam: n}
			}
			return ArrayType(elem, n.Len)
		}
		if elem == t.Elem {
			return t
		}
		return ArrayType(elem, t.Len)
	case TypeSlice:
		elem := c.substType(t.Elem, subst)
		if elem == t.Elem {
			return t
		}
		return SliceType(elem, t.Mutable)
	case TypePtr:
		elem := c.substType(t.Elem, subst)
		if elem == t.Elem {
			return t
		}
		return PtrType(elem, t.Mutable)
	case TypeOwn:
		elem := c.substType(t.Elem, subst)
		if elem == t.Elem {
			return t
		}
		return OwnType(elem)
	case TypeVec:
		elem := c.substType(t.Elem, subst)
		if elem == t.Elem {
			return t
		}
		return VecType(elem, t.Len)
	case TypeTuple:
		changed := false
		elems := make([]*Type, len(t.Elems))
		for i, el := range t.Elems {
			ne := c.substType(el, subst)
			if ne != el {
				changed = true
			}
			elems[i] = ne
		}
		if !changed {
			return t
		}
		return TupleType(elems)
	case TypeNone:
		return t
	case TypeUnion:
		changed := false
		members := make([]*Type, len(t.Members))
		for i, m := range t.Members {
			nm := c.substType(m, subst)
			if nm != m {
				changed = true
			}
			members[i] = nm
		}
		if !changed {
			return t
		}
		return UnionType(members...)
	case TypeList:
		elem := c.substType(t.Elem, subst)
		if elem == t.Elem {
			return t
		}
		return ListType(elem)
	case TypeMap:
		key := c.substType(t.Key, subst)
		val := c.substType(t.Val, subst)
		if key.Kind == TypeStr {
			key = StringType()
		}
		if key == t.Key && val == t.Val {
			return t
		}
		return MapType(key, val)
	case TypeFn:
		changed := false
		params := make([]*Type, len(t.FnParams))
		for i, p := range t.FnParams {
			np := c.substType(p, subst)
			if np != p {
				changed = true
			}
			params[i] = np
		}
		ret := c.substType(t.FnReturn, subst)
		if ret != t.FnReturn {
			changed = true
		}
		if !changed {
			return t
		}
		ft := FnType(params, t.FnModes, ret)
		ft.FnAbi = t.FnAbi
		return ft
	case TypeStruct:
		if len(t.TypeArgs) == 0 {
			return t
		}
		args := make([]*Type, len(t.TypeArgs))
		changed := false
		for i, a := range t.TypeArgs {
			na := c.substType(a, subst)
			if na != a {
				changed = true
			}
			args[i] = na
		}
		if !changed && anyTypeContainsTypeParam(args) {
			return t
		}
		return c.instantiateStruct(t.Name, args, span.Span{})
	default:
		return t
	}
}

func typeContainsTypeParam(t *Type) bool {
	if t == nil {
		return false
	}
	switch t.Kind {
	case TypeTypeParam:
		return true
	case TypeArray, TypeSlice, TypePtr, TypeOwn, TypeVec, TypeList:
		return t.LenParam != nil || typeContainsTypeParam(t.Elem)
	case TypeUnion:
		for _, m := range t.Members {
			if typeContainsTypeParam(m) {
				return true
			}
		}
		return false
	case TypeMap:
		return typeContainsTypeParam(t.Key) || typeContainsTypeParam(t.Val)
	case TypeTuple:
		for _, el := range t.Elems {
			if typeContainsTypeParam(el) {
				return true
			}
		}
		return false
	case TypeFn:
		for _, p := range t.FnParams {
			if typeContainsTypeParam(p) {
				return true
			}
		}
		return typeContainsTypeParam(t.FnReturn)
	case TypeStruct:
		return anyTypeContainsTypeParam(t.TypeArgs)
	default:
		return false
	}
}

func anyTypeContainsTypeParam(ts []*Type) bool {
	for _, t := range ts {
		if typeContainsTypeParam(t) {
			return true
		}
	}
	return false
}

// instantiateStruct materializes a concrete StructDef for `Template[Args...]`.
// If any arg still contains a TypeParam, it returns a deferred TypeStruct carrying TypeArgs.
func (c *checker) instantiateStruct(templateName string, typeArgs []*Type, sp span.Span) *Type {
	decl := c.genericStructs[templateName]
	if decl == nil {
		c.errorf("E0201", sp, fmt.Sprintf("unknown generic struct `%s`", templateName))
		return ErrorType()
	}
	if len(typeArgs) != len(decl.TypeParams) {
		c.errorf("E0201", sp, fmt.Sprintf("struct `%s` expects %d type argument(s), got %d",
			templateName, len(decl.TypeParams), len(typeArgs)))
		return ErrorType()
	}
	if anyTypeContainsTypeParam(typeArgs) {
		cp := make([]*Type, len(typeArgs))
		copy(cp, typeArgs)
		return &Type{Kind: TypeStruct, Name: templateName, TypeArgs: cp}
	}

	mangled := mangleStructName(templateName, typeArgs)
	if c.prog.Structs[mangled] != nil {
		return StructType(mangled)
	}

	subst := make(map[string]*Type, len(decl.TypeParams))
	for i, tp := range decl.TypeParams {
		subst[tp] = typeArgs[i]
	}
	attrs := convertAttrs(decl.Attrs)
	gpuLayout, _ := attrArg(attrs, "gpu_layout")
	gpuPodMode := ""
	if hasAttr(attrs, "gpu_pod") {
		gpuPodMode = "storage"
		if v, ok := attrArg(attrs, "gpu_pod"); ok && v != "" {
			gpuPodMode = strings.ToLower(v)
		}
	}
	dropFunc, _ := attrArg(attrs, "drop")
	sd := &StructDef{
		Name:        mangled,
		TypeArgs:    append([]*Type(nil), typeArgs...),
		Fields:      make(map[string]*FieldDef),
		Attrs:       attrs,
		IsReprC:     hasAttr(attrs, "repr"),
		IsSaveState: hasAttr(attrs, "savestate"),
		IsNonCopy:   hasAttr(attrs, "noncopy") || hasAttr(attrs, "linear"),
		IsLinear:    hasAttr(attrs, "linear"),
		GpuLayout:   strings.ToLower(gpuLayout),
		GpuPodMode:  gpuPodMode,
		DropFunc:    dropFunc,
		OrigGeneric: true,
		Pub:         decl.Pub,
		Span:        decl.Span,
	}
	// Register BEFORE resolving fields so recursive generic structs terminate cleanly.
	c.prog.Structs[mangled] = sd
	c.prog.StructOrder = append(c.prog.StructOrder, mangled)
	c.structInstMeta[mangled] = &structInstInfo{
		templateName: templateName,
		typeArgs:     append([]*Type(nil), typeArgs...),
		subst:        subst,
	}

	if c.importedPkgs["thread"] == "thread__" && strings.HasPrefix(templateName, "thread__") {
		c.messageTypes = append(c.messageTypes, messageType{templateName, typeArgs[0], sp})
	}

	savedSubst := c.typeSubst
	savedSelf := c.curSelfType
	c.typeSubst = subst
	c.curSelfType = StructType(mangled)
	for i, f := range decl.Fields {
		if _, dup := sd.Fields[f.Name]; dup {
			c.errorf("E0201", f.Span, fmt.Sprintf("duplicate field `%s` in struct `%s`", f.Name, templateName))
			continue
		}
		ft := c.resolveType(f.Type)
		sd.Fields[f.Name] = &FieldDef{
			Name:  f.Name,
			Type:  ft,
			Index: i,
			Span:  f.Span,
		}
		sd.Order = append(sd.Order, f.Name)
	}
	c.typeSubst = savedSubst
	c.curSelfType = savedSelf
	if sd.GpuPodMode != "" && len(typeArgs) == 1 && typeArgs[0].Kind != TypeConst {
		c.verifyGpuPod(typeArgs[0], sd.GpuPodMode == "uniform", sp)
	}
	return StructType(mangled)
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

	if paramType.Kind == TypeTypeParam && paramType.Name == "" {
		return false, "", true // computed length; checked once every parameter is known
	}
	if paramType.Kind == TypeTypeParam {
		bound := tpBounds[paramType.Name]
		if existing, exists := subst[paramType.Name]; exists {
			if existing.Equal(argType) {
				return false, "", true
			}
			// Allow untyped literal to unify with existing concrete binding.
			if argType.Untyped && argType.Kind == existing.Kind {
				return false, "", true
			}
			if existing.Untyped && existing.Kind == argType.Kind {
				subst[paramType.Name] = argType
				return false, "", true
			}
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
		// Try auto-projecting a struct to a unique view implementing bound.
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
		if argType.Kind == TypeArray && (paramType.LenParam != nil || argType.Len == paramType.Len) {
			if n := paramType.LenParam; n != nil && n.Name != "" {
				if _, _, ok := c.matchTypePattern(n, &Type{Kind: TypeConst, Len: argType.Len, Elem: UsizeType()}, subst, tpBounds, sp); !ok {
					return false, "", false
				}
			}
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
	case TypeOwn, TypeList:
		if argType.Kind == paramType.Kind {
			_, _, ok := c.matchTypePattern(paramType.Elem, argType.Elem, subst, tpBounds, sp)
			return false, "", ok
		}
	case TypeUnion:
		if argType.Kind == TypeUnion {
			matchedArg := make([]bool, len(argType.Members))
			var unmatchedParam []*Type
			for _, pm := range paramType.Members {
				if typeContainsTypeParam(pm) {
					unmatchedParam = append(unmatchedParam, pm)
					continue
				}
				idx := argType.UnionIndex(pm)
				if idx < 0 {
					return false, "", false
				}
				matchedArg[idx] = true
			}
			var unmatchedArg []*Type
			for i, am := range argType.Members {
				if !matchedArg[i] {
					unmatchedArg = append(unmatchedArg, am)
				}
			}
			if len(unmatchedParam) == 0 && len(unmatchedArg) == 0 {
				return false, "", true
			}
			if len(unmatchedParam) == 1 && len(unmatchedArg) >= 1 {
				if len(unmatchedArg) == 1 {
					_, _, ok := c.matchTypePattern(unmatchedParam[0], unmatchedArg[0], subst, tpBounds, sp)
					return false, "", ok
				}
				if unmatchedParam[0].Kind == TypeTypeParam {
					_, _, ok := c.matchTypePattern(unmatchedParam[0], UnionType(unmatchedArg...), subst, tpBounds, sp)
					return false, "", ok
				}
			}
			return false, "", false
		}
	case TypeMap:
		if argType.Kind == TypeMap {
			_, _, okK := c.matchTypePattern(paramType.Key, argType.Key, subst, tpBounds, sp)
			_, _, okV := c.matchTypePattern(paramType.Val, argType.Val, subst, tpBounds, sp)
			return false, "", okK && okV
		}
	case TypeTuple:
		if argType.Kind == TypeTuple && len(argType.Elems) == len(paramType.Elems) {
			allOK := true
			for i := range paramType.Elems {
				_, _, ok := c.matchTypePattern(paramType.Elems[i], argType.Elems[i], subst, tpBounds, sp)
				if !ok {
					allOK = false
				}
			}
			return false, "", allOK
		}
	case TypeFn:
		if argType.Kind == TypeFn && len(argType.FnParams) == len(paramType.FnParams) {
			allOK := true
			for i := range paramType.FnParams {
				_, _, ok := c.matchTypePattern(paramType.FnParams[i], argType.FnParams[i], subst, tpBounds, sp)
				if !ok {
					allOK = false
				}
			}
			_, _, okR := c.matchTypePattern(paramType.FnReturn, argType.FnReturn, subst, tpBounds, sp)
			return false, "", allOK && okR
		}
	case TypeVec:
		if argType.Kind == TypeVec && argType.Len == paramType.Len {
			_, _, ok := c.matchTypePattern(paramType.Elem, argType.Elem, subst, tpBounds, sp)
			return false, "", ok
		}
	case TypeStruct:
		if len(paramType.TypeArgs) > 0 && argType.Kind == TypeStruct {
			if len(argType.TypeArgs) > 0 && argType.Name == paramType.Name && len(argType.TypeArgs) == len(paramType.TypeArgs) {
				allOK := true
				for i := range paramType.TypeArgs {
					_, _, ok := c.matchTypePattern(paramType.TypeArgs[i], argType.TypeArgs[i], subst, tpBounds, sp)
					if !ok {
						allOK = false
					}
				}
				return false, "", allOK
			}
			if meta := c.structInstMeta[argType.Name]; meta != nil && meta.templateName == paramType.Name && len(meta.typeArgs) == len(paramType.TypeArgs) {
				allOK := true
				for i := range paramType.TypeArgs {
					_, _, ok := c.matchTypePattern(paramType.TypeArgs[i], meta.typeArgs[i], subst, tpBounds, sp)
					if !ok {
						allOK = false
					}
				}
				return false, "", allOK
			}
		}
	}
	return false, "", true
}

func (c *checker) monomorphizeFunc(tpl *funcTemplate, ownerOverride string, typeArgs []*Type, subst map[string]*Type, callSpan span.Span) *FuncDef {
	owner := tpl.ownerType
	if ownerOverride != "" {
		owner = ownerOverride
	}
	mangled := mangleFuncName(owner, tpl.decl.Name, typeArgs)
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
	savedSelf := c.curSelfType
	savedFunc := c.curFunc
	savedScope := c.scope
	savedLoop := c.loopDepth
	savedUnsafe := c.inUnsafe
	savedValuePos := c.valuePos

	c.typeSubst = substCopy
	if owner != "" {
		c.curSelfType = c.resolveNominalType(owner, tpl.decl.Span)
	} else {
		c.curSelfType = nil
	}

	params := make([]*ParamDef, 0, len(tpl.rawParams))
	for i, rp := range tpl.rawParams {
		var pt *Type
		if rp.IsSelf && rp.Type == nil {
			pt = c.curSelfType
		} else if tpName, ok := tpl.paramTypeParams[i]; ok {
			pt = substCopy[tpName]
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
		OwnerType:     owner,
		InterfaceName: tpl.interfaceName,
		IsMethod:      tpl.isMethod,
		IsUnsafe:      tpl.decl.Unsafe,
		CC:            cc,
		InlineMode:    parseInlineMode(tpl.attrs),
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
	c.funcDeclByMangled[mangled] = tpl.decl
	if ownerOverride != "" && len(typeArgs) == 0 {
		if c.prog.Methods[owner] == nil {
			c.prog.Methods[owner] = make(map[string]*FuncDef)
		}
		c.prog.Methods[owner][tpl.decl.Name] = fn
	}

	c.curFunc = fn
	c.scope = newScope(nil)
	c.loopDepth = 0
	c.inUnsafe = fn.IsUnsafe
	c.valuePos = false

	for _, p := range fn.Params {
		c.scope.define(p.Name, p.Type, p.Mode == ModeMut, p.IsSelf)
	}

	if tpl.decl.Body != nil {
		fn.Body = c.checkFuncBody(tpl.decl.Body, fn.ReturnType)
	}

	// Restore checker state.
	c.typeSubst = savedSubst
	c.curSelfType = savedSelf
	c.curFunc = savedFunc
	c.scope = savedScope
	c.loopDepth = savedLoop
	c.inUnsafe = savedUnsafe
	c.valuePos = savedValuePos

	return fn
}

func (c *checker) checkGenericCall(
	tpl *funcTemplate,
	receiver Expr,
	receiverMode ParamMode,
	ownerOverride string,
	presetSubst map[string]*Type,
	args []ast.CallArg,
	callSpan span.Span,
) *CallExpr {
	return c.checkGenericCallWith(tpl, receiver, receiverMode, ownerOverride, presetSubst, nil, args, callSpan)
}

// checkGenericCallWith is checkGenericCall with explicit type arguments (`id[u64](5)`).
func (c *checker) checkGenericCallWith(
	tpl *funcTemplate,
	receiver Expr,
	receiverMode ParamMode,
	ownerOverride string,
	presetSubst map[string]*Type,
	explicit []ast.TypeArg,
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
	for k, v := range presetSubst {
		subst[k] = v
	}
	if explicit != nil {
		targs := c.resolveTypeArgs(explicit, tpl.decl.TypeParams, tpl.decl.TypeParamTypes)
		if len(targs) != len(tpl.decl.TypeParams) {
			if targs != nil {
				c.errorf("E0201", callSpan, fmt.Sprintf("function `%s` expects %d type argument(s), got %d",
					tpl.decl.Name, len(tpl.decl.TypeParams), len(targs)))
			}
			return &CallExpr{CalleeName: tpl.decl.Name, Type: ErrorType(), Span: callSpan}
		}
		for i, name := range tpl.decl.TypeParams {
			subst[name] = targs[i]
		}
	}

	// Build raw parameter pattern types with type params in scope.
	savedSubst := c.typeSubst
	savedSelf := c.curSelfType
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
	if ownerOverride != "" {
		c.curSelfType = c.resolveNominalType(ownerOverride, callSpan)
	}
	paramPatterns := make([]*Type, expectedCount)
	paramModes := make([]ParamMode, expectedCount)
	for i := 0; i < expectedCount; i++ {
		rawIdx := i + paramOffset
		rp := tpl.rawParams[rawIdx]
		if tpName, ok := tpl.paramTypeParams[rawIdx]; ok {
			if rep, bound := subst[tpName]; bound {
				paramPatterns[i] = rep
			} else {
				paramPatterns[i] = TypeParamType(tpName, tpBounds[tpName])
			}
		} else {
			paramPatterns[i] = c.resolveType(rp.Type)
		}
		paramModes[i] = convertParamMode(rp.Mode)
	}
	c.typeSubst = savedSubst
	c.curSelfType = savedSelf

	hirArgs := make([]Expr, expectedCount)
	argModes := make([]ParamMode, expectedCount)
	isViewProj := make([]bool, expectedCount)
	viewNames := make([]string, expectedCount)

	for i, arg := range args {
		am := convertParamMode(arg.Mode)
		valNode := arg.Value
		if am == ModeRead {
			if u, ok := valNode.(*ast.UnaryExpr); ok && u.Op == ast.UnaryMove {
				am = ModeMove
			}
		}
		argModes[i] = am
		expected := paramPatterns[i]
		if expected != nil && typeContainsTypeParam(expected) {
			if len(subst) > 0 {
				sub := c.substType(expected, subst)
				if !typeContainsTypeParam(sub) {
					expected = sub
				} else {
					expected = nil
				}
			} else {
				expected = nil
			}
			// Only the length is unknown: the element type still guides literals.
			if pt := paramPatterns[i]; expected == nil && pt.Kind == TypeArray && !typeContainsTypeParam(c.substType(pt.Elem, subst)) {
				expected = &Type{Kind: TypeArray, Elem: c.substType(pt.Elem, subst), LenParam: pt.LenParam}
			}
		}

		if am == ModeMut && expected != nil {
			if id, ok := valNode.(*ast.IdentExpr); ok {
				if v := c.scope.lookup(id.Name); v != nil {
					if _, narrowed := c.narrow[v]; narrowed && expected.Equal(v.typ) {
						delete(c.narrow, v)
					}
				}
			}
		}
		var aexpr Expr
		if expected != nil && expected.Kind == TypeView {
			aexpr = c.checkExprVal(valNode, nil, true)
		} else {
			aexpr = c.checkExprVal(valNode, expected, true)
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
			aexpr, isViewProj[i], viewNames[i] = c.coerceCallArg(expected, aexpr, am, arg.Span)
		}

		hirArgs[i] = aexpr
	}

	// Verify all type params were inferred and build ordered mangling typeArgs list
	// (only for type params not already baked into ownerOverride).
	var mangledTypeArgs []*Type
	for _, tp := range tpl.typeParams {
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
		if (rt.Kind == TypeConst) != (tp.ConstType != nil) {
			c.errorf("E0201", callSpan, fmt.Sprintf("generic parameter `%s` of `%s` cannot be `%s`", tp.Name, tpl.decl.Name, rt.String()))
			return &CallExpr{CalleeName: tpl.decl.Name, Type: ErrorType(), Span: callSpan}
		}
		if rt.Kind == TypeConst {
			rt = &Type{Kind: TypeConst, Len: rt.Len, Elem: tp.ConstType}
			subst[tp.Name] = rt
			c.checkConstArgFits(rt, callSpan)
		}
		if rt.Kind == TypeInt && rt.Untyped {
			rt = materializeUntyped(rt)
			subst[tp.Name] = rt
		}
		if _, isPreset := presetSubst[tp.Name]; !isPreset {
			mangledTypeArgs = append(mangledTypeArgs, rt)
		}
	}

	// Finalize any arguments whose expected type still contained a type param during checking.
	for i := 0; i < expectedCount; i++ {
		if paramPatterns[i] == nil || !typeContainsTypeParam(paramPatterns[i]) {
			continue
		}
		concrete := c.substType(paramPatterns[i], subst)
		if typeContainsTypeParam(concrete) { // a length computed from constant parameters
			c.typeSubst = subst
			concrete = c.resolveType(tpl.rawParams[i+paramOffset].Type)
			c.typeSubst = savedSubst
		}
		if !isViewProj[i] {
			hirArgs[i], isViewProj[i], viewNames[i] = c.coerceCallArg(concrete, hirArgs[i], argModes[i], args[i].Span)
		}
	}

	fn := c.monomorphizeFunc(tpl, ownerOverride, mangledTypeArgs, subst, callSpan)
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

func fnModeMangle(m ParamMode) string {
	if m == ModeRead {
		return ""
	}
	return m.String() + "_"
}
