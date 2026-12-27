package codegen

import (
	"fmt"
	"sort"
	"strings"

	"silica/internal/hir"
	"silica/internal/pat"
)

func (e *emitter) emitSwitchStmt(me *hir.SwitchExpr, dstVar string, isReturn bool) {
	if me == nil {
		return
	}
	if me.Tagless || me.Scrutinee == nil {
		e.emitTaglessSwitch(me, dstVar, isReturn)
		return
	}

	scType := me.Scrutinee.ExprType()
	scIsOwned := e.isOwnedRValue(me.Scrutinee) && e.prog.NeedsDrop(scType)

	if scType != nil && scType.Kind == hir.TypeUnion {
		e.emitUnionSwitch(me, scType, scIsOwned, dstVar, isReturn)
		return
	}
	if scType != nil && scType.Kind == hir.TypeEnum {
		if ed := e.prog.Enums[scType.Name]; ed != nil && ed.HasPayloads {
			e.emitTaggedEnumSwitch(me, scType, scIsOwned, dstVar, isReturn)
			return
		}
	}

	scVar := e.nextTemp("sc")
	e.linef("__attribute__((unused)) %s = %s;", e.cDecl(scType, scVar), e.emitExpr(me.Scrutinee))

	if me.PatPlan != nil {
		switch me.PatPlan.Kind {
		case pat.PlanDenseTable:
			if len(me.PatPlan.Table) > 0 {
				e.emitDenseTableSwitch(me, scVar, dstVar, isReturn)
				return
			}
		case pat.PlanDecisionTree:
			if me.PatPlan.Root != nil {
				e.emitDecisionTreeSwitch(me, me.PatPlan.Root, scVar, dstVar, isReturn)
				return
			}
		}
	}
	e.emitFallbackSwitch(me, scVar, dstVar, isReturn)
}

func (e *emitter) emitTaglessSwitch(me *hir.SwitchExpr, dstVar string, isReturn bool) {
	if len(me.Arms) == 0 {
		return
	}
	wroteIf := false
	for _, arm := range me.Arms {
		if isDefaultArm(arm) {
			if wroteIf {
				e.linef("} else {")
				e.indent++
				e.emitSwitchArmBody(arm, nil, "", false, dstVar, isReturn)
				e.indent--
				e.linef("}")
			} else {
				e.linef("{")
				e.indent++
				e.emitSwitchArmBody(arm, nil, "", false, dstVar, isReturn)
				e.indent--
				e.linef("}")
			}
			return
		}
		var conds []string
		for _, it := range arm.Items {
			if it.Kind == hir.ArmCond && it.Cond != nil {
				conds = append(conds, e.emitCond(it.Cond))
			}
		}
		cond := "false"
		if len(conds) == 1 {
			cond = conds[0]
		} else if len(conds) > 1 {
			for i := range conds {
				conds[i] = "(" + conds[i] + ")"
			}
			cond = strings.Join(conds, " || ")
		}
		if !wroteIf {
			e.linef("if (%s) {", cond)
			wroteIf = true
		} else {
			e.linef("} else if (%s) {", cond)
		}
		e.indent++
		e.emitSwitchArmBody(arm, nil, "", false, dstVar, isReturn)
		e.indent--
	}
	if wroteIf {
		if isReturn || me.Diverges {
			e.linef("} else {")
			e.indent++
			e.emitUnreachable(me)
			e.indent--
		}
		e.linef("}")
	}
}

func (e *emitter) emitUnreachable(me *hir.SwitchExpr) {
	if e.debug {
		e.linef("SLC_UNREACHABLE_AT(%s);", e.cLocArgs(me.Span))
		return
	}
	e.linef("SLC_UNREACHABLE();")
}

