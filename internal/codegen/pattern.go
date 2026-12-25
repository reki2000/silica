package codegen

import (
	"fmt"
	"sort"

	"silica/internal/hir"
	"silica/internal/pat"
)

func (e *emitter) emitMatchStmt(me *hir.MatchExpr, dstVar string, isReturn bool) {
	if me == nil {
		return
	}
	scType := me.Scrutinee.ExprType()
	scVar := e.nextTemp("sc")
	e.linef("%s = %s;", e.cDecl(scType, scVar), e.emitExpr(me.Scrutinee))

	if me.PatPlan != nil {
		switch me.PatPlan.Kind {
		case pat.PlanDenseTable:
			if len(me.PatPlan.Table) > 0 {
				e.emitDenseTableMatch(me, scVar, dstVar, isReturn)
				return
			}
		case pat.PlanDecisionTree:
			if me.PatPlan.Root != nil {
				e.emitDecisionTreeMatch(me, me.PatPlan.Root, scVar, dstVar, isReturn)
				return
			}
		}
	}
	e.emitFallbackMatch(me, scVar, dstVar, isReturn)
}

func (e *emitter) emitDenseTableMatch(me *hir.MatchExpr, scVar, dstVar string, isReturn bool) {
	plan := me.PatPlan
	mask := pat.FullMask(plan.Width)

	// Group table entries by arm index so shared arms emit once via fallthrough cases.
	armKeys := make(map[int][]int)
	hasMinusOne := false
	for k, armIdx := range plan.Table {
		if armIdx < 0 || armIdx >= len(me.Arms) {
			hasMinusOne = true
			continue
		}
		armKeys[armIdx] = append(armKeys[armIdx], k)
	}

	// Pick default arm: prefer wildcard arm (always covers -1 entries emitted by pat.Analyze),
	// otherwise pick the most-frequent arm if the table has no uncovered (-1) entries.
	defaultArm := -1
	wildcardArm := findWildcardArm(me)
	if wildcardArm >= 0 {
		defaultArm = wildcardArm
	} else if !hasMinusOne {
		bestCount := 0
		for armIdx, keys := range armKeys {
			if len(keys) > bestCount && len(keys) > 1 {
				bestCount = len(keys)
				defaultArm = armIdx
			}
		}
	}

	var armOrder []int
	for armIdx := range armKeys {
		if armIdx == defaultArm {
			continue
		}
		armOrder = append(armOrder, armIdx)
	}
	sort.Ints(armOrder)

	if plan.Width < 64 {
		e.linef("switch ((uint64_t)(%s) & 0x%XULL) {", scVar, mask)
	} else {
		e.linef("switch ((uint64_t)(%s)) {", scVar)
	}
	for _, armIdx := range armOrder {
		keys := armKeys[armIdx]
		for _, k := range keys {
			e.linef("case 0x%XULL:", k)
		}
		e.linef("{")
		e.indent++
		e.emitMatchArmBody(me.Arms[armIdx], scVar, dstVar, isReturn)
		if !me.Arms[armIdx].Body.Diverges && !isReturn {
			e.linef("break;")
		}
		e.indent--
		e.linef("}")
	}

	if defaultArm >= 0 && defaultArm < len(me.Arms) {
		e.linef("default: {")
		e.indent++
		e.emitMatchArmBody(me.Arms[defaultArm], scVar, dstVar, isReturn)
		if !me.Arms[defaultArm].Body.Diverges && !isReturn {
			e.linef("break;")
		}
		e.indent--
		e.linef("}")
	} else if isReturn || me.Diverges {
		e.linef("default: __builtin_unreachable();")
	} else {
		e.linef("default: break;")
	}
	e.linef("}")
}

func findWildcardArm(me *hir.MatchExpr) int {
	for _, arm := range me.Arms {
		if arm.Kind == hir.ArmWildcard {
			return arm.Index
		}
	}
	return -1
}

