package hir

import (
	"fmt"

	"silica/internal/ast"
	"silica/internal/span"
)

// closureCaptureFrame tracks outer variables referenced while type-checking a closure body.
type closureCaptureFrame struct {
	boundary *scope // first scope belonging to the closure (outer vars live in ancestors of boundary.parent)
	order    []string
	byName   map[string]*ClosureCapture
}

// closureParamBinding maps a `fn(...)` parameter name inside a specialized callee
// to the closure's synthesized env pointer parameter and helper function.
type closureParamBinding struct {
	envParam string
	clFunc   string
	fnType   *Type
}

// recordClosureCapture records a reference to an outer variable inside the current closure(s).
func (c *checker) recordClosureCapture(name string, v *varEntry, isMut bool, sp span.Span) {
	if len(c.closureStack) == 0 || v == nil {
		return
	}
	for i := len(c.closureStack) - 1; i >= 0; i-- {
		frame := c.closureStack[i]
		if isDeclaredAtOrBelow(c.scope, frame.boundary, name) {
			break
		}
		if capInfo, exists := frame.byName[name]; exists {
			if isMut {
				capInfo.IsMut = true
			}
		} else {
			ci := &ClosureCapture{
				Name:  name,
				Type:  v.typ,
				IsMut: isMut,
				Span:  sp,
			}
			frame.byName[name] = ci
			frame.order = append(frame.order, name)
		}
	}
}

func (c *checker) recordClosureMutExpr(expr Expr, sp span.Span) {
	if len(c.closureStack) == 0 || expr == nil {
		return
	}
	switch e := expr.(type) {
	case *IdentExpr:
		if !e.IsConst {
			if v := c.scope.lookup(e.Name); v != nil {
				c.recordClosureCapture(e.Name, v, true, sp)
			}
		}
	case *FieldExpr:
		c.recordClosureMutExpr(e.Target, sp)
	case *IndexExpr:
		c.recordClosureMutExpr(e.Target, sp)
	case *SliceRangeExpr:
		c.recordClosureMutExpr(e.Target, sp)
	case *NarrowMemberExpr:
		c.recordClosureMutExpr(e.Base, sp)
	case *UnionSubsetExpr:
		c.recordClosureMutExpr(e.Base, sp)
	}
}

func isDeclaredAtOrBelow(cur, boundary *scope, name string) bool {
	for s := cur; s != nil; s = s.parent {
		if _, ok := s.vars[name]; ok {
			return true
		}
		if s == boundary {
			return false
		}
	}
	return false
}

