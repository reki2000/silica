package hir

import (
	"fmt"
	"strings"

	"silica/internal/span"
)

// checkGpuLayoutStructs validates every struct annotated with `@gpu_layout(storage)`
// or `@gpu_layout(uniform)` and reports E0501 on any C/WGSL layout mismatch.
func (c *checker) checkGpuLayoutStructs() {
	for _, sname := range c.prog.StructOrder {
		sd := c.prog.Structs[sname]
		if sd == nil || sd.GpuLayout == "" || sd.OrigGeneric {
			continue
		}
		isUniform := sd.GpuLayout == "uniform"
		if sd.GpuLayout != "storage" && sd.GpuLayout != "uniform" {
			c.errorf("E0501", sd.Span, fmt.Sprintf("invalid `@gpu_layout(%s)` on struct `%s` (expected `storage` or `uniform`)", sd.GpuLayout, sd.Name))
			continue
		}
		if !sd.IsReprC {
			c.errorf("E0501", sd.Span, fmt.Sprintf("struct `%s` with `@gpu_layout(%s)` must also be annotated with `@repr(c)`", sd.Name, sd.GpuLayout))
		}
		c.verifyGpuPod(StructType(sd.Name), isUniform, sd.Span)
	}
}

// verifyGpuPod checks that t is GPU host-shareable (GpuPod) and that its C ABI
// layout matches WGSL std430 (storage) or uniform layout byte-for-byte.
func (c *checker) verifyGpuPod(t *Type, isUniform bool, sp span.Span) {
	c.verifyGpuPodRec(t, isUniform, sp, map[string]bool{})
}

