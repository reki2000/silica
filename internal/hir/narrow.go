package hir

import (
	"silica/internal/ast"
)

type narrowEntry struct {
	origType   *Type
	narrowType *Type
}

type narrowFact struct {
	entry    *varEntry
	origType *Type
	thenType *Type
	elseType *Type
}

func (c *checker) activeVarType(v *varEntry) *Type {
	if v == nil {
		return ErrorType()
	}
	if ne, ok := c.narrow[v]; ok && ne.narrowType != nil {
		return ne.narrowType
	}
	return v.typ
}

func cloneNarrow(m map[*varEntry]narrowEntry) map[*varEntry]narrowEntry {
	if len(m) == 0 {
		return nil
	}
	cp := make(map[*varEntry]narrowEntry, len(m))
	for k, v := range m {
		cp[k] = v
	}
	return cp
}

func applyNarrowFacts(dst map[*varEntry]narrowEntry, facts []narrowFact, useThen bool) map[*varEntry]narrowEntry {
	if len(facts) == 0 {
		return dst
	}
	for _, f := range facts {
		if f.entry == nil || f.origType == nil {
			continue
		}
		t := f.elseType
		if useThen {
			t = f.thenType
		}
		if t == nil || t.Kind == TypeError {
			continue
		}
		if t.Equal(f.origType) {
			if dst != nil {
				delete(dst, f.entry)
			}
			continue
		}
		if dst == nil {
			dst = make(map[*varEntry]narrowEntry, len(facts))
		}
		dst[f.entry] = narrowEntry{origType: f.origType, narrowType: t}
	}
	return dst
}

func intersectNarrow(a, b map[*varEntry]narrowEntry) map[*varEntry]narrowEntry {
	if len(a) == 0 || len(b) == 0 {
		return nil
	}
	var out map[*varEntry]narrowEntry
	for k, ea := range a {
		if eb, ok := b[k]; ok && ea.narrowType != nil && eb.narrowType != nil && ea.narrowType.Equal(eb.narrowType) {
			if out == nil {
				out = make(map[*varEntry]narrowEntry)
			}
			out[k] = ea
		}
	}
	return out
}

func invalidateNarrowByNames(m map[*varEntry]narrowEntry, names map[string]bool) {
	if len(m) == 0 || len(names) == 0 {
		return
	}
	for v := range m {
		if names[v.name] {
			delete(m, v)
		}
	}
}

func mergeFactsByVar(lhs, rhs []narrowFact, isAnd bool) []narrowFact {
	if len(lhs) == 0 && len(rhs) == 0 {
		return nil
	}
	var out []narrowFact
	index := make(map[*varEntry]int, len(lhs)+len(rhs))

	if isAnd {
		// For `a && b`, both must hold in `then`; `else` yields no single narrowing.
		for _, f := range lhs {
			if f.thenType == nil {
				continue
			}
			index[f.entry] = len(out)
			out = append(out, narrowFact{entry: f.entry, origType: f.origType, thenType: f.thenType})
		}
		for _, f := range rhs {
			if f.thenType == nil {
				continue
			}
			if idx, ok := index[f.entry]; ok {
				out[idx].thenType = f.thenType
			} else {
				index[f.entry] = len(out)
				out = append(out, narrowFact{entry: f.entry, origType: f.origType, thenType: f.thenType})
			}
		}
		return out
	}

	// For `a || b`, both must be false in `else`.
	// In `then`, a variable narrows only if BOTH sides constrain it (union of the two).
	lhsThen := make(map[*varEntry]*Type, len(lhs))
	for _, f := range lhs {
		if f.thenType != nil {
			lhsThen[f.entry] = f.thenType
		}
		if f.elseType != nil {
			index[f.entry] = len(out)
			out = append(out, narrowFact{entry: f.entry, origType: f.origType, elseType: f.elseType})
		}
	}
	for _, f := range rhs {
		var combinedThen *Type
		if lt, ok := lhsThen[f.entry]; ok && f.thenType != nil {
			combinedThen = UnionType(lt, f.thenType)
		}
		if idx, ok := index[f.entry]; ok {
			if f.elseType != nil {
				out[idx].elseType = f.elseType
			}
			if combinedThen != nil {
				out[idx].thenType = combinedThen
			}
		} else if f.elseType != nil || combinedThen != nil {
			index[f.entry] = len(out)
			out = append(out, narrowFact{
				entry:    f.entry,
				origType: f.origType,
				thenType: combinedThen,
				elseType: f.elseType,
			})
		}
	}
	return out
}