// checkClosure type-checks a closure literal `|x| expr` or `|| { ... }`.
func (c *checker) checkClosure(e *ast.ClosureExpr, expected *Type) Expr {
	var expFn *Type
	if expected != nil && expected.Kind == TypeFn {
		expFn = expected
	}

	params := make([]*ParamDef, len(e.Params))
	paramTypes := make([]*Type, len(e.Params))
	paramModes := make([]ParamMode, len(e.Params))
	for i, ap := range e.Params {
		mode := convertParamMode(ap.Mode)
		var pt *Type
		if ap.Type != nil {
			pt = c.resolveType(ap.Type)
		} else if expFn != nil && i < len(expFn.FnParams) {
			pt = expFn.FnParams[i]
			if !ap.HasExplicitMode && i < len(expFn.FnModes) {
				mode = expFn.FnModes[i]
			}
		} else {
			c.errorf("E0201", ap.Span, fmt.Sprintf("cannot infer type of closure parameter `%s`; add an explicit type", ap.Name))
			pt = ErrorType()
		}
		params[i] = &ParamDef{
			Name: ap.Name,
			Mode: mode,
			Type: pt,
			Span: ap.Span,
		}
		paramTypes[i] = pt
		paramModes[i] = mode
	}

	var expRet *Type
	if expFn != nil {
		expRet = expFn.FnReturn
	}

	// Push closure scope and capture frame.
	savedScope := c.scope
	savedFunc := c.curFunc
	savedLoop := c.loopDepth
	savedDefer := c.inDefer
	clScope := newScope(savedScope)
	c.scope = clScope
	c.curFunc = &FuncDef{ReturnType: expRet}
	c.loopDepth = 0
	c.inDefer = false

	for _, pd := range params {
		c.scope.define(pd.Name, pd.Type, pd.Mode == ModeMut || pd.Mode == ModeMove, false)
	}

	frame := &closureCaptureFrame{
		boundary: clScope,
		byName:   make(map[string]*ClosureCapture),
	}
	c.closureStack = append(c.closureStack, frame)

	body := c.checkBlock(e.Body, expRet, expRet == nil || expRet.Kind != TypeVoid)

	c.closureStack = c.closureStack[:len(c.closureStack)-1]
	c.scope = savedScope
	c.curFunc = savedFunc
	c.loopDepth = savedLoop
	c.inDefer = savedDefer

	retType := VoidType()
	if expRet != nil && expRet.Kind != TypeError {
		retType = expRet
	} else if body != nil && body.Type != nil && body.Type.Kind != TypeError {
		retType = body.Type
	}

	captures := make([]ClosureCapture, 0, len(frame.order))
	for _, name := range frame.order {
		captures = append(captures, *frame.byName[name])
	}

	c.closureSeq++
	clID := c.closureSeq
	mangled := fmt.Sprintf("__slc_cl_%d", clID)
	envStruct := ""

	if len(captures) == 0 {
		fn := &FuncDef{
			Name:        mangled,
			MangledName: mangled,
			Params:      params,
			ReturnType:  retType,
			Body:        body,
			Span:        e.Span,
		}
		c.prog.FuncByMangled[mangled] = fn
		c.prog.Funcs = append(c.prog.Funcs, fn)
	} else {
		envStruct = fmt.Sprintf("__slc_cl_env_%d", clID)
		sd := &StructDef{
			Name:        envStruct,
			Fields:      make(map[string]*FieldDef),
			IsSynthetic: true,
			Span:        e.Span,
		}
		capMap := make(map[string]ClosureCapture, len(captures))
		for _, capInfo := range captures {
			ft := PtrType(capInfo.Type, capInfo.IsMut)
			if capInfo.Type != nil && capInfo.Type.Kind == TypeArray {
				ft = PtrType(capInfo.Type.Elem, capInfo.IsMut)
			}
			sd.Fields[capInfo.Name] = &FieldDef{
				Name: capInfo.Name,
				Type: ft,
				Span: capInfo.Span,
			}
			sd.Order = append(sd.Order, capInfo.Name)
			capMap[capInfo.Name] = capInfo
		}
		c.prog.Structs[envStruct] = sd
		c.prog.StructOrder = append(c.prog.StructOrder, envStruct)

		envParamName := "__slc_env"
		envParamType := PtrType(StructType(envStruct), true)
		rewriteBlockCaptures(body, envParamName, envParamType, capMap)

		helperParams := make([]*ParamDef, 0, len(params)+1)
		helperParams = append(helperParams, &ParamDef{
			Name: envParamName,
			Mode: ModeRead,
			Type: envParamType,
			Span: e.Span,
		})
		helperParams = append(helperParams, params...)
		fn := &FuncDef{
			Name:        mangled,
			MangledName: mangled,
			Params:      helperParams,
			ReturnType:  retType,
			IsUnsafe:    true,
			Body:        body,
			Span:        e.Span,
		}
		c.prog.FuncByMangled[mangled] = fn
		c.prog.Funcs = append(c.prog.Funcs, fn)
	}

	return &ClosureExpr{
		Params:        params,
		ReturnType:    retType,
		Captures:      captures,
		Body:          body,
		Type:          FnType(paramTypes, paramModes, retType),
		MangledName:   mangled,
		EnvStructName: envStruct,
		Span:          e.Span,
	}
}

