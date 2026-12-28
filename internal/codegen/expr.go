package codegen

import (
	"fmt"
	"strconv"
	"strings"

	"silica/internal/bindgen"
	"silica/internal/hir"
	"silica/internal/pat"
	"silica/internal/span"
)

func cIdent(name string) string { return bindgen.CIdent(name) }

// emitCond renders a boolean condition expression without redundant outer
// parentheses (avoiding Clang's -Wparentheses-equality warning).
func (e *emitter) emitCond(ex hir.Expr) string {
	s := e.emitExpr(ex)
	// `({ ... })` is a statement expression and needs its parentheses.
	for len(s) >= 2 && s[0] == '(' && s[1] != '{' && s[len(s)-1] == ')' && outerParensMatch(s) {
		s = s[1 : len(s)-1]
	}
	return s
}

func outerParensMatch(s string) bool {
	depth := 0
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '(':
			depth++
		case ')':
			depth--
			if depth == 0 {
				return i == len(s)-1
			}
		}
	}
	return false
}

func isMoveExpr(ex hir.Expr) bool {
	_, ok := ex.(*hir.MoveExpr)
	return ok
}

func unwrapMove(ex hir.Expr) hir.Expr {
	for {
		m, ok := ex.(*hir.MoveExpr)
		if !ok {
			return ex
		}
		ex = m.Value
	}
}

func (e *emitter) isLValueExpr(ex hir.Expr) bool {
	if hir.PlaceParent(ex) != nil && hir.IsTemporary(ex) {
		return false
	}
	switch x := ex.(type) {
	case *hir.IdentExpr:
		return true
	case *hir.FieldExpr:
		return !x.IsBitField
	case *hir.PtrFieldExpr:
		return !x.IsBitField
	case *hir.IndexExpr:
		return true
	case *hir.TupleIndexExpr:
		return e.isLValueExpr(x.Target)
	case *hir.NarrowMemberExpr:
		return x.Type != nil && x.Type.Kind != hir.TypeNone && e.isLValueExpr(x.Base)
	case *hir.UnaryExpr:
		return x.Op == hir.UnaryDeref
	default:
		return false
	}
}

func (e *emitter) isOwnedLocalLValue(ex hir.Expr) bool {
	switch x := ex.(type) {
	case *hir.MoveExpr:
		return e.isOwnedLocalLValue(x.Value)
	case *hir.FieldExpr:
		if x.IsBitField || x.IsRaw || x.IsViewField {
			return false
		}
		return e.isOwnedLocalLValue(x.Target)
	case *hir.TupleIndexExpr:
		return e.isOwnedLocalLValue(x.Target)
	case *hir.NarrowMemberExpr:
		return e.isOwnedLocalLValue(x.Base)
	case *hir.IdentExpr:
		name := x.Name
		if x.IsSelf {
			name = "self"
		}
		info := e.locals[name]
		return info != nil && info.isOwned && !info.isPtrParam
	default:
		return false
	}
}

func (e *emitter) isOwnedRValue(ex hir.Expr) bool {
	if ex == nil {
		return false
	}
	switch x := ex.(type) {
	case *hir.MoveExpr:
		return true
	case *hir.UnionWrapExpr, *hir.UnionSubsetExpr:
		return true
	case *hir.IdentExpr, *hir.FieldExpr, *hir.PtrFieldExpr, *hir.IndexExpr, *hir.TupleIndexExpr:
		return false
	case *hir.UnaryExpr:
		return x.Op != hir.UnaryDeref
	case *hir.CascadeExpr:
		return !x.InPlace
	default:
		return true
	}
}

type tempDrop struct {
	decl string
	name string
	typ  *hir.Type
	drop bool
}

func (e *emitter) wrapTempExpr(resType *hir.Type, temps []tempDrop, body string) string {
	if len(temps) == 0 {
		return body
	}
	var b strings.Builder
	b.WriteString("({ ")
	for _, td := range temps {
		fmt.Fprintf(&b, "%s; ", td.decl)
	}
	isVoid := resType == nil || resType.Kind == hir.TypeVoid
	if isVoid {
		fmt.Fprintf(&b, "%s; ", body)
		for i := len(temps) - 1; i >= 0; i-- {
			if temps[i].drop && temps[i].typ != nil && e.prog.NeedsDrop(temps[i].typ) {
				fmt.Fprintf(&b, "%s(&%s); ", e.dropFuncName(temps[i].typ), temps[i].name)
			}
		}
		b.WriteString("})")
		return b.String()
	}
	resVar := e.nextTemp("res")
	fmt.Fprintf(&b, "%s = %s; ", e.valDecl(resType, resVar), body)
	for i := len(temps) - 1; i >= 0; i-- {
		if temps[i].drop && temps[i].typ != nil && e.prog.NeedsDrop(temps[i].typ) {
			fmt.Fprintf(&b, "%s(&%s); ", e.dropFuncName(temps[i].typ), temps[i].name)
		}
	}
	fmt.Fprintf(&b, "%s; })", resVar)
	return b.String()
}

// emitAsStr renders a String or Str expression as a C `slc_str`, appending any
// temporary owned String to temps so it is dropped right after the enclosing call.
func (e *emitter) emitAsStr(ex hir.Expr, temps *[]tempDrop) string {
	et := ex.ExprType()
	if et != nil && et.Kind == hir.TypeStr {
		return e.emitExpr(ex)
	}
	// String: pass address if addressable and not moved/owned-rvalue; otherwise materialize temp.
	if e.isLValueExpr(ex) && !isMoveExpr(ex) {
		return fmt.Sprintf("slc_string_as_str(%s)", e.emitAddr(ex))
	}
	tmp := e.nextTemp("ts")
	*temps = append(*temps, tempDrop{
		decl: fmt.Sprintf("slc_string %s = %s", tmp, e.emitExpr(ex)),
		name: tmp,
		typ:  hir.StringType(),
		drop: true,
	})
	return fmt.Sprintf("slc_string_as_str(&%s)", tmp)
}

// emitPtrForRead renders a `const T*` expression for ex, materializing rvalues into temps
// (and dropping them after the call if NeedsDrop(T)).
func (e *emitter) emitPtrForRead(ex hir.Expr, temps *[]tempDrop) string {
	et := ex.ExprType()
	if e.isLValueExpr(ex) && !isMoveExpr(ex) {
		return e.emitAddr(ex)
	}
	tmp := e.nextTemp("arg")
	init := ""
	if al, ok := ex.(*hir.ArrayLitExpr); ok && isBraceInit(al) {
		// a braced list, as GCC accepts no compound literal for an array
		init = e.emitArrayBraceInit(al)
	} else if isArrayFlowExpr(ex) || isArrayClone(ex) {
		sub := e.newSubEmitter()
		sub.emitAssignValueExpr(tmp, ex)
		e.syncStateFrom(&sub)
		init = e.zeroInit(et) + ";\n" + sub.buf.String()
	} else {
		init = e.emitExpr(ex)
	}
	*temps = append(*temps, tempDrop{
		decl: fmt.Sprintf("%s = %s", e.cDecl(et, tmp), init),
		name: tmp,
		typ:  et,
		drop: et != nil && e.prog.NeedsDrop(et),
	})
	if et != nil && et.Kind == hir.TypeArray {
		return tmp
	}
	return "&" + tmp
}

// emitExpr renders an HIR expression as a C23 rvalue string.
func (e *emitter) emitExpr(ex hir.Expr) string {
	if ex == nil {
		return ""
	}
	if isArrayFlowExpr(ex) {
		switch ex.(type) {
		case *hir.IfExpr, *hir.SwitchExpr, *hir.BlockExpr, *hir.UnsafeExpr, *hir.CascadeExpr:
			// the value is a member of a structure, as a pointer into the block would outlive it
			return "(" + e.emitArrayVal(ex.ExprType(), ex) + ".v)"
		}
	}
	if temps, op := e.splitOperands(ex); len(temps) > 0 {
		return e.wrapTempExpr(ex.ExprType(), temps, e.emitExpr(op))
	}
	switch x := ex.(type) {
	case *hir.IntLitExpr:
		return e.emitIntLit(x)
	case *hir.FloatLitExpr:
		return e.emitFloatLit(x)
	case *hir.StringLitExpr:
		return fmt.Sprintf("((slc_str){ .ptr = (const uint8_t*)%s, .len = %dULL })", escapeCString(x.Value), len(x.Value))
	case *hir.FStringExpr:
		return e.emitFString(x)
	case *hir.CharLitExpr:
		return fmt.Sprintf("((uint32_t)%dU)", x.Value)
	case *hir.BoolLitExpr:
		if x.Value {
			return "true"
		}
		return "false"
	case *hir.NoneExpr:
		return "((uint8_t)0U)"
	case *hir.UnionWrapExpr:
		uName := unionTypeName(x.Type)
		mt := x.Type.Members[x.MemberIdx]
		if _, isNiche := x.Type.IsNicheOwnNone(); isNiche {
			if mt.Kind == hir.TypeNone {
				return fmt.Sprintf("((%s)NULL)", uName)
			}
			return e.emitInitVal(mt, x.Value)
		}
		tag := hir.UnionMemberTag(x.Type, x.MemberIdx)
		if mt.Kind == hir.TypeNone {
			return fmt.Sprintf("((%s){ .tag = 0U })", uName)
		}
		if mt.Kind == hir.TypeArray {
			if al, ok := x.Value.(*hir.ArrayLitExpr); ok && isBraceInit(al) {
				return fmt.Sprintf("((%s){ .u = { ._%d = %s }, .tag = %dU })", uName, x.MemberIdx, e.emitArrayBraceInit(al), tag)
			}
			tmp := e.nextTemp("uw")
			fill := e.captureStmts(func() { e.emitAssignValueExpr(fmt.Sprintf("%s.u._%d", tmp, x.MemberIdx), x.Value) })
			return fmt.Sprintf("({ %s %s = { .tag = %dU }; %s %s; })", uName, tmp, tag, fill, tmp)
		}
		return fmt.Sprintf("((%s){ .u = { ._%d = %s }, .tag = %dU })", uName, x.MemberIdx, e.emitInitVal(mt, x.Value), tag)
	case *hir.TypeTestExpr:
		return e.emitTypeTest(x)
	case *hir.NarrowMemberExpr:
		if x.Type != nil && x.Type.Kind == hir.TypeNone {
			return "((uint8_t)0U)"
		}
		if _, isNiche := x.Base.ExprType().IsNicheOwnNone(); isNiche {
			return e.emitExpr(x.Base)
		}
		return fmt.Sprintf("(%s).u._%d", e.emitExpr(x.Base), x.MemberIdx)
	case *hir.UnionSubsetExpr:
		return e.emitUnionSubset(x)
	case *hir.CoalesceExpr:
		if isArray(x) {
			return "(" + e.emitCoalesce(x) + ").v"
		}
		return e.emitCoalesce(x)
	case *hir.TryExpr:
		if isArray(x) {
			return "(" + e.emitTry(x) + ").v"
		}
		return e.emitTry(x)
	case *hir.DivergeExpr:
		return "({ " + e.captureStmts(func() { e.emitStmt(x.Stmt) }) + " 0; })"
	case *hir.IdentExpr:
		return e.emitIdent(x)
	case *hir.FnRefExpr:
		if x.IsExtern {
			return "(&" + x.Name + ")"
		}
		return "(&" + e.calledCName(x.MangledName) + ")"
	case *hir.MoveExpr:
		vt := x.Value.ExprType()
		if e.isLValueExpr(x.Value) && vt != nil && e.prog.NeedsDrop(vt) && vt.Kind != hir.TypeArray {
			return e.emitTakeLValue(x.Value, vt)
		}
		return e.emitExpr(x.Value)
	case *hir.EnumLitExpr:
		if ed := e.prog.Enums[x.EnumName]; ed != nil && ed.HasPayloads {
			tag := 0
			if vd := ed.VariantMap[x.VariantName]; vd != nil {
				tag = vd.Tag
			}
			return fmt.Sprintf("((%s){ .tag = %d })", x.EnumName, tag)
		}
		return fmt.Sprintf("%s_%s", x.EnumName, x.VariantName)
	case *hir.EnumCtorExpr:
		return e.emitEnumCtor(x, true)
	case *hir.UnaryExpr:
		return e.emitUnary(x)
	case *hir.BinaryExpr:
		return e.emitBinary(x)
	case *hir.CallExpr:
		if x.Type != nil && x.Type.Kind == hir.TypeArray {
			return "(" + e.emitCall(x) + ").v"
		}
		return e.emitCall(x)
	case *hir.BuiltinExpr:
		return e.emitBuiltin(x)
	case *hir.ConvertExpr:
		return e.emitConvert(x)
	case *hir.VecOpExpr:
		return e.emitVecOp(x)
	case *hir.CollOpExpr:
		return e.emitCollOp(x)
	case *hir.StringOpExpr:
		return e.emitStringOp(x)
	case *hir.EndianMemOpExpr:
		return e.emitEndianMemOp(x)
	case *hir.MathOpExpr:
		return e.emitMathOp(x)
	case *hir.OsOpExpr:
		return e.emitOsOp(x)
	case *hir.FieldExpr:
		return e.emitField(x)
	case *hir.PtrFieldExpr:
		return e.emitPtrField(x)
	case *hir.IndexExpr:
		return e.emitIndex(x, false)
	case *hir.SliceRangeExpr:
		return e.emitSliceRange(x)
	case *hir.TupleLitExpr:
		return e.emitTupleLit(x, true)
	case *hir.TupleIndexExpr:
		return fmt.Sprintf("(%s)._%d", e.emitExpr(x.Target), x.Index)
	case *hir.CascadeExpr:
		return e.emitCascadeExprVal(x)
	case *hir.StructLitExpr:
		return e.emitStructInitExpr(x, true)
	case *hir.ArrayLitExpr:
		cast := "uint8_t[]"
		if x.Type != nil && x.Type.Kind == hir.TypeArray {
			cast = e.arrayLitCast(x.Type)
		}
		return fmt.Sprintf("(%s)%s", cast, e.emitArrayBraceInit(x))
	case *hir.UnsafeExpr:
		return e.emitBlockExprVal(x.Body, x.Type)
	case *hir.ScopeExpr:
		return e.emitBlockExprVal(x.Body, x.Type)
	case *hir.BlockExpr:
		return e.emitBlockExprVal(x.Block, x.Type)
	case *hir.IfExpr:
		return e.emitIfExprVal(x)
	case *hir.SwitchExpr:
		return e.emitSwitchExprVal(x)
	case *hir.SizeOfExpr:
		return fmt.Sprintf("sizeof(%s)", e.cType(x.TargetType))
	case *hir.OffsetOfExpr:
		return fmt.Sprintf("offsetof(%s, %s)", e.cType(x.TargetType), cIdent(x.Field))
	case *hir.SliceFromRawExpr:
		return fmt.Sprintf("((%s){ .ptr = (%s), .len = (size_t)(%s) })", sliceTypeName(x.Type), e.emitExpr(x.Ptr), e.emitExpr(x.Count))
	case *hir.ViewProjExpr:
		if vd := e.prog.Views[x.ViewName]; vd != nil {
			for _, fn := range vd.Order {
				if vf := vd.Fields[fn]; vf != nil && vf.Mode == hir.ModeMut {
					return e.emitMutAddr(x.Target)
				}
			}
		}
		return fmt.Sprintf("(%s)(%s)", e.cType(x.Type), e.emitAddr(x.Target))
	case *hir.ClosureExpr:
		if x.EnvStructName == "" {
			return fmt.Sprintf("&%s", e.calledCName(x.MangledName))
		}
		parts := make([]string, 0, len(x.Captures))
		for _, capInfo := range x.Captures {
			id := &hir.IdentExpr{Name: capInfo.Name, IsLocal: true, Type: capInfo.Type, Span: capInfo.Span}
			var addr string
			if capInfo.IsMut {
				addr = e.emitMutAddr(id)
			} else {
				addr = e.emitAddr(id)
			}
			parts = append(parts, fmt.Sprintf(".%s = %s", cIdent(capInfo.Name), addr))
		}
		return fmt.Sprintf("(&(%s){ %s })", x.EnvStructName, strings.Join(parts, ", "))
	case *hir.AsmExpr:
		e.emitAsmStmt(x)
		return ""
	case *hir.ErrorExpr:
		return "0"
	default:
		return "0"
	}
}

