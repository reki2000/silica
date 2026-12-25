package codegen

import (
	"fmt"
	"strconv"
	"strings"

	"silica/internal/hir"
	"silica/internal/pat"
)

var cKeywords = map[string]bool{
	"auto": true, "break": true, "case": true, "char": true, "const": true,
	"continue": true, "default": true, "do": true, "double": true, "else": true,
	"enum": true, "extern": true, "float": true, "for": true, "goto": true,
	"if": true, "inline": true, "int": true, "long": true, "register": true,
	"restrict": true, "return": true, "short": true, "signed": true, "sizeof": true,
	"static": true, "struct": true, "switch": true, "typedef": true, "union": true,
	"unsigned": true, "void": true, "volatile": true, "while": true,
	"bool": true, "true": true, "false": true, "alignas": true, "alignof": true,
	"constexpr": true, "nullptr": true, "static_assert": true, "thread_local": true,
	"typeof": true, "typeof_unqual": true,
}

func cIdent(name string) string {
	if name == "self" {
		return "self"
	}
	if cKeywords[name] {
		return "slc_v_" + name
	}
	return name
}

// emitCond renders a boolean condition expression without redundant outer
// parentheses (avoiding Clang's -Wparentheses-equality warning).
func (e *emitter) emitCond(ex hir.Expr) string {
	s := e.emitExpr(ex)
	for len(s) >= 2 && s[0] == '(' && s[len(s)-1] == ')' && outerParensMatch(s) {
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

// emitExpr renders an HIR expression as a C23 rvalue string.
func (e *emitter) emitExpr(ex hir.Expr) string {
	if ex == nil {
		return ""
	}
	switch x := ex.(type) {
	case *hir.IntLitExpr:
		return e.emitIntLit(x)
	case *hir.FloatLitExpr:
		return e.emitFloatLit(x)
	case *hir.StringLitExpr:
		return escapeCString(x.Value)
	case *hir.CharLitExpr:
		return fmt.Sprintf("((uint32_t)%dU)", x.Value)
	case *hir.BoolLitExpr:
		if x.Value {
			return "true"
		}
		return "false"
	case *hir.IdentExpr:
		return e.emitIdent(x)
	case *hir.EnumLitExpr:
		return fmt.Sprintf("%s_%s", x.EnumName, x.VariantName)
	case *hir.UnaryExpr:
		return e.emitUnary(x)
	case *hir.BinaryExpr:
		return e.emitBinary(x)
	case *hir.CallExpr:
		return e.emitCall(x)
	case *hir.BuiltinExpr:
		return e.emitBuiltin(x)
	case *hir.ConvertExpr:
		return e.emitConvert(x)
	case *hir.VecOpExpr:
		return e.emitVecOp(x)
	case *hir.FieldExpr:
		return e.emitField(x)
	case *hir.IndexExpr:
		return e.emitIndex(x)
	case *hir.BitSliceExpr:
		return e.emitBitSlice(x)
	case *hir.SliceRangeExpr:
		return e.emitSliceRange(x)
	case *hir.StructLitExpr:
		return e.emitStructInitExpr(x, true)
	case *hir.ArrayLitExpr:
		elem := "uint8_t"
		if x.Type != nil && x.Type.Kind == hir.TypeArray {
			elem = e.cType(x.Type.Elem)
		}
		return fmt.Sprintf("(%s[])%s", elem, e.emitArrayBraceInit(x))
	case *hir.UnsafeExpr:
		return e.emitBlockExprVal(x.Body, x.Type)
	case *hir.BlockExpr:
		return e.emitBlockExprVal(x.Block, x.Type)
	case *hir.IfExpr:
		return e.emitIfExprVal(x)
	case *hir.MatchExpr:
		return e.emitMatchExprVal(x)
	case *hir.AsmExpr:
		e.emitAsmStmt(x)
		return ""
	case *hir.ErrorExpr:
		return "0"
	default:
		return "0"
	}
}

// emitAddr returns a C pointer expression (`T*` or `const T*`) referring to ex's storage.
func (e *emitter) emitAddr(ex hir.Expr) string {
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
		return "(&" + cIdent(name) + ")"
	case *hir.UnaryExpr:
		if x.Op == hir.UnaryDeref {
			return e.emitExpr(x.Operand)
		}
	case *hir.FieldExpr:
		if x.IsViewField && x.ViewField != nil && x.ViewField.SubView != "" {
			return e.emitField(x) // already pointer to subview target struct
		}
		f := e.emitField(x)
		if x.Type != nil && x.Type.Kind == hir.TypeArray {
			return "(&" + f + "[0])"
		}
		return "(&" + f + ")"
	case *hir.IndexExpr:
		if !x.IsBitIndex {
			return "(&" + e.emitIndex(x) + ")"
		}
	}
	if ex.ExprType() != nil && ex.ExprType().Kind == hir.TypeArray {
		return e.emitExpr(ex)
	}
	return "(&(" + e.emitExpr(ex) + "))"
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
		if x.Type != nil && x.Type.Kind == hir.TypeInt {
			w := x.Type.Width
			if w == 0 {
				w = 64
			}
			return e.normIntStr(x.Type, fmt.Sprintf("(0ULL - (uint64_t)(%s))", op))
		}
		return fmt.Sprintf("(-(%s))", op)
	case hir.UnaryNot:
		return fmt.Sprintf("(!(%s))", e.emitExpr(x.Operand))
	case hir.UnaryBitNot:
		op := e.emitExpr(x.Operand)
		if x.Type != nil && x.Type.Kind == hir.TypeVec {
			return fmt.Sprintf("(~(%s))", op)
		}
		return e.normIntStr(x.Type, fmt.Sprintf("(~(uint64_t)(%s))", op))
	case hir.UnaryAddrOf, hir.UnaryAddrOfMut:
		return e.emitAddr(x.Operand)
	case hir.UnaryDeref:
		return fmt.Sprintf("(*(%s))", e.emitExpr(x.Operand))
	default:
		return e.emitExpr(x.Operand)
	}
}