func (e *emitter) emitUnionSwitch(me *hir.SwitchExpr, scType *hir.Type, scIsOwned bool, dstVar string, isReturn bool) {
	scIsLocal := false
	var scExpr string
	if id, ok := me.Scrutinee.(*hir.IdentExpr); ok && !scIsOwned {
		scIsLocal = true
		scExpr = e.emitExpr(id)
	} else {
		if scIsOwned {
			e.pushScope(false)
		}
		scVar := e.nextTemp("sc")
		e.linef("__attribute__((unused)) %s = %s;", e.cDecl(scType, scVar), e.emitExpr(me.Scrutinee))
		if scIsOwned {
			e.bindLocal(&localInfo{name: scVar, cName: scVar, typ: scType, isOwned: true})
		}
		scExpr = scVar
	}

	// Emit an if / else if / else chain (NOT a C switch) so `break` inside a loop breaks the loop.
	wroteIf := false
	hasDefault := false
	for _, arm := range me.Arms {
		if isDefaultArm(arm) {
			hasDefault = true
			if wroteIf {
				e.linef("} else {")
			} else {
				e.linef("{")
			}
			e.indent++
			e.emitUnionArmBody(arm, scType, scExpr, scIsOwned, dstVar, isReturn)
			e.indent--
			e.linef("}")
			break
		}
		_, isNiche := scType.IsNicheOwnNone()
		var conds []string
		for _, it := range arm.Items {
			if it.Kind == hir.ArmType {
				tag := hir.UnionMemberTag(scType, it.MemberIdx)
				if isNiche {
					if tag == 0 {
						conds = append(conds, fmt.Sprintf("%s == NULL", scExpr))
					} else {
						conds = append(conds, fmt.Sprintf("%s != NULL", scExpr))
					}
				} else {
					conds = append(conds, fmt.Sprintf("%s.tag == %dU", scExpr, tag))
				}
			}
		}
		if len(conds) == 0 {
			continue
		}
		cond := strings.Join(conds, " || ")
		if !wroteIf {
			e.linef("if (%s) {", cond)
			wroteIf = true
		} else {
			e.linef("} else if (%s) {", cond)
		}
		e.indent++
		e.emitUnionArmBody(arm, scType, scExpr, scIsOwned, dstVar, isReturn)
		e.indent--
	}
	if wroteIf && !hasDefault {
		if isReturn || me.Diverges || me.Exhaustive {
			e.linef("} else {")
			e.indent++
			e.emitUnreachable(me)
			e.indent--
		}
		e.linef("}")
	}
	if !scIsLocal && scIsOwned {
		e.emitDropCurrentScope()
		e.popScopeNoEmit()
	}
}