func (e *emitter) emitConstInitExpr(ex hir.Expr, dst *hir.Type) string {
	if ex == nil {
		return e.zeroInit(dst)
	}
	switch x := ex.(type) {
	case *hir.StringLitExpr:
		return fmt.Sprintf("{ .ptr = (const uint8_t*)%s, .len = %dULL }", escapeCString(x.Value), len(x.Value))
	case *hir.ArrayLitExpr:
		return e.emitArrayBraceInit(x)
	case *hir.StructLitExpr:
		return e.emitStructInitExpr(x, false)
	case *hir.TupleLitExpr:
		return e.emitTupleLit(x, false)
	case *hir.NoneExpr:
		return "0U"
	case *hir.UnionWrapExpr:
		mt := x.Type.Members[x.MemberIdx]
		if _, isNiche := x.Type.IsNicheOwnNone(); isNiche {
			if mt.Kind == hir.TypeNone {
				return "NULL"
			}
			return e.emitConstInitExpr(x.Value, mt)
		}
		if mt.Kind == hir.TypeNone {
			return "{ .tag = 0U }"
		}
		tag := hir.UnionMemberTag(x.Type, x.MemberIdx)
		return fmt.Sprintf("{ .u = { ._%d = %s }, .tag = %dU }", x.MemberIdx, e.emitConstInitExpr(x.Value, mt), tag)
	case *hir.EnumCtorExpr:
		return e.emitEnumCtor(x, false)
	default:
		return e.emitExpr(ex)
	}
}

func (e *emitter) emitTypeTest(x *hir.TypeTestExpr) string {
	vt := x.Value.ExprType()
	if vt == nil || vt.Kind != hir.TypeUnion || len(x.TargetIndices) == 0 {
		if x.Negated {
			return "true"
		}
		return "false"
	}
	owned := e.isOwnedRValue(x.Value) && e.prog.NeedsDrop(vt)
	buildCond := func(targetExpr string) string {
		if _, isNiche := vt.IsNicheOwnNone(); isNiche && len(x.TargetIndices) == 1 {
			isNoneTest := hir.UnionMemberTag(vt, x.TargetIndices[0]) == 0
			if x.Negated {
				isNoneTest = !isNoneTest
			}
			if isNoneTest {
				return fmt.Sprintf("((%s) == NULL)", targetExpr)
			}
			return fmt.Sprintf("((%s) != NULL)", targetExpr)
		}
		if len(x.TargetIndices) == 1 {
			tag := hir.UnionMemberTag(vt, x.TargetIndices[0])
			if x.Negated {
				return fmt.Sprintf("((%s).tag != %dU)", targetExpr, tag)
			}
			return fmt.Sprintf("((%s).tag == %dU)", targetExpr, tag)
		}
		var parts []string
		op := " == "
		joiner := " || "
		if x.Negated {
			op = " != "
			joiner = " && "
		}
		for _, idx := range x.TargetIndices {
			tag := hir.UnionMemberTag(vt, idx)
			parts = append(parts, fmt.Sprintf("(%s).tag%s%dU", targetExpr, op, tag))
		}
		return "(" + strings.Join(parts, joiner) + ")"
	}
	if owned {
		var temps []tempDrop
		tv := e.nextTemp("ut")
		temps = append(temps, tempDrop{
			decl: fmt.Sprintf("%s = %s", e.cDecl(vt, tv), e.emitExpr(x.Value)),
			name: tv, typ: vt, drop: true,
		})
		return e.wrapTempExpr(hir.BoolType(), temps, buildCond(tv))
	}
	if len(x.TargetIndices) > 1 && !e.isLValueExpr(x.Value) {
		tv := e.nextTemp("ut")
		return fmt.Sprintf("({ __attribute__((unused)) %s = %s; %s; })", e.cDecl(vt, tv), e.emitExpr(x.Value), buildCond(tv))
	}
	return buildCond(e.emitExpr(x.Value))
}

func (e *emitter) emitUnionSubset(x *hir.UnionSubsetExpr) string {
	srcT := x.OrigType
	dstT := x.Type
	dstName := unionTypeName(dstT)
	ownedLocal := e.isOwnedLocalLValue(x.Base) && e.prog.NeedsDrop(srcT)
	var b strings.Builder
	resVar := e.nextTemp("us")
	b.WriteString("({ ")
	if ownedLocal {
		ptrVar := e.nextTemp("usp")
		fmt.Fprintf(&b, "%s* %s = %s; ", unionTypeName(srcT), ptrVar, e.emitMutAddr(x.Base))
		fmt.Fprintf(&b, "%s %s = { .tag = 0U }; ", dstName, resVar)
		fmt.Fprintf(&b, "switch (%s->tag) {", ptrVar)
		for i, m := range dstT.Members {
			if m.Kind == hir.TypeNone {
				continue
			}
			srcIdx := srcT.UnionIndex(m)
			if srcIdx < 0 {
				continue
			}
			srcTag := hir.UnionMemberTag(srcT, srcIdx)
			dstTag := hir.UnionMemberTag(dstT, i)
			if m.Kind == hir.TypeArray {
				fmt.Fprintf(&b, " case %dU: memcpy(%s.u._%d, %s->u._%d, sizeof(%s.u._%d)); %s.tag = %dU; %s->tag = 0U; break;",
					srcTag, resVar, i, ptrVar, srcIdx, resVar, i, resVar, dstTag, ptrVar)
			} else if e.prog.NeedsDrop(m) {
				fmt.Fprintf(&b, " case %dU: %s.u._%d = %s_take_%d(%s); %s.tag = %dU; break;",
					srcTag, resVar, i, unionTypeName(srcT), srcIdx, ptrVar, resVar, dstTag)
			} else {
				fmt.Fprintf(&b, " case %dU: %s.u._%d = %s->u._%d; %s.tag = %dU; %s->tag = 0U; break;",
					srcTag, resVar, i, ptrVar, srcIdx, resVar, dstTag, ptrVar)
			}
		}
		fmt.Fprintf(&b, " default: break; } %s; })", resVar)
		return b.String()
	}
	srcVar := e.nextTemp("uss")
	fmt.Fprintf(&b, "__attribute__((unused)) %s = %s; ", e.cDecl(srcT, srcVar), e.emitExpr(x.Base))
	fmt.Fprintf(&b, "%s %s = { .tag = 0U }; ", dstName, resVar)
	fmt.Fprintf(&b, "switch (%s.tag) {", srcVar)
	for i, m := range dstT.Members {
		if m.Kind == hir.TypeNone {
			continue
		}
		srcIdx := srcT.UnionIndex(m)
		if srcIdx < 0 {
			continue
		}
		srcTag := hir.UnionMemberTag(srcT, srcIdx)
		dstTag := hir.UnionMemberTag(dstT, i)
		if m.Kind == hir.TypeArray {
			fmt.Fprintf(&b, " case %dU: memcpy(%s.u._%d, %s.u._%d, sizeof(%s.u._%d)); %s.tag = %dU; break;",
				srcTag, resVar, i, srcVar, srcIdx, resVar, i, resVar, dstTag)
		} else {
			fmt.Fprintf(&b, " case %dU: %s.u._%d = %s.u._%d; %s.tag = %dU; break;",
				srcTag, resVar, i, srcVar, srcIdx, resVar, dstTag)
		}
	}
	fmt.Fprintf(&b, " default: break; } %s; })", resVar)
	return b.String()
}

func (e *emitter) emitFString(x *hir.FStringExpr) string {
	fsVar := e.nextTemp("fs")
	var b strings.Builder
	fmt.Fprintf(&b, "({ slc_string %s = slc_string_new(); ", fsVar)
	for _, p := range x.Parts {
		if !p.IsExpr {
			fmt.Fprintf(&b, "slc_string_push_str(&%s, (slc_str){ .ptr = (const uint8_t*)%s, .len = %dULL }); ",
				fsVar, escapeCString(p.Lit), len(p.Lit))
			continue
		}
		et := p.Expr.ExprType()
		if et == nil {
			continue
		}
		spec := p.Spec
		padChar := byte(' ')
		if spec.ZeroPad {
			padChar = '0'
		}
		switch et.Kind {
		case hir.TypeInt:
			base := 10
			upper := false
			switch spec.Base {
			case 'x':
				base = 16
			case 'X':
				base = 16
				upper = true
			case 'b':
				base = 2
			}
			leftAlign := spec.Align == '<'
			valExpr := e.emitExpr(p.Expr)
			if et.Signed && base == 10 {
				fmt.Fprintf(&b, "slc_string_push_fmt_i64(&%s, (int64_t)(%s), %dULL, (uint8_t)%d, %t); ",
					fsVar, valExpr, spec.Width, padChar, leftAlign)
			} else {
				uExpr := fmt.Sprintf("(uint64_t)(%s)", valExpr)
				if et.Width > 0 && et.Width < 64 {
					mask := (uint64(1) << et.Width) - 1
					uExpr = fmt.Sprintf("((uint64_t)(%s) & 0x%XULL)", valExpr, mask)
				}
				fmt.Fprintf(&b, "slc_string_push_fmt_u64(&%s, %s, %dU, %t, %dULL, (uint8_t)%d, %t); ",
					fsVar, uExpr, base, upper, spec.Width, padChar, leftAlign)
			}
		case hir.TypeFloat:
			prec := -1
			if spec.HasPrec {
				prec = spec.Prec
			}
			leftAlign := spec.Align == '<'
			fmt.Fprintf(&b, "slc_string_push_fmt_f64(&%s, (double)(%s), %d, %dULL, (uint8_t)%d, %t); ",
				fsVar, e.emitExpr(p.Expr), prec, spec.Width, padChar, leftAlign)
		case hir.TypeBool:
			leftAlign := spec.Align != '>'
			fmt.Fprintf(&b, "slc_string_push_fmt_str(&%s, (%s) ? (slc_str){ .ptr = (const uint8_t*)\"true\", .len = 4ULL } : (slc_str){ .ptr = (const uint8_t*)\"false\", .len = 5ULL }, %dULL, %t); ",
				fsVar, e.emitExpr(p.Expr), spec.Width, leftAlign)
		case hir.TypeStr:
			leftAlign := spec.Align != '>'
			fmt.Fprintf(&b, "slc_string_push_fmt_str(&%s, %s, %dULL, %t); ",
				fsVar, e.emitExpr(p.Expr), spec.Width, leftAlign)
		case hir.TypeString:
			leftAlign := spec.Align != '>'
			if e.isOwnedRValue(p.Expr) {
				tmp := e.nextTemp("fstr")
				fmt.Fprintf(&b, "slc_string %s = %s; slc_string_push_fmt_str(&%s, slc_string_as_str(&%s), %dULL, %t); slc_drop_String(&%s); ",
					tmp, e.emitExpr(p.Expr), fsVar, tmp, spec.Width, leftAlign, tmp)
			} else {
				fmt.Fprintf(&b, "slc_string_push_fmt_str(&%s, slc_string_as_str(%s), %dULL, %t); ",
					fsVar, e.emitAddr(p.Expr), spec.Width, leftAlign)
			}
		}
	}
	fmt.Fprintf(&b, "%s; })", fsVar)
	return b.String()
}

func (e *emitter) captureStmts(fn func()) string {
	savedBuf := e.buf
	savedIndent := e.indent
	e.buf = strings.Builder{}
	e.indent = 0
	fn()
	out := strings.TrimSpace(e.buf.String())
	e.buf = savedBuf
	e.indent = savedIndent
	return strings.ReplaceAll(out, "\n", " ")
}

func (e *emitter) emitTry(x *hir.TryExpr) string {
	srcVar := e.nextTemp("try")
	dropAll := e.captureStmts(func() { e.emitDropAllScopes() })
	var b strings.Builder
	b.WriteString("({ ")
	fmt.Fprintf(&b, "__attribute__((unused)) %s = %s; ", e.cDecl(x.OrigType, srcVar), e.emitInitVal(x.OrigType, x.Expr))

	if _, isNiche := x.OrigType.IsNicheOwnNone(); isNiche {
		retVal := "0U"
		if x.ReturnType != nil {
			if _, retNiche := x.ReturnType.IsNicheOwnNone(); retNiche {
				retVal = "NULL"
			} else if x.ReturnType.Kind == hir.TypeUnion {
				retVal = fmt.Sprintf("(%s){.tag = 0U}", e.cType(x.ReturnType))
			}
		}
		fmt.Fprintf(&b, "if (%s == NULL) { %s return %s; } %s; })", srcVar, dropAll, retVal, srcVar)
		return b.String()
	}

	resVar := e.nextTemp("ok")
	fmt.Fprintf(&b, "%s = %s; ", e.valDecl(x.Type, resVar), e.zeroInit(x.Type))
	fmt.Fprintf(&b, "switch (%s.tag) {", srcVar)
	for _, ei := range x.ErrIndices {
		em := x.OrigType.Members[ei]
		srcTag := hir.UnionMemberTag(x.OrigType, ei)
		retTmp := e.nextTemp("err")
		fmt.Fprintf(&b, " case %dU: { ", srcTag)
		if x.ReturnType != nil && x.ReturnType.Kind == hir.TypeUnion {
			if _, retNiche := x.ReturnType.IsNicheOwnNone(); retNiche {
				if em.Kind == hir.TypeNone {
					fmt.Fprintf(&b, "%s = NULL; ", e.cDecl(x.ReturnType, retTmp))
				} else {
					fmt.Fprintf(&b, "%s = %s.u._%d; ", e.cDecl(x.ReturnType, retTmp), srcVar, ei)
				}
			} else {
				retIdx := x.ReturnType.UnionIndex(em)
				retTag := hir.UnionMemberTag(x.ReturnType, retIdx)
				if em.Kind == hir.TypeNone {
					fmt.Fprintf(&b, "%s = (%s){.tag = 0U}; ", e.cDecl(x.ReturnType, retTmp), e.cType(x.ReturnType))
				} else if em.Kind == hir.TypeArray {
					fmt.Fprintf(&b, "%s = %s; memcpy(%s.u._%d, %s.u._%d, sizeof(%s.u._%d)); %s.tag = %dU; ",
						e.cDecl(x.ReturnType, retTmp), e.zeroInit(x.ReturnType), retTmp, retIdx, srcVar, ei, retTmp, retIdx, retTmp, retTag)
				} else {
					fmt.Fprintf(&b, "%s = (%s){.u = {._%d = %s.u._%d}, .tag = %dU}; ",
						e.cDecl(x.ReturnType, retTmp), e.cType(x.ReturnType), retIdx, srcVar, ei, retTag)
				}
			}
		} else {
			if em.Kind == hir.TypeNone {
				fmt.Fprintf(&b, "%s = 0U; ", e.cDecl(x.ReturnType, retTmp))
			} else if em.Kind == hir.TypeArray {
				fmt.Fprintf(&b, "%s = {0}; memcpy(%s.v, %s.u._%d, sizeof(%s)); ", e.valDecl(x.ReturnType, retTmp), retTmp, srcVar, ei, retTmp)
			} else {
				fmt.Fprintf(&b, "%s = %s.u._%d; ", e.cDecl(x.ReturnType, retTmp), srcVar, ei)
			}
		}
		fmt.Fprintf(&b, "%s return %s; }", dropAll, retTmp)
	}
	fmt.Fprintf(&b, " default: { ")
	if x.Type.Kind == hir.TypeUnion {
		fmt.Fprintf(&b, "switch (%s.tag) {", srcVar)
		for i, m := range x.Type.Members {
			srcIdx := x.OrigType.UnionIndex(m)
			srcTag := hir.UnionMemberTag(x.OrigType, srcIdx)
			dstTag := hir.UnionMemberTag(x.Type, i)
			if m.Kind == hir.TypeArray {
				fmt.Fprintf(&b, " case %dU: memcpy(%s.u._%d, %s.u._%d, sizeof(%s.u._%d)); %s.tag = %dU; break;",
					srcTag, resVar, i, srcVar, srcIdx, resVar, i, resVar, dstTag)
			} else {
				fmt.Fprintf(&b, " case %dU: %s.u._%d = %s.u._%d; %s.tag = %dU; break;",
					srcTag, resVar, i, srcVar, srcIdx, resVar, dstTag)
			}
		}
		fmt.Fprintf(&b, " default: break; }")
	} else {
		okIdx := x.OrigType.UnionIndex(x.Type)
		if x.Type.Kind == hir.TypeArray {
			fmt.Fprintf(&b, "memcpy(%s.v, %s.u._%d, sizeof(%s));", resVar, srcVar, okIdx, resVar)
		} else {
			fmt.Fprintf(&b, "%s = %s.u._%d;", resVar, srcVar, okIdx)
		}
	}
	fmt.Fprintf(&b, " break; } } %s; })", resVar)
	return b.String()
}