func (e *emitter) emitBinary(x *hir.BinaryExpr) string {
	l := e.emitExpr(x.Left)
	r := e.emitExpr(x.Right)
	return e.emitBinaryStr(x.Op, x.Type, l, r, x.Left.ExprType(), x.Right.ExprType())
}

func (e *emitter) emitBinaryStr(op hir.BinaryOp, resType *hir.Type, l, r string, lt, rt *hir.Type) string {
	// SIMD vector operations compile directly to Clang ext_vector_type ops.
	if (lt != nil && lt.Kind == hir.TypeVec) || (rt != nil && rt.Kind == hir.TypeVec) {
		cOp := op.String()
		switch op {
		case hir.BinAddWrap, hir.BinAdd:
			cOp = "+"
		case hir.BinSubWrap, hir.BinSub:
			cOp = "-"
		case hir.BinMulWrap, hir.BinMul:
			cOp = "*"
		case hir.BinShlWrap, hir.BinShl:
			cOp = "<<"
		case hir.BinShrWrap, hir.BinShr:
			cOp = ">>"
		}
		return fmt.Sprintf("((%s) %s (%s))", l, cOp, r)
	}

	// Logical and pointer/float comparisons.
	switch op {
	case hir.BinLogAnd:
		return fmt.Sprintf("((%s) && (%s))", l, r)
	case hir.BinLogOr:
		return fmt.Sprintf("((%s) || (%s))", l, r)
	}

	if (lt != nil && lt.Kind == hir.TypeFloat) || (rt != nil && rt.Kind == hir.TypeFloat) {
		return fmt.Sprintf("((%s) %s (%s))", l, op.String(), r)
	}

	// Comparisons on bool, ptr, enum, int.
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

	// Saturating arithmetic.
	if op == hir.BinAddSat {
		fn := e.registerSat("add", resType)
		return fmt.Sprintf("%s(%s, %s)", fn, l, r)
	}
	if op == hir.BinSubSat {
		fn := e.registerSat("sub", resType)
		return fmt.Sprintf("%s(%s, %s)", fn, l, r)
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

	switch op {
	case hir.BinAdd, hir.BinAddWrap:
		return e.normIntStr(resType, fmt.Sprintf("((uint64_t)(%s) + (uint64_t)(%s))", l, r))
	case hir.BinSub, hir.BinSubWrap:
		return e.normIntStr(resType, fmt.Sprintf("((uint64_t)(%s) - (uint64_t)(%s))", l, r))
	case hir.BinMul, hir.BinMulWrap:
		return e.normIntStr(resType, fmt.Sprintf("((uint64_t)(%s) * (uint64_t)(%s))", l, r))
	case hir.BinDiv:
		if resType != nil && resType.Signed {
			return e.normIntStr(resType, fmt.Sprintf("((int64_t)(%s) / (int64_t)(%s))", l, r))
		}
		return e.normIntStr(resType, fmt.Sprintf("((uint64_t)(%s) / (uint64_t)(%s))", l, r))
	case hir.BinMod:
		if resType != nil && resType.Signed {
			return e.normIntStr(resType, fmt.Sprintf("((int64_t)(%s) %% (int64_t)(%s))", l, r))
		}
		return e.normIntStr(resType, fmt.Sprintf("((uint64_t)(%s) %% (uint64_t)(%s))", l, r))
	case hir.BinShl:
		return e.normIntStr(resType, fmt.Sprintf("((uint64_t)(%s) << (unsigned)(%s))", l, r))
	case hir.BinShlWrap:
		return e.normIntStr(resType, fmt.Sprintf("((uint64_t)(%s) << (unsigned)%s)", l, shiftExpr(r)))
	case hir.BinShr:
		if resType != nil && resType.Signed {
			return e.normIntStr(resType, fmt.Sprintf("(slc_sx((uint64_t)(%s), %dU) >> (unsigned)(%s))", l, w, r))
		}
		return e.normIntStr(resType, fmt.Sprintf("(((uint64_t)(%s) & 0x%XULL) >> (unsigned)(%s))", l, pat.FullMask(w), r))
	case hir.BinShrWrap:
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
	// Built-in safe runtime helpers.
	if x.IsBuiltinRuntime {
		args := make([]string, len(x.Args))
		for i, a := range x.Args {
			args[i] = e.emitExpr(a)
		}
		return fmt.Sprintf("slc_%s(%s)", x.CalleeName, strings.Join(args, ", "))
	}

	// Extern C calls (with casts for colliding standard libc declarations).
	if x.IsExtern {
		return e.emitExternCall(x)
	}

	var args []string
	var targetParams []*hir.ParamDef
	if fn := e.prog.LookupFunc(x.CalleeMangled); fn != nil {
		targetParams = fn.Params
	}

	paramOffset := 0
	if x.IsMethod && x.Receiver != nil {
		rt := x.Receiver.ExprType()
		needsPtr := x.ReceiverMode == hir.ModeInout ||
			(rt != nil && rt.Kind == hir.TypeStruct && x.ReceiverMode == hir.ModeIn) ||
			(rt != nil && rt.Kind == hir.TypeView)
		if x.ReceiverMode == hir.ModeMove {
			e.markMovedIfOwned(x.Receiver)
			needsPtr = false
		}
		if needsPtr {
			args = append(args, e.emitAddr(x.Receiver))
		} else {
			args = append(args, e.emitExpr(x.Receiver))
		}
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

		needsPtr := isViewProj ||
			mode == hir.ModeInout ||
			(pt != nil && pt.Kind == hir.TypeView) ||
			(at != nil && (at.Kind == hir.TypeStruct || at.Kind == hir.TypeArray) && mode == hir.ModeIn)
		if mode == hir.ModeMove {
			e.markMovedIfOwned(a)
			needsPtr = false
		}
		if needsPtr {
			args = append(args, e.emitAddr(a))
		} else {
			args = append(args, e.normCastExpr(pt, e.emitExpr(a), at))
		}
	}

	callee := x.CalleeMangled
	if callee == "main" {
		callee = "slc_main"
	}
	return fmt.Sprintf("%s(%s)", callee, strings.Join(args, ", "))
}

func (e *emitter) emitExternCall(x *hir.CallExpr) string {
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
		args[i] = s
	}
	call := fmt.Sprintf("%s(%s)", x.CalleeName, strings.Join(args, ", "))
	if standardLibcSkip[x.CalleeName] && x.Type != nil && x.Type.Kind != hir.TypeVoid {
		call = fmt.Sprintf("((%s)(%s))", e.cType(x.Type), call)
	}
	return call
}

func (e *emitter) emitBuiltin(x *hir.BuiltinExpr) string {
	switch x.Name {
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
		// Reverse back to MSB-first order for readability.
		for i, j := 0, len(parts)-1; i < j; i, j = i+1, j-1 {
			parts[i], parts[j] = parts[j], parts[i]
		}
		return e.normIntStr(x.Type, strings.Join(parts, " | "))

	case "alu_add":
		fn := e.registerAlu("add", x.Args[0].ExprType())
		return fmt.Sprintf("%s(%s, %s, %s)", fn, e.emitExpr(x.Args[0]), e.emitExpr(x.Args[1]), e.emitExpr(x.Args[2]))

	case "alu_sub":
		fn := e.registerAlu("sub", x.Args[0].ExprType())
		return fmt.Sprintf("%s(%s, %s, %s)", fn, e.emitExpr(x.Args[0]), e.emitExpr(x.Args[1]), e.emitExpr(x.Args[2]))

	case "carry_at":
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
		return fmt.Sprintf("((%s)(%s)(%s))", vn, e.cType(vt.Elem), e.emitExpr(x.Args[0]))
	case hir.VecLoad:
		arg := x.Args[0]
		if arg.ExprType() != nil && arg.ExprType().Kind == hir.TypeSlice {
			return fmt.Sprintf("%s_load((%s).ptr)", vn, e.emitExpr(arg))
		}
		return fmt.Sprintf("%s_load(%s)", vn, e.emitAddr(arg))
	case hir.VecStore:
		arg := x.Args[0]
		if arg.ExprType() != nil && arg.ExprType().Kind == hir.TypeSlice {
			return fmt.Sprintf("%s_store(%s, (%s).ptr)", vn, e.emitExpr(x.Receiver), e.emitExpr(arg))
		}
		return fmt.Sprintf("%s_store(%s, %s)", vn, e.emitExpr(x.Receiver), e.emitAddr(arg))
	case hir.VecSwizzleDyn:
		return fmt.Sprintf("%s_swizzle_dyn(%s, %s)", vn, e.emitExpr(x.Receiver), e.emitExpr(x.Args[0]))
	default:
		return "0"
	}
}

func (e *emitter) emitField(x *hir.FieldExpr) string {
	if x.IsBitField && x.BitField != nil {
		bt := x.Target.ExprType()
		return fmt.Sprintf("%s_get_%s(%s)", bt.Name, x.BitField.Name, e.emitExpr(x.Target))
	}
	if x.IsRaw {
		return e.fieldAccess(x.Target, "raw")
	}
	if x.IsViewField && x.ViewField != nil && x.ViewField.SubView != "" {
		return "(&" + e.fieldAccess(x.Target, x.Field) + ")"
	}
	return e.fieldAccess(x.Target, x.Field)
}

func (e *emitter) fieldAccess(target hir.Expr, field string) string {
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
		return "(" + e.emitExpr(u.Operand) + ")->" + field
	}
	return e.emitExpr(target) + "." + field
}