func (e *emitter) emitUnionArmBody(arm *hir.SwitchArm, scType *hir.Type, scExpr string, scIsOwned bool, dstVar string, isReturn bool) {
	e.pushScope(false)
	if len(arm.Items) >= 1 && arm.Items[0].Kind == hir.ArmType && len(arm.Items[0].Bindings) > 0 {
		it := arm.Items[0]
		for _, b := range it.Bindings {
			bt := b.Type
			cn := cIdent(b.Name)
			if b.Index < 0 && bt.Kind == hir.TypeUnion {
				e.linef("__attribute__((unused)) %s = %s;", e.cDecl(bt, cn), e.zeroInit(bt))
				e.linef("switch (%s.tag) {", scExpr)
				for _, mit := range arm.Items {
					if mit.Kind != hir.ArmType {
						continue
					}
					srcTag := hir.UnionMemberTag(scType, mit.MemberIdx)
					dstIdx := bt.UnionIndex(mit.MatchType)
					dstTag := hir.UnionMemberTag(bt, dstIdx)
					if mit.MatchType.Kind == hir.TypeArray {
						e.linef("case %dU: memcpy(%s.u._%d, %s.u._%d, sizeof(%s.u._%d)); %s.tag = %dU; break;",
							srcTag, cn, dstIdx, scExpr, mit.MemberIdx, cn, dstIdx, cn, dstTag)
					} else if scIsOwned && e.prog.NeedsDrop(mit.MatchType) {
						e.linef("case %dU: %s.u._%d = %s_take_%d(&%s); %s.tag = %dU; break;",
							srcTag, cn, dstIdx, unionTypeName(scType), mit.MemberIdx, scExpr, cn, dstTag)
					} else {
						e.linef("case %dU: %s.u._%d = %s.u._%d; %s.tag = %dU; break;",
							srcTag, cn, dstIdx, scExpr, mit.MemberIdx, cn, dstTag)
					}
				}
				e.linef("default: break;")
				e.linef("}")
				e.bindLocal(&localInfo{name: b.Name, cName: cn, typ: bt, isOwned: scIsOwned && e.prog.NeedsDrop(bt)})
			} else if bt.Kind == hir.TypeNone {
				e.linef("__attribute__((unused)) uint8_t %s = 0U;", cn)
				e.bindLocal(&localInfo{name: b.Name, cName: cn, typ: bt})
			} else if scIsOwned && e.prog.NeedsDrop(bt) && bt.Kind != hir.TypeArray {
				e.linef("__attribute__((unused)) %s = %s_take_%d(&%s);", e.cDecl(bt, cn), unionTypeName(scType), it.MemberIdx, scExpr)
				e.bindLocal(&localInfo{name: b.Name, cName: cn, typ: bt, isOwned: true})
			} else if _, isNiche := scType.IsNicheOwnNone(); isNiche {
				e.linef("__attribute__((unused)) %s = %s;", e.cDecl(bt, cn), scExpr)
				e.bindLocal(&localInfo{name: b.Name, cName: cn, typ: bt})
			} else if bt.Kind == hir.TypeArray {
				e.linef("__attribute__((unused)) %s = {0};", e.cDecl(bt, cn))
				e.linef("memcpy(%s, %s.u._%d, sizeof(%s));", cn, scExpr, it.MemberIdx, cn)
				e.bindLocal(&localInfo{name: b.Name, cName: cn, typ: bt})
			} else {
				e.linef("__attribute__((unused)) %s = %s.u._%d;", e.cDecl(bt, cn), scExpr, it.MemberIdx)
				e.bindLocal(&localInfo{name: b.Name, cName: cn, typ: bt})
			}
		}
	}
	if arm.Body != nil {
		e.emitBlockContents(arm.Body, false, dstVar, isReturn)
		if !arm.Body.Diverges {
			e.emitDropCurrentScope()
		}
	}
	e.popScopeNoEmit()
}

func (e *emitter) emitTaggedEnumSwitch(me *hir.SwitchExpr, scType *hir.Type, scIsOwned bool, dstVar string, isReturn bool) {
	if scIsOwned {
		e.pushScope(false)
	}
	scVar := e.nextTemp("sc")
	e.linef("__attribute__((unused)) %s = %s;", e.cDecl(scType, scVar), e.emitExpr(me.Scrutinee))
	if scIsOwned {
		e.bindLocal(&localInfo{name: scVar, cName: scVar, typ: scType, isOwned: true})
	}

	e.linef("switch (%s.tag) {", scVar)
	hasDefault := false
	for _, arm := range me.Arms {
		if isDefaultArm(arm) {
			hasDefault = true
			e.linef("default: {")
			e.indent++
			e.emitTaggedEnumArmBody(arm, scType, scVar, scIsOwned, dstVar, isReturn)
			if (arm.Body == nil || !arm.Body.Diverges) && !isReturn {
				e.linef("break;")
			}
			e.indent--
			e.linef("}")
			continue
		}
		wroteCase := false
		for _, it := range arm.Items {
			if it.Kind == hir.ArmEnum {
				e.linef("case %d:", it.EnumTag)
				wroteCase = true
			}
		}
		if !wroteCase {
			continue
		}
		e.linef("{")
		e.indent++
		e.emitTaggedEnumArmBody(arm, scType, scVar, scIsOwned, dstVar, isReturn)
		if (arm.Body == nil || !arm.Body.Diverges) && !isReturn {
			e.linef("break;")
		}
		e.indent--
		e.linef("}")
	}
	if !hasDefault {
		if isReturn || me.Diverges {
			if e.debug {
				e.linef("default: SLC_UNREACHABLE_AT(%s);", e.cLocArgs(me.Span))
			} else {
				e.linef("default: SLC_UNREACHABLE();")
			}
		} else {
			e.linef("default: break;")
		}
	}
	e.linef("}")
	if scIsOwned {
		e.emitDropCurrentScope()
		e.popScopeNoEmit()
	}
}