func (e *emitter) emitCoalesce(x *hir.CoalesceExpr) string {
	leftType := x.Left.ExprType()
	resType := x.Type
	rhsElse := func(resVar string) string {
		if de, ok := x.Right.(*hir.DivergeExpr); ok {
			return e.captureStmts(func() { e.emitStmt(de.Stmt) })
		}
		return fmt.Sprintf("%s = %s;", resVar, e.emitInitVal(resType, x.Right))
	}
	if leftType == nil || leftType.Kind == hir.TypeNone {
		if de, ok := x.Right.(*hir.DivergeExpr); ok {
			return "({ " + e.captureStmts(func() { e.emitStmt(de.Stmt) }) + " 0; })"
		}
		return e.emitInitVal(resType, x.Right)
	}
	ownedRVal := e.isOwnedRValue(x.Left) && e.prog.NeedsDrop(leftType)
	ownedLocal := e.isOwnedLocalLValue(x.Left) && e.prog.NeedsDrop(leftType)
	var b strings.Builder
	b.WriteString("({ ")

	if elem, ok := leftType.OptionElem(); ok {
		if _, isNiche := leftType.IsNicheOwnNone(); isNiche {
			if ownedLocal {
				ptrVar := e.nextTemp("optp")
				resVar := e.nextTemp("co")
				fmt.Fprintf(&b, "%s* %s = %s; ", unionTypeName(leftType), ptrVar, e.emitMutAddr(x.Left))
				fmt.Fprintf(&b, "%s; ", e.cDecl(resType, resVar))
				fmt.Fprintf(&b, "if (*%s != NULL) { %s = %s_take_0(%s); } else { %s } ",
					ptrVar, resVar, unionTypeName(leftType), ptrVar, rhsElse(resVar))
				fmt.Fprintf(&b, "%s; })", resVar)
				return b.String()
			}
			optVar := e.nextTemp("opt")
			fmt.Fprintf(&b, "__attribute__((unused)) %s = %s; ", e.cDecl(leftType, optVar), e.emitExpr(x.Left))
			resVar := e.nextTemp("co")
			fmt.Fprintf(&b, "%s; ", e.cDecl(resType, resVar))
			fmt.Fprintf(&b, "if (%s != NULL) { %s = %s; } else { %s } ",
				optVar, resVar, optVar, rhsElse(resVar))
			fmt.Fprintf(&b, "%s; })", resVar)
			return b.String()
		}
		idx := leftType.UnionIndex(elem)
		tag := hir.UnionMemberTag(leftType, idx)
		if elem.Kind == hir.TypeArray {
			optPtr, resVar := e.nextTemp("optp"), e.nextTemp("co")
			if e.isLValueExpr(x.Left) {
				fmt.Fprintf(&b, "%s* %s = %s; ", unionTypeName(leftType), optPtr, e.emitMutAddr(x.Left))
			} else {
				optVar := e.nextTemp("opt")
				fmt.Fprintf(&b, "%s = %s; %s* %s = &%s; ", e.cDecl(leftType, optVar), e.emitExpr(x.Left), unionTypeName(leftType), optPtr, optVar)
			}
			clear := ""
			if ownedLocal {
				clear = optPtr + "->tag = 0U; "
			}
			right := e.captureStmts(func() {
				if de, ok := x.Right.(*hir.DivergeExpr); ok {
					e.emitStmt(de.Stmt)
				} else {
					e.emitAssignValueExpr(resVar+".v", x.Right)
				}
			})
			fmt.Fprintf(&b, "%s = {0}; if (%s->tag == %dU) { memcpy(&%s, &%s->u._%d, sizeof(%s)); %s} else { %s } %s; })",
				e.valDecl(resType, resVar), optPtr, tag, resVar, optPtr, idx, resVar, clear, right, resVar)
			return b.String()
		}
		if ownedLocal && e.prog.NeedsDrop(elem) {
			ptrVar := e.nextTemp("optp")
			resVar := e.nextTemp("co")
			fmt.Fprintf(&b, "%s* %s = %s; ", unionTypeName(leftType), ptrVar, e.emitMutAddr(x.Left))
			fmt.Fprintf(&b, "%s; ", e.cDecl(resType, resVar))
			fmt.Fprintf(&b, "if (%s->tag == %dU) { %s = %s_take_%d(%s); } else { %s } ",
				ptrVar, tag, resVar, unionTypeName(leftType), idx, ptrVar, rhsElse(resVar))
			fmt.Fprintf(&b, "%s; })", resVar)
			return b.String()
		}
		optVar := e.nextTemp("opt")
		fmt.Fprintf(&b, "__attribute__((unused)) %s = %s; ", e.cDecl(leftType, optVar), e.emitExpr(x.Left))
		if _, isDiv := x.Right.(*hir.DivergeExpr); isDiv {
			resVar := e.nextTemp("co")
			fmt.Fprintf(&b, "%s; ", e.cDecl(resType, resVar))
			if ownedRVal && e.prog.NeedsDrop(elem) {
				fmt.Fprintf(&b, "if (%s.tag == %dU) { %s = %s_take_%d(&%s); } else { %s } ",
					optVar, tag, resVar, unionTypeName(leftType), idx, optVar, rhsElse(resVar))
			} else {
				fmt.Fprintf(&b, "if (%s.tag == %dU) { %s = %s.u._%d; } else { %s } ",
					optVar, tag, resVar, optVar, idx, rhsElse(resVar))
			}
			fmt.Fprintf(&b, "%s; })", resVar)
			return b.String()
		}
		if ownedRVal && e.prog.NeedsDrop(elem) {
			resVar := e.nextTemp("co")
			fmt.Fprintf(&b, "%s; ", e.cDecl(resType, resVar))
			fmt.Fprintf(&b, "if (%s.tag == %dU) { %s = %s_take_%d(&%s); } else { %s = %s; } ",
				optVar, tag, resVar, unionTypeName(leftType), idx, optVar, resVar, e.emitInitVal(resType, x.Right))
			fmt.Fprintf(&b, "%s; })", resVar)
			return b.String()
		}
		fmt.Fprintf(&b, "%s.tag == %dU ? %s.u._%d : (%s); })", optVar, tag, optVar, idx, e.emitInitVal(resType, x.Right))
		return b.String()
	}

	// Multi-member union containing None: `A | B | None` ?? `A | B`.
	resVar := e.nextTemp("co")
	if ownedLocal && e.prog.NeedsDrop(resType) {
		ptrVar := e.nextTemp("optp")
		fmt.Fprintf(&b, "%s* %s = %s; ", unionTypeName(leftType), ptrVar, e.emitMutAddr(x.Left))
		fmt.Fprintf(&b, "%s = %s; ", e.cDecl(resType, resVar), e.zeroInit(resType))
		fmt.Fprintf(&b, "if (%s->tag != 0U) { switch (%s->tag) {", ptrVar, ptrVar)
		for i, m := range resType.Members {
			srcIdx := leftType.UnionIndex(m)
			srcTag := hir.UnionMemberTag(leftType, srcIdx)
			dstTag := hir.UnionMemberTag(resType, i)
			if m.Kind == hir.TypeArray {
				fmt.Fprintf(&b, " case %dU: memcpy(%s.u._%d, %s->u._%d, sizeof(%s.u._%d)); %s.tag = %dU; %s->tag = 0U; break;",
					srcTag, resVar, i, ptrVar, srcIdx, resVar, i, resVar, dstTag, ptrVar)
			} else if e.prog.NeedsDrop(m) {
				fmt.Fprintf(&b, " case %dU: %s.u._%d = %s_take_%d(%s); %s.tag = %dU; break;",
					srcTag, resVar, i, unionTypeName(leftType), srcIdx, ptrVar, resVar, dstTag)
			} else {
				fmt.Fprintf(&b, " case %dU: %s.u._%d = %s->u._%d; %s.tag = %dU; %s->tag = 0U; break;",
					srcTag, resVar, i, ptrVar, srcIdx, resVar, dstTag, ptrVar)
			}
		}
		fmt.Fprintf(&b, " default: break; } } else { %s } %s; })", rhsElse(resVar), resVar)
		return b.String()
	}
	optVar := e.nextTemp("opt")
	fmt.Fprintf(&b, "__attribute__((unused)) %s = %s; ", e.cDecl(leftType, optVar), e.emitExpr(x.Left))
	fmt.Fprintf(&b, "%s = %s; ", e.cDecl(resType, resVar), e.zeroInit(resType))
	fmt.Fprintf(&b, "if (%s.tag != 0U) { switch (%s.tag) {", optVar, optVar)
	for i, m := range resType.Members {
		srcIdx := leftType.UnionIndex(m)
		srcTag := hir.UnionMemberTag(leftType, srcIdx)
		dstTag := hir.UnionMemberTag(resType, i)
		if m.Kind == hir.TypeArray {
			fmt.Fprintf(&b, " case %dU: memcpy(%s.u._%d, %s.u._%d, sizeof(%s.u._%d)); %s.tag = %dU; break;",
				srcTag, resVar, i, optVar, srcIdx, resVar, i, resVar, dstTag)
		} else if ownedRVal && e.prog.NeedsDrop(m) {
			fmt.Fprintf(&b, " case %dU: %s.u._%d = %s_take_%d(&%s); %s.tag = %dU; break;",
				srcTag, resVar, i, unionTypeName(leftType), srcIdx, optVar, resVar, dstTag)
		} else {
			fmt.Fprintf(&b, " case %dU: %s.u._%d = %s.u._%d; %s.tag = %dU; break;",
				srcTag, resVar, i, optVar, srcIdx, resVar, dstTag)
		}
	}
	fmt.Fprintf(&b, " default: break; } } else { %s } %s; })", rhsElse(resVar), resVar)
	return b.String()
}

// arrayFills holds the statements that fill the array members of an aggregate after its
// initializer, as C cannot initialize an array from another array.
type arrayFills struct {
	tmp   string
	stmts []string
}

func isArray(ex hir.Expr) bool {
	t := ex.ExprType()
	return t != nil && t.Kind == hir.TypeArray
}

// emitArrayMember returns the initializer of an array member of an aggregate, or "" when the
// member starts as zero and a statement fills it.
func (e *emitter) emitArrayMember(f *arrayFills, member string, ex hir.Expr) string {
	if al, ok := ex.(*hir.ArrayLitExpr); ok && isBraceInit(al) {
		return e.emitArrayBraceInit(al)
	}
	if f.tmp == "" {
		f.tmp = e.nextTemp("lit")
	}
	f.stmts = append(f.stmts, e.captureStmts(func() { e.emitAssignValueExpr(f.tmp+"."+member, ex) }))
	return ""
}

// wrap renders the aggregate of type ct, which has the initializer init.
func (f *arrayFills) wrap(ct, init string, compound bool) string {
	if f.tmp != "" {
		return fmt.Sprintf("({ %s %s = %s; %s %s; })", ct, f.tmp, init, strings.Join(f.stmts, " "), f.tmp)
	}
	if compound {
		return fmt.Sprintf("((%s)%s)", ct, init)
	}
	return init
}

func (e *emitter) emitEnumCtor(x *hir.EnumCtorExpr, compound bool) string {
	var init string
	var fills arrayFills
	if len(x.Args) == 0 {
		init = fmt.Sprintf("{ .tag = %d }", x.Tag)
	} else {
		ed := e.prog.Enums[x.EnumName]
		var payloadTypes []*hir.Type
		if ed != nil {
			if vd := ed.VariantMap[x.VariantName]; vd != nil {
				payloadTypes = vd.Payloads
			}
		}
		var parts []string
		for i, a := range x.Args {
			var pt *hir.Type
			if i < len(payloadTypes) {
				pt = payloadTypes[i]
			}
			val := ""
			if isArray(a) {
				val = e.emitArrayMember(&fills, fmt.Sprintf("data.v%d._%d", x.Tag, i), a)
			} else {
				val = e.emitInitVal(pt, a)
			}
			if sl, ok := a.(*hir.StructLitExpr); ok && !compound {
				val = e.emitStructInitExpr(sl, false)
			}
			if val != "" {
				parts = append(parts, fmt.Sprintf("._%d = %s", i, val))
			}
		}
		if len(parts) == 0 {
			init = fmt.Sprintf("{ .tag = %d }", x.Tag)
		} else {
			init = fmt.Sprintf("{ .tag = %d, .data = { .v%d = { %s } } }", x.Tag, x.Tag, strings.Join(parts, ", "))
		}
	}
	return fills.wrap(x.EnumName, init, compound)
}

func (e *emitter) emitTupleLit(x *hir.TupleLitExpr, compound bool) string {
	var fills arrayFills
	var parts []string
	for i, el := range x.Elems {
		var et *hir.Type
		if x.Type != nil && i < len(x.Type.Elems) {
			et = x.Type.Elems[i]
		}
		val := ""
		if isArray(el) {
			val = e.emitArrayMember(&fills, fmt.Sprintf("_%d", i), el)
		} else {
			val = e.emitInitVal(et, el)
		}
		if sl, ok := el.(*hir.StructLitExpr); ok && !compound {
			val = e.emitStructInitExpr(sl, false)
		}
		if val != "" {
			parts = append(parts, fmt.Sprintf("._%d = %s", i, val))
		}
	}
	init := "{0}"
	if len(parts) > 0 {
		init = "{ " + strings.Join(parts, ", ") + " }"
	}
	return fills.wrap(tupleTypeName(x.Type), init, compound)
}

// emitAddr returns a C pointer expression (`const T*` or `T*`) referring to ex's storage.
func (e *emitter) emitAddr(ex hir.Expr) string {
	return e.emitAddrImpl(ex, false)
}

// emitMutAddr returns a mutable C pointer expression (`T*`) referring to ex's storage.
func (e *emitter) emitMutAddr(ex hir.Expr) string {
	return e.emitAddrImpl(ex, true)
}

func (e *emitter) emitAddrImpl(ex hir.Expr, mutable bool) string {
	switch x := ex.(type) {
	case *hir.IdentExpr:
		name := x.Name
		if x.IsSelf {
			name = "self"
		}
		if info := e.locals[name]; info != nil {
			if info.isPtrParam {
				return info.cName
			}
			if info.typ != nil && info.typ.Kind == hir.TypeArray {
				return info.cName
			}
			return "(&" + info.cName + ")"
		}
		// Top-level constant array decays directly to pointer.
		if x.Type != nil && x.Type.Kind == hir.TypeArray {
			return cIdent(name)
		}
		return "(&" + cIdent(name) + ")"
	case *hir.UnaryExpr:
		if x.Op == hir.UnaryDeref {
			p := e.emitExpr(x.Operand)
			if e.debug {
				p = e.emitCheckedPtr(x.Operand, mutable, "null pointer dereference", x.Span)
			}
			if isArray(x) {
				return "(*" + p + ")" // the array decays to a pointer to its first element
			}
			return p
		}
	case *hir.NarrowMemberExpr:
		if _, isNiche := x.Base.ExprType().IsNicheOwnNone(); isNiche {
			return e.emitAddrImpl(x.Base, mutable)
		}
		if x.Type != nil && x.Type.Kind == hir.TypeArray {
			return fmt.Sprintf("((%s).u._%d)", e.emitExpr(x.Base), x.MemberIdx)
		}
		return fmt.Sprintf("(&((%s).u._%d))", e.emitExpr(x.Base), x.MemberIdx)
	case *hir.FieldExpr:
		if x.IsViewField && x.ViewField != nil && x.ViewField.SubView != "" {
			return e.emitFieldImpl(x, mutable)
		}
		f := e.emitFieldImpl(x, mutable)
		if x.Type != nil && x.Type.Kind == hir.TypeArray {
			return "(&" + f + "[0])"
		}
		return "(&" + f + ")"
	case *hir.PtrFieldExpr:
		f := e.emitPtrField(x)
		if x.Type != nil && x.Type.Kind == hir.TypeArray {
			return "(&" + f + "[0])"
		}
		return "(&" + f + ")"
	case *hir.IndexExpr:
		if x.IsList {
			if isArray(x) {
				return e.emitIndex(x, mutable) // the array decays to a pointer to its first element
			}
			lt := x.Target.ExprType()
			fn := listTypeName(lt) + "_at_const"
			if mutable {
				fn = listTypeName(lt) + "_at_mut"
			}
			if e.debug {
				return fmt.Sprintf("%s_loc(%s, (size_t)(%s), %s)", fn, e.emitAddrImpl(x.Target, mutable), e.emitExpr(x.Index), e.cLocArgs(x.Span))
			}
			return fmt.Sprintf("%s(%s, (size_t)(%s))", fn, e.emitAddrImpl(x.Target, mutable), e.emitExpr(x.Index))
		}
		if x.Type != nil && x.Type.Kind == hir.TypeArray {
			return "(&" + e.emitIndex(x, mutable) + "[0])"
		}
		return "(&" + e.emitIndex(x, mutable) + ")"
	case *hir.TupleIndexExpr:
		if x.ExprType() != nil && x.ExprType().Kind == hir.TypeArray {
			if mutable {
				return fmt.Sprintf("(&(%s)._%d[0])", e.emitMutLValue(x.Target), x.Index)
			}
			return fmt.Sprintf("(&(%s)._%d[0])", e.emitExpr(x.Target), x.Index)
		}
		if mutable {
			return fmt.Sprintf("(&(%s)._%d)", e.emitMutLValue(x.Target), x.Index)
		}
		return fmt.Sprintf("(&(%s)._%d)", e.emitExpr(x.Target), x.Index)
	}
	if ex.ExprType() != nil && ex.ExprType().Kind == hir.TypeArray {
		return e.emitExpr(ex)
	}
	return "(&(" + e.emitExpr(ex) + "))"
}