// specializeClosureCall specializes a direct call whose arguments contain one or
// more capturing closures, replacing each closure param with a stack env pointer.
func (c *checker) specializeClosureCall(call *CallExpr) {
	if call == nil || call.IsExtern || call.IsBuiltinRuntime || call.Callee != nil || call.CalleeMangled == "" {
		return
	}
	hasCap := false
	for _, a := range call.Args {
		if cl, ok := a.(*ClosureExpr); ok && cl.EnvStructName != "" {
			hasCap = true
			break
		}
	}
	if !hasCap {
		return
	}
	origFn := c.prog.FuncByMangled[call.CalleeMangled]
	decl := c.funcDeclByMangled[call.CalleeMangled]
	if origFn == nil || decl == nil {
		return
	}

	c.closureSeq++
	specMangled := fmt.Sprintf("%s__cl_%d", call.CalleeMangled, c.closureSeq)

	paramOffset := 0
	if call.IsMethod && call.Receiver != nil {
		paramOffset = 1
	}
	specParams := make([]*ParamDef, len(origFn.Params))
	bindings := make(map[string]closureParamBinding)
	for i, pd := range origFn.Params {
		cp := *pd
		argIdx := i - paramOffset
		if argIdx >= 0 && argIdx < len(call.Args) {
			if cl, ok := call.Args[argIdx].(*ClosureExpr); ok && cl.EnvStructName != "" {
				cl.Specialized = true
				envParamName := fmt.Sprintf("__cl_env_%d", argIdx)
				bindings[pd.Name] = closureParamBinding{
					envParam: envParamName,
					clFunc:   cl.MangledName,
					fnType:   cl.Type,
				}
				cp.Name = envParamName
				cp.Mode = ModeRead
				cp.Type = PtrType(StructType(cl.EnvStructName), true)
			}
		}
		specParams[i] = &cp
	}

	specFn := &FuncDef{
		Name:          origFn.Name,
		MangledName:   specMangled,
		OwnerType:     origFn.OwnerType,
		InterfaceName: origFn.InterfaceName,
		IsMethod:      origFn.IsMethod,
		IsUnsafe:      origFn.IsUnsafe,
		Params:        specParams,
		ReturnType:    origFn.ReturnType,
		Span:          origFn.Span,
	}
	c.prog.FuncByMangled[specMangled] = specFn
	c.prog.Funcs = append(c.prog.Funcs, specFn)

	savedScope := c.scope
	savedFunc := c.curFunc
	savedLoop := c.loopDepth
	savedDefer := c.inDefer
	savedUnsafe := c.inUnsafe
	savedValuePos := c.valuePos
	savedBindings := c.closureParamMap
	savedStack := c.closureStack

	c.scope = newScope(nil)
	c.curFunc = specFn
	c.loopDepth = 0
	c.inDefer = false
	c.inUnsafe = specFn.IsUnsafe
	c.valuePos = false
	c.closureParamMap = bindings
	c.closureStack = nil

	for _, p := range specFn.Params {
		c.scope.define(p.Name, p.Type, p.Mode == ModeMut || p.Mode == ModeMove, p.IsSelf)
	}
	specFn.Body = c.checkBlock(decl.Body, specFn.ReturnType, specFn.ReturnType.Kind != TypeVoid)

	c.scope = savedScope
	c.curFunc = savedFunc
	c.loopDepth = savedLoop
	c.inDefer = savedDefer
	c.inUnsafe = savedUnsafe
	c.valuePos = savedValuePos
	c.closureParamMap = savedBindings
	c.closureStack = savedStack

	call.CalleeMangled = specMangled
}

// --- HIR capture rewriter (replaces captured `x` with `*(__slc_env->x)`) ---

func rewriteBlockCaptures(blk *Block, envName string, envType *Type, caps map[string]ClosureCapture) {
	if blk == nil {
		return
	}
	shadow := make(map[string]bool)
	for _, st := range blk.Stmts {
		rewriteStmtCaptures(st, envName, envType, caps, shadow)
	}
	if blk.TailExpr != nil {
		blk.TailExpr = rewriteExprCaptures(blk.TailExpr, envName, envType, caps, shadow)
	}
}