func (e *emitter) emitDecisionTreeMatch(me *hir.MatchExpr, node *pat.TreeNode, scVar, dstVar string, isReturn bool) {
	if node == nil {
		return
	}
	if node.IsLeaf {
		armIdx := node.ArmIndex
		if armIdx < 0 {
			armIdx = findWildcardArm(me)
		}
		if armIdx >= 0 && armIdx < len(me.Arms) {
			e.linef("{")
			e.indent++
			e.emitMatchArmBody(me.Arms[armIdx], scVar, dstVar, isReturn)
			e.indent--
			e.linef("}")
		} else if isReturn || me.Diverges {
			e.linef("__builtin_unreachable();")
		}
		return
	}

	if len(node.Cases) == 0 {
		e.emitDecisionTreeMatch(me, node.Default, scVar, dstVar, isReturn)
		return
	}

	var extract string
	if node.Shift == 0 {
		extract = fmt.Sprintf("((uint64_t)(%s) & 0x%XULL)", scVar, node.Mask)
	} else {
		extract = fmt.Sprintf("(((uint64_t)(%s) >> %dU) & 0x%XULL)", scVar, node.Shift, node.Mask)
	}

	if len(node.Cases) == 1 {
		tc := node.Cases[0]
		e.linef("if (%s == 0x%XULL) {", extract, tc.Key)
		e.indent++
		e.emitDecisionTreeMatch(me, tc.Node, scVar, dstVar, isReturn)
		e.indent--
		if node.Default != nil {
			e.linef("} else {")
			e.indent++
			e.emitDecisionTreeMatch(me, node.Default, scVar, dstVar, isReturn)
			e.indent--
		} else if wa := findWildcardArm(me); wa >= 0 {
			e.linef("} else {")
			e.indent++
			e.emitMatchArmBody(me.Arms[wa], scVar, dstVar, isReturn)
			e.indent--
		} else if isReturn || me.Diverges {
			e.linef("} else {")
			e.indent++
			e.linef("__builtin_unreachable();")
			e.indent--
		}
		e.linef("}")
		return
	}

	e.linef("switch (%s) {", extract)
	for _, tc := range node.Cases {
		e.linef("case 0x%XULL: {", tc.Key)
		e.indent++
		e.emitDecisionTreeMatch(me, tc.Node, scVar, dstVar, isReturn)
		if !isTreeDefinitelyDiverging(me, tc.Node, isReturn) {
			e.linef("break;")
		}
		e.indent--
		e.linef("}")
	}
	if node.Default != nil {
		e.linef("default: {")
		e.indent++
		e.emitDecisionTreeMatch(me, node.Default, scVar, dstVar, isReturn)
		if !isTreeDefinitelyDiverging(me, node.Default, isReturn) {
			e.linef("break;")
		}
		e.indent--
		e.linef("}")
	} else if wa := findWildcardArm(me); wa >= 0 {
		e.linef("default: {")
		e.indent++
		e.emitMatchArmBody(me.Arms[wa], scVar, dstVar, isReturn)
		if !me.Arms[wa].Body.Diverges && !isReturn {
			e.linef("break;")
		}
		e.indent--
		e.linef("}")
	} else if isReturn || me.Diverges {
		e.linef("default: __builtin_unreachable();")
	} else {
		e.linef("default: break;")
	}
	e.linef("}")
}

func isTreeDefinitelyDiverging(me *hir.MatchExpr, node *pat.TreeNode, isReturn bool) bool {
	if node == nil {
		return false
	}
	if node.IsLeaf {
		if isReturn {
			return true
		}
		armIdx := node.ArmIndex
		if armIdx < 0 {
			armIdx = findWildcardArm(me)
		}
		if armIdx >= 0 && armIdx < len(me.Arms) && me.Arms[armIdx].Body != nil {
			return me.Arms[armIdx].Body.Diverges
		}
	}
	return false
}