func (e *emitter) emitMutLValue(ex hir.Expr) string {
	switch x := ex.(type) {
	case *hir.IndexExpr:
		return e.emitIndex(x, true)
	case *hir.NarrowMemberExpr:
		if _, isNiche := x.Base.ExprType().IsNicheOwnNone(); isNiche {
			return e.emitMutLValue(x.Base)
		}
		return fmt.Sprintf("(%s).u._%d", e.emitMutLValue(x.Base), x.MemberIdx)
	case *hir.FieldExpr:
		return e.emitFieldImpl(x, true)
	case *hir.TupleIndexExpr:
		return fmt.Sprintf("(%s)._%d", e.emitMutLValue(x.Target), x.Index)
	default:
		return e.emitExpr(ex)
	}
}

func (e *emitter) emitCheckedPtr(ptrExpr hir.Expr, mutable bool, what string, sp span.Span) string {
	pt := ptrExpr.ExprType()
	raw := e.emitExpr(ptrExpr)
	if !e.debug {
		return raw
	}
	isMut := mutable || (pt != nil && (pt.Kind == hir.TypeOwn || (pt.Kind == hir.TypePtr && pt.Mutable)))
	if isMut {
		return fmt.Sprintf("((%s)slc_check_nonnull_mut((void*)(%s), %s, %s))", e.cType(pt), raw, escapeCString(what), e.cLocArgs(sp))
	}
	return fmt.Sprintf("((%s)slc_check_nonnull_const((const void*)(%s), %s, %s))", e.cType(pt), raw, escapeCString(what), e.cLocArgs(sp))
}

func (e *emitter) emitIntLit(x *hir.IntLitExpr) string {
	t := x.Type
	if x.Negative {
		if x.Value == 1<<63 {
			return fmt.Sprintf("((%s)(-9223372036854775807LL - 1LL))", e.cType(t))
		}
		return fmt.Sprintf("((%s)(-%dLL))", e.cType(t), x.Value)
	}
	if t != nil && t.Kind == hir.TypeInt && !t.Signed {
		return fmt.Sprintf("((%s)%dULL)", e.cType(t), x.Value)
	}
	if t != nil && t.Kind == hir.TypeInt && t.Signed {
		if x.Value <= (1<<63)-1 {
			return fmt.Sprintf("((%s)%dLL)", e.cType(t), x.Value)
		}
		return fmt.Sprintf("((%s)%dULL)", e.cType(t), x.Value)
	}
	return fmt.Sprintf("%dULL", x.Value)
}

func (e *emitter) emitFloatLit(x *hir.FloatLitExpr) string {
	s := strconv.FormatFloat(x.Value, 'g', -1, 64)
	if !strings.ContainsAny(s, ".eE") {
		s += ".0"
	}
	if x.Type != nil && x.Type.Kind == hir.TypeFloat && x.Type.Width == 32 {
		return s + "f"
	}
	return s
}

func (e *emitter) emitIdent(x *hir.IdentExpr) string {
	name := x.Name
	if x.IsSelf {
		name = "self"
	}
	if info := e.locals[name]; info != nil {
		if info.isPtrParam && !info.isView && !info.isArrayPtr {
			return "(*" + info.cName + ")"
		}
		return info.cName
	}
	return cIdent(name)
}

func (e *emitter) emitUnary(x *hir.UnaryExpr) string {
	switch x.Op {
	case hir.UnaryNeg:
		op := e.emitExpr(x.Operand)
		if x.Type != nil && x.Type.Kind == hir.TypeFloat {
			return fmt.Sprintf("(-(%s))", op)
		}
		return e.normIntStr(x.Type, fmt.Sprintf("(0ULL - (uint64_t)(%s))", op))
	case hir.UnaryNot:
		return fmt.Sprintf("(!(%s))", e.emitExpr(x.Operand))
	case hir.UnaryBitNot:
		op := e.emitExpr(x.Operand)
		if x.Type != nil && x.Type.Kind == hir.TypeVec {
			return fmt.Sprintf("(~(%s))", op)
		}
		return e.normIntStr(x.Type, fmt.Sprintf("(~(uint64_t)(%s))", op))
	case hir.UnaryAddrOf, hir.UnaryAddrOfMut:
		addr := e.emitAddrImpl(x.Operand, x.Op == hir.UnaryAddrOfMut)
		if isArray(x.Operand) {
			return fmt.Sprintf("((%s)%s)", e.cType(x.Type), addr)
		}
		return addr
	case hir.UnaryDeref:
		if e.debug {
			return fmt.Sprintf("(*%s)", e.emitCheckedPtr(x.Operand, false, "null pointer dereference", x.Span))
		}
		return fmt.Sprintf("(*(%s))", e.emitExpr(x.Operand))
	default:
		return e.emitExpr(x.Operand)
	}
}

func (e *emitter) emitBinary(x *hir.BinaryExpr) string {
	lt := x.Left.ExprType()
	rt := x.Right.ExprType()
	if (x.Op == hir.BinEq || x.Op == hir.BinNe) && lt != nil && rt != nil && lt.IsStringLike() && rt.IsStringLike() {
		var temps []tempDrop
		ls := e.emitAsStr(x.Left, &temps)
		rs := e.emitAsStr(x.Right, &temps)
		cmp := fmt.Sprintf("slc_str_eq(%s, %s)", ls, rs)
		if x.Op == hir.BinNe {
			cmp = "(!" + cmp + ")"
		}
		return e.wrapTempExpr(hir.BoolType(), temps, cmp)
	}
	if x.Op != hir.BinLogAnd && x.Op != hir.BinLogOr && (hasEffect(x.Left) || hasEffect(x.Right)) && !isFixed(x.Left) {
		var temps []tempDrop
		l := e.emitExpr(x.Left)
		tmp := e.nextTemp("op")
		temps = append(temps, tempDrop{decl: fmt.Sprintf("__auto_type %s = %s", tmp, l), name: tmp})
		r := e.emitExpr(x.Right)
		return e.wrapTempExpr(x.Type, temps, e.emitBinaryStrAt(x.Op, x.Type, tmp, r, lt, rt, x.Span))
	}
	l := e.emitExpr(x.Left)
	r := e.emitExpr(x.Right)
	return e.emitBinaryStrAt(x.Op, x.Type, l, r, lt, rt, x.Span)
}

func (e *emitter) emitBinaryStr(op hir.BinaryOp, resType *hir.Type, l, r string, lt, rt *hir.Type) string {
	return e.emitBinaryStrAt(op, resType, l, r, lt, rt, span.Span{})
}

func (e *emitter) emitBinaryStrAt(op hir.BinaryOp, resType *hir.Type, l, r string, lt, rt *hir.Type, sp span.Span) string {
	// SIMD vector operations compile directly to Clang ext_vector_type ops.
	if (lt != nil && lt.Kind == hir.TypeVec) || (rt != nil && rt.Kind == hir.TypeVec) {
		return fmt.Sprintf("((%s) %s (%s))", l, op.String(), r)
	}

	switch op {
	case hir.BinLogAnd:
		return fmt.Sprintf("((%s) && (%s))", l, r)
	case hir.BinLogOr:
		return fmt.Sprintf("((%s) || (%s))", l, r)
	}

	if (lt != nil && lt.Kind == hir.TypeFloat) || (rt != nil && rt.Kind == hir.TypeFloat) {
		return fmt.Sprintf("((%s) %s (%s))", l, op.String(), r)
	}

	switch op {
	case hir.BinEq, hir.BinNe, hir.BinLt, hir.BinLe, hir.BinGt, hir.BinGe:
		if lt != nil && lt.Kind == hir.TypeInt && lt.Width < e.containerBits(lt) {
			l = e.normIntStr(lt, l)
		}
		if rt != nil && rt.Kind == hir.TypeInt && rt.Width < e.containerBits(rt) {
			r = e.normIntStr(rt, r)
		}
		return fmt.Sprintf("((%s) %s (%s))", l, op.String(), r)
	}

	w := uint8(64)
	if resType != nil && resType.Kind == hir.TypeInt && resType.Width > 0 {
		w = resType.Width
	}
	shiftExpr := func(val string) string {
		if w&(w-1) == 0 {
			return fmt.Sprintf("((uint64_t)(%s) & %dULL)", val, w-1)
		}
		return fmt.Sprintf("((uint64_t)(%s) %% %dULL)", val, w)
	}

	// Default two's-complement wrapping arithmetic in uint64_t to avoid signed overflow UB.
	switch op {
	case hir.BinAdd:
		return e.normIntStr(resType, fmt.Sprintf("((uint64_t)(%s) + (uint64_t)(%s))", l, r))
	case hir.BinSub:
		return e.normIntStr(resType, fmt.Sprintf("((uint64_t)(%s) - (uint64_t)(%s))", l, r))
	case hir.BinMul:
		return e.normIntStr(resType, fmt.Sprintf("((uint64_t)(%s) * (uint64_t)(%s))", l, r))
	case hir.BinDiv:
		if e.debug {
			if resType != nil && resType.Signed {
				bitsExpr := fmt.Sprintf("%dU", w)
				if resType.IsIsize {
					bitsExpr = "(unsigned)(sizeof(ptrdiff_t) * 8U)"
				}
				la := fmt.Sprintf("(int64_t)(%s)", l)
				ra := fmt.Sprintf("(int64_t)(%s)", r)
				if resType.Width < e.containerBits(resType) && !resType.IsIsize {
					la = fmt.Sprintf("slc_sx((uint64_t)(%s), %dU)", l, w)
					ra = fmt.Sprintf("slc_sx((uint64_t)(%s), %dU)", r, w)
				}
				return e.normIntStr(resType, fmt.Sprintf("slc_checked_sdiv(%s, %s, %s, %s)", la, ra, bitsExpr, e.cLocArgs(sp)))
			}
			la := fmt.Sprintf("(uint64_t)(%s)", l)
			ra := fmt.Sprintf("(uint64_t)(%s)", r)
			if resType != nil && resType.Kind == hir.TypeInt && w < 64 && !resType.IsUsize {
				mask := pat.FullMask(w)
				la = fmt.Sprintf("((uint64_t)(%s) & 0x%XULL)", l, mask)
				ra = fmt.Sprintf("((uint64_t)(%s) & 0x%XULL)", r, mask)
			}
			return e.normIntStr(resType, fmt.Sprintf("slc_checked_udiv(%s, %s, %s)", la, ra, e.cLocArgs(sp)))
		}
		if resType != nil && resType.Signed {
			return e.normIntStr(resType, fmt.Sprintf("((int64_t)(%s) / (int64_t)(%s))", l, r))
		}
		return e.normIntStr(resType, fmt.Sprintf("((uint64_t)(%s) / (uint64_t)(%s))", l, r))
	case hir.BinMod:
		if e.debug {
			if resType != nil && resType.Signed {
				bitsExpr := fmt.Sprintf("%dU", w)
				if resType.IsIsize {
					bitsExpr = "(unsigned)(sizeof(ptrdiff_t) * 8U)"
				}
				la := fmt.Sprintf("(int64_t)(%s)", l)
				ra := fmt.Sprintf("(int64_t)(%s)", r)
				if resType.Width < e.containerBits(resType) && !resType.IsIsize {
					la = fmt.Sprintf("slc_sx((uint64_t)(%s), %dU)", l, w)
					ra = fmt.Sprintf("slc_sx((uint64_t)(%s), %dU)", r, w)
				}
				return e.normIntStr(resType, fmt.Sprintf("slc_checked_smod(%s, %s, %s, %s)", la, ra, bitsExpr, e.cLocArgs(sp)))
			}
			la := fmt.Sprintf("(uint64_t)(%s)", l)
			ra := fmt.Sprintf("(uint64_t)(%s)", r)
			if resType != nil && resType.Kind == hir.TypeInt && w < 64 && !resType.IsUsize {
				mask := pat.FullMask(w)
				la = fmt.Sprintf("((uint64_t)(%s) & 0x%XULL)", l, mask)
				ra = fmt.Sprintf("((uint64_t)(%s) & 0x%XULL)", r, mask)
			}
			return e.normIntStr(resType, fmt.Sprintf("slc_checked_umod(%s, %s, %s)", la, ra, e.cLocArgs(sp)))
		}
		if resType != nil && resType.Signed {
			return e.normIntStr(resType, fmt.Sprintf("((int64_t)(%s) %% (int64_t)(%s))", l, r))
		}
		return e.normIntStr(resType, fmt.Sprintf("((uint64_t)(%s) %% (uint64_t)(%s))", l, r))
	case hir.BinShl:
		if resType != nil && (resType.IsUsize || resType.IsIsize) {
			return e.normIntStr(resType, fmt.Sprintf("((size_t)(%s) << ((size_t)(%s) & ((sizeof(size_t) * 8U) - 1U)))", l, r))
		}
		return e.normIntStr(resType, fmt.Sprintf("((uint64_t)(%s) << (unsigned)%s)", l, shiftExpr(r)))
	case hir.BinShr:
		if resType != nil && resType.IsUsize {
			return fmt.Sprintf("((size_t)(%s) >> ((size_t)(%s) & ((sizeof(size_t) * 8U) - 1U)))", l, r)
		}
		if resType != nil && resType.IsIsize {
			return fmt.Sprintf("((ptrdiff_t)(%s) >> ((size_t)(%s) & ((sizeof(size_t) * 8U) - 1U)))", l, r)
		}
		if resType != nil && resType.Signed {
			return e.normIntStr(resType, fmt.Sprintf("(slc_sx((uint64_t)(%s), %dU) >> (unsigned)%s)", l, w, shiftExpr(r)))
		}
		return e.normIntStr(resType, fmt.Sprintf("(((uint64_t)(%s) & 0x%XULL) >> (unsigned)%s)", l, pat.FullMask(w), shiftExpr(r)))
	case hir.BinBitAnd:
		return e.normIntStr(resType, fmt.Sprintf("((uint64_t)(%s) & (uint64_t)(%s))", l, r))
	case hir.BinBitOr:
		return e.normIntStr(resType, fmt.Sprintf("((uint64_t)(%s) | (uint64_t)(%s))", l, r))
	case hir.BinBitXor:
		return e.normIntStr(resType, fmt.Sprintf("((uint64_t)(%s) ^ (uint64_t)(%s))", l, r))
	default:
		return fmt.Sprintf("((%s) %s (%s))", l, op.String(), r)
	}
}

func (e *emitter) emitCall(x *hir.CallExpr) string {
	if x.SpawnResult != nil {
		return e.emitSpawn(x)
	}
	temps, call := e.emitCallParts(x)
	return e.wrapTempExpr(x.Type, temps, call)
}