func (e *emitter) emitTaggedEnumArmBody(arm *hir.SwitchArm, scType *hir.Type, scVar string, scIsOwned bool, dstVar string, isReturn bool) {
	e.pushScope(false)
	e.scopes[len(e.scopes)-1].isArm = true
	tookAny := false
	if len(arm.Items) == 1 && arm.Items[0].Kind == hir.ArmEnum {
		it := arm.Items[0]
		for _, b := range it.Bindings {
			bt := b.Type
			cn := cIdent(b.Name)
			fieldRef := fmt.Sprintf("%s.data.v%d._%d", scVar, it.EnumTag, b.Index)
			needsDrop := e.prog.NeedsDrop(bt)
			if scIsOwned && needsDrop && bt.Kind != hir.TypeArray {
				e.linef("%s = %s(&%s);", e.cDecl(bt, cn), e.takeFuncName(bt), fieldRef)
				e.bindLocal(&localInfo{name: b.Name, cName: cn, typ: bt, isOwned: true})
				tookAny = true
			} else if bt.Kind == hir.TypeArray {
				e.linef("%s = {0};", e.cDecl(bt, cn))
				e.linef("memcpy(%s, %s, sizeof(%s));", cn, fieldRef, cn)
				e.bindLocal(&localInfo{name: b.Name, cName: cn, typ: bt})
			} else {
				e.linef("%s = %s;", e.cDecl(bt, cn), fieldRef)
				e.bindLocal(&localInfo{name: b.Name, cName: cn, typ: bt, isOwned: false})
			}
		}
	}
	if scIsOwned && tookAny {
		// Drop any unbound payload fields immediately; taken fields are zeroed so safe no-op.
		e.linef("%s(&%s);", e.dropFuncName(scType), scVar)
	}
	if arm.Body != nil {
		e.emitBlockContents(arm.Body, false, dstVar, isReturn)
		if !arm.Body.Diverges {
			e.emitDropCurrentScope()
		}
	}
	e.popScopeNoEmit()
}

func (e *emitter) emitDenseTableSwitch(me *hir.SwitchExpr, scVar, dstVar string, isReturn bool) {
	plan := me.PatPlan
	mask := pat.FullMask(plan.Width)

	armKeys := make(map[int][]int)
	hasMinusOne := false
	for k, armIdx := range plan.Table {
		if armIdx < 0 || armIdx >= len(me.Arms) {
			hasMinusOne = true
			continue
		}
		armKeys[armIdx] = append(armKeys[armIdx], k)
	}

	defaultArm := -1
	wildcardArm := findDefaultArm(me)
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
		for _, k := range armKeys[armIdx] {
			e.linef("case 0x%XULL:", k)
		}
		e.linef("{")
		e.indent++
		arm := me.Arms[armIdx]
		e.emitSwitchArmBody(arm, armBindings(arm), scVar, true, dstVar, isReturn)
		if (arm.Body == nil || !arm.Body.Diverges) && !isReturn {
			e.linef("break;")
		}
		e.indent--
		e.linef("}")
	}

	if defaultArm >= 0 && defaultArm < len(me.Arms) {
		e.linef("default: {")
		e.indent++
		arm := me.Arms[defaultArm]
		e.emitSwitchArmBody(arm, armBindings(arm), scVar, true, dstVar, isReturn)
		if (arm.Body == nil || !arm.Body.Diverges) && !isReturn {
			e.linef("break;")
		}
		e.indent--
		e.linef("}")
	} else if isReturn || me.Diverges {
		if e.debug {
			e.linef("default: SLC_UNREACHABLE_AT(%s);", e.cLocArgs(me.Span))
		} else {
			e.linef("default: SLC_UNREACHABLE();")
		}
	} else {
		e.linef("default: break;")
	}
	e.linef("}")
}

func findDefaultArm(me *hir.SwitchExpr) int {
	for _, arm := range me.Arms {
		if isDefaultArm(arm) {
			return arm.Index
		}
	}
	return -1
}

func isDefaultArm(arm *hir.SwitchArm) bool {
	if arm == nil {
		return false
	}
	if arm.IsDefault {
		return true
	}
	for _, it := range arm.Items {
		if it.Kind == hir.ArmWildcard {
			return true
		}
	}
	return false
}