func rewriteStmtCaptures(st Stmt, envName string, envType *Type, caps map[string]ClosureCapture, shadow map[string]bool) {
	switch s := st.(type) {
	case *LetStmt:
		s.Init = rewriteExprCaptures(s.Init, envName, envType, caps, shadow)
		shadow[s.Name] = true
	case *LetTupleStmt:
		s.Init = rewriteExprCaptures(s.Init, envName, envType, caps, shadow)
		for _, n := range s.Names {
			shadow[n] = true
		}
	case *ReturnStmt:
		s.Value = rewriteExprCaptures(s.Value, envName, envType, caps, shadow)
	case *AssignStmt:
		s.LHS = rewriteExprCaptures(s.LHS, envName, envType, caps, shadow)
		s.RHS = rewriteExprCaptures(s.RHS, envName, envType, caps, shadow)
	case *ExprStmt:
		s.Expr = rewriteExprCaptures(s.Expr, envName, envType, caps, shadow)
	case *WhileStmt:
		s.Cond = rewriteExprCaptures(s.Cond, envName, envType, caps, shadow)
		rewriteBlockCaptures(s.Body, envName, envType, caps)
	case *ForInStmt:
		s.Lo = rewriteExprCaptures(s.Lo, envName, envType, caps, shadow)
		s.Hi = rewriteExprCaptures(s.Hi, envName, envType, caps, shadow)
		s.Coll = rewriteExprCaptures(s.Coll, envName, envType, caps, shadow)
		rewriteBlockCaptures(s.Body, envName, envType, caps)
	case *ForClauseStmt:
		if s.Init != nil {
			rewriteStmtCaptures(s.Init, envName, envType, caps, shadow)
		}
		s.Cond = rewriteExprCaptures(s.Cond, envName, envType, caps, shadow)
		if s.Post != nil {
			rewriteStmtCaptures(s.Post, envName, envType, caps, shadow)
		}
		rewriteBlockCaptures(s.Body, envName, envType, caps)
	case *DeferStmt:
		rewriteBlockCaptures(s.Body, envName, envType, caps)
	}
}