// emitCallParts renders a call, and the temporary values that it needs before.
func (e *emitter) emitCallParts(x *hir.CallExpr) ([]tempDrop, string) {
	if x.IsBuiltinRuntime {
		if !e.debug && (x.CalleeName == "debugAssert" || x.CalleeName == "debugAssertEq") {
			return nil, "((void)0)"
		}
		var temps []tempDrop
		args := make([]string, len(x.Args))
		order := newEvalOrder(x.Args)
		for i, a := range x.Args {
			args[i] = e.keepOrder(order, i, e.emitExpr(a), &temps)
		}
		if e.debug {
			switch x.CalleeName {
			case "assertEq":
				return temps, fmt.Sprintf("slc_assert_eq_loc((uint64_t)(%s), (uint64_t)(%s), %s)", args[0], args[1], e.cLocArgs(x.Span))
			case "assertTrue":
				return temps, fmt.Sprintf("slc_assert_true_loc(%s, %s)", args[0], e.cLocArgs(x.Span))
			case "debugAssertEq":
				return temps, fmt.Sprintf("slc_debug_assert_eq_loc((uint64_t)(%s), (uint64_t)(%s), %s)", args[0], args[1], e.cLocArgs(x.Span))
			case "debugAssert":
				return temps, fmt.Sprintf("slc_debug_assert_loc(%s, %s)", args[0], e.cLocArgs(x.Span))
			}
		}
		cName := x.CalleeName
		switch x.CalleeName {
		case "printU64":
			cName = "print_u64"
		case "printI64":
			cName = "print_i64"
		case "printHex":
			cName = "print_hex"
		case "assertEq":
			cName = "assert_eq"
		case "assertTrue":
			cName = "assert_true"
		case "debugAssertEq":
			cName = "debug_assert_eq"
		case "debugAssert":
			cName = "debug_assert"
		}
		return temps, fmt.Sprintf("slc_%s(%s)", cName, strings.Join(args, ", "))
	}

	if x.IsExtern {
		return e.emitExternCall(x)
	}

	var args []string
	var temps []tempDrop
	var targetParams []*hir.ParamDef
	if fn := e.prog.LookupFunc(x.CalleeMangled); fn != nil {
		targetParams = fn.Params
	}
	if x.Callee != nil {
		ft := x.Callee.ExprType()
		for i, pt := range ft.FnParams {
			targetParams = append(targetParams, &hir.ParamDef{Type: pt, Mode: ft.FnModes[i]})
		}
	}

	paramOffset := 0
	operands := x.Args
	if x.IsMethod && x.Receiver != nil {
		operands = append([]hir.Expr{x.Receiver}, x.Args...)
	}
	order := newEvalOrder(operands)
	calleeTemp := ""
	if x.Callee != nil && (anyEffect(x.Args) || (hasEffect(x.Callee) && len(x.Args) > 0)) {
		// the function is read before the arguments
		calleeTemp = e.nextTemp("op")
		temps = append(temps, tempDrop{decl: fmt.Sprintf("__auto_type %s = %s", calleeTemp, e.emitExpr(x.Callee)), name: calleeTemp})
	}
	if x.IsMethod && x.Receiver != nil {
		rt := x.Receiver.ExprType()
		needsMutPtr := x.ReceiverMode == hir.ModeMut
		needsReadPtr := x.ReceiverMode == hir.ModeRead && (e.isReadByPtr(rt) || (rt != nil && (rt.Kind == hir.TypeView || rt.Kind == hir.TypeArray)))
		if needsMutPtr {
			args = append(args, e.emitMutAddr(x.Receiver))
		} else if needsReadPtr {
			args = append(args, e.emitPtrForRead(x.Receiver, &temps))
		} else if x.ReceiverMode == hir.ModeMove {
			args = append(args, e.emitInitVal(rt, x.Receiver))
		} else {
			args = append(args, e.emitExpr(x.Receiver))
		}
		args[0] = e.keepOrder(order, 0, args[0], &temps)
		paramOffset = 1
	}

	for i, a := range x.Args {
		var mode hir.ParamMode
		if i < len(x.ArgModes) {
			mode = x.ArgModes[i]
		}
		var pt *hir.Type
		if idx := i + paramOffset; idx < len(targetParams) {
			pt = targetParams[idx].Type
		}
		isViewProj := i < len(x.IsViewProjection) && x.IsViewProjection[i]
		at := a.ExprType()

		needsMutPtr := (isViewProj && mode == hir.ModeMut) || mode == hir.ModeMut || (pt != nil && pt.Kind == hir.TypeView && mode == hir.ModeMut)
		needsReadPtr := (isViewProj && mode != hir.ModeMut) ||
			(pt != nil && pt.Kind == hir.TypeView && mode != hir.ModeMut) ||
			(mode == hir.ModeRead && (e.isReadByPtr(at) || (at != nil && at.Kind == hir.TypeArray)))
		if mode == hir.ModeMove {
			args = append(args, e.emitInitVal(pt, a))
		} else if needsMutPtr {
			args = append(args, e.emitMutAddr(a))
		} else if needsReadPtr {
			args = append(args, e.emitPtrForRead(a, &temps))
		} else {
			args = append(args, e.normCastExpr(pt, e.emitExpr(a), at))
		}
		args[i+paramOffset] = e.keepOrder(order, i+paramOffset, args[i+paramOffset], &temps)
	}

	callee := x.CalleeMangled
	if x.Callee != nil {
		callee = calleeTemp
		if callee == "" {
			callee = "(" + e.emitExpr(x.Callee) + ")"
		}
	} else if callee == "" {
		if info := e.locals[x.CalleeName]; info != nil {
			if info.isPtrParam && !info.isView && !info.isArrayPtr {
				callee = "(*" + info.cName + ")"
			} else {
				callee = info.cName
			}
		} else {
			callee = cIdent(x.CalleeName)
		}
	} else {
		callee = e.calledCName(callee)
	}
	return temps, fmt.Sprintf("%s(%s)", callee, strings.Join(args, ", "))
}

func (e *emitter) emitExternCall(x *hir.CallExpr) ([]tempDrop, string) {
	var temps []tempDrop
	order := newEvalOrder(x.Args)
	args := make([]string, len(x.Args))
	for i, a := range x.Args {
		s := e.emitExpr(a)
		if standardLibcSkip[x.CalleeName] {
			at := a.ExprType()
			if at != nil && (at.Kind == hir.TypePtr || at.Kind == hir.TypeOwn) {
				if x.CalleeName == "free" || x.CalleeName == "realloc" || x.CalleeName == "memset" || x.CalleeName == "memcpy" || x.CalleeName == "memmove" || x.CalleeName == "memcmp" {
					s = "(void*)(" + s + ")"
				}
			}
		}
		args[i] = e.keepOrder(order, i, s, &temps)
	}
	call := fmt.Sprintf("%s(%s)", x.CalleeName, strings.Join(args, ", "))
	if standardLibcSkip[x.CalleeName] && x.Type != nil && x.Type.Kind != hir.TypeVoid {
		call = fmt.Sprintf("((%s)(%s))", e.cType(x.Type), call)
	}
	return temps, call
}

func (e *emitter) emitBuiltin(x *hir.BuiltinExpr) string {
	switch x.Name {
	case "own_new":
		e.registerDrop(x.Type)
		return fmt.Sprintf("slc_own_new_%s(%s)", typeMangle(x.Type), e.emitInitVal(x.Type.Elem, x.Args[0]))

	case "bitcast":
		src := x.Args[0]
		st := src.ExprType()
		dt := x.TypeArg
		sv := e.emitExpr(src)
		if bothPtrLike(st, dt) {
			return fmt.Sprintf("((%s)(%s))", e.cType(dt), sv)
		}
		if ptrIntPair(st, dt) {
			return fmt.Sprintf("((%s)(uintptr_t)(%s))", e.cType(dt), sv)
		}
		fn := e.registerBitcast(st, dt)
		return fmt.Sprintf("%s(%s)", fn, sv)

	case "concat":
		var parts []string
		var shift uint16
		for i := len(x.Args) - 1; i >= 0; i-- {
			a := x.Args[i]
			at := a.ExprType()
			w := uint8(0)
			if at != nil && at.Kind == hir.TypeInt {
				w = at.Width
			}
			mask := pat.FullMask(w)
			part := fmt.Sprintf("(((uint64_t)(%s) & 0x%XULL) << %dU)", e.emitExpr(a), mask, shift)
			parts = append(parts, part)
			shift += uint16(w)
		}
		for i, j := 0, len(parts)-1; i < j; i, j = i+1, j-1 {
			parts[i], parts[j] = parts[j], parts[i]
		}
		return e.normIntStr(x.Type, strings.Join(parts, " | "))

	case "aluAdd":
		fn := e.registerAlu("add", x.Args[0].ExprType())
		return fmt.Sprintf("%s(%s, %s, %s)", fn, e.emitExpr(x.Args[0]), e.emitExpr(x.Args[1]), e.emitExpr(x.Args[2]))

	case "aluSub":
		fn := e.registerAlu("sub", x.Args[0].ExprType())
		return fmt.Sprintf("%s(%s, %s, %s)", fn, e.emitExpr(x.Args[0]), e.emitExpr(x.Args[1]), e.emitExpr(x.Args[2]))

	case "satAdd":
		fn := e.registerSat("add", x.Args[0].ExprType())
		return fmt.Sprintf("%s(%s, %s)", fn, e.emitExpr(x.Args[0]), e.emitExpr(x.Args[1]))

	case "satSub":
		fn := e.registerSat("sub", x.Args[0].ExprType())
		return fmt.Sprintf("%s(%s, %s)", fn, e.emitExpr(x.Args[0]), e.emitExpr(x.Args[1]))

	case "carryAt":
		bit := x.ConstArg
		a := e.emitExpr(x.Args[0])
		b := e.emitExpr(x.Args[1])
		cin := e.emitExpr(x.Args[2])
		if bit >= 63 {
			return fmt.Sprintf("slc_carry_at_63((uint64_t)(%s), (uint64_t)(%s), (uint8_t)(%s))", a, b, cin)
		}
		mask := pat.FullMask(uint8(bit + 1))
		return fmt.Sprintf("((uint8_t)((((uint64_t)(%s) & 0x%XULL) + ((uint64_t)(%s) & 0x%XULL) + ((uint64_t)(%s) & 1ULL)) > 0x%XULL))",
			a, mask, b, mask, cin, mask)

	case "extract":
		hi := x.ConstArg
		lo := x.ConstArg2
		w := uint8(hi - lo + 1)
		mask := pat.FullMask(w)
		return fmt.Sprintf("((%s)(((uint64_t)(%s) >> %dU) & 0x%XULL))",
			e.cType(x.Type), e.emitExpr(x.Args[0]), lo, mask)

	case "rol", "ror", "rcl", "rcr":
		fn := e.registerBitOp(x.Name, x.Args[0].ExprType())
		return fmt.Sprintf("%s(%s, %s)", fn, e.emitExpr(x.Args[0]), e.emitExpr(x.Args[1]))

	case "clz", "popcnt", "rev":
		fn := e.registerBitOp(x.Name, x.Args[0].ExprType())
		return fmt.Sprintf("%s(%s)", fn, e.emitExpr(x.Args[0]))

	case "slice_len":
		return fmt.Sprintf("(%s).len", e.emitExpr(x.Args[0]))

	case "bit":
		at := x.Args[0].ExprType()
		n := e.emitExpr(x.Args[1])
		if at != nil && (at.IsUsize || at.IsIsize) {
			return fmt.Sprintf("((((size_t)(%s) >> ((size_t)(%s) & ((sizeof(size_t) * 8U) - 1U))) & 1U) != 0)", e.emitExpr(x.Args[0]), n)
		}
		w := uint8(64)
		if at != nil && at.Kind == hir.TypeInt && at.Width > 0 {
			w = at.Width
		}
		var shift string
		if w&(w-1) == 0 {
			shift = fmt.Sprintf("((uint64_t)(%s) & %dULL)", n, w-1)
		} else {
			shift = fmt.Sprintf("((uint64_t)(%s) %% %dULL)", n, w)
		}
		return fmt.Sprintf("((((uint64_t)(%s) >> (unsigned)%s) & 1ULL) != 0)", e.emitExpr(x.Args[0]), shift)

	default:
		return "0"
	}
}

func (e *emitter) emitConvert(x *hir.ConvertExpr) string {
	sv := e.emitExpr(x.Src)
	st := x.Src.ExprType()
	dt := x.TargetType
	switch x.Kind {
	case hir.ConvertZX:
		if st != nil && st.Kind == hir.TypeBool {
			return fmt.Sprintf("((%s)((%s) ? 1U : 0U))", e.cType(dt), sv)
		}
		sw := uint8(64)
		if st != nil && st.Kind == hir.TypeInt && st.Width > 0 {
			sw = st.Width
		}
		mask := pat.FullMask(sw)
		if sw < 64 {
			return fmt.Sprintf("((%s)((uint64_t)(%s) & 0x%XULL))", e.cType(dt), sv, mask)
		}
		return fmt.Sprintf("((%s)(uint64_t)(%s))", e.cType(dt), sv)
	case hir.ConvertSX:
		sw := uint8(64)
		if st != nil && st.Kind == hir.TypeInt && st.Width > 0 {
			sw = st.Width
		}
		return fmt.Sprintf("((%s)slc_sx((uint64_t)(%s), %dU))", e.cType(dt), sv, sw)
	case hir.ConvertTrunc:
		return e.normIntStr(dt, sv)
	case hir.ConvertBitcast:
		if bothPtrLike(st, dt) {
			return fmt.Sprintf("((%s)(%s))", e.cType(dt), sv)
		}
		if ptrIntPair(st, dt) {
			return fmt.Sprintf("((%s)(uintptr_t)(%s))", e.cType(dt), sv)
		}
		if st != nil && dt != nil && st.Kind == hir.TypeInt && dt.Kind == hir.TypeInt {
			dw := dt.Width
			if dw == 0 {
				dw = 64
			}
			if dt.Signed {
				return fmt.Sprintf("((%s)slc_sx((uint64_t)(%s), %dU))", e.cType(dt), sv, dw)
			}
			return e.normIntStr(dt, sv)
		}
		fn := e.registerBitcast(st, dt)
		return fmt.Sprintf("%s(%s)", fn, sv)
	case hir.ConvertFloat:
		if st != nil && st.Kind == hir.TypeInt && st.Width < e.containerBits(st) {
			sv = e.normIntStr(st, sv)
		}
		res := fmt.Sprintf("((%s)(%s))", e.cType(dt), sv)
		if dt != nil && dt.Kind == hir.TypeInt && dt.Width < e.containerBits(dt) {
			return e.normIntStr(dt, res)
		}
		return res
	case hir.ConvertEndianNative:
		return fmt.Sprintf("slc_%s_native(%s)", st.String(), sv)
	case hir.ConvertEndianFrom:
		return fmt.Sprintf("slc_%s_from(%s)", dt.String(), sv)
	default:
		return sv
	}
}