func armBindings(arm *hir.SwitchArm) []hir.SwitchBinding {
	if arm == nil || len(arm.Items) == 0 {
		return nil
	}
	return arm.Items[0].Bindings
}

func (e *emitter) emitDecisionTreeSwitch(me *hir.SwitchExpr, node *pat.TreeNode, scVar, dstVar string, isReturn bool) {
	if node == nil {
		return
	}
	if node.IsLeaf {
		armIdx := node.ArmIndex
		if armIdx < 0 {
			armIdx = findDefaultArm(me)
		}
		if armIdx >= 0 && armIdx < len(me.Arms) {
			arm := me.Arms[armIdx]
			e.linef("{")
			e.indent++
			e.emitSwitchArmBody(arm, armBindings(arm), scVar, true, dstVar, isReturn)
			e.indent--
			e.linef("}")
		} else if isReturn || me.Diverges {
			e.emitUnreachable(me)
		}
		return
	}

	if len(node.Cases) == 0 {
		e.emitDecisionTreeSwitch(me, node.Default, scVar, dstVar, isReturn)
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
		e.emitDecisionTreeSwitch(me, tc.Node, scVar, dstVar, isReturn)
		e.indent--
		if node.Default != nil {
			e.linef("} else {")
			e.indent++
			e.emitDecisionTreeSwitch(me, node.Default, scVar, dstVar, isReturn)
			e.indent--
		} else if wa := findDefaultArm(me); wa >= 0 {
			arm := me.Arms[wa]
			e.linef("} else {")
			e.indent++
			e.emitSwitchArmBody(arm, armBindings(arm), scVar, true, dstVar, isReturn)
			e.indent--
		} else if isReturn || me.Diverges {
			e.linef("} else {")
			e.indent++
			e.emitUnreachable(me)
			e.indent--
		}
		e.linef("}")
		return
	}

	e.linef("switch (%s) {", extract)
	for _, tc := range node.Cases {
		e.linef("case 0x%XULL: {", tc.Key)
		e.indent++
		e.emitDecisionTreeSwitch(me, tc.Node, scVar, dstVar, isReturn)
		if !isTreeDefinitelyDiverging(me, tc.Node, isReturn) {
			e.linef("break;")
		}
		e.indent--
		e.linef("}")
	}
	if node.Default != nil {
		e.linef("default: {")
		e.indent++
		e.emitDecisionTreeSwitch(me, node.Default, scVar, dstVar, isReturn)
		if !isTreeDefinitelyDiverging(me, node.Default, isReturn) {
			e.linef("break;")
		}
		e.indent--
		e.linef("}")
	} else if wa := findDefaultArm(me); wa >= 0 {
		arm := me.Arms[wa]
		e.linef("default: {")
		e.indent++
		e.emitSwitchArmBody(arm, armBindings(arm), scVar, true, dstVar, isReturn)
		if (arm.Body == nil || !arm.Body.Diverges) && !isReturn {
			e.linef("break;")
		}
		e.indent--
		e.linef("}")
	} else if isReturn || me.Diverges {
		if e.debug {
			e.linef("default: SLC_UNREACHABLE_AT(%s);", e.cLocArgs(me.Span))
		} else {
			e.linef("default: SLC_UNREACHABLE();")
		}
	} else {
		e.linef("default: break;")
	}
	e.linef("}")
}

func isTreeDefinitelyDiverging(me *hir.SwitchExpr, node *pat.TreeNode, isReturn bool) bool {
	if node == nil {
		return false
	}
	if node.IsLeaf {
		if isReturn {
			return true
		}
		armIdx := node.ArmIndex
		if armIdx < 0 {
			armIdx = findDefaultArm(me)
		}
		if armIdx >= 0 && armIdx < len(me.Arms) && me.Arms[armIdx].Body != nil {
			return me.Arms[armIdx].Body.Diverges
		}
	}
	return false
}

