package hir

import (
	"fmt"

	"silica/internal/span"
)

// checkStateDecls validates all `@state` structs, enums, and bitstructs,
// computes their deterministic wire sizes, ensures `StateErr` exists, and
// synthesizes `state_size`, `save_state`, and `load_state` methods.
func (c *checker) checkStateDecls() {
	var stateTargets []struct {
		name string
		typ  *Type
		sp   span.Span
	}
	for _, name := range c.prog.StructOrder {
		if sd := c.prog.Structs[name]; sd != nil && sd.IsState {
			stateTargets = append(stateTargets, struct {
				name string
				typ  *Type
				sp   span.Span
			}{name, StructType(name), sd.Span})
		}
	}
	for _, name := range c.prog.EnumOrder {
		if ed := c.prog.Enums[name]; ed != nil && ed.IsState {
			stateTargets = append(stateTargets, struct {
				name string
				typ  *Type
				sp   span.Span
			}{name, EnumType(name), ed.Span})
		}
	}
	for _, name := range c.prog.BitStructOrder {
		if bs := c.prog.BitStructs[name]; bs != nil && bs.IsState {
			stateTargets = append(stateTargets, struct {
				name string
				typ  *Type
				sp   span.Span
			}{name, BitStructType(name), bs.Span})
		}
	}
	if len(stateTargets) == 0 {
		return
	}

	c.prog.UsesState = true
	c.ensureStateErrEnum()

	for _, t := range stateTargets {
		visiting := make(map[string]bool)
		sz, ok := c.validateStateType(t.typ, t.sp, visiting)
		if !ok {
			continue
		}
		c.registerStateMethods(t.name, t.typ, sz, t.sp)
	}
}

func (c *checker) ensureStateErrEnum() {
	if c.prog.Enums["StateErr"] != nil {
		return
	}
	v0 := &EnumVariantDef{Name: "BufferTooSmall", Tag: 0, Value: 0, HasValue: true}
	v1 := &EnumVariantDef{Name: "InvalidTag", Tag: 1, Value: 1, HasValue: true}
	ed := &EnumDef{
		Name:     "StateErr",
		IsError:  true,
		Pub:      true,
		Variants: []*EnumVariantDef{v0, v1},
		VariantMap: map[string]*EnumVariantDef{
			"BufferTooSmall": v0,
			"InvalidTag":     v1,
		},
	}
	c.prog.Enums["StateErr"] = ed
	c.prog.EnumOrder = append(c.prog.EnumOrder, "StateErr")
}

// StateWireSize returns the deterministic, padding-free wire byte size of t
// (assuming t is `@state`-compatible).
func (p *Program) StateWireSize(t *Type) uint64 {
	return p.stateWireSizeRec(t, make(map[string]bool))
}

func (p *Program) stateWireSizeRec(t *Type, visiting map[string]bool) uint64 {
	if t == nil {
		return 0
	}
	switch t.Kind {
	case TypeBool:
		return 1
	case TypeNone:
		return 0
	case TypeInt:
		return intWireBytes(t.Width)
	case TypeFloat:
		return uint64(t.Width / 8)
	case TypeEndian:
		return uint64(t.Width / 8)
	case TypeVec:
		return uint64(t.Len) * p.stateWireSizeRec(t.Elem, visiting)
	case TypeArray:
		return t.Len * p.stateWireSizeRec(t.Elem, visiting)
	case TypeTuple:
		var sum uint64
		for _, el := range t.Elems {
			sum += p.stateWireSizeRec(el, visiting)
		}
		return sum
	case TypeUnion:
		var maxM uint64
		for _, m := range t.Members {
			if ms := p.stateWireSizeRec(m, visiting); ms > maxM {
				maxM = ms
			}
		}
		return 1 + maxM
	case TypeBitStruct:
		if bs := p.BitStructs[t.Name]; bs != nil {
			return intWireBytes(bs.Width)
		}
		return 0
	case TypeStruct:
		sd := p.Structs[t.Name]
		if sd == nil || visiting["s:"+t.Name] {
			return 0
		}
		visiting["s:"+t.Name] = true
		defer delete(visiting, "s:"+t.Name)
		var sum uint64
		for _, fn := range sd.Order {
			sum += p.stateWireSizeRec(sd.Fields[fn].Type, visiting)
		}
		return sum
	case TypeEnum:
		ed := p.Enums[t.Name]
		if ed == nil || visiting["e:"+t.Name] {
			return 0
		}
		visiting["e:"+t.Name] = true
		defer delete(visiting, "e:"+t.Name)
		var maxP uint64
		for _, v := range ed.Variants {
			var ps uint64
			for _, pt := range v.Payloads {
				ps += p.stateWireSizeRec(pt, visiting)
			}
			if ps > maxP {
				maxP = ps
			}
		}
		return 4 + maxP
	default:
		return 0
	}
}

func intWireBytes(width uint8) uint64 {
	switch {
	case width <= 8:
		return 1
	case width <= 16:
		return 2
	case width <= 32:
		return 4
	default:
		return 8
	}
}

