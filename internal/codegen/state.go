package codegen

import (
	"fmt"

	"silica/internal/hir"
)

// emitStateHelpers emits canonical little-endian byte encode/decode helpers
// only when the program uses `@state`.
func (e *emitter) emitStateHelpers() {
	if !e.prog.UsesState {
		return
	}
	e.buf.WriteString(`// --- @state canonical little-endian helpers ---
static inline SLC_UNUSED void slc_st_put_u8(uint8_t* p, uint8_t v) { p[0] = v; }
static inline SLC_UNUSED uint8_t slc_st_get_u8(const uint8_t* p) { return p[0]; }
static inline SLC_UNUSED void slc_st_put_u16(uint8_t* p, uint16_t v) {
#if defined(__BYTE_ORDER__) && __BYTE_ORDER__ == __ORDER_BIG_ENDIAN__
    v = SLC_BSWAP16(v);
#endif
    memcpy(p, &v, 2);
}
static inline SLC_UNUSED uint16_t slc_st_get_u16(const uint8_t* p) {
    uint16_t v = 0; memcpy(&v, p, 2);
#if defined(__BYTE_ORDER__) && __BYTE_ORDER__ == __ORDER_BIG_ENDIAN__
    v = SLC_BSWAP16(v);
#endif
    return v;
}
static inline SLC_UNUSED void slc_st_put_u32(uint8_t* p, uint32_t v) {
#if defined(__BYTE_ORDER__) && __BYTE_ORDER__ == __ORDER_BIG_ENDIAN__
    v = SLC_BSWAP32(v);
#endif
    memcpy(p, &v, 4);
}
static inline SLC_UNUSED uint32_t slc_st_get_u32(const uint8_t* p) {
    uint32_t v = 0; memcpy(&v, p, 4);
#if defined(__BYTE_ORDER__) && __BYTE_ORDER__ == __ORDER_BIG_ENDIAN__
    v = SLC_BSWAP32(v);
#endif
    return v;
}
static inline SLC_UNUSED void slc_st_put_u64(uint8_t* p, uint64_t v) {
#if defined(__BYTE_ORDER__) && __BYTE_ORDER__ == __ORDER_BIG_ENDIAN__
    v = SLC_BSWAP64(v);
#endif
    memcpy(p, &v, 8);
}
static inline SLC_UNUSED uint64_t slc_st_get_u64(const uint8_t* p) {
    uint64_t v = 0; memcpy(&v, p, 8);
#if defined(__BYTE_ORDER__) && __BYTE_ORDER__ == __ORDER_BIG_ENDIAN__
    v = SLC_BSWAP64(v);
#endif
    return v;
}
// --- end @state helpers ---

`)
}

// emitStateMethodBody emits the body of a compiler-generated `@state` method
// (`state_size`, `save_state`, or `load_state`).
func (e *emitter) emitStateMethodBody(fn *hir.FuncDef) {
	switch fn.StateGenKind {
	case "size":
		e.linef("return (size_t)%dULL;", fn.StateWireSize)
		return

	case "save":
		retUnion := unionTypeName(fn.ReturnType)
		okIdx := fn.ReturnType.UnionIndex(hir.UsizeType())
		errIdx := fn.ReturnType.UnionIndex(hir.EnumType("StateErr"))
		e.linef("if (dst.len < (size_t)%dULL) {", fn.StateWireSize)
		e.indent++
		e.linef("return (%s){ .tag = %dU, .u = { ._%d = StateErr_BufferTooSmall } };", retUnion, errIdx+1, errIdx)
		e.indent--
		e.linef("}")
		e.linef("uint8_t* __p = dst.ptr;")
		e.linef("(void)__p;")
		selfExpr := "self"
		st := fn.Params[0].Type
		if e.isReadByPtr(st) {
			selfExpr = "(*self)"
		}
		e.emitStateEncode(st, selfExpr, "__p")
		e.linef("return (%s){ .tag = %dU, .u = { ._%d = (size_t)%dULL } };", retUnion, okIdx+1, okIdx, fn.StateWireSize)
		return

	case "load":
		retUnion := unionTypeName(fn.ReturnType)
		okIdx := fn.ReturnType.UnionIndex(hir.UsizeType())
		errIdx := fn.ReturnType.UnionIndex(hir.EnumType("StateErr"))
		errInvalid := fmt.Sprintf("return (%s){ .tag = %dU, .u = { ._%d = StateErr_InvalidTag } };", retUnion, errIdx+1, errIdx)
		e.linef("if (src.len < (size_t)%dULL) {", fn.StateWireSize)
		e.indent++
		e.linef("return (%s){ .tag = %dU, .u = { ._%d = StateErr_BufferTooSmall } };", retUnion, errIdx+1, errIdx)
		e.indent--
		e.linef("}")
		e.linef("const uint8_t* __p = src.ptr;")
		e.linef("(void)__p;")
		st := fn.Params[0].Type
		e.linef("%s __tmp = %s;", e.cType(st), e.zeroInit(st))
		e.emitStateDecode(st, "__tmp", "__p", errInvalid)
		e.linef("(*self) = __tmp;")
		e.linef("return (%s){ .tag = %dU, .u = { ._%d = (size_t)%dULL } };", retUnion, okIdx+1, okIdx, fn.StateWireSize)
		return
	}
}