func (e *emitter) emitVecOp(x *hir.VecOpExpr) string {
	vt := x.Type
	if x.Op == hir.VecStore && x.Receiver != nil {
		vt = x.Receiver.ExprType()
	}
	vn := "slc_vec_" + typeMangle(vt.Elem) + fmt.Sprintf("_%d", vt.Len)
	switch x.Op {
	case hir.VecSplat:
		return fmt.Sprintf("%s_splat((%s)(%s))", vn, e.cType(vt.Elem), e.emitExpr(x.Args[0]))
	case hir.VecLoad:
		arg := x.Args[0]
		if arg.ExprType() != nil && arg.ExprType().Kind == hir.TypeSlice {
			if e.debug {
				sv := e.nextTemp("vsl")
				return fmt.Sprintf("({ %s = %s; slc_bounds_check_loc(0ULL, %dULL, %s.len, %s); slc_check_nonnull_const((const void*)%s.ptr, \"simd slice pointer\", %s); %s_load(%s.ptr); })",
					e.cDecl(arg.ExprType(), sv), e.emitExpr(arg), vt.Len, sv, e.cLocArgs(x.Span), sv, e.cLocArgs(x.Span), vn, sv)
			}
			return fmt.Sprintf("%s_load((%s).ptr)", vn, e.emitExpr(arg))
		}
		return fmt.Sprintf("%s_load(%s)", vn, e.emitAddr(arg))
	case hir.VecStore:
		arg := x.Args[0]
		if arg.ExprType() != nil && arg.ExprType().Kind == hir.TypeSlice {
			if e.debug {
				sv := e.nextTemp("vsl")
				return fmt.Sprintf("({ %s = %s; slc_bounds_check_loc(0ULL, %dULL, %s.len, %s); slc_check_nonnull_mut((void*)%s.ptr, \"simd slice pointer\", %s); %s_store(%s, %s.ptr); })",
					e.cDecl(arg.ExprType(), sv), e.emitExpr(arg), vt.Len, sv, e.cLocArgs(x.Span), sv, e.cLocArgs(x.Span), vn, e.emitExpr(x.Receiver), sv)
			}
			return fmt.Sprintf("%s_store(%s, (%s).ptr)", vn, e.emitExpr(x.Receiver), e.emitExpr(arg))
		}
		return fmt.Sprintf("%s_store(%s, %s)", vn, e.emitExpr(x.Receiver), e.emitMutAddr(arg))
	case hir.VecSwizzleDyn:
		return fmt.Sprintf("%s_swizzle_dyn(%s, %s)", vn, e.emitExpr(x.Receiver), e.emitExpr(x.Args[0]))
	case hir.VecNew:
		parts := make([]string, len(x.Args))
		for i, a := range x.Args {
			parts[i] = fmt.Sprintf("(%s)(%s)", e.cType(vt.Elem), e.emitExpr(a))
		}
		return fmt.Sprintf("%s_new(%s)", vn, strings.Join(parts, ", "))
	case hir.VecEq, hir.VecNe, hir.VecLt, hir.VecLe, hir.VecGt, hir.VecGe:
		rt := x.Receiver.ExprType()
		rvn := "slc_vec_" + typeMangle(rt.Elem) + fmt.Sprintf("_%d", rt.Len)
		opName := "eq"
		switch x.Op {
		case hir.VecNe:
			opName = "ne"
		case hir.VecLt:
			opName = "lt"
		case hir.VecLe:
			opName = "le"
		case hir.VecGt:
			opName = "gt"
		case hir.VecGe:
			opName = "ge"
		}
		return fmt.Sprintf("%s_cmp_%s(%s, %s)", rvn, opName, e.emitExpr(x.Receiver), e.emitExpr(x.Args[0]))
	case hir.VecSelect:
		bt := hir.VecBitsType(vt)
		bn := "slc_vec_" + typeMangle(bt.Elem) + fmt.Sprintf("_%d", bt.Len)
		mt := x.Receiver.ExprType()
		ms := e.nextTemp("ms")
		mu := e.nextTemp("mu")
		return fmt.Sprintf("%s_select(({ %s %s = %s; %s %s; memcpy(&%s, &%s, sizeof(%s)); %s; }), %s, %s)",
			vn, e.cType(mt), ms, e.emitExpr(x.Receiver), bn, mu, mu, ms, mu, mu, e.emitExpr(x.Args[0]), e.emitExpr(x.Args[1]))
	case hir.VecMin:
		return fmt.Sprintf("%s_min(%s, %s)", vn, e.emitExpr(x.Receiver), e.emitExpr(x.Args[0]))
	case hir.VecMax:
		return fmt.Sprintf("%s_max(%s, %s)", vn, e.emitExpr(x.Receiver), e.emitExpr(x.Args[0]))
	case hir.VecClamp:
		return fmt.Sprintf("%s_min(%s_max(%s, %s), %s)", vn, vn, e.emitExpr(x.Receiver), e.emitExpr(x.Args[0]), e.emitExpr(x.Args[1]))
	case hir.VecAbs:
		return fmt.Sprintf("%s_abs(%s)", vn, e.emitExpr(x.Receiver))
	case hir.VecAny, hir.VecAll, hir.VecBitmask:
		rt := x.Receiver.ExprType()
		rvn := "slc_vec_" + typeMangle(rt.Elem) + fmt.Sprintf("_%d", rt.Len)
		fn := "any"
		if x.Op == hir.VecAll {
			fn = "all"
		} else if x.Op == hir.VecBitmask {
			fn = "bitmask"
		}
		return fmt.Sprintf("%s_%s(%s)", rvn, fn, e.emitExpr(x.Receiver))
	case hir.VecConvert:
		return fmt.Sprintf("(__builtin_convertvector((%s), %s))", e.emitExpr(x.Receiver), vn)
	case hir.VecPackU16Sat, hir.VecPackI16Sat, hir.VecPackU8Sat, hir.VecPackI8Sat:
		rt := x.Receiver.ExprType()
		rvn := "slc_vec_" + typeMangle(rt.Elem) + fmt.Sprintf("_%d", rt.Len)
		fn := "pack_u16_sat"
		switch x.Op {
		case hir.VecPackI16Sat:
			fn = "pack_i16_sat"
		case hir.VecPackU8Sat:
			fn = "pack_u8_sat"
		case hir.VecPackI8Sat:
			fn = "pack_i8_sat"
		}
		return fmt.Sprintf("%s_%s(%s, %s)", rvn, fn, e.emitExpr(x.Receiver), e.emitExpr(x.Args[0]))
	case hir.VecWidenLo, hir.VecWidenHi:
		rt := x.Receiver.ExprType()
		rvn := "slc_vec_" + typeMangle(rt.Elem) + fmt.Sprintf("_%d", rt.Len)
		fn := "widen_lo"
		if x.Op == hir.VecWidenHi {
			fn = "widen_hi"
		}
		return fmt.Sprintf("%s_%s(%s)", rvn, fn, e.emitExpr(x.Receiver))
	default:
		return "0"
	}
}

func (e *emitter) emitCollOp(x *hir.CollOpExpr) string {
	var temps []tempDrop
	switch x.Op {
	case hir.ListNew:
		return fmt.Sprintf("%s_new()", listTypeName(x.TargetType))
	case hir.ListWithCap:
		return fmt.Sprintf("%s_with_cap((size_t)(%s))", listTypeName(x.TargetType), e.emitExpr(x.Args[0]))
	case hir.ListPush:
		ln := listTypeName(x.TargetType)
		return fmt.Sprintf("%s_push(%s, %s)", ln, e.emitMutAddr(x.Receiver), e.emitInitVal(x.TargetType.Elem, x.Args[0]))
	case hir.ListPop:
		return fmt.Sprintf("%s_pop(%s)", listTypeName(x.TargetType), e.emitMutAddr(x.Receiver))
	case hir.ListLen:
		return e.wrapTempExpr(x.Type, temps, fmt.Sprintf("%s_len(%s)", listTypeName(x.TargetType), e.emitPtrForRead(x.Receiver, &temps)))
	case hir.ListIsEmpty:
		return e.wrapTempExpr(x.Type, temps, fmt.Sprintf("%s_is_empty(%s)", listTypeName(x.TargetType), e.emitPtrForRead(x.Receiver, &temps)))
	case hir.ListClear:
		return fmt.Sprintf("%s_clear(%s)", listTypeName(x.TargetType), e.emitMutAddr(x.Receiver))
	case hir.ListAsSlice:
		return e.wrapTempExpr(x.Type, temps, fmt.Sprintf("%s_as_slice(%s)", listTypeName(x.TargetType), e.emitPtrForRead(x.Receiver, &temps)))

	case hir.MapNew:
		return fmt.Sprintf("%s_new()", mapTypeName(x.TargetType))
	case hir.MapSet:
		mn := mapTypeName(x.TargetType)
		var kExpr string
		if x.TargetType.Key.Kind == hir.TypeString && x.Args[0].ExprType() != nil && x.Args[0].ExprType().Kind == hir.TypeStr {
			kExpr = fmt.Sprintf("slc_string_from_str(%s)", e.emitExpr(x.Args[0]))
		} else {
			kExpr = e.emitInitVal(x.TargetType.Key, x.Args[0])
		}
		vExpr := e.emitInitVal(x.TargetType.Val, x.Args[1])
		return fmt.Sprintf("%s_set(%s, %s, %s)", mn, e.emitMutAddr(x.Receiver), kExpr, vExpr)
	case hir.MapGet:
		mn := mapTypeName(x.TargetType)
		mp := e.emitPtrForRead(x.Receiver, &temps)
		kp := e.emitMapLookupKey(x.TargetType.Key, x.Args[0], &temps)
		return e.wrapTempExpr(x.Type, temps, fmt.Sprintf("%s_get(%s, %s)", mn, mp, kp))
	case hir.MapHas:
		mn := mapTypeName(x.TargetType)
		mp := e.emitPtrForRead(x.Receiver, &temps)
		kp := e.emitMapLookupKey(x.TargetType.Key, x.Args[0], &temps)
		return e.wrapTempExpr(x.Type, temps, fmt.Sprintf("%s_has(%s, %s)", mn, mp, kp))
	case hir.MapRemove:
		mn := mapTypeName(x.TargetType)
		mp := e.emitMutAddr(x.Receiver)
		kp := e.emitMapLookupKey(x.TargetType.Key, x.Args[0], &temps)
		return e.wrapTempExpr(x.Type, temps, fmt.Sprintf("%s_remove(%s, %s)", mn, mp, kp))
	case hir.MapLen:
		return e.wrapTempExpr(x.Type, temps, fmt.Sprintf("%s_len(%s)", mapTypeName(x.TargetType), e.emitPtrForRead(x.Receiver, &temps)))
	case hir.MapClear:
		return fmt.Sprintf("%s_clear(%s)", mapTypeName(x.TargetType), e.emitMutAddr(x.Receiver))
	case hir.ValueClone:
		// an array gives its address, and the place that takes the value copies it
		if x.Type.Kind == hir.TypeArray {
			return e.emitAddr(x.Receiver)
		}
		return e.emitExpr(x.Receiver)
	case hir.SliceCopyFrom:
		dst, dstLen := e.emitSeqParts(x.Receiver, true, &temps)
		src, srcLen := e.emitSeqParts(x.Args[0], false, &temps)
		return e.wrapTempExpr(x.Type, temps, fmt.Sprintf("slc_copy_from(%s, %s, %s, %s, %s)", dst, dstLen, src, srcLen, e.cSizeOfExpr(x.TargetType.Elem)))
	case hir.SliceCopyWithin:
		ptr, n := e.emitSeqParts(x.Receiver, true, &temps)
		return e.wrapTempExpr(x.Type, temps, fmt.Sprintf("slc_copy_within(%s, %s, %s, %s, %s, %s)", ptr, n,
			e.emitExpr(x.Args[0]), e.emitExpr(x.Args[1]), e.emitExpr(x.Args[2]), e.cSizeOfExpr(x.TargetType.Elem)))
	case hir.SliceSplitAt, hir.SliceSplitAtMut:
		isMut := x.Op == hir.SliceSplitAtMut
		ptr, n := e.emitSeqParts(x.Receiver, isMut, &temps)
		mid := e.nextTemp("mid")
		pTmp := e.nextTemp("sp")
		nTmp := e.nextTemp("sn")
		st := x.Type.Elems[0]
		ptrType := e.cDeclarator(st.Elem, "*", "")
		if !isMut {
			ptrType = e.cDeclarator(st.Elem, "", "const *")
		}
		sn := sliceTypeName(st)
		tn := tupleTypeName(x.Type)
		body := fmt.Sprintf("({ %s %s = (%s)(%s); size_t %s = (size_t)(%s); size_t %s = (size_t)(%s); slc_split_check(%s, %s); (%s){ ._0 = (%s){ .ptr = %s, .len = %s }, ._1 = (%s){ .ptr = %s + %s, .len = %s - %s } }; })",
			ptrType, pTmp, ptrType, ptr, nTmp, n, mid, e.emitExpr(x.Args[0]), mid, nTmp,
			tn, sn, pTmp, mid, sn, pTmp, mid, nTmp, mid)
		return e.wrapTempExpr(x.Type, temps, body)
	case hir.SliceSwapAt:
		ptr, n := e.emitSeqParts(x.Receiver, true, &temps)
		return e.wrapTempExpr(x.Type, temps, fmt.Sprintf("slc_swap_at(%s, %s, (size_t)(%s), (size_t)(%s), %s)",
			ptr, n, e.emitExpr(x.Args[0]), e.emitExpr(x.Args[1]), e.cSizeOfExpr(x.TargetType.Elem)))
	case hir.SliceAsEndian:
		isMut := x.Type.Mutable
		ptr, n := e.emitSeqParts(x.Receiver, isMut, &temps)
		et := e.cType(x.Type.Elem)
		castPtr := fmt.Sprintf("(const %s*)", et)
		if isMut {
			castPtr = fmt.Sprintf("(%s*)", et)
		}
		sn := sliceTypeName(x.Type)
		return e.wrapTempExpr(x.Type, temps, fmt.Sprintf("((%s){ .ptr = %s(%s), .len = (size_t)(%s) / sizeof(%s) })",
			sn, castPtr, ptr, n, et))
	default:
		return "0"
	}
}

// emitSeqParts returns the pointer and the length of an array or a slice.
func (e *emitter) emitSeqParts(ex hir.Expr, mutable bool, temps *[]tempDrop) (ptr, n string) {
	t := ex.ExprType()
	if t.Kind == hir.TypeArray {
		n = fmt.Sprintf("%dULL", t.Len)
		if mutable {
			return e.emitMutAddr(ex), n
		}
		return e.emitPtrForRead(ex, temps), n
	}
	tmp := e.nextTemp("seq")
	*temps = append(*temps, tempDrop{decl: fmt.Sprintf("%s = %s", e.cDecl(t, tmp), e.emitExpr(ex)), name: tmp, typ: t})
	return tmp + ".ptr", tmp + ".len"
}

func (e *emitter) emitMapLookupKey(kt *hir.Type, arg hir.Expr, temps *[]tempDrop) string {
	if kt.Kind == hir.TypeString {
		return e.emitAsStr(arg, temps)
	}
	return e.normCastExpr(kt, e.emitExpr(arg), arg.ExprType())
}

func (e *emitter) emitStringOp(x *hir.StringOpExpr) string {
	var temps []tempDrop
	switch x.Op {
	case hir.StrNew:
		return "slc_string_new()"
	case hir.StrFrom:
		s := e.emitAsStr(x.Args[0], &temps)
		return e.wrapTempExpr(x.Type, temps, fmt.Sprintf("slc_string_from_str(%s)", s))
	case hir.StrToString, hir.StrClone:
		s := e.emitAsStr(x.Receiver, &temps)
		return e.wrapTempExpr(x.Type, temps, fmt.Sprintf("slc_string_from_str(%s)", s))
	case hir.StrFromSlice:
		s := e.emitAsStr(x.Args[0], &temps)
		lo := e.emitExpr(x.Args[1])
		hi := e.emitExpr(x.Args[2])
		if e.debug {
			return e.wrapTempExpr(x.Type, temps, fmt.Sprintf("slc_string_from_slice_str_loc(%s, (size_t)(%s), (size_t)(%s), %s)", s, lo, hi, e.cLocArgs(x.Span)))
		}
		return e.wrapTempExpr(x.Type, temps, fmt.Sprintf("slc_string_from_slice_str(%s, (size_t)(%s), (size_t)(%s))", s, lo, hi))
	case hir.StrPushByte:
		return fmt.Sprintf("slc_string_push_byte(%s, (uint8_t)(%s))", e.emitMutAddr(x.Receiver), e.emitExpr(x.Args[0]))
	case hir.StrPushStr, hir.StrPushString:
		s := e.emitAsStr(x.Args[0], &temps)
		return e.wrapTempExpr(x.Type, temps, fmt.Sprintf("slc_string_push_str(%s, %s)", e.emitMutAddr(x.Receiver), s))
	case hir.StrPushU64:
		return fmt.Sprintf("slc_string_push_u64(%s, (uint64_t)(%s))", e.emitMutAddr(x.Receiver), e.emitExpr(x.Args[0]))
	case hir.StrPushI64:
		return fmt.Sprintf("slc_string_push_i64(%s, (int64_t)(%s))", e.emitMutAddr(x.Receiver), e.emitExpr(x.Args[0]))
	case hir.StrPushHex:
		return fmt.Sprintf("slc_string_push_hex(%s, (uint64_t)(%s))", e.emitMutAddr(x.Receiver), e.emitExpr(x.Args[0]))
	case hir.StrLen:
		s := e.emitAsStr(x.Receiver, &temps)
		return e.wrapTempExpr(x.Type, temps, fmt.Sprintf("slc_str_len(%s)", s))
	case hir.StrIsEmpty:
		s := e.emitAsStr(x.Receiver, &temps)
		return e.wrapTempExpr(x.Type, temps, fmt.Sprintf("slc_str_is_empty(%s)", s))
	case hir.StrByteAt:
		s := e.emitAsStr(x.Receiver, &temps)
		if e.debug {
			return e.wrapTempExpr(x.Type, temps, fmt.Sprintf("slc_str_byte_at_loc(%s, (size_t)(%s), %s)", s, e.emitExpr(x.Args[0]), e.cLocArgs(x.Span)))
		}
		return e.wrapTempExpr(x.Type, temps, fmt.Sprintf("slc_str_byte_at(%s, (size_t)(%s))", s, e.emitExpr(x.Args[0])))
	case hir.StrAsBytes:
		s := e.emitAsStr(x.Receiver, &temps)
		return e.wrapTempExpr(x.Type, temps, fmt.Sprintf("slc_str_as_bytes(%s)", s))
	case hir.StrCStr:
		return fmt.Sprintf("slc_string_cstr(%s)", e.emitAddr(x.Receiver))
	case hir.StrEq, hir.StrEqStr:
		a := e.emitAsStr(x.Receiver, &temps)
		b := e.emitAsStr(x.Args[0], &temps)
		return e.wrapTempExpr(x.Type, temps, fmt.Sprintf("slc_str_eq(%s, %s)", a, b))
	case hir.StrClear:
		return fmt.Sprintf("slc_string_clear(%s)", e.emitMutAddr(x.Receiver))
	default:
		return "0"
	}
}