func (e *emitter) emitIndex(x *hir.IndexExpr) string {
	if x.IsBitIndex {
		return fmt.Sprintf("((uint8_t)(((uint64_t)(%s) >> (unsigned)(%s)) & 1ULL))",
			e.emitExpr(x.Target), e.emitExpr(x.Index))
	}
	tt := x.Target.ExprType()
	if tt != nil && tt.Kind == hir.TypeSlice {
		return fmt.Sprintf("(%s).ptr[%s]", e.emitExpr(x.Target), e.emitExpr(x.Index))
	}
	return fmt.Sprintf("%s[%s]", e.emitExpr(x.Target), e.emitExpr(x.Index))
}

func (e *emitter) emitBitSlice(x *hir.BitSliceExpr) string {
	w := x.Hi - x.Lo + 1
	mask := pat.FullMask(w)
	return fmt.Sprintf("((%s)(((uint64_t)(%s) >> %dU) & 0x%XULL))",
		e.cType(x.Type), e.emitExpr(x.Target), x.Lo, mask)
}

func (e *emitter) emitSliceRange(x *hir.SliceRangeExpr) string {
	st := sliceTypeName(x.Type)
	tt := x.Target.ExprType()
	base := e.emitAddr(x.Target)
	if tt != nil && tt.Kind == hir.TypeSlice {
		base = "(" + e.emitExpr(x.Target) + ").ptr"
	}
	lo := e.emitExpr(x.Lo)
	hi := e.emitExpr(x.Hi)
	return fmt.Sprintf("((%s){ .ptr = (%s) + (%s), .len = (size_t)((%s) - (%s)) })",
		st, base, lo, hi, lo)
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

	var fields []string
	for _, f := range x.Fields {
		if al, ok := f.Value.(*hir.ArrayLitExpr); ok {
			fields = append(fields, fmt.Sprintf(".%s = %s", f.Name, e.emitArrayBraceInit(al)))
			continue
		}
		if sl, ok := f.Value.(*hir.StructLitExpr); ok {
			fields = append(fields, fmt.Sprintf(".%s = %s", f.Name, e.emitStructInitExpr(sl, false)))
			continue
		}
		fields = append(fields, fmt.Sprintf(".%s = %s", f.Name, e.emitExpr(f.Value)))
	}
	init := "{0}"
	if len(fields) > 0 {
		init = "{ " + strings.Join(fields, ", ") + " }"
	}
	if compound {
		return fmt.Sprintf("((%s)%s)", x.Name, init)
	}
	return init
}