func (e *emitter) emitStateEncode(t *hir.Type, val string, ptr string) {
	if t == nil {
		return
	}
	switch t.Kind {
	case hir.TypeNone:
		// 0 bytes
	case hir.TypeBool:
		e.linef("slc_st_put_u8(%s, (%s) ? 1U : 0U); %s += 1;", ptr, val, ptr)
	case hir.TypeInt:
		switch {
		case t.Width <= 8:
			e.linef("slc_st_put_u8(%s, (uint8_t)(%s)); %s += 1;", ptr, val, ptr)
		case t.Width <= 16:
			e.linef("slc_st_put_u16(%s, (uint16_t)(%s)); %s += 2;", ptr, val, ptr)
		case t.Width <= 32:
			e.linef("slc_st_put_u32(%s, (uint32_t)(%s)); %s += 4;", ptr, val, ptr)
		default:
			e.linef("slc_st_put_u64(%s, (uint64_t)(%s)); %s += 8;", ptr, val, ptr)
		}
	case hir.TypeFloat:
		if t.Width == 32 {
			tmp := e.nextTemp("f32b")
			e.linef("{ uint32_t %s = 0; float __fv = (float)(%s); memcpy(&%s, &__fv, 4); slc_st_put_u32(%s, %s); %s += 4; }", tmp, val, tmp, ptr, tmp, ptr)
		} else {
			tmp := e.nextTemp("f64b")
			e.linef("{ uint64_t %s = 0; double __fv = (double)(%s); memcpy(&%s, &__fv, 8); slc_st_put_u64(%s, %s); %s += 8; }", tmp, val, tmp, ptr, tmp, ptr)
		}
	case hir.TypeEndian:
		nb := t.Width / 8
		e.linef("memcpy(%s, &(%s).raw, %d); %s += %d;", ptr, val, nb, ptr, nb)
	case hir.TypeVec:
		tmp := e.nextTemp("v")
		idx := e.nextTemp("vi")
		e.linef("{ %s %s = (%s); for (size_t %s = 0; %s < %dULL; %s++) {", e.cType(t), tmp, val, idx, idx, t.Len, idx)
		e.indent++
		e.emitStateEncode(t.Elem, fmt.Sprintf("%s[%s]", tmp, idx), ptr)
		e.indent--
		e.linef("} }")
	case hir.TypeArray:
		idx := e.nextTemp("ai")
		e.linef("for (size_t %s = 0; %s < %dULL; %s++) {", idx, idx, t.Len, idx)
		e.indent++
		e.emitStateEncode(t.Elem, fmt.Sprintf("(%s)[%s]", val, idx), ptr)
		e.indent--
		e.linef("}")
	case hir.TypeTuple:
		for i, el := range t.Elems {
			e.emitStateEncode(el, fmt.Sprintf("(%s)._%d", val, i), ptr)
		}
	case hir.TypeBitStruct:
		bs := e.prog.BitStructs[t.Name]
		if bs != nil {
			e.emitStateEncode(bs.UnderlyingType, fmt.Sprintf("(%s).raw", val), ptr)
		}
	case hir.TypeStruct:
		sd := e.prog.Structs[t.Name]
		if sd != nil {
			for _, fname := range sd.Order {
				fd := sd.Fields[fname]
				e.emitStateEncode(fd.Type, fmt.Sprintf("(%s).%s", val, cIdent(fname)), ptr)
			}
		}
	case hir.TypeEnum:
		ed := e.prog.Enums[t.Name]
		if ed == nil {
			return
		}
		if !ed.HasPayloads {
			e.linef("slc_st_put_u32(%s, (uint32_t)(%s)); %s += 4;", ptr, val, ptr)
			return
		}
		maxP := e.prog.StateWireSize(t) - 4
		e.linef("slc_st_put_u32(%s, (uint32_t)(%s).tag); %s += 4;", ptr, val, ptr)
		if maxP > 0 {
			e.linef("memset(%s, 0, %dULL);", ptr, maxP)
			e.linef("{ uint8_t* __ep = %s; switch ((%s).tag) {", ptr, val)
			for _, v := range ed.Variants {
				e.linef("case %dU:", v.Tag)
				e.indent++
				for pi, pt := range v.Payloads {
					e.emitStateEncode(pt, fmt.Sprintf("(%s).data.v%d._%d", val, v.Tag, pi), "__ep")
				}
				e.linef("break;")
				e.indent--
			}
			e.linef("default: break; } }")
			e.linef("%s += %dULL;", ptr, maxP)
		}
	case hir.TypeUnion:
		maxM := e.prog.StateWireSize(t) - 1
		e.linef("slc_st_put_u8(%s, (uint8_t)(%s).tag); %s += 1;", ptr, val, ptr)
		if maxM > 0 {
			e.linef("memset(%s, 0, %dULL);", ptr, maxM)
			e.linef("{ uint8_t* __up = %s; switch ((%s).tag) {", ptr, val)
			for mi, m := range t.Members {
				if m.Kind == hir.TypeNone {
					continue
				}
				e.linef("case %dU:", mi+1)
				e.indent++
				e.emitStateEncode(m, fmt.Sprintf("(%s).u._%d", val, mi), "__up")
				e.linef("break;")
				e.indent--
			}
			e.linef("default: break; } }")
			e.linef("%s += %dULL;", ptr, maxM)
		}
	}
}