func (e *emitter) emitEndianMemOp(x *hir.EndianMemOpExpr) string {
	var fn string
	isWrite := false
	valType := "uint16_t"
	switch x.Op {
	case hir.MemReadU16LE:
		fn = "slc_read_u16le"
	case hir.MemReadU32LE:
		fn = "slc_read_u32le"
	case hir.MemReadU16BE:
		fn = "slc_read_u16be"
	case hir.MemReadU32BE:
		fn = "slc_read_u32be"
	case hir.MemWriteU16LE:
		fn, isWrite, valType = "slc_write_u16le", true, "uint16_t"
	case hir.MemWriteU32LE:
		fn, isWrite, valType = "slc_write_u32le", true, "uint32_t"
	case hir.MemWriteU16BE:
		fn, isWrite, valType = "slc_write_u16be", true, "uint16_t"
	case hir.MemWriteU32BE:
		fn, isWrite, valType = "slc_write_u32be", true, "uint32_t"
	}

	rt := x.Receiver.ExprType()
	off := e.emitExpr(x.Args[0])
	var ptrExpr, lenExpr string
	var temps []tempDrop
	switch rt.Kind {
	case hir.TypeArray:
		if isWrite {
			ptrExpr = e.emitMutAddr(x.Receiver)
		} else {
			ptrExpr = e.emitAddr(x.Receiver)
		}
		lenExpr = fmt.Sprintf("%dULL", rt.Len)
	case hir.TypeSlice:
		sv := e.nextTemp("bsl")
		temps = append(temps, tempDrop{
			decl: fmt.Sprintf("%s = %s", e.cDecl(rt, sv), e.emitExpr(x.Receiver)),
			name: sv, typ: rt, drop: false,
		})
		ptrExpr = sv + ".ptr"
		lenExpr = sv + ".len"
	case hir.TypeList:
		if isWrite {
			lp := e.nextTemp("blp")
			temps = append(temps, tempDrop{
				decl: fmt.Sprintf("%s* %s = %s", listTypeName(rt), lp, e.emitMutAddr(x.Receiver)),
				name: lp, typ: nil, drop: false,
			})
			ptrExpr = lp + "->ptr"
			lenExpr = lp + "->len"
		} else {
			lp := e.nextTemp("blp")
			temps = append(temps, tempDrop{
				decl: fmt.Sprintf("const %s* %s = %s", listTypeName(rt), lp, e.emitPtrForRead(x.Receiver, &temps)),
				name: lp, typ: nil, drop: false,
			})
			ptrExpr = lp + "->ptr"
			lenExpr = lp + "->len"
		}
	}

	var call string
	if e.debug {
		if isWrite {
			call = fmt.Sprintf("%s_loc(%s, %s, (size_t)(%s), (%s)(%s), %s)", fn, ptrExpr, lenExpr, off, valType, e.emitExpr(x.Args[1]), e.cLocArgs(x.Span))
		} else {
			call = fmt.Sprintf("%s_loc(%s, %s, (size_t)(%s), %s)", fn, ptrExpr, lenExpr, off, e.cLocArgs(x.Span))
		}
	} else if isWrite {
		call = fmt.Sprintf("%s(%s, %s, (size_t)(%s), (%s)(%s))", fn, ptrExpr, lenExpr, off, valType, e.emitExpr(x.Args[1]))
	} else {
		call = fmt.Sprintf("%s(%s, %s, (size_t)(%s))", fn, ptrExpr, lenExpr, off)
	}
	return e.wrapTempExpr(x.Type, temps, call)
}

func (e *emitter) emitMathOp(x *hir.MathOpExpr) string {
	isF32 := x.Args[0].ExprType() != nil && x.Args[0].ExprType().Width == 32
	switch x.Op {
	case hir.MathSqrt:
		if isF32 {
			return fmt.Sprintf("sqrtf(%s)", e.emitExpr(x.Args[0]))
		}
		return fmt.Sprintf("sqrt(%s)", e.emitExpr(x.Args[0]))
	case hir.MathAbs:
		if isF32 {
			return fmt.Sprintf("fabsf(%s)", e.emitExpr(x.Args[0]))
		}
		return fmt.Sprintf("fabs(%s)", e.emitExpr(x.Args[0]))
	case hir.MathFloor:
		if isF32 {
			return fmt.Sprintf("floorf(%s)", e.emitExpr(x.Args[0]))
		}
		return fmt.Sprintf("floor(%s)", e.emitExpr(x.Args[0]))
	case hir.MathCeil:
		if isF32 {
			return fmt.Sprintf("ceilf(%s)", e.emitExpr(x.Args[0]))
		}
		return fmt.Sprintf("ceil(%s)", e.emitExpr(x.Args[0]))
	case hir.MathTrunc:
		if isF32 {
			return fmt.Sprintf("truncf(%s)", e.emitExpr(x.Args[0]))
		}
		return fmt.Sprintf("trunc(%s)", e.emitExpr(x.Args[0]))
	case hir.MathRound:
		if isF32 {
			return fmt.Sprintf("roundf(%s)", e.emitExpr(x.Args[0]))
		}
		return fmt.Sprintf("round(%s)", e.emitExpr(x.Args[0]))
	case hir.MathIsNan:
		return fmt.Sprintf("((bool)(isnan(%s) != 0))", e.emitExpr(x.Args[0]))
	case hir.MathIsInf:
		return fmt.Sprintf("((bool)(isinf(%s) != 0))", e.emitExpr(x.Args[0]))
	case hir.MathClamp:
		if isF32 {
			return fmt.Sprintf("slc_clamp_f32(%s, %s, %s)", e.emitExpr(x.Args[0]), e.emitExpr(x.Args[1]), e.emitExpr(x.Args[2]))
		}
		return fmt.Sprintf("slc_clamp_f64(%s, %s, %s)", e.emitExpr(x.Args[0]), e.emitExpr(x.Args[1]), e.emitExpr(x.Args[2]))
	default:
		return "0.0"
	}
}

func (e *emitter) emitOsOp(x *hir.OsOpExpr) string {
	var temps []tempDrop
	switch x.Op {
	case hir.OsArgc:
		return "slc_os_argc()"
	case hir.OsArgv:
		if e.debug {
			return fmt.Sprintf("slc_os_argv_loc((size_t)(%s), %s)", e.emitExpr(x.Args[0]), e.cLocArgs(x.Span))
		}
		return fmt.Sprintf("slc_os_argv((size_t)(%s))", e.emitExpr(x.Args[0]))
	case hir.OsReadFile:
		p := e.emitAsStr(x.Args[0], &temps)
		return e.wrapTempExpr(x.Type, temps, fmt.Sprintf("slc_os_read_file(%s)", p))
	case hir.OsWriteFile:
		p := e.emitAsStr(x.Args[0], &temps)
		c := e.emitAsStr(x.Args[1], &temps)
		return e.wrapTempExpr(x.Type, temps, fmt.Sprintf("slc_os_write_file(%s, %s)", p, c))
	case hir.OsExec:
		c := e.emitAsStr(x.Args[0], &temps)
		return e.wrapTempExpr(x.Type, temps, fmt.Sprintf("slc_os_exec(%s)", c))
	case hir.OsExecArgs:
		lp := e.emitPtrForRead(x.Args[0], &temps)
		return e.wrapTempExpr(x.Type, temps, fmt.Sprintf("slc_os_exec_args(%s)", lp))
	case hir.OsPrint:
		s := e.emitAsStr(x.Args[0], &temps)
		return e.wrapTempExpr(x.Type, temps, fmt.Sprintf("slc_os_print(%s)", s))
	case hir.OsPrintln:
		s := e.emitAsStr(x.Args[0], &temps)
		return e.wrapTempExpr(x.Type, temps, fmt.Sprintf("slc_os_println(%s)", s))
	case hir.OsEprint:
		s := e.emitAsStr(x.Args[0], &temps)
		return e.wrapTempExpr(x.Type, temps, fmt.Sprintf("slc_os_eprint(%s)", s))
	case hir.OsEprintln:
		s := e.emitAsStr(x.Args[0], &temps)
		return e.wrapTempExpr(x.Type, temps, fmt.Sprintf("slc_os_eprintln(%s)", s))
	case hir.OsExit:
		return fmt.Sprintf("slc_os_exit((int32_t)(%s))", e.emitExpr(x.Args[0]))
	case hir.OsIsDir:
		p := e.emitAsStr(x.Args[0], &temps)
		return e.wrapTempExpr(x.Type, temps, fmt.Sprintf("slc_os_is_dir(%s)", p))
	case hir.OsListDir:
		p := e.emitAsStr(x.Args[0], &temps)
		return e.wrapTempExpr(x.Type, temps, fmt.Sprintf("slc_os_list_dir(%s)", p))
	case hir.OsRemoveFile:
		p := e.emitAsStr(x.Args[0], &temps)
		return e.wrapTempExpr(x.Type, temps, fmt.Sprintf("slc_os_remove_file(%s)", p))
	case hir.OsMkdirAll:
		p := e.emitAsStr(x.Args[0], &temps)
		return e.wrapTempExpr(x.Type, temps, fmt.Sprintf("slc_os_mkdir_all(%s)", p))
	case hir.OsPid:
		return "slc_os_pid()"
	default:
		return "0"
	}
}

func (e *emitter) emitField(x *hir.FieldExpr) string {
	return e.emitFieldImpl(x, false)
}

func (e *emitter) emitFieldImpl(x *hir.FieldExpr, mutable bool) string {
	if x.IsBitField && x.BitField != nil {
		bt := x.Target.ExprType()
		target := e.emitExpr(x.Target)
		if mutable {
			target = e.emitMutLValue(x.Target)
		}
		return fmt.Sprintf("%s_get_%s(%s)", bt.Name, x.BitField.Name, target)
	}
	if x.IsRaw {
		return e.fieldAccessImpl(x.Target, "raw", mutable)
	}
	if x.IsViewField && x.ViewField != nil && x.ViewField.SubView != "" {
		return "(&" + e.fieldAccessImpl(x.Target, x.Field, mutable) + ")"
	}
	return e.fieldAccessImpl(x.Target, x.Field, mutable)
}

func (e *emitter) emitPtrField(x *hir.PtrFieldExpr) string {
	ptr := e.emitExpr(x.Ptr)
	if e.debug {
		ptr = e.emitCheckedPtr(x.Ptr, false, "null pointer field access", x.Span)
	}
	if x.IsBitField && x.BitField != nil {
		bt := x.Ptr.ExprType().Elem
		return fmt.Sprintf("%s_get_%s(*(%s))", bt.Name, x.BitField.Name, ptr)
	}
	if x.IsRaw {
		return fmt.Sprintf("((%s)->raw)", ptr)
	}
	return fmt.Sprintf("((%s)->%s)", ptr, cIdent(x.Field))
}

func (e *emitter) fieldAccess(target hir.Expr, field string) string {
	return e.fieldAccessImpl(target, field, false)
}

func (e *emitter) fieldAccessImpl(target hir.Expr, field string, mutable bool) string {
	field = cIdent(field)
	if id, ok := target.(*hir.IdentExpr); ok {
		name := id.Name
		if id.IsSelf {
			name = "self"
		}
		if info := e.locals[name]; info != nil && info.isPtrParam {
			return info.cName + "->" + field
		}
	}
	if u, ok := target.(*hir.UnaryExpr); ok && u.Op == hir.UnaryDeref {
		if e.debug {
			return e.emitCheckedPtr(u.Operand, mutable, "null pointer dereference", u.Span) + "->" + field
		}
		return "(" + e.emitExpr(u.Operand) + ")->" + field
	}
	if mutable {
		return e.emitMutLValue(target) + "." + field
	}
	return e.emitExpr(target) + "." + field
}

func (e *emitter) emitIndex(x *hir.IndexExpr, mutable bool) string {
	tt := x.Target.ExprType()
	if x.IsList || (tt != nil && tt.Kind == hir.TypeList) {
		fn := listTypeName(tt) + "_at_const"
		if mutable {
			fn = listTypeName(tt) + "_at_mut"
		}
		if e.debug {
			return fmt.Sprintf("(*%s_loc(%s, (size_t)(%s), %s))", fn, e.emitAddrImpl(x.Target, mutable), e.emitExpr(x.Index), e.cLocArgs(x.Span))
		}
		return fmt.Sprintf("(*%s(%s, (size_t)(%s)))", fn, e.emitAddrImpl(x.Target, mutable), e.emitExpr(x.Index))
	}
	if tt != nil && tt.Kind == hir.TypeSlice {
		if e.debug {
			sv := e.nextTemp("sl")
			idxVar := e.nextTemp("idx")
			loc := e.cLocArgs(x.Span)
			tgt := e.emitExpr(x.Target)
			if mutable {
				tgt = e.emitMutLValue(x.Target)
			}
			checkPtr := fmt.Sprintf("slc_check_nonnull_const((const void*)%s.ptr, \"slice pointer\", %s)", sv, loc)
			return fmt.Sprintf("(*({ %s = %s; size_t %s = (size_t)(%s); slc_check_index(%s, %s.len, %s); %s; &%s.ptr[%s]; }))",
				e.cDecl(tt, sv), tgt, idxVar, e.emitExpr(x.Index), idxVar, sv, loc, checkPtr, sv, idxVar)
		}
		return fmt.Sprintf("(%s).ptr[%s]", e.emitExpr(x.Target), e.emitExpr(x.Index))
	}
	if tt != nil && tt.Kind == hir.TypeVec {
		if mutable {
			return fmt.Sprintf("(%s)[%s]", e.emitMutLValue(x.Target), e.emitExpr(x.Index))
		}
		return fmt.Sprintf("(%s)[%s]", e.emitExpr(x.Target), e.emitExpr(x.Index))
	}
	if tt != nil && tt.Kind == hir.TypeArray && e.debug {
		idxVar := e.nextTemp("idx")
		tgt := e.emitExpr(x.Target)
		if mutable {
			tgt = e.emitMutLValue(x.Target)
		}
		if !e.isLValueExpr(x.Target) {
			// The array may live only until the end of the C expression, so its address stays in it.
			return fmt.Sprintf("(%s)[({ size_t %s = (size_t)(%s); slc_check_index(%s, %dULL, %s); %s; })]",
				tgt, idxVar, e.emitExpr(x.Index), idxVar, tt.Len, e.cLocArgs(x.Span), idxVar)
		}
		return fmt.Sprintf("(*({ size_t %s = (size_t)(%s); slc_check_index(%s, %dULL, %s); &(%s)[%s]; }))",
			idxVar, e.emitExpr(x.Index), idxVar, tt.Len, e.cLocArgs(x.Span), tgt, idxVar)
	}
	if tt != nil && tt.Kind == hir.TypePtr && e.debug {
		pv := e.nextTemp("ptr")
		idxVar := e.nextTemp("idx")
		loc := e.cLocArgs(x.Span)
		tgt := e.emitExpr(x.Target)
		if mutable {
			tgt = e.emitMutLValue(x.Target)
		}
		return fmt.Sprintf("(*({ %s = %s; size_t %s = (size_t)(%s); slc_check_nonnull_const((const void*)%s, \"null pointer index\", %s); &%s[%s]; }))",
			e.cDecl(tt, pv), tgt, idxVar, e.emitExpr(x.Index), pv, loc, pv, idxVar)
	}
	if mutable {
		return fmt.Sprintf("%s[%s]", e.emitMutLValue(x.Target), e.emitExpr(x.Index))
	}
	return fmt.Sprintf("%s[%s]", e.emitExpr(x.Target), e.emitExpr(x.Index))
}

func (e *emitter) emitSliceRange(x *hir.SliceRangeExpr) string {
	st := sliceTypeName(x.Type)
	tt := x.Target.ExprType()
	var base, targetLen string
	var temps []tempDrop
	switch tt.Kind {
	case hir.TypeSlice:
		sv := e.nextTemp("sr")
		temps = append(temps, tempDrop{
			decl: fmt.Sprintf("%s = %s", e.cDecl(tt, sv), e.emitExpr(x.Target)),
			name: sv, typ: tt, drop: false,
		})
		base = sv + ".ptr"
		targetLen = sv + ".len"
	case hir.TypeArray:
		if x.Type.Mutable {
			base = e.emitMutAddr(x.Target)
		} else {
			base = e.emitAddr(x.Target)
		}
		targetLen = fmt.Sprintf("%dULL", tt.Len)
	default:
		base = e.emitExpr(x.Target)
		targetLen = "0ULL"
	}
	lo := "0ULL"
	if x.Lo != nil {
		lo = e.emitExpr(x.Lo)
	}
	hi := targetLen
	if x.Hi != nil {
		hi = e.emitExpr(x.Hi)
	}
	if e.debug {
		loVar := e.nextTemp("lo")
		hiVar := e.nextTemp("hi")
		lenVar := e.nextTemp("len")
		baseVar := e.nextTemp("base")
		ptrQual := "const "
		if x.Type.Mutable {
			ptrQual = ""
		}
		res := fmt.Sprintf("({ %s = (%s); size_t %s = (size_t)(%s); size_t %s = (size_t)(%s); size_t %s = (size_t)(%s); slc_check_slice_range(%s, %s, %s, %s); (%s){ .ptr = (%s == 0 ? %s : %s + %s), .len = %s - %s }; })",
			e.cDeclarator(x.Type.Elem, "*"+baseVar, ptrQual), base,
			lenVar, targetLen,
			loVar, lo,
			hiVar, hi,
			loVar, hiVar, lenVar, e.cLocArgs(x.Span),
			st, loVar, baseVar, baseVar, loVar, hiVar, loVar)
		return e.wrapTempExpr(x.Type, temps, res)
	}
	res := fmt.Sprintf("((%s){ .ptr = (%s) + (%s), .len = (size_t)((%s) - (%s)) })", st, base, lo, hi, lo)
	return e.wrapTempExpr(x.Type, temps, res)
}

