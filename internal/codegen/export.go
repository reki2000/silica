package codegen

import (
	"fmt"
	"strings"

	"silica/internal/bindgen"
	"silica/internal/hir"
)

// ExtractExportModule inspects all @export(flutter) and @export(C)
// functions in prog and builds a bindgen.ExportModule matching the emitted C ABI.
func ExtractExportModule(prog *hir.Program, libName string) bindgen.ExportModule {
	mod := bindgen.ExportModule{
		Name:    prog.Package,
		LibName: libName,
	}
	if mod.Name == "" {
		mod.Name = libName
	}

	opaqueSeen := make(map[string]bool)
	addOpaque := func(name string) {
		if name == "" || opaqueSeen[name] {
			return
		}
		opaqueSeen[name] = true
		mod.Opaques = append(mod.Opaques, name)
	}

	for _, fn := range prog.Funcs {
		if !fn.IsExportFlutter && !fn.IsExportC {
			continue
		}

		ef := bindgen.ExportFunc{
			Name:       fn.Name,
			ReturnType: exportCType(prog, fn.ReturnType, hir.ModeRead, false),
		}

		// Collect opaque struct handles from return type.
		if fn.ReturnType != nil && (fn.ReturnType.Kind == hir.TypePtr || fn.ReturnType.Kind == hir.TypeOwn) &&
			fn.ReturnType.Elem != nil && fn.ReturnType.Elem.Kind == hir.TypeStruct {
			addOpaque(fn.ReturnType.Elem.Name)
			if fn.ReturnType.Mutable || fn.ReturnType.Kind == hir.TypeOwn {
				if len(fn.Params) == 0 || strings.HasSuffix(fn.Name, "_create") {
					ef.IsCreator = true
				}
			}
		}

		for _, p := range fn.Params {
			name := p.Name
			if p.IsSelf {
				name = "self"
			}
			ct := exportCType(prog, p.Type, p.Mode, true)
			isOpaque := false
			if p.Type != nil {
				switch p.Type.Kind {
				case hir.TypePtr, hir.TypeOwn:
					if p.Type.Elem != nil && p.Type.Elem.Kind == hir.TypeStruct {
						addOpaque(p.Type.Elem.Name)
						isOpaque = true
					}
				case hir.TypeStruct:
					if p.Mode == hir.ModeRead || p.Mode == hir.ModeMut {
						addOpaque(p.Type.Name)
						isOpaque = true
					}
				case hir.TypeView:
					if vd := prog.Views[p.Type.Name]; vd != nil {
						addOpaque(vd.Target)
						isOpaque = true
					}
				}
			}
			ef.Params = append(ef.Params, bindgen.ExportParam{
				Name:     name,
				CType:    ct,
				IsOpaque: isOpaque,
			})
		}

		if (fn.ReturnType == nil || fn.ReturnType.Kind == hir.TypeVoid) &&
			len(ef.Params) == 1 && ef.Params[0].IsOpaque &&
			strings.HasSuffix(fn.Name, "_destroy") {
			ef.IsDestructor = true
		}

		mod.Funcs = append(mod.Funcs, ef)
	}

	return mod
}

func exportCType(prog *hir.Program, t *hir.Type, mode hir.ParamMode, isParam bool) string {
	if t == nil {
		return "void"
	}
	switch t.Kind {
	case hir.TypeVoid, hir.TypeError:
		return "void"
	case hir.TypeBool:
		return "bool"
	case hir.TypeInt:
		if t.IsUsize {
			return "size_t"
		}
		if t.IsIsize {
			return "ptrdiff_t"
		}
		if t.Signed {
			switch {
			case t.Width <= 8:
				return "int8_t"
			case t.Width <= 16:
				return "int16_t"
			case t.Width <= 32:
				return "int32_t"
			default:
				return "int64_t"
			}
		}
		switch {
		case t.Width <= 8:
			return "uint8_t"
		case t.Width <= 16:
			return "uint16_t"
		case t.Width <= 32:
			return "uint32_t"
		default:
			return "uint64_t"
		}
	case hir.TypeFloat:
		if t.Width == 32 {
			return "float"
		}
		return "double"
	case hir.TypePtr:
		elem := exportCType(prog, t.Elem, hir.ModeRead, false)
		if t.Mutable {
			return elem + "*"
		}
		return "const " + elem + "*"
	case hir.TypeOwn:
		return exportCType(prog, t.Elem, hir.ModeRead, false) + "*"
	case hir.TypeStruct:
		if isParam && mode == hir.ModeMut {
			return t.Name + "*"
		}
		if isParam && mode == hir.ModeRead {
			return "const " + t.Name + "*"
		}
		return t.Name
	case hir.TypeView:
		target := "void"
		if prog != nil {
			if vd := prog.Views[t.Name]; vd != nil {
				target = vd.Target
			}
		}
		if mode == hir.ModeMut {
			return target + "*"
		}
		return "const " + target + "*"
	case hir.TypeArray:
		elem := exportCType(prog, t.Elem, hir.ModeRead, false)
		if isParam && mode == hir.ModeMut {
			return elem + "*"
		}
		return "const " + elem + "*"
	case hir.TypeEnum:
		return "int32_t"
	case hir.TypeBitStruct:
		if prog != nil {
			if bs := prog.BitStructs[t.Name]; bs != nil && bs.UnderlyingType != nil {
				return exportCType(prog, bs.UnderlyingType, hir.ModeRead, false)
			}
		}
		return t.Name
	case hir.TypeEndian:
		return fmt.Sprintf("uint%d_t", t.Width)
	case hir.TypeString:
		return "slc_string"
	case hir.TypeStr:
		return "slc_str"
	default:
		return "void*"
	}
}