func (e *emitter) emitFallbackSwitch(me *hir.SwitchExpr, scVar, dstVar string, isReturn bool) {
	needIfChain := false
	for _, arm := range me.Arms {
		for _, it := range arm.Items {
			if (it.Kind == hir.ArmInt && it.IsRange) || it.Kind == hir.ArmBitPat {
				needIfChain = true
				break
			}
		}
		if needIfChain {
			break
		}
	}

	if needIfChain {
		wroteIf := false
		hasDefault := false
		for _, arm := range me.Arms {
			if isDefaultArm(arm) {
				hasDefault = true
				if wroteIf {
					e.linef("} else {")
				} else {
					e.linef("{")
				}
				e.indent++
				e.emitSwitchArmBody(arm, nil, scVar, false, dstVar, isReturn)
				e.indent--
				e.linef("}")
				break
			}
			var conds []string
			for _, it := range arm.Items {
				switch it.Kind {
				case hir.ArmEnum:
					conds = append(conds, fmt.Sprintf("%s == %s_%s", scVar, it.EnumName, it.EnumVariant))
				case hir.ArmInt:
					if it.IsRange {
						conds = append(conds, fmt.Sprintf("(%s >= %s && %s <= %s)", scVar, formatInt64(it.Lo), scVar, formatInt64(it.Hi)))
					} else {
						conds = append(conds, fmt.Sprintf("%s == %s", scVar, formatInt64(it.Lo)))
					}
				case hir.ArmBitPat:
					conds = append(conds, fmt.Sprintf("(((uint64_t)(%s) & 0x%XULL) == 0x%XULL)", scVar, it.Mask, it.Value))
				}
			}
			if len(conds) == 0 {
				continue
			}
			cond := strings.Join(conds, " || ")
			if !wroteIf {
				e.linef("if (%s) {", cond)
				wroteIf = true
			} else {
				e.linef("} else if (%s) {", cond)
			}
			e.indent++
			e.emitSwitchArmBody(arm, armBindings(arm), scVar, true, dstVar, isReturn)
			e.indent--
		}
		if wroteIf && !hasDefault {
			if isReturn || me.Diverges {
				e.linef("} else {")
				e.indent++
				e.emitUnreachable(me)
				e.indent--
			}
			e.linef("}")
		}
		return
	}

	e.linef("switch (%s) {", scVar)
	hasDefault := false
	for _, arm := range me.Arms {
		if isDefaultArm(arm) {
			hasDefault = true
			e.linef("default: {")
			e.indent++
			e.emitSwitchArmBody(arm, nil, scVar, false, dstVar, isReturn)
			if (arm.Body == nil || !arm.Body.Diverges) && !isReturn {
				e.linef("break;")
			}
			e.indent--
			e.linef("}")
			continue
		}
		wroteCase := false
		for _, it := range arm.Items {
			switch it.Kind {
			case hir.ArmEnum:
				e.linef("case %s_%s:", it.EnumName, it.EnumVariant)
				wroteCase = true
			case hir.ArmInt:
				e.linef("case %s:", formatInt64(it.Lo))
				wroteCase = true
			}
		}
		if !wroteCase {
			continue
		}
		e.linef("{")
		e.indent++
		e.emitSwitchArmBody(arm, nil, scVar, false, dstVar, isReturn)
		if (arm.Body == nil || !arm.Body.Diverges) && !isReturn {
			e.linef("break;")
		}
		e.indent--
		e.linef("}")
	}
	if !hasDefault {
		if isReturn || me.Diverges {
			if e.debug {
				e.linef("default: SLC_UNREACHABLE_AT(%s);", e.cLocArgs(me.Span))
			} else {
				e.linef("default: SLC_UNREACHABLE();")
			}
		} else {
			e.linef("default: break;")
		}
	}
	e.linef("}")
}

func (e *emitter) emitSwitchArmBody(arm *hir.SwitchArm, bindings []hir.SwitchBinding, scVar string, bindBits bool, dstVar string, isReturn bool) {
	e.pushScope(false)
	e.scopes[len(e.scopes)-1].isArm = true
	if bindBits {
		for _, b := range bindings {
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
	}
	if arm.Body != nil {
		e.emitBlockContents(arm.Body, false, dstVar, isReturn)
		if !arm.Body.Diverges {
			e.emitDropCurrentScope()
		}
	}
	e.popScopeNoEmit()
}