func (e *emitter) emitStructInitExpr(x *hir.StructLitExpr, compound bool) string {
	if x.IsBitStruct {
		bs := e.prog.BitStructs[x.Name]
		backing := "uint64_t"
		normMask := ^uint64(0)
		fixedMask := uint64(0)
		fixedVal := x.FixedVal
		if bs != nil {
			backing = e.cType(bs.UnderlyingType)
			normMask = pat.FullMask(bs.Width)
			fixedMask = bs.FixedMask & normMask
			fixedVal = bs.FixedVal & fixedMask
		}
		var parts []string
		for _, f := range x.Fields {
			if f.BitField == nil {
				continue
			}
			fm := pat.FullMask(f.BitField.Width)
			parts = append(parts, fmt.Sprintf("(((uint64_t)(%s) & 0x%XULL) << %dU)", e.emitExpr(f.Value), fm, f.BitField.LSB))
		}
		rawExpr := "0ULL"
		if len(parts) > 0 {
			rawExpr = strings.Join(parts, " | ")
		}
		if fixedMask != 0 {
			rawExpr = fmt.Sprintf("(((%s) & ~0x%XULL) | 0x%XULL)", rawExpr, fixedMask, fixedVal)
		}
		init := fmt.Sprintf("{ .raw = (%s)((%s) & 0x%XULL) }", backing, rawExpr, normMask)
		if compound {
			return fmt.Sprintf("((%s)%s)", x.Name, init)
		}
		return init
	}

	sd := e.prog.Structs[x.Name]
	var fields []string
	var fills arrayFills
	for _, f := range x.Fields {
		var ft *hir.Type
		if sd != nil && sd.Fields[f.Name] != nil {
			ft = sd.Fields[f.Name].Type
		}
		if isArray(f.Value) {
			name := cIdent(f.Name)
			if val := e.emitArrayMember(&fills, name, f.Value); val != "" {
				fields = append(fields, fmt.Sprintf(".%s = %s", name, val))
			}
			continue
		}
		if sl, ok := f.Value.(*hir.StructLitExpr); ok {
			fields = append(fields, fmt.Sprintf(".%s = %s", cIdent(f.Name), e.emitStructInitExpr(sl, false)))
			continue
		}
		if tl, ok := f.Value.(*hir.TupleLitExpr); ok && !compound {
			fields = append(fields, fmt.Sprintf(".%s = %s", cIdent(f.Name), e.emitTupleLit(tl, false)))
			continue
		}
		fields = append(fields, fmt.Sprintf(".%s = %s", cIdent(f.Name), e.emitInitVal(ft, f.Value)))
	}
	init := "{0}"
	if len(fields) > 0 {
		init = "{ " + strings.Join(fields, ", ") + " }"
	}
	return fills.wrap(x.Name, init, compound)
}

func (e *emitter) emitArrayBraceInit(al *hir.ArrayLitExpr) string {
	if len(al.Elems) == 0 {
		return "{0}"
	}
	parts := make([]string, len(al.Elems))
	var et *hir.Type
	if al.Type != nil && al.Type.Kind == hir.TypeArray {
		et = al.Type.Elem
	}
	for i, el := range al.Elems {
		if inner, ok := el.(*hir.ArrayLitExpr); ok {
			parts[i] = e.emitArrayBraceInit(inner)
		} else if sl, ok := el.(*hir.StructLitExpr); ok {
			parts[i] = e.emitStructInitExpr(sl, false)
		} else if tl, ok := el.(*hir.TupleLitExpr); ok {
			parts[i] = e.emitTupleLit(tl, false)
		} else {
			parts[i] = e.emitInitVal(et, el)
		}
	}
	return "{ " + strings.Join(parts, ", ") + " }"
}

// --- Cascade (`..`) Lowering ---

func (e *emitter) emitCascadeStmt(ce *hir.CascadeExpr, dstVar string, isReturn bool) {
	if ce == nil {
		return
	}
	tt := ce.Type
	if tt == nil {
		tt = ce.Target.ExprType()
	}
	cVar := e.nextTemp("casc")
	e.pushScope(false)

	var synInfo *localInfo
	tempOwned := false
	if ce.InPlace {
		switch {
		case tt.Kind == hir.TypeView:
			e.linef("%s = %s;", e.cDecl(tt, cVar), e.emitExpr(ce.Target))
			synInfo = &localInfo{name: cVar, cName: cVar, typ: tt, isPtrParam: true, isView: true}
		case tt.Kind == hir.TypeArray:
			e.linef("%s = %s;", e.cDeclarator(tt.Elem, "*"+cVar, ""), e.emitMutAddr(ce.Target))
			synInfo = &localInfo{name: cVar, cName: cVar, typ: tt, isPtrParam: true, isArrayPtr: true}
		case tt.Kind == hir.TypePtr:
			e.linef("%s = %s;", e.cDecl(tt, cVar), e.emitExpr(ce.Target))
			synInfo = &localInfo{name: cVar, cName: cVar, typ: tt}
		default:
			e.linef("%s = %s;", e.cDeclarator(tt, "*"+cVar, ""), e.emitMutAddr(ce.Target))
			synInfo = &localInfo{name: cVar, cName: cVar, typ: tt, isPtrParam: true}
		}
	} else {
		if tt.Kind == hir.TypeArray {
			if al, ok := ce.Target.(*hir.ArrayLitExpr); ok {
				e.linef("%s = %s;", e.cDecl(tt, cVar), e.emitArrayBraceInit(al))
			} else {
				e.linef("%s = {0};", e.cDecl(tt, cVar))
				e.linef("memcpy(%s, %s, sizeof(%s));", cVar, e.emitAddr(ce.Target), cVar)
			}
			tempOwned = e.prog.NeedsDrop(tt)
		} else {
			e.linef("%s = %s;", e.cDecl(tt, cVar), e.emitInitVal(tt, ce.Target))
			tempOwned = e.prog.NeedsDrop(tt)
		}
		synInfo = &localInfo{name: cVar, cName: cVar, typ: tt, isOwned: tempOwned}
	}
	e.bindLocal(synInfo)
	synTarget := &hir.IdentExpr{Name: cVar, IsLocal: true, Type: tt, Span: ce.Span}

	for _, st := range ce.Steps {
		switch st.Kind {
		case hir.CascadeFieldAssign:
			if st.Field != nil {
				sf := *st.Field
				sf.Target = synTarget
				e.emitAssignStmt(&hir.AssignStmt{LHS: &sf, Op: st.Op, RHS: st.Value, Span: st.Span})
			}
		case hir.CascadeIndexAssign:
			if st.Index != nil {
				si := *st.Index
				si.Target = synTarget
				e.emitAssignStmt(&hir.AssignStmt{LHS: &si, Op: st.Op, RHS: st.Value, Span: st.Span})
			}
		case hir.CascadeCall:
			if st.Call != nil {
				e.emitExprStmt(substExprTarget(st.Call, ce.Target, synTarget))
			}
		}
	}

	if isReturn {
		if tempOwned && tt.Kind != hir.TypeArray {
			tmp := e.nextTemp("ret")
			e.linef("%s = %s(&%s);", e.cDecl(tt, tmp), e.takeFuncName(tt), cVar)
			e.emitDropAllScopes()
			e.linef("return %s;", tmp)
		} else {
			e.emitReturnExpr(synTarget)
		}
	} else if dstVar != "" {
		if tt.Kind == hir.TypeArray {
			e.linef("memcpy(%s, %s, sizeof(%s));", dstVar, e.emitAddr(synTarget), dstVar)
		} else if tempOwned {
			e.linef("%s = %s(&%s);", dstVar, e.takeFuncName(tt), cVar)
		} else {
			e.linef("%s = %s;", dstVar, e.emitExpr(synTarget))
		}
	}

	e.emitDropCurrentScope()
	e.popScopeNoEmit()
}

func substExprTarget(call, orig, syn hir.Expr) hir.Expr {
	switch c := call.(type) {
	case *hir.CallExpr:
		cp := *c
		if cp.Receiver == orig {
			cp.Receiver = syn
		}
		if len(cp.Args) > 0 {
			args := make([]hir.Expr, len(cp.Args))
			copy(args, cp.Args)
			for i, a := range args {
				if a == orig {
					args[i] = syn
				}
			}
			cp.Args = args
		}
		return &cp
	case *hir.CollOpExpr:
		cp := *c
		if cp.Receiver == orig {
			cp.Receiver = syn
		}
		return &cp
	case *hir.StringOpExpr:
		cp := *c
		if cp.Receiver == orig {
			cp.Receiver = syn
		}
		return &cp
	case *hir.EndianMemOpExpr:
		cp := *c
		if cp.Receiver == orig {
			cp.Receiver = syn
		}
		return &cp
	case *hir.VecOpExpr:
		cp := *c
		if cp.Receiver == orig {
			cp.Receiver = syn
		}
		return &cp
	case *hir.BuiltinExpr:
		cp := *c
		if len(cp.Args) > 0 {
			args := make([]hir.Expr, len(cp.Args))
			copy(args, cp.Args)
			for i, a := range args {
				if a == orig {
					args[i] = syn
				}
			}
			cp.Args = args
		}
		return &cp
	case *hir.MathOpExpr:
		cp := *c
		if len(cp.Args) > 0 {
			args := make([]hir.Expr, len(cp.Args))
			copy(args, cp.Args)
			for i, a := range args {
				if a == orig {
					args[i] = syn
				}
			}
			cp.Args = args
		}
		return &cp
	case *hir.OsOpExpr:
		cp := *c
		if len(cp.Args) > 0 {
			args := make([]hir.Expr, len(cp.Args))
			copy(args, cp.Args)
			for i, a := range args {
				if a == orig {
					args[i] = syn
				}
			}
			cp.Args = args
		}
		return &cp
	case *hir.ConvertExpr:
		cp := *c
		if cp.Src == orig {
			cp.Src = syn
		}
		return &cp
	default:
		return call
	}
}

// --- Value-position compound expressions (using GNU statement exprs) ---

func (e *emitter) newSubEmitter() emitter {
	sub := *e
	sub.buf = strings.Builder{}
	sub.spawnDefs = strings.Builder{}
	sub.indent = 1
	sub.scopes = append([]*scope(nil), e.scopes...)
	return sub
}

func (e *emitter) syncStateFrom(sub *emitter) {
	e.tempID = sub.tempID
	e.spawnID = sub.spawnID
	if sub.spawnDefs.Len() > 0 {
		e.spawnDefs.WriteString(sub.spawnDefs.String())
	}
}

func (e *emitter) emitCascadeExprVal(ce *hir.CascadeExpr) string {
	sub := e.newSubEmitter()
	typ := ce.Type
	if typ == nil {
		typ = ce.Target.ExprType()
	}
	if typ == nil || typ.Kind == hir.TypeVoid {
		sub.emitCascadeStmt(ce, "", false)
		e.syncStateFrom(&sub)
		return fmt.Sprintf("({\n%s})", sub.buf.String())
	}
	tmp := sub.nextTemp("cres")
	sub.linef("__attribute__((unused)) %s = %s;", sub.cDecl(typ, tmp), sub.zeroInit(typ))
	sub.emitCascadeStmt(ce, tmp, false)
	sub.linef("%s;", tmp)
	e.syncStateFrom(&sub)
	return fmt.Sprintf("({\n%s})", sub.buf.String())
}

func (e *emitter) emitBlockExprVal(blk *hir.Block, typ *hir.Type) string {
	if blk == nil {
		return "0"
	}
	if len(blk.Stmts) == 0 && blk.TailExpr != nil {
		return e.emitExpr(blk.TailExpr)
	}
	sub := e.newSubEmitter()
	isVoid := typ == nil || typ.Kind == hir.TypeVoid
	if isVoid {
		sub.emitScopedBlock(blk, "", false, false)
		e.syncStateFrom(&sub)
		return fmt.Sprintf("({\n%s})", sub.buf.String())
	}
	tmp := sub.nextTemp("blk")
	sub.linef("__attribute__((unused)) %s = %s;", sub.cDecl(typ, tmp), sub.zeroInit(typ))
	sub.emitScopedBlock(blk, tmp, false, false)
	sub.linef("%s;", tmp)
	e.syncStateFrom(&sub)
	return fmt.Sprintf("({\n%s})", sub.buf.String())
}

func (e *emitter) emitIfExprVal(ie *hir.IfExpr) string {
	sub := e.newSubEmitter()
	isVoid := ie.Type == nil || ie.Type.Kind == hir.TypeVoid
	if isVoid {
		sub.emitIfStmt(ie, "", false)
		e.syncStateFrom(&sub)
		return fmt.Sprintf("({\n%s})", sub.buf.String())
	}
	tmp := sub.nextTemp("if")
	sub.linef("__attribute__((unused)) %s = %s;", sub.cDecl(ie.Type, tmp), sub.zeroInit(ie.Type))
	sub.emitIfStmt(ie, tmp, false)
	sub.linef("%s;", tmp)
	e.syncStateFrom(&sub)
	return fmt.Sprintf("({\n%s})", sub.buf.String())
}

func (e *emitter) emitSwitchExprVal(me *hir.SwitchExpr) string {
	sub := e.newSubEmitter()
	isVoid := me.Type == nil || me.Type.Kind == hir.TypeVoid
	if isVoid {
		sub.emitSwitchStmt(me, "", false)
		e.syncStateFrom(&sub)
		return fmt.Sprintf("({\n%s})", sub.buf.String())
	}
	tmp := sub.nextTemp("sw")
	sub.linef("__attribute__((unused)) %s = %s;", sub.cDecl(me.Type, tmp), sub.zeroInit(me.Type))
	sub.emitSwitchStmt(me, tmp, false)
	sub.linef("%s;", tmp)
	e.syncStateFrom(&sub)
	return fmt.Sprintf("({\n%s})", sub.buf.String())
}

// --- Inline Assembly ---

func (e *emitter) emitAsmStmt(x *hir.AsmExpr) {
	var outs []string
	var ins []string
	for _, op := range x.Operands {
		cstr := mapAsmConstraint(op.Constraint)
		ex := e.emitExpr(op.Expr)
		switch op.Dir {
		case hir.AsmOut, hir.AsmLateOut:
			outs = append(outs, fmt.Sprintf("%s(%s)", escapeCString("="+cstr), ex))
		case hir.AsmInOut:
			outs = append(outs, fmt.Sprintf("%s(%s)", escapeCString("+"+cstr), ex))
		default:
			ins = append(ins, fmt.Sprintf("%s(%s)", escapeCString(cstr), ex))
		}
	}

	var clobbers []string
	noMem := false
	for _, opt := range x.Options {
		if opt == "nomem" || opt == "pure" || opt == "readonly" {
			noMem = true
		}
	}
	if !noMem && len(x.Options) > 0 {
		clobbers = append(clobbers, "\"memory\"")
	}

	tmpl := escapeCString(x.Template)
	if len(outs) == 0 && len(ins) == 0 && len(clobbers) == 0 {
		e.linef("__asm__ volatile(%s);", tmpl)
		return
	}
	e.linef("__asm__ volatile(%s : %s : %s%s);",
		tmpl,
		strings.Join(outs, ", "),
		strings.Join(ins, ", "),
		formatClobbers(clobbers))
}

func formatClobbers(clobbers []string) string {
	if len(clobbers) == 0 {
		return ""
	}
	return " : " + strings.Join(clobbers, ", ")
}

func mapAsmConstraint(c string) string {
	switch c {
	case "", "reg":
		return "r"
	case "r", "m", "i", "n", "g", "a", "b", "c", "d", "S", "D":
		return c
	default:
		if len(c) > 1 && !strings.HasPrefix(c, "{") {
			return "{" + c + "}"
		}
		return c
	}
}

func escapeCString(s string) string {
	var b strings.Builder
	b.Grow(len(s) + 2)
	b.WriteByte('"')
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch c {
		case '\\':
			b.WriteString(`\\`)
		case '"':
			b.WriteString(`\"`)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		case 0:
			b.WriteString(`\0`)
		default:
			if c < 0x20 || c >= 0x7f {
				fmt.Fprintf(&b, `\x%02x`, c)
			} else {
				b.WriteByte(c)
			}
		}
	}
	b.WriteByte('"')
	return b.String()
}