func (e *emitter) emitArrayBraceInit(al *hir.ArrayLitExpr) string {
	if len(al.Elems) == 0 {
		return "{0}"
	}
	parts := make([]string, len(al.Elems))
	for i, el := range al.Elems {
		if inner, ok := el.(*hir.ArrayLitExpr); ok {
			parts[i] = e.emitArrayBraceInit(inner)
		} else if sl, ok := el.(*hir.StructLitExpr); ok {
			parts[i] = e.emitStructInitExpr(sl, false)
		} else {
			parts[i] = e.emitExpr(el)
		}
	}
	return "{ " + strings.Join(parts, ", ") + " }"
}

// --- Value-position compound expressions (fallback using GNU statement exprs) ---

func (e *emitter) emitBlockExprVal(blk *hir.Block, typ *hir.Type) string {
	if blk == nil {
		return "0"
	}
	if len(blk.Stmts) == 0 && blk.TailExpr != nil {
		return e.emitExpr(blk.TailExpr)
	}
	var sub emitter
	sub = *e
	sub.buf = strings.Builder{}
	sub.indent = 1
	isVoid := typ == nil || typ.Kind == hir.TypeVoid
	if isVoid {
		sub.emitScopedBlock(blk, "", false, false)
		e.syncStateFrom(&sub)
		return fmt.Sprintf("({\n%s})", sub.buf.String())
	}
	tmp := sub.nextTemp("blk")
	sub.linef("%s = %s;", sub.cDecl(typ, tmp), sub.zeroInit(typ))
	sub.emitScopedBlock(blk, tmp, false, false)
	sub.linef("%s;", tmp)
	e.syncStateFrom(&sub)
	return fmt.Sprintf("({\n%s})", sub.buf.String())
}