func (c *checker) validateStateType(t *Type, sp span.Span, visiting map[string]bool) (uint64, bool) {
	if t == nil || t.Kind == TypeError {
		return 0, false
	}
	switch t.Kind {
	case TypeBool:
		return 1, true
	case TypeNone:
		return 0, true
	case TypeInt:
		if t.Equal(UsizeType()) || t.Equal(IsizeType()) {
			c.errorf("E0201", sp, fmt.Sprintf("`@state` does not allow pointer-width integer `%s`; use a fixed-width integer such as `u32` or `u64`", t.String()))
			return 0, false
		}
		return intWireBytes(t.Width), true
	case TypeFloat, TypeEndian:
		return uint64(t.Width / 8), true
	case TypeVec:
		es, ok := c.validateStateType(t.Elem, sp, visiting)
		return uint64(t.Len) * es, ok
	case TypeArray:
		es, ok := c.validateStateType(t.Elem, sp, visiting)
		return t.Len * es, ok
	case TypeTuple:
		var sum uint64
		ok := true
		for _, el := range t.Elems {
			s, eok := c.validateStateType(el, sp, visiting)
			sum += s
			ok = ok && eok
		}
		return sum, ok
	case TypeUnion:
		var maxM uint64
		ok := true
		for _, m := range t.Members {
			s, mok := c.validateStateType(m, sp, visiting)
			if s > maxM {
				maxM = s
			}
			ok = ok && mok
		}
		return 1 + maxM, ok
	case TypeBitStruct:
		bs := c.prog.BitStructs[t.Name]
		if bs == nil {
			return 0, false
		}
		if !bs.IsState {
			c.errorf("E0201", sp, fmt.Sprintf("`@state` type cannot contain non-`@state` bitstruct `%s`", t.Name))
			return 0, false
		}
		return intWireBytes(bs.Width), true
	case TypeStruct:
		sd := c.prog.Structs[t.Name]
		if sd == nil {
			return 0, false
		}
		if !sd.IsState {
			c.errorf("E0201", sp, fmt.Sprintf("`@state` type cannot contain non-`@state` struct `%s`", t.Name))
			return 0, false
		}
		key := "s:" + t.Name
		if visiting[key] {
			return 0, true
		}
		visiting[key] = true
		defer delete(visiting, key)
		var sum uint64
		ok := true
		for _, fname := range sd.Order {
			fd := sd.Fields[fname]
			s, fok := c.validateStateType(fd.Type, fd.Span, visiting)
			sum += s
			ok = ok && fok
		}
		return sum, ok
	case TypeEnum:
		ed := c.prog.Enums[t.Name]
		if ed == nil {
			return 0, false
		}
		if !ed.IsState {
			c.errorf("E0201", sp, fmt.Sprintf("`@state` type cannot contain non-`@state` enum `%s`", t.Name))
			return 0, false
		}
		key := "e:" + t.Name
		if visiting[key] {
			return 0, true
		}
		visiting[key] = true
		defer delete(visiting, key)
		var maxP uint64
		ok := true
		for _, v := range ed.Variants {
			var ps uint64
			for _, pt := range v.Payloads {
				s, pok := c.validateStateType(pt, v.Span, visiting)
				ps += s
				ok = ok && pok
			}
			if ps > maxP {
				maxP = ps
			}
		}
		return 4 + maxP, ok
	default:
		c.errorf("E0201", sp, fmt.Sprintf("`@state` does not allow non-serializable type `%s`", t.String()))
		return 0, false
	}
}

func (c *checker) registerStateMethods(typeName string, typ *Type, wireSize uint64, sp span.Span) {
	if c.prog.Methods[typeName] == nil {
		c.prog.Methods[typeName] = make(map[string]*FuncDef)
	}
	resType := UnionType(UsizeType(), EnumType("StateErr"))

	addMethod := func(name string, kind string, params []*ParamDef, ret *Type) {
		if c.prog.Methods[typeName][name] != nil {
			return
		}
		mangled := typeName + "__" + name
		fn := &FuncDef{
			Name:          name,
			MangledName:   mangled,
			OwnerType:     typeName,
			IsMethod:      true,
			Pub:           true,
			Params:        params,
			ReturnType:    ret,
			StateGenKind:  kind,
			StateWireSize: wireSize,
			Span:          sp,
		}
		c.prog.FuncByMangled[mangled] = fn
		c.prog.Funcs = append(c.prog.Funcs, fn)
		c.prog.Methods[typeName][name] = fn
	}

	// static fn state_size() usize
	addMethod("state_size", "size", nil, UsizeType())

	// fn save_state(dst mut []u8) usize | StateErr
	addMethod("save_state", "save", []*ParamDef{
		{Name: "self", Mode: ModeRead, Type: typ, IsSelf: true, Span: sp},
		{Name: "dst", Mode: ModeRead, Type: SliceType(IntType(8, false), true), Span: sp},
	}, resType)

	// mut fn load_state(src []u8) usize | StateErr
	addMethod("load_state", "load", []*ParamDef{
		{Name: "self", Mode: ModeMut, Type: typ, IsSelf: true, Span: sp},
		{Name: "src", Mode: ModeRead, Type: SliceType(IntType(8, false), false), Span: sp},
	}, resType)
}