func (e *emitter) emitStateDecode(t *hir.Type, dst string, ptr string, errInvalid string) {
	if t == nil {
		return
	}
	switch t.Kind {
	case hir.TypeNone:
		// 0 bytes
	case hir.TypeBool:
		tmp := e.nextTemp("b")
		e.linef("{ uint8_t %s = slc_st_get_u8(%s); %s += 1; if (%s > 1U) { %s } %s = (%s != 0U); }", tmp, ptr, ptr, tmp, errInvalid, dst, tmp)
	case hir.TypeInt:
		var getter string
		var nb int
		switch {
		case t.Width <= 8:
			getter, nb = "slc_st_get_u8", 1
		case t.Width <= 16:
			getter, nb = "slc_st_get_u16", 2
		case t.Width <= 32:
			getter, nb = "slc_st_get_u32", 4
		default:
			getter, nb = "slc_st_get_u64", 8
		}
		raw := fmt.Sprintf("%s(%s)", getter, ptr)
		valExpr := fmt.Sprintf("(%s)(%s)", e.cType(t), raw)
		if t.Width < uint8(nb*8) {
			mask := (uint64(1) << t.Width) - 1
			if t.Signed {
				valExpr = fmt.Sprintf("(%s)slc_sx((uint64_t)(%s) & 0x%XULL, %dU)", e.cType(t), raw, mask, t.Width)
			} else {
				valExpr = fmt.Sprintf("(%s)((uint64_t)(%s) & 0x%XULL)", e.cType(t), raw, mask)
			}
		}
		e.linef("%s = %s; %s += %d;", dst, valExpr, ptr, nb)
	case hir.TypeFloat:
		if t.Width == 32 {
			tmp := e.nextTemp("f32b")
			e.linef("{ uint32_t %s = slc_st_get_u32(%s); %s += 4; memcpy(&(%s), &%s, 4); }", tmp, ptr, ptr, dst, tmp)
		} else {
			tmp := e.nextTemp("f64b")
			e.linef("{ uint64_t %s = slc_st_get_u64(%s); %s += 8; memcpy(&(%s), &%s, 8); }", tmp, ptr, ptr, dst, tmp)
		}
	case hir.TypeEndian:
		nb := t.Width / 8
		e.linef("memcpy(&(%s).raw, %s, %d); %s += %d;", dst, ptr, nb, ptr, nb)
	case hir.TypeVec:
		idx := e.nextTemp("vi")
		el := e.nextTemp("ve")
		e.linef("for (size_t %s = 0; %s < %dULL; %s++) {", idx, idx, t.Len, idx)
		e.indent++
		e.linef("%s %s = %s;", e.cType(t.Elem), el, e.zeroInit(t.Elem))
		e.emitStateDecode(t.Elem, el, ptr, errInvalid)
		e.linef("(%s)[%s] = %s;", dst, idx, el)
		e.indent--
		e.linef("}")
	case hir.TypeArray:
		idx := e.nextTemp("ai")
		e.linef("for (size_t %s = 0; %s < %dULL; %s++) {", idx, idx, t.Len, idx)
		e.indent++
		e.emitStateDecode(t.Elem, fmt.Sprintf("(%s)[%s]", dst, idx), ptr, errInvalid)
		e.indent--
		e.linef("}")
	case hir.TypeTuple:
		for i, el := range t.Elems {
			e.emitStateDecode(el, fmt.Sprintf("(%s)._%d", dst, i), ptr, errInvalid)
		}
	case hir.TypeBitStruct:
		bs := e.prog.BitStructs[t.Name]
		if bs != nil {
			e.emitStateDecode(bs.UnderlyingType, fmt.Sprintf("(%s).raw", dst), ptr, errInvalid)
			if bs.FixedMask != 0 {
				e.linef("(%s).raw = (%s)((((uint64_t)(%s).raw) & ~0x%XULL) | 0x%XULL);",
					dst, e.cType(bs.UnderlyingType), dst, bs.FixedMask, bs.FixedVal)
			}
		}
	case hir.TypeStruct:
		sd := e.prog.Structs[t.Name]
		if sd != nil {
			for _, fname := range sd.Order {
				fd := sd.Fields[fname]
				e.emitStateDecode(fd.Type, fmt.Sprintf("(%s).%s", dst, cIdent(fname)), ptr, errInvalid)
			}
		}
	case hir.TypeEnum:
		ed := e.prog.Enums[t.Name]
		if ed == nil {
			return
		}
		tag := e.nextTemp("etag")
		e.linef("{ uint32_t %s = slc_st_get_u32(%s); %s += 4;", tag, ptr, ptr)
		e.indent++
		if !ed.HasPayloads {
			e.linef("switch (%s) {", tag)
			for _, v := range ed.Variants {
				e.linef("case (uint32_t)%s_%s: %s = %s_%s; break;", ed.Name, v.Name, dst, ed.Name, v.Name)
			}
			e.linef("default: { %s } }", errInvalid)
			e.indent--
			e.linef("}")
			return
		}
		maxP := e.prog.StateWireSize(t) - 4
		e.linef("const uint8_t* __ep = %s; (void)__ep;", ptr)
		e.linef("switch (%s) {", tag)
		for _, v := range ed.Variants {
			e.linef("case %dU:", v.Tag)
			e.indent++
			e.linef("(%s).tag = %d;", dst, v.Tag)
			for pi, pt := range v.Payloads {
				e.emitStateDecode(pt, fmt.Sprintf("(%s).data.v%d._%d", dst, v.Tag, pi), "__ep", errInvalid)
			}
			e.linef("break;")
			e.indent--
		}
		e.linef("default: { %s } }", errInvalid)
		if maxP > 0 {
			e.linef("%s += %dULL;", ptr, maxP)
		}
		e.indent--
		e.linef("}")
	case hir.TypeUnion:
		maxM := e.prog.StateWireSize(t) - 1
		tag := e.nextTemp("utag")
		e.linef("{ uint8_t %s = slc_st_get_u8(%s); %s += 1;", tag, ptr, ptr)
		e.indent++
		e.linef("const uint8_t* __up = %s; (void)__up;", ptr)
		e.linef("switch (%s) {", tag)
		for mi, m := range t.Members {
			e.linef("case %dU:", mi+1)
			e.indent++
			e.linef("(%s).tag = %dU;", dst, mi+1)
			if m.Kind != hir.TypeNone {
				e.emitStateDecode(m, fmt.Sprintf("(%s).u._%d", dst, mi), "__up", errInvalid)
			}
			e.linef("break;")
			e.indent--
		}
		e.linef("default: { %s } }", errInvalid)
		if maxM > 0 {
			e.linef("%s += %dULL;", ptr, maxM)
		}
		e.indent--
		e.linef("}")
	}
}