func (e *emitter) emitFallbackMatch(me *hir.MatchExpr, scVar, dstVar string, isReturn bool) {
	hasRange := false
	for _, arm := range me.Arms {
		if arm.Kind == hir.ArmInt && arm.IsRange {
			hasRange = true
			break
		}
	}

	if hasRange {
		wroteIf := false
		for _, arm := range me.Arms {
			if arm.Kind == hir.ArmWildcard {
				if wroteIf {
					e.linef("} else {")
					e.indent++
					e.emitMatchArmBody(arm, scVar, dstVar, isReturn)
					e.indent--
					e.linef("}")
				} else {
					e.linef("{")
					e.indent++
					e.emitMatchArmBody(arm, scVar, dstVar, isReturn)
					e.indent--
					e.linef("}")
				}
				return
			}
			var cond string
			switch arm.Kind {
			case hir.ArmEnum:
				cond = fmt.Sprintf("%s == %s_%s", scVar, arm.EnumName, arm.EnumVariant)
			case hir.ArmInt:
				if arm.IsRange {
					cond = fmt.Sprintf("(%s >= %s && %s <= %s)", scVar, formatInt64(arm.Lo), scVar, formatInt64(arm.Hi))
				} else {
					cond = fmt.Sprintf("%s == %s", scVar, formatInt64(arm.Lo))
				}
			case hir.ArmBitPat:
				cond = fmt.Sprintf("(((uint64_t)(%s) & 0x%XULL) == 0x%XULL)", scVar, arm.Mask, arm.Value)
			}
			if !wroteIf {
				e.linef("if (%s) {", cond)
				wroteIf = true
			} else {
				e.linef("} else if (%s) {", cond)
			}
			e.indent++
			e.emitMatchArmBody(arm, scVar, dstVar, isReturn)
			e.indent--
		}
		if wroteIf {
			e.linef("}")
		}
		return
	}

	e.linef("switch (%s) {", scVar)
	hasDefault := false
	for _, arm := range me.Arms {
		switch arm.Kind {
		case hir.ArmWildcard:
			hasDefault = true
			e.linef("default: {")
		case hir.ArmEnum:
			e.linef("case %s_%s: {", arm.EnumName, arm.EnumVariant)
		case hir.ArmInt:
			e.linef("case %s: {", formatInt64(arm.Lo))
		default:
			continue
		}
		e.indent++
		e.emitMatchArmBody(arm, scVar, dstVar, isReturn)
		if !arm.Body.Diverges && !isReturn {
			e.linef("break;")
		}
		e.indent--
		e.linef("}")
	}
	if !hasDefault {
		if isReturn || me.Diverges {
			e.linef("default: __builtin_unreachable();")
		} else {
			e.linef("default: break;")
		}
	}
	e.linef("}")
}

func (e *emitter) emitMatchArmBody(arm *hir.MatchArm, scVar, dstVar string, isReturn bool) {
	e.pushScope(false)
	for _, b := range arm.Bindings {
		w := b.MSB - b.LSB + 1
		mask := pat.FullMask(w)
		cn := cIdent(b.Name)
		bt := b.Type
		if bt == nil {
			bt = hir.IntType(w, b.Signed)
		}
		ct := e.cType(bt)
		var extract string
		if b.LSB == 0 {
			extract = fmt.Sprintf("((uint64_t)(%s) & 0x%XULL)", scVar, mask)
		} else {
			extract = fmt.Sprintf("(((uint64_t)(%s) >> %dU) & 0x%XULL)", scVar, b.LSB, mask)
		}
		if b.Signed {
			e.linef("%s %s = (%s)slc_sx(%s, %dU);", ct, cn, ct, extract, w)
		} else {
			e.linef("%s %s = (%s)%s;", ct, cn, ct, extract)
		}
		e.bindLocal(&localInfo{name: b.Name, cName: cn, typ: bt})
	}
	if arm.Body != nil {
		e.emitBlockContents(arm.Body, false, dstVar, isReturn)
		if !arm.Body.Diverges {
			e.emitDropCurrentScope()
		}
	}
	e.popScopeNoEmit()
}