func (e *emitter) emitIfExprVal(ie *hir.IfExpr) string {
	var sub emitter
	sub = *e
	sub.buf = strings.Builder{}
	sub.indent = 1
	isVoid := ie.Type == nil || ie.Type.Kind == hir.TypeVoid
	if isVoid {
		sub.emitIfStmt(ie, "", false)
		e.syncStateFrom(&sub)
		return fmt.Sprintf("({\n%s})", sub.buf.String())
	}
	tmp := sub.nextTemp("if")
	sub.linef("%s = %s;", sub.cDecl(ie.Type, tmp), sub.zeroInit(ie.Type))
	sub.emitIfStmt(ie, tmp, false)
	sub.linef("%s;", tmp)
	e.syncStateFrom(&sub)
	return fmt.Sprintf("({\n%s})", sub.buf.String())
}

func (e *emitter) emitMatchExprVal(me *hir.MatchExpr) string {
	var sub emitter
	sub = *e
	sub.buf = strings.Builder{}
	sub.indent = 1
	isVoid := me.Type == nil || me.Type.Kind == hir.TypeVoid
	if isVoid {
		sub.emitMatchStmt(me, "", false)
		e.syncStateFrom(&sub)
		return fmt.Sprintf("({\n%s})", sub.buf.String())
	}
	tmp := sub.nextTemp("match")
	sub.linef("%s = %s;", sub.cDecl(me.Type, tmp), sub.zeroInit(me.Type))
	sub.emitMatchStmt(me, tmp, false)
	sub.linef("%s;", tmp)
	e.syncStateFrom(&sub)
	return fmt.Sprintf("({\n%s})", sub.buf.String())
}

func (e *emitter) syncStateFrom(sub *emitter) {
	e.tempID = sub.tempID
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