func (c *checker) extractConditionFacts(cond Expr) []narrowFact {
	if cond == nil {
		return nil
	}
	switch x := cond.(type) {
	case *TypeTestExpr:
		id, ok := x.Value.(*IdentExpr)
		if !ok || !id.IsLocal || id.IsConst {
			return nil
		}
		v := c.scope.lookup(id.Name)
		if v == nil || !v.isLocal || v.typ == nil || v.typ.Kind != TypeUnion {
			return nil
		}
		active := c.activeVarType(v)
		if active == nil || active.Kind != TypeUnion {
			return nil
		}
		var matched []*Type
		for _, idx := range x.TargetIndices {
			if idx >= 0 && idx < len(v.typ.Members) {
				mem := v.typ.Members[idx]
				if active.UnionIndex(mem) >= 0 {
					matched = append(matched, mem)
				}
			}
		}
		if len(matched) == 0 {
			return nil
		}
		thenT := UnionType(matched...)
		elseT := active.UnionWithout(matched...)
		if x.Negated {
			thenT, elseT = elseT, thenT
		}
		if thenT != nil && thenT.Kind == TypeError {
			thenT = nil
		}
		if elseT != nil && elseT.Kind == TypeError {
			elseT = nil
		}
		if thenT == nil && elseT == nil {
			return nil
		}
		return []narrowFact{{
			entry:    v,
			origType: v.typ,
			thenType: thenT,
			elseType: elseT,
		}}

	case *OptionOpExpr:
		if x.Op != OptIsSome && x.Op != OptIsNone {
			return nil
		}
		recv := x.Receiver
		if sub, ok := recv.(*UnionSubsetExpr); ok {
			recv = sub.Base
		}
		id, ok := recv.(*IdentExpr)
		if !ok || !id.IsLocal || id.IsConst {
			return nil
		}
		v := c.scope.lookup(id.Name)
		if v == nil || !v.isLocal || v.typ == nil || v.typ.Kind != TypeUnion {
			return nil
		}
		active := c.activeVarType(v)
		elem, ok := active.OptionElem()
		if !ok {
			return nil
		}
		thenT, elseT := elem, NoneType()
		if x.Op == OptIsNone {
			thenT, elseT = NoneType(), elem
		}
		return []narrowFact{{
			entry:    v,
			origType: v.typ,
			thenType: thenT,
			elseType: elseT,
		}}

	case *UnaryExpr:
		if x.Op != UnaryNot {
			return nil
		}
		inner := c.extractConditionFacts(x.Operand)
		if len(inner) == 0 {
			return nil
		}
		out := make([]narrowFact, len(inner))
		for i, f := range inner {
			out[i] = narrowFact{
				entry:    f.entry,
				origType: f.origType,
				thenType: f.elseType,
				elseType: f.thenType,
			}
		}
		return out

	case *BinaryExpr:
		if x.Op == BinLogAnd {
			lhs := c.extractConditionFacts(x.Left)
			saved := c.narrow
			if len(lhs) > 0 {
				c.narrow = applyNarrowFacts(cloneNarrow(c.narrow), lhs, true)
			}
			rhs := c.extractConditionFacts(x.Right)
			c.narrow = saved
			return mergeFactsByVar(lhs, rhs, true)
		}
		if x.Op == BinLogOr {
			lhs := c.extractConditionFacts(x.Left)
			saved := c.narrow
			if len(lhs) > 0 {
				c.narrow = applyNarrowFacts(cloneNarrow(c.narrow), lhs, false)
			}
			rhs := c.extractConditionFacts(x.Right)
			c.narrow = saved
			return mergeFactsByVar(lhs, rhs, false)
		}
		return nil

	default:
		return nil
	}
}

// checkRawUnionPlace returns the un-narrowed IdentExpr if e is a bare local
// identifier whose declared type is a union, avoiding UnionSubsetExpr copies
// during `is`, `== none`, `!= none`, and `switch`.
func (c *checker) checkRawUnionPlace(e ast.Expr) (base Expr, physType, activeType *Type, ve *varEntry, ok bool) {
	id, isID := e.(*ast.IdentExpr)
	if !isID {
		return nil, nil, nil, nil, false
	}
	v := c.scope.lookup(id.Name)
	if v == nil || !v.isLocal || v.typ == nil || v.typ.Kind != TypeUnion {
		return nil, nil, nil, nil, false
	}
	active := c.activeVarType(v)
	return &IdentExpr{
		Name:    id.Name,
		IsSelf:  v.isSelf,
		IsLocal: v.isLocal,
		Type:    v.typ,
		Span:    id.Span,
	}, v.typ, active, v, true
}