func rewriteExprCaptures(ex Expr, envName string, envType *Type, caps map[string]ClosureCapture, shadow map[string]bool) Expr {
	if ex == nil {
		return nil
	}
	switch e := ex.(type) {
	case *IdentExpr:
		if e.IsConst || shadow[e.Name] {
			return e
		}
		if capInfo, ok := caps[e.Name]; ok {
			ptrType := PtrType(capInfo.Type, capInfo.IsMut)
			if capInfo.Type != nil && capInfo.Type.Kind == TypeArray {
				ptrType = PtrType(capInfo.Type.Elem, capInfo.IsMut)
				return &PtrFieldExpr{
					Ptr:   &IdentExpr{Name: envName, Type: envType, Span: e.Span},
					Field: capInfo.Name,
					Type:  ptrType,
					Span:  e.Span,
				}
			}
			pf := &PtrFieldExpr{
				Ptr:   &IdentExpr{Name: envName, Type: envType, Span: e.Span},
				Field: capInfo.Name,
				Type:  ptrType,
				Span:  e.Span,
			}
			return &UnaryExpr{Op: UnaryDeref, Operand: pf, Type: capInfo.Type, Span: e.Span}
		}
		return e
	case *UnaryExpr:
		e.Operand = rewriteExprCaptures(e.Operand, envName, envType, caps, shadow)
	case *BinaryExpr:
		e.Left = rewriteExprCaptures(e.Left, envName, envType, caps, shadow)
		e.Right = rewriteExprCaptures(e.Right, envName, envType, caps, shadow)
	case *CallExpr:
		e.Callee = rewriteExprCaptures(e.Callee, envName, envType, caps, shadow)
		e.Receiver = rewriteExprCaptures(e.Receiver, envName, envType, caps, shadow)
		for i, a := range e.Args {
			e.Args[i] = rewriteExprCaptures(a, envName, envType, caps, shadow)
		}
	case *FieldExpr:
		e.Target = rewriteExprCaptures(e.Target, envName, envType, caps, shadow)
	case *PtrFieldExpr:
		e.Ptr = rewriteExprCaptures(e.Ptr, envName, envType, caps, shadow)
	case *IndexExpr:
		e.Target = rewriteExprCaptures(e.Target, envName, envType, caps, shadow)
		e.Index = rewriteExprCaptures(e.Index, envName, envType, caps, shadow)
	case *SliceRangeExpr:
		e.Target = rewriteExprCaptures(e.Target, envName, envType, caps, shadow)
		e.Lo = rewriteExprCaptures(e.Lo, envName, envType, caps, shadow)
		e.Hi = rewriteExprCaptures(e.Hi, envName, envType, caps, shadow)
	case *ConvertExpr:
		e.Src = rewriteExprCaptures(e.Src, envName, envType, caps, shadow)
	case *MoveExpr:
		e.Value = rewriteExprCaptures(e.Value, envName, envType, caps, shadow)
	case *UnionWrapExpr:
		e.Value = rewriteExprCaptures(e.Value, envName, envType, caps, shadow)
	case *NarrowMemberExpr:
		e.Base = rewriteExprCaptures(e.Base, envName, envType, caps, shadow)
	case *UnionSubsetExpr:
		e.Base = rewriteExprCaptures(e.Base, envName, envType, caps, shadow)
	case *CoalesceExpr:
		e.Left = rewriteExprCaptures(e.Left, envName, envType, caps, shadow)
		e.Right = rewriteExprCaptures(e.Right, envName, envType, caps, shadow)
	case *TryExpr:
		e.Expr = rewriteExprCaptures(e.Expr, envName, envType, caps, shadow)
	case *BlockExpr:
		rewriteBlockCaptures(e.Block, envName, envType, caps)
	case *UnsafeExpr:
		rewriteBlockCaptures(e.Body, envName, envType, caps)
	case *ScopeExpr:
		rewriteBlockCaptures(e.Body, envName, envType, caps)
	case *IfExpr:
		e.Cond = rewriteExprCaptures(e.Cond, envName, envType, caps, shadow)
		rewriteBlockCaptures(e.Then, envName, envType, caps)
		e.Else = rewriteExprCaptures(e.Else, envName, envType, caps, shadow)
	case *StructLitExpr:
		for i := range e.Fields {
			e.Fields[i].Value = rewriteExprCaptures(e.Fields[i].Value, envName, envType, caps, shadow)
		}
	case *TupleLitExpr:
		for i, el := range e.Elems {
			e.Elems[i] = rewriteExprCaptures(el, envName, envType, caps, shadow)
		}
	case *TupleIndexExpr:
		e.Target = rewriteExprCaptures(e.Target, envName, envType, caps, shadow)
	case *ArrayLitExpr:
		for i, el := range e.Elems {
			e.Elems[i] = rewriteExprCaptures(el, envName, envType, caps, shadow)
		}
	case *CollOpExpr:
		e.Receiver = rewriteExprCaptures(e.Receiver, envName, envType, caps, shadow)
		for i, a := range e.Args {
			e.Args[i] = rewriteExprCaptures(a, envName, envType, caps, shadow)
		}
	case *StringOpExpr:
		e.Receiver = rewriteExprCaptures(e.Receiver, envName, envType, caps, shadow)
		for i, a := range e.Args {
			e.Args[i] = rewriteExprCaptures(a, envName, envType, caps, shadow)
		}
	case *ViewProjExpr:
		e.Target = rewriteExprCaptures(e.Target, envName, envType, caps, shadow)
	}
	return ex
}