func (c *checker) verifyGpuPodRec(t *Type, isUniform bool, sp span.Span, visiting map[string]bool) (size uint64, align uint64, ok bool) {
	if t == nil || t.Kind == TypeError {
		return 0, 1, false
	}
	mode := "storage"
	if isUniform {
		mode = "uniform"
	}
	switch t.Kind {
	case TypeInt:
		if t.IsUsize || t.IsIsize {
			c.errorf("E0501", sp, fmt.Sprintf("type `%s` is not GPU host-shareable (target-dependent width forbidden in `%s` layout); use `u32` or `i32`", t.String(), mode))
			return 0, 1, false
		}
		if t.Width != 32 {
			c.errorf("E0501", sp, fmt.Sprintf("type `%s` is not GPU host-shareable in `%s` layout; use 32-bit scalar (`u32`, `i32`, `f32`)", t.String(), mode))
			return 0, 1, false
		}
		return 4, 4, true

	case TypeFloat:
		if t.Width != 32 {
			c.errorf("E0501", sp, fmt.Sprintf("type `%s` is not GPU host-shareable in `%s` layout; use `f32`", t.String(), mode))
			return 0, 1, false
		}
		return 4, 4, true

	case TypeBitStruct:
		bs := c.prog.BitStructs[t.Name]
		if bs == nil || bs.UnderlyingType == nil || bs.UnderlyingType.Kind != TypeInt || bs.UnderlyingType.Width != 32 {
			c.errorf("E0501", sp, fmt.Sprintf("bitstruct `%s` is not GPU host-shareable; backing type must be `u32` or `i32`", t.Name))
			return 0, 1, false
		}
		return 4, 4, true

	case TypeVec:
		if t.Len == 4 && t.Elem != nil &&
			((t.Elem.Kind == TypeFloat && t.Elem.Width == 32) || (t.Elem.Kind == TypeInt && t.Elem.Width == 32 && !t.Elem.IsUsize && !t.Elem.IsIsize)) {
			return 16, 16, true
		}
		c.errorf("E0501", sp, fmt.Sprintf("SIMD vector `%s` is not supported in WGSL `%s` layout; use `f32x4`, `u32x4`, or `i32x4`", t.String(), mode))
		return 0, 1, false

	case TypeArray:
		es, ea, eok := c.verifyGpuPodRec(t.Elem, isUniform, sp, visiting)
		if !eok {
			return 0, 1, false
		}
		// WGSL treats [2]f32/[2]u32/[2]i32 as vec2 (8B align) and [4]T scalar as vec4 (16B align) in std430/uniform.
		if t.Elem.Kind == TypeInt || t.Elem.Kind == TypeFloat {
			if t.Len == 2 {
				return 8, 8, true
			}
			if t.Len == 3 {
				return 12, 16, true
			}
			if t.Len == 4 {
				return 16, 16, true
			}
		}
		stride := alignUp(es, ea)
		if isUniform && stride%16 != 0 {
			c.errorf("E0501", sp, fmt.Sprintf("array `%s` in `@gpu_layout(uniform)` has element stride %d bytes, which is not a multiple of 16", t.String(), stride))
			return 0, 1, false
		}
		return stride * t.Len, ea, true

	case TypeStruct:
		sd := c.prog.Structs[t.Name]
		if sd == nil {
			c.errorf("E0501", sp, fmt.Sprintf("unknown struct `%s` in GPU layout check", t.Name))
			return 0, 1, false
		}
		if c.prog.NeedsDrop(t) {
			c.errorf("E0501", sp, fmt.Sprintf("struct `%s` is not GPU host-shareable because it owns resources (`NeedsDrop`)", sd.Name))
			return 0, 1, false
		}
		if visiting[sd.Name] {
			return 0, 1, false
		}
		visiting[sd.Name] = true
		defer delete(visiting, sd.Name)

		var cOff, wOff uint64
		var cMaxAlign uint64 = 1
		var wMaxAlign uint64 = 1
		if isUniform {
			wMaxAlign = 16
		}
		allOK := true
		for _, fname := range sd.Order {
			fd := sd.Fields[fname]
			if fd == nil {
				continue
			}
			ws, wa, fok := c.verifyGpuPodRec(fd.Type, isUniform, fd.Span, visiting)
			if !fok {
				allOK = false
				continue
			}
			cs := c.prog.SizeOf(fd.Type)
			ca := c.prog.AlignOf(fd.Type)
			cAligned := alignUp(cOff, ca)
			wAligned := alignUp(wOff, wa)
			if cAligned != cOff {
				pad := cAligned - cOff
				c.errorf("E0501", fd.Span, fmt.Sprintf("struct `%s` field `%s` introduces %d byte(s) of implicit C padding at offset %d; insert explicit padding (e.g. `_pad [%d]u32`)", sd.Name, fd.Name, pad, cOff, (pad+3)/4))
				allOK = false
			} else if wAligned != wOff {
				pad := wAligned - wOff
				c.errorf("E0501", fd.Span, fmt.Sprintf("struct `%s` field `%s` introduces %d byte(s) of implicit WGSL `%s` padding at offset %d; insert explicit padding (e.g. `_pad [%d]u32`)", sd.Name, fd.Name, pad, mode, wOff, (pad+3)/4))
				allOK = false
			} else if cAligned != wAligned {
				c.errorf("E0501", fd.Span, fmt.Sprintf("struct `%s` field `%s` offset mismatch: C offset %d vs WGSL `%s` offset %d", sd.Name, fd.Name, cAligned, mode, wAligned))
				allOK = false
			}
			if ca > cMaxAlign {
				cMaxAlign = ca
			}
			if wa > wMaxAlign {
				wMaxAlign = wa
			}
			cOff = cAligned + cs
			wOff = wAligned + ws
		}
		cSize := alignUp(cOff, cMaxAlign)
		wSize := alignUp(wOff, wMaxAlign)
		if allOK && cSize != cOff && !isUniform {
			pad := cSize - cOff
			c.errorf("E0501", sp, fmt.Sprintf("struct `%s` has %d byte(s) of trailing implicit padding (body %d bytes, align %d); insert explicit padding", sd.Name, pad, cOff, cMaxAlign))
			allOK = false
		}
		if isUniform && wSize%16 != 0 {
			c.errorf("E0501", sp, fmt.Sprintf("struct `%s` in `@gpu_layout(uniform)` has size %d bytes, which is not a multiple of 16", sd.Name, wSize))
			allOK = false
		} else if isUniform && cOff != wSize {
			pad := wSize - cOff
			c.errorf("E0501", sp, fmt.Sprintf("struct `%s` in `@gpu_layout(uniform)` has size %d bytes (needs %d bytes, %d byte(s) padding to multiple of 16)", sd.Name, cOff, wSize, pad))
			allOK = false
		}
		if isUniform {
			return wSize, 16, allOK
		}
		return wSize, wMaxAlign, allOK

	default:
		reason := fmt.Sprintf("type `%s` is not GPU host-shareable in `%s` layout", t.String(), mode)
		if t.Kind == TypeBool {
			reason = fmt.Sprintf("`bool` is not GPU host-shareable in WGSL `%s` layout; use `u32` or `bitstruct : u32`", mode)
		} else if strings.Contains(t.String(), "String") || c.prog.NeedsDrop(t) {
			reason = fmt.Sprintf("owned type `%s` is not GPU host-shareable in `%s` layout", t.String(), mode)
		}
		c.errorf("E0501", sp, reason)
		return 0, 1, false
	}
}