func collectMutatedVarsAST(node ast.Node, out map[string]bool) {
	if node == nil {
		return
	}
	switch n := node.(type) {
	case *ast.BlockExpr:
		for _, s := range n.Stmts {
			collectMutatedVarsAST(s, out)
		}
		collectMutatedVarsAST(n.TailExpr, out)
	case *ast.LetStmt:
		collectMutatedVarsAST(n.Init, out)
	case *ast.VarStmt:
		collectMutatedVarsAST(n.Init, out)
	case *ast.LetTupleStmt:
		collectMutatedVarsAST(n.Init, out)
	case *ast.ReturnStmt:
		collectMutatedVarsAST(n.Value, out)
	case *ast.BecomeStmt:
		collectMutatedVarsAST(n.Call, out)
	case *ast.WhileStmt:
		collectMutatedVarsAST(n.Cond, out)
		collectMutatedVarsAST(n.Body, out)
	case *ast.ForInStmt:
		collectMutatedVarsAST(n.Iter, out)
		collectMutatedVarsAST(n.Body, out)
	case *ast.ForClauseStmt:
		collectMutatedVarsAST(n.Init, out)
		collectMutatedVarsAST(n.Cond, out)
		collectMutatedVarsAST(n.Post, out)
		collectMutatedVarsAST(n.Body, out)
	case *ast.AssignStmt:
		if n.Op == ast.AssignEq {
			if id, ok := n.LHS.(*ast.IdentExpr); ok {
				out[id.Name] = true
			}
		}
		collectMutatedVarsAST(n.LHS, out)
		collectMutatedVarsAST(n.RHS, out)
	case *ast.ExprStmt:
		collectMutatedVarsAST(n.Expr, out)
	case *ast.UnaryExpr:
		if n.Op == ast.UnaryAddrOfMut {
			if id, ok := n.Operand.(*ast.IdentExpr); ok {
				out[id.Name] = true
			}
		}
		collectMutatedVarsAST(n.Operand, out)
	case *ast.BinaryExpr:
		collectMutatedVarsAST(n.Left, out)
		collectMutatedVarsAST(n.Right, out)
	case *ast.CoalesceExpr:
		collectMutatedVarsAST(n.Left, out)
		collectMutatedVarsAST(n.Right, out)
	case *ast.TypeTestExpr:
		collectMutatedVarsAST(n.Value, out)
	case *ast.RangeExpr:
		collectMutatedVarsAST(n.Lo, out)
		collectMutatedVarsAST(n.Hi, out)
	case *ast.CallExpr:
		collectMutatedVarsAST(n.Callee, out)
		for _, a := range n.Args {
			if a.Mode == ast.ModeMut {
				if id, ok := a.Value.(*ast.IdentExpr); ok {
					out[id.Name] = true
				}
			}
			collectMutatedVarsAST(a.Value, out)
		}
	case *ast.MethodCallExpr:
		collectMutatedVarsAST(n.Receiver, out)
		for _, a := range n.Args {
			if a.Mode == ast.ModeMut {
				if id, ok := a.Value.(*ast.IdentExpr); ok {
					out[id.Name] = true
				}
			}
			collectMutatedVarsAST(a.Value, out)
		}
	case *ast.EnumShorthandExpr:
		for _, a := range n.Args {
			collectMutatedVarsAST(a.Value, out)
		}
	case *ast.TypeAssocExpr:
		for _, a := range n.Args {
			if a.Mode == ast.ModeMut {
				if id, ok := a.Value.(*ast.IdentExpr); ok {
					out[id.Name] = true
				}
			}
			collectMutatedVarsAST(a.Value, out)
		}
	case *ast.FieldExpr:
		collectMutatedVarsAST(n.Target, out)
	case *ast.PtrFieldExpr:
		collectMutatedVarsAST(n.Ptr, out)
	case *ast.IndexExpr:
		collectMutatedVarsAST(n.Target, out)
		collectMutatedVarsAST(n.Index, out)
	case *ast.SliceExpr:
		collectMutatedVarsAST(n.Target, out)
		collectMutatedVarsAST(n.Lo, out)
		collectMutatedVarsAST(n.Hi, out)
	case *ast.TupleIndexExpr:
		collectMutatedVarsAST(n.Target, out)
	case *ast.CascadeExpr:
		collectMutatedVarsAST(n.Target, out)
		for _, st := range n.Steps {
			collectMutatedVarsAST(st.Index, out)
			collectMutatedVarsAST(st.Value, out)
			for _, a := range st.Args {
				if a.Mode == ast.ModeMut {
					if id, ok := a.Value.(*ast.IdentExpr); ok {
						out[id.Name] = true
					}
				}
				collectMutatedVarsAST(a.Value, out)
			}
		}
	case *ast.StructLitExpr:
		for _, f := range n.Fields {
			collectMutatedVarsAST(f.Value, out)
		}
	case *ast.ArrayLitExpr:
		for _, el := range n.Elems {
			collectMutatedVarsAST(el, out)
		}
	case *ast.TupleLitExpr:
		for _, el := range n.Elems {
			collectMutatedVarsAST(el, out)
		}
	case *ast.IfExpr:
		collectMutatedVarsAST(n.Cond, out)
		collectMutatedVarsAST(n.Then, out)
		collectMutatedVarsAST(n.Else, out)
	case *ast.SwitchExpr:
		collectMutatedVarsAST(n.Scrutinee, out)
		for _, a := range n.Arms {
			for _, ce := range a.Conds {
				collectMutatedVarsAST(ce, out)
			}
			collectMutatedVarsAST(a.Body, out)
		}
	case *ast.UnsafeExpr:
		collectMutatedVarsAST(n.Body, out)
	}
}
